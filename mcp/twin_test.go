package mcp_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/mcp"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func buildMCPTestWAV(sampleRate int, durationSec float64) []byte {
	n := int(float64(sampleRate) * durationSec)
	dataBytes := n * 2
	buf := make([]byte, 44+dataBytes)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate*2))
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataBytes))

	var rng uint32 = 0x12345678
	for i := 0; i < n; i++ {
		t := float64(i) / float64(sampleRate)
		rng = rng*1664525 + 1013904223
		white := (float64(rng)/float64(math.MaxUint32))*2.0 - 1.0
		// Vacuum broadband + 250 Hz hum + 600 Hz spindle harmonic during cutting.
		sig := 0.25*white + 0.22*math.Sin(2*math.Pi*250*t)
		if t >= 0.6 {
			sig += 0.35 * math.Sin(2*math.Pi*600*t)
		}
		if sig > 0.99 {
			sig = 0.99
		} else if sig < -0.99 {
			sig = -0.99
		}
		binary.LittleEndian.PutUint16(buf[44+2*i:46+2*i], uint16(int16(sig*32767)))
	}
	return buf
}

func TestMCPDigitalTwinToolsAndResources(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	ctrl, err := carvera.Open(context.Background(), carvera.Config{
		PollInterval:           time.Hour,
		Database:               filepath.Join(dir, "state.db"),
		ConfigurationDirectory: filepath.Join(dir, "cfg"),
		FirmwareDirectory:      filepath.Join(dir, "fw"),
		ModelDirectory:         filepath.Join(dir, "models"),
		MediaDirectory:         mediaDir,
		SimulatorFaults:        simulator.Faults{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ctrl.Close)

	if _, err := ctrl.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(ctrl, "")

	setup, err := ctrl.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	setup.Stock.Size = workspace.Vec3{64, 76.5, 28}
	setup.Stock.Pose = workspace.Pose{Position: workspace.Vec3{120, 90, 10}}
	setup.Stock.Material = "aluminum_6061"
	setup.WorkOrigin = workspace.Pose{Position: workspace.Vec3{120, 90, 38}}
	if _, err := ctrl.SaveWorkspace(setup); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.UpsertTool(carvera.ToolDefinition{
		Number:           1,
		Name:             "Makera 1/8 1F",
		Kind:             "endmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12.0,
		StickoutMM:       18.0,
		Flutes:           1,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   25.0,
		Material:         "carbide",
	}); err != nil {
		t.Fatal(err)
	}

	program := strings.Join([]string{
		"G90 G21",
		"G0 Z15.000",
		"M6 T1",
		"M3 S12000",
		"G0 X-15 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X15 Y0 F550",
		"G1 Y2.0 F550",
		"G1 X-15 Y2.0 F550",
		"G0 Z15.000",
		"M5",
	}, "\n")

	tr, savePayload := callTool(t, srv, "save_program", map[string]any{
		"name":    "mcp_twin_demo.nc",
		"program": program,
	})
	if tr.IsError {
		t.Fatalf("save_program failed: %s", tr.Content[0].Text)
	}
	programID, _ := savePayload["program_id"].(string)

	// 1. Fingerprint + resources
	tr, fpPayload := callTool(t, srv, "get_machine_fingerprint", nil)
	if tr.IsError || fpPayload["max_spindle_pwm"] == nil {
		t.Fatalf("get_machine_fingerprint failed: %s", tr.Content[0].Text)
	}

	tr, shadowPayload := callTool(t, srv, "get_shadow_twin", nil)
	if tr.IsError || shadowPayload["status"] != "idle" {
		t.Fatalf("get_shadow_twin failed: %s", tr.Content[0].Text)
	}

	resps := callStdio(t, srv,
		map[string]any{"jsonrpc": "2.0", "id": 10, "method": "resources/read", "params": map[string]any{"uri": "cncdeck://twin/fingerprint"}},
		map[string]any{"jsonrpc": "2.0", "id": 11, "method": "resources/read", "params": map[string]any{"uri": "cncdeck://twin/shadow"}},
	)
	for _, r := range resps {
		if r.Error != nil {
			t.Fatalf("resources/read error: %+v", r.Error)
		}
	}

	// 2. Stability Lobes
	tr, lobes := callTool(t, srv, "predict_stability_lobes", map[string]any{
		"tool_number": 1,
		"material":    "aluminum_6061",
	})
	if tr.IsError || lobes["recommended_rpm"] == nil {
		t.Fatalf("predict_stability_lobes failed: %s", tr.Content[0].Text)
	}

	// 3. Virtual FAI
	tr, vfai := callTool(t, srv, "run_virtual_fai", map[string]any{
		"program_id": programID,
		"trials":     40,
		"features": []map[string]any{
			{
				"name":               "Top Height",
				"kind":               "height",
				"nominal_mm":         18.0,
				"tolerance_plus_mm":  0.05,
				"tolerance_minus_mm": 0.05,
				"position_mm":        []float64{0, 0, -1.0},
			},
		},
	})
	if tr.IsError || vfai["features"] == nil {
		t.Fatalf("run_virtual_fai failed: %s", tr.Content[0].Text)
	}

	// 4. Adversarial Gauntlet
	tr, gauntlet := callTool(t, srv, "run_adversarial_gauntlet", map[string]any{
		"program_id":      programID,
		"restart_samples": 2,
	})
	if tr.IsError || gauntlet["verdict"] == nil {
		t.Fatalf("run_adversarial_gauntlet failed: %s", tr.Content[0].Text)
	}

	// 5. Pareto Optimizer
	tr, pareto := callTool(t, srv, "optimize_pareto_gcode", map[string]any{
		"program_id": programID,
	})
	if tr.IsError {
		t.Fatalf("optimize_pareto_gcode failed: %s", tr.Content[0].Text)
	}
	cands, ok := pareto["candidates"].([]any)
	if !ok || len(cands) != 4 {
		t.Fatalf("expected 4 Pareto candidates, got %v", pareto["candidates"])
	}

	// 6. Seed a flight recording + WAV, test calibrate_machine_fingerprint, get_flight_media, filter_flight_audio
	ctrl.BeginFlightRecording(programID, "mcp_twin_demo.nc")
	t0 := time.Now().UTC().Add(-5 * time.Second)
	pwm := 0.68
	ctrl.RecordTelemetrySample(carvera.TelemetrySample{At: t0, State: "Run", SpindleRPM: 0, FeedMMMin: 0})
	ctrl.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(500 * time.Millisecond), State: "Run", SpindleRPM: 0, FeedMMMin: 0})
	ctrl.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(700 * time.Millisecond), State: "Run", ActiveTool: 1, SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &pwm, FeedMMMin: 550})
	if _, err := ctrl.FinishFlightRecording(programID); err != nil {
		t.Fatal(err)
	}

	jobMediaDir := filepath.Join(mediaDir, programID)
	if err := os.MkdirAll(jobMediaDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobMediaDir, "audio.wav"), buildMCPTestWAV(16000, 1.5), 0600); err != nil {
		t.Fatal(err)
	}

	tr, calFP := callTool(t, srv, "calibrate_machine_fingerprint", nil)
	if tr.IsError || calFP["max_spindle_pwm"] == nil {
		t.Fatalf("calibrate_machine_fingerprint failed: %s", tr.Content[0].Text)
	}

	tr, mediaPayload := callTool(t, srv, "get_flight_media", map[string]any{"job_id": programID})
	if tr.IsError {
		t.Fatalf("get_flight_media failed: %s", tr.Content[0].Text)
	}
	if got, _ := mediaPayload["filtered_audio_url"].(string); !strings.Contains(got, "filter=spindle") {
		t.Fatalf("expected filtered_audio_url with filter=spindle, got %q", got)
	}
	if got, _ := mediaPayload["filtered_video_url"].(string); !strings.Contains(got, "filter=spindle") {
		t.Fatalf("expected filtered_video_url with filter=spindle, got %q", got)
	}

	tr, filterPayload := callTool(t, srv, "filter_flight_audio", map[string]any{"job_id": programID})
	if tr.IsError {
		t.Fatalf("filter_flight_audio failed: %s", tr.Content[0].Text)
	}
	if nr, _ := filterPayload["noise_floor_reduction_db"].(float64); nr <= 0 {
		t.Fatalf("expected positive noise_floor_reduction_db, got %v", filterPayload)
	}
	if audioPath, _ := filterPayload["audio_path"].(string); audioPath == "" {
		t.Fatalf("expected non-empty filtered audio_path, got %v", filterPayload)
	}

	// 7. Simulator Chaos Lab tools + autonomy gating
	tr, simState := callTool(t, srv, "get_simulator_state", nil)
	if tr.IsError || simState["profile"] == nil {
		t.Fatalf("get_simulator_state failed: %s", tr.Content[0].Text)
	}

	// Observe mode must block simulator chaos mutations.
	if _, err := ctrl.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyObserve)); err != nil {
		t.Fatal(err)
	}
	tr, blocked := callTool(t, srv, "configure_simulator_faults", map[string]any{"cover_open": true})
	if !tr.IsError || blocked["status"] != "autonomy_blocked" {
		t.Fatalf("expected autonomy_blocked in observe mode, got isError=%v data=%v", tr.IsError, blocked)
	}

	// Propose mode permits simulator chaos mutations.
	if _, err := ctrl.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
		t.Fatal(err)
	}
	tr, cfgSnap := callTool(t, srv, "configure_simulator_faults", map[string]any{
		"profile":           "carvera-air",
		"time_scale":        10.0,
		"saw_cut_ripple_mm": 0.4,
	})
	if tr.IsError || cfgSnap["profile"] != "carvera-air-2.2.0c" {
		t.Fatalf("configure_simulator_faults failed: %s", tr.Content[0].Text)
	}

	tr, injSnap := callTool(t, srv, "inject_simulator_fault", map[string]any{"kind": "h41_stall"})
	if tr.IsError {
		t.Fatalf("inject_simulator_fault failed: %s", tr.Content[0].Text)
	}
	if code, _ := injSnap["halt_code"].(float64); code != 41 {
		t.Fatalf("expected halt_code=41 after h41_stall, got %v", injSnap)
	}

	tr, pcSnap := callTool(t, srv, "power_cycle_simulator", nil)
	if tr.IsError {
		t.Fatalf("power_cycle_simulator failed: %s", tr.Content[0].Text)
	}
	if code, _ := pcSnap["halt_code"].(float64); code != 0 {
		t.Fatalf("expected halt_code=0 after power_cycle_simulator, got %v", pcSnap)
	}

	tr, repSnap := callTool(t, srv, "replay_flight_recording", map[string]any{"job_id": programID, "speed": 5.0})
	if tr.IsError {
		t.Fatalf("replay_flight_recording start failed: %s", tr.Content[0].Text)
	}
	if active, _ := repSnap["replay_active"].(bool); !active {
		t.Fatalf("expected replay_active=true, got %v", repSnap)
	}
	tr, stopSnap := callTool(t, srv, "replay_flight_recording", map[string]any{"stop": true})
	if tr.IsError {
		t.Fatalf("replay_flight_recording stop failed: %s", tr.Content[0].Text)
	}
	if active, _ := stopSnap["replay_active"].(bool); active {
		t.Fatalf("expected replay_active=false after stop, got %v", stopSnap)
	}
}

