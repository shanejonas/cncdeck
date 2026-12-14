package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/mcp"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestMCPPostRunCalibrationsAndProgramLibrary(t *testing.T) {
	ctrl := openSim(t, simulator.Faults{})
	if _, err := ctrl.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(ctrl, "")

	setup, err := ctrl.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	setup.Stock.Size = workspace.Vec3{80, 60, 15}
	setup.Stock.Pose = workspace.Pose{Position: workspace.Vec3{120, 90, 10}}
	setup.Stock.Material = "aluminum_6061"
	setup.WorkOrigin = workspace.Pose{Position: workspace.Vec3{120, 90, 25}}
	if _, err := ctrl.SaveWorkspace(setup); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.UpsertTool(carvera.ToolDefinition{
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

	// 1. save_program -> list_programs -> get_program
	tr, savePayload := callTool(t, srv, "save_program", map[string]any{
		"name":    "mcp_postrun.nc",
		"program": gcode,
	})
	if tr.IsError {
		t.Fatalf("save_program failed: %s", tr.Content[0].Text)
	}
	programID, _ := savePayload["program_id"].(string)
	if programID == "" {
		t.Fatalf("expected non-empty program_id, got %v", savePayload)
	}

	tr, _ = callTool(t, srv, "list_programs", nil)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, programID) {
		t.Fatalf("list_programs failed: %s", tr.Content[0].Text)
	}

	tr, progPayload := callTool(t, srv, "get_program", map[string]any{
		"program_id": programID,
	})
	if tr.IsError || !strings.Contains(progPayload["program"].(string), "(Op1_Face_Top)") {
		t.Fatalf("get_program failed: %s", tr.Content[0].Text)
	}

	// 2. Record flight recording and call analyze_flight_recording
	job, _ := ctrl.Record(programID)
	toolsSnap, _ := ctrl.ListTools()
	ctrl.BeginFlightRecordingWithContext(job.ID, job.Name, job.SHA256, "aluminum_6061", toolsSnap)
	t0 := time.Now().UTC().Add(-10 * time.Second)
	idlePWM := 0.24
	ctrl.RecordTelemetrySample(carvera.TelemetrySample{
		At:         t0.Add(-time.Second),
		State:      "Run",
		LineNumber: 5,
		ActiveTool: 11,
		SpindleRPM: 12000,
		TargetRPM:  12000,
		SpindlePWM: &idlePWM,
	})
	for i := 0; i < 6; i++ {
		pwm := 0.29
		line := 7
		if i%2 == 1 {
			line = 9
		}
		ctrl.RecordTelemetrySample(carvera.TelemetrySample{
			At:         t0.Add(time.Duration(i) * time.Second),
			State:      "Run",
			LineNumber: line,
			ActiveTool: 11,
			SpindleRPM: 11990,
			TargetRPM:  12000,
			SpindlePWM: &pwm,
			FeedMMMin:  600,
		})
	}
	if _, err := ctrl.FinishFlightRecording(job.ID); err != nil {
		t.Fatal(err)
	}

	tr, _ = callTool(t, srv, "analyze_flight_recording", map[string]any{"job_id": programID})
	if tr.IsError {
		t.Fatalf("analyze_flight_recording failed: %s", tr.Content[0].Text)
	}
	var report workspace.PostRunReport
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.ProposedCalibrations) != 1 {
		t.Fatalf("expected 1 calibration proposal, got %d", len(report.ProposedCalibrations))
	}

	// 3. upsert_cutting_calibration -> list_cutting_calibrations -> resource cncdeck://calibrations
	prop := report.ProposedCalibrations[0].Proposed
	tr, _ = callTool(t, srv, "upsert_cutting_calibration", map[string]any{
		"material":              prop.Material,
		"tool_signature":        prop.ToolSignature,
		"tool_label":            prop.ToolLabel,
		"reference_stickout_mm": prop.ReferenceStickoutMM,
		"kc11_scale":            prop.Kc11Scale,
		"sample_count":          prop.SampleCount,
		"notes":                 prop.Notes,
	})
	if tr.IsError {
		t.Fatalf("upsert_cutting_calibration failed: %s", tr.Content[0].Text)
	}

	tr, _ = callTool(t, srv, "list_cutting_calibrations", nil)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, "endmill:d6.35:f3:carbide") {
		t.Fatalf("list_cutting_calibrations failed: %s", tr.Content[0].Text)
	}

	resps := callStdio(t, srv,
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "resources/read", "params": map[string]any{"uri": "cncdeck://calibrations"}},
	)
	if len(resps) != 1 || resps[0].Error != nil || !strings.Contains(string(resps[0].Result), "endmill:d6.35:f3:carbide") {
		t.Fatalf("cncdeck://calibrations resource failed: %+v", resps)
	}

	// 4. simulate_cut & optimize_gcode_feeds by program_id with learned calibration
	tr, _ = callTool(t, srv, "simulate_cut", map[string]any{
		"program_id":              programID,
		"material":                "aluminum_6061",
		"resolution_mm":           0.5,
		"use_learned_calibration": true,
	})
	if tr.IsError || !strings.Contains(tr.Content[0].Text, "applied_calibrations") {
		t.Fatalf("simulate_cut with program_id failed: %s", tr.Content[0].Text)
	}

	tr, _ = callTool(t, srv, "optimize_gcode_feeds", map[string]any{
		"program_id":              programID,
		"material":                "aluminum_6061",
		"cell_mm":                 0.5,
		"use_learned_calibration": true,
	})
	if tr.IsError || !strings.Contains(tr.Content[0].Text, "applied_calibrations") {
		t.Fatalf("optimize_gcode_feeds with program_id failed: %s", tr.Content[0].Text)
	}

	// 5. Media recording status/policy, flight media & debug bundle export
	tr, _ = callTool(t, srv, "get_media_recording_status", nil)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, "split_by_operation") {
		t.Fatalf("get_media_recording_status failed: %s", tr.Content[0].Text)
	}
	tr, _ = callTool(t, srv, "set_media_recording_policy", map[string]any{
		"spindle_active_only": true,
		"split_by_operation":  true,
		"video_fps":           12,
	})
	if tr.IsError {
		t.Fatalf("set_media_recording_policy failed: %s", tr.Content[0].Text)
	}
	tr, _ = callTool(t, srv, "get_flight_media", map[string]any{"job_id": programID})
	if tr.IsError || !strings.Contains(tr.Content[0].Text, "bundle_url") {
		t.Fatalf("get_flight_media failed: %s", tr.Content[0].Text)
	}
	bundlePath := t.TempDir() + "/debug.zip"
	tr, _ = callTool(t, srv, "export_job_debug_bundle", map[string]any{
		"job_id":      programID,
		"output_path": bundlePath,
	})
	if tr.IsError || !strings.Contains(tr.Content[0].Text, "postrun_analysis.json") {
		t.Fatalf("export_job_debug_bundle failed: %s", tr.Content[0].Text)
	}

	// 6. delete_cutting_calibration & delete_program
	tr, _ = callTool(t, srv, "delete_cutting_calibration", map[string]any{"id": prop.ID})
	if tr.IsError {
		t.Fatalf("delete_cutting_calibration failed: %s", tr.Content[0].Text)
	}
	tr, _ = callTool(t, srv, "delete_program", map[string]any{"program_id": programID})
	if tr.IsError {
		t.Fatalf("delete_program failed: %s", tr.Content[0].Text)
	}
}
