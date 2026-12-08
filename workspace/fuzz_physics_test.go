package workspace

import (
	"cncdeck/gcode"
	"encoding/binary"
	"math"
	"math/rand"
	"strings"
	"testing"
)

func makeFuzzSetup(sx, sy, sz float64) Setup {
	s := Default()
	s.Stock.Removed = false
	s.Stock.Size = Vec3{sx, sy, sz}
	s.Stock.Pose = Pose{Position: Vec3{sx / 2, sy / 2, 0}}
	s.WorkOrigin = Pose{Position: Vec3{0, 0, sz}}
	return s
}

func assertFiniteCutSimResult(t *testing.T, res CutSimResult) {
	t.Helper()
	vals := []struct {
		name string
		v    float64
	}{
		{"ResolutionMM", res.ResolutionMM},
		{"InitialVolumeMM3", res.InitialVolumeMM3},
		{"RemovedVolumeMM3", res.RemovedVolumeMM3},
		{"RemovedPercent", res.RemovedPercent},
		{"PeakMRRMM3PerSec", res.PeakMRRMM3PerSec},
		{"PeakDepthMM", res.PeakDepthMM},
		{"PeakChipLoadMM", res.PeakChipLoadMM},
		{"PeakEngagementDeg", res.PeakEngagementDeg},
		{"PeakForceN", res.PeakForceN},
		{"PeakPowerW", res.PeakPowerW},
		{"PeakDeflectionMM", res.PeakDeflectionMM},
		{"EstimatedSeconds", res.EstimatedSeconds},
	}
	for _, item := range vals {
		if !finite(item.v) || item.v < 0 {
			t.Fatalf("invalid CutSimResult.%s = %v", item.name, item.v)
		}
	}
	for i, st := range res.MoveStats {
		if !finite(st.PathLengthMM) || !finite(st.DurationSec) || !finite(st.RemovedVolumeMM3) ||
			!finite(st.MaxDepthMM) || !finite(st.EstimatedWidthMM) || !finite(st.MRRMM3PerSec) ||
			!finite(st.ChipLoadMM) || !finite(st.EngagementAngleDeg) || !finite(st.CuttingForceN) ||
			!finite(st.SpindlePowerW) || !finite(st.DeflectionMM) {
			t.Fatalf("MoveStats[%d] contains non-finite value: %+v", i, st)
		}
	}
	for i, h := range res.Grid.Heights {
		if math.IsNaN(float64(h)) || math.IsInf(float64(h), 0) || h < -1e-4 {
			t.Fatalf("Grid.Heights[%d] invalid: %v", i, h)
		}
	}
}

func FuzzSimulateCut(f *testing.F) {
	seeds := [][]byte{
		[]byte("G21 G90 G17 G54\nT3\nM3 S12000\nG0 Z5\nG0 X5 Y5\nG1 Z-1 F150\nG1 X25 Y5 F500\nG2 X25 Y15 I0 J5 F400\nG1 X5 Y15\nG0 Z5\nM5\nM30\n"),
		[]byte("G21 G90 G54\nM3 S10000\nG0 X10 Y10 Z-2\nG1 X20 Y20 Z-12 F600\n"),
		[]byte("G20 G91 G54\nG1 X0.5 Y0.5 Z-0.1 F20\n"),
		[]byte("(empty comment only)\n"),
		[]byte("G21 G90 G54\nG1 XNaN YInf\n"),
	}
	for _, s := range seeds {
		f.Add(s, 1.0, 3.175, 20.0, uint8(0))
		f.Add(s, 0.75, 6.0, 25.0, uint8(3))
	}
	materials := []string{"aluminum_6061", "aluminum_7075", "brass", "delrin", "acrylic", "fr4", "hardwood", "unknown_mat"}

	f.Fuzz(func(t *testing.T, program []byte, resMM, diamMM, stickoutMM float64, matIdx uint8) {
		if len(program) > 8192 {
			program = program[:8192]
		}
		// Skip arbitrary inputs with coordinates > 500 mm away from stock to keep
		// fuzz step iteration fast (tracked separately as a dexel clipping item).
		zero := 0.0
		if rep, ierr := gcode.Inspect(program, gcode.Setup{
			AllowMultiTool: true,
			TLO:            &zero,
			G92:            []float64{0, 0, 0},
			WorkOffsets:    map[string][]float64{"G54": {0, 0, 0}},
		}); ierr == nil {
			if wb, ok := rep.WorkBounds["G54"]; ok {
				for _, axis := range []string{"X", "Y"} {
					if ex, ok := wb[axis]; ok && (math.Abs(ex.Min) > 500 || math.Abs(ex.Max) > 500) {
						return
					}
				}
			}
		}

		// Keep valid fuzz resolutions >= 0.5 mm on a 30x30x10 stock so every fuzz
		// execution runs in under a millisecond, while still passing invalid
		// values (< 0.15, > 2.0, NaN, Inf) straight through to test error paths.
		if finite(resMM) && resMM >= minDexelResolutionMM && resMM < 0.5 {
			resMM = 0.5
		}
		if finite(diamMM) && diamMM > 50 {
			diamMM = 50
		}

		setup := makeFuzzSetup(30, 30, 10)
		mat := materials[int(matIdx)%len(materials)]
		res, err := SimulateCut(setup, program, CutSimOptions{
			ResolutionMM: resMM,
			Material:     mat,
			DefaultTool: CutTool{
				Number:        1,
				Kind:          "endmill",
				DiameterMM:    diamMM,
				FluteLengthMM: 12,
				StickoutMM:    stickoutMM,
				Flutes:        2,
				ToolMaterial:  "carbide",
			},
			MaxSnapshots: 3,
		})
		if err != nil {
			return
		}
		assertFiniteCutSimResult(t, res)
	})
}

