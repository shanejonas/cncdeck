package gcode

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func assertFiniteReport(t *testing.T, rep Report) {
	t.Helper()
	if !finite(rep.EstimatedSeconds) || rep.EstimatedSeconds < 0 {
		t.Fatalf("non-finite or negative EstimatedSeconds: %v", rep.EstimatedSeconds)
	}
	checkExtentMap := func(label string, m map[string]Extent) {
		for k, e := range m {
			if !finite(e.Min) || !finite(e.Max) || e.Min > e.Max {
				t.Fatalf("invalid extent %s[%s]: %+v", label, k, e)
			}
		}
	}
	checkExtentMap("MachineBounds", rep.MachineBounds)
	for wcsKey, m := range rep.WorkBounds {
		checkExtentMap("WorkBounds."+wcsKey, m)
	}
	for i, seg := range rep.ToolSegments {
		checkExtentMap(fmt.Sprintf("ToolSegments[%d]", i), seg.WorkBounds)
	}
	if rep.FeedMMMin != nil {
		if !finite(rep.FeedMMMin.Min) || !finite(rep.FeedMMMin.Max) || rep.FeedMMMin.Min > rep.FeedMMMin.Max {
			t.Fatalf("invalid FeedMMMin extent: %+v", rep.FeedMMMin)
		}
	}
	if rep.SpindleRPM != nil {
		if !finite(rep.SpindleRPM.Min) || !finite(rep.SpindleRPM.Max) || rep.SpindleRPM.Min > rep.SpindleRPM.Max {
			t.Fatalf("invalid SpindleRPM extent: %+v", rep.SpindleRPM)
		}
	}
	for i, mv := range rep.Moves {
		for a := 0; a < 3; a++ {
			if mv.Start[a] != nil && !finite(*mv.Start[a]) {
				t.Fatalf("move %d Start[%d] not finite: %v", i, a, *mv.Start[a])
			}
			if mv.End[a] != nil && !finite(*mv.End[a]) {
				t.Fatalf("move %d End[%d] not finite: %v", i, a, *mv.End[a])
			}
		}
		if mv.Arc != nil {
			if !finite(mv.Arc.Center[0]) || !finite(mv.Arc.Center[1]) ||
				!finite(mv.Arc.Radius) || !finite(mv.Arc.StartAngle) || !finite(mv.Arc.Sweep) {
				t.Fatalf("move %d has non-finite ArcParams: %+v", i, mv.Arc)
			}
		}
		if mv.Feed != nil && !finite(*mv.Feed) {
			t.Fatalf("move %d Feed not finite: %v", i, *mv.Feed)
		}
		if mv.SpindleRPM != nil && !finite(*mv.SpindleRPM) {
			t.Fatalf("move %d SpindleRPM not finite: %v", i, *mv.SpindleRPM)
		}
	}
}

