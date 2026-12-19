package workspace

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func testSimSetup(sx, sy, sz float64) Setup {
	s := Default()
	s.Stock.Size = Vec3{sx, sy, sz}
	s.Stock.Pose = Pose{Position: Vec3{153, 111, 43.2}}
	// Put G54 origin at top-center of stock so G54 (0,0,0) maps to stock-local (0,0,sz).
	s.WorkOrigin = Pose{Position: Vec3{153, 111, 43.2 + sz}}
	return s
}

func makeRectPocketGCode(xMin, xMax, yMin, yMax, depth, stepover, feed, rpm float64) []byte {
	var b strings.Builder
	b.WriteString("G21 G90 G17 G54\n")
	b.WriteString(fmt.Sprintf("T1 M6\nS%.0f M3\n", rpm))
	b.WriteString(fmt.Sprintf("G0 X%.3f Y%.3f Z5.000\n", xMin, yMin))
	b.WriteString(fmt.Sprintf("G1 Z%.3f F%.1f\n", -depth, math.Min(feed, 100)))
	y := yMin
	dir := 1
	for {
		if dir > 0 {
			b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", xMax, y, feed))
		} else {
			b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", xMin, y, feed))
		}
		if y >= yMax-1e-9 {
			break
		}
		y += stepover
		if y > yMax {
			y = yMax
		}
		if dir > 0 {
			b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", xMax, y, feed))
		} else {
			b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", xMin, y, feed))
		}
		dir = -dir
	}
	b.WriteString("G0 Z5.000\nM5\nM30\n")
	return []byte(b.String())
}

func TestSimulateCutRectangularPocketVolume(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	toolDia := 4.0
	r := toolDia / 2.0
	// Target outer pocket dimensions: 30 mm x 20 mm x 3 mm deep.
	pocketL, pocketW, pocketD := 30.0, 20.0, 3.0
	prog := makeRectPocketGCode(
		-pocketL/2+r, pocketL/2-r,
		-pocketW/2+r, pocketW/2-r,
		pocketD, 1.5, 400, 12000,
	)

	start := time.Now()
	res, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.25,
		Material:     "delrin",
		DefaultTool: CutTool{
			Number:        1,
			Kind:          "endmill",
			DiameterMM:    toolDia,
			FluteLengthMM: 12,
			Flutes:        2,
		},
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("SimulateCut took too long: %v", elapsed)
	}

	expectedInitVol := 80.0 * 60.0 * 20.0
	if math.Abs(res.InitialVolumeMM3-expectedInitVol) > 1e-6 {
		t.Fatalf("InitialVolumeMM3 = %.3f, want %.3f", res.InitialVolumeMM3, expectedInitVol)
	}

	analyticalVol := pocketL * pocketW * pocketD // 1800 mm^3
	relErr := math.Abs(res.RemovedVolumeMM3-analyticalVol) / analyticalVol
	if relErr > 0.05 {
		t.Fatalf("RemovedVolumeMM3 = %.2f, analytical L*W*D = %.2f (relErr = %.3f > 0.05)", res.RemovedVolumeMM3, analyticalVol, relErr)
	}
	wantPct := (res.RemovedVolumeMM3 / expectedInitVol) * 100.0
	if math.Abs(res.RemovedPercent-wantPct) > 1e-6 {
		t.Fatalf("RemovedPercent = %.4f, want %.4f", res.RemovedPercent, wantPct)
	}
	if res.SHA256 == "" || len(res.MoveStats) == 0 {
		t.Fatalf("expected non-empty SHA256 and MoveStats")
	}

	// Ensure result serializes cleanly to JSON without NaN/Inf.
	if _, err := json.Marshal(res); err != nil {
		t.Fatalf("json.Marshal(CutSimResult) failed: %v", err)
	}
}

func TestSimulateCutCircularPocketAndHelicalRamp(t *testing.T) {
	setup := testSimSetup(60, 60, 20)
	toolDia := 4.0
	toolR := toolDia / 2.0
	// Helical ramp around radius 8 mm from Z=0 to Z=-3 mm, then flat circle at Z=-3 mm,
	// plus inner circle at radius 4 mm and center plunge to clear the entire R=10 mm disk.
	prog := []byte(`
G21 G90 G17 G54
T1 M6
S12000 M3
G0 X8 Y0 Z5
G1 Z0 F120
G3 X8 Y0 I-8 J0 Z-1.5 F300
G3 X8 Y0 I-8 J0 Z-3.0 F300
G3 X8 Y0 I-8 J0 F300
G1 X4 Y0 F300
G2 X4 Y0 I-4 J0 F300
G1 X0 Y0 F300
G0 Z5
M5
M30
`)

	res, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.25,
		Material:     "delrin",
		DefaultTool: CutTool{
			Number:        1,
			Kind:          "endmill",
			DiameterMM:    toolDia,
			FluteLengthMM: 12,
			Flutes:        2,
		},
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}

	// Outer swept pocket radius = 8 + toolR = 10 mm, depth = 3 mm.
	pocketR := 8.0 + toolR
	analyticalVol := math.Pi * pocketR * pocketR * 3.0
	relErr := math.Abs(res.RemovedVolumeMM3-analyticalVol) / analyticalVol
	if relErr > 0.05 {
		t.Fatalf("circular pocket RemovedVolumeMM3 = %.2f, analytical = %.2f (relErr = %.3f > 0.05)", res.RemovedVolumeMM3, analyticalVol, relErr)
	}

	foundG3Helix := false
	foundG2Arc := false
	for _, st := range res.MoveStats {
		if st.Motion == "G3" && st.RemovedVolumeMM3 > 0 {
			foundG3Helix = true
		}
		if st.Motion == "G2" && st.RemovedVolumeMM3 > 0 {
			foundG2Arc = true
		}
	}
	if !foundG3Helix || !foundG2Arc {
		t.Fatalf("expected both G3 helical ramp and G2 arc moves to remove material (G3=%v, G2=%v)", foundG3Helix, foundG2Arc)
	}
}

func TestSimulateCutBallnoseVsFlatEndmill(t *testing.T) {
	setup := testSimSetup(50, 40, 20)
	prog := []byte(`
G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-15 Y0 Z5
G1 Z-3 F100
G1 X15 Y0 F300
G0 Z5
M5
M30
`)

	flatRes, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.2,
		Material:     "delrin",
		DefaultTool: CutTool{
			Number:     1,
			Kind:       "endmill",
			DiameterMM: 6.0,
			Flutes:     2,
		},
	})
	if err != nil {
		t.Fatalf("flat SimulateCut failed: %v", err)
	}

	ballRes, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.2,
		Material:     "delrin",
		DefaultTool: CutTool{
			Number:     1,
			Kind:       "ballnose",
			DiameterMM: 6.0,
			Flutes:     2,
		},
	})
	if err != nil {
		t.Fatalf("ballnose SimulateCut failed: %v", err)
	}

	if ballRes.RemovedVolumeMM3 >= flatRes.RemovedVolumeMM3*0.92 {
		t.Fatalf("expected ballnose volume (%.2f) to be clearly smaller than flat endmill volume (%.2f)", ballRes.RemovedVolumeMM3, flatRes.RemovedVolumeMM3)
	}

	// Sample the cross-section at X ≈ 0 across Y = 0 and Y = 2 mm (tool radius = 3 mm).
	sampleHeight := func(g DexelGrid, x, y float64) float64 {
		ix := int(math.Floor((x + g.StockSize[0]/2) / g.DX))
		iy := int(math.Floor((y + g.StockSize[1]/2) / g.DY))
		return float64(g.Heights[iy*g.NX+ix])
	}

	flatCenter := sampleHeight(flatRes.Grid, 0, 0)
	flatOffset := sampleHeight(flatRes.Grid, 0, 2.0)
	ballCenter := sampleHeight(ballRes.Grid, 0, 0)
	ballOffset := sampleHeight(ballRes.Grid, 0, 2.0)

	// Flat endmill floor is flat at Z = 17.0 mm across both Y=0 and Y=2 mm.
	if math.Abs(flatCenter-17.0) > 0.05 || math.Abs(flatOffset-17.0) > 0.05 {
		t.Fatalf("flat endmill floor heights = (%.3f, %.3f), want ~17.0", flatCenter, flatOffset)
	}
	// Ballnose (R=3) at centerline is Z ≈ 17.0 mm, and at d=2.0 mm is 17 + 3 - sqrt(9 - 4) ≈ 17.764 mm.
	if math.Abs(ballCenter-17.0) > 0.05 {
		t.Fatalf("ballnose center height = %.3f, want ~17.0", ballCenter)
	}
	wantBallOffset := 17.0 + 3.0 - math.Sqrt(9.0-4.0)
	if math.Abs(ballOffset-wantBallOffset) > 0.15 {
		t.Fatalf("ballnose offset height at Y=2 = %.3f, want ~%.3f", ballOffset, wantBallOffset)
	}
	if ballOffset <= flatOffset+0.5 {
		t.Fatalf("expected ballnose curved wall (%.3f) to be significantly higher than flat floor (%.3f)", ballOffset, flatOffset)
	}
}