func FuzzOptimizeGCodeFeeds(f *testing.F) {
	f.Add([]byte("G21 G90 G17 G54\nM3 S12000\nG0 Z5\nG0 X5 Y5\nG1 Z-1.0 F150\nG1 X25 Y5 F1000\nG1 X25 Y20 F1000\nG0 Z5\nM5\nM30\n"), 20.0, 0.02, 150.0)
	f.Add([]byte("G21 G90 G17 G54\nM3 S12000\nG0 Z5\nG0 X10 Y10\nG1 Z-0.5 F120\nG2 X20 Y10 I5 J0 F800\nM5\nM30\n"), 15.0, 0.015, 120.0)
	f.Add([]byte("G1 X10 Y10\n"), math.NaN(), 0.02, 150.0)

	f.Fuzz(func(t *testing.T, program []byte, maxForce, maxDefl, maxPower float64) {
		if len(program) > 4096 {
			program = program[:4096]
		}
		zero := 0.0
		if rep, ierr := gcode.Inspect(program, gcode.Setup{
			AllowMultiTool: true,
			TLO:            &zero,
			G92:            []float64{0, 0, 0},
			WorkOffsets:    map[string][]float64{"G54": {0, 0, 0}},
		}); ierr == nil {
			if wb, ok := rep.WorkBounds["G54"]; ok {
				for _, axis := range []string{"X", "Y"} {
					if ex, ok := wb[axis]; ok && (math.Abs(ex.Min) > 300 || math.Abs(ex.Max) > 300) {
						return
					}
				}
			}
		}

		setup := makeFuzzSetup(30, 30, 10)
		res, err := OptimizeGCodeFeeds(setup, program, CutSimOptions{
			ResolutionMM: 1.0,
			Material:     "aluminum_6061",
			DefaultTool: CutTool{
				Number:        3,
				Kind:          "endmill",
				DiameterMM:    3.175,
				FluteLengthMM: 12,
				StickoutMM:    25,
				Flutes:        2,
				ToolMaterial:  "carbide",
			},
		}, FeedOptimizeOptions{
			Material:        "aluminum_6061",
			MaxForceN:       maxForce,
			MaxDeflectionMM: maxDefl,
			MaxPowerW:       maxPower,
		})
		if err != nil {
			return
		}
		for _, v := range []float64{
			res.OriginalSeconds, res.OptimizedSeconds, res.TimeDeltaPercent,
			res.OriginalPeakForceN, res.OptimizedPeakForceN,
			res.OriginalPeakDeflectionMM, res.OptimizedPeakDeflectionMM,
			res.OriginalPeakPowerW, res.OptimizedPeakPowerW,
		} {
			if !finite(v) {
				t.Fatalf("non-finite OptimizeGCodeFeeds metric: %+v", res)
			}
		}
		assertFiniteCutSimResult(t, res.BeforeSim)
		assertFiniteCutSimResult(t, res.AfterSim)
	})
}

func FuzzExportSTL(f *testing.F) {
	f.Add(uint8(4), uint8(4), []byte{0, 0, 32, 65, 0, 0, 160, 64, 0, 0, 0, 64, 0, 0, 128, 63}, 15.0)
	f.Add(uint8(0), uint8(4), []byte{1, 2, 3, 4}, 0.0)
	f.Add(uint8(3), uint8(2), []byte{0xFF, 0xFF, 0xFF, 0x7F, 0x00, 0x00, 0x80, 0x7F, 0x00, 0x00, 0x80, 0xBF}, math.NaN())

	f.Fuzz(func(t *testing.T, rawNX, rawNY uint8, rawHeights []byte, yaw float64) {
		nx := int(rawNX % 25)
		ny := int(rawNY % 25)
		n := nx * ny
		heights := make([]float32, n)
		for i := 0; i < n; i++ {
			off := i * 4
			if off+4 <= len(rawHeights) {
				bits := binary.LittleEndian.Uint32(rawHeights[off : off+4])
				heights[i] = math.Float32frombits(bits)
			} else {
				heights[i] = 10.0
			}
		}
		grid := DexelGrid{
			NX:        nx,
			NY:        ny,
			StockSize: Vec3{40, 30, 10},
			DX:        40.0 / math.Max(1, float64(nx)),
			DY:        30.0 / math.Max(1, float64(ny)),
			Heights:   heights,
		}
		if data, sum, err := ExportDexelSTL(grid); err == nil {
			wantBytes := stlHeaderBytes + stlCountBytes + int(sum.TriangleCount)*stlTriangleBytes
			if len(data) != wantBytes {
				t.Fatalf("ExportDexelSTL byte count %d != %d", len(data), wantBytes)
			}
			hdrCount := binary.LittleEndian.Uint32(data[80:84])
			if hdrCount != sum.TriangleCount {
				t.Fatalf("ExportDexelSTL header count %d != summary %d", hdrCount, sum.TriangleCount)
			}
			if !finiteVec(sum.BoundsMin) || !finiteVec(sum.BoundsMax) {
				t.Fatalf("ExportDexelSTL non-finite bounds: min=%v max=%v", sum.BoundsMin, sum.BoundsMax)
			}
		}

		setup := Default()
		setup.WorkOrigin = Pose{Position: Vec3{20, 20, 30}, Yaw: yaw}
		if data, sum, err := ExportObstaclesSTL(setup, &setup.WorkOrigin); err == nil {
			wantBytes := stlHeaderBytes + stlCountBytes + int(sum.TriangleCount)*stlTriangleBytes
			if len(data) != wantBytes {
				t.Fatalf("ExportObstaclesSTL byte count %d != %d", len(data), wantBytes)
			}
			if !finiteVec(sum.BoundsMin) || !finiteVec(sum.BoundsMax) {
				t.Fatalf("ExportObstaclesSTL non-finite bounds: min=%v max=%v", sum.BoundsMin, sum.BoundsMax)
			}
		}
	})
}

