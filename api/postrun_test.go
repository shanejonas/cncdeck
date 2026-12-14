package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestPostRunAnalysisCalibrationAndProgramEndpoints(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := Server{Machine: c}.Handler()

	// Configure workspace and a physical 1/4" 3F carbide endmill at T11.
	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	setup.Stock.Size = workspace.Vec3{80, 60, 15}
	setup.Stock.Pose = workspace.Pose{Position: workspace.Vec3{120, 90, 10}}
	setup.Stock.Material = "aluminum_6061"
	setup.WorkOrigin = workspace.Pose{Position: workspace.Vec3{120, 90, 25}}
	if _, err := c.SaveWorkspace(setup); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpsertTool(carvera.ToolDefinition{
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
	}); err != nil {
		t.Fatal(err)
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

	op, err := c.Prepare(context.Background(), "api_postrun.nc", []byte(gcode), "api-pr-1")
	if err != nil {
		t.Fatal(err)
	}
	jobID := op.JobID

	// GET /jobs/{id}/program serves canonical DB bytes.
	rec := doJSON(t, h, http.MethodGet, "/jobs/"+jobID+"/program", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "(Op1_Face_Top)") {
		t.Fatalf("GET /jobs/{id}/program failed: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Record a synthetic flight recording with low load headroom.
	job, err := c.Record(jobID)
	if err != nil {
		t.Fatal(err)
	}
	toolsSnap, _ := c.ListTools()
	c.BeginFlightRecordingWithContext(job.ID, job.Name, job.SHA256, "aluminum_6061", toolsSnap)
	t0 := time.Now().UTC().Add(-15 * time.Second)
	idlePWM := 0.24
	c.RecordTelemetrySample(carvera.TelemetrySample{
		At:         t0.Add(-time.Second),
		State:      "Run",
		LineNumber: 5,
		ActiveTool: 11,
		SpindleRPM: 12000,
		TargetRPM:  12000,
		SpindlePWM: &idlePWM,
	})
	for i := 0; i < 6; i++ {
		at := t0.Add(time.Duration(i) * time.Second)
		pwm := 0.29
		line := 7
		if i%2 == 1 {
			line = 9
		}
		c.RecordTelemetrySample(carvera.TelemetrySample{
			At:         at,
			State:      "Run",
			LineNumber: line,
			ActiveTool: 11,
			SpindleRPM: 11990,
			TargetRPM:  12000,
			SpindlePWM: &pwm,
			FeedMMMin:  600,
		})
	}
	if _, err := c.FinishFlightRecording(job.ID); err != nil {
		t.Fatal(err)
	}

	// GET /telemetry/recordings/{jobId}/analysis
	rec = doJSON(t, h, http.MethodGet, "/telemetry/recordings/"+jobID+"/analysis", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET analysis status=%d body=%s", rec.Code, rec.Body.String())
	}
	var report workspace.PostRunReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.SimulationAvailable || len(report.ProposedCalibrations) != 1 {
		t.Fatalf("expected 1 proposed calibration, got sim=%v count=%d", report.SimulationAvailable, len(report.ProposedCalibrations))
	}

	// PUT /calibrations with the proposed calibration.
	prop := report.ProposedCalibrations[0].Proposed
	rec = doJSON(t, h, http.MethodPut, "/calibrations", prop)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /calibrations status=%d body=%s", rec.Code, rec.Body.String())
	}
	var saved workspace.CuttingCalibration
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}

	// GET /calibrations lists it.
	rec = doJSON(t, h, http.MethodGet, "/calibrations", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), saved.ToolSignature) {
		t.Fatalf("GET /calibrations status=%d body=%s", rec.Code, rec.Body.String())
	}

	// POST /workspace/simulate-cut using program_id (no inline program) + learned calibrations!
	rec = doJSON(t, h, http.MethodPost, "/workspace/simulate-cut", map[string]any{
		"program_id":              jobID,
		"material":                "aluminum_6061",
		"resolution_mm":           0.5,
		"use_learned_calibration": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /workspace/simulate-cut by program_id status=%d body=%s", rec.Code, rec.Body.String())
	}
	var simRes workspace.CutSimResult
	if err := json.Unmarshal(rec.Body.Bytes(), &simRes); err != nil {
		t.Fatal(err)
	}
	if len(simRes.AppliedCalibrations) != 1 {
		t.Fatalf("expected 1 applied calibration on simulate-cut, got %d", len(simRes.AppliedCalibrations))
	}

	// POST /workspace/optimize-feed using program_id + learned calibrations!
	rec = doJSON(t, h, http.MethodPost, "/workspace/optimize-feed", map[string]any{
		"program_id":              jobID,
		"material":                "aluminum_6061",
		"cell_mm":                 0.5,
		"use_learned_calibration": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /workspace/optimize-feed by program_id status=%d body=%s", rec.Code, rec.Body.String())
	}
	var optRes workspace.FeedOptimizeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &optRes); err != nil {
		t.Fatal(err)
	}
	if len(optRes.AppliedCalibrations) != 1 {
		t.Fatalf("expected 1 applied calibration on optimize-feed, got %d", len(optRes.AppliedCalibrations))
	}

	// DELETE /calibrations?id=...
	rec = doJSON(t, h, http.MethodDelete, "/calibrations?id="+url.QueryEscape(saved.ID), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /calibrations status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Deleting again returns 404.
	rec = doJSON(t, h, http.MethodDelete, "/calibrations?id="+url.QueryEscape(saved.ID), nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting missing calibration, got %d", rec.Code)
	}

	// Media recording policy GET/PUT + Debug Bundle zip download endpoint.
	rec = doJSON(t, h, http.MethodGet, "/telemetry/media-policy", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"split_by_operation":true`) {
		t.Fatalf("GET /telemetry/media-policy status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPut, "/telemetry/media-policy", carvera.MediaRecordingPolicy{
		Enabled:           true,
		RecordVideo:       true,
		RecordAudio:       true,
		SpindleActiveOnly: true,
		SplitByOperation:  true,
		VideoFPS:          15,
		MaxStorageMB:      4096,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"video_fps":15`) {
		t.Fatalf("PUT /telemetry/media-policy status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/telemetry/recordings/"+jobID+"/media", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"bundle_url"`) {
		t.Fatalf("GET /telemetry/recordings/{id}/media status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/telemetry/recordings/"+jobID+"/bundle.zip", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" || rec.Body.Len() < 100 {
		t.Fatalf("GET /telemetry/recordings/{id}/bundle.zip status=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}
}