func TestSimulateCutRapidIntoClearedVsUncutStock(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, FluteLengthMM: 12, Flutes: 2}

	// Program 1: Clear a 20x20x5 pocket around (0,0), then rapid inside the cleared pocket at Z=-4.
	var clearedProg strings.Builder
	clearedProg.WriteString("G21 G90 G17 G54\nT1 M6\nS12000 M3\n")
	clearedProg.WriteString("G0 X-8 Y-8 Z5\n")
	for y := -8.0; y <= 8.0+1e-9; y += 2.0 {
		clearedProg.WriteString(fmt.Sprintf("G1 X-8 Y%.1f Z-5 F120\n", y))
		clearedProg.WriteString(fmt.Sprintf("G1 X8 Y%.1f Z-5 F300\n", y))
	}
	// Rapid within the already-cleared pocket at Z=-4 (above floor -5, below original stock top 0).
	clearedProg.WriteString("G0 X-6 Y-6 Z-4\n")
	clearedProg.WriteString("G0 X6 Y6 Z-4\n")
	clearedProg.WriteString("G0 Z5\nM5\nM30\n")

	resCleared, err := SimulateCut(setup, []byte(clearedProg.String()), CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "delrin",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut (cleared rapid) failed: %v", err)
	}
	for _, w := range resCleared.Warnings {
		if w.Code == "rapid_into_uncut_stock" {
			t.Fatalf("unexpected rapid_into_uncut_stock warning when rapiding through already-cleared pocket: %+v", w)
		}
	}

	// Program 2: Rapid directly across uncut stock at Z=-2.5.
	uncutProg := []byte(`
G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-30 Y0 Z5
G0 X-30 Y0 Z-2.5
G0 X30 Y0 Z-2.5
G0 Z5
M5
M30
`)
	resUncut, err := SimulateCut(setup, uncutProg, CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "delrin",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut (uncut rapid) failed: %v", err)
	}
	foundRapidWarn := false
	for _, w := range resUncut.Warnings {
		if w.Code == "rapid_into_uncut_stock" {
			foundRapidWarn = true
			if w.Severity != "error" {
				t.Errorf("rapid_into_uncut_stock severity = %q, want error", w.Severity)
			}
			if math.Abs(w.Metric-2.5) > 0.1 {
				t.Errorf("rapid_into_uncut_stock metric = %.3f, want ~2.5", w.Metric)
			}
		}
	}
	if !foundRapidWarn {
		t.Fatalf("expected rapid_into_uncut_stock warning for rapid across uncut stock, got %+v", resUncut.Warnings)
	}
}

func TestSimulateCutPhysicsWarningsAluminum6061(t *testing.T) {
	setup := testSimSetup(80, 60, 10)
	// Aggressive cut in aluminum_6061:
	// - 4 mm DOC (> 1.5 mm Carvera Air limit)
	// - Plunge at 300 mm/min (> 150 mm/min limit)
	// - Fast lateral feed 1500 mm/min at 8000 RPM with 2 flutes -> chip load 0.09375 mm/tooth (> 0.05) and huge MRR
	// - Final through-cut to Z=-11 mm on 10 mm stock -> through_cut_into_parallels
	aggressiveProg := []byte(`
G21 G90 G17 G54
T1 M6
S8000 M3
G0 X-20 Y0 Z5
G1 Z-4.0 F300
G1 X20 Y0 F1500
G1 Z-11.0 F100
G0 Z5
M5
M30
`)

	res, err := SimulateCut(setup, aggressiveProg, CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		DefaultTool: CutTool{
			Number:        1,
			Kind:          "endmill",
			DiameterMM:    6.0,
			FluteLengthMM: 12.0,
			Flutes:        2,
		},
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}

	seen := map[string]PhysicsWarning{}
	for _, w := range res.Warnings {
		seen[w.Code] = w
	}

	requiredCodes := []string{
		"excessive_depth_of_cut",
		"excessive_mrr",
		"excessive_chip_load",
		"excessive_plunge_rate",
		"through_cut_into_parallels",
	}
	for _, code := range requiredCodes {
		w, ok := seen[code]
		if !ok {
			t.Errorf("expected physics warning %q in aluminum_6061; warnings = %+v", code, res.Warnings)
			continue
		}
		if w.Line <= 0 || w.Message == "" || w.Metric <= w.Limit {
			t.Errorf("malformed warning %q: %+v", code, w)
		}
	}
	if res.PeakDepthMM < 3.9 {
		t.Errorf("PeakDepthMM = %.2f, want >= 4.0", res.PeakDepthMM)
	}
	if res.PeakMRRMM3PerSec <= 40.0 {
		t.Errorf("PeakMRRMM3PerSec = %.2f, want > 40.0", res.PeakMRRMM3PerSec)
	}
	if res.PeakChipLoadMM <= 0.05 {
		t.Errorf("PeakChipLoadMM = %.4f, want > 0.05", res.PeakChipLoadMM)
	}
}

func TestSimulateCutSnapshotsAndAutoResolution(t *testing.T) {
	// Large stock 400 x 300 mm with 0.15 mm requested resolution would need >5.3M cells,
	// so buildDexelGrid must scale resolution upward to at most 120,000 cells.
	setup := testSimSetup(400, 300, 20)
	prog := []byte(`
G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-20 Y0 Z5
G1 Z-1 F100
G1 X-10 Y0 F300
G1 X0 Y0 F300
G1 X10 Y0 F300
G1 X20 Y0 F300
G0 Z5
M5
M30
`)
	res, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.15,
		Material:     "delrin",
		MaxSnapshots: 3,
		DefaultTool:  CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, Flutes: 2},
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}
	if res.Grid.NX*res.Grid.NY > maxDexelCells {
		t.Fatalf("grid cells %d exceed cap %d", res.Grid.NX*res.Grid.NY, maxDexelCells)
	}
	if res.ResolutionMM <= 0.15 {
		t.Fatalf("expected resolution to scale upward from 0.15 mm, got %.3f", res.ResolutionMM)
	}
	if len(res.Snapshots) == 0 || len(res.Snapshots) > 3 {
		t.Fatalf("expected 1..3 snapshots, got %d", len(res.Snapshots))
	}
	for i := 1; i < len(res.Snapshots); i++ {
		if res.Snapshots[i].RemovedVolumeMM3 < res.Snapshots[i-1].RemovedVolumeMM3 {
			t.Errorf("snapshot %d removed volume decreased: %.2f < %.2f", i, res.Snapshots[i].RemovedVolumeMM3, res.Snapshots[i-1].RemovedVolumeMM3)
		}
	}
}