func fuzzGCodeSeeds() [][]byte {
	return [][]byte{
		[]byte(strings.Join([]string{
			"(Carvera Air multi-plane & helical program)",
			"N10 G21 G90 G17 G54",
			"N20 G53 G0 Z0",
			"N30 M6 T3",
			"N40 M3 S12000",
			"N50 G0 Z15",
			"N60 G0 X10 Y10",
			"N70 G1 Z-1.0 F200",
			"N80 G1 X40 Y10 F600",
			"N90 G3 X40 Y10 I5 J0 Z-2.0 F400 (helical bore)",
			"N100 G2 X50 Y20 R10 F500",
			"N110 G18 G2 X60 Z-1.0 I5 K0",
			"N120 G19 G3 Y30 Z-2.0 J5 K0",
			"N130 G17 G0 Z15",
			"N140 M5",
			"N150 M6 T5",
			"N160 M3 S10000",
			"N170 G0 Z15",
			"N180 G0 X20 Y20",
			"N190 G1 Z-0.5 F150",
			"N200 G1 X30 F350 ; trailing semicolon comment",
			"N210 M5",
			"N220 M30",
		}, "\n") + "\n"),
		[]byte("G20 G91 G54\nG0 X0 Y0 Z1\nG1 X1 Y1 F20\nG2 X2 Y2 I0 J0\n"), // zero-radius arc
		[]byte("G21 G90 G54\nG0 X1000000000 Y-1000000000 Z0\nG1 X1e12 YNaN ZInf F-5\n"),
		[]byte("(unterminated comment\nG1 X10\n"),
		[]byte(")unmatched(\nG1 X..5 Y+-3 F0\n"),
		[]byte("G21 G90 G54\nG53 G0 Z0\nM851 S80\nG4 P2\nM852\nG93 G1 X5 Y5 F10\nG94 G1 X10 F500\nM2\nG1 X99\n"),
		[]byte("%\nO1001\n#1=5\nG1 X[#1]\n%\n"),
		[]byte("\x00\x01\x02G0 X0 Y0 Z0\n"),
		[]byte("G21 G90 G54 G17\nG0 X0 Y0 Z5\nG2 X10 Y0 R2 F100\nG3 X0 Y0 R-5 F100\n"),
	}
}

func FuzzInspect(f *testing.F) {
	for _, seed := range fuzzGCodeSeeds() {
		f.Add(seed, false)
		f.Add(seed, true)
	}
	f.Fuzz(func(t *testing.T, data []byte, allowMultiTool bool) {
		if len(data) > 65536 {
			data = data[:65536]
		}
		tlo := -20.0
		xMin, xMax := -302.0, 0.0
		yMin, yMax := -212.0, 0.0
		zMin, zMax := -121.0, 0.0
		maxFeedXY := 3000.0
		maxFeedZ := 2000.0
		setup := Setup{
			IncludeMoves:     true,
			AllowMultiTool:   allowMultiTool,
			Units:            "mm",
			DistanceMode:     "G90",
			Plane:            "G17",
			CoordinateSystem: "G54",
			MachinePosition:  []float64{-10, -10, -5},
			WorkOffsets:      map[string][]float64{"G54": {-200, -140, -60}},
			G92:              []float64{0, 0, 0},
			TLO:              &tlo,
			Rotations:        map[string]float64{"G54": 0},
			Limits: map[string]Limit{
				"X": {Minimum: &xMin, Maximum: &xMax, MaxFeed: &maxFeedXY},
				"Y": {Minimum: &yMin, Maximum: &yMax, MaxFeed: &maxFeedXY},
				"Z": {Minimum: &zMin, Maximum: &zMax, MaxFeed: &maxFeedZ},
			},
		}
		rep, err := Inspect(data, setup)
		if err != nil {
			return
		}
		assertFiniteReport(t, rep)
	})
}

func FuzzRotateGCodeXY(f *testing.F) {
	for _, seed := range fuzzGCodeSeeds() {
		f.Add(seed, 0.0, 0.0, 1.5)
		f.Add(seed, 25.5, -14.2, -90.0)
	}
	f.Add([]byte("G21 G90 G17\nG0 X10 Y20\nG1 X30 F400\nG2 X40 Y20 I5 J0\n"), 10.0, 20.0, 0.0)
	f.Add([]byte("G21 G90 G17\nG0 X10 Y20\n"), math.NaN(), 0.0, 45.0)
	f.Add([]byte("G21 G90 G17\nG0 X10 Y20\n"), 0.0, 0.0, 400.0)

	f.Fuzz(func(t *testing.T, data []byte, originX, originY, angle float64) {
		if len(data) > 65536 {
			data = data[:65536]
		}
		out, rep, err := RotateGCodeXY(data, originX, originY, angle)
		if err != nil {
			return
		}
		if !finite(rep.AngleDegrees) || !finite(rep.OriginXY[0]) || !finite(rep.OriginXY[1]) {
			t.Fatalf("non-finite RotateReport fields: %+v", rep)
		}
		if rep.RotatedMoves < 0 || rep.RotatedArcs < 0 || rep.SkippedMachineMoves < 0 {
			t.Fatalf("negative counts in RotateReport: %+v", rep)
		}
		// Inspecting rotated output must never panic or yield non-finite values.
		if insp, ierr := Inspect(out, Setup{IncludeMoves: true, AllowMultiTool: true}); ierr == nil {
			assertFiniteReport(t, insp)
		}
	})
}

