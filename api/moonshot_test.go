package api

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func assertValidBinarySTL(t *testing.T, data []byte, expectedHeaderPrefix string) uint32 {
	t.Helper()
	if len(data) < 84 {
		t.Fatalf("binary STL too short: %d bytes", len(data))
	}
	header := strings.TrimRight(string(data[:80]), "\x00 ")
	if expectedHeaderPrefix != "" && !strings.HasPrefix(header, expectedHeaderPrefix) {
		t.Fatalf("unexpected STL header %q (want prefix %q)", header, expectedHeaderPrefix)
	}
	triCount := binary.LittleEndian.Uint32(data[80:84])
	if triCount == 0 {
		t.Fatalf("expected non-zero STL triangle count")
	}
	wantLen := 84 + int(triCount)*50
	if len(data) != wantLen {
		t.Fatalf("binary STL byte length %d does not match 84 + %d*50 = %d", len(data), triCount, wantLen)
	}
	return triCount
}

func TestMoonshotOptimizeFeed(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// Seed a tool with material="hss" to confirm ToolMaterial is passed through cleanly.
	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           1,
		Name:             "6mm 2F Endmill",
		Kind:             "endmill",
		DiameterMM:       6.0,
		FluteLengthMM:    18.0,
		StickoutMM:       25.0,
		Flutes:           2,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   30.0,
		Material:         "carbide",
	}); err != nil {
		t.Fatal(err)
	}

	// Aggressive full-slot cut in aluminum_6061 that triggers cutting force limit.
	aggressiveProg := strings.Join([]string{
		"G21 G90 G54",
		"T1 M6",
		"M3 S12000",
		"G0 Z10",
		"G0 X20 Y20",
		"G1 Z-2.0 F150",
		"G1 X70 Y20 F1200",
		"G0 Z10",
		"M5",
	}, "\n") + "\n"

	w := doJSON(t, h, http.MethodPost, "/workspace/optimize-feed", map[string]any{
		"gcode":               aggressiveProg,
		"material":            "aluminum_6061",
		"cell_mm":             1.0,
		"max_cutting_force_n": 18.0,
		"max_deflection_mm":   0.025,
		"max_spindle_power_w": 160.0,
		"min_feed_scale":      0.20,
		"max_feed_scale":      1.40,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /workspace/optimize-feed: %d %s", w.Code, w.Body.String())
	}

	var res workspace.FeedOptimizeResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.ModifiedLines == 0 || res.SlowedLines == 0 {
		t.Fatalf("expected aggressive cut to slow at least one line, got modified=%d slowed=%d", res.ModifiedLines, res.SlowedLines)
	}
	if !(res.OptimizedPeakForceN < res.OriginalPeakForceN) {
		t.Fatalf("expected optimized peak force (%.2f N) < original peak force (%.2f N)", res.OptimizedPeakForceN, res.OriginalPeakForceN)
	}
	if res.OptimizedProgram == "" || res.OptimizedProgram == aggressiveProg {
		t.Fatalf("expected rewritten optimized_program")
	}

	// Missing gcode returns 400.
	w = doJSON(t, h, http.MethodPost, "/workspace/optimize-feed", map[string]any{
		"material": "aluminum_6061",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when gcode is omitted, got %d %s", w.Code, w.Body.String())
	}
}

func TestMoonshotSimulateOp2Breakthrough(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	stockZ := setup.Stock.Size[2]
	halfDepth := stockZ*0.5 + 1.5

	// Op 1 cuts past half the stock thickness from the top.
	op1 := strings.Join([]string{
		"G21 G90 G54",
		"M3 S12000",
		"G0 Z10",
		"G0 X30 Y30",
		"G1 Z-" + formatFloat(halfDepth) + " F120",
		"G1 X55 Y30 F400",
		"G0 Z10",
		"M5",
	}, "\n") + "\n"

	// After flipping 180 degrees around X, Op 2 cuts past half depth across the flipped slot so cells break through.
	flippedY := setup.Stock.Size[1] - 30.0
	op2 := strings.Join([]string{
		"G21 G90 G54",
		"M3 S12000",
		"G0 Z10",
		"G0 X30 Y" + formatFloat(flippedY),
		"G1 Z-" + formatFloat(halfDepth) + " F120",
		"G1 X55 Y" + formatFloat(flippedY) + " F400",
		"G0 Z10",
		"M5",
	}, "\n") + "\n"

	w := doJSON(t, h, http.MethodPost, "/workspace/simulate-op2", map[string]any{
		"op1_gcode": op1,
		"op2_gcode": op2,
		"flip_axis": "X",
		"material":  "aluminum_6061",
		"cell_mm":   1.5,
		"cutter": workspace.CutTool{
			Number:        1,
			Kind:          "endmill",
			DiameterMM:    6.0,
			FluteLengthMM: 25.0,
			StickoutMM:    30.0,
			Flutes:        2,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /workspace/simulate-op2: %d %s", w.Code, w.Body.String())
	}

	var resp struct {
		Op1     workspace.CutSimResult  `json:"op1"`
		Flipped workspace.TwoSidedStock `json:"flipped"`
		Op2     workspace.Op2SimResult  `json:"op2"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Op1.RemovedVolumeMM3 <= 0 {
		t.Fatalf("expected Op1 removed volume > 0, got %f", resp.Op1.RemovedVolumeMM3)
	}
	if resp.Flipped.OpIndex != 2 || resp.Flipped.FlippedAxis != "X" {
		t.Fatalf("unexpected flipped stock metadata: op_index=%d axis=%q", resp.Flipped.OpIndex, resp.Flipped.FlippedAxis)
	}
	if resp.Op2.ThroughCutCells <= 0 {
		t.Fatalf("expected Op2 breakthrough through_cut_cells > 0, got %d", resp.Op2.ThroughCutCells)
	}
	if resp.Op2.RemainingPartCells <= 0 || resp.Op2.RemainingPartVolumeMM3 <= 0 {
		t.Fatalf("expected remaining part material outside breakthrough slot: cells=%d vol=%f", resp.Op2.RemainingPartCells, resp.Op2.RemainingPartVolumeMM3)
	}

	// Missing op2_gcode returns 400.
	w = doJSON(t, h, http.MethodPost, "/workspace/simulate-op2", map[string]any{
		"op1_gcode": op1,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing op2_gcode, got %d", w.Code)
	}
}

func formatFloat(v float64) string {
	b, _ := json.Marshal(math.Round(v*1000) / 1000)
	return string(b)
}

func TestMoonshotRotateGCode(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	prog := strings.Join([]string{
		"G21 G90 G17",
		"G0 X10 Y0",
		"G1 X20 Y0 F500",
		"G3 X20 Y10 I0 J5 F300",
		"G53 G0 Z0",
		"M30",
	}, "\n") + "\n"

	w := doJSON(t, h, http.MethodPost, "/gcode/rotate", map[string]any{
		"gcode":         prog,
		"origin_x":      0.0,
		"origin_y":      0.0,
		"angle_degrees": 90.0,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /gcode/rotate: %d %s", w.Code, w.Body.String())
	}

	var resp struct {
		Program string             `json:"program"`
		Report  gcode.RotateReport `json:"report"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Report.AngleDegrees != 90.0 {
		t.Fatalf("expected angle_degrees=90, got %f", resp.Report.AngleDegrees)
	}
	if resp.Report.RotatedMoves != 3 || resp.Report.RotatedArcs != 1 || resp.Report.SkippedMachineMoves != 1 {
		t.Fatalf("unexpected rotation report: %+v", resp.Report)
	}
	if !strings.Contains(resp.Program, "X0.0000 Y10.0000") || !strings.Contains(resp.Program, "I-5.0000 J0.0000") {
		t.Fatalf("rotated program did not contain expected 90-degree coordinates:\n%s", resp.Program)
	}
	if !strings.Contains(resp.Program, "G53 G0 Z0") {
		t.Fatalf("G53 machine move should be preserved untouched:\n%s", resp.Program)
	}
}

func TestMoonshotCamCraftAndSTLExports(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           2,
		Name:             "3.175mm 3F Carbide Endmill",
		Kind:             "endmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12.0,
		StickoutMM:       22.0,
		Flutes:           3,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   28.0,
		Material:         "carbide",
	}); err != nil {
		t.Fatal(err)
	}

	// GET /camcraft/export
	w := doJSON(t, h, http.MethodGet, "/camcraft/export", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /camcraft/export: %d %s", w.Code, w.Body.String())
	}
	var exp struct {
		Context          carvera.CamCraftContext    `json:"context"`
		FixtureFilename  string                     `json:"fixture_filename"`
		FixtureSummary   workspace.STLExportSummary `json:"fixture_summary"`
		MachineMCH       map[string]any             `json:"machine_mch"`
		ToolsCamTools    map[string]any             `json:"tools_camtools"`
		FixturesSTLBytes int                        `json:"fixtures_stl_bytes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	if exp.FixtureFilename == "" || exp.FixtureFilename != exp.Context.FixtureFilename {
		t.Fatalf("unexpected fixture_filename: %q vs context %q", exp.FixtureFilename, exp.Context.FixtureFilename)
	}
	if exp.Context.ToolCount != 1 {
		t.Fatalf("expected tool_count=1 (excluding probes), got %d", exp.Context.ToolCount)
	}
	if exp.FixturesSTLBytes < 84 || exp.FixtureSummary.TriangleCount == 0 {
		t.Fatalf("unexpected fixture STL metadata: bytes=%d summary=%+v", exp.FixturesSTLBytes, exp.FixtureSummary)
	}
	if exp.MachineMCH["general"] == nil || exp.ToolsCamTools["format"] != "camcraft-tools" {
		t.Fatalf("unexpected embedded machine_mch or tools_camtools payloads")
	}

	// GET /camcraft/machine.mch
	w = doJSON(t, h, http.MethodGet, "/camcraft/machine.mch", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /camcraft/machine.mch: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), `filename="machine.mch"`) {
		t.Fatalf("missing machine.mch attachment header: %q", w.Header().Get("Content-Disposition"))
	}
	var mch map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &mch); err != nil {
		t.Fatalf("machine.mch is not valid JSON: %v", err)
	}

	// GET /camcraft/tools.camtools
	w = doJSON(t, h, http.MethodGet, "/camcraft/tools.camtools", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /camcraft/tools.camtools: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), `filename="tools.camtools"`) {
		t.Fatalf("missing tools.camtools attachment header: %q", w.Header().Get("Content-Disposition"))
	}
	var toolsDoc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &toolsDoc); err != nil {
		t.Fatalf("tools.camtools is not valid JSON: %v", err)
	}
	if toolsDoc["format"] != "camcraft-tools" {
		t.Fatalf("unexpected tools.camtools format: %v", toolsDoc["format"])
	}

	// GET /camcraft/fixtures.stl
	w = doJSON(t, h, http.MethodGet, "/camcraft/fixtures.stl", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /camcraft/fixtures.stl: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("expected application/octet-stream, got %q", w.Header().Get("Content-Type"))
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), exp.FixtureFilename) {
		t.Fatalf("expected filename %q in Content-Disposition %q", exp.FixtureFilename, w.Header().Get("Content-Disposition"))
	}
	assertValidBinarySTL(t, w.Body.Bytes(), "CNCdeck G54 Fixtures")

	// GET /workspace/fixtures/export.stl
	w = doJSON(t, h, http.MethodGet, "/workspace/fixtures/export.stl", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /workspace/fixtures/export.stl: %d %s", w.Code, w.Body.String())
	}
	assertValidBinarySTL(t, w.Body.Bytes(), "CNCdeck G54 Fixtures")

	// POST /workspace/dexel/export.stl
	prog := "G21 G90 G54\nM3 S12000\nG0 Z10\nG0 X20 Y20\nG1 Z-1.0 F120\nG1 X50 Y20 F400\nG0 Z10\nM5\n"
	w = doJSON(t, h, http.MethodPost, "/workspace/dexel/export.stl", map[string]any{
		"program":       prog,
		"material":      "aluminum_6061",
		"resolution_mm": 2.0,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /workspace/dexel/export.stl: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), `filename="machined-stock.stl"`) {
		t.Fatalf("unexpected Content-Disposition: %q", w.Header().Get("Content-Disposition"))
	}
	assertValidBinarySTL(t, w.Body.Bytes(), "CNCdeck Dexel Stock")
}

func TestMoonshotVisualCheckpointsAndOpenAPI(t *testing.T) {
	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0xFF, 0xD9}
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(fakeJPEG)
	}))
	defer camSrv.Close()

	// 1. Unconfigured camera returns 400 on POST /vision/checkpoints.
	cNoCam := openTestSimController(t, simulator.Faults{})
	hNoCam := (Server{Machine: cNoCam}).Handler()
	w := doJSON(t, hNoCam, http.MethodPost, "/vision/checkpoints", map[string]any{
		"stage": "pre_start",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when camera URL is not configured, got %d %s", w.Code, w.Body.String())
	}

	// 2. Configured camera captures, lists, filters, and serves image bytes.
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c, CameraSnapshotURL: camSrv.URL}).Handler()

	w = doJSON(t, h, http.MethodPost, "/vision/checkpoints", map[string]any{
		"stage":  "pre_start",
		"job_id": "job-alpha",
		"notes":  "Fixture clamped and origin verified",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /vision/checkpoints: %d %s", w.Code, w.Body.String())
	}
	var cp1 carvera.VisualCheckpoint
	if err := json.Unmarshal(w.Body.Bytes(), &cp1); err != nil {
		t.Fatal(err)
	}
	if cp1.ID == "" || cp1.Stage != "pre_start" || cp1.JobID != "job-alpha" || cp1.Bytes != len(fakeJPEG) {
		t.Fatalf("unexpected captured checkpoint: %+v", cp1)
	}

	// Capture a second checkpoint for another job to verify filtering and limit.
	w = doJSON(t, h, http.MethodPost, "/vision/checkpoints", map[string]any{
		"stage":  "mid_cut",
		"job_id": "job-beta",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /vision/checkpoints (2): %d %s", w.Code, w.Body.String())
	}

	// GET /vision/checkpoints?job_id=job-alpha
	w = doJSON(t, h, http.MethodGet, "/vision/checkpoints?job_id=job-alpha", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /vision/checkpoints?job_id=job-alpha: %d %s", w.Code, w.Body.String())
	}
	var list []carvera.VisualCheckpoint
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != cp1.ID {
		t.Fatalf("expected 1 checkpoint for job-alpha, got %+v", list)
	}

	// GET /vision/checkpoints?limit=1
	w = doJSON(t, h, http.MethodGet, "/vision/checkpoints?limit=1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /vision/checkpoints?limit=1: %d %s", w.Code, w.Body.String())
	}
	var limited []carvera.VisualCheckpoint
	if err := json.Unmarshal(w.Body.Bytes(), &limited); err != nil {
		t.Fatal(err)
	}
	if len(limited) != 1 {
		t.Fatalf("expected 1 checkpoint with limit=1, got %d", len(limited))
	}

	// GET /vision/checkpoints/{id}
	w = doJSON(t, h, http.MethodGet, "/vision/checkpoints/"+cp1.ID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /vision/checkpoints/%s: %d %s", cp1.ID, w.Code, w.Body.String())
	}

	// GET /vision/checkpoints/{id}/image
	w = doJSON(t, h, http.MethodGet, "/vision/checkpoints/"+cp1.ID+"/image", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /vision/checkpoints/%s/image: %d %s", cp1.ID, w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("expected image/jpeg, got %q", w.Header().Get("Content-Type"))
	}
	if w.Header().Get("Cache-Control") != "private, max-age=300" {
		t.Fatalf("unexpected Cache-Control header: %q", w.Header().Get("Cache-Control"))
	}
	if string(w.Body.Bytes()) != string(fakeJPEG) {
		t.Fatalf("checkpoint image bytes mismatch")
	}

	// Missing 32-hex checkpoint ID returns 404.
	missingID := "00000000000000000000000000000000"
	w = doJSON(t, h, http.MethodGet, "/vision/checkpoints/"+missingID+"/image", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing checkpoint image, got %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodGet, "/vision/checkpoints/"+missingID, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing checkpoint metadata, got %d %s", w.Code, w.Body.String())
	}

	// GET /openapi.json returns valid OpenAPI 3.1.0 JSON.
	w = doJSON(t, h, http.MethodGet, "/openapi.json", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /openapi.json: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("expected application/json for /openapi.json, got %q", w.Header().Get("Content-Type"))
	}
	var spec map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &spec); err != nil {
		t.Fatalf("/openapi.json is not valid JSON: %v", err)
	}
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("expected openapi 3.1.0, got %v", spec["openapi"])
	}
	paths, ok := spec["paths"].(map[string]any)
	if !ok || len(paths) < 20 {
		t.Fatalf("expected populated OpenAPI paths map, got %v", spec["paths"])
	}
}