// buildSteppedBoxMesh constructs a closed stock-local mesh of size (sx, sy, sz)
// with a centered rectangular pocket of size (px, py) and floor at Z = pocketFloorZ.
func buildSteppedBoxMesh(sx, sy, sz, px, py, pocketFloorZ float64) Mesh {
	var pos []float64
	var idx []uint32

	addQuad := func(p0, p1, p2, p3 Vec3) {
		base := uint32(len(pos) / 3)
		for _, p := range []Vec3{p0, p1, p2, p3} {
			pos = append(pos, p[0], p[1], p[2])
		}
		idx = append(idx, base, base+1, base+2, base, base+2, base+3)
	}

	hx, hy := sx/2, sy/2
	hpx, hpy := px/2, py/2

	// Bottom face at Z = 0.
	addQuad(Vec3{-hx, -hy, 0}, Vec3{hx, -hy, 0}, Vec3{hx, hy, 0}, Vec3{-hx, hy, 0})

	// Four top rim strips at Z = sz surrounding the pocket opening [-hpx, +hpx] x [-hpy, +hpy].
	addQuad(Vec3{-hx, -hy, sz}, Vec3{hx, -hy, sz}, Vec3{hx, -hpy, sz}, Vec3{-hx, -hpy, sz}) // south rim
	addQuad(Vec3{-hx, hpy, sz}, Vec3{hx, hpy, sz}, Vec3{hx, hy, sz}, Vec3{-hx, hy, sz})     // north rim
	addQuad(Vec3{-hx, -hpy, sz}, Vec3{-hpx, -hpy, sz}, Vec3{-hpx, hpy, sz}, Vec3{-hx, hpy, sz})
	addQuad(Vec3{hpx, -hpy, sz}, Vec3{hx, -hpy, sz}, Vec3{hx, hpy, sz}, Vec3{hpx, hpy, sz})

	// Pocket floor at Z = pocketFloorZ.
	addQuad(Vec3{-hpx, -hpy, pocketFloorZ}, Vec3{hpx, -hpy, pocketFloorZ}, Vec3{hpx, hpy, pocketFloorZ}, Vec3{-hpx, hpy, pocketFloorZ})

	// Vertical pocket walls (zero XY area; ensures vertical triangles are skipped cleanly).
	addQuad(Vec3{-hpx, -hpy, pocketFloorZ}, Vec3{hpx, -hpy, pocketFloorZ}, Vec3{hpx, -hpy, sz}, Vec3{-hpx, -hpy, sz})
	addQuad(Vec3{-hpx, hpy, pocketFloorZ}, Vec3{hpx, hpy, pocketFloorZ}, Vec3{hpx, hpy, sz}, Vec3{-hpx, hpy, sz})
	addQuad(Vec3{-hpx, -hpy, pocketFloorZ}, Vec3{-hpx, hpy, pocketFloorZ}, Vec3{-hpx, hpy, sz}, Vec3{-hpx, -hpy, sz})
	addQuad(Vec3{hpx, -hpy, pocketFloorZ}, Vec3{hpx, hpy, pocketFloorZ}, Vec3{hpx, hpy, sz}, Vec3{hpx, -hpy, sz})

	return Mesh{
		Name:      "stepped_box",
		Positions: pos,
		Indices:   idx,
	}
}

func TestCADDiffSteppedBox(t *testing.T) {
	sx, sy, sz := 60.0, 40.0, 20.0
	px, py, pocketDepth := 30.0, 20.0, 4.0
	pocketFloorZ := sz - pocketDepth // 16.0 mm
	target := buildSteppedBoxMesh(sx, sy, sz, px, py, pocketFloorZ)
	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 2.0, FluteLengthMM: 12, Flutes: 2}
	r := tool.DiameterMM / 2.0

	t.Run("exact_pocket_in_tolerance", func(t *testing.T) {
		setup := testSimSetup(sx, sy, sz)
		prog := makeRectPocketGCode(-px/2+r, px/2-r, -py/2+r, py/2-r, pocketDepth, 0.8, 300, 12000)

		res, err := SimulateCut(setup, prog, CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "delrin",
			DefaultTool:  tool,
			TargetPart:   &target,
			ToleranceMM:  0.05,
		})
		if err != nil {
			t.Fatalf("SimulateCut failed: %v", err)
		}
		if res.CADDiff == nil {
			t.Fatalf("expected CADDiff to be populated")
		}
		diff := res.CADDiff
		if diff.EvaluatedCells == 0 {
			t.Fatalf("expected EvaluatedCells > 0")
		}
		if diff.InTolerancePercent <= 95.0 {
			t.Fatalf("InTolerancePercent = %.2f%%, want > 95%% (gouge=%d, uncut=%d, eval=%d)",
				diff.InTolerancePercent, diff.GougeCells, diff.UncutCells, diff.EvaluatedCells)
		}
		if diff.GougeCells != 0 {
			t.Fatalf("expected 0 gouge cells on exact pocket, got %d (max %.3f mm)", diff.GougeCells, diff.MaxGougeMM)
		}
		if _, err := json.Marshal(res); err != nil {
			t.Fatalf("json.Marshal failed: %v", err)
		}
	})

	t.Run("intentional_overcut_triggers_gouge", func(t *testing.T) {
		setup := testSimSetup(sx, sy, sz)
		// Cut exact pocket, then intentionally gouge 1.5 mm deeper at center (0, 0).
		baseProg := string(makeRectPocketGCode(-px/2+r, px/2-r, -py/2+r, py/2-r, pocketDepth, 0.8, 300, 12000))
		gougeProg := strings.Replace(baseProg, "M5\nM30\n", "G0 X0 Y0 Z5\nG1 Z-5.5 F100\nG0 Z5\nM5\nM30\n", 1)

		res, err := SimulateCut(setup, []byte(gougeProg), CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "delrin",
			DefaultTool:  tool,
			TargetPart:   &target,
			ToleranceMM:  0.05,
		})
		if err != nil {
			t.Fatalf("SimulateCut failed: %v", err)
		}
		diff := res.CADDiff
		if diff.GougeCells == 0 {
			t.Fatalf("expected GougeCells > 0 for intentional overcut")
		}
		if math.Abs(diff.MaxGougeMM-1.5) > 0.05 {
			t.Fatalf("MaxGougeMM = %.3f, want ~1.500", diff.MaxGougeMM)
		}
		// Worst gouge should be near stock center in plate coords (153, 111, 43.2 + 14.5 = 57.7).
		wantPlate := setup.Stock.Pose.Apply(Vec3{0, 0, sz - 5.5})
		if math.Hypot(diff.WorstGougePlate[0]-wantPlate[0], diff.WorstGougePlate[1]-wantPlate[1]) > 1.5 {
			t.Errorf("WorstGougePlate XY = (%.2f, %.2f), want near (%.2f, %.2f)",
				diff.WorstGougePlate[0], diff.WorstGougePlate[1], wantPlate[0], wantPlate[1])
		}
		if math.Abs(diff.WorstGougePlate[2]-wantPlate[2]) > 0.05 {
			t.Errorf("WorstGougePlate Z = %.2f, want %.2f", diff.WorstGougePlate[2], wantPlate[2])
		}
	})

	t.Run("skipped_area_triggers_uncut", func(t *testing.T) {
		setup := testSimSetup(sx, sy, sz)
		// Only cut the left half of the pocket (X from -14 to 0), leaving the right half uncut.
		prog := makeRectPocketGCode(-px/2+r, 0, -py/2+r, py/2-r, pocketDepth, 0.8, 300, 12000)

		res, err := SimulateCut(setup, prog, CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "delrin",
			DefaultTool:  tool,
			TargetPart:   &target,
			ToleranceMM:  0.05,
		})
		if err != nil {
			t.Fatalf("SimulateCut failed: %v", err)
		}
		diff := res.CADDiff
		if diff.UncutCells == 0 {
			t.Fatalf("expected UncutCells > 0 when right half of pocket was skipped")
		}
		if math.Abs(diff.MaxUncutMM-pocketDepth) > 0.05 {
			t.Fatalf("MaxUncutMM = %.3f, want ~%.3f", diff.MaxUncutMM, pocketDepth)
		}
		if diff.WorstUncutPlate[0] <= setup.Stock.Pose.Position[0] {
			t.Errorf("expected WorstUncutPlate X (%.2f) on right half (> %.2f)", diff.WorstUncutPlate[0], setup.Stock.Pose.Position[0])
		}
	})

	t.Run("rotated_stock_and_target_pose", func(t *testing.T) {
		setup := testSimSetup(sx, sy, sz)
		setup.Stock.Pose.Yaw = 30.0
		setup.WorkOrigin = Pose{Position: Vec3{153, 111, 43.2 + sz}, Yaw: 30.0}
		prog := makeRectPocketGCode(-px/2+r, px/2-r, -py/2+r, py/2-r, pocketDepth, 0.8, 300, 12000)

		res, err := SimulateCut(setup, prog, CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "delrin",
			DefaultTool:  tool,
			TargetPart:   &target,
			TargetPose:   &setup.Stock.Pose,
			ToleranceMM:  0.05,
		})
		if err != nil {
			t.Fatalf("SimulateCut rotated failed: %v", err)
		}
		if res.CADDiff.InTolerancePercent <= 95.0 {
			t.Fatalf("rotated InTolerancePercent = %.2f%%, want > 95%%", res.CADDiff.InTolerancePercent)
		}
	})

	t.Run("default_target_pose_plate_aligned_on_270_vise", func(t *testing.T) {
		// Even when a legacy setup arrives with Stock.Pose.Yaw=270 (and swapped Size),
		// SimulateCut normalizes stock to Plate axes and defaults TargetPose to Yaw=0.
		setup := testSimSetup(sy, sx, sz)
		setup.Stock.Pose.Yaw = 270.0
		prog := makeRectPocketGCode(-px/2+r, px/2-r, -py/2+r, py/2-r, pocketDepth, 0.8, 300, 12000)

		res, err := SimulateCut(setup, prog, CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "delrin",
			DefaultTool:  tool,
			TargetPart:   &target,
			ToleranceMM:  0.05,
		})
		if err != nil {
			t.Fatalf("SimulateCut 270° default TargetPose failed: %v", err)
		}
		if res.Grid.StockPose.Yaw != 0 {
			t.Fatalf("expected normalized Grid.StockPose.Yaw = 0, got %.3f", res.Grid.StockPose.Yaw)
		}
		if res.CADDiff == nil || res.CADDiff.InTolerancePercent <= 95.0 {
			t.Fatalf("expected >95%% in-tolerance with plate-aligned default TargetPose, got %+v", res.CADDiff)
		}
	})
}