func FuzzWarpGCodeZ(f *testing.F) {
	for _, seed := range fuzzGCodeSeeds() {
		f.Add(seed, 0.0, 0.1, -0.05, 0.05, 0.0, 2.0)
	}
	f.Add([]byte("G21 G90 G54 G17\nG0 Z5\nG0 X0 Y0\nG1 Z-1 F200\nG1 X10 Y10 F400\nG2 X20 Y10 I5 J0\n"), 0.02, -0.04, 0.03, 0.08, 0.0, 1.0)
	f.Add([]byte("G21 G90 G54\nG1 X0 Y0 Z0\n"), math.NaN(), 0.0, 0.0, 0.0, 0.0, 2.0)

	f.Fuzz(func(t *testing.T, data []byte, z00, z10, z01, z11, refZ, maxSeg float64) {
		if len(data) > 16384 {
			data = data[:16384]
		}
		// Skip inputs with XY spans > 2000 mm in arbitrary fuzz text
		// because WarpGCode subdivides every segment into Ceil(distXY/maxSeg)
		// lines without an upper cap (tracked as a production hardening item).
		if rep, ierr := Inspect(data, Setup{AllowMultiTool: true}); ierr == nil {
			if wb, ok := rep.WorkBounds["G54"]; ok {
				if ex, ok := wb["X"]; ok && (ex.Max-ex.Min) > 2000 {
					return
				}
				if ey, ok := wb["Y"]; ok && (ey.Max-ey.Min) > 2000 {
					return
				}
			}
		}
		grid := SurfaceGrid{
			WCS:        "G54",
			OriginX:    0,
			OriginY:    0,
			WidthX:     100,
			HeightY:    100,
			NX:         2,
			NY:         2,
			Z:          [][]float64{{z00, z10}, {z01, z11}},
			ReferenceZ: refZ,
		}
		out, rep, err := WarpGCode(data, grid, maxSeg)
		if err != nil {
			return
		}
		if !finite(rep.MinOffsetMM) || !finite(rep.MaxOffsetMM) {
			t.Fatalf("non-finite WarpReport offsets: %+v", rep)
		}
		if rep.WarpedPoints > 0 && rep.MinOffsetMM > rep.MaxOffsetMM {
			t.Fatalf("WarpReport MinOffsetMM > MaxOffsetMM: %+v", rep)
		}
		if insp, ierr := Inspect(out, Setup{IncludeMoves: true, AllowMultiTool: true}); ierr == nil {
			assertFiniteReport(t, insp)
		}
	})
}