func TestCuttingPhysicsClosedForm(t *testing.T) {
	// Closed-form full-slot cut in aluminum_6061:
	//   Kc1.1 = 700 MPa, mc = 0.25
	//   D = 3.175 mm, 2 flutes, L = 25.0 mm, carbide E = 600,000 MPa
	//   RPM = 12,000, F = 480 mm/min => fz = 480 / (12000 * 2) = 0.02 mm/tooth
	//   ap = 1.0 mm, full-slot engagement = 180 deg => aeRatio = 1.0, hm = fz
	const (
		kc11     = 700.0
		mc       = 0.25
		diamMM   = 3.175
		flutes   = 2
		stickout = 25.0
		rpm      = 12000.0
		feed     = 480.0
		ap       = 1.0
		eCarbide = 600000.0
		eHSS     = 210000.0
	)

	fz := feed / (rpm * float64(flutes))
	hm := fz // full slot: ae/D = 1 => sqrt(ae/D) = 1
	wantForceN := kc11 * ap * math.Pow(hm, 1.0-mc)
	vcMS := math.Pi * diamMM * rpm / 60000.0
	wantPowerW := wantForceN * vcMS
	fr := 0.45 * wantForceN
	coreDia := 0.8 * diamMM
	inertia := math.Pi * math.Pow(coreDia, 4) / 64.0
	wantDeflCarbide := (fr * math.Pow(stickout, 3)) / (3.0 * eCarbide * inertia)
	wantDeflHSS := (fr * math.Pow(stickout, 3)) / (3.0 * eHSS * inertia)

	setup := makeFuzzSetup(40, 20, 10)
	program := strings.Join([]string{
		"G21 G90 G17 G54",
		"T3",
		"M3 S12000",
		"G0 Z5",
		"G0 X6 Y10",
		"G1 Z-1.0 F120",
		"G1 X34 Y10 F480",
		"G0 Z5",
		"M5",
		"M30",
	}, "\n") + "\n"

	carbideRes, err := SimulateCut(setup, []byte(program), CutSimOptions{
		ResolutionMM: 0.15,
		Material:     "aluminum_6061",
		DefaultTool: CutTool{
			Number:        3,
			Kind:          "endmill",
			DiameterMM:    diamMM,
			FluteLengthMM: 12.0,
			StickoutMM:    stickout,
			Flutes:        flutes,
			ToolMaterial:  "carbide",
		},
	})
	if err != nil {
		t.Fatalf("SimulateCut(carbide) failed: %v", err)
	}

	var slotStat *MoveCutStat
	for i := range carbideRes.MoveStats {
		if carbideRes.MoveStats[i].Line == 7 {
			slotStat = &carbideRes.MoveStats[i]
			break
		}
	}
	if slotStat == nil {
		t.Fatalf("did not find line 7 slotting move in MoveStats: %+v", carbideRes.MoveStats)
	}

	if math.Abs(slotStat.EngagementAngleDeg-180.0) > 1e-6 {
		t.Fatalf("expected 180° full-slot engagement, got %.3f°", slotStat.EngagementAngleDeg)
	}
	if math.Abs(slotStat.MaxDepthMM-ap) > 1e-4 {
		t.Fatalf("expected ap=%.4f mm, got %.6f mm", ap, slotStat.MaxDepthMM)
	}
	if relErr := math.Abs(slotStat.CuttingForceN-wantForceN) / wantForceN; relErr > 1e-4 {
		t.Fatalf("CuttingForceN = %.6f N, want %.6f N (relErr=%.6g)", slotStat.CuttingForceN, wantForceN, relErr)
	}
	if relErr := math.Abs(slotStat.SpindlePowerW-wantPowerW) / wantPowerW; relErr > 1e-4 {
		t.Fatalf("SpindlePowerW = %.6f W, want %.6f W (relErr=%.6g)", slotStat.SpindlePowerW, wantPowerW, relErr)
	}
	if relErr := math.Abs(slotStat.DeflectionMM-wantDeflCarbide) / wantDeflCarbide; relErr > 1e-4 {
		t.Fatalf("DeflectionMM(carbide) = %.6f mm, want %.6f mm (relErr=%.6g)", slotStat.DeflectionMM, wantDeflCarbide, relErr)
	}

	// Verify HSS modulus scales deflection by exact ratio E_carbide / E_hss with identical force & power.
	hssRes, err := SimulateCut(setup, []byte(program), CutSimOptions{
		ResolutionMM: 0.15,
		Material:     "aluminum_6061",
		DefaultTool: CutTool{
			Number:        3,
			Kind:          "endmill",
			DiameterMM:    diamMM,
			FluteLengthMM: 12.0,
			StickoutMM:    stickout,
			Flutes:        flutes,
			ToolMaterial:  "hss",
		},
	})
	if err != nil {
		t.Fatalf("SimulateCut(hss) failed: %v", err)
	}
	var hssStat *MoveCutStat
	for i := range hssRes.MoveStats {
		if hssRes.MoveStats[i].Line == 7 {
			hssStat = &hssRes.MoveStats[i]
			break
		}
	}
	if hssStat == nil {
		t.Fatal("missing line 7 in HSS simulation")
	}
	if math.Abs(hssStat.CuttingForceN-wantForceN)/wantForceN > 1e-4 {
		t.Fatalf("HSS CuttingForceN = %.6f, want %.6f", hssStat.CuttingForceN, wantForceN)
	}
	if math.Abs(hssStat.DeflectionMM-wantDeflHSS)/wantDeflHSS > 1e-4 {
		t.Fatalf("HSS DeflectionMM = %.6f, want %.6f", hssStat.DeflectionMM, wantDeflHSS)
	}
}

