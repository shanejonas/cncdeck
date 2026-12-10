package carvera

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cncdeck/gcode"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type mcpToolCallResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

func runCamCraftMCPRoundTrip(t *testing.T, cliPath, bundleDir, fixtureFilename string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, cliPath, "mcp")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("camcraft-cli stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("camcraft-cli stdout pipe: %v", err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		t.Fatalf("start camcraft-cli mcp: %v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	nextID := 1
	callRPC := func(method string, params any) mcpRPCResponse {
		t.Helper()
		id := nextID
		nextID++
		req := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		}
		payload, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("marshal RPC %s: %v", method, err)
		}
		if _, err := fmt.Fprintf(stdin, "%s\n", payload); err != nil {
			t.Fatalf("write RPC %s: %v", method, err)
		}
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var resp mcpRPCResponse
			if err := json.Unmarshal([]byte(line), &resp); err != nil {
				t.Fatalf("decode RPC response for %s (%q): %v", method, line, err)
			}
			if resp.ID != id {
				continue
			}
			if resp.Error != nil {
				t.Fatalf("CamCraft MCP %s returned JSON-RPC error %d: %s (stderr: %s)",
					method, resp.Error.Code, resp.Error.Message, stderrBuf.String())
			}
			return resp
		}
		t.Fatalf("EOF reading CamCraft MCP response for %s (err=%v, stderr=%s)", method, scanner.Err(), stderrBuf.String())
		return mcpRPCResponse{}
	}

	callTool := func(name string, args map[string]any) string {
		t.Helper()
		resp := callRPC("tools/call", map[string]any{
			"name":      name,
			"arguments": args,
		})
		var toolRes mcpToolCallResult
		if err := json.Unmarshal(resp.Result, &toolRes); err != nil {
			t.Fatalf("unmarshal tool result for %s: %v (raw=%s)", name, err, string(resp.Result))
		}
		var text strings.Builder
		for _, c := range toolRes.Content {
			text.WriteString(c.Text)
		}
		if toolRes.IsError {
			t.Fatalf("CamCraft tool %s returned isError=true: %s", name, text.String())
		}
		return text.String()
	}

	// 1. MCP handshake
	initResp := callRPC("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "cncdeck-roundtrip-test", "version": "1.0"},
	})
	t.Logf("CamCraft MCP initialize: %s", string(initResp.Result))
	if _, err := fmt.Fprintf(stdin, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"); err != nil {
		t.Fatalf("write initialized notification: %v", err)
	}

	// 2. load_machine
	loadMachOut := callTool("load_machine", map[string]any{
		"path": filepath.Join(bundleDir, "machine.mch"),
	})
	t.Logf("CamCraft load_machine: %s", loadMachOut)

	// 3. import_tool_library
	importToolsOut := callTool("import_tool_library", map[string]any{
		"path": filepath.Join(bundleDir, "tools.camtools"),
	})
	t.Logf("CamCraft import_tool_library: %s", importToolsOut)

	// 4. import_model (fixture STL)
	importModelOut := callTool("import_model", map[string]any{
		"path": filepath.Join(bundleDir, fixtureFilename),
		"name": "cncdeck_fixtures",
	})
	t.Logf("CamCraft import_model: %s", importModelOut)

	// 5. add_fixture
	addFixOut := callTool("add_fixture", map[string]any{
		"model": "cncdeck_fixtures",
	})
	t.Logf("CamCraft add_fixture: %s", addFixOut)

	// 6. select_post {"post": "Makera Carvera"}
	selectPostOut := callTool("select_post", map[string]any{
		"post": "Makera Carvera",
	})
	t.Logf("CamCraft select_post: %s", selectPostOut)
}