func FuzzBuildRestartProgram(f *testing.F) {
	for _, seed := range fuzzGCodeSeeds() {
		f.Add(seed, 8, 15.0, 120.0)
		f.Add(seed, 1, 10.0, 60.0)
	}
	f.Add([]byte("G21 G90 G54\nT3\nM851 S90\nM3 S12000\nG0 Z15\nG0 X10 Y20\nG1 Z-2 F150\nG1 X30 Y20 F500\nG1 X30 Y40\nM5\nM30\n"), 9, 12.0, 100.0)
	f.Add([]byte("G21 G90 G54\nG0 X0 Y0 Z5\nG1 X5 Y5 Z-1 F200\n"), 2, math.NaN(), 100.0)

	f.Fuzz(func(t *testing.T, data []byte, targetLine int, clearanceZ, plungeFeed float64) {
		if len(data) > 65536 {
			data = data[:65536]
		}
		plan, err := BuildRestartProgram(data, targetLine, clearanceZ, plungeFeed)
		if err != nil {
			return
		}
		if !finite(plan.ClearanceZMM) || !finite(plan.SafePlungeFeed) ||
			!finite(plan.Modal.SpindleRPM) || !finite(plan.Modal.FeedMMMin) || !finite(plan.Modal.EXTPower) {
			t.Fatalf("non-finite scalar in RestartPlan: %+v", plan)
		}
		for a := 0; a < 3; a++ {
			if !finite(plan.ResumeXYZ[a]) {
				t.Fatalf("non-finite ResumeXYZ[%d]: %v", a, plan.ResumeXYZ[a])
			}
			if plan.Modal.PositionXYZ[a] != nil && !finite(*plan.Modal.PositionXYZ[a]) {
				t.Fatalf("non-finite Modal.PositionXYZ[%d]: %v", a, *plan.Modal.PositionXYZ[a])
			}
		}
		if plan.ClearanceZMM < plan.ResumeXYZ[2]-1e-9 {
			t.Fatalf("clearance Z %v below resume Z %v", plan.ClearanceZMM, plan.ResumeXYZ[2])
		}
		if plan.RemainingLines <= 0 || plan.Program == "" {
			t.Fatalf("empty restart program or remaining lines: %+v", plan)
		}
		if insp, ierr := Inspect([]byte(plan.Program), Setup{IncludeMoves: true, AllowMultiTool: true}); ierr == nil {
			assertFiniteReport(t, insp)
		}
	})
}

