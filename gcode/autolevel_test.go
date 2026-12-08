package gcode

import (
	"math"
	"strings"
	"testing"
)

func TestAutoLevelSurfaceGridInterpolate(t *testing.T) {
	// Tilted bilinear surface: z(x, y) = 0.01*x + 0.02*y - 0.5
	// Origin (10, 20), Width 40 (X in [10, 50]), Height 20 (Y in [20, 40]), 5x3 grid.
	grid := SurfaceGrid{
		ID:      "grid-1",
		WCS:     "G54",
		OriginX: 10,
		OriginY: 20,
		WidthX:  40,
		HeightY: 20,
		NX:      5,
		NY:      3,
		Z:       make([][]float64, 3),
	}
	plane := func(x, y float64) float64 { return 0.01*x + 0.02*y - 0.5 }
	for row := 0; row < grid.NY; row++ {
		grid.Z[row] = make([]float64, grid.NX)
		y := grid.OriginY + float64(row)*grid.HeightY/float64(grid.NY-1)
		for col := 0; col < grid.NX; col++ {
			x := grid.OriginX + float64(col)*grid.WidthX/float64(grid.NX-1)
			grid.Z[row][col] = plane(x, y)
		}
	}
	if err := grid.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	grid.ComputeStats()
	wantMin := plane(10, 20)
	wantMax := plane(50, 40)
	if math.Abs(grid.MinZ-wantMin) > 1e-9 || math.Abs(grid.MaxZ-wantMax) > 1e-9 || math.Abs(grid.RangeZ-(wantMax-wantMin)) > 1e-9 {
		t.Fatalf("stats = (%f, %f, %f), want (%f, %f, %f)", grid.MinZ, grid.MaxZ, grid.RangeZ, wantMin, wantMax, wantMax-wantMin)
	}

	// Interior points should reproduce the linear plane exactly.
	interior := [][2]float64{
		{10, 20},
		{50, 40},
		{10, 40},
		{50, 20},
		{23.5, 27.25},
		{37.8, 33.1},
		{30, 30},
	}
	for _, pt := range interior {
		got := grid.Interpolate(pt[0], pt[1])
		want := plane(pt[0], pt[1])
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("Interpolate(%.2f, %.2f) = %.9f, want %.9f", pt[0], pt[1], got, want)
		}
	}

	// Out-of-range coordinates must clamp to the grid rectangle.
	clamped := []struct {
		x, y   float64
		cx, cy float64
	}{
		{-5, 10, 10, 20},
		{80, 99, 50, 40},
		{25, 0, 25, 20},
		{25, 100, 25, 40},
		{0, 32, 10, 32},
		{100, 32, 50, 32},
	}
	for _, tc := range clamped {
		got := grid.Interpolate(tc.x, tc.y)
		want := plane(tc.cx, tc.cy)
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("clamped Interpolate(%.1f, %.1f) = %.9f, want %.9f", tc.x, tc.y, got, want)
		}
	}

	// Non-planar saddle grid to verify bilinear weighting across all 4 corners.
	saddle := SurfaceGrid{
		WCS:     "G54",
		OriginX: 0,
		OriginY: 0,
		WidthX:  10,
		HeightY: 10,
		NX:      2,
		NY:      2,
		Z: [][]float64{
			{0.0, 1.0}, // y = 0: x=0 -> 0, x=10 -> 1
			{2.0, 4.0}, // y = 10: x=0 -> 2, x=10 -> 4
		},
	}
	// At (x=2.5, y=5.0): fx=0.25, fy=0.5
	// z0 = 0*0.75 + 1*0.25 = 0.25
	// z1 = 2*0.75 + 4*0.25 = 2.50
	// z = 0.25*0.5 + 2.50*0.5 = 1.375
	if got := saddle.Interpolate(2.5, 5.0); math.Abs(got-1.375) > 1e-9 {
		t.Fatalf("saddle Interpolate(2.5, 5.0) = %.9f, want 1.375", got)
	}
}

