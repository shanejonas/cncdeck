package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/mcp"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestMCPAutonomyMatrixAll5Tiers(t *testing.T) {
	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0xFF, 0xD9}
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(fakeJPEG)
	}))
	defer camSrv.Close()

	tool3D := 999990
	surfZ := -24.0
	start := [3]float64{-100, -100, -20}
	c := openSim(t, simulator.Faults{
		ToolNumber: &tool3D,
		JawStart:   &start,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
		},
	})
	srv := mcp.NewServer(c, camSrv.URL)

	// Prepare one reusable job so start_job can be tested across tiers.
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
		t.Fatal(err)
	}
	tr, prepOp := callTool(t, srv, "prepare_job", map[string]any{
		"name":    "matrix.nc",
		"program": "G21\nG90\nG1 X1 F300\n",
	})
	if tr.IsError || prepOp["job_id"] == nil {
		t.Fatalf("seed prepare_job failed: %s", tr.Content[0].Text)
	}
	jobID := prepOp["job_id"].(string)
	waitRecordState(t, c, prepOp["id"].(string), "completed")

	makeProbeReview := func(t *testing.T) string {
		t.Helper()
		tr, rev := callTool(t, srv, "review_general_probe", map[string]any{
			"routine":            "z_surface",
			"wcs":                "G54",
			"set_origin":         true,
			"search_distance_mm": 30,
			"clearance_mm":       5,
		})
		if tr.IsError || rev["id"] == nil {
			t.Fatalf("review_general_probe failed: %s", tr.Content[0].Text)
		}
		return rev["id"].(string)
	}

	assertBlocked := func(t *testing.T, tool string, args map[string]any) {
		t.Helper()
		tr, data := callTool(t, srv, tool, args)
		if !tr.IsError || data["status"] != "autonomy_blocked" {
			t.Fatalf("%s: expected autonomy_blocked, got isError=%v data=%v", tool, tr.IsError, data)
		}
	}
	assertApproval := func(t *testing.T, tool string, args map[string]any) {
		t.Helper()
		tr, data := callTool(t, srv, tool, args)
		if tr.IsError || data["status"] != "approval_required" {
			t.Fatalf("%s: expected approval_required, got isError=%v data=%v", tool, tr.IsError, data)
		}
		prop, ok := data["proposal"].(map[string]any)
		if !ok || prop["id"] == "" {
			t.Fatalf("%s: expected created proposal, got %v", tool, data["proposal"])
		}
	}
	assertExecuted := func(t *testing.T, tool string, args map[string]any) map[string]any {
		t.Helper()
		tr, data := callTool(t, srv, tool, args)
		if tr.IsError {
			t.Fatalf("%s: expected direct execution, got error: %s", tool, tr.Content[0].Text)
		}
		if data["status"] == "approval_required" || data["status"] == "autonomy_blocked" {
			t.Fatalf("%s: expected direct execution, got gated status %v", tool, data["status"])
		}
		return data
	}

	// =========================================================================
	// Tier 1: observe
	// =========================================================================
	t.Run("tier_1_observe", func(t *testing.T) {
		if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyObserve)); err != nil {
			t.Fatal(err)
		}
		revID := makeProbeReview(t)

		assertBlocked(t, "manual_jog", map[string]any{"axis": "X", "distance_mm": 1.0})
		assertBlocked(t, "manual_home", nil)
		assertBlocked(t, "manual_clear_alarm", nil)
		assertBlocked(t, "manual_ext", map[string]any{"enabled": true})
		assertBlocked(t, "set_ext_vacuum", map[string]any{"enabled": true})
		assertBlocked(t, "set_vacuum_policy", map[string]any{"auto_ext": true, "cooldown_seconds": 10, "power_percent": 100})
		assertBlocked(t, "set_watchdog_policy", map[string]any{"enabled": true, "rpm_droop_percent": 25, "min_target_rpm": 3000, "consecutive_samples": 3, "max_spindle_temp_c": 65, "action": "alert"})
		assertBlocked(t, "run_general_probe", map[string]any{"review_id": revID})
		assertBlocked(t, "set_feed_override", map[string]any{"percent": 110})
		assertBlocked(t, "set_spindle_override", map[string]any{"percent": 105})
		assertBlocked(t, "run_mdi", map[string]any{"command": "G90"})
		assertBlocked(t, "start_job", map[string]any{"job_id": jobID})
		assertBlocked(t, "prepare_tool", map[string]any{"tool": 1})
		assertBlocked(t, "calibrate_tool", map[string]any{"tool": 1})
		assertBlocked(t, "run_jaw_sweep", map[string]any{"review_id": "rev-1"})
		assertBlocked(t, "probe_stock", map[string]any{"review_id": "rev-1"})
		assertBlocked(t, "set_g54", map[string]any{"measurement_id": "meas-1"})
		assertBlocked(t, "calibrate_probe", map[string]any{"reference_kind": "ring", "known_x_mm": 20})
		assertBlocked(t, "probe_stock_angle", map[string]any{"edge": "front_y", "span_mm": 20})
		assertBlocked(t, "run_fai_plan", map[string]any{"name": "p1", "features": []map[string]any{}})
		assertBlocked(t, "run_surface_map", map[string]any{"review_id": "rev-1"})

		// Read/plan context tools succeed in observe mode.
		cpData := assertExecuted(t, "capture_visual_checkpoint", map[string]any{"stage": "manual", "notes": "observe check"})
		if cpData["id"] == nil {
			t.Fatalf("expected checkpoint id in observe mode: %v", cpData)
		}
		ccData := assertExecuted(t, "export_camcraft_context", nil)
		if ccData["context"] == nil {
			t.Fatalf("expected camcraft context in observe mode: %v", ccData)
		}
		// export_camcraft_context with out_dir writes files to disk and is blocked in observe mode.
		outDir := filepath.Join(t.TempDir(), "observe-camcraft")
		trDisk, _ := callTool(t, srv, "export_camcraft_context", map[string]any{"out_dir": outDir})
		if !trDisk.IsError {
			t.Fatalf("expected export_camcraft_context with out_dir to be rejected in observe mode")
		}
	})

	// =========================================================================
	// Tier 2: propose
	// =========================================================================
	t.Run("tier_2_propose", func(t *testing.T) {
		if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
			t.Fatal(err)
		}
		revID := makeProbeReview(t)

		assertApproval(t, "manual_jog", map[string]any{"axis": "X", "distance_mm": 1.0})
		assertApproval(t, "manual_home", nil)
		assertApproval(t, "manual_clear_alarm", nil)
		assertApproval(t, "manual_ext", map[string]any{"enabled": true})
		assertApproval(t, "set_ext_vacuum", map[string]any{"enabled": true})
		assertApproval(t, "run_general_probe", map[string]any{"review_id": revID})
		assertApproval(t, "set_feed_override", map[string]any{"percent": 110})
		assertApproval(t, "set_spindle_override", map[string]any{"percent": 105})
		assertApproval(t, "start_job", map[string]any{"job_id": jobID})
		assertApproval(t, "prepare_tool", map[string]any{"tool": 1})
		assertApproval(t, "calibrate_tool", map[string]any{"tool": 1})
		assertApproval(t, "run_jaw_sweep", map[string]any{"review_id": "rev-1"})
		assertApproval(t, "probe_stock", map[string]any{"review_id": "rev-1"})
		assertApproval(t, "set_g54", map[string]any{"measurement_id": "meas-1"})

		// MDI is blocked when AllowMDI is false, and requires approval when AllowMDI is true in propose.
		assertBlocked(t, "run_mdi", map[string]any{"command": "G90"})
		pWithMDI := carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)
		pWithMDI.AllowMDI = true
		if _, err := c.SetAutonomy(pWithMDI); err != nil {
			t.Fatal(err)
		}
		assertApproval(t, "run_mdi", map[string]any{"command": "G90"})

		assertExecuted(t, "capture_visual_checkpoint", map[string]any{"stage": "pre_probe"})
		assertExecuted(t, "export_camcraft_context", nil)
	})

	// =========================================================================
	// Tier 3: supervised_probe
	// =========================================================================
	t.Run("tier_3_supervised_probe", func(t *testing.T) {
		if _, err := c.SetAutonomy(carvera.AutonomyPolicy{
			Level:             carvera.AutonomySupervisedProbe,
			MaxAgentJogMM:     5.0,
			AllowFeedOverride: false,
			AllowMDI:          false,
		}); err != nil {
			t.Fatal(err)
		}

		// Small jog, home, and general probe execute directly.
		jogOp := assertExecuted(t, "manual_jog", map[string]any{"axis": "X", "distance_mm": 1.0})
		waitRecordState(t, c, jogOp["id"].(string), "completed")

		// Oversized jog (> max_agent_jog_mm) still requires human approval.
		assertApproval(t, "manual_jog", map[string]any{"axis": "X", "distance_mm": 7.5})

		homeOp := assertExecuted(t, "manual_home", nil)
		waitRecordState(t, c, homeOp["id"].(string), "completed")

		revID := makeProbeReview(t)
		probeRes := assertExecuted(t, "run_general_probe", map[string]any{"review_id": revID})
		if probeRes["state"] != "completed" {
			t.Fatalf("expected completed general probe, got %v", probeRes)
		}

		// Overrides, EXT vacuum, and job start require approval; MDI is blocked.
		assertApproval(t, "set_ext_vacuum", map[string]any{"enabled": true})
		assertApproval(t, "set_feed_override", map[string]any{"percent": 115})
		assertApproval(t, "set_spindle_override", map[string]any{"percent": 105})
		assertApproval(t, "start_job", map[string]any{"job_id": jobID})
		assertBlocked(t, "run_mdi", map[string]any{"command": "G90"})

		assertExecuted(t, "capture_visual_checkpoint", map[string]any{"stage": "pre_start"})
		assertExecuted(t, "export_camcraft_context", nil)
	})

	// =========================================================================
	// Tier 4: supervised_run
	// =========================================================================
	t.Run("tier_4_supervised_run", func(t *testing.T) {
		if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomySupervisedRun)); err != nil {
			t.Fatal(err)
		}

		jogOp := assertExecuted(t, "manual_jog", map[string]any{"axis": "Z", "distance_mm": -1.0})
		waitRecordState(t, c, jogOp["id"].(string), "completed")

		homeOp := assertExecuted(t, "manual_home", nil)
		waitRecordState(t, c, homeOp["id"].(string), "completed")

		assertExecuted(t, "set_ext_vacuum", map[string]any{"enabled": true})
		assertExecuted(t, "set_ext_vacuum", map[string]any{"enabled": false})

		revID := makeProbeReview(t)
		assertExecuted(t, "run_general_probe", map[string]any{"review_id": revID})

		feedOv := assertExecuted(t, "set_feed_override", map[string]any{"percent": 120})
		if feedOv["observed_percent"] != float64(120) {
			t.Fatalf("unexpected feed override: %v", feedOv)
		}
		spindleOv := assertExecuted(t, "set_spindle_override", map[string]any{"percent": 95})
		if spindleOv["observed_percent"] != float64(95) {
			t.Fatalf("unexpected spindle override: %v", spindleOv)
		}
		// Reset overrides to 100% before subsequent probing tiers.
		assertExecuted(t, "set_feed_override", map[string]any{"percent": 100})
		assertExecuted(t, "set_spindle_override", map[string]any{"percent": 100})

		// Tool change still needs approval; MDI is blocked unless AllowMDI=true.
		assertApproval(t, "prepare_tool", map[string]any{"tool": 1})
		assertBlocked(t, "run_mdi", map[string]any{"command": "G90"})

		assertExecuted(t, "capture_visual_checkpoint", map[string]any{"stage": "mid_cut"})
		assertExecuted(t, "export_camcraft_context", nil)
	})

	// =========================================================================
	// Tier 5: autonomous_sim
	// =========================================================================
	t.Run("tier_5_autonomous_sim", func(t *testing.T) {
		if _, err := c.SetAutonomy(carvera.AutonomyPolicy{
			Level:             carvera.AutonomyFullSim,
			MaxAgentJogMM:     5.0,
			AllowFeedOverride: true,
			AllowMDI:          true,
		}); err != nil {
			t.Fatal(err)
		}

		jogOp := assertExecuted(t, "manual_jog", map[string]any{"axis": "Y", "distance_mm": 1.0, "feed_mm_min": 240})
		waitRecordState(t, c, jogOp["id"].(string), "completed")

		// Exceeding max_agent_jog_mm still gates to approval_required even in autonomous_sim.
		assertApproval(t, "manual_jog", map[string]any{"axis": "Y", "distance_mm": 9.0})

		homeOp := assertExecuted(t, "manual_home", nil)
		waitRecordState(t, c, homeOp["id"].(string), "completed")

		assertExecuted(t, "set_ext_vacuum", map[string]any{"enabled": true})
		assertExecuted(t, "set_ext_vacuum", map[string]any{"enabled": false})

		revID := makeProbeReview(t)
		assertExecuted(t, "run_general_probe", map[string]any{"review_id": revID})
		assertExecuted(t, "set_feed_override", map[string]any{"percent": 130})
		assertExecuted(t, "set_spindle_override", map[string]any{"percent": 110})

		mdiRes := assertExecuted(t, "run_mdi", map[string]any{"command": "G90"})
		if mdiRes["state"] != "completed" {
			t.Fatalf("expected completed MDI, got %v", mdiRes)
		}

		startOp := assertExecuted(t, "start_job", map[string]any{"job_id": jobID})
		waitRecordState(t, c, startOp["id"].(string), "completed")

		assertExecuted(t, "capture_visual_checkpoint", map[string]any{"stage": "completed"})
		assertExecuted(t, "export_camcraft_context", nil)

		// manual_ext executes cleanly against the simulator in autonomous_sim now that Simulation supports Manual.
		extRes := assertExecuted(t, "manual_ext", map[string]any{"enabled": true})
		if extRes["requested_action"] != "ext" {
			t.Fatalf("expected manual_ext requested_action=ext, got %v", extRes)
		}

		// Hardware-only tools pass autonomy gate in autonomous_sim and return controller-level errors cleanly.
		for _, hwCall := range []struct {
			name string
			args map[string]any
		}{
			{"manual_clear_alarm", nil},
			{"prepare_tool", map[string]any{"tool": 1}},
			{"calibrate_tool", map[string]any{"tool": 1}},
			{"run_jaw_sweep", map[string]any{"review_id": "nonexistent"}},
			{"probe_stock", map[string]any{"review_id": "nonexistent"}},
			{"set_g54", map[string]any{"measurement_id": "nonexistent"}},
			{"run_surface_map", map[string]any{"review_id": "nonexistent"}},
		} {
			tr, data := callTool(t, srv, hwCall.name, hwCall.args)
			if !tr.IsError || data["status"] == "autonomy_blocked" || data["status"] == "approval_required" {
				t.Fatalf("%s in autonomous_sim should pass autonomy gate and reach controller, got isError=%v data=%v", hwCall.name, tr.IsError, data)
			}
		}
	})
}