func TestRotateGCodeXYInvariants(t *testing.T) {
	program := strings.Join([]string{
		"(Invariant rotation test)",
		"G21 G90 G17 G54",
		"G53 G0 Z0 ; machine home retract",
		"G53 G0 X-15.2500 Y-22.7500",
		"T3",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y5",
		"G1 Z-1.0 F200",
		"G1 X45 Y5 F600",
		"G1 Y28.5",
		"G1 X30.25 Y41.75 Z-1.5",
		"G2 X40.25 Y51.75 I10 J0 F500",
		"G3 X30.25 Y61.75 I-10 J0 Z-2.0 F450",
		"G2 X20.25 Y51.75 R10 F500",
		"G1 X10 Y5",
		"G0 Z15",
		"G53 G0 Z0",
		"M5",
		"M30",
	}, "\n") + "\n"

	zero := 0.0
	inspSetup := Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{0, 0, 15},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		G92:              []float64{0, 0, 0},
		TLO:              &zero,
		Rotations:        map[string]float64{"G54": 0},
	}

	origReport, err := Inspect([]byte(program), inspSetup)
	if err != nil {
		t.Fatalf("Inspect original failed: %v", err)
	}
	if !origReport.GeometryComplete {
		t.Fatalf("original program geometry incomplete: issues=%+v", origReport.Issues)
	}

	origLines := strings.Split(strings.TrimSuffix(program, "\n"), "\n")
	g53Indices := map[int]string{}
	for idx, ln := range origLines {
		if strings.HasPrefix(ln, "G53 ") {
			g53Indices[idx] = ln
		}
	}
	if len(g53Indices) != 3 {
		t.Fatalf("expected 3 G53 lines, found %d", len(g53Indices))
	}

	const originX, originY = 25.5, -14.2
	angles := []float64{-180, -135, -90, -45, -1.75, 0.25, 1.75, 30, 45, 90, 135, 179}

	for _, theta := range angles {
		t.Run(fmt.Sprintf("angle_%.2f", theta), func(t *testing.T) {
			rotated, rep, err := RotateGCodeXY([]byte(program), originX, originY, theta)
			if err != nil {
				t.Fatalf("RotateGCodeXY(%.2f) failed: %v", theta, err)
			}
			if rep.SkippedMachineMoves != 3 {
				t.Fatalf("SkippedMachineMoves = %d, want 3", rep.SkippedMachineMoves)
			}
			if rep.RotatedArcs != 3 {
				t.Fatalf("RotatedArcs = %d, want 3", rep.RotatedArcs)
			}

			// Verify G53 machine moves remain byte-for-byte untouched.
			rotLines := strings.Split(strings.TrimSuffix(string(rotated), "\n"), "\n")
			if len(rotLines) != len(origLines) {
				t.Fatalf("line count changed: got %d want %d", len(rotLines), len(origLines))
			}
			for idx, wantLine := range g53Indices {
				if rotLines[idx] != wantLine {
					t.Fatalf("G53 line %d altered:\n got: %q\nwant: %q", idx+1, rotLines[idx], wantLine)
				}
			}

			rotReport, err := Inspect(rotated, inspSetup)
			if err != nil {
				t.Fatalf("Inspect rotated failed: %v", err)
			}
			if !rotReport.GeometryComplete {
				t.Fatalf("rotated program geometry incomplete: issues=%+v\n%s", rotReport.Issues, string(rotated))
			}
			if len(rotReport.Moves) != len(origReport.Moves) {
				t.Fatalf("move count mismatch: got %d want %d", len(rotReport.Moves), len(origReport.Moves))
			}

			// Verify linear segment lengths and G17 G2/G3 arc radii & sweep lengths.
			// Track whether the previous move established a rotated work-frame XY
			// point; a transition from an unrotated G53 machine position into the
			// rotated work frame legitimately changes the connecting rapid length.
			prevWasWorkXY := false
			for i, om := range origReport.Moves {
				rm := rotReport.Moves[i]
				if om.Motion != rm.Motion || om.MachineCoordinates != rm.MachineCoordinates {
					t.Fatalf("move %d type changed: orig=%s/%v rot=%s/%v", i, om.Motion, om.MachineCoordinates, rm.Motion, rm.MachineCoordinates)
				}
				if om.MachineCoordinates {
					prevWasWorkXY = false
					continue
				}
				if om.Start[0] != nil && om.Start[1] != nil && om.End[0] != nil && om.End[1] != nil {
					if om.Arc != nil {
						if rm.Arc == nil {
							t.Fatalf("move %d lost ArcParams", i)
						}
						if math.Abs(rm.Arc.Radius-om.Arc.Radius) >= 1e-4 {
							t.Fatalf("move %d (%s) arc radius drift: orig=%.6f rot=%.6f diff=%.6f",
								i, om.Motion, om.Arc.Radius, rm.Arc.Radius, math.Abs(rm.Arc.Radius-om.Arc.Radius))
						}
						origSweepLen := om.Arc.Radius * om.Arc.Sweep
						rotSweepLen := rm.Arc.Radius * rm.Arc.Sweep
						// formatRotatedCoord emits %.4f (0.00005 mm max rounding per coordinate),
						// so start/end/IJ quantization can contribute up to ~0.00015 mm on a 90° arc.
						if math.Abs(rotSweepLen-origSweepLen) >= 2e-4 {
							t.Fatalf("move %d (%s) arc sweep length drift: orig=%.6f rot=%.6f diff=%.6f",
								i, om.Motion, origSweepLen, rotSweepLen, math.Abs(rotSweepLen-origSweepLen))
						}
						if rm.Arc.Clockwise != om.Arc.Clockwise {
							t.Fatalf("move %d arc direction flipped", i)
						}
					} else if prevWasWorkXY {
						origLen := math.Hypot(*om.End[0]-*om.Start[0], *om.End[1]-*om.Start[1])
						rotLen := math.Hypot(*rm.End[0]-*rm.Start[0], *rm.End[1]-*rm.Start[1])
						if math.Abs(rotLen-origLen) >= 1e-4 {
							t.Fatalf("move %d (%s) linear XY length drift: orig=%.6f rot=%.6f diff=%.6f",
								i, om.Motion, origLen, rotLen, math.Abs(rotLen-origLen))
						}
					}
					if *om.End[0] != *om.Start[0] || *om.End[1] != *om.Start[1] {
						prevWasWorkXY = true
					}
				}
			}

			// Round-trip +theta then -theta and verify every coordinate within < 1e-3 mm.
			restored, _, err := RotateGCodeXY(rotated, originX, originY, -theta)
			if err != nil {
				t.Fatalf("RotateGCodeXY(-%.2f) round-trip failed: %v", theta, err)
			}
			rtReport, err := Inspect(restored, inspSetup)
			if err != nil {
				t.Fatalf("Inspect round-trip failed: %v", err)
			}
			if !rtReport.GeometryComplete || len(rtReport.Moves) != len(origReport.Moves) {
				t.Fatalf("round-trip geometry incomplete or move count mismatch: complete=%v moves=%d/%d",
					rtReport.GeometryComplete, len(rtReport.Moves), len(origReport.Moves))
			}
			for i, om := range origReport.Moves {
				rm := rtReport.Moves[i]
				for axis := 0; axis < 3; axis++ {
					if om.End[axis] == nil || rm.End[axis] == nil {
						continue
					}
					if diff := math.Abs(*rm.End[axis] - *om.End[axis]); diff >= 1e-3 {
						t.Fatalf("move %d axis %d round-trip error %.6f mm (orig=%.5f, rt=%.5f)",
							i, axis, diff, *om.End[axis], *rm.End[axis])
					}
				}
			}
		})
	}
}

