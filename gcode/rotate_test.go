package gcode

import (
	"math"
	"strings"
	"testing"
)

func rotatePoint(x, y, ox, oy, deg float64) (float64, float64) {
	rad := deg * math.Pi / 180.0
	c, s := math.Cos(rad), math.Sin(rad)
	dx, dy := x-ox, y-oy
	return ox + dx*c - dy*s, oy + dx*s + dy*c
}

func TestRotateGCodeXY90DegreesAndInspect(t *testing.T) {
	prog := strings.Join([]string{
		"(Part contour header)",
		"G21 G90 G54 G17",
		"T1",
		"M3 S12000",
		"G53 G0 X-10 Y-20 Z0 ; machine park must not rotate",
		"G0 Z15",
		"G0 X10 Y0 (approach)",
		"G1 Z-2 F200",
		"G1 X50 F400 ; single-axis X move must emit X and Y",
		"G1 Y20 (single-axis Y move must emit X and Y)",
		"G3 X30 Y20 I-10 F300",
		"G2 X10 Y20 R10 F300",
		"G0 Z15",
		"M5",
		"M30",
	}, "\n") + "\n"

	rotated, report, err := RotateGCodeXY([]byte(prog), 0, 0, 90)
	if err != nil {
		t.Fatalf("RotateGCodeXY failed: %v", err)
	}
	if report.AngleDegrees != 90 || report.OriginXY != [2]float64{0, 0} {
		t.Fatalf("unexpected report header: %+v", report)
	}
	if report.RotatedMoves != 5 || report.RotatedArcs != 2 || report.SkippedMachineMoves != 1 {
		t.Fatalf("unexpected report counts: %+v\nrotated:\n%s", report, string(rotated))
	}

	outStr := string(rotated)
	// Verify comments, headers, G53, M/S/T/F/Z/R are preserved.
	for _, want := range []string{
		"(Part contour header)",
		"G53 G0 X-10 Y-20 Z0 ; machine park must not rotate",
		"G0 Z15",
		"(approach)",
		"; single-axis X move must emit X and Y",
		"(single-axis Y move must emit X and Y)",
		"R10",
		"M3 S12000",
		"M5",
		"M30",
	} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("expected rotated output to preserve %q:\n%s", want, outStr)
		}
	}

	// Verify rotated output passes gcode.Inspect cleanly with exact rotated geometry.
	s := setup()
	s.IncludeMoves = true
	ins, err := Inspect(rotated, s)
	if err != nil || !ins.GeometryComplete || len(ins.Issues) != 0 {
		t.Fatalf("Inspect on 90-deg rotated program failed: err=%v complete=%v issues=%+v\n%s", err, ins.GeometryComplete, ins.Issues, outStr)
	}

	// Moves in program:
	// 0: G53 G0 X-10 Y-20 Z0 (unrotated machine move)
	// 1: G0 Z15
	// 2: G0 X10 Y0 -> (0, 10)
	// 3: G1 Z-2
	// 4: G1 X50 (Y=0) -> (0, 50)
	// 5: G1 Y20 (X=50) -> (-20, 50)
	// 6: G3 X30 Y20 I-10 J0 -> end (-20, 30), center (40, 20) rotated -> (-20, 40), radius 10
	// 7: G2 X10 Y20 R10 -> end (-20, 10), radius 10, CW
	// 8: G0 Z15
	if len(ins.Moves) != 9 {
		t.Fatalf("got %d inspected moves, want 9", len(ins.Moves))
	}
	assertEnd := func(idx int, wantX, wantY float64) {
		t.Helper()
		m := ins.Moves[idx]
		if m.End[0] == nil || m.End[1] == nil {
			t.Fatalf("move %d has nil XY: %+v", idx, m)
		}
		if math.Abs(*m.End[0]-wantX) > 1e-3 || math.Abs(*m.End[1]-wantY) > 1e-3 {
			t.Fatalf("move %d end = (%.4f, %.4f), want (%.4f, %.4f)", idx, *m.End[0], *m.End[1], wantX, wantY)
		}
	}
	assertEnd(0, -10, -20) // G53 untouched
	assertEnd(2, 0, 10)
	assertEnd(4, 0, 50)
	assertEnd(5, -20, 50)
	assertEnd(6, -20, 30)
	assertEnd(7, -20, 10)

	arc1 := ins.Moves[6].Arc
	if arc1 == nil || arc1.Plane != "G17" || arc1.Clockwise ||
		math.Abs(arc1.Center[0]+20) > 1e-3 || math.Abs(arc1.Center[1]-40) > 1e-3 ||
		math.Abs(arc1.Radius-10) > 1e-3 || math.Abs(arc1.Sweep-math.Pi) > 1e-3 {
		t.Fatalf("unexpected rotated G3 arc: %+v", arc1)
	}
	arc2 := ins.Moves[7].Arc
	if arc2 == nil || arc2.Plane != "G17" || !arc2.Clockwise ||
		math.Abs(arc2.Center[0]+20) > 1e-3 || math.Abs(arc2.Center[1]-20) > 1e-3 ||
		math.Abs(arc2.Radius-10) > 1e-3 || math.Abs(arc2.Sweep-math.Pi) > 1e-3 {
		t.Fatalf("unexpected rotated G2 R-arc: %+v", arc2)
	}
}