func TestWarpGCodeSubdivisionModalAndPreservation(t *testing.T) {
	// Grid: X in [0, 20], Y in [0, 20], Z rises linearly with X from 0.0 to +0.20 mm.
	grid := SurfaceGrid{
		WCS:        "G54",
		OriginX:    0,
		OriginY:    0,
		WidthX:     20,
		HeightY:    20,
		NX:         3,
		NY:         3,
		ReferenceZ: 0.0,
		Z: [][]float64{
			{0.00, 0.10, 0.20},
			{0.00, 0.10, 0.20},
			{0.00, 0.10, 0.20},
		},
	}
	grid.ComputeStats()

	program := strings.Join([]string{
		"(PCB isolation routing)",
		"G21 G90 G17 G54",
		"M3 S12000",
		"G0 Z5.0000 ; safe clearance",
		"G0 X0.0000 Y0.0000",
		"G1 Z-0.1000 F100 ; plunge",
		"G1 X10.0000 Y0.0000 F300 ; long cut",
		"X20.0000 Y0.0000",
		"G1 Z5.0000 ; retract above safe Z",
		"G0 X0 Y0",
		"M5",
		"M30",
	}, "\n") + "\n"

	out, rep, err := WarpGCode([]byte(program), grid, 2.0)
	if err != nil {
		t.Fatalf("WarpGCode failed: %v", err)
	}

	// Each 10 mm segment at maxSegmentMM=2.0 subdivides into 5 sub-segments (2 subdivided moves).
	if rep.SubdividedMoves != 2 {
		t.Fatalf("SubdividedMoves = %d, want 2", rep.SubdividedMoves)
	}
	// Plunge (1) + first cut (5) + second modal cut (5) = 11 warped points.
	if rep.WarpedPoints != 11 {
		t.Fatalf("WarpedPoints = %d, want 11", rep.WarpedPoints)
	}
	if rep.OriginalLines != 12 {
		t.Fatalf("OriginalLines = %d, want 12", rep.OriginalLines)
	}
	if rep.OutputLines != 12+(5-1)+(5-1) {
		t.Fatalf("OutputLines = %d, want %d", rep.OutputLines, 20)
	}
	if math.Abs(rep.MinOffsetMM-0.0) > 1e-6 || math.Abs(rep.MaxOffsetMM-0.20) > 1e-6 {
		t.Fatalf("offsets = [%.6f, %.6f], want [0.0, 0.2]", rep.MinOffsetMM, rep.MaxOffsetMM)
	}

	outStr := string(out)
	// Comments, headers, G0 rapids, retract Z5.0000, M codes preserved.
	for _, want := range []string{
		"(PCB isolation routing)",
		"G21 G90 G17 G54",
		"M3 S12000",
		"G0 Z5.0000 ; safe clearance",
		"G1 Z-0.1000 F100 ; plunge",
		"G1 X2.0000 Y0.0000 Z-0.0800 F300 ; long cut",
		"G1 X10.0000 Y0.0000 Z0.0000",
		"G1 X12.0000 Y0.0000 Z0.0200",
		"G1 X20.0000 Y0.0000 Z0.1000",
		"G1 Z5.0000 ; retract above safe Z",
		"M5",
		"M30",
	} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("warped output missing %q\nfull output:\n%s", want, outStr)
		}
	}

	// Verify warped output parses cleanly with gcode.Inspect.
	insp, err := Inspect(out, Setup{
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
	})
	if err != nil {
		t.Fatalf("Inspect on warped output failed: %v", err)
	}
	for _, iss := range insp.Issues {
		if iss.Code == "syntax" || iss.Code == "unsupported" {
			t.Fatalf("unexpected inspect issue in warped output: %+v", iss)
		}
	}
}

func TestWarpGCodeArcsReferenceZAndModes(t *testing.T) {
	// Grid probed around Z = -10.0 with ReferenceZ = -10.0 so offsets are [-0.1, +0.1].
	grid := SurfaceGrid{
		WCS:        "G54",
		OriginX:    0,
		OriginY:    0,
		WidthX:     20,
		HeightY:    20,
		NX:         2,
		NY:         2,
		ReferenceZ: -10.0,
		Z: [][]float64{
			{-10.1, -9.9},
			{-10.1, -9.9},
		},
	}

	program := strings.Join([]string{
		"G21 G90 G17 G54",
		"G0 X0 Y0 Z5",
		"G1 Z-0.2 F150",
		"G2 X20 Y0 I10 J0 F200", // semicircle radius 10 mm -> length ~31.42 mm > 2 mm
		"G55",
		"G1 X10 Y0 Z-0.2", // different WCS -> skipped
		"G54",
		"G91",
		"G1 X1 Y0", // incremental -> skipped
		"G90",
		"G20",
		"G1 X0.5 Y0", // inch -> skipped
		"G21",
		"M30",
	}, "\n") + "\n"

	out, rep, err := WarpGCode([]byte(program), grid, 2.0)
	if err != nil {
		t.Fatalf("WarpGCode failed: %v", err)
	}

	outStr := string(out)
	// Plunge at (0,0) gets offset -0.1 => Z-0.3000.
	if !strings.Contains(outStr, "G1 Z-0.3000 F150") {
		t.Fatalf("expected warped plunge Z-0.3000 in:\n%s", outStr)
	}
	// Arc ends at (20,0) where offset is +0.1 => Z-0.1000 appended.
	if !strings.Contains(outStr, "G2 X20 Y0 I10 J0 F200 Z-0.1000") {
		t.Fatalf("expected warped arc endpoint Z-0.1000 in:\n%s", outStr)
	}
	// G55 move must remain unwarped.
	if !strings.Contains(outStr, "G1 X10 Y0 Z-0.2") {
		t.Fatalf("expected G55 move unwarped in:\n%s", outStr)
	}

	notesJoined := strings.Join(rep.Notes, "\n")
	for _, want := range []string{"arc length", "G55", "G91", "G20"} {
		if !strings.Contains(notesJoined, want) {
			t.Fatalf("expected note mentioning %q, got notes: %v", want, rep.Notes)
		}
	}
}

func TestWarpGCodeValidationErrors(t *testing.T) {
	validGrid := SurfaceGrid{
		WCS:     "G54",
		OriginX: 0,
		OriginY: 0,
		WidthX:  10,
		HeightY: 10,
		NX:      2,
		NY:      2,
		Z:       [][]float64{{0, 0}, {0, 0}},
	}

	if _, _, err := WarpGCode(nil, validGrid, 2.0); err == nil {
		t.Fatal("expected error for empty program")
	}
	if _, _, err := WarpGCode([]byte("G1 X1 Z-1 F100\n"), validGrid, 0.1); err == nil {
		t.Fatal("expected error for maxSegmentMM < 0.25")
	}
	if _, _, err := WarpGCode([]byte("G1 X1 Z-1 F100\n"), validGrid, 25.0); err == nil {
		t.Fatal("expected error for maxSegmentMM > 20")
	}

	badGrid := validGrid
	badGrid.NX = 1
	if _, _, err := WarpGCode([]byte("G1 X1 Z-1 F100\n"), badGrid, 2.0); err == nil {
		t.Fatal("expected error for NX < 2")
	}
	badWCS := validGrid
	badWCS.WCS = "G99"
	if err := badWCS.Validate(); err == nil {
		t.Fatal("expected error for invalid WCS")
	}
}