func TestOptiPathGeometryPreservation(t *testing.T) {
	setup := makeFuzzSetup(60, 50, 12)
	// Multi-feature pocket + G2/G3 arcs + rapids in aluminum_6061.
	// High feed (F1200) and long stickout (28 mm) push force and deflection
	// above target limits so OptimizeGCodeFeeds decelerates cutting passes.
	program := strings.Join([]string{
		"(OptiPath geometry preservation test)",
		"G21 G90 G17 G54",
		"T3",
		"M3 S12000",
		"G0 Z10",
		"G0 X10 Y10",
		"G1 Z-1.4 F120",
		"G1 X45 Y10 F1200",
		"G3 X50 Y15 I0 J5 F1200",
		"G1 X50 Y35 F1200",
		"G3 X45 Y40 I-5 J0 F1200",
		"G1 X15 Y40 F1200",
		"G2 X10 Y35 I0 J-5 F1200",
		"G1 X10 Y12 F1200",
		"G0 Z10",
		"G0 X15 Y15",
		"G1 Z-1.4 F120",
		"G1 X44 Y15 F1100",
		"G1 X44 Y34 F1100",
		"G0 Z12",
		"M5",
		"M30",
	}, "\n") + "\n"

	res, err := OptimizeGCodeFeeds(setup, []byte(program), CutSimOptions{
		ResolutionMM: 0.4,
		Material:     "aluminum_6061",
		DefaultTool: CutTool{
			Number:        3,
			Kind:          "endmill",
			DiameterMM:    3.175,
			FluteLengthMM: 12.0,
			StickoutMM:    28.0,
			Flutes:        2,
			ToolMaterial:  "carbide",
		},
	}, FeedOptimizeOptions{
		Material:        "aluminum_6061",
		MaxForceN:       24.0,
		MaxDeflectionMM: 0.020,
		MaxPowerW:       150.0,
	})
	if err != nil {
		t.Fatalf("OptimizeGCodeFeeds failed: %v", err)
	}

	// (a) Peak cutting force and peak deflection strictly drop.
	if res.SlowedLines == 0 {
		t.Fatalf("expected SlowedLines > 0, got %+v", res)
	}
	if !(res.OptimizedPeakForceN < res.OriginalPeakForceN) {
		t.Fatalf("expected peak force to strictly drop: before=%.4f N after=%.4f N",
			res.OriginalPeakForceN, res.OptimizedPeakForceN)
	}
	if !(res.OptimizedPeakDeflectionMM < res.OriginalPeakDeflectionMM) {
		t.Fatalf("expected peak deflection to strictly drop: before=%.5f mm after=%.5f mm",
			res.OriginalPeakDeflectionMM, res.OptimizedPeakDeflectionMM)
	}

	// (b) Every single XYZ/IJK coordinate in optimized G-code matches original within < 1e-4 mm.
	zero := 0.0
	inspSetup := gcode.Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{0, 0, 10},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		G92:              []float64{0, 0, 0},
		TLO:              &zero,
		Rotations:        map[string]float64{"G54": 0},
	}
	origInsp, err := gcode.Inspect([]byte(program), inspSetup)
	if err != nil {
		t.Fatalf("Inspect original failed: %v", err)
	}
	optInsp, err := gcode.Inspect([]byte(res.OptimizedProgram), inspSetup)
	if err != nil {
		t.Fatalf("Inspect optimized failed: %v", err)
	}
	if !optInsp.GeometryComplete {
		t.Fatalf("optimized program geometry incomplete: %+v", optInsp.Issues)
	}
	if len(origInsp.Moves) != len(optInsp.Moves) {
		t.Fatalf("move count mismatch: orig=%d opt=%d", len(origInsp.Moves), len(optInsp.Moves))
	}
	for i, om := range origInsp.Moves {
		pm := optInsp.Moves[i]
		if om.Motion != pm.Motion {
			t.Fatalf("move %d motion changed: %s -> %s", i, om.Motion, pm.Motion)
		}
		for axis := 0; axis < 3; axis++ {
			if (om.Start[axis] == nil) != (pm.Start[axis] == nil) || (om.End[axis] == nil) != (pm.End[axis] == nil) {
				t.Fatalf("move %d axis %d nil mismatch", i, axis)
			}
			if om.Start[axis] != nil && math.Abs(*om.Start[axis]-*pm.Start[axis]) >= 1e-4 {
				t.Fatalf("move %d Start[%d] drifted: orig=%.6f opt=%.6f", i, axis, *om.Start[axis], *pm.Start[axis])
			}
			if om.End[axis] != nil && math.Abs(*om.End[axis]-*pm.End[axis]) >= 1e-4 {
				t.Fatalf("move %d End[%d] drifted: orig=%.6f opt=%.6f", i, axis, *om.End[axis], *pm.End[axis])
			}
		}
		if (om.Arc == nil) != (pm.Arc == nil) {
			t.Fatalf("move %d arc presence changed", i)
		}
		if om.Arc != nil {
			if math.Abs(om.Arc.Center[0]-pm.Arc.Center[0]) >= 1e-4 ||
				math.Abs(om.Arc.Center[1]-pm.Arc.Center[1]) >= 1e-4 ||
				math.Abs(om.Arc.Radius-pm.Arc.Radius) >= 1e-4 ||
				math.Abs(om.Arc.Sweep-pm.Arc.Sweep) >= 1e-4 ||
				om.Arc.Clockwise != pm.Arc.Clockwise {
				t.Fatalf("move %d arc altered: orig=%+v opt=%+v", i, om.Arc, pm.Arc)
			}
		}
	}

	// (c) Rapids (G0) are never altered.
	origLines := strings.Split(program, "\n")
	optLines := strings.Split(res.OptimizedProgram, "\n")
	if len(origLines) != len(optLines) {
		t.Fatalf("line count changed: orig=%d opt=%d", len(origLines), len(optLines))
	}
	rapidCount := 0
	for i, origLine := range origLines {
		if strings.HasPrefix(strings.TrimSpace(origLine), "G0 ") {
			rapidCount++
			if optLines[i] != origLine {
				t.Fatalf("G0 rapid on line %d was altered:\n got: %q\nwant: %q", i+1, optLines[i], origLine)
			}
		}
	}
	if rapidCount < 4 {
		t.Fatalf("expected at least 4 G0 lines verified, got %d", rapidCount)
	}
}