func TestRotateGCodeXY45DegreesWithOriginAndInspect(t *testing.T) {
	ox, oy, deg := 20.0, 10.0, 45.0
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"G0 Z10",
		"G0 X30 Y10",
		"G1 Z-1 F200",
		"G1 X50 F300",
		"G3 X30 Y10 I-10 J0 F250",
		"G2 X50 Y10 I10 J0 F250",
		"G3 I-10 J0 F250", // full circle with I/J only (no X/Y words)
		"G0 Z10",
		"M30",
	}, "\n")

	rotated, report, err := RotateGCodeXY([]byte(prog), ox, oy, deg)
	if err != nil {
		t.Fatalf("RotateGCodeXY(45) failed: %v", err)
	}
	if report.RotatedMoves != 5 || report.RotatedArcs != 3 || report.SkippedMachineMoves != 0 {
		t.Fatalf("unexpected report: %+v\n%s", report, string(rotated))
	}

	s := setup()
	s.IncludeMoves = true
	ins, err := Inspect(rotated, s)
	if err != nil || !ins.GeometryComplete || len(ins.Issues) != 0 {
		t.Fatalf("Inspect on 45-deg rotated program failed: err=%v complete=%v issues=%+v\n%s", err, ins.GeometryComplete, ins.Issues, string(rotated))
	}

	// Verify exact rotated endpoints and arc centers against analytical trigonometry.
	// Move 1: (30, 10)
	// Move 3: (50, 10)
	// Move 4: G3 to (30, 10) center (40, 10)
	// Move 5: G2 to (50, 10) center (40, 10)
	// Move 6: G3 full circle at (50, 10) center (40, 10)
	wx1, wy1 := rotatePoint(30, 10, ox, oy, deg)
	wx2, wy2 := rotatePoint(50, 10, ox, oy, deg)
	wcx, wcy := rotatePoint(40, 10, ox, oy, deg)

	checkPt := func(idx int, wx, wy float64) {
		t.Helper()
		m := ins.Moves[idx]
		if math.Abs(*m.End[0]-wx) > 1e-3 || math.Abs(*m.End[1]-wy) > 1e-3 {
			t.Fatalf("move %d end = (%.4f, %.4f), want (%.4f, %.4f)", idx, *m.End[0], *m.End[1], wx, wy)
		}
	}
	checkPt(1, wx1, wy1)
	checkPt(3, wx2, wy2)
	checkPt(4, wx1, wy1)
	checkPt(5, wx2, wy2)
	checkPt(6, wx2, wy2)

	for _, idx := range []int{4, 5, 6} {
		a := ins.Moves[idx].Arc
		if a == nil || math.Abs(a.Center[0]-wcx) > 1e-3 || math.Abs(a.Center[1]-wcy) > 1e-3 || math.Abs(a.Radius-10) > 1e-3 {
			t.Fatalf("move %d arc = %+v, want center (%.4f, %.4f) r=10", idx, a, wcx, wcy)
		}
	}
	if math.Abs(ins.Moves[6].Arc.Sweep-2*math.Pi) > 1e-3 {
		t.Fatalf("full circle arc sweep = %.4f, want 2pi", ins.Moves[6].Arc.Sweep)
	}
}

