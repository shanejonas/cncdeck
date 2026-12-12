package carvera

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/workspace"
)

func newOfflineTestController(t *testing.T) *Controller {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "cncdeck.db")
	c, err := Open(context.Background(), Config{
		Target:           "127.0.0.1:1",
		Protocol:         "framed",
		ExpectedModel:    "CA1,Carvera Air",
		ExpectedFirmware: "2.2.0c",
		Capability:       Machining,
		Database:         dbPath,
		Timeout:          2 * time.Second,
		PollInterval:     time.Hour,
		AllowOffline:     true,
	})
	if err != nil {
		t.Fatalf("Open offline controller: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestPrepareOfflineStoresAndServesProgramWithoutMillConnection(t *testing.T) {
	c := newOfflineTestController(t)
	gcode := "G90 G21\n(Op1_Face)\nM6 T11\nM3 S12000\nG0 X0 Y0 Z5\nG1 Z-1 F120\nG1 X30 Y0 F500\nG0 Z10\nM5\n"
	op, err := c.Prepare(context.Background(), "face_test.nc", []byte(gcode), "k1")
	if err != nil {
		t.Fatalf("Prepare offline failed: %v", err)
	}
	if op.State != "completed" {
		t.Fatalf("expected completed prepare op, got %q", op.State)
	}
	if op.JobID == "" {
		t.Fatalf("expected non-empty job ID")
	}

	job, data, err := c.JobProgram(context.Background(), op.JobID)
	if err != nil {
		t.Fatalf("JobProgram offline failed: %v", err)
	}
	if job.State != "ready" {
		t.Fatalf("expected job state ready, got %q", job.State)
	}
	if !strings.Contains(string(data), "(Op1_Face)") || !strings.Contains(string(data), "G1 X30 Y0 F500") {
		t.Fatalf("program bytes mismatch: got %q", string(data))
	}
	blob, err := c.ProgramBlobBySHA256(job.SHA256)
	if err != nil || string(blob) != string(data) {
		t.Fatalf("ProgramBlobBySHA256 mismatch: err=%v len=%d", err, len(blob))
	}
}

func TestCuttingCalibrationCRUDAndFingerprintKeying(t *testing.T) {
	c := newOfflineTestController(t)
	t11 := ToolDefinition{
		Number:        11,
		Name:          "Speed Tiger 1/4 3F",
		Kind:          "endmill",
		DiameterMM:    6.35,
		FluteLengthMM: 19.05,
		StickoutMM:    22,
		Flutes:        3,
		Material:      "carbide",
	}
	sig := ToolSignatureForDefinition(t11)
	if sig != "endmill:d6.35:f3:carbide" {
		t.Fatalf("unexpected signature %q", sig)
	}

	saved, err := c.UpsertCuttingCalibration(workspace.CuttingCalibration{
		Material:            "6061-T6",
		ToolSignature:       sig,
		ToolLabel:           t11.Name,
		ReferenceStickoutMM: 22,
		Kc11Scale:           0.75,
		MaxForceN:           38,
		SampleCount:         40,
		SourceJobIDs:        []string{"job-1"},
		Notes:               "Initial aluminum roughing run",
	})
	if err != nil {
		t.Fatalf("UpsertCuttingCalibration: %v", err)
	}
	if saved.ID != "aluminum_6061|endmill:d6.35:f3:carbide" {
		t.Fatalf("unexpected canonical ID %q", saved.ID)
	}
	if saved.ToolFamily != "endmill:f3:carbide" {
		t.Fatalf("expected auto-derived tool family, got %q", saved.ToolFamily)
	}

	list, err := c.CuttingCalibrations()
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 calibration, got len=%d err=%v", len(list), err)
	}
	if err := c.DeleteCuttingCalibration(saved.ID); err != nil {
		t.Fatalf("DeleteCuttingCalibration: %v", err)
	}
	list, err = c.CuttingCalibrations()
	if err != nil || len(list) != 0 {
		t.Fatalf("expected 0 calibrations after delete, got len=%d err=%v", len(list), err)
	}
}