// --- Independent O(N) brute-force segment-triangle distance reference ---

func refClosestPointOnSegment(p, a, b Vec3) Vec3 {
	ab := sub(b, a)
	denom := dot(ab, ab)
	if denom <= 1e-18 {
		return a
	}
	t := dot(sub(p, a), ab) / denom
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return add(a, mul(ab, t))
}

func refSegmentTriangleDistSq(a, b, v0, v1, v2 Vec3) float64 {
	// 1. Check Möller-Trumbore ray-triangle intersection along [0, 1].
	dir := sub(b, a)
	e1 := sub(v1, v0)
	e2 := sub(v2, v0)
	h := cross(dir, e2)
	det := dot(e1, h)
	if math.Abs(det) > 1e-12 {
		invDet := 1.0 / det
		s := sub(a, v0)
		u := invDet * dot(s, h)
		if u >= -1e-9 && u <= 1.0+1e-9 {
			q := cross(s, e1)
			v := invDet * dot(dir, q)
			if v >= -1e-9 && u+v <= 1.0+1e-9 {
				t := invDet * dot(e2, q)
				if t >= -1e-9 && t <= 1.0+1e-9 {
					return 0
				}
			}
		}
	}

	// 2. Endpoint-to-triangle distance using barycentric projection.
	best := math.Inf(1)
	for _, p := range [2]Vec3{a, b} {
		// Project p onto triangle plane and check inside; also check all 3 edges.
		n := cross(e1, e2)
		nLenSq := dot(n, n)
		if nLenSq > 1e-18 {
			tPlane := dot(sub(v0, p), n) / nLenSq
			proj := add(p, mul(n, tPlane))
			// Barycentric test for proj inside (v0, v1, v2).
			c0 := dot(cross(sub(v1, v0), sub(proj, v0)), n)
			c1 := dot(cross(sub(v2, v1), sub(proj, v1)), n)
			c2 := dot(cross(sub(v0, v2), sub(proj, v2)), n)
			if c0 >= -1e-12 && c1 >= -1e-12 && c2 >= -1e-12 {
				if d := distSq3(p, proj); d < best {
					best = d
				}
			}
		}
		for _, edge := range [3][2]Vec3{{v0, v1}, {v1, v2}, {v2, v0}} {
			cp := refClosestPointOnSegment(p, edge[0], edge[1])
			if d := distSq3(p, cp); d < best {
				best = d
			}
		}
	}

	// 3. Segment-to-edge distance via analytical 2x2 quadratic minimization over [0,1]^2.
	for _, edge := range [3][2]Vec3{{v0, v1}, {v1, v2}, {v2, v0}} {
		_, _, d := closestPointsSegments(a, b, edge[0], edge[1])
		if d < best {
			best = d
		}
	}
	return best
}