func TestMCPStdioAndEdgeCases(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	srv := mcp.NewServer(c, "")

	// 1. Streaming ServeStdio over io.Pipe exercising initialize, notifications, tools/list,
	//    resources/list, ALL 14 resources/read URIs, and tools/call.
	prIn, pwIn := io.Pipe()
	prOut, pwOut := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveDone := make(chan error, 1)
	go func() {
		err := srv.ServeStdio(ctx, prIn, pwOut)
		_ = pwOut.Close()
		serveDone <- err
	}()

	reader := bufio.NewReader(prOut)
	sendAndRecv := func(t *testing.T, rawLine string) rpcResp {
		t.Helper()
		if _, err := io.WriteString(pwIn, rawLine+"\n"); err != nil {
			t.Fatalf("write pipe: %v", err)
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read pipe: %v", err)
		}
		var resp rpcResp
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		return resp
	}

	// Handshake + notifications (notifications emit no output, followed by a ping to confirm ordering).
	initResp := sendAndRecv(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	if initResp.Error != nil || !strings.Contains(string(initResp.Result), `"cncdeck"`) {
		t.Fatalf("initialize failed: %+v", initResp)
	}
	if _, err := io.WriteString(pwIn,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"+
			`{"jsonrpc":"2.0","method":"notifications/cancelled"}`+"\n"+
			`{"jsonrpc":"2.0","method":"notifications/custom_unknown"}`+"\n"+
			`{"jsonrpc":"2.0","method":"ping"}`+"\n"+
			`{"jsonrpc":"2.0","method":"unknown/notification"}`+"\n",
	); err != nil {
		t.Fatal(err)
	}
	// Notification with an explicit ID produces an empty result object.
	notifWithID := sendAndRecv(t, `{"jsonrpc":"2.0","id":2,"method":"notifications/initialized"}`)
	if notifWithID.Error != nil {
		t.Fatalf("notifications/initialized with id failed: %+v", notifWithID.Error)
	}

	toolsResp := sendAndRecv(t, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if toolsResp.Error != nil {
		t.Fatalf("tools/list failed: %+v", toolsResp.Error)
	}

	resListResp := sendAndRecv(t, `{"jsonrpc":"2.0","id":4,"method":"resources/list"}`)
	if resListResp.Error != nil {
		t.Fatalf("resources/list failed: %+v", resListResp.Error)
	}
	var resList struct {
		Resources []struct {
			URI string `json:"uri"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(resListResp.Result, &resList); err != nil {
		t.Fatal(err)
	}
	if len(resList.Resources) != 18 {
		t.Fatalf("expected 18 MCP resources, got %d", len(resList.Resources))
	}
	for i, res := range resList.Resources {
		readResp := sendAndRecv(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"resources/read","params":{"uri":%q}}`, 100+i, res.URI))
		if readResp.Error != nil {
			t.Fatalf("resources/read %s failed: %+v", res.URI, readResp.Error)
		}
		if !strings.Contains(string(readResp.Result), res.URI) {
			t.Fatalf("resources/read %s missing uri in result: %s", res.URI, readResp.Result)
		}
	}

	// Protocol error edge cases over the same pipe.
	parseErr := sendAndRecv(t, `{malformed-json`)
	if parseErr.Error == nil || parseErr.Error.Code != -32700 {
		t.Fatalf("expected -32700 parse error, got %+v", parseErr)
	}
	invalidReq := sendAndRecv(t, `{"jsonrpc":"1.0","id":200,"method":"ping"}`)
	if invalidReq.Error == nil || invalidReq.Error.Code != -32600 {
		t.Fatalf("expected -32600 invalid request, got %+v", invalidReq)
	}
	unknownMethod := sendAndRecv(t, `{"jsonrpc":"2.0","id":201,"method":"does/not/exist"}`)
	if unknownMethod.Error == nil || unknownMethod.Error.Code != -32601 {
		t.Fatalf("expected -32601 method not found, got %+v", unknownMethod)
	}
	unknownTool := sendAndRecv(t, `{"jsonrpc":"2.0","id":202,"method":"tools/call","params":{"name":"nonexistent_tool","arguments":{}}}`)
	if unknownTool.Error == nil || unknownTool.Error.Code != -32602 {
		t.Fatalf("expected -32602 unknown tool, got %+v", unknownTool)
	}
	missingToolName := sendAndRecv(t, `{"jsonrpc":"2.0","id":203,"method":"tools/call","params":{"arguments":{}}}`)
	if missingToolName.Error == nil || missingToolName.Error.Code != -32602 {
		t.Fatalf("expected -32602 missing tool name, got %+v", missingToolName)
	}
	unknownResource := sendAndRecv(t, `{"jsonrpc":"2.0","id":204,"method":"resources/read","params":{"uri":"cncdeck://does-not-exist"}}`)
	if unknownResource.Error == nil || unknownResource.Error.Code != -32602 {
		t.Fatalf("expected -32602 unknown resource, got %+v", unknownResource)
	}
	missingResource := sendAndRecv(t, `{"jsonrpc":"2.0","id":205,"method":"resources/read","params":{}}`)
	if missingResource.Error == nil || missingResource.Error.Code != -32602 {
		t.Fatalf("expected -32602 missing resource uri, got %+v", missingResource)
	}

	_ = pwIn.Close()
	if err := <-serveDone; err != nil {
		t.Fatalf("ServeStdio returned error on clean EOF: %v", err)
	}

	// 2. Exercise read, plan, job-lifecycle, and validation error branches across all MCP tools.
	for _, readTool := range []struct {
		name string
		args map[string]any
	}{
		{"get_status", nil},
		{"get_status", map[string]any{"refresh": true}},
		{"get_readiness", nil},
		{"get_tools_state", nil},
		{"get_workspace", nil},
		{"list_tool_library", nil},
		{"get_autonomy", nil},
		{"list_approvals", nil},
		{"list_setup_sheets", nil},
		{"list_jobs", nil},
		{"list_workholding_presets", nil},
		{"list_flight_recordings", nil},
		{"list_fai_reports", nil},
		{"list_surface_maps", nil},
		{"get_vacuum_status", nil},
		{"get_telemetry", map[string]any{"limit": 10}},
		{"get_telemetry", map[string]any{"limit": 99999}},
	} {
		tr, _ := callTool(t, srv, readTool.name, readTool.args)
		if tr.IsError {
			t.Fatalf("%s(%v) unexpected error: %s", readTool.name, readTool.args, tr.Content[0].Text)
		}
	}

	// Prepare a job to exercise get_job, get_operation, job/op mismatch errors, and pause/resume/cancel.
	tr, prepOp := callTool(t, srv, "prepare_job", map[string]any{
		"name":    "edge.nc",
		"program": "G21\nG90\nG0 X10 Y10 Z10\nG1 Z-1 F120\nG1 X20 Y10 F300\n",
	})
	if tr.IsError {
		t.Fatalf("prepare_job failed: %s", tr.Content[0].Text)
	}
	jobID := prepOp["job_id"].(string)
	opID := prepOp["id"].(string)
	waitRecordState(t, c, opID, "completed")

	if tr, _ := callTool(t, srv, "get_job", map[string]any{"id": jobID}); tr.IsError {
		t.Fatalf("get_job valid failed: %s", tr.Content[0].Text)
	}
	if tr, _ := callTool(t, srv, "get_job", map[string]any{"id": opID}); !tr.IsError {
		t.Fatalf("get_job with operation ID should error")
	}
	if tr, _ := callTool(t, srv, "get_job", map[string]any{"id": "missing"}); !tr.IsError {
		t.Fatalf("get_job missing should error")
	}
	if tr, _ := callTool(t, srv, "get_operation", map[string]any{"id": opID}); tr.IsError {
		t.Fatalf("get_operation valid failed: %s", tr.Content[0].Text)
	}
	if tr, _ := callTool(t, srv, "get_operation", map[string]any{"id": jobID}); !tr.IsError {
		t.Fatalf("get_operation with job ID should error")
	}
	if tr, _ := callTool(t, srv, "get_operation", map[string]any{"id": "missing"}); !tr.IsError {
		t.Fatalf("get_operation missing should error")
	}

	// Invalid argument types, missing required fields, and error paths across tools.
	errorCalls := []struct {
		name string
		args map[string]any
	}{
		{"get_status", map[string]any{"refresh": "not-a-bool"}},
		{"list_approvals", map[string]any{"state": 123}},
		{"get_camera_snapshot", nil}, // unconfigured cameraURL
		{"capture_visual_checkpoint", map[string]any{"stage": "manual"}},
		{"inspect_gcode", map[string]any{"program": ""}},
		{"inspect_gcode", map[string]any{"program": 123}},
		{"preflight_machine", map[string]any{"program": "G1 X1 F100\n"}}, // no profile saved yet
		{"search_jaw_placements", map[string]any{"vise_id": "missing", "mode": "both", "stock_size_mm": []float64{50, 50, 10}}},
		{"review_jaw_sweep", map[string]any{"vise_id": "missing"}},
		{"review_stock_probe", map[string]any{}},
		{"review_stock_probe", map[string]any{"y_buffer_mm": 2.0}},
		{"review_job", map[string]any{"job_id": jobID}},
		{"delete_tool", map[string]any{}},
		{"delete_tool", map[string]any{"number": 0}},
		{"prepare_job", map[string]any{"name": "", "program": ""}},
		{"manual_jog", map[string]any{"axis": "Q", "distance_mm": 1.0}},
		{"manual_jog", map[string]any{"axis": "X", "distance_mm": 0.0}},
		{"manual_jog", map[string]any{"axis": 123}},
		{"manual_ext", map[string]any{}},
		{"prepare_tool", map[string]any{}},
		{"calibrate_tool", map[string]any{}},
		{"run_jaw_sweep", map[string]any{"review_id": ""}},
		{"probe_stock", map[string]any{"review_id": ""}},
		{"set_g54", map[string]any{"measurement_id": ""}},
		{"run_general_probe", map[string]any{"review_id": ""}},
		{"start_job", map[string]any{"job_id": ""}},
		{"set_feed_override", map[string]any{"percent": "fast"}},
		{"set_spindle_override", map[string]any{"percent": "fast"}},
		{"run_mdi", map[string]any{"command": ""}},
		{"pause_job", map[string]any{"job_id": "missing"}},
		{"resume_job", map[string]any{"job_id": "missing"}},
		{"cancel_job", map[string]any{"job_id": "missing"}},
		{"get_telemetry", map[string]any{"limit": 0}},
		{"get_flight_recording", map[string]any{"job_id": ""}},
		{"get_flight_recording", map[string]any{"job_id": "missing"}},
		{"get_probe_calibration", nil},
		{"simulate_cut", map[string]any{"program": ""}},
		{"simulate_cut", map[string]any{"program": "G1 X1 F100\n", "target_model_id": "missing"}},
		{"warp_gcode_with_surface_map", map[string]any{"surface_map_id": "", "program": ""}},
		{"warp_gcode_with_surface_map", map[string]any{"surface_map_id": "missing", "program": "G1 X1 F100\n"}},
		{"check_mesh_clearance", map[string]any{"program": ""}},
		{"check_mesh_clearance", map[string]any{"program": "G1 X1 F100\n", "tool": map[string]any{"diameter_mm": -1, "stickout_mm": 20, "holder_diameter_mm": 16, "holder_length_mm": 25}}},
		{"plan_job_restart", map[string]any{"target_line": 1}},
		{"plan_job_restart", map[string]any{"job_id": opID, "target_line": 1}},
		{"set_ext_vacuum", map[string]any{}},
		{"run_surface_map", map[string]any{"review_id": ""}},
		{"optimize_gcode_feeds", map[string]any{"gcode": ""}},
		{"optimize_gcode_feeds", map[string]any{"gcode": 123}},
		{"simulate_op2_flip", map[string]any{"op1_gcode": "", "op2_gcode": "G1 X1\n"}},
		{"simulate_op2_flip", map[string]any{"op1_gcode": "G1 X1\n", "op2_gcode": ""}},
		{"rotate_gcode_xy", map[string]any{"gcode": ""}},
		{"list_visual_checkpoints", map[string]any{"limit": 0}},
	}
	for _, ec := range errorCalls {
		tr, _ := callTool(t, srv, ec.name, ec.args)
		if !tr.IsError {
			t.Fatalf("expected tool error for %s(%v), got success: %s", ec.name, ec.args, tr.Content[0].Text)
		}
	}

	// Multi-mesh target_model_id in simulate_cut and tool_number in check_mesh_clearance.
	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           5,
		Name:             "HSS Engraver",
		Kind:             "engraver",
		DiameterMM:       3.175,
		FluteLengthMM:    8,
		StickoutMM:       20,
		Flutes:           1,
		TipAngleDeg:      60,
		HolderDiameterMM: 16,
		HolderLengthMM:   25,
		Material:         "hss",
	}); err != nil {
		t.Fatal(err)
	}
	stl := "solid multi\nfacet normal 0 0 1\n  outer loop\n    vertex 0 0 0\n    vertex 1 0 0\n    vertex 0 1 0\n  endloop\nendfacet\nendsolid multi\n"
	mod, err := c.WorkspaceModels().Import("multi.stl", []byte(stl), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.WorkspaceModels().SaveMesh(mod.ID, workspace.MeshData{
		Units:     "mm",
		Converter: "test",
		Meshes: []workspace.Mesh{
			mcpBoxMesh("b1", 10, 10, 0, 20, 20, 5),
			mcpBoxMesh("b2", 25, 10, 0, 35, 20, 5),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if tr, _ := callTool(t, srv, "simulate_cut", map[string]any{
		"program":         "G21 G90 G54\nT5 M6\nM3 S12000\nG0 Z10\nG0 X15 Y15\nG1 Z-1 F120\nG1 X30 Y15 F300\n",
		"resolution_mm":   2.0,
		"target_model_id": mod.ID,
	}); tr.IsError {
		t.Fatalf("simulate_cut multi-mesh failed: %s", tr.Content[0].Text)
	}
	if tr, _ := callTool(t, srv, "check_mesh_clearance", map[string]any{
		"program":     "G21 G90 G54\nG0 Z15\nG1 X15 Y15 F300\n",
		"tool_number": 5,
	}); tr.IsError {
		t.Fatalf("check_mesh_clearance with tool_number failed: %s", tr.Content[0].Text)
	}

	// 3. HandleHTTP edge cases & concurrent requests under -race.
	reqGet := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	wGet := httptest.NewRecorder()
	srv.HandleHTTP(wGet, reqGet)
	if wGet.Code != http.StatusMethodNotAllowed || wGet.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /mcp: got %d Allow=%q, want 405 POST", wGet.Code, wGet.Header().Get("Allow"))
	}

	reqNotif := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	wNotif := httptest.NewRecorder()
	srv.HandleHTTP(wNotif, reqNotif)
	if wNotif.Code != http.StatusAccepted {
		t.Fatalf("notification POST /mcp: got %d, want 202", wNotif.Code)
	}

	reqBad := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{bad-json`))
	wBad := httptest.NewRecorder()
	srv.HandleHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("malformed POST /mcp: got %d, want 400", wBad.Code)
	}

	httpSrv := httptest.NewServer(http.HandlerFunc(srv.HandleHTTP))
	defer httpSrv.Close()

	const concWorkers = 12
	var wg sync.WaitGroup
	errCh := make(chan error, concWorkers)
	payloads := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"cncdeck://status"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_status","arguments":{}}}`,
	}
	for i := 0; i < concWorkers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				body := payloads[(idx+j)%len(payloads)]
				resp, err := http.Post(httpSrv.URL, "application/json", strings.NewReader(body))
				if err != nil {
					errCh <- err
					return
				}
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					errCh <- fmt.Errorf("worker %d: status %d body %s", idx, resp.StatusCode, raw)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// 4. FetchCameraSnapshot edge cases.
	if _, _, err := mcp.FetchCameraSnapshot(context.Background(), "ftp://bad-scheme/img.jpg"); err == nil {
		t.Fatal("expected error for ftp:// camera URL")
	}
	edgeCam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status500":
			w.WriteHeader(http.StatusInternalServerError)
		case "/badct":
			w.Header().Set("Content-Type", ";;;invalid")
			w.WriteHeader(http.StatusOK)
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("hello"))
		case "/empty":
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
		case "/png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G'})
		case "/webp":
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("RIFF\x00\x00\x00\x00WEBP"))
		}
	}))
	defer edgeCam.Close()

	for _, badPath := range []string{"/status500", "/badct", "/text", "/empty"} {
		if _, _, err := mcp.FetchCameraSnapshot(context.Background(), edgeCam.URL+badPath); err == nil {
			t.Fatalf("FetchCameraSnapshot(%s) expected error", badPath)
		}
	}
	for _, good := range []struct {
		path string
		mime string
	}{
		{"/png", "image/png"},
		{"/webp", "image/webp"},
	} {
		data, ct, err := mcp.FetchCameraSnapshot(context.Background(), edgeCam.URL+good.path)
		if err != nil || ct != good.mime || len(data) == 0 {
			t.Fatalf("FetchCameraSnapshot(%s) = (%d bytes, %q, %v)", good.path, len(data), ct, err)
		}
	}

	// 5. ServeHTTPProxyStdio error & notification edge cases.
	proxyMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(raw), `"bad_json_rpc"`):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":11,"error":{"code":-32600,"message":"bad"}}`))
		case strings.Contains(string(raw), `"empty_500"`):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal daemon error"))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer proxyMock.Close()

	var proxyOut bytes.Buffer
	proxyIn := strings.Join([]string{
		`{"jsonrpc":"2.0","id":11,"method":"bad_json_rpc"}`,
		`{"jsonrpc":"2.0","id":12,"method":"empty_500"}`,
		`{"jsonrpc":"2.0","method":"empty_500"}`,
	}, "\n") + "\n"
	if err := mcp.ServeHTTPProxyStdio(context.Background(), proxyMock.URL, "", strings.NewReader(proxyIn), &proxyOut); err != nil {
		t.Fatalf("ServeHTTPProxyStdio error cases failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(proxyOut.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `-32600`) || !strings.Contains(lines[1], `HTTP 500`) {
		t.Fatalf("unexpected proxy output:\n%s", proxyOut.String())
	}

	// Closed URL tests connection error path in proxyOneMessage.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()
	proxyOut.Reset()
	if err := mcp.ServeHTTPProxyStdio(context.Background(), closedURL, "", strings.NewReader(
		`{"jsonrpc":"2.0","id":13,"method":"ping"}`+"\n"+`{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n",
	), &proxyOut); err != nil {
		t.Fatalf("ServeHTTPProxyStdio closed server failed: %v", err)
	}
	if !strings.Contains(proxyOut.String(), "daemon request failed") {
		t.Fatalf("expected daemon request failed error in proxy output: %s", proxyOut.String())
	}

	// Additional tool coverage: plan_job_restart from stored job_id, preflight_machine with saved profile,
	// simAxisLimits with profile, pause/resume/cancel on a live running job, and moonshot alias fields.
	if cfg, err := c.BackupConfiguration(context.Background()); err == nil {
		if _, err := c.SaveProfile(context.Background(), cfg.ID); err == nil {
			if tr, _ := callTool(t, srv, "preflight_machine", map[string]any{"program": "G21\nG90\nG1 X5 F200\n"}); tr.IsError {
				t.Fatalf("preflight_machine with saved profile failed: %s", tr.Content[0].Text)
			}
			// Exercise simAxisLimits with saved profile via manual_jog in autonomous_sim.
			if _, err := c.SetAutonomy(carvera.AutonomyPolicy{Level: carvera.AutonomyFullSim, MaxAgentJogMM: 5}); err == nil {
				if tr, jog := callTool(t, srv, "manual_jog", map[string]any{"axis": "X", "distance_mm": 0.5}); !tr.IsError && jog["id"] != nil {
					waitRecordState(t, c, jog["id"].(string), "completed")
				}
			}
		}
	}
	if tr, _ := callTool(t, srv, "plan_job_restart", map[string]any{
		"job_id":             jobID,
		"target_line":        5,
		"clearance_z_mm":     8.0,
		"plunge_feed_mm_min": 80.0,
	}); tr.IsError {
		t.Fatalf("plan_job_restart from stored job_id failed: %s", tr.Content[0].Text)
	}
	if tr, _ := callTool(t, srv, "optimize_gcode_feeds", map[string]any{
		"program":               "G21 G90 G54\nM3 S12000\nG0 Z10\nG0 X20 Y20\nG1 Z-1 F120\nG1 X40 Y20 F500\n",
		"resolution_mm":         2.0,
		"max_force_n":           20.0,
		"max_power_w":           150.0,
		"corner_engagement_deg": 95.0,
		"tools":                 map[string]any{"1": map[string]any{"number": 1, "kind": "endmill", "diameter_mm": 6, "flute_length_mm": 18, "stickout_mm": 25, "flutes": 2}},
	}); tr.IsError {
		t.Fatalf("optimize_gcode_feeds alias fields failed: %s", tr.Content[0].Text)
	}

	// Pause, resume, and cancel a running simulator job via MCP tools.
	slowSim := openSim(t, simulator.Faults{JobDuration: 2 * time.Second})
	if _, err := slowSim.SetAutonomy(carvera.AutonomyPolicy{Level: carvera.AutonomyFullSim, MaxAgentJogMM: 5}); err != nil {
		t.Fatal(err)
	}
	slowSrv := mcp.NewServer(slowSim, "")
	trSlow, slowPrep := callTool(t, slowSrv, "prepare_job", map[string]any{"name": "slow.nc", "program": "G21\nG90\nG1 X1 F100\n"})
	if trSlow.IsError {
		t.Fatalf("slow prepare_job failed: %s", trSlow.Content[0].Text)
	}
	waitRecordState(t, slowSim, slowPrep["id"].(string), "completed")
	slowJobID := slowPrep["job_id"].(string)
	if trStart, _ := callTool(t, slowSrv, "start_job", map[string]any{"job_id": slowJobID}); trStart.IsError {
		t.Fatalf("slow start_job failed: %s", trStart.Content[0].Text)
	}
	waitRecordState(t, slowSim, slowJobID, "running")
	if trP, _ := callTool(t, slowSrv, "pause_job", map[string]any{"job_id": slowJobID}); trP.IsError {
		t.Fatalf("pause_job failed: %s", trP.Content[0].Text)
	}
	if trR, _ := callTool(t, slowSrv, "resume_job", map[string]any{"job_id": slowJobID}); trR.IsError {
		t.Fatalf("resume_job failed: %s", trR.Content[0].Text)
	}
	if trC, _ := callTool(t, slowSrv, "cancel_job", map[string]any{"job_id": slowJobID}); trC.IsError {
		t.Fatalf("cancel_job failed: %s", trC.Content[0].Text)
	}

	// Verify canceled context returns context.Canceled cleanly in ServeStdio.
	cancelCtx, doCancel := context.WithCancel(context.Background())
	doCancel()
	if err := srv.ServeStdio(cancelCtx, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), io.Discard); err == nil {
		t.Fatal("expected error from ServeStdio with canceled context")
	}
	_ = os.ErrNotExist
	_ = time.Second
}
