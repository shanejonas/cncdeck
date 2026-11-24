package workspace

import (
	"strings"
	"testing"
)

func TestMoveClearanceFindsInteriorAndHolderHits(t *testing.T) {
	s := Default()
	s.Vises = nil
	s.WorkOrigin = Pose{}
	tool := &ToolEnvelope{Diameter: 6, Stickout: 20, HolderDiameter: 30, HolderLength: 40}
	initial := Vec3{-20, 111, 10}
	p, e := InspectProgramWithClearance(s, []byte("G21 G90 G54\nG0 X326 Y111 Z10"), ClearanceOptions{Tool: tool, InitialPosition: &initial})
	if e != nil {
		t.Fatal(e)
	}
	c := p.MoveClearance
	if !c.CoverageComplete || len(c.CheckedMoves) != 1 || len(c.CheckedMoves[0].PossibleOverlaps) == 0 {
		t.Fatal(c)
	}
	if c.GeometryComplete || p.HardwareExecutable {
		t.Fatal("preview reported complete assembly or execution approval")
	}
	// Tip and exposed tool pass beside stock; a larger holder overlaps its side.
	initial = Vec3{80, 160, 30}
	p, e = InspectProgramWithClearance(s, []byte("G21 G90 G54\nG1 X220 Y160 Z30 F100"), ClearanceOptions{Tool: tool, InitialPosition: &initial})
	if e != nil {
		t.Fatal(e)
	}
	hits := strings.Join(p.MoveClearance.CheckedMoves[0].PossibleOverlaps, ";")
	if !strings.Contains(hits, "estimated stock · holder") || strings.Contains(hits, "exposed tool") {
		t.Fatal(hits)
	}
}
func TestMoveClearanceDoesNotUseWholeProgramBox(t *testing.T) {
	s := Default()
	s.Vises = nil
	s.WorkOrigin = Pose{}
	start := Vec3{-10, -10, 10}
	p, e := InspectProgramWithClearance(s, []byte("G21 G90 G54\nG0 X316\nY232"), ClearanceOptions{InitialPosition: &start})
	if e != nil {
		t.Fatal(e)
	}
	if len(p.PossibleOverlaps) == 0 || len(p.MoveClearance.CheckedMoves) != 2 {
		t.Fatal(p)
	}
	for _, m := range p.MoveClearance.CheckedMoves {
		if len(m.PossibleOverlaps) > 0 {
			t.Fatal("individual move incorrectly used global extents", m)
		}
	}
	if p.MoveClearance.Tool != nil || !strings.Contains(strings.Join(p.MoveClearance.Warnings, " "), "centerline") {
		t.Fatal("missing tool envelope not explicit")
	}
}
func TestMoveClearanceUnsupportedAndUnknown(t *testing.T) {
	s := Default()
	s.WorkOrigin = Pose{}
	p, e := InspectProgram(s, []byte("G21 G90 G54 G17\nG0 X10 Y10 Z80\nG1 X20 F100\nG2 X30 Y10 I5 J0\nG1 X40\nG28\nG1 X50"))
	if e != nil {
		t.Fatal(e)
	}
	c := p.MoveClearance
	if c.CoverageComplete || len(c.Skipped) != 2 || len(c.CheckedMoves) != 2 || c.UnrecordedBlocks != 1 {
		t.Fatal(c)
	}
	if c.Skipped[0].Line != 2 || c.Skipped[1].Line != 4 {
		t.Fatal(c.Skipped)
	}
	p, e = InspectProgram(s, []byte("G21 G90 G54\nG0 X10 Y10 Z80\nG53 G0 X20\nG55 G1 X30 F100"))
	if e != nil || len(p.MoveClearance.CheckedMoves) != 0 || p.MoveClearance.CoverageComplete {
		t.Fatal(p, e)
	}
}
func TestMoveClearanceTransformsAndUnits(t *testing.T) {
	s := Default()
	s.Vises = nil
	s.WorkOrigin = Pose{Position: Vec3{100, 80, 90}, Yaw: 90}
	start := Vec3{0, 0, 10}
	p, e := InspectProgramWithClearance(s, []byte("G20 G91 G54\nG1 X1 Y2 Z0 F10"), ClearanceOptions{InitialPosition: &start})
	if e != nil {
		t.Fatal(e)
	}
	m := p.MoveClearance.CheckedMoves[0]
	for i, want := range (Vec3{49.2, 105.4, 100}) {
		closeTo(t, m.End[i], want)
	}
	for i, want := range (Vec3{100, 80, 100}) {
		closeTo(t, m.Start[i], want)
	}
}
func TestMoveClearanceOutputLimitAndInvalidEnvelope(t *testing.T) {
	s := Default()
	start := Vec3{0, 0, 100}
	p, e := InspectProgramWithClearance(s, []byte("G21 G90 G54\n"+strings.Repeat("G0 X1\n", 10002)), ClearanceOptions{InitialPosition: &start})
	if e != nil || p.MoveClearance.CoverageComplete || len(p.MoveClearance.CheckedMoves) != 10000 || p.MoveClearance.UnrecordedBlocks != 2 {
		t.Fatal(e, p.MoveClearance.UnrecordedBlocks)
	}
	if _, e = InspectProgramWithClearance(s, []byte("G21"), ClearanceOptions{Tool: &ToolEnvelope{Diameter: -1}}); e == nil {
		t.Fatal("negative dimensions accepted")
	}
}
