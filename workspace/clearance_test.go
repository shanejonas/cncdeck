package workspace

import (
	"cncdeck/gcode"
	"math"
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
	// Line 2 has unknown start XYZ (skipped); lines 3 (G1), 4 (G2 arc), and 5 (G1) are checked; line 7 after G28 is unrecorded.
	if c.CoverageComplete || len(c.Skipped) != 1 || len(c.CheckedMoves) != 3 || c.UnrecordedBlocks != 1 {
		t.Fatal(c)
	}
	if c.Skipped[0].Line != 2 {
		t.Fatal(c.Skipped)
	}
	if c.CheckedMoves[1].Line != 4 || c.CheckedMoves[1].Motion != "G2" || len(c.CheckedMoves[1].SampledPoints) < 5 {
		t.Fatalf("expected line 4 G2 arc to be checked with sampled points, got %+v", c.CheckedMoves[1])
	}
	// A synthetic G2 move missing ArcParams must still be skipped.
	p0, p10, p80 := 0.0, 10.0, 80.0
	noArc := CheckProgramMoves(s, gcode.Report{
		GeometryComplete: true,
		MotionBlocks:     1,
		Moves: []gcode.Move{{
			Line:             1,
			Motion:           "G2",
			CoordinateSystem: "G54",
			Start:            [3]*float64{&p0, &p0, &p80},
			End:              [3]*float64{&p10, &p0, &p80},
		}},
	}, ClearanceOptions{})
	if noArc.CoverageComplete || len(noArc.Skipped) != 1 || len(noArc.CheckedMoves) != 0 {
		t.Fatalf("expected arc without ArcParams to be skipped, got %+v", noArc)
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
	if _, e = InspectProgramWithClearance(s, []byte("G21"), ClearanceOptions{
		ToolEnvelopes: map[int]ToolEnvelope{1: {Diameter: 6, Stickout: 20, HolderDiameter: 0, HolderLength: 30}},
	}); e == nil {
		t.Fatal("invalid tool envelope in map accepted")
	}
	if _, e = InspectProgramWithClearance(s, []byte("G21"), ClearanceOptions{
		ToolEnvelopes: map[int]ToolEnvelope{-1: {Diameter: 6, Stickout: 20, HolderDiameter: 20, HolderLength: 30}},
	}); e == nil {
		t.Fatal("negative tool number in map accepted")
	}
}

func TestMoveClearanceXYArcHitsViseJaw(t *testing.T) {
	s := Default()
	s.WorkOrigin = Pose{}
	s.Stock.Removed = true
	tool := &ToolEnvelope{Diameter: 6, Stickout: 20, HolderDiameter: 20, HolderLength: 30}
	start := Vec3{100, 140, 35}

	// G3 CCW semicircle from (100,140) to (200,140) centered at (150,140) swings through Y=90 inside the vise opening.
	clearProg := "G21 G90 G54 G17\nG3 X200 Y140 I50 J0 F300"
	pClear, err := InspectProgramWithClearance(s, []byte(clearProg), ClearanceOptions{Tool: tool, InitialPosition: &start})
	if err != nil {
		t.Fatal(err)
	}
	if len(pClear.MoveClearance.CheckedMoves) != 1 || len(pClear.MoveClearance.CheckedMoves[0].PossibleOverlaps) != 0 || len(pClear.MoveClearance.Issues) != 0 {
		t.Fatalf("expected inward G3 arc to clear vise jaws, got %+v", pClear.MoveClearance)
	}
	if len(pClear.MoveClearance.CheckedMoves[0].SampledPoints) < 5 {
		t.Fatalf("expected sampled arc points, got %d", len(pClear.MoveClearance.CheckedMoves[0].SampledPoints))
	}

	// G2 CW semicircle with the exact same endpoints swings through Y=190 straight into the fixed vise jaw.
	hitProg := "G21 G90 G54 G17\nG2 X200 Y140 I50 J0 F300"
	pHit, err := InspectProgramWithClearance(s, []byte(hitProg), ClearanceOptions{Tool: tool, InitialPosition: &start})
	if err != nil {
		t.Fatal(err)
	}
	c := pHit.MoveClearance
	if !c.CoverageComplete || len(c.CheckedMoves) != 1 {
		t.Fatalf("unexpected clearance coverage: %+v", c)
	}
	mc := c.CheckedMoves[0]
	// Radius 50, sweep pi -> sagitta <= 0.05 mm needs ceil(pi / (2*acos(1-0.05/50))) = 36 segments -> 37 points.
	if len(mc.SampledPoints) != 37 {
		t.Fatalf("got %d sampled points, want 37", len(mc.SampledPoints))
	}
	// Verify every sampled point lies on the circle of radius 50 around (150, 140) at Z=35.
	for idx, pt := range mc.SampledPoints {
		r := math.Hypot(pt[0]-150, pt[1]-140)
		if math.Abs(r-50) > 1e-6 || math.Abs(pt[2]-35) > 1e-6 {
			t.Fatalf("sampled point %d (%v) drifted off arc (r=%.6f)", idx, pt, r)
		}
	}
	if len(mc.PossibleOverlaps) == 0 {
		t.Fatalf("expected G2 arc belly to hit vise jaw")
	}
	if len(c.Issues) != len(mc.PossibleOverlaps) {
		t.Fatalf("expected deduplicated Issues (%d) to match PossibleOverlaps (%d): %+v", len(c.Issues), len(mc.PossibleOverlaps), c.Issues)
	}
	foundFixtureIssue := false
	for _, iss := range c.Issues {
		if iss.Code == "fixture_overlap" && iss.Motion == "G2" && iss.Line == 2 && strings.Contains(iss.Obstacle, "vise-1") {
			foundFixtureIssue = true
		}
	}
	if !foundFixtureIssue {
		t.Fatalf("expected structured fixture_overlap issue against vise-1, got %+v", c.Issues)
	}
}

func TestMoveClearanceHelicalArcHitsPlateAndRotates(t *testing.T) {
	s := Default()
	s.Vises = nil
	s.Stock.Removed = true
	s.WorkOrigin = Pose{}
	tool := &ToolEnvelope{Diameter: 6, Stickout: 20, HolderDiameter: 20, HolderLength: 30}
	start := Vec3{150, 100, 25}

	// Full-circle helix descending from Z=25 to Z=10 passes through fixture plate top at Z=17.8.
	hitProg := "G21 G90 G54 G17\nG3 X150 Y100 Z10 I-20 J0 F200"
	pHit, err := InspectProgramWithClearance(s, []byte(hitProg), ClearanceOptions{Tool: tool, InitialPosition: &start})
	if err != nil {
		t.Fatal(err)
	}
	mc := pHit.MoveClearance.CheckedMoves[0]
	// Verify linear Z interpolation from 25 down to 10 across every sampled point.
	nSeg := len(mc.SampledPoints) - 1
	if nSeg < 4 || nSeg > 512 {
		t.Fatalf("unexpected helical segment count: %d", nSeg)
	}
	for k, pt := range mc.SampledPoints {
		wantZ := 25.0 + (10.0-25.0)*float64(k)/float64(nSeg)
		closeTo(t, pt[2], wantZ)
	}
	if !strings.Contains(strings.Join(mc.PossibleOverlaps, ";"), "fixture plate · exposed tool") {
		t.Fatalf("expected helical descent into plate to hit fixture plate, got %+v", mc.PossibleOverlaps)
	}
	if len(pHit.MoveClearance.Issues) == 0 || pHit.MoveClearance.Issues[0].Code != "fixture_overlap" || pHit.MoveClearance.Issues[0].Part != "exposed_tool" {
		t.Fatalf("unexpected helical issues: %+v", pHit.MoveClearance.Issues)
	}

	// Helix staying above plate top (Z=25 to Z=20) clears the plate.
	clearProg := "G21 G90 G54 G17\nG3 X150 Y100 Z20 I-20 J0 F200"
	pClear, err := InspectProgramWithClearance(s, []byte(clearProg), ClearanceOptions{Tool: tool, InitialPosition: &start})
	if err != nil {
		t.Fatal(err)
	}
	if len(pClear.MoveClearance.Issues) != 0 {
		t.Fatalf("expected helix above plate to be clear, got %+v", pClear.MoveClearance.Issues)
	}

	// Verify rotated WorkOrigin (90 deg yaw) maps every arc sampled point into plate frame.
	s.WorkOrigin = Pose{Position: Vec3{100, 80, 50}, Yaw: 90}
	rotStart := Vec3{10, 0, 10}
	rotProg := "G21 G90 G54 G17\nG3 X0 Y10 Z10 I-10 J0 F200"
	pRot, err := InspectProgramWithClearance(s, []byte(rotProg), ClearanceOptions{InitialPosition: &rotStart})
	if err != nil {
		t.Fatal(err)
	}
	pts := pRot.MoveClearance.CheckedMoves[0].SampledPoints
	rotSegs := len(pts) - 1
	for k, pt := range pts {
		theta := (math.Pi / 2) * float64(k) / float64(rotSegs)
		gx, gy := 10*math.Cos(theta), 10*math.Sin(theta)
		// Yaw +90 around (100, 80, 50): (100 - gy, 80 + gx, 60).
		closeTo(t, pt[0], 100-gy)
		closeTo(t, pt[1], 80+gx)
		closeTo(t, pt[2], 60)
	}
}

func TestMoveClearanceMultiToolEnvelopes(t *testing.T) {
	s := Default()
	s.Vises = nil
	s.WorkOrigin = Pose{}
	initial := Vec3{80, 160, 30}

	// Expanded stock occupies X:[91,215], Y:[69,153], Z:[41.2,65.2].
	// Moving along Y=160, Z=30 passes 7 mm outside the expanded stock in Y.
	// T1 has a narrow 10 mm holder (radius 5 < 7) -> clear.
	// T2 has a wide 30 mm holder (radius 15 > 7) -> hits stock holder.
	// T3 has no entry in ToolEnvelopes and falls back to options.Tool (wide holder) -> hits stock holder.
	prog := strings.Join([]string{
		"G21 G90 G54",
		"T1",
		"G1 X220 Y160 Z30 F200",
		"M5",
		"M6 T2",
		"G0 X80 Y160 Z30",
		"G1 X220 Y160 Z30 F200",
		"M5",
		"M6 T3",
		"G0 X80 Y160 Z30",
		"G1 X220 Y160 Z30 F200",
		"M5",
		"M30",
	}, "\n")

	opts := ClearanceOptions{
		InitialPosition: &initial,
		Tool:            &ToolEnvelope{Diameter: 6, Stickout: 20, HolderDiameter: 30, HolderLength: 40},
		ToolEnvelopes: map[int]ToolEnvelope{
			1: {Diameter: 4, Stickout: 20, HolderDiameter: 10, HolderLength: 40},
			2: {Diameter: 6, Stickout: 20, HolderDiameter: 30, HolderLength: 40},
		},
	}

	p, err := InspectProgramWithClearance(s, []byte(prog), opts)
	if err != nil {
		t.Fatal(err)
	}
	c := p.MoveClearance
	if len(c.CheckedMoves) != 3 {
		t.Fatalf("got %d checked moves, want 3: %+v", len(c.CheckedMoves), c.CheckedMoves)
	}
	// Move 0 (line 3, T1): clear.
	if len(c.CheckedMoves[0].PossibleOverlaps) != 0 {
		t.Fatalf("expected T1 with narrow holder to clear stock, got %+v", c.CheckedMoves[0].PossibleOverlaps)
	}
	// Move 1 (line 7, T2): holder overlaps stock.
	if !strings.Contains(strings.Join(c.CheckedMoves[1].PossibleOverlaps, ";"), "estimated stock · holder") {
		t.Fatalf("expected T2 wide holder to overlap stock, got %+v", c.CheckedMoves[1].PossibleOverlaps)
	}
	// Move 2 (line 11, T3): falls back to options.Tool wide holder -> overlaps stock.
	if !strings.Contains(strings.Join(c.CheckedMoves[2].PossibleOverlaps, ";"), "estimated stock · holder") {
		t.Fatalf("expected T3 fallback holder to overlap stock, got %+v", c.CheckedMoves[2].PossibleOverlaps)
	}
	if len(c.Issues) != 2 {
		t.Fatalf("got %d clearance issues, want 2: %+v", len(c.Issues), c.Issues)
	}
	if c.Issues[0].Code != "holder_stock_overlap" || c.Issues[0].Tool == nil || *c.Issues[0].Tool != 2 {
		t.Fatalf("unexpected first issue: %+v", c.Issues[0])
	}
	if c.Issues[1].Code != "holder_stock_overlap" || c.Issues[1].Tool == nil || *c.Issues[1].Tool != 3 {
		t.Fatalf("unexpected second issue: %+v", c.Issues[1])
	}
}
