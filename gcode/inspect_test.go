package gcode

import (
	"math"
	"strings"
	"testing"
)

func setup() Setup {
	return Setup{Units: "mm", DistanceMode: "G90", Plane: "G17", CoordinateSystem: "G54", MachinePosition: []float64{0, 0, 0}, WorkOffsets: map[string][]float64{"G54": {0, 0, 0}, "G55": {10, 20, 30}}, G92: []float64{0, 0, 0}, TLO: ptr(0), Limits: map[string]Limit{"X": {Minimum: ptr(-100), Maximum: ptr(100)}, "Y": {Minimum: ptr(-100), Maximum: ptr(100)}, "Z": {Minimum: ptr(-100), Maximum: ptr(100)}}}
}
func hasIssue(r Report, code string) bool {
	for _, i := range r.Issues {
		if i.Code == code {
			return true
		}
	}
	return false
}
func TestModalUnitsAndOffsets(t *testing.T) {
	s := setup()
	s.TLO = ptr(-2)
	s.G92 = []float64{1, 2, 3}
	r, e := Inspect([]byte("G21 G90 G55\nG1 X1 Y2 Z3 F100\nG91 X1\nG20 G90 G53 G0 X1\nM3 S12000\nM5\nM30\n"), s)
	if e != nil || !r.GeometryComplete {
		t.Fatal(r, e)
	}
	if math.Abs(r.MachineBounds["X"].Max-25.4) > 1e-8 || r.MachineBounds["Y"].Max != 20 || r.MachineBounds["Z"].Max != 28 {
		t.Fatal(r.MachineBounds)
	}
	if r.SpindleRPM == nil || r.SpindleRPM.Max != 12000 || r.FeedMMMin == nil || r.FeedMMMin.Min != 100 {
		t.Fatal(r)
	}
}
func TestArcExtrema(t *testing.T) {
	for _, tc := range []struct {
		program    string
		minY, maxY float64
	}{
		{"G0 X10 Y0\nG3 X-10 Y0 I-10 J0 F100", 0, 10},
		{"G0 X10 Y0\nG2 X-10 Y0 I-10 J0 F100", -10, 0},
		{"G0 X10 Y0\nG3 X10 Y0 I-10 J0 F100", -10, 10},
		{"G0 X10 Y0\nG3 X-10 Y0 R10 F100", 0, 10},
	} {
		r, e := Inspect([]byte(tc.program), setup())
		if e != nil || !r.GeometryComplete {
			t.Fatal(r, e)
		}
		if math.Abs(r.MachineBounds["Y"].Min-tc.minY) > 1e-6 || math.Abs(r.MachineBounds["Y"].Max-tc.maxY) > 1e-6 {
			t.Fatal(tc, r.MachineBounds)
		}
	}
}
func TestLimitsFeedAndUnknowns(t *testing.T) {
	s := setup()
	l := s.Limits["X"]
	l.MaxFeed = ptr(200)
	s.Limits["X"] = l
	r, e := Inspect([]byte("G1 X101 F500\n"), s)
	if e != nil || !hasIssue(r, "travel_limit") || !hasIssue(r, "feed_limit") {
		t.Fatal(r, e)
	}
	for _, program := range []string{"#1=5\nG1 X10 F100", "M98 P1\nG1 X10 F100", "G10 L20 P1 X0\nG1 X10 F100", "G18 G2 X5 Z5 I5", "G1 X[2+3]", "G90 G91 G1 X1", "G81 X5 Z-5 R2", "G1 X2 A30"} {
		r, e := Inspect([]byte(program), setup())
		if e != nil || r.GeometryComplete || len(r.Issues) == 0 {
			t.Fatal(program, r, e)
		}
	}
	r, e = Inspect([]byte("G1 X5 F100"), Setup{})
	if e != nil || r.GeometryComplete || !hasIssue(r, "unknown_modal_state") {
		t.Fatal(r, e)
	}
	r, e = Inspect([]byte("G21 G90 G54 G1 X5 F100"), Setup{})
	if e != nil || r.GeometryComplete || len(r.MachineBounds) != 0 {
		t.Fatal(r, e)
	}
}
func TestToolChangesAndComments(t *testing.T) {
	r, e := Inspect([]byte("%\nN1 G21 G90 (comment M3)\nG1 X1 F100 ; M6\nT3 M6\nG1 Z-5\nM30\nG1 X200\n%\n"), setup())
	if e != nil || r.GeometryComplete || len(r.Tools) != 1 || r.Tools[0] != 3 || !hasIssue(r, "tool_change") || !hasIssue(r, "after_end") {
		t.Fatal(r, e)
	}
	if r.SpindleRPM != nil {
		t.Fatal("comment was interpreted")
	}
	for _, program := range []string{"G1 XNaN", "G1 X1 (unterminated", "G1 X1 )", "G1 X1 X2", "G1 X1e309"} {
		r, e := Inspect([]byte(program), setup())
		if e != nil || r.GeometryComplete {
			t.Fatal(program, r, e)
		}
	}
}
func TestSetupAndInputLimits(t *testing.T) {
	s := setup()
	s.TLO = ptr(math.NaN())
	if _, e := Inspect([]byte("G1 X1"), s); e == nil {
		t.Fatal("NaN setup")
	}
	r, e := Inspect([]byte(strings.Repeat("M999\n", 1200)), setup())
	if e != nil || !r.DetailsTruncated || len(r.Issues) != 1000 {
		t.Fatal(r, e)
	}
}

func TestPartialLimitsAndModalArcs(t *testing.T) {
	s := setup()
	s.Limits["X"] = Limit{Minimum: ptr(-1)}
	r, e := Inspect([]byte("G1 X-2 F100"), s)
	if e != nil || !hasIssue(r, "travel_limit") || !hasIssue(r, "unknown_limits") {
		t.Fatal(r, e)
	}
	r, e = Inspect([]byte("G0 X10 Y0\nG3 I-10 F100\nI-10"), setup())
	if e != nil || !r.GeometryComplete || r.MotionBlocks != 3 || math.Abs(r.MachineBounds["Y"].Min+10) > 1e-6 {
		t.Fatal(r, e)
	}
	for _, code := range []string{"G1 X1 I2 F100", "G2 X10 I5 P2 F100", "G94 G93 G1 X1", "G4 P1 G1 X2"} {
		r, e := Inspect([]byte(code), setup())
		if e != nil || r.GeometryComplete {
			t.Fatal(code, r, e)
		}
	}
}
