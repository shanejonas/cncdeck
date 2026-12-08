package mcp_test

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/mcp"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func mcpBoxMesh(name string, minX, minY, minZ, maxX, maxY, maxZ float64) workspace.Mesh {
	return workspace.Mesh{
		Name: name,
		Positions: []float64{
			minX, minY, minZ,
			maxX, minY, minZ,
			maxX, maxY, minZ,
			minX, maxY, minZ,
			minX, minY, maxZ,
			maxX, minY, maxZ,
			maxX, maxY, maxZ,
			minX, maxY, maxZ,
		},
		Indices: []uint32{
			4, 5, 6, 4, 6, 7,
			0, 2, 1, 0, 3, 2,
			0, 1, 5, 0, 5, 4,
			3, 7, 6, 3, 6, 2,
			0, 4, 7, 0, 7, 3,
			1, 2, 6, 1, 6, 5,
		},
	}
}

func importMCPTestModelMesh(t *testing.T, c *carvera.Controller, name string, mesh workspace.Mesh) string {
	t.Helper()
	stl := "solid " + name + "\n" +
		"facet normal 0 0 1\n" +
		"  outer loop\n" +
		"    vertex 0 0 0\n" +
		"    vertex 1 0 0\n" +
		"    vertex 0 1 0\n" +
		"  endloop\n" +
		"endfacet\n" +
		"endsolid " + name + "\n"
	cache := c.WorkspaceModels()
	model, err := cache.Import(name+".stl", []byte(stl), "", "")
	if err != nil {
		t.Fatalf("Import test model: %v", err)
	}
	_, err = cache.SaveMesh(model.ID, workspace.MeshData{
		Units:     "mm",
		Converter: "test",
		Meshes:    []workspace.Mesh{mesh},
	})
	if err != nil {
		t.Fatalf("SaveMesh test model: %v", err)
	}
	return model.ID
}

func TestMCPPillarToolAndResourceRegistration(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	srv := mcp.NewServer(c, "")

	resps := callStdio(t, srv,
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"},
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "resources/list"},
	)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}

	var toolList struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resps[0].Result, &toolList); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, td := range toolList.Tools {
		names[td.Name] = true
		if td.InputSchema["type"] != "object" {
			t.Fatalf("tool %s missing object inputSchema", td.Name)
		}
	}

	expectedPillarTools := []string{
		"get_vacuum_status", "get_telemetry", "list_flight_recordings", "get_flight_recording",
		"simulate_cut",
		"get_probe_calibration", "list_fai_reports", "list_surface_maps", "review_surface_map", "warp_gcode_with_surface_map",
		"list_workholding_presets", "check_mesh_clearance",
		"plan_job_restart",
		"set_vacuum_policy", "set_ext_vacuum", "set_watchdog_policy",
		"calibrate_probe", "probe_stock_angle", "run_fai_plan", "run_surface_map",
	}
	for _, want := range expectedPillarTools {
		if !names[want] {
			t.Fatalf("missing pillar MCP tool %q", want)
		}
	}

	pillarURIs := []string{
		"cncdeck://vacuum",
		"cncdeck://telemetry",
		"cncdeck://fai-reports",
		"cncdeck://surface-maps",
	}
	for _, uri := range pillarURIs {
		r := callStdio(t, srv, map[string]any{
			"jsonrpc": "2.0",
			"id":      10,
			"method":  "resources/read",
			"params":  map[string]any{"uri": uri},
		})
		if len(r) != 1 || r[0].Error != nil {
			t.Fatalf("resources/read %s failed: %+v", uri, r)
		}
	}
}

func TestMCPPillarAutonomyGatingAndProposals(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	srv := mcp.NewServer(c, "")

	actCases := []struct {
		tool string
		args map[string]any
		kind string
	}{
		{"set_vacuum_policy", map[string]any{"auto_ext": true, "cooldown_seconds": 10}, "set_vacuum_policy"},
		{"set_ext_vacuum", map[string]any{"enabled": true}, "set_ext_vacuum"},
		{"set_watchdog_policy", map[string]any{"enabled": true, "action": "alert"}, "set_watchdog_policy"},
		{"calibrate_probe", map[string]any{"reference_kind": "ring", "known_x_mm": 20.0}, "calibrate_probe"},
		{"probe_stock_angle", map[string]any{"edge": "front_y", "span_mm": 20.0}, "probe_stock_angle"},
		{"run_fai_plan", map[string]any{"name": "FAI 1", "features": []map[string]any{{"name": "Z", "kind": "surface_z", "nominal_mm": 0}}}, "run_fai_plan"},
		{"run_surface_map", map[string]any{"review_id": "rev-123"}, "run_surface_map"},
	}

	// 1. Observe mode: all act/configure tools are blocked; read tools succeed.
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyObserve)); err != nil {
		t.Fatal(err)
	}
	tr, _ := callTool(t, srv, "get_vacuum_status", nil)
	if tr.IsError {
		t.Fatalf("get_vacuum_status should work in observe mode: %s", tr.Content[0].Text)
	}
	for _, tc := range actCases {
		tr, data := callTool(t, srv, tc.tool, tc.args)
		if !tr.IsError || data["status"] != "autonomy_blocked" {
			t.Fatalf("%s should be autonomy_blocked in observe mode, got isError=%v data=%v", tc.tool, tr.IsError, data)
		}
	}

	// 2. Propose mode: all act/configure tools return approval_required and auto-create pending proposals.
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range actCases {
		tr, data := callTool(t, srv, tc.tool, tc.args)
		if tr.IsError || data["status"] != "approval_required" {
			t.Fatalf("%s should return approval_required in propose mode, got isError=%v data=%v", tc.tool, tr.IsError, data)
		}
		prop, _ := data["proposal"].(map[string]any)
		if prop["kind"] != tc.kind || prop["id"] == "" {
			t.Fatalf("%s created unexpected proposal: %+v", tc.tool, prop)
		}
	}
}