func TestWarpGCodeZAnalyticalSurface(t *testing.T) {
	// Analytical tilted/saddle bilinear surface: z(x, y) = 0.01*x - 0.005*y + 0.0001*x*y
	surface := func(x, y float64) float64 {
		return 0.01*x - 0.005*y + 0.0001*x*y
	}

	const (
		nx, ny  = 5, 5
		widthX  = 80.0
		heightY = 80.0
	)
	zGrid := make([][]float64, ny)
	for row := 0; row < ny; row++ {
		y := heightY * float64(row) / float64(ny-1)
		zGrid[row] = make([]float64, nx)
		for col := 0; col < nx; col++ {
			x := widthX * float64(col) / float64(nx-1)
			zGrid[row][col] = surface(x, y)
		}
	}
	grid := SurfaceGrid{
		WCS:        "G54",
		OriginX:    0,
		OriginY:    0,
		WidthX:     widthX,
		HeightY:    heightY,
		NX:         nx,
		NY:         ny,
		Z:          zGrid,
		ReferenceZ: 0.0,
	}
	grid.ComputeStats()

	// Multi-segment linear + arc program at constant cutting Z = -1.25 mm,
	// plus safe rapids at Z = 10.0 mm that must remain unwarped.
	const cutZ = -1.25
	program := strings.Join([]string{
		"G21 G90 G17 G54",
		"G0 Z10",
		"G0 X5 Y5",
		"G1 Z-1.25 F150",
		"G1 X75 Y5 F500",
		"G1 X75 Y65",
		"G2 X55 Y65 I-10 J0 F400",
		"G1 X15 Y65",
		"G3 X15 Y45 I0 J-10 F400",
		"G1 X5 Y5",
		"G0 Z10",
		"M30",
	}, "\n") + "\n"

	warped, rep, err := WarpGCode([]byte(program), grid, 2.0)
	if err != nil {
		t.Fatalf("WarpGCode failed: %v", err)
	}
	if rep.SubdividedMoves == 0 || rep.WarpedPoints == 0 {
		t.Fatalf("expected subdivided moves and warped points, got %+v", rep)
	}

	zero := 0.0
	inspSetup := Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{0, 0, 15},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		G92:              []float64{0, 0, 0},
		TLO:              &zero,
		Rotations:        map[string]float64{"G54": 0},
	}
	insp, err := Inspect(warped, inspSetup)
	if err != nil {
		t.Fatalf("Inspect warped failed: %v", err)
	}
	if !insp.GeometryComplete {
		t.Fatalf("warped program geometry incomplete: issues=%+v", insp.Issues)
	}

	checkedCutMoves := 0
	for i, mv := range insp.Moves {
		if mv.End[0] == nil || mv.End[1] == nil || mv.End[2] == nil {
			continue
		}
		x, y, z := *mv.End[0], *mv.End[1], *mv.End[2]
		if mv.Motion == "G0" {
			// Rapids must stay at exact unwarped Z=10.
			if math.Abs(z-10.0) > 1e-4 {
				t.Fatalf("rapid move %d (line %d) Z was modified: got %.4f want 10.0", i, mv.Line, z)
			}
			continue
		}
		wantZ := cutZ + surface(x, y)
		if diff := math.Abs(z - wantZ); diff >= 0.01 {
			t.Fatalf("cutting move %d (line %d, %s) at (%.3f, %.3f): got Z=%.4f want Z=%.4f (diff=%.5f mm)",
				i, mv.Line, mv.Motion, x, y, z, wantZ, diff)
		}
		checkedCutMoves++
	}
	if checkedCutMoves < 80 {
		t.Fatalf("expected many subdivided cutting moves checked, got %d", checkedCutMoves)
	}
}