func TestDexelToolProfilesAndMultiTool(t *testing.T) {
	setup := testSimSetup(50, 40, 20)

	// 90-degree V-bit plunge at X=-10, Y=0 to Z=-4, and 118-degree drill plunge at X=+10, Y=0 to Z=-4.
	prog := []byte(`
G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-10 Y0 Z5
G1 Z-4 F100
G0 Z5
T2 M6
S8000 M3
G0 X10 Y0 Z5
G1 Z-4 F80
G0 Z5
M5
M30
`)

	res, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.2,
		Material:     "delrin",
		Tools: map[int]CutTool{
			1: {Number: 1, Kind: "vbit", DiameterMM: 8.0, Flutes: 2},  // default 90 deg
			2: {Number: 2, Kind: "drill", DiameterMM: 6.0, Flutes: 2}, // default 118 deg
		},
	})
	if err != nil {
		t.Fatalf("SimulateCut multi-tool failed: %v", err)
	}

	sampleHeight := func(g DexelGrid, x, y float64) float64 {
		ix := int(math.Floor((x + g.StockSize[0]/2) / g.DX))
		iy := int(math.Floor((y + g.StockSize[1]/2) / g.DY))
		return float64(g.Heights[iy*g.NX+ix])
	}

	// V-bit 90 deg: z(d) = 16 + d. At d=2 mm -> z ≈ 18.0 mm.
	vbitOffset := sampleHeight(res.Grid, -10.0+2.0, 0)
	if math.Abs(vbitOffset-18.0) > 0.2 {
		t.Errorf("90-deg vbit height at d=2 = %.3f, want ~18.0", vbitOffset)
	}

	// Drill 118 deg: z(d) = 16 + d / tan(59 deg). At d=2 mm -> z ≈ 16 + 1.2017 = 17.202 mm.
	drillOffset := sampleHeight(res.Grid, 10.0+2.0, 0)
	wantDrill := 16.0 + 2.0/math.Tan(59.0*math.Pi/180.0)
	if math.Abs(drillOffset-wantDrill) > 0.2 {
		t.Errorf("118-deg drill height at d=2 = %.3f, want ~%.3f", drillOffset, wantDrill)
	}
}