func TestMCPPillarVacuumTelemetrySimWorkholdingAndRestart(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	if _, err := c.SetAutonomy(carvera.AutonomyPolicy{
		Level:             carvera.AutonomyFullSim,
		MaxAgentJogMM:     10,
		AllowFeedOverride: true,
		AllowMDI:          true,
	}); err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(c, "")

	// Pillar 1: set_vacuum_policy, set_ext_vacuum, get_vacuum_status.
	tr, pol := callTool(t, srv, "set_vacuum_policy", map[string]any{
		"auto_ext":                 true,
		"cooldown_seconds":         12,
		"pause_during_tool_change": true,
		"power_percent":            100,
	})
	if tr.IsError || pol["auto_ext"] != true {
		t.Fatalf("set_vacuum_policy failed: %s", tr.Content[0].Text)
	}

	tr, extRes := callTool(t, srv, "set_ext_vacuum", map[string]any{"enabled": true})
	if tr.IsError || extRes["ext_on"] != true {
		t.Fatalf("set_ext_vacuum(true) failed: %s", tr.Content[0].Text)
	}
	tr, vacStat := callTool(t, srv, "get_vacuum_status", nil)
	if tr.IsError || vacStat["ext_on"] != true {
		t.Fatalf("get_vacuum_status failed: %s", tr.Content[0].Text)
	}

	// Pillar 1: set_watchdog_policy, get_telemetry, flight recordings.
	tr, wdPol := callTool(t, srv, "set_watchdog_policy", map[string]any{
		"enabled":             true,
		"rpm_droop_percent":   25,
		"min_target_rpm":      3000,
		"consecutive_samples": 2,
		"max_spindle_temp_c":  65,
		"action":              "alert",
	})
	if tr.IsError || wdPol["action"] != "alert" {
		t.Fatalf("set_watchdog_policy failed: %s", tr.Content[0].Text)
	}

	c.BeginFlightRecording("mcp-job-1", "demo.nc")
	c.RecordTelemetrySample(carvera.TelemetrySample{
		At:         time.Now().UTC(),
		State:      "Run",
		TargetRPM:  12000,
		SpindleRPM: 11800,
	})
	if _, err := c.FinishFlightRecording("mcp-job-1"); err != nil {
		t.Fatal(err)
	}

	tr, tel := callTool(t, srv, "get_telemetry", map[string]any{"limit": 10})
	if tr.IsError || tel["samples"] == nil || tel["watchdog"] == nil {
		t.Fatalf("get_telemetry failed: %s", tr.Content[0].Text)
	}
	tr, _ = callTool(t, srv, "list_flight_recordings", nil)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, `"mcp-job-1"`) {
		t.Fatalf("list_flight_recordings failed: %s", tr.Content[0].Text)
	}
	tr, rec := callTool(t, srv, "get_flight_recording", map[string]any{"job_id": "mcp-job-1"})
	if tr.IsError || rec["job_id"] != "mcp-job-1" {
		t.Fatalf("get_flight_recording failed: %s", tr.Content[0].Text)
	}

	// Pillar 2: simulate_cut with tool library + cached CAD target_model_id.
	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           1,
		Name:             "3.175mm Endmill",
		Kind:             "endmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12,
		StickoutMM:       22,
		Flutes:           2,
		HolderDiameterMM: 16,
		HolderLengthMM:   30,
	}); err != nil {
		t.Fatal(err)
	}
	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	targetID := importMCPTestModelMesh(t, c, "part-cad", mcpBoxMesh("part", -60, -40, 0, 60, 40, 19.0))
	prog := "G21 G90 G54\nT1 M6\nM3 S12000\nG0 Z10\nG0 X20 Y20\nG1 Z-1 F120\nG1 X50 Y20 F350\nG0 Z10\nM5\n"
	tr, simOut := callTool(t, srv, "simulate_cut", map[string]any{
		"program":         prog,
		"material":        "aluminum_6061",
		"resolution_mm":   1.5,
		"target_model_id": targetID,
		"target_pose":     setup.Stock.Pose,
		"tolerance_mm":    0.1,
	})
	if tr.IsError {
		t.Fatalf("simulate_cut failed: %s", tr.Content[0].Text)
	}
	if rv, _ := simOut["removed_volume_mm3"].(float64); rv <= 0 {
		t.Fatalf("expected removed_volume_mm3 > 0, got %v", simOut["removed_volume_mm3"])
	}
	if simOut["cad_diff"] == nil {
		t.Fatalf("expected cad_diff in simulate_cut output")
	}

	// Pillar 4: list_workholding_presets & check_mesh_clearance.
	tr, _ = callTool(t, srv, "list_workholding_presets", nil)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, `"smw_toe_clamp"`) {
		t.Fatalf("list_workholding_presets failed: %s", tr.Content[0].Text)
	}

	clampID := importMCPTestModelMesh(t, c, "clamp", mcpBoxMesh("clamp", -10, -10, 0, 10, 10, 15))
	clampPos := setup.WorkOrigin.Apply(workspace.Vec3{30, 20, -5})
	setup.Fixtures = []workspace.FixtureItem{
		{
			ID:      "c1",
			Name:    "Clamp 1",
			Kind:    "toe_clamp",
			Pose:    workspace.Pose{Position: clampPos},
			Size:    workspace.Vec3{20, 20, 15},
			ModelID: clampID,
		},
	}
	if _, err := c.SaveWorkspace(setup); err != nil {
		t.Fatal(err)
	}

	tr, mc := callTool(t, srv, "check_mesh_clearance", map[string]any{
		"program":     "G21 G90 G54\nG0 X0 Y20 Z2\nG1 X60 Y20 Z2 F300\n",
		"tool_number": 1,
	})
	if tr.IsError {
		t.Fatalf("check_mesh_clearance failed: %s", tr.Content[0].Text)
	}
	if mc["clear"] != false {
		t.Fatalf("expected mesh collision (clear=false), got %+v", mc)
	}

	// Pillar 5: plan_job_restart (inline program & stored job_id).
	restartProg := "G21 G90 G17 G54\nT1\nM3 S10000\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F100\nG1 X30 Y10 F300\nG1 X30 Y30\nG0 Z10\nM5\n"
	tr, rp := callTool(t, srv, "plan_job_restart", map[string]any{
		"program":            restartProg,
		"target_line":        8,
		"clearance_z_mm":     8.0,
		"plunge_feed_mm_min": 80.0,
	})
	if tr.IsError || !strings.Contains(rp["program"].(string), "G1 X30 Y30") {
		t.Fatalf("plan_job_restart (inline) failed: %s", tr.Content[0].Text)
	}

	tr, prepOp := callTool(t, srv, "prepare_job", map[string]any{
		"name":    "restart-src.nc",
		"program": restartProg,
	})
	if tr.IsError || prepOp["job_id"] == nil {
		t.Fatalf("prepare_job failed: %s", tr.Content[0].Text)
	}
	waitRecordState(t, c, prepOp["id"].(string), "completed")

	tr, rpJob := callTool(t, srv, "plan_job_restart", map[string]any{
		"job_id":      prepOp["job_id"],
		"target_line": 8,
	})
	if tr.IsError || !strings.Contains(rpJob["program"].(string), "G1 X30 Y30") {
		t.Fatalf("plan_job_restart (job_id) failed: %s", tr.Content[0].Text)
	}
}