func TestBVHMatchesBruteForceCollision(t *testing.T) {
	// Build a deterministic 200-triangle 3D fixture mesh: 16 boxes (192 tris)
	// plus 2 tetrahedra (8 tris) = 200 triangles spread across a 120x100x50 volume.
	rng := rand.New(rand.NewSource(42))
	var positions []float64
	var indices []uint32

	appendBox := func(cx, cy, cz, dx, dy, dz, yaw float64) {
		base := uint32(len(positions) / 3)
		p := Pose{Position: Vec3{cx, cy, cz}, Yaw: yaw}
		hx, hy, hz := dx*0.5, dy*0.5, dz*0.5
		corners := [8]Vec3{
			{-hx, -hy, -hz}, {hx, -hy, -hz}, {hx, hy, -hz}, {-hx, hy, -hz},
			{-hx, -hy, hz}, {hx, -hy, hz}, {hx, hy, hz}, {-hx, hy, hz},
		}
		for _, c := range corners {
			w := p.Apply(c)
			positions = append(positions, w[0], w[1], w[2])
		}
		for _, tri := range boxFaceTriangles {
			indices = append(indices, base+uint32(tri[0]), base+uint32(tri[1]), base+uint32(tri[2]))
		}
	}

	for i := 0; i < 16; i++ {
		cx := -40.0 + rng.Float64()*80.0
		cy := -35.0 + rng.Float64()*70.0
		cz := 5.0 + rng.Float64()*35.0
		dx := 4.0 + rng.Float64()*14.0
		dy := 4.0 + rng.Float64()*14.0
		dz := 4.0 + rng.Float64()*14.0
		yaw := -90.0 + rng.Float64()*180.0
		appendBox(cx, cy, cz, dx, dy, dz, yaw)
	}
	// Add 2 tetrahedra (4 triangles each = 8 triangles -> total 200 triangles).
	for k := 0; k < 2; k++ {
		base := uint32(len(positions) / 3)
		ox := -20.0 + float64(k)*40.0
		verts := [4]Vec3{
			{ox, -10, 5},
			{ox + 12, -10, 5},
			{ox + 6, 4, 8},
			{ox + 6, -4, 22},
		}
		for _, v := range verts {
			positions = append(positions, v[0], v[1], v[2])
		}
		tetTris := [4][3]uint32{{0, 2, 1}, {0, 1, 3}, {1, 2, 3}, {2, 0, 3}}
		for _, tri := range tetTris {
			indices = append(indices, base+tri[0], base+tri[1], base+tri[2])
		}
	}

	mesh := Mesh{Name: "fixture-200", Positions: positions, Indices: indices}
	pose := Pose{Position: Vec3{15.5, -8.25, 3.0}, Yaw: 27.5}
	bvh := BuildBVH(mesh, pose)
	if bvh.TriangleCount() != 200 {
		t.Fatalf("TriangleCount = %d, want 200", bvh.TriangleCount())
	}

	// Build transformed triangle list for the O(N) brute-force reference.
	type refTri struct{ v0, v1, v2 Vec3 }
	refTris := make([]refTri, 0, 200)
	for i := 0; i+2 < len(indices); i += 3 {
		getV := func(idx uint32) Vec3 {
			return pose.Apply(Vec3{positions[3*idx], positions[3*idx+1], positions[3*idx+2]})
		}
		refTris = append(refTris, refTri{getV(indices[i]), getV(indices[i+1]), getV(indices[i+2])})
	}

	const numQueries = 300
	hits := 0
	misses := 0
	for q := 0; q < numQueries; q++ {
		a := Vec3{-55 + rng.Float64()*140, -55 + rng.Float64()*110, -5 + rng.Float64()*60}
		b := Vec3{-55 + rng.Float64()*140, -55 + rng.Float64()*110, -5 + rng.Float64()*60}
		radius := 0.5 + rng.Float64()*5.5

		bvhPt, bvhHit := bvh.SegmentHits(a, b, radius)

		// Direct O(N) brute-force minimum distance across all 200 triangles.
		minDistSq := math.Inf(1)
		for _, tr := range refTris {
			if d := refSegmentTriangleDistSq(a, b, tr.v0, tr.v1, tr.v2); d < minDistSq {
				minDistSq = d
			}
		}
		bruteHit := minDistSq <= radius*radius+bvhGeomEpsilon

		if bruteHit && !bvhHit {
			t.Fatalf("query %d FALSE NEGATIVE: a=%v b=%v r=%.4f bruteMinDist=%.6f",
				q, a, b, radius, math.Sqrt(minDistSq))
		}
		if bvhHit != bruteHit {
			t.Fatalf("query %d mismatch: bvhHit=%v bruteHit=%v a=%v b=%v r=%.4f bruteMinDist=%.6f",
				q, bvhHit, bruteHit, a, b, radius, math.Sqrt(minDistSq))
		}
		if bvhHit {
			hits++
			// Verify hit point lies on segment a->b and within radius of the mesh.
			closestOnSeg := refClosestPointOnSegment(bvhPt, a, b)
			if math.Sqrt(distSq3(bvhPt, closestOnSeg)) > 1e-6 {
				t.Fatalf("query %d hit point %v does not lie on segment %v->%v", q, bvhPt, a, b)
			}
			ptMinDistSq := math.Inf(1)
			for _, tr := range refTris {
				if d := refSegmentTriangleDistSq(bvhPt, bvhPt, tr.v0, tr.v1, tr.v2); d < ptMinDistSq {
					ptMinDistSq = d
				}
			}
			if math.Sqrt(ptMinDistSq) > radius+1e-5 {
				t.Fatalf("query %d hit point distance %.6f exceeds radius %.6f", q, math.Sqrt(ptMinDistSq), radius)
			}
		} else {
			misses++
		}
	}
	if hits == 0 || misses == 0 {
		t.Fatalf("expected mix of hits and misses across 300 queries, got hits=%d misses=%d", hits, misses)
	}
	t.Logf("BVH vs brute-force across %d queries on 200 triangles: %d hits, %d misses, 0 disagreements",
		numQueries, hits, misses)
}

type parsedSTLTriangle struct {
	normal Vec3
	v      [3]Vec3
}

func decodeBinarySTLForManifold(t *testing.T, data []byte) []parsedSTLTriangle {
	t.Helper()
	if len(data) < stlHeaderBytes+stlCountBytes {
		t.Fatalf("STL too short: %d bytes", len(data))
	}
	count := binary.LittleEndian.Uint32(data[80:84])
	wantLen := 84 + 50*int(count)
	if len(data) != wantLen {
		t.Fatalf("STL byte length %d != expected %d for %d triangles", len(data), wantLen, count)
	}
	readVec := func(off int) Vec3 {
		return Vec3{
			float64(math.Float32frombits(binary.LittleEndian.Uint32(data[off : off+4]))),
			float64(math.Float32frombits(binary.LittleEndian.Uint32(data[off+4 : off+8]))),
			float64(math.Float32frombits(binary.LittleEndian.Uint32(data[off+8 : off+12]))),
		}
	}
	tris := make([]parsedSTLTriangle, count)
	for i := uint32(0); i < count; i++ {
		off := 84 + int(i)*50
		tris[i] = parsedSTLTriangle{
			normal: readVec(off),
			v: [3]Vec3{
				readVec(off + 12),
				readVec(off + 24),
				readVec(off + 36),
			},
		}
	}
	return tris
}

