package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/workspace"
)

func TestCamCraftExportCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "env-token-ignored")
	now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)

	machinePayload := []byte(`{"general":{"model":"Carvera Air","vendor":"Makera","kind":"mill"}}`)
	toolsPayload := []byte(`{"format":"camtools","version":1,"units":"mm","tools":[{"name":"T1","number":1}]}`)
	stlPayload := append(make([]byte, 84), []byte("binary-stl-triangles")...)

	var authHeaders []string
	var paths []string
	fixtureFilenameResp := "../../traversal/fixtures-rev3.stl"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/camcraft/export":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"context": carvera.CamCraftContext{
					WorkspaceRevision: 3,
					WCS:               "G54",
					StockSizeMM:       workspace.Vec3{100, 60, 12},
					G54PlateOriginMM:  workspace.Vec3{50, 40, 20},
					FixtureFilename:   fixtureFilenameResp,
					ToolCount:         4,
					ExportedAt:        now,
				},
				"fixture_filename": fixtureFilenameResp,
				"fixture_summary": workspace.STLExportSummary{
					TriangleCount: 128,
					Bytes:         len(stlPayload),
					ObstacleCount: 3,
					Frame:         "plate",
				},
				"machine_mch":        map[string]any{"general": map[string]any{"model": "Carvera Air"}},
				"tools_camtools":     map[string]any{"format": "camtools"},
				"fixtures_stl_bytes": len(stlPayload),
			})
		case "/camcraft/machine.mch":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(machinePayload)
		case "/camcraft/tools.camtools":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(toolsPayload)
		case "/camcraft/fixtures.stl":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="fixtures-from-header.stl"`)
			_, _ = w.Write(stlPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	outDir := filepath.Join(t.TempDir(), "bundle")
	out, _, err := runCLI(t, false, "camcraft", "export", "--out-dir", outDir, "--url", srv.URL, "--token", "cli-secret")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 4 {
		t.Fatalf("expected 4 requests, got %v", paths)
	}
	for _, h := range authHeaders {
		if h != "Bearer cli-secret" {
			t.Fatalf("expected --token override Bearer header, got %q", h)
		}
	}
	if !strings.Contains(out, "CamCraft bundle exported") ||
		!strings.Contains(out, "128") ||
		!strings.Contains(out, "fixtures-rev3.stl") ||
		!strings.Contains(out, "machine.mch") {
		t.Fatalf("unexpected camcraft export output:\n%s", out)
	}

	gotMachine, err := os.ReadFile(filepath.Join(outDir, "machine.mch"))
	if err != nil || !bytes.Equal(gotMachine, machinePayload) {
		t.Fatalf("machine.mch mismatch: err=%v data=%q", err, string(gotMachine))
	}
	gotTools, err := os.ReadFile(filepath.Join(outDir, "tools.camtools"))
	if err != nil || !bytes.Equal(gotTools, toolsPayload) {
		t.Fatalf("tools.camtools mismatch: err=%v data=%q", err, string(gotTools))
	}
	gotSTL, err := os.ReadFile(filepath.Join(outDir, "fixtures-rev3.stl"))
	if err != nil || !bytes.Equal(gotSTL, stlPayload) {
		t.Fatalf("fixtures-rev3.stl mismatch: err=%v len=%d", err, len(gotSTL))
	}
	gotCtx, err := os.ReadFile(filepath.Join(outDir, "context.json"))
	if err != nil {
		t.Fatalf("context.json missing: %v", err)
	}
	if !strings.Contains(string(gotCtx), "\n  \"workspace_revision\": 3") {
		t.Fatalf("expected indented context.json, got:\n%s", string(gotCtx))
	}

	// Fallback to Content-Disposition filename and --json output.
	fixtureFilenameResp = ""
	outDir2 := filepath.Join(t.TempDir(), "bundle-json")
	jsonOut, _, err := runCLI(t, true, "camcraft", "export", "--out-dir", outDir2, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var summary camcraftExportSummary
	if err := json.Unmarshal([]byte(jsonOut), &summary); err != nil {
		t.Fatalf("invalid JSON summary: %v\n%s", err, jsonOut)
	}
	if summary.FixtureFilename != "fixtures-from-header.stl" || summary.FixtureTriangles != 128 || summary.ToolCount != 4 || summary.WorkspaceRevision != 3 {
		t.Fatalf("unexpected camcraft summary: %+v", summary)
	}
	if _, err := os.Stat(filepath.Join(outDir2, "fixtures-from-header.stl")); err != nil {
		t.Fatalf("expected fallback STL file from Content-Disposition: %v", err)
	}

	// Missing --out-dir and unknown subcommand errors.
	if _, _, err := runCLI(t, false, "camcraft", "export", "--url", srv.URL); err == nil {
		t.Fatal("expected error when --out-dir is omitted")
	}
	if _, _, err := runCLI(t, false, "camcraft", "bogus"); err == nil {
		t.Fatal("expected error for unknown camcraft subcommand")
	}
}

func TestOptimizeFeedCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	var gotReq optimizeFeedRequest
	useAliasKey := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/workspace/optimize-feed" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if useAliasKey {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"original_seconds":             120.5,
				"optimized_seconds":            108.0,
				"time_delta_percent":           -10.4,
				"original_peak_force_n":        34.2,
				"optimized_peak_force_n":       24.5,
				"original_peak_deflection_mm":  0.041,
				"optimized_peak_deflection_mm": 0.028,
				"original_peak_power_w":        190.0,
				"optimized_peak_power_w":       155.0,
				"modified_lines":               12,
				"slowed_lines":                 5,
				"accelerated_lines":            7,
				"optimized_gcode":              "G21\nG1 X10 F420\n",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(workspace.FeedOptimizeResult{
			OriginalSeconds:           120.5,
			OptimizedSeconds:          108.0,
			TimeDeltaPercent:          -10.4,
			OriginalPeakForceN:        34.2,
			OptimizedPeakForceN:       24.5,
			OriginalPeakDeflectionMM:  0.041,
			OptimizedPeakDeflectionMM: 0.028,
			OriginalPeakPowerW:        190.0,
			OptimizedPeakPowerW:       155.0,
			ModifiedLines:             12,
			SlowedLines:               5,
			AcceleratedLines:          7,
			OptimizedProgram:          "G21\nG1 X10 F380\n",
		})
	}))
	defer srv.Close()

	src := filepath.Join(t.TempDir(), "part.nc")
	if err := os.WriteFile(src, []byte("G21\nG90\nG1 X10 F600\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "part-opt.nc")

	out, _, err := runCLI(t, false, "optimize-feed", src,
		"--url", srv.URL,
		"--material", "aluminum_6061",
		"--max-force", "25",
		"--max-deflection", "0.03",
		"--max-power", "180",
		"--target-engagement", "90",
		"--min-scale", "0.35",
		"--max-scale", "1.35",
		"--cell", "1.0",
		"--out", outFile,
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotReq.Material != "aluminum_6061" || gotReq.MaxCuttingForceN != 25 || gotReq.MaxDeflectionMM != 0.03 ||
		gotReq.MaxSpindlePowerW != 180 || gotReq.TargetEngagementDeg != 90 ||
		gotReq.MinFeedScale != 0.35 || gotReq.MaxFeedScale != 1.35 || gotReq.CellMM != 1.0 || !gotReq.UseToolLibrary {
		t.Fatalf("unexpected optimize-feed request payload: %+v", gotReq)
	}
	if !strings.Contains(out, "34.2 -> 24.5") ||
		!strings.Contains(out, "0.041 -> 0.028") ||
		!strings.Contains(out, "120.5 -> 108") ||
		!strings.Contains(out, "Slowed moves") ||
		!strings.Contains(out, "Accelerated moves") ||
		!strings.Contains(out, "Saved optimized G-code to "+outFile) {
		t.Fatalf("unexpected optimize-feed output:\n%s", out)
	}
	saved, err := os.ReadFile(outFile)
	if err != nil || string(saved) != "G21\nG1 X10 F380\n" {
		t.Fatalf("unexpected saved optimized program: err=%v data=%q", err, string(saved))
	}

	// Verify optimized_gcode alias and --json output.
	useAliasKey = true
	outFile2 := filepath.Join(t.TempDir(), "part-opt2.nc")
	jsonOut, _, err := runCLI(t, true, "optimize-feed", src, "--url", srv.URL, "--out", outFile2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonOut, `"optimized_peak_force_n":24.5`) {
		t.Fatalf("unexpected JSON output: %s", jsonOut)
	}
	saved2, err := os.ReadFile(outFile2)
	if err != nil || string(saved2) != "G21\nG1 X10 F420\n" {
		t.Fatalf("unexpected alias saved optimized program: err=%v data=%q", err, string(saved2))
	}

	// Validation errors.
	if _, _, err := runCLI(t, false, "optimize-feed", "--url", srv.URL); err == nil {
		t.Fatal("expected error when FILE.nc is missing")
	}
	if _, _, err := runCLI(t, false, "optimize-feed", src, "--cell", "0", "--url", srv.URL); err == nil {
		t.Fatal("expected error for --cell 0")
	}
}

func TestRotateGCodeCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	var gotReq rotateGCodeRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/gcode/rotate" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"program": "G21\nG1 X9.9966 Y0.2618 F500\n",
			"report": gcode.RotateReport{
				AngleDegrees:        gotReq.AngleDegrees,
				OriginXY:            [2]float64{gotReq.OriginX, gotReq.OriginY},
				RotatedMoves:        3,
				RotatedArcs:         1,
				SkippedMachineMoves: 2,
				Notes:               []string{"Preserved G53 retract."},
			},
		})
	}))
	defer srv.Close()

	src := filepath.Join(t.TempDir(), "part.nc")
	if err := os.WriteFile(src, []byte("G21\nG1 X10 Y0 F500\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. With --out: writes file and prints report summary to stdout.
	outFile := filepath.Join(t.TempDir(), "rotated.nc")
	out, _, err := runCLI(t, false, "rotate-gcode", src, "--angle", "1.5", "--origin-x", "10", "--origin-y", "20", "--out", outFile, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if gotReq.AngleDegrees != 1.5 || gotReq.OriginX != 10 || gotReq.OriginY != 20 {
		t.Fatalf("unexpected rotate request: %+v", gotReq)
	}
	if !strings.Contains(out, "G-code XY rotation") || !strings.Contains(out, "Rotated moves") || !strings.Contains(out, "Saved rotated G-code to "+outFile) {
		t.Fatalf("unexpected rotate output:\n%s", out)
	}
	saved, err := os.ReadFile(outFile)
	if err != nil || string(saved) != "G21\nG1 X9.9966 Y0.2618 F500\n" {
		t.Fatalf("unexpected rotated file contents: err=%v data=%q", err, string(saved))
	}

	// 2. Without --out and without --json: writes rotated program to stdout and report summary to stderr.
	stdout, stderr, err := runCLI(t, false, "rotate-gcode", src, "--angle", "1.5", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if stdout != "G21\nG1 X9.9966 Y0.2618 F500\n" {
		t.Fatalf("expected rotated program on stdout, got: %q", stdout)
	}
	if !strings.Contains(stderr, "G-code XY rotation") || !strings.Contains(stderr, "Rotated arcs") {
		t.Fatalf("expected rotation report summary on stderr, got:\n%s", stderr)
	}

	// 3. With --json: prints JSON response.
	jsonOut, _, err := runCLI(t, true, "rotate-gcode", src, "--angle", "1.5", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonOut, `"rotated_moves":3`) {
		t.Fatalf("unexpected JSON output: %s", jsonOut)
	}

	// 4. Missing --angle fails.
	if _, _, err := runCLI(t, false, "rotate-gcode", src, "--url", srv.URL); err == nil {
		t.Fatal("expected error when --angle is omitted")
	}
}

func TestSimulateOp2CLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	var gotReq simulateOp2Request

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/workspace/simulate-op2" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"op1": map[string]any{
				"material":           "aluminum_6061",
				"removed_volume_mm3": 1240.5,
				"removed_percent":    25.2,
			},
			"flipped": workspace.TwoSidedStock{
				NX:          10,
				NY:          10,
				OpIndex:     2,
				FlippedAxis: gotReq.FlipAxis,
			},
			"op2": workspace.Op2SimResult{
				FinalStock: workspace.TwoSidedStock{
					NX:          10,
					NY:          10,
					OpIndex:     2,
					FlippedAxis: gotReq.FlipAxis,
				},
				ThroughCutCells:        18,
				RemainingPartCells:     82,
				RemainingPartVolumeMM3: 3100.25,
				RemovedOp2VolumeMM3:    620.75,
				MinPartThicknessMM:     1.2,
				MaxPartThicknessMM:     8.5,
			},
		})
	}))
	defer srv.Close()

	tmp := t.TempDir()
	op1 := filepath.Join(tmp, "op1.nc")
	op2 := filepath.Join(tmp, "op2.nc")
	if err := os.WriteFile(op1, []byte("G21\nG1 Z-2 F200\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(op2, []byte("G21\nG1 Z-3 F200\n"), 0644); err != nil {
		t.Fatal(err)
	}

	out, _, err := runCLI(t, false, "simulate-op2",
		"--op1", op1,
		"--op2", op2,
		"--flip", "y",
		"--z-offset", "0.5",
		"--material", "aluminum_6061",
		"--cell", "0.75",
		"--url", srv.URL,
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotReq.FlipAxis != "Y" || gotReq.Op2ZOffsetMM != 0.5 || gotReq.Material != "aluminum_6061" || gotReq.CellMM != 0.75 || !gotReq.UseToolLibrary {
		t.Fatalf("unexpected simulate-op2 request: %+v", gotReq)
	}
	if !strings.Contains(out, "Two-sided Op 1 / Op 2 simulation") ||
		!strings.Contains(out, "1240.5") ||
		!strings.Contains(out, "620.75") ||
		!strings.Contains(out, "Breakthrough cells") ||
		!strings.Contains(out, "18") ||
		!strings.Contains(out, "carrier hat") {
		t.Fatalf("unexpected simulate-op2 output:\n%s", out)
	}

	jsonOut, _, err := runCLI(t, true, "simulate-op2", "--op1", op1, "--op2", op2, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonOut, `"through_cut_cells":18`) {
		t.Fatalf("unexpected simulate-op2 JSON: %s", jsonOut)
	}

	if _, _, err := runCLI(t, false, "simulate-op2", "--op1", op1, "--url", srv.URL); err == nil {
		t.Fatal("expected error when --op2 is omitted")
	}
	if _, _, err := runCLI(t, false, "simulate-op2", "--op1", op1, "--op2", op2, "--flip", "Z", "--url", srv.URL); err == nil {
		t.Fatal("expected error for --flip Z")
	}
}

func TestVisionCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	now := time.Date(2026, 12, 8, 5, 10, 0, 0, time.UTC)
	imgBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F'}

	var lastListQuery string
	var gotCaptureReq map[string]string
	imageDownloads := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/vision/checkpoints":
			lastListQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			tool := 3
			_ = json.NewEncoder(w).Encode([]carvera.VisualCheckpoint{
				{
					ID:           "cp-1",
					Stage:        "pre_start",
					JobID:        "job-42",
					CapturedAt:   now,
					ContentType:  "image/jpeg",
					Bytes:        len(imgBytes),
					SHA256:       "abc123",
					MachineState: "Idle",
					ActiveTool:   &tool,
					Notes:        "fixture checked",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/vision/checkpoints":
			_ = json.NewDecoder(r.Body).Decode(&gotCaptureReq)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(carvera.VisualCheckpoint{
				ID:           "cp-2",
				Stage:        gotCaptureReq["stage"],
				JobID:        gotCaptureReq["job_id"],
				CapturedAt:   now,
				ContentType:  "image/jpeg",
				Bytes:        len(imgBytes),
				SHA256:       "def456",
				MachineState: "Idle",
				Notes:        gotCaptureReq["notes"],
			})
		case r.Method == http.MethodGet && r.URL.Path == "/vision/checkpoints/cp-2/image":
			imageDownloads++
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(imgBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// list with filters
	out, _, err := runCLI(t, false, "vision", "list", "--job", "job-42", "--limit", "5", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if lastListQuery != "job_id=job-42&limit=5" {
		t.Fatalf("unexpected vision list query: %q", lastListQuery)
	}
	if !strings.Contains(out, "Visual checkpoints") || !strings.Contains(out, "cp-1") || !strings.Contains(out, "pre_start") {
		t.Fatalf("unexpected vision list output:\n%s", out)
	}

	// capture with --out
	imgOut := filepath.Join(t.TempDir(), "snap.jpg")
	out, _, err = runCLI(t, false, "vision", "capture",
		"--stage", "pre_start",
		"--job", "job-42",
		"--notes", "vise locked",
		"--out", imgOut,
		"--url", srv.URL,
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotCaptureReq["stage"] != "pre_start" || gotCaptureReq["job_id"] != "job-42" || gotCaptureReq["notes"] != "vise locked" {
		t.Fatalf("unexpected capture payload: %+v", gotCaptureReq)
	}
	if imageDownloads != 1 {
		t.Fatalf("expected 1 image download, got %d", imageDownloads)
	}
	gotImg, err := os.ReadFile(imgOut)
	if err != nil || !bytes.Equal(gotImg, imgBytes) {
		t.Fatalf("downloaded image mismatch: err=%v len=%d", err, len(gotImg))
	}
	if !strings.Contains(out, "Visual checkpoint cp-2") || !strings.Contains(out, "Saved checkpoint image to "+imgOut) {
		t.Fatalf("unexpected vision capture output:\n%s", out)
	}

	// capture --json without --out does not download image
	jsonOut, _, err := runCLI(t, true, "vision", "capture", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if imageDownloads != 1 {
		t.Fatalf("expected no extra image download without --out, got %d", imageDownloads)
	}
	if !strings.Contains(jsonOut, `"stage":"manual"`) {
		t.Fatalf("unexpected vision capture JSON: %s", jsonOut)
	}

	// invalid limit
	if _, _, err := runCLI(t, false, "vision", "list", "--limit", "0", "--url", srv.URL); err == nil {
		t.Fatal("expected error for --limit 0")
	}
}

func TestToolLibraryThreadmillFlagsCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	var gotDef carvera.ToolDefinition

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/tool-library/7" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotDef); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(gotDef)
	}))
	defer srv.Close()

	out, _, err := runCLI(t, false, "tool-library", "set", "7",
		"--url", srv.URL,
		"--name", "M6 Single-Form Threadmill",
		"--kind", "threadmill",
		"--diameter", "4.5",
		"--stickout", "22",
		"--flute-length", "14",
		"--flutes", "3",
		"--pitch", "1.0",
		"--pitch-min", "0.5",
		"--tip-angle", "60",
		"--single-form",
		"--material", "carbide",
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotDef.Kind != "threadmill" || gotDef.PitchMM != 1.0 || gotDef.PitchMinMM != 0.5 || gotDef.TipAngleDeg != 60 || !gotDef.SingleForm {
		t.Fatalf("unexpected threadmill ToolDefinition: %+v", gotDef)
	}
	if !strings.Contains(out, "Pitch (mm)") || !strings.Contains(out, "Min pitch (mm)") || !strings.Contains(out, "Tip angle (deg)") || !strings.Contains(out, "Single form") {
		t.Fatalf("unexpected threadmill human output:\n%s", out)
	}
}