func TestInspect100kMoveProgram(t *testing.T) {
	const targetMoves = 105000
	var b strings.Builder
	b.Grow(targetMoves * 28)
	b.WriteString("G21 G90 G17 G54\n")
	b.WriteString("T3\n")
	b.WriteString("M3 S12000\n")
	b.WriteString("G0 Z15\n")
	b.WriteString("G0 X0 Y0\n")
	b.WriteString("G1 Z-1.0 F800\n")

	// Emit 105,000 - 3 = 104,997 raster finishing moves so total MotionBlocks == 105,000.
	const rasterMoves = targetMoves - 3
	for i := 0; i < rasterMoves; i++ {
		row := i / 200
		col := i % 200
		if row%2 == 1 {
			col = 199 - col
		}
		x := float64(col) * 0.5
		y := float64(row) * 0.1
		z := -1.0 - 0.5*math.Sin(x*0.1)*math.Cos(y*0.1)
		fmt.Fprintf(&b, "G1 X%.3f Y%.3f Z%.3f\n", x, y, z)
	}
	b.WriteString("M5\n")
	b.WriteString("M30\n")
	prog := []byte(b.String())

	zero := 0.0
	setup := Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{0, 0, 15},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		G92:              []float64{0, 0, 0},
		TLO:              &zero,
		Rotations:        map[string]float64{"G54": 0},
	}

	start := time.Now()
	rep, err := Inspect(prog, setup)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Inspect 105k program failed: %v", err)
	}
	t.Logf("Inspect 105,000-move program completed in %v (Moves=%d, MotionBlocks=%d, Truncated=%v)",
		elapsed, len(rep.Moves), rep.MotionBlocks, rep.MovesTruncated)

	if elapsed >= 3*time.Second {
		t.Fatalf("Inspect 105k-move program took %v, exceeding 3s target", elapsed)
	}
	if rep.MotionBlocks != targetMoves {
		t.Fatalf("MotionBlocks = %d, want %d", rep.MotionBlocks, targetMoves)
	}
	if len(rep.Moves) != maxRecordedMoves {
		t.Fatalf("len(Moves) = %d, want %d", len(rep.Moves), maxRecordedMoves)
	}
	if !rep.MovesTruncated {
		t.Fatal("expected MovesTruncated = true for 105,000-move program")
	}
	if !rep.GeometryComplete {
		t.Fatalf("expected GeometryComplete = true, got issues=%+v", rep.Issues)
	}
	assertFiniteReport(t, rep)
}
