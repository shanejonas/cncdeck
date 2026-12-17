package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"cncdeck/carvera"
)

func TestMCPAgentActivityClassificationAndRecording(t *testing.T) {
	ctrl, err := carvera.Open(context.Background(), carvera.Config{
		Capability:    carvera.Simulation,
		Database:      filepath.Join(t.TempDir(), "mcp-activity.db"),
		AutonomyLevel: carvera.AutonomyFullSim,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()

	srv := NewServer(ctrl, "")
	invoke := func(name string, args map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": name, "arguments": args},
		})
		resp, parseErr := srv.handleRaw(context.Background(), raw)
		if parseErr || resp == nil || resp.Error != nil {
			t.Fatalf("tools/call %s failed: resp=%+v", name, resp)
		}
	}

	// Read-only calls stay silent so they never clutter the top bar or trigger Follow.
	invoke("get_status", map[string]any{})
	invoke("get_autonomy", map[string]any{})
	if got := ctrl.AgentActivity(10); len(got) != 0 {
		t.Fatalf("expected read-only MCP calls to stay silent, got %+v", got)
	}

	// Background staging call records phase="background" -> #prepare?tab=sim.
	invoke("save_program", map[string]any{
		"name":    "activity_test.nc",
		"program": "G21 G90 G17 G54\nG0 Z15\nM30\n",
	})
	acts := ctrl.AgentActivity(10)
	if len(acts) != 1 {
		t.Fatalf("expected 1 background action, got %d (%+v)", len(acts), acts)
	}
	if acts[0].Tool != "save_program" || acts[0].Phase != "background" || acts[0].TargetRoute != "#prepare?tab=sim" || acts[0].Status != "done" {
		t.Fatalf("unexpected background AgentAction: %+v", acts[0])
	}

	// Verify classification of physical & handoff tools.
	for _, tc := range []struct {
		tool      string
		args      string
		wantPhase string
		wantRoute string
	}{
		{"run_surface_map", `{}`, "physical", "#setup?tab=probe"},
		{"probe_stock", `{"mode":"boss_center"}`, "physical", "#setup?tab=probe"},
		{"prepare_tool", `{"tool":11}`, "handoff", "#run"},
		{"start_job", `{"job_id":"abc123456789"}`, "physical", "#run"},
		{"calibrate_probe", `{}`, "physical", "#tools"},
		{"manual_home", `{}`, "physical", "#pendant"},
	} {
		meta := classifyMCPTool(tc.tool, json.RawMessage(tc.args))
		if meta.phase != tc.wantPhase || meta.targetRoute != tc.wantRoute || meta.summary == "" {
			t.Fatalf("classifyMCPTool(%s) = %+v, want phase=%s route=%s", tc.tool, meta, tc.wantPhase, tc.wantRoute)
		}
	}

	// Async physical tool (manual_home) stays tracked until the underlying operation completes.
	invoke("manual_home", map[string]any{})
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		got := ctrl.AgentActivity(5)
		if len(got) > 0 && got[0].Tool == "manual_home" && got[0].Status == "done" && got[0].EndedAt != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("expected async manual_home agent action to finish as done, got %+v", ctrl.AgentActivity(5))
}