func TestMCPSimulatorToolsRejectWhenNoSimulatorAttached(t *testing.T) {
	extSim, err := simulator.Start(simulator.Faults{})
	if err != nil {
		t.Fatalf("start external sim: %v", err)
	}
	t.Cleanup(extSim.Close)

	dir := t.TempDir()
	// Opening with an explicit Target creates a hardware-mode controller with Simulator() == nil.
	ctrl, err := carvera.Open(context.Background(), carvera.Config{
		Target:       extSim.Address(),
		Capability:   carvera.ReadOnly,
		PollInterval: time.Hour,
		Database:     filepath.Join(dir, "state.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ctrl.Close)

	srv := mcp.NewServer(ctrl, "")

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"get_simulator_state", nil},
		{"configure_simulator_faults", map[string]any{"cover_open": true}},
		{"inject_simulator_fault", map[string]any{"kind": "h41_stall"}},
		{"power_cycle_simulator", nil},
		{"replay_flight_recording", map[string]any{"stop": true}},
	} {
		tr, payload := callTool(t, srv, tc.name, tc.args)
		if !tr.IsError {
			t.Fatalf("%s: expected error when simulator is not attached, got %v", tc.name, payload)
		}
		var errMsg string
		_ = json.Unmarshal([]byte(tr.Content[0].Text), &payload)
		errMsg, _ = payload["error"].(string)
		if !strings.Contains(strings.ToLower(errMsg), "simulator not attached") {
			t.Fatalf("%s: expected 'simulator not attached' error, got %q", tc.name, errMsg)
		}
	}
}