// verifyClosedManifoldAndVolume verifies every directed half-edge has an exact
// opposite twin (watertight closed oriented manifold) and returns the signed
// divergence-theorem volume V = (1/6) * sum(v0 . (v1 x v2)).
func verifyClosedManifoldAndVolume(t *testing.T, label string, tris []parsedSTLTriangle, strictSingleUse bool) float64 {
	t.Helper()
	type vertKey struct{ x, y, z uint32 }
	type edgeKey struct{ a, b vertKey }
	keyOf := func(v Vec3) vertKey {
		canon := func(f float64) uint32 {
			f32 := float32(f)
			if f32 == 0 {
				return 0 // unify -0.0 and +0.0
			}
			return math.Float32bits(f32)
		}
		return vertKey{canon(v[0]), canon(v[1]), canon(v[2])}
	}

	edgeCounts := make(map[edgeKey]int, len(tris)*3)
	var signedVol6 float64
	for _, tr := range tris {
		k0, k1, k2 := keyOf(tr.v[0]), keyOf(tr.v[1]), keyOf(tr.v[2])
		if k0 == k1 || k1 == k2 || k2 == k0 {
			t.Fatalf("%s: degenerate triangle with coincident vertices: %+v", label, tr.v)
		}
		edgeCounts[edgeKey{k0, k1}]++
		edgeCounts[edgeKey{k1, k2}]++
		edgeCounts[edgeKey{k2, k0}]++
		signedVol6 += dot(tr.v[0], cross(tr.v[1], tr.v[2]))
	}
	for ek, cnt := range edgeCounts {
		twin := edgeKey{ek.b, ek.a}
		if edgeCounts[twin] != cnt {
			t.Fatalf("%s: half-edge %+v count=%d does not match opposite twin count=%d (not watertight manifold)",
				label, ek, cnt, edgeCounts[twin])
		}
		if strictSingleUse && cnt != 1 {
			t.Fatalf("%s: non-manifold edge %+v shared by %d faces (want 1)", label, ek, cnt)
		}
	}
	return signedVol6 / 6.0
}

func TestExportSTLManifoldAndVolume(t *testing.T) {
	// 1. ExportObstaclesSTL with rotated fixtures (SMW vise + rotated toe clamp + plate).
	setup := Default()
	rotClamp, err := NewFixtureFromPreset("smw_toe_clamp", "rot-clamp-1", Pose{Position: Vec3{55, 65, 17.8}, Yaw: 35.0}, "")
	if err != nil {
		t.Fatalf("NewFixtureFromPreset failed: %v", err)
	}
	setup.Fixtures = append(setup.Fixtures, rotClamp)
	workOrigin := Pose{Position: Vec3{90, 70, 50}, Yaw: 12.5}

	obsSTL, obsSum, err := ExportObstaclesSTL(setup, &workOrigin)
	if err != nil {
		t.Fatalf("ExportObstaclesSTL failed: %v", err)
	}
	obsTris := decodeBinarySTLForManifold(t, obsSTL)
	if int(obsSum.TriangleCount) != len(obsTris) || len(obsTris) == 0 {
		t.Fatalf("unexpected obstacle triangle count: %d", len(obsTris))
	}
	obsVol := verifyClosedManifoldAndVolume(t, "ExportObstaclesSTL", obsTris, false)
	if obsVol <= 0 {
		t.Fatalf("ExportObstaclesSTL signed volume must be positive, got %.4f", obsVol)
	}
	var expectedObsVol float64
	for _, box := range Obstacles(setup) {
		dx := box.Max[0] - box.Min[0]
		dy := box.Max[1] - box.Min[1]
		dz := box.Max[2] - box.Min[2]
		if dx > 0 && dy > 0 && dz > 0 {
			expectedObsVol += dx * dy * dz
		}
	}
	if relErr := math.Abs(obsVol-expectedObsVol) / expectedObsVol; relErr > 0.001 {
		t.Fatalf("ExportObstaclesSTL volume %.2f mm³ differs from box sum %.2f mm³ (relErr=%.4f%%)",
			obsVol, expectedObsVol, relErr*100)
	}

	// 2. ExportDexelSTL from a carved pocket billet simulated by SimulateCut.
	cutSetup := makeFuzzSetup(50, 40, 12)
	pocketProg := strings.Join([]string{
		"G21 G90 G17 G54",
		"T3",
		"M3 S12000",
		"G0 Z5",
		"G0 X12 Y12",
		"G1 Z-3.0 F120",
		"G1 X38 Y12 F500",
		"G1 X38 Y28",
		"G1 X12 Y28",
		"G1 X12 Y12",
		"G1 X16 Y16",
		"G1 X34 Y16",
		"G1 X34 Y24",
		"G1 X16 Y24",
		"G1 X16 Y16",
		"G1 X20 Y20",
		"G1 X30 Y20",
		"G0 Z5",
		"M5",
		"M30",
	}, "\n") + "\n"

	sim, err := SimulateCut(cutSetup, []byte(pocketProg), CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		DefaultTool: CutTool{
			Number:        3,
			Kind:          "endmill",
			DiameterMM:    6.0,
			FluteLengthMM: 16.0,
			StickoutMM:    25.0,
			Flutes:        2,
		},
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}
	if sim.RemovedVolumeMM3 <= 0 {
		t.Fatal("expected pocket simulation to remove material")
	}

	dexelSTL, dexelSum, err := ExportDexelSTL(sim.Grid)
	if err != nil {
		t.Fatalf("ExportDexelSTL failed: %v", err)
	}
	dexelTris := decodeBinarySTLForManifold(t, dexelSTL)
	if int(dexelSum.TriangleCount) != len(dexelTris) {
		t.Fatalf("dexel triangle count mismatch: summary=%d parsed=%d", dexelSum.TriangleCount, len(dexelTris))
	}
	dexelVol := verifyClosedManifoldAndVolume(t, "ExportDexelSTL", dexelTris, true)
	if dexelVol <= 0 {
		t.Fatalf("ExportDexelSTL signed volume must be positive, got %.4f", dexelVol)
	}

	var gridVol float64
	cellArea := sim.Grid.DX * sim.Grid.DY
	for _, h := range sim.Grid.Heights {
		gridVol += float64(h) * cellArea
	}
	relDiff := math.Abs(dexelVol-gridVol) / gridVol
	t.Logf("ExportDexelSTL: tris=%d, STL volume=%.2f mm³, dexel volume=%.2f mm³ (diff=%.4f%%)",
		len(dexelTris), dexelVol, gridVol, relDiff*100)
	if relDiff > 0.02 {
		t.Fatalf("ExportDexelSTL volume %.2f mm³ differs from dexel volume %.2f mm³ by %.2f%% (limit 2%%)",
			dexelVol, gridVol, relDiff*100)
	}
}