func TestCamCraftFullRoundTripAndPostedGCode(t *testing.T) {
	ctx := context.Background()

	// 1. Open real temp-DB Controller connected to an embedded simulator.Server
	// with Carvera Air profile and T3 loaded & calibrated.
	sim, err := simulator.Start(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(3),
		ToolOffset: floatPtr(-10.0),
	})
	if err != nil {
		t.Fatalf("simulator.Start failed: %v", err)
	}
	defer sim.Close()

	dbPath := filepath.Join(t.TempDir(), "cncdeck-roundtrip.db")
	c, err := Open(ctx, Config{
		Target:                 sim.Address(),
		Protocol:               "framed",
		Database:               dbPath,
		Capability:             Machining,
		ExpectedModel:          "CA1, 2, 0, 0",
		ExpectedFirmware:       "2.2.0c",
		ConfigurationDirectory: t.TempDir(),
		PollInterval:           time.Hour,
		Timeout:                2 * time.Second,
	})
	if err != nil {
		t.Fatalf("Open controller failed: %v", err)
	}
	defer c.Close()

	setupProfile(t, c)

	// Verify closed cover input for ReviewJob.
	check, err := c.BeginInputCheck(ctx, "cover")
	if err != nil {
		t.Fatalf("BeginInputCheck(cover): %v", err)
	}
	if _, err := c.SampleInput(ctx, check.ID, "closed"); err != nil {
		t.Fatalf("SampleInput(closed): %v", err)
	}

	// 2. Configure SMW vise (fixed jaw + stock + adjustable jaw) AND an SMW toe clamp.
	s, err := c.Workspace()
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	prevFixed, err := workspace.PreviewJaws(workspace.JawRequest{
		Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171",
	})
	if err != nil {
		t.Fatalf("PreviewJaws(mount): %v", err)
	}
	prevStock, err := workspace.PreviewJaws(workspace.JawRequest{
		Setup: prevFixed.Setup, ViseID: "vise-1", Action: "place-stock",
	})
	if err != nil {
		t.Fatalf("PreviewJaws(place-stock): %v", err)
	}
	s = prevStock.Setup
	adj, err := workspace.SearchJaws(workspace.JawSearch{
		Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size,
	})
	if err != nil || len(adj.Candidates) == 0 {
		t.Fatalf("SearchJaws failed: err=%v problems=%v", err, adj.Problems)
	}
	s.Vises[0].Jaws.Adjustable = adj.Candidates[0].Adjustable

	// Place toe clamp well clear of the vise and stock cutting zone on the plate.
	clamp, err := workspace.NewFixtureFromPreset("smw_toe_clamp", "clamp-1", workspace.Pose{Position: workspace.Vec3{25, 25, 17.8}}, "")
	if err != nil {
		t.Fatalf("NewFixtureFromPreset(smw_toe_clamp): %v", err)
	}
	s.Fixtures = append(s.Fixtures, clamp)
	s, err = c.SaveWorkspace(s)
	if err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}

	// 3. Register T3 (1/8" 2F flat endmill), T5 (4 mm ballnose), and T8 (M6x1 single-form threadmill).
	tools := []ToolDefinition{
		{
			Number:           3,
			Name:             "1/8 in 2F Flat Endmill",
			Kind:             "endmill",
			DiameterMM:       3.175,
			FluteLengthMM:    12.0,
			StickoutMM:       24.0,
			Flutes:           2,
			CornerRadiusMM:   0.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "carbide",
		},
		{
			Number:           5,
			Name:             "4 mm Ballnose",
			Kind:             "ballnose",
			DiameterMM:       4.0,
			FluteLengthMM:    10.0,
			StickoutMM:       22.0,
			Flutes:           2,
			CornerRadiusMM:   2.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "carbide",
		},
		{
			Number:           8,
			Name:             "M6x1 Single-Form Threadmill",
			Kind:             "threadmill",
			DiameterMM:       4.8,
			FluteLengthMM:    12.0,
			StickoutMM:       25.0,
			Flutes:           3,
			CornerRadiusMM:   0.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "carbide",
			PitchMM:          1.0,
			TipAngleDeg:      60.0,
			SingleForm:       true,
		},
		{
			Number:           50,
			Name:             "Makera M3 Threadmill (d2.42x9mm)",
			Kind:             "threadmill",
			DiameterMM:       2.42,
			FluteLengthMM:    9.0,
			StickoutMM:       19.0,
			Flutes:           3,
			CornerRadiusMM:   0.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "carbide",
			PitchMM:          0.0, // Exercises ISO pitch inference so CamCraft accepts the library.
			TipAngleDeg:      60.0,
			SingleForm:       true,
		},
	}
	for _, tool := range tools {
		if _, err := c.UpsertTool(tool); err != nil {
			t.Fatalf("UpsertTool(T%d): %v", tool.Number, err)
		}
	}
	if err := c.RecordToolCalibration(3, -10.0); err != nil {
		t.Fatalf("RecordToolCalibration(T3): %v", err)
	}
	if err := c.RecordToolCalibration(8, -18.5); err != nil {
		t.Fatalf("RecordToolCalibration(T8): %v", err)
	}

	// 4. Set G54 at stock front-left top corner in machine coordinates and persist
	// completed StockReading + AppliedOrigin records for s.Revision.
	lo, hi := workspace.StockBox(s.Stock).Bounds()
	plateOrigin := workspace.Pose{Position: workspace.Vec3{-300, -200, -110}}
	g54 := plateOrigin.Apply(workspace.Vec3{lo[0], lo[1], hi[2]})
	if err := c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		return c.ack(tx, setStockOrigin,
			"G10 L2 P1 X"+formatReviewCoord(g54[0])+" Y"+formatReviewCoord(g54[1])+" Z"+formatReviewCoord(g54[2])+" R0")
	}); err != nil {
		t.Fatalf("set G54 on simulator: %v", err)
	}
	xSpan := s.Stock.Size[0]
	ySpan := s.Stock.Size[1]
	measBytes, err := json.Marshal(StockReading{
		Plan: StockReview{
			Revision: s.Revision,
			Plate:    plateOrigin,
			ProbeTLO: 0,
		},
		G54:   &g54,
		XSpan: &xSpan,
		YSpan: &ySpan,
	})
	if err != nil {
		t.Fatalf("marshal StockReading: %v", err)
	}
	origBytes, err := json.Marshal(AppliedOrigin{
		MeasurementID: "meas-roundtrip-1",
		Revision:      s.Revision,
		G54:           g54,
	})
	if err != nil {
		t.Fatalf("marshal AppliedOrigin: %v", err)
	}
	c.mu.Lock()
	if err := c.store.save(&Record{ID: "meas-roundtrip-1", Kind: "stock-reading", State: "completed", Result: measBytes}); err != nil {
		c.mu.Unlock()
		t.Fatalf("save StockReading: %v", err)
	}
	if err := c.store.save(&Record{ID: "orig-roundtrip-1", Kind: "stock-origin", State: "completed", Result: origBytes}); err != nil {
		c.mu.Unlock()
		t.Fatalf("save AppliedOrigin: %v", err)
	}
	c.mu.Unlock()

	// 5. Export CamCraft v0.30.0 bundle and write it to a temp directory.
	bundle, err := c.ExportCamCraft(ctx)
	if err != nil {
		t.Fatalf("ExportCamCraft failed: %v", err)
	}
	if bundle.Context.ToolCount != 4 {
		t.Fatalf("bundle ToolCount = %d, want 4", bundle.Context.ToolCount)
	}
	bundleDir := filepath.Join(t.TempDir(), "camcraft-bundle")
	written, err := WriteCamCraftBundle(bundleDir, bundle)
	if err != nil {
		t.Fatalf("WriteCamCraftBundle failed: %v", err)
	}
	if len(written) != 4 {
		t.Fatalf("expected 4 bundle files, got %d: %v", len(written), written)
	}

	// 6. Live CamCraft v0.30.0 JSON-RPC MCP session when camcraft-cli is present.
	const camCraftCLI = "/opt/homebrew/bin/camcraft-cli"
	if info, statErr := os.Stat(camCraftCLI); statErr == nil && !info.IsDir() {
		runCamCraftMCPRoundTrip(t, camCraftCLI, bundleDir, bundle.Context.FixtureFilename)
	} else {
		t.Logf("skipping live camcraft-cli MCP session (%s not present)", camCraftCLI)
	}

	// 7. Realistic multi-feature CamCraft "Makera Carvera"-posted G-code program:
	//    - Facing pass with T3
	//    - 2D pocket with G17 G2/G3 arcs
	//    - 3D G18 (ZX) and G19 (YZ) lead-in/scallop arcs
	//    - Helical bore (G17 G3 with Z descent)
	//    - Redundant same-tool M6 T3
	//    - Mid-job M6 T8 M6x1 single-form threadmill helical pass
	// Coordinates stay inside the central 10..60 x 15..55 stock envelope well clear
	// of the SMW vise jaws and toe clamp.
	postedProgram := strings.Join([]string{
		"(CamCraft Makera Carvera multi-feature post)",
		"G21 G90 G17 G54",
		"M6 T3",
		"M3 S12000",
		"G0 Z15",
		"(Op 1: Facing pass)",
		"G0 X20 Y20",
		"G1 Z-0.4 F120",
		"G1 X60 Y20 F600",
		"G1 X60 Y26",
		"G1 X20 Y26",
		"(Op 2: 2D Pocket with G17 G2/G3 arcs)",
		"G0 Z5",
		"G0 X25 Y30",
		"G1 Z-1.0 F120",
		"G1 X45 Y30 F550",
		"G3 X50 Y35 I0 J5 F500",
		"G1 X50 Y42",
		"G2 X45 Y47 I-5 J0 F500",
		"G1 X25 Y47",
		"G1 X25 Y30",
		"(Op 3: 3D G18 ZX and G19 YZ scallop arcs)",
		"G18 G2 X35 Z-1.0 I5 K0 F400",
		"G19 G3 Y40 Z-1.0 J5 K0 F400",
		"G17",
		"(Op 4: Helical bore)",
		"G0 Z5",
		"G0 X38 Y38",
		"G1 Z-0.5 F120",
		"G3 X38 Y38 I-2 J0 Z-1.5 F350",
		"G0 Z15",
		"M5",
		"(Redundant same-tool M6 T3)",
		"M6 T3",
		"M3 S12000",
		"G0 Z15",
		"G0 X30 Y35",
		"G1 Z-1.0 F120",
		"G1 X40 Y35 F500",
		"G0 Z15",
		"M5",
		"(Op 5: Mid-job M6 T8 threadmill helical pass)",
		"M6 T8",
		"M3 S10000",
		"G0 Z15",
		"G0 X38 Y38",
		"G1 Z-2.0 F100",
		"G1 X38.6 Y38 F200",
		"G3 X38.6 Y38 I-0.6 J0 Z-1.0 F220",
		"G1 X38 Y38 F250",
		"G0 Z15",
		"M5",
		"M30",
	}, "\n") + "\n"

	// Stage 1: gcode.Inspect (GeometryComplete == true, zero false blockers, G17/G18/G19 parsed).
	profile, err := c.Profile()
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	tlo := -10.0
	zeroMax := 0.0
	inspSetup := gcode.Setup{
		IncludeMoves:     true,
		AllowMultiTool:   true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{g54[0], g54[1], -5},
		WorkOffsets:      map[string][]float64{"G54": {g54[0], g54[1], g54[2]}},
		G92:              []float64{0, 0, 0},
		TLO:              &tlo,
		Rotations:        map[string]float64{"G54": 0},
		Limits: map[string]gcode.Limit{
			"X": {Minimum: profile.Axes["X"].Minimum, Maximum: &zeroMax, MaxFeed: profile.Axes["X"].MaxFeed},
			"Y": {Minimum: profile.Axes["Y"].Minimum, Maximum: &zeroMax, MaxFeed: profile.Axes["Y"].MaxFeed},
			"Z": {Minimum: profile.Axes["Z"].Minimum, Maximum: &zeroMax, MaxFeed: profile.Axes["Z"].MaxFeed},
		},
	}
	inspReport, err := gcode.Inspect([]byte(postedProgram), inspSetup)
	if err != nil {
		t.Fatalf("gcode.Inspect failed: %v", err)
	}
	if !inspReport.GeometryComplete {
		t.Fatalf("expected GeometryComplete=true, got issues=%+v", inspReport.Issues)
	}
	for _, iss := range inspReport.Issues {
		if iss.Code != "tool_change" {
			t.Fatalf("unexpected blocker issue in posted program: %+v", iss)
		}
	}
	seenPlanes := map[string]bool{}
	for _, mv := range inspReport.Moves {
		if mv.Arc != nil {
			seenPlanes[mv.Arc.Plane] = true
		}
	}
	for _, plane := range []string{"G17", "G18", "G19"} {
		if !seenPlanes[plane] {
			t.Fatalf("expected %s arc parsed in report.Moves, saw planes=%v", plane, seenPlanes)
		}
	}

	// Stage 2: gcode.PrepareMultiToolProgram collapses redundant M6 T3 while keeping M6 T8.
	preparedBytes, toolPlan, err := gcode.PrepareMultiToolProgram([]byte(postedProgram), 3)
	if err != nil {
		t.Fatalf("PrepareMultiToolProgram failed: %v", err)
	}
	if toolPlan.InitialTool != 3 || toolPlan.ToolChanges != 1 || !slices.Equal(toolPlan.Tools, []int{3, 8}) {
		t.Fatalf("unexpected tool plan: %+v (want InitialTool=3, ToolChanges=1, Tools=[3 8])", toolPlan)
	}
	for _, ln := range strings.Split(string(preparedBytes), "\n") {
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, "(") {
			continue
		}
		if strings.Contains(trimmed, "M6 T3") {
			t.Fatalf("redundant M6 T3 was not collapsed on line %q:\n%s", trimmed, string(preparedBytes))
		}
	}
	if !strings.Contains(string(preparedBytes), "M6 T8") {
		t.Fatalf("genuine mid-job M6 T8 was unexpectedly removed:\n%s", string(preparedBytes))
	}

	// Stage 3: workspace.SimulateCut + workspace.OptimizeGCodeFeeds.
	simSetup := s
	simSetup.WorkOrigin = workspace.Pose{Position: plateOrigin.Inverse(g54), Yaw: -plateOrigin.Yaw}
	simOpts := workspace.CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		DefaultTool: workspace.CutTool{
			Number:        3,
			Kind:          "endmill",
			DiameterMM:    3.175,
			FluteLengthMM: 12.0,
			StickoutMM:    24.0,
			Flutes:        2,
			ToolMaterial:  "carbide",
		},
		Tools: map[int]workspace.CutTool{
			3: {Number: 3, Kind: "endmill", DiameterMM: 3.175, FluteLengthMM: 12.0, StickoutMM: 24.0, Flutes: 2, ToolMaterial: "carbide"},
			8: {Number: 8, Kind: "threadmill", DiameterMM: 4.8, FluteLengthMM: 12.0, StickoutMM: 25.0, Flutes: 3, ToolMaterial: "carbide"},
		},
	}
	simRes, err := workspace.SimulateCut(simSetup, preparedBytes, simOpts)
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}
	if simRes.RemovedVolumeMM3 <= 0 {
		t.Fatalf("expected positive material removal, got %.4f mm³", simRes.RemovedVolumeMM3)
	}
	optRes, err := workspace.OptimizeGCodeFeeds(simSetup, preparedBytes, simOpts, workspace.FeedOptimizeOptions{
		Material:        "aluminum_6061",
		MaxForceN:       20.0,
		MaxDeflectionMM: 0.02,
		MaxPowerW:       150.0,
	})
	if err != nil {
		t.Fatalf("OptimizeGCodeFeeds failed: %v", err)
	}
	if optRes.AfterSim.RemovedVolumeMM3 <= 0 {
		t.Fatalf("optimized re-simulation removed no volume: %+v", optRes.AfterSim)
	}

	// Stage 4: gcode.RotateGCodeXY (+1.5°).
	// Full program with G18/G19 arcs must be safely refused by XY rotation,
	// while the G17 subset rotates cleanly by +1.5° with GeometryComplete == true.
	if _, _, rotErr := gcode.RotateGCodeXY(preparedBytes, 0, 0, 1.5); rotErr == nil {
		t.Fatal("expected RotateGCodeXY to reject G18/G19 non-XY arcs")
	}
	var g17Lines []string
	for _, ln := range strings.Split(string(preparedBytes), "\n") {
		if strings.HasPrefix(ln, "G18 ") || strings.HasPrefix(ln, "G19 ") {
			continue
		}
		g17Lines = append(g17Lines, ln)
	}
	g17Program := []byte(strings.Join(g17Lines, "\n"))
	rotatedBytes, rotRep, err := gcode.RotateGCodeXY(g17Program, 0, 0, 1.5)
	if err != nil {
		t.Fatalf("RotateGCodeXY(+1.5°) on G17 program failed: %v", err)
	}
	if rotRep.RotatedMoves == 0 || rotRep.RotatedArcs == 0 {
		t.Fatalf("expected rotated moves and arcs, got %+v", rotRep)
	}
	rotInsp, err := gcode.Inspect(rotatedBytes, inspSetup)
	if err != nil {
		t.Fatalf("Inspect rotated program failed: %v", err)
	}
	if !rotInsp.GeometryComplete {
		t.Fatalf("rotated program geometry incomplete: %+v", rotInsp.Issues)
	}

	// Stage 5: Full job review against the live simulated Carvera Air controller.
	op, err := c.Prepare(ctx, "camcraft-multi.nc", []byte(postedProgram), "camcraft-roundtrip-key")
	if err != nil {
		t.Fatalf("Controller.Prepare failed: %v", err)
	}
	until(t, c, op.ID, "completed")

	review, err := c.ReviewJob(ctx, op.JobID)
	if err != nil {
		t.Fatalf("Controller.ReviewJob failed: %v", err)
	}
	if !review.MultiTool {
		t.Fatalf("expected review.MultiTool=true, got %+v", review)
	}
	if !review.Program.GeometryComplete {
		t.Fatalf("expected review.Program.GeometryComplete=true, issues=%+v", review.Program.Issues)
	}
	if !review.ToolLibraryUsed {
		t.Fatal("expected review.ToolLibraryUsed=true")
	}
	if len(review.Problems) != 0 {
		t.Fatalf("expected zero review problems, got problems=%v diagnostics=%+v", review.Problems, review.Diagnostics)
	}
	if review.ID == "" {
		t.Fatal("expected ReviewJob to issue a non-empty preview ID")
	}
	hasT8BoundsDiag := false
	for _, d := range review.Diagnostics {
		if d.Severity == SeverityInfo && strings.Contains(d.Message, "T8") && strings.Contains(d.Message, "-18.500") {
			hasT8BoundsDiag = true
		}
	}
	if !hasT8BoundsDiag {
		t.Fatalf("expected T8 stored-TLO diagnostic in review, got %+v", review.Diagnostics)
	}
}