func TestEngagementAngleSlotStepoverAndCornerSpike(t *testing.T) {
	setup := testSimSetup(80, 80, 20)
	tool := CutTool{
		Number:        1,
		Kind:          "endmill",
		DiameterMM:    4.0,
		FluteLengthMM: 12.0,
		StickoutMM:    20.0,
		Flutes:        2,
		ToolMaterial:  "carbide",
	}

	// Pass 1 (line 6): full 180-deg slot along Y=0 from X=-20 to X=+15.
	// Pass 2 (line 8): 25% stepover (1.0 mm in +Y -> analytical 60 deg) along Y=1.0 from X=+15 to X=-15.
	// Pass 3 (line 10): 20% stepover (0.8 mm in +Y -> analytical 53.1 deg) along Y=1.8 from X=-15 to X=+20,
	//   which runs past X=+15 into the uncut stock wall -> internal-corner engagement spike > 110 deg!
	prog := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-20 Y0 Z5
G1 Z-1.0 F100
G1 X15 Y0 F400
G1 X15 Y1.0 F400
G1 X-15 Y1.0 F400
G1 X-15 Y1.8 F400
G1 X20 Y1.8 F400
G0 Z5
M5
M30
`)

	res, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.25,
		Material:     "aluminum_6061",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}

	byLine := map[int]MoveCutStat{}
	for _, st := range res.MoveStats {
		byLine[st.Line] = st
	}

	slotStat, ok := byLine[6]
	if !ok {
		t.Fatalf("missing MoveCutStat for full-slot line 6")
	}
	if slotStat.EngagementAngleDeg < 165.0 || slotStat.EngagementAngleDeg > 180.0 {
		t.Errorf("full slot EngagementAngleDeg = %.2f, want in [165, 180]", slotStat.EngagementAngleDeg)
	}
	if slotStat.CuttingForceN <= 0 || slotStat.SpindlePowerW <= 0 || slotStat.DeflectionMM <= 0 {
		t.Errorf("expected positive physics metrics on full slot, got force=%.2f power=%.2f defl=%.5f",
			slotStat.CuttingForceN, slotStat.SpindlePowerW, slotStat.DeflectionMM)
	}

	// Verify StartPlate and EndPlate match setup.WorkOrigin transform.
	wantStart := setup.WorkOrigin.Apply(Vec3{-20, 0, -1})
	wantEnd := setup.WorkOrigin.Apply(Vec3{15, 0, -1})
	if norm(sub(slotStat.StartPlate, wantStart)) > 1e-6 || norm(sub(slotStat.EndPlate, wantEnd)) > 1e-6 {
		t.Errorf("plate endpoints = (%v -> %v), want (%v -> %v)", slotStat.StartPlate, slotStat.EndPlate, wantStart, wantEnd)
	}

	lightStat, ok := byLine[8]
	if !ok {
		t.Fatalf("missing MoveCutStat for 25%% stepover line 8")
	}
	if lightStat.EngagementAngleDeg < 45.0 || lightStat.EngagementAngleDeg > 75.0 {
		t.Errorf("25%% stepover EngagementAngleDeg = %.2f, want ~60 deg (in [45, 75])", lightStat.EngagementAngleDeg)
	}
	if lightStat.CuttingForceN >= slotStat.CuttingForceN {
		t.Errorf("expected 25%% stepover force (%.2f N) < full-slot force (%.2f N)", lightStat.CuttingForceN, slotStat.CuttingForceN)
	}

	cornerStat, ok := byLine[10]
	if !ok {
		t.Fatalf("missing MoveCutStat for internal-corner line 10")
	}
	if cornerStat.EngagementAngleDeg <= 110.0 {
		t.Errorf("internal-corner pass EngagementAngleDeg = %.2f, want > 110 deg", cornerStat.EngagementAngleDeg)
	}

	foundCornerWarn := false
	for _, w := range res.Warnings {
		if w.Code == "corner_engagement_spike" && w.Line == 10 {
			foundCornerWarn = true
			if w.Metric <= w.Limit {
				t.Errorf("corner_engagement_spike metric %.2f should exceed limit %.2f", w.Metric, w.Limit)
			}
		}
	}
	if !foundCornerWarn {
		t.Errorf("expected corner_engagement_spike warning on line 10; warnings = %+v", res.Warnings)
	}
	if res.PeakEngagementDeg < 165.0 || res.PeakForceN <= 0 || res.PeakPowerW <= 0 || res.PeakDeflectionMM <= 0 {
		t.Errorf("expected populated result peaks, got eng=%.1f force=%.2f power=%.2f defl=%.5f",
			res.PeakEngagementDeg, res.PeakForceN, res.PeakPowerW, res.PeakDeflectionMM)
	}
}

func TestDeflectionScalingStickoutDiameterAndMaterial(t *testing.T) {
	setup := testSimSetup(60, 40, 20)
	prog := []byte(`
G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-15 Y0 Z5
G1 Z-1.0 F100
G1 X15 Y0 F600
G0 Z5
M5
M30
`)

	runSim := func(tool CutTool) CutSimResult {
		t.Helper()
		res, err := SimulateCut(setup, prog, CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "aluminum_6061",
			DefaultTool:  tool,
		})
		if err != nil {
			t.Fatalf("SimulateCut(%+v) failed: %v", tool, err)
		}
		return res
	}

	shortCarbide := runSim(CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, StickoutMM: 15.0, Flutes: 2, ToolMaterial: "carbide"})
	longCarbide := runSim(CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, StickoutMM: 30.0, Flutes: 2, ToolMaterial: "carbide"})
	shortHSS := runSim(CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, StickoutMM: 15.0, Flutes: 2, ToolMaterial: "hss"})
	largeDiaCarbide := runSim(CutTool{Number: 1, Kind: "endmill", DiameterMM: 6.35, StickoutMM: 15.0, Flutes: 2, ToolMaterial: "carbide"})

	if shortCarbide.PeakDeflectionMM <= 0 {
		t.Fatalf("expected positive PeakDeflectionMM, got %.6f", shortCarbide.PeakDeflectionMM)
	}

	// Doubling stickout L from 15 to 30 mm must scale cantilever deflection by L^3 = 8.0x.
	stickoutRatio := longCarbide.PeakDeflectionMM / shortCarbide.PeakDeflectionMM
	if math.Abs(stickoutRatio-8.0) > 0.05 {
		t.Errorf("stickout 2x deflection ratio = %.4f, want 8.0 (L^3 scaling)", stickoutRatio)
	}

	// HSS (210 GPa) vs Carbide (600 GPa) must scale deflection by 600/210 ≈ 2.857x.
	matRatio := shortHSS.PeakDeflectionMM / shortCarbide.PeakDeflectionMM
	wantMatRatio := 600.0 / 210.0
	if math.Abs(matRatio-wantMatRatio) > 0.05 {
		t.Errorf("HSS/carbide deflection ratio = %.4f, want %.4f", matRatio, wantMatRatio)
	}

	// Doubling diameter D from 3.175 to 6.35 mm reduces deflection by D^4 = 16x at the same force.
	diaRatio := shortCarbide.PeakDeflectionMM / largeDiaCarbide.PeakDeflectionMM
	if diaRatio < 14.0 || diaRatio > 18.0 {
		t.Errorf("half-diameter deflection ratio = %.4f, want ~16.0 (1/D^4 scaling)", diaRatio)
	}

	// Long 30 mm stickout on 3.175 mm carbide cutting 1 mm slot at F600 in 6061 must exceed 0.04 mm warning.
	foundDeflWarn := false
	for _, w := range longCarbide.Warnings {
		if w.Code == "excessive_deflection" {
			foundDeflWarn = true
			if w.Metric <= 0.04 || w.Limit != 0.04 {
				t.Errorf("malformed excessive_deflection warning: %+v", w)
			}
		}
	}
	if !foundDeflWarn {
		t.Errorf("expected excessive_deflection warning for 30 mm stickout (peak=%.4f mm); warnings=%+v",
			longCarbide.PeakDeflectionMM, longCarbide.Warnings)
	}
}

func TestDexelSpindlePowerLimitAndThreadmill(t *testing.T) {
	setup := testSimSetup(60, 40, 20)

	// Aggressive 2.5 mm deep full slot with 6 mm tool at 12000 RPM, F1200 in 6061 exceeds 180 W Carvera Air limit.
	heavyProg := []byte(`
G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-15 Y0 Z5
G1 Z-2.5 F100
G1 X15 Y0 F1200
G0 Z5
M5
M30
`)
	res, err := SimulateCut(setup, heavyProg, CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		DefaultTool:  CutTool{Number: 1, Kind: "endmill", DiameterMM: 6.0, StickoutMM: 20.0, Flutes: 2},
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}
	if res.PeakPowerW <= 180.0 {
		t.Fatalf("expected PeakPowerW > 180 W for heavy 6061 slot, got %.2f W", res.PeakPowerW)
	}
	foundPowerWarn := false
	for _, w := range res.Warnings {
		if w.Code == "spindle_power_limit" {
			foundPowerWarn = true
			if w.Limit != 180.0 || w.Metric <= 180.0 {
				t.Errorf("malformed spindle_power_limit warning: %+v", w)
			}
		}
	}
	if !foundPowerWarn {
		t.Errorf("expected spindle_power_limit warning; warnings=%+v", res.Warnings)
	}

	// Verify threadmill kind is supported and treated as cylindrical cutter profile.
	mildProg := []byte(`
G21 G90 G17 G54
T1 M6
S10000 M3
G0 X-10 Y0 Z5
G1 Z-2.0 F100
G1 X10 Y0 F300
G0 Z5
M5
M30
`)
	tmRes, err := SimulateCut(setup, mildProg, CutSimOptions{
		ResolutionMM: 0.25,
		Material:     "delrin",
		DefaultTool:  CutTool{Number: 1, Kind: "threadmill", DiameterMM: 4.0, Flutes: 3},
	})
	if err != nil {
		t.Fatalf("SimulateCut(threadmill) failed: %v", err)
	}
	emRes, err := SimulateCut(setup, mildProg, CutSimOptions{
		ResolutionMM: 0.25,
		Material:     "delrin",
		DefaultTool:  CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, Flutes: 3},
	})
	if err != nil {
		t.Fatalf("SimulateCut(endmill) failed: %v", err)
	}
	if math.Abs(tmRes.RemovedVolumeMM3-emRes.RemovedVolumeMM3) > 1e-6 {
		t.Errorf("threadmill volume %.3f != flat endmill volume %.3f", tmRes.RemovedVolumeMM3, emRes.RemovedVolumeMM3)
	}

	// Invalid tool_material must return an error.
	if _, err := SimulateCut(setup, mildProg, CutSimOptions{
		DefaultTool: CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, ToolMaterial: "unobtanium"},
	}); err == nil {
		t.Errorf("expected error for unsupported tool_material")
	}
}

func TestSimulateCutG55AndPlaceStockWorkOrigin(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	opts := CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "delrin",
		DefaultTool:  CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, Flutes: 2},
	}
	progG54 := []byte("G21 G90 G17 G54\nT1 M6\nS10000 M3\nG0 X-10 Y0 Z5\nG1 Z-2.0 F100\nG1 X10 Y0 F300\nG0 Z5\nM5\nM30\n")
	progG55 := []byte("G21 G90 G17 G55\nT1 M6\nS10000 M3\nG0 X-10 Y0 Z5\nG1 Z-2.0 F100\nG1 X10 Y0 F300\nG0 Z5\nM5\nM30\n")

	res54, err := SimulateCut(setup, progG54, opts)
	if err != nil {
		t.Fatalf("SimulateCut(G54): %v", err)
	}
	res55, err := SimulateCut(setup, progG55, opts)
	if err != nil {
		t.Fatalf("SimulateCut(G55): %v", err)
	}
	if res55.RemovedVolumeMM3 <= 0 || math.Abs(res55.RemovedVolumeMM3-res54.RemovedVolumeMM3) > 1e-6 {
		t.Fatalf("G55 removed volume %.3f != G54 %.3f", res55.RemovedVolumeMM3, res54.RemovedVolumeMM3)
	}

	// PlaceStock aligns default WorkOrigin to the newly placed stock front-left-top corner.
	s := Default()
	s.Stock.Size = Vec3{100, 60, 12}
	prevFixed, err := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if err != nil {
		t.Fatalf("PreviewJaws(mount): %v", err)
	}
	prevStock, err := PreviewJaws(JawRequest{Setup: prevFixed.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatalf("PreviewJaws(place-stock): %v", err)
	}
	lo, hi := StockBox(prevStock.Setup.Stock).Bounds()
	wantOrigin := Vec3{lo[0], lo[1], hi[2]}
	for i := 0; i < 3; i++ {
		if math.Abs(prevStock.Setup.WorkOrigin.Position[i]-wantOrigin[i]) > 1e-6 {
			t.Fatalf("PlaceStock WorkOrigin[%d] = %.4f, want %.4f", i, prevStock.Setup.WorkOrigin.Position[i], wantOrigin[i])
		}
	}

	// Custom WorkOrigin (e.g. stock top center) is preserved across PlaceStock.
	custom := prevFixed.Setup
	custom.WorkOrigin = Pose{Position: Vec3{150, 110, 55.2}}
	prevCustom, err := PreviewJaws(JawRequest{Setup: custom, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatalf("PreviewJaws(place-stock custom): %v", err)
	}
	if prevCustom.Setup.WorkOrigin != custom.WorkOrigin {
		t.Fatalf("custom WorkOrigin was overwritten: got %+v, want %+v", prevCustom.Setup.WorkOrigin, custom.WorkOrigin)
	}
}

func TestSimulateCutPerCodeWarningCapAndCounts(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, FluteLengthMM: 12.0, StickoutMM: 20.0, Flutes: 2, ToolMaterial: "carbide"}

	// Generate >250 spindle_power_limit warnings across short cutting segments, followed by one late excessive_plunge_rate.
	// The per-code cap must keep WarningCounts exact and preserve the late excessive_plunge_rate detail in Warnings.
	var sb strings.Builder
	sb.WriteString("G21 G90 G17 G54\nT1 M6\nS12000 M3\nG0 X-35 Y-15 Z5\nG1 Z-2.5 F100\n")
	for i := 0; i < 320; i++ {
		x := -34.8 + float64(i)*0.2
		sb.WriteString(fmt.Sprintf("G1 X%.2f Y-15 F1500\n", x))
	}
	sb.WriteString("G0 Z5\nG0 X20 Y15 Z1\nG1 Z-2.0 F260\nG0 Z5\nM5\nM30\n")

	res, err := SimulateCut(setup, []byte(sb.String()), CutSimOptions{
		ResolutionMM: 0.25,
		Material:     "aluminum_6061",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}
	if res.WarningCounts["spindle_power_limit"] <= maxPhysicsWarningsPerCode {
		t.Fatalf("expected >%d spindle_power_limit counts, got %v", maxPhysicsWarningsPerCode, res.WarningCounts)
	}
	if !res.WarningsTruncated {
		t.Fatalf("expected WarningsTruncated=true when a single warning code exceeds %d", maxPhysicsWarningsPerCode)
	}
	if res.WarningCounts["excessive_plunge_rate"] != 1 {
		t.Fatalf("expected exact excessive_plunge_rate count=1, got %v", res.WarningCounts)
	}
	foundLatePlunge := false
	for _, w := range res.Warnings {
		if w.Code == "excessive_plunge_rate" {
			foundLatePlunge = true
			break
		}
	}
	if !foundLatePlunge {
		t.Fatalf("late excessive_plunge_rate warning was dropped from Warnings despite per-code cap; counts=%v", res.WarningCounts)
	}
}

func TestSimulateCutNoPhantomFloat32RecutAndMRRCap(t *testing.T) {
	// Stock height 28.15 at Pose.Z = 43.2 -> WorkOrigin.Z = 71.35.
	// At Z=-1.15, (71.35 - 1.15) - 43.2 = 26.999999999999986 < float32(27.0), which previously
	// caused already-cut cells to re-cut by ~1e-14 mm and inflate stepover engagement to 180 deg.
	setup := testSimSetup(76.5, 64.0, 28.15)
	tool := CutTool{Number: 11, Kind: "endmill", DiameterMM: 6.35, FluteLengthMM: 19.05, StickoutMM: 29.8, Flutes: 1, ToolMaterial: "carbide"}

	prog := []byte(`G21 G90 G17 G54
T11 M6
S12000 M3
G0 X-41.425 Y-28.825 Z5
G1 Z-1.15 F120
G1 X41.425 Y-28.825 Z-1.15 F400
G1 X41.425 Y-25.825 Z-1.15 F400
G1 X-41.425 Y-25.825 Z-1.15 F400
G1 X-41.425 Y-22.825 Z-1.15 F400
G1 X41.425 Y-22.825 Z-1.15 F400
G0 Z5
M5
M30
`)
	res, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 0.75,
		Material:     "6061-T6",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}
	byLine := map[int]MoveCutStat{}
	for _, st := range res.MoveStats {
		byLine[st.Line] = st
	}
	// Pass 2 (line 8) and Pass 3 (line 10) are 3.0 mm stepovers (~47% of 6.35 mm -> ~87 deg analytically).
	for _, ln := range []int{8, 10} {
		st, ok := byLine[ln]
		if !ok {
			t.Fatalf("missing MoveCutStat for line %d", ln)
		}
		if st.EngagementAngleDeg > 110.0 {
			t.Errorf("line %d engagement = %.1f deg (phantom float32 re-cut?), want <= 110 deg", ln, st.EngagementAngleDeg)
		}
	}

	// Micro-move (0.01 mm at F150, 1.0 mm depth) must not report an unphysical MRR spike from dexel snapping.
	microProg := []byte(`G21 G90 G17 G54
T11 M6
S12000 M3
G0 X0 Y0 Z5
G1 Z-1.0 F120
G1 X0.01 Y0.01 Z-1.0 F150
G0 Z5
M5
M30
`)
	mRes, err := SimulateCut(setup, microProg, CutSimOptions{
		ResolutionMM: 1.0,
		Material:     "6061-T6",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut(microProg) failed: %v", err)
	}
	// Physical ceiling for 6.35 mm cutter at 1.0 mm depth and 150 mm/min (2.5 mm/s) is 15.875 mm^3/s.
	if mRes.PeakMRRMM3PerSec > 20.0 {
		t.Errorf("micro-move PeakMRRMM3PerSec = %.1f mm3/s, want <= 20.0 mm3/s", mRes.PeakMRRMM3PerSec)
	}
	if mRes.WarningCounts["excessive_mrr"] != 0 {
		t.Errorf("micro-move triggered excessive_mrr warnings: %v", mRes.WarningCounts)
	}
}

func TestSimulateCutDetectsSteepTightUnpeckedHelixAndClearsWithPecks(t *testing.T) {
	setup := testSimSetup(60.0, 72.0, 20.0)
	tool := CutTool{
		Number:        1,
		Kind:          "endmill",
		DiameterMM:    3.175,
		FluteLengthMM: 12,
		StickoutMM:    18,
		Flutes:        1,
		ToolMaterial:  "carbide",
	}

	// 1. Reproduce real Op 1 Hole 2 stall: 3.30 mm hole (0.0625 mm orbit radius)
	// helically plunged 10 mm deep with 0.10 mm pitch (14.3 deg ramp) and ZERO peck retracts.
	var unpecked strings.Builder
	unpecked.WriteString("G21 G90 G17 G54\nM3 S12000\nG0 Z5\nG0 X0 Y0.0625\nG1 Z0 F260\n")
	z := 0.0
	for i := 0; i < 100; i++ {
		z -= 0.05
		unpecked.WriteString(fmt.Sprintf("G3 X0 Y-0.0625 Z%.4f I0 J-0.0625 F260\n", z))
		z -= 0.05
		unpecked.WriteString(fmt.Sprintf("G3 X0 Y0.0625 Z%.4f I0 J0.0625 F260\n", z))
	}
	unpecked.WriteString("G0 Z15\nM5\nM30\n")

	uRes, err := SimulateCut(setup, []byte(unpecked.String()), CutSimOptions{
		ResolutionMM: 1.0,
		Material:     "6061-T6",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut(unpecked) failed: %v", err)
	}
	if uRes.WarningCounts["steep_tight_helix"] < 1 {
		t.Fatalf("expected steep_tight_helix warning for 10mm unpecked 0.0625mm-orbit helix, got counts=%v", uRes.WarningCounts)
	}

	// 2. Same hole depth with full chip-clearing peck retracts every 2.0 mm must clear steep_tight_helix.
	var pecked strings.Builder
	pecked.WriteString("G21 G90 G17 G54\nM3 S12000\nG0 Z5\nG0 X0 Y0.0625\n")
	z = 0.0
	for peck := 0; peck < 5; peck++ {
		pecked.WriteString(fmt.Sprintf("G1 X0 Y0.0625 Z%.4f F300\n", z))
		for i := 0; i < 20; i++ {
			z -= 0.05
			pecked.WriteString(fmt.Sprintf("G3 X0 Y-0.0625 Z%.4f I0 J-0.0625 F100\n", z))
			z -= 0.05
			pecked.WriteString(fmt.Sprintf("G3 X0 Y0.0625 Z%.4f I0 J0.0625 F100\n", z))
		}
		pecked.WriteString("G0 X0 Y0 Z2\nG0 X0 Y0.0625 Z2\n")
	}
	pecked.WriteString("G0 Z15\nM5\nM30\n")

	pRes, err := SimulateCut(setup, []byte(pecked.String()), CutSimOptions{
		ResolutionMM: 1.0,
		Material:     "6061-T6",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("SimulateCut(pecked) failed: %v", err)
	}
	if pRes.WarningCounts["steep_tight_helix"] != 0 {
		t.Fatalf("expected 0 steep_tight_helix warnings with 2mm chip-clearing pecks, got counts=%v", pRes.WarningCounts)
	}
}

func TestSimulateCutPriorProgramsPrecarve(t *testing.T) {
	setup := testSimSetup(56, 70, 18.5)

	tool := CutTool{Number: 11, DiameterMM: 6.35, Flutes: 1, Kind: "endmill"}
	prior := []byte("G90 G21\nS12000 M3\nG0 Z5\nG0 X-20 Y-20\nG1 Z-4 F150\nG1 X20 Y-20 F600\nG1 X20 Y-15 F600\nG1 X-20 Y-15 F600\nG1 X-20 Y-10 F600\nG1 X20 Y-10 F600\nG0 Z15\nM5\nM30\n")
	followClean := []byte("G90 G21\nS12000 M3\nG0 Z5\nG0 X-10 Y-15\nG0 Z-2.5\nG1 Z-4.5 F150\nG1 X10 Y-15 F500\nG0 Z15\nM5\nM30\n")
	followUncut := []byte("G90 G21\nS12000 M3\nG0 Z5\nG0 X-10 Y20\nG0 Z-2.5\nG1 Z-4.5 F150\nG1 X10 Y20 F500\nG0 Z15\nM5\nM30\n")

	withoutPrior, err := SimulateCut(setup, followClean, CutSimOptions{ResolutionMM: 1.0, Material: "aluminum_6061", DefaultTool: tool})
	if err != nil {
		t.Fatalf("SimulateCut(withoutPrior): %v", err)
	}
	if withoutPrior.WarningCounts["rapid_into_uncut_stock"] == 0 {
		t.Fatalf("expected rapid_into_uncut_stock without prior pre-carve, got %v", withoutPrior.WarningCounts)
	}

	withPrior, err := SimulateCut(setup, followClean, CutSimOptions{ResolutionMM: 1.0, Material: "aluminum_6061", DefaultTool: tool, PriorPrograms: [][]byte{prior}})
	if err != nil {
		t.Fatalf("SimulateCut(withPrior): %v", err)
	}
	if withPrior.WarningCounts["rapid_into_uncut_stock"] != 0 {
		t.Fatalf("expected 0 rapid_into_uncut_stock with prior pre-carve, got %v", withPrior.WarningCounts)
	}

	stillBlocked, err := SimulateCut(setup, followUncut, CutSimOptions{ResolutionMM: 1.0, Material: "aluminum_6061", DefaultTool: tool, PriorPrograms: [][]byte{prior}})
	if err != nil {
		t.Fatalf("SimulateCut(stillBlocked): %v", err)
	}
	if stillBlocked.WarningCounts["rapid_into_uncut_stock"] == 0 {
		t.Fatalf("expected rapid_into_uncut_stock on still-uncut region even with prior pre-carve, got %v", stillBlocked.WarningCounts)
	}
}

func TestSimulateCutDetectsRapidFloorSkimAndClearsWithRetract(t *testing.T) {
	setup := testSimSetup(56, 70, 18.5)
	tool := CutTool{Number: 11, DiameterMM: 6.35, Flutes: 1, Kind: "endmill"}

	// Reproduce Op 2C.1 missing layer-end Z retract: mill across floor at Z=-1.0,
	// then G0 diagonally back across the milled floor without lifting Z.
	dragProg := []byte(
		"G90 G21\nS12000 M3\nG0 Z5\nG0 X-20 Y-20\n" +
			"G1 Z-1.0 F150\nG1 X20 Y-20 F600\nG1 X20 Y-16 F600\nG1 X-20 Y-16 F600\n" +
			"G0 X20 Y-20\n" +
			"G0 Z15\nM5\nM30\n",
	)
	dragRes, err := SimulateCut(setup, dragProg, CutSimOptions{ResolutionMM: 0.5, Material: "aluminum_6061", DefaultTool: tool})
	if err != nil {
		t.Fatalf("SimulateCut(dragProg): %v", err)
	}
	if dragRes.WarningCounts["rapid_skims_stock"] == 0 {
		t.Fatalf("expected rapid_skims_stock warning for un-retracted diagonal floor rapid, got %v", dragRes.WarningCounts)
	}

	// Same layer with a +1.0 mm Z retract before returning must clear rapid_skims_stock.
	cleanProg := []byte(
		"G90 G21\nS12000 M3\nG0 Z5\nG0 X-20 Y-20\n" +
			"G1 Z-1.0 F150\nG1 X20 Y-20 F600\nG1 X20 Y-16 F600\nG1 X-20 Y-16 F600\n" +
			"G0 Z0.0\nG0 X20 Y-20\n" +
			"G0 Z15\nM5\nM30\n",
	)
	cleanRes, err := SimulateCut(setup, cleanProg, CutSimOptions{ResolutionMM: 0.5, Material: "aluminum_6061", DefaultTool: tool})
	if err != nil {
		t.Fatalf("SimulateCut(cleanProg): %v", err)
	}
	if cleanRes.WarningCounts["rapid_skims_stock"] != 0 {
		t.Fatalf("expected 0 rapid_skims_stock with Z retract before return rapid, got %v (warnings=%+v)", cleanRes.WarningCounts, cleanRes.Warnings)
	}
}

func TestSimulateCutDetectsRapidStepWallSkimAndClearsWithClearance(t *testing.T) {
	setup := testSimSetup(56, 70, 18.5)
	flat := CutTool{Number: 11, DiameterMM: 6.35, Flutes: 1, Kind: "endmill"}
	ball := CutTool{Number: 20, DiameterMM: 3.175, Flutes: 2, Kind: "ballnose"}

	// Pre-carve a lower step (Y <= 13.0) down to Z=-8.5, leaving a tall vertical tower wall at Y > 13.0 (Z=0.0).
	var stepBuilder strings.Builder
	stepBuilder.WriteString("G90 G21\nS12000 M3\nG0 Z5\n")
	for _, y := range []float64{-20, -15, -10, -5, 0, 5, 9.825} {
		stepBuilder.WriteString(fmt.Sprintf("G0 X-30 Y%.3f\nG1 Z-8.5 F200\nG1 X30 Y%.3f F600\nG0 Z2\n", y, y))
	}
	stepBuilder.WriteString("G0 Z15\nM5\nM30\n")
	prior := []byte(stepBuilder.String())

	// Reproduce Op 2C.4 T20 ball-nose return rapid: cutter edge flush against Y=13.0 tower wall
	// (Y = 13.0 - 1.5875 = 11.4125) at Z=-5.6 (still below Z=0 tower top).
	skimWall := []byte(
		"G90 G21\nS12000 M3\nG0 Z5\nG0 X-20 Y11.4125\n" +
			"G1 Z-8.5 F150\nG1 X20 Y11.4125 F500\n" +
			"G0 Z-5.6\nG0 X-20 Y11.4125\n" +
			"G0 Z15\nM5\nM30\n",
	)
	skimRes, err := SimulateCut(setup, skimWall, CutSimOptions{
		ResolutionMM:  0.5,
		Material:      "aluminum_6061",
		DefaultTool:   ball,
		Tools:         map[int]CutTool{11: flat, 20: ball},
		PriorPrograms: [][]byte{prior},
	})
	if err != nil {
		t.Fatalf("SimulateCut(skimWall): %v", err)
	}
	if skimRes.WarningCounts["rapid_skims_stock"] == 0 {
		t.Fatalf("expected rapid_skims_stock warning for ball-nose rapid flush against tower wall, got %v", skimRes.WarningCounts)
	}

	// Stepping laterally clear by 1.0 mm (Y=10.4125) OR retracting above tower top (Z=+2.0) clears the warning.
	clearWall := []byte(
		"G90 G21\nS12000 M3\nG0 Z5\nG0 X-20 Y11.4125\n" +
			"G1 Z-8.5 F150\nG1 X20 Y11.4125 F500\n" +
			"G0 Z2.0\nG0 X-20 Y11.4125\n" +
			"G0 Z15\nM5\nM30\n",
	)
	clearRes, err := SimulateCut(setup, clearWall, CutSimOptions{
		ResolutionMM:  0.5,
		Material:      "aluminum_6061",
		DefaultTool:   ball,
		Tools:         map[int]CutTool{11: flat, 20: ball},
		PriorPrograms: [][]byte{prior},
	})
	if err != nil {
		t.Fatalf("SimulateCut(clearWall): %v", err)
	}
	if clearRes.WarningCounts["rapid_skims_stock"] != 0 {
		t.Fatalf("expected 0 rapid_skims_stock when retracting above tower wall, got %v (warnings=%+v)", clearRes.WarningCounts, clearRes.Warnings)
	}
}

func TestSimulateCutDetectsThreadmillRadialOverloadFlatLeadInAndRPMLimit(t *testing.T) {
	setup := testSimSetup(56, 70, 18.5)
	tm := CutTool{Number: 52, DiameterMM: 4.0, Flutes: 3, Kind: "threadmill", FluteLengthMM: 15, StickoutMM: 19}

	// 1. Reproduce Dec 18 failed M5 threadmill: S14500 (>13000 ceiling), flat Z=-12 lead-in,
	//    and 2 aggressive radial passes (Pass 1 R=0.394 -> 0.294 mm radial step!).
	badProg := []byte(
		"G90 G21 G17 G54\nS14500 M3\nG0 Z15\nG0 X0 Y0\nG0 Z2\n" +
			"G1 Z-12.000 F135\n" +
			"G3 X0.394 Y0.000 I0.197 J0.000 F55\n" +
			"G3 X0.394 Y0.000 Z-11.200 I-0.394 J0.000 F55\n" +
			"G3 X0.394 Y0.000 Z-10.400 I-0.394 J0.000 F55\n" +
			"G3 X0.394 Y0.000 Z-9.600 I-0.394 J0.000 F55\n" +
			"G0 Z15\nM5\nM30\n",
	)
	badRes, err := SimulateCut(setup, badProg, CutSimOptions{ResolutionMM: 0.5, Material: "aluminum_6061", DefaultTool: tm})
	if err != nil {
		t.Fatalf("SimulateCut(badProg): %v", err)
	}
	for _, code := range []string{"spindle_rpm_exceeds_limit", "threadmill_flat_leadin", "threadmill_excessive_radial_step"} {
		if badRes.WarningCounts[code] == 0 {
			t.Fatalf("expected %s warning for aggressive 2-pass flat-leadin S14500 threadmill, got %v", code, badRes.WarningCounts)
		}
	}

	// 2. Reproduce Dec 13 CamCraft succeeded M5 threadmill: S10000, helical Z-ramped lead-in/out,
	//    5 progressive passes (0.087 mm radial step each) + 1 spring pass with 180-deg half-arcs.
	var good strings.Builder
	good.WriteString("G90 G21 G17 G54\nS10000 M3\nG0 Z15\nG0 X0 Y0\n")
	passes := []struct {
		r float64
		f float64
	}{
		{0.187, 19}, {0.273, 26}, {0.360, 34}, {0.446, 40}, {0.533, 46}, {0.533, 46},
	}
	for _, p := range passes {
		good.WriteString("G1 X0 Y0 Z-12.000 F120\n")
		good.WriteString(fmt.Sprintf("G3 X0 Y%.3f Z-11.800 I0 J%.3f F%.0f\n", p.r, p.r/2.0, p.f))
		z := -11.800
		for turn := 0; turn < 6; turn++ {
			z += 0.400
			good.WriteString(fmt.Sprintf("G3 X0 Y%.3f Z%.3f I0 J%.3f F%.0f\n", -p.r, z, -p.r, p.f))
			z += 0.400
			good.WriteString(fmt.Sprintf("G3 X0 Y%.3f Z%.3f I0 J%.3f F%.0f\n", p.r, z, p.r, p.f))
		}
		good.WriteString(fmt.Sprintf("G3 X0 Y0 Z%.3f I0 J%.3f F%.0f\n", z+0.200, -p.r/2.0, p.f))
	}
	good.WriteString("G0 Z15\nM5\nM30\n")

	goodRes, err := SimulateCut(setup, []byte(good.String()), CutSimOptions{ResolutionMM: 0.5, Material: "aluminum_6061", DefaultTool: tm})
	if err != nil {
		t.Fatalf("SimulateCut(goodProg): %v", err)
	}
	for _, code := range []string{"spindle_rpm_exceeds_limit", "threadmill_flat_leadin", "threadmill_excessive_radial_step"} {
		if goodRes.WarningCounts[code] != 0 {
			t.Fatalf("expected 0 %s warnings for CamCraft 5+1 pass helical S10000 threadmill, got %v (warnings=%+v)", code, goodRes.WarningCounts, goodRes.Warnings)
		}
	}
}