func TestPostRunAnalysisEndToEndWithAcousticAndDBProgram(t *testing.T) {
	c := newOfflineTestController(t)

	setup, err := c.Workspace()
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	setup.Stock.Size = workspace.Vec3{80, 60, 15}
	setup.Stock.Pose = workspace.Pose{Position: workspace.Vec3{120, 90, 10}}
	setup.Stock.Material = "aluminum_6061"
	setup.WorkOrigin = workspace.Pose{Position: workspace.Vec3{120, 90, 25}}
	if _, err := c.SaveWorkspace(setup); err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}

	t11 := ToolDefinition{
		Number:           11,
		Name:             "Speed Tiger 1/4 3F",
		Kind:             "endmill",
		DiameterMM:       6.35,
		FluteLengthMM:    19.05,
		StickoutMM:       22,
		Flutes:           3,
		HolderDiameterMM: 16,
		HolderLengthMM:   25,
		Material:         "carbide",
	}
	if _, err := c.UpsertTool(t11); err != nil {
		t.Fatalf("UpsertTool: %v", err)
	}

	gcode := strings.Join([]string{
		"G90 G21",
		"(Op1_Face_Top)",
		"M6 T11",
		"M3 S12000",
		"G0 X-35 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X35 Y0 F600",
		"G1 Y2.0 F600",
		"G1 X-35 Y2.0 F600",
		"G0 Z10",
		"M5",
	}, "\n")
	op, err := c.Prepare(context.Background(), "part1_op1.nc", []byte(gcode), "postrun-key")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	job, err := c.Record(op.JobID)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}

	toolsSnap, _ := c.ListTools()
	c.BeginFlightRecordingWithContext(job.ID, job.Name, job.SHA256, "aluminum_6061", toolsSnap)

	t0 := time.Now().UTC().Add(-20 * time.Second)
	// Initial free-spinning no-load sample establishes the RPM band PWM baseline (0.24).
	idlePWM := 0.24
	c.RecordTelemetrySample(TelemetrySample{
		At:         t0.Add(-1 * time.Second),
		State:      "Run",
		LineNumber: 5,
		ActiveTool: 11,
		SpindleRPM: 12000,
		TargetRPM:  12000,
		SpindlePWM: &idlePWM,
		FeedMMMin:  0,
	})
	for i := 0; i < 8; i++ {
		at := t0.Add(time.Duration(i) * time.Second)
		line := 7
		if i%2 == 1 {
			line = 9
		}
		pwm := 0.30
		c.RecordTelemetrySample(TelemetrySample{
			At:         at,
			State:      "Run",
			LineNumber: line,
			ActiveTool: 11,
			SpindleRPM: 11990,
			TargetRPM:  12000,
			SpindlePWM: &pwm,
			FeedMMMin:  600,
		})
		c.RecordAcousticSample(AcousticSample{
			At:           at,
			RMSdB:        -28,
			ChatterIndex: 14,
			ToothFreqHz:  600,
		})
	}

	rec, err := c.FinishFlightRecording(job.ID)
	if err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}
	if rec.ProgramSHA256 != job.SHA256 {
		t.Fatalf("expected ProgramSHA256 %q, got %q", job.SHA256, rec.ProgramSHA256)
	}
	if len(rec.AcousticSamples) != 8 {
		t.Fatalf("expected 8 acoustic samples, got %d", len(rec.AcousticSamples))
	}
	if rec.AcousticSamples[0].LineNumber == 0 {
		t.Fatalf("expected acoustic sample to auto-tag LineNumber from telemetry ring")
	}

	// Renumber tool 11 -> delete it from current library to prove ToolsSnapshot preserves historical accuracy!
	if err := c.DeleteTool(11); err != nil {
		t.Fatalf("DeleteTool: %v", err)
	}

	report, err := c.AnalyzeFlightRecording(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("AnalyzeFlightRecording: %v", err)
	}
	if !report.SimulationAvailable {
		t.Fatalf("expected SimulationAvailable=true, err=%q", report.SimulationError)
	}
	if len(report.ProposedCalibrations) != 1 {
		t.Fatalf("expected 1 proposed calibration, got %d", len(report.ProposedCalibrations))
	}
	if report.ProposedCalibrations[0].ToolSignature != "endmill:d6.35:f3:carbide" {
		t.Fatalf("expected physical tool signature from ToolsSnapshot, got %q", report.ProposedCalibrations[0].ToolSignature)
	}
}