func TestTwoSidedOp2FlipSymmetry(t *testing.T) {
	setup := makeFuzzSetup(44, 32, 12)
	// Carve an asymmetric L-shaped stepped pocket so X and Y profiles are distinct.
	op1Prog := strings.Join([]string{
		"G21 G90 G17 G54",
		"T3",
		"M3 S12000",
		"G0 Z5",
		"G0 X8 Y8",
		"G1 Z-3.5 F120",
		"G1 X24 Y8 F500",
		"G1 X24 Y18",
		"G1 Z-6.0 F120",
		"G1 X34 Y26 F450",
		"G0 Z5",
		"M5",
		"M30",
	}, "\n") + "\n"

	op1Sim, err := SimulateCut(setup, []byte(op1Prog), CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		DefaultTool: CutTool{
			Number:        3,
			Kind:          "endmill",
			DiameterMM:    4.0,
			FluteLengthMM: 14.0,
			StickoutMM:    22.0,
			Flutes:        2,
		},
	})
	if err != nil {
		t.Fatalf("Op1 SimulateCut failed: %v", err)
	}

	orig := NewTwoSidedFromDexel(op1Sim.Grid)
	solidVol := func(ts TwoSidedStock) float64 {
		var vol float64
		area := ts.DX * ts.DY
		for i := range ts.TopZ {
			thick := float64(ts.TopZ[i]) - float64(ts.BottomZ[i])
			if thick > 0 {
				vol += thick * area
			}
		}
		return vol
	}
	origVol := solidVol(orig)
	if origVol <= 0 {
		t.Fatalf("expected positive original solid volume, got %.4f", origVol)
	}

	for _, axis := range []string{"X", "Y"} {
		t.Run("flip_"+axis, func(t *testing.T) {
			flipped, err := FlipTwoSidedStock(orig, axis)
			if err != nil {
				t.Fatalf("FlipTwoSidedStock(%q) failed: %v", axis, err)
			}
			if flipped.OpIndex != orig.OpIndex+1 || flipped.FlippedAxis != axis {
				t.Fatalf("unexpected flip metadata: OpIndex=%d FlippedAxis=%q", flipped.OpIndex, flipped.FlippedAxis)
			}

			flippedVol := solidVol(flipped)
			if relErr := math.Abs(flippedVol-origVol) / origVol; relErr >= 0.001 {
				t.Fatalf("flip around %s changed volume: orig=%.4f flipped=%.4f (relErr=%.5f%%)",
					axis, origVol, flippedVol, relErr*100)
			}

			// Double-flipping around the same axis must restore the original heightfield.
			restored, err := FlipTwoSidedStock(flipped, axis)
			if err != nil {
				t.Fatalf("second FlipTwoSidedStock(%q) failed: %v", axis, err)
			}
			for i := range orig.TopZ {
				if diff := math.Abs(float64(restored.TopZ[i] - orig.TopZ[i])); diff > 1e-5 {
					t.Fatalf("double-flip(%s) TopZ[%d] mismatch: orig=%.6f restored=%.6f",
						axis, i, orig.TopZ[i], restored.TopZ[i])
				}
				if diff := math.Abs(float64(restored.BottomZ[i] - orig.BottomZ[i])); diff > 1e-5 {
					t.Fatalf("double-flip(%s) BottomZ[%d] mismatch: orig=%.6f restored=%.6f",
						axis, i, orig.BottomZ[i], restored.BottomZ[i])
				}
			}

			// Simulate a light Op 2 facing pass on flipped stock and verify volume conservation.
			op2Prog := "G21 G90 G17 G54\nM3 S12000\nG0 Z5\nG0 X4 Y4\nG1 Z-2.0 F150\nG1 X40 Y4 F600\nG1 X40 Y28\nG1 X4 Y28\nG0 Z5\nM5\nM30\n"
			op2Res, err := SimulateOp2Cut(setup, flipped, []byte(op2Prog), CutSimOptions{
				ResolutionMM: 0.5,
				Material:     "aluminum_6061",
				DefaultTool:  CutTool{Number: 3, Kind: "endmill", DiameterMM: 6.0, Flutes: 2},
			})
			if err != nil {
				t.Fatalf("SimulateOp2Cut(%s) failed: %v", axis, err)
			}
			conserved := op2Res.RemainingPartVolumeMM3 + op2Res.RemovedOp2VolumeMM3
			if relErr := math.Abs(conserved-flippedVol) / flippedVol; relErr >= 0.001 {
				t.Fatalf("Op 2 volume not conserved after %s flip: remaining+removed=%.3f vs before=%.3f",
					axis, conserved, flippedVol)
			}
		})
	}
}