func TestMCPPillarMetrologyTools(t *testing.T) {
	tool3D := 999990
	zero := 0.0
	surfZ := -25.0

	// 1. calibrate_probe, get_probe_calibration, run_fai_plan, list_fai_reports.
	boreStart := [3]float64{-79.0, -59.0, -26.0}
	c := openSim(t, simulator.Faults{
		ToolNumber:  &tool3D,
		ToolOffset:  &zero,
		JawStart:    &boreStart,
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 0.95,
			SurfaceZ:   &surfZ,
			Bore: &simulator.ProbeBore{
				Center: [2]float64{-80.0, -60.0},
				Radius: 10.0,
				TopZ:   -20.0,
			},
		},
	})
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyFullSim)); err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(c, "")

	tr, cal := callTool(t, srv, "calibrate_probe", map[string]any{
		"reference_kind":           "ring",
		"known_x_mm":               20.0,
		"known_y_mm":               20.0,
		"nominal_ball_diameter_mm": 2.0,
		"search_mm":                15.0,
		"clearance_mm":             5.0,
	})
	if tr.IsError {
		t.Fatalf("calibrate_probe failed: %s", tr.Content[0].Text)
	}
	if dia, _ := cal["calibrated_ball_diameter_mm"].(float64); math.Abs(dia-1.90) > 0.02 {
		t.Fatalf("unexpected calibrated ball diameter: %v", cal)
	}

	tr, gotCal := callTool(t, srv, "get_probe_calibration", nil)
	if tr.IsError || gotCal["reference_kind"] != "ring" {
		t.Fatalf("get_probe_calibration failed: %s", tr.Content[0].Text)
	}

	tr, fai := callTool(t, srv, "run_fai_plan", map[string]any{
		"name": "MCP Bore FAI",
		"features": []map[string]any{
			{
				"id":                 "b1",
				"name":               "Bore 20mm",
				"kind":               "bore_diameter",
				"nominal_mm":         20.0,
				"tolerance_plus_mm":  0.05,
				"tolerance_minus_mm": 0.05,
				"probe_spec": map[string]any{
					"search_distance_mm": 15.0,
					"clearance_mm":       5.0,
				},
			},
		},
	})
	if tr.IsError || fai["passed"] != true {
		t.Fatalf("run_fai_plan failed: %s", tr.Content[0].Text)
	}

	tr, _ = callTool(t, srv, "list_fai_reports", nil)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, `"MCP Bore FAI"`) {
		t.Fatalf("list_fai_reports failed: %s", tr.Content[0].Text)
	}

	// 2. probe_stock_angle.
	boxStart := [3]float64{-110.0, -96.0, -34.0}
	c2 := openSim(t, simulator.Faults{
		ToolNumber:  &tool3D,
		ToolOffset:  &zero,
		JawStart:    &boxStart,
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box: &simulator.ProbeBox{
				Min: [2]float64{-115.0, -90.0},
				Max: [2]float64{-65.0, -60.0},
				Top: -30.0,
			},
		},
	})
	if _, err := c2.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyFullSim)); err != nil {
		t.Fatal(err)
	}
	srv2 := mcp.NewServer(c2, "")
	tr, ang := callTool(t, srv2, "probe_stock_angle", map[string]any{
		"wcs":       "G54",
		"edge":      "front_y",
		"span_mm":   20.0,
		"search_mm": 12.0,
	})
	if tr.IsError || ang["rotation_command"] == nil {
		t.Fatalf("probe_stock_angle failed: %s", tr.Content[0].Text)
	}

	// 3. review_surface_map, run_surface_map, list_surface_maps, warp_gcode_with_surface_map.
	mapStart := [3]float64{-100.0, -80.0, -22.0}
	c3 := openSim(t, simulator.Faults{
		ToolNumber:  &tool3D,
		ToolOffset:  &zero,
		JawStart:    &mapStart,
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			SurfaceZ: &surfZ,
		},
	})
	if _, err := c3.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyFullSim)); err != nil {
		t.Fatal(err)
	}
	srv3 := mcp.NewServer(c3, "")

	tr, smRev := callTool(t, srv3, "review_surface_map", map[string]any{
		"wcs":              "G54",
		"origin_x_mm":      -100,
		"origin_y_mm":      -80,
		"width_x_mm":       10,
		"height_y_mm":      10,
		"nx":               2,
		"ny":               2,
		"clearance_z_mm":   3.0,
		"search_depth_mm":  25.0,
		"reference_z_mode": "zero",
	})
	if tr.IsError || smRev["id"] == nil {
		t.Fatalf("review_surface_map failed: %s", tr.Content[0].Text)
	}
	mapID := smRev["id"].(string)

	tr, smRun := callTool(t, srv3, "run_surface_map", map[string]any{"review_id": mapID})
	if tr.IsError || smRun["state"] != "completed" {
		t.Fatalf("run_surface_map failed: %s", tr.Content[0].Text)
	}

	tr, _ = callTool(t, srv3, "list_surface_maps", nil)
	if tr.IsError || !strings.Contains(tr.Content[0].Text, mapID) {
		t.Fatalf("list_surface_maps failed: %s", tr.Content[0].Text)
	}

	tr, warp := callTool(t, srv3, "warp_gcode_with_surface_map", map[string]any{
		"surface_map_id": mapID,
		"program":        "G21 G90 G54\nG0 X-100 Y-80 Z5\nG1 Z-25.5 F100\nG1 X-90 Y-70 F300\n",
		"max_segment_mm": 2.0,
	})
	if tr.IsError || warp["program"] == nil || warp["report"] == nil {
		t.Fatalf("warp_gcode_with_surface_map failed: %s", tr.Content[0].Text)
	}
}