func TestRotateGCodeXYZeroAngleG91AndM6(t *testing.T) {
	prog := "G21 G90 G54\nG0 X10 Y20 Z5\nM30\n"
	out, rep, err := RotateGCodeXY([]byte(prog), 0, 0, 0)
	if err != nil {
		t.Fatalf("0-deg rotation failed: %v", err)
	}
	if string(out) != prog || rep.RotatedMoves != 0 || len(rep.Notes) == 0 {
		t.Fatalf("unexpected 0-deg result: out=%q rep=%+v", string(out), rep)
	}

	// Incremental G91 XY vector rotation by -90 deg: (dx=10, dy=0) -> (0, -10).
	incProg := "G21 G90 G54\nG0 X0 Y0 Z5\nG91 G1 X10 F200\nG90 G0 Z10\nM30\n"
	incOut, incRep, err := RotateGCodeXY([]byte(incProg), 0, 0, -90)
	if err != nil {
		t.Fatalf("G91 rotation failed: %v", err)
	}
	if incRep.RotatedMoves != 2 {
		t.Fatalf("got RotatedMoves=%d, want 2", incRep.RotatedMoves)
	}
	s := setup()
	s.IncludeMoves = true
	ins, err := Inspect(incOut, s)
	if err != nil || !ins.GeometryComplete {
		t.Fatalf("Inspect G91 rotated failed: err=%v complete=%v issues=%+v\n%s", err, ins.GeometryComplete, ins.Issues, string(incOut))
	}
	if math.Abs(*ins.Moves[1].End[0]) > 1e-3 || math.Abs(*ins.Moves[1].End[1]+10) > 1e-3 {
		t.Fatalf("G91 -90 deg end = (%v, %v), want (0, -10)", *ins.Moves[1].End[0], *ins.Moves[1].End[1])
	}

	// M6 clears modal XY so single-axis move immediately after M6 errors until XY is re-established.
	afterM6 := "G21 G90 G54\nG0 X10 Y20 Z5\nM5\nM6 T2\nG0 X30\nM30\n"
	if _, _, err := RotateGCodeXY([]byte(afterM6), 0, 0, 90); err == nil {
		t.Fatal("expected error rotating X-only move right after M6 before Y is re-established")
	}
}

func TestRotateGCodeXYRejections(t *testing.T) {
	cases := []struct {
		name      string
		prog      string
		ox, oy, a float64
	}{
		{"empty program", "", 0, 0, 90},
		{"NaN origin X", "G0 X1 Y1", math.NaN(), 0, 90},
		{"Inf origin Y", "G0 X1 Y1", 0, math.Inf(1), 90},
		{"NaN angle", "G0 X1 Y1", 0, 0, math.NaN()},
		{"angle below -360", "G0 X1 Y1", 0, 0, -361},
		{"angle above 360", "G0 X1 Y1", 0, 0, 361},
		{"X before Y established", "G21 G90\nG0 X10", 0, 0, 45},
		{"Y before X established", "G21 G90\nG0 Y10", 0, 0, 45},
		{"G18 arc cannot rotate", "G21 G90 G18\nG0 X10 Y0 Z0\nG2 X-10 Z0 I-10 K0 F100", 0, 0, 45},
		{"G19 arc cannot rotate", "G21 G90 G19\nG0 X0 Y10 Z0\nG3 Y-10 Z0 J-10 K0 F100", 0, 0, 45},
		{"syntax error", "G0 X10 (unterminated", 0, 0, 45},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := RotateGCodeXY([]byte(tc.prog), tc.ox, tc.oy, tc.a); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}
