package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/api"
	"cncdeck/carvera"
	"cncdeck/mcp"
	"cncdeck/simulator"
)

func openSim(t *testing.T, faults simulator.Faults) *carvera.Controller {
	t.Helper()
	dir := t.TempDir()
	c, err := carvera.Open(context.Background(), carvera.Config{
		PollInterval:           time.Hour,
		Database:               filepath.Join(dir, "state.db"),
		ConfigurationDirectory: filepath.Join(dir, "cfg"),
		FirmwareDirectory:      filepath.Join(dir, "fw"),
		ModelDirectory:         filepath.Join(dir, "models"),
		SimulatorFaults:        faults,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type toolResult struct {
	Content []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Data     string `json:"data"`
		MimeType string `json:"mimeType"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

func callStdio(t *testing.T, srv *mcp.Server, requests ...map[string]any) []rpcResp {
	t.Helper()
	var in bytes.Buffer
	for _, r := range requests {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		in.Write(b)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), &in, &out); err != nil {
		t.Fatal(err)
	}
	var responses []rpcResp
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp rpcResp
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("failed decoding response %q: %v", line, err)
		}
		responses = append(responses, resp)
	}
	return responses
}

func callTool(t *testing.T, srv *mcp.Server, name string, args map[string]any) (toolResult, map[string]any) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	resps := callStdio(t, srv, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	if len(resps) != 1 {
		t.Fatalf("expected 1 response for %s, got %d", name, len(resps))
	}
	if resps[0].Error != nil {
		t.Fatalf("unexpected RPC error calling %s: %+v", name, resps[0].Error)
	}
	var tr toolResult
	if err := json.Unmarshal(resps[0].Result, &tr); err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if len(tr.Content) > 0 && tr.Content[0].Type == "text" {
		_ = json.Unmarshal([]byte(tr.Content[0].Text), &parsed)
	}
	return tr, parsed
}

func waitRecordState(t *testing.T, c *carvera.Controller, id, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := c.Record(id)
		if err == nil && rec.State == want {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	rec, _ := c.Record(id)
	t.Fatalf("record %s did not reach %q (got %q, err=%q)", id, want, rec.State, rec.Error)
}

func TestMCPHandshakeToolsAndResources(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	srv := mcp.NewServer(c, "")

	resps := callStdio(t, srv,
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-03-26"}},
		map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"},
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "initialize", "params": map[string]any{"protocolVersion": "2024-11-05"}},
		map[string]any{"jsonrpc": "2.0", "id": 3, "method": "ping"},
		map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/list"},
		map[string]any{"jsonrpc": "2.0", "id": 5, "method": "resources/list"},
	)
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses (notification produces none), got %d", len(resps))
	}
	if !strings.Contains(string(resps[0].Result), `"2025-03-26"`) {
		t.Fatalf("unexpected current protocol response: %s", resps[0].Result)
	}
	if !strings.Contains(string(resps[1].Result), `"2024-11-05"`) {
		t.Fatalf("unexpected fallback protocol response: %s", resps[1].Result)
	}
	if resps[2].Error != nil {
		t.Fatalf("ping failed: %+v", resps[2].Error)
	}

	var toolList struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resps[3].Result, &toolList); err != nil {
		t.Fatal(err)
	}
	toolNames := map[string]bool{}
	for _, td := range toolList.Tools {
		toolNames[td.Name] = true
		if td.InputSchema["type"] != "object" {
			t.Fatalf("tool %s missing object inputSchema", td.Name)
		}
	}
	requiredTools := []string{
		"get_status", "get_readiness", "get_tools_state", "get_workspace", "list_tool_library",
		"get_autonomy", "list_approvals", "list_setup_sheets", "list_jobs", "get_job", "get_operation", "get_camera_snapshot",
		"inspect_gcode", "preflight_workspace", "preflight_machine", "search_jaw_placements",
		"review_jaw_sweep", "review_stock_probe", "review_general_probe", "review_job",
		"upsert_tool", "delete_tool", "save_setup_sheet", "update_setup_operation", "prepare_job",
		"manual_jog", "manual_home", "manual_clear_alarm", "manual_ext",
		"prepare_tool", "calibrate_tool", "run_jaw_sweep", "probe_stock", "set_g54", "run_general_probe",
		"start_job", "set_feed_override", "set_spindle_override", "run_mdi",
		"halt_machine", "pause_job", "resume_job", "cancel_job",
	}
	for _, name := range requiredTools {
		if !toolNames[name] {
			t.Fatalf("missing expected MCP tool %q", name)
		}
	}

	var resList struct {
		Resources []struct {
			URI string `json:"uri"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(resps[4].Result, &resList); err != nil {
		t.Fatal(err)
	}
	expectedURIs := []string{
		"cncdeck://status",
		"cncdeck://readiness",
		"cncdeck://workspace",
		"cncdeck://tool-library",
		"cncdeck://autonomy",
		"cncdeck://approvals",
		"cncdeck://setup-sheets",
		"cncdeck://jobs",
		"cncdeck://vacuum",
		"cncdeck://telemetry",
		"cncdeck://fai-plans",
		"cncdeck://fai-reports",
		"cncdeck://surface-maps",
		"cncdeck://camcraft/context",
		"cncdeck://vision/checkpoints",
		"cncdeck://calibrations",
		"cncdeck://twin/fingerprint",
		"cncdeck://twin/shadow",
	}
	if len(resList.Resources) != len(expectedURIs) {
		t.Fatalf("expected %d resources, got %d", len(expectedURIs), len(resList.Resources))
	}
	for _, uri := range expectedURIs {
		r := callStdio(t, srv, map[string]any{
			"jsonrpc": "2.0",
			"id":      10,
			"method":  "resources/read",
			"params":  map[string]any{"uri": uri},
		})
		if len(r) != 1 || r[0].Error != nil {
			t.Fatalf("resources/read %s failed: %+v", uri, r)
		}
		var out struct {
			Contents []struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"contents"`
		}
		if err := json.Unmarshal(r[0].Result, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Contents) != 1 || out.Contents[0].URI != uri || !json.Valid([]byte(out.Contents[0].Text)) {
			t.Fatalf("invalid resource content for %s: %+v", uri, out)
		}
	}
}

func TestMCPAutonomyObserveProposeSupervisedAndFullSim(t *testing.T) {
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
	srv := mcp.NewServer(c, "")

	// 1. Observe mode: read/plan allowed, uploads & motion blocked.
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyObserve)); err != nil {
		t.Fatal(err)
	}
	tr, data := callTool(t, srv, "inspect_gcode", map[string]any{"program": "G21\nG90\nG1 X10 F300\n"})
	if tr.IsError || data["motion_blocks"] == nil {
		t.Fatalf("inspect_gcode should work in observe mode: %+v %s", tr.IsError, tr.Content[0].Text)
	}
	tr, data = callTool(t, srv, "prepare_job", map[string]any{"name": "a.nc", "program": "G1 X1\n"})
	if !tr.IsError || data["status"] != "autonomy_blocked" {
		t.Fatalf("prepare_job should be blocked in observe mode: %+v %v", tr.IsError, data)
	}
	tr, data = callTool(t, srv, "manual_jog", map[string]any{"axis": "X", "distance_mm": 1.0})
	if !tr.IsError || data["status"] != "autonomy_blocked" {
		t.Fatalf("manual_jog should be blocked in observe mode: %+v %v", tr.IsError, data)
	}
	// Verify halt_machine remains available in observe mode on a dedicated simulator instance.
	haltSim := openSim(t, simulator.Faults{})
	if _, err := haltSim.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyObserve)); err != nil {
		t.Fatal(err)
	}
	tr, _ = callTool(t, mcp.NewServer(haltSim, ""), "halt_machine", nil)
	if tr.IsError {
		t.Fatalf("halt_machine must remain available in observe mode: %s", tr.Content[0].Text)
	}

	// 2. Propose mode: uploads work; motion/override auto-create pending proposals.
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
		t.Fatal(err)
	}
	tr, data = callTool(t, srv, "manual_jog", map[string]any{"axis": "X", "distance_mm": 2.0})
	if tr.IsError || data["status"] != "approval_required" {
		t.Fatalf("manual_jog should return approval_required in propose mode: isError=%v data=%v", tr.IsError, data)
	}
	propMap, ok := data["proposal"].(map[string]any)
	if !ok || propMap["id"] == "" || propMap["kind"] != "manual_jog" {
		t.Fatalf("expected manual_jog proposal, got %v", data["proposal"])
	}

	tr, data = callTool(t, srv, "set_feed_override", map[string]any{"percent": 110})
	if tr.IsError || data["status"] != "approval_required" {
		t.Fatalf("set_feed_override should create proposal in propose mode: %v", data)
	}

	// Verify proposals appear in list_approvals.
	tr, _ = callTool(t, srv, "list_approvals", map[string]any{"state": "pending"})
	if tr.IsError || !strings.Contains(tr.Content[0].Text, `"manual_jog"`) {
		t.Fatalf("expected pending manual_jog in list_approvals: %s", tr.Content[0].Text)
	}

	// 3. Supervised probe mode:
	//    - jog within max_agent_jog_mm (2.0 <= 3.0) executes directly on simulator
	//    - jog exceeding max_agent_jog_mm (4.0 > 3.0) creates approval proposal
	//    - general probe executes directly
	//    - start_job still requires approval
	if _, err := c.SetAutonomy(carvera.AutonomyPolicy{
		Level:         carvera.AutonomySupervisedProbe,
		MaxAgentJogMM: 3.0,
	}); err != nil {
		t.Fatal(err)
	}

	tr, data = callTool(t, srv, "manual_jog", map[string]any{"axis": "X", "distance_mm": 4.0})
	if tr.IsError || data["status"] != "approval_required" {
		t.Fatalf("jog exceeding max_agent_jog_mm must require approval: isError=%v data=%v", tr.IsError, data)
	}

	tr, data = callTool(t, srv, "manual_jog", map[string]any{"axis": "X", "distance_mm": 1.5})
	if tr.IsError || data["id"] == nil {
		t.Fatalf("small jog in supervised_probe should execute directly: isError=%v text=%s", tr.IsError, tr.Content[0].Text)
	}
	waitRecordState(t, c, data["id"].(string), "completed")

	tr, rev := callTool(t, srv, "review_general_probe", map[string]any{
		"routine":            "z_surface",
		"wcs":                "G54",
		"set_origin":         true,
		"search_distance_mm": 10,
		"clearance_mm":       5,
	})
	if tr.IsError || rev["id"] == nil {
		t.Fatalf("review_general_probe failed: %s", tr.Content[0].Text)
	}
	tr, probeRes := callTool(t, srv, "run_general_probe", map[string]any{"review_id": rev["id"]})
	if tr.IsError || probeRes["state"] != "completed" {
		t.Fatalf("run_general_probe failed in supervised_probe: %s", tr.Content[0].Text)
	}

	// Prepare a job and verify start_job still asks for approval in supervised_probe.
	tr, prepOp := callTool(t, srv, "prepare_job", map[string]any{"name": "sim.nc", "program": "G21\nG90\nG1 X1 F300\n"})
	if tr.IsError || prepOp["id"] == nil || prepOp["job_id"] == nil {
		t.Fatalf("prepare_job failed: %s", tr.Content[0].Text)
	}
	jobID := prepOp["job_id"].(string)
	waitRecordState(t, c, prepOp["id"].(string), "completed")

	tr, data = callTool(t, srv, "start_job", map[string]any{"job_id": jobID})
	if tr.IsError || data["status"] != "approval_required" {
		t.Fatalf("start_job should require approval in supervised_probe: isError=%v data=%v", tr.IsError, data)
	}

	// 4. autonomous_sim mode: home, start_job, feed override, and MDI execute directly!
	if _, err := c.SetAutonomy(carvera.AutonomyPolicy{
		Level:             carvera.AutonomyFullSim,
		MaxAgentJogMM:     5.0,
		AllowFeedOverride: true,
		AllowMDI:          true,
	}); err != nil {
		t.Fatal(err)
	}

	tr, homeOp := callTool(t, srv, "manual_home", nil)
	if tr.IsError || homeOp["id"] == nil {
		t.Fatalf("manual_home failed in autonomous_sim: %s", tr.Content[0].Text)
	}
	waitRecordState(t, c, homeOp["id"].(string), "completed")

	tr, ov := callTool(t, srv, "set_feed_override", map[string]any{"percent": 125})
	if tr.IsError || ov["observed_percent"] != float64(125) {
		t.Fatalf("set_feed_override failed in autonomous_sim: %s", tr.Content[0].Text)
	}

	tr, mdi := callTool(t, srv, "run_mdi", map[string]any{"command": "G90"})
	if tr.IsError || mdi["state"] != "completed" {
		t.Fatalf("run_mdi failed in autonomous_sim: %s", tr.Content[0].Text)
	}

	tr, startOp := callTool(t, srv, "start_job", map[string]any{"job_id": jobID})
	if tr.IsError || startOp["id"] == nil {
		t.Fatalf("start_job failed in autonomous_sim: %s", tr.Content[0].Text)
	}
	waitRecordState(t, c, startOp["id"].(string), "completed")
}

func TestMCPPlanningToolsAndCameraSnapshot(t *testing.T) {
	c := openSim(t, simulator.Faults{})

	jpegBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	}))
	defer camSrv.Close()

	srv := mcp.NewServer(c, camSrv.URL)

	// Upsert a tool and run preflight_workspace with tool library enabled by default.
	tr, toolDef := callTool(t, srv, "upsert_tool", map[string]any{
		"number":             1,
		"name":               "6mm Endmill",
		"kind":               "endmill",
		"diameter_mm":        6,
		"flute_length_mm":    18,
		"stickout_mm":        28,
		"flutes":             3,
		"holder_diameter_mm": 16,
		"holder_length_mm":   35,
	})
	if tr.IsError || toolDef["number"] != float64(1) {
		t.Fatalf("upsert_tool failed: %s", tr.Content[0].Text)
	}

	tr, pf := callTool(t, srv, "preflight_workspace", map[string]any{
		"program":     "G21\nG90\nG54\nG0 Z15\nG0 X10 Y10\nG1 Z2 F200\nG1 X20 Y10 F300\nG0 Z15\n",
		"tool_number": 1,
	})
	if tr.IsError || pf["move_clearance"] == nil {
		t.Fatalf("preflight_workspace failed: %s", tr.Content[0].Text)
	}
	mc, _ := pf["move_clearance"].(map[string]any)
	if mc["assumed_tool"] == nil {
		t.Fatalf("expected assumed_tool from tool library in preflight_workspace: %s", tr.Content[0].Text)
	}

	// Save and update a setup sheet.
	tr, sheet := callTool(t, srv, "save_setup_sheet", map[string]any{
		"name": "Test Sheet",
		"operations": []map[string]any{
			{"id": "op-a", "name": "Op 1", "wcs": "G54", "required_tools": []int{1}},
		},
	})
	if tr.IsError || sheet["id"] == nil {
		t.Fatalf("save_setup_sheet failed: %s", tr.Content[0].Text)
	}
	tr, updated := callTool(t, srv, "update_setup_operation", map[string]any{
		"sheet_id":     sheet["id"],
		"operation_id": "op-a",
		"status":       "in_progress",
		"notes":        "Running",
	})
	if tr.IsError || updated["id"] != sheet["id"] {
		t.Fatalf("update_setup_operation failed: %s", tr.Content[0].Text)
	}

	// Delete custom tool.
	tr, del := callTool(t, srv, "delete_tool", map[string]any{"number": 1})
	if tr.IsError || del["deleted"] != true {
		t.Fatalf("delete_tool failed: %s", tr.Content[0].Text)
	}

	// Camera snapshot returns MCP image content block.
	tr, _ = callTool(t, srv, "get_camera_snapshot", nil)
	if tr.IsError || len(tr.Content) != 1 || tr.Content[0].Type != "image" || tr.Content[0].MimeType != "image/jpeg" {
		t.Fatalf("unexpected camera snapshot result: %+v", tr)
	}
	decoded, err := base64.StdEncoding.DecodeString(tr.Content[0].Data)
	if err != nil || !bytes.Equal(decoded, jpegBytes) {
		t.Fatalf("camera image payload mismatch: err=%v len=%d", err, len(decoded))
	}
}

func TestMCPHTTPProxyStdio(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	httpSrv := httptest.NewServer((api.Server{
		Machine: c,
		Token:   "secret-mcp-token",
	}).Handler())
	defer httpSrv.Close()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_autonomy","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"cncdeck://tool-library"}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	err := mcp.ServeHTTPProxyStdio(context.Background(), httpSrv.URL, "secret-mcp-token", strings.NewReader(input), &out)
	if err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 proxy response lines (notification omitted), got %d: %q", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("unexpected proxy initialize response: %s", lines[0])
	}
	var autonomyResp rpcResp
	if err := json.Unmarshal([]byte(lines[1]), &autonomyResp); err != nil {
		t.Fatal(err)
	}
	var autonomyResult toolResult
	if err := json.Unmarshal(autonomyResp.Result, &autonomyResult); err != nil || len(autonomyResult.Content) == 0 {
		t.Fatalf("unexpected proxy get_autonomy response: %s", lines[1])
	}
	if !strings.Contains(autonomyResult.Content[0].Text, `"propose"`) {
		t.Fatalf("expected propose autonomy level, got: %s", autonomyResult.Content[0].Text)
	}
	if !strings.Contains(lines[2], `cncdeck://tool-library`) {
		t.Fatalf("unexpected proxy resources/read response: %s", lines[2])
	}

	// Verify bad token returns a JSON-RPC error cleanly over stdio.
	var badOut bytes.Buffer
	err = mcp.ServeHTTPProxyStdio(context.Background(), httpSrv.URL, "wrong-token", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"ping"}`+"\n"), &badOut)
	if err != nil {
		t.Fatal(err)
	}
	var badResp rpcResp
	if err := json.Unmarshal(bytes.TrimSpace(badOut.Bytes()), &badResp); err != nil {
		t.Fatalf("invalid error JSON from proxy: %q (%v)", badOut.String(), err)
	}
	if badResp.Error == nil || !strings.Contains(badResp.Error.Message, "401") {
		t.Fatalf("expected HTTP 401 JSON-RPC error, got %+v", badResp)
	}
}
