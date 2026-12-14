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
	for _, program := range []string{"#1=5\nG1 X10 F100", "M98 P1\nG1 X10 F100", "G10 L20 P1 X0\nG1 X10 F100", "G18 G2 X5 Z5 J5", "G1 X[2+3]", "G90 G91 G1 X1", "G81 X5 Z-5 R2", "G1 X2 A30"} {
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

func TestMoveArcParamsAndModalFields(t *testing.T) {
	s := setup()
	s.IncludeMoves = true
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"T2",
		"M3 S12000",
		"G0 X10 Y0 Z5",
		"G3 X-10 Y0 Z3 I-10 J0 F300",
		"G2 X10 Y0 Z1 R10",
		"M5",
		"G0 Z20",
	}, "\n")
	r, err := Inspect([]byte(prog), s)
	if err != nil || !r.GeometryComplete {
		t.Fatalf("unexpected inspect result: err=%v complete=%v issues=%v", err, r.GeometryComplete, r.Issues)
	}
	if len(r.Moves) != 4 {
		t.Fatalf("got %d moves, want 4", len(r.Moves))
	}

	// Move 0: G0 rapid with T2, S12000, no feed, no arc.
	m0 := r.Moves[0]
	if m0.Arc != nil || m0.Feed != nil {
		t.Fatalf("expected nil arc and nil feed on G0: %+v", m0)
	}
	if m0.SpindleRPM == nil || *m0.SpindleRPM != 12000 {
		t.Fatalf("expected SpindleRPM=12000 on move 0, got %+v", m0.SpindleRPM)
	}
	if m0.Tool == nil || *m0.Tool != 2 {
		t.Fatalf("expected Tool=2 on move 0, got %+v", m0.Tool)
	}

	// Move 1: G3 CCW helical semicircle center (0,0), radius 10, start angle 0, sweep pi.
	m1 := r.Moves[1]
	if m1.Arc == nil {
		t.Fatalf("expected Arc on G3 move")
	}
	if m1.Arc.Plane != "G17" || math.Abs(m1.Arc.Center[0]) > 1e-6 || math.Abs(m1.Arc.Center[1]) > 1e-6 ||
		math.Abs(m1.Arc.Radius-10) > 1e-6 || m1.Arc.Clockwise ||
		math.Abs(m1.Arc.StartAngle) > 1e-6 || math.Abs(m1.Arc.Sweep-math.Pi) > 1e-6 {
		t.Fatalf("unexpected G3 ArcParams: %+v", m1.Arc)
	}
	if m1.Feed == nil || *m1.Feed != 300 {
		t.Fatalf("expected Feed=300 on G3 move, got %+v", m1.Feed)
	}

	// Move 2: G2 CW helical semicircle using R10, center (0,0), radius 10, start angle pi, sweep pi.
	m2 := r.Moves[2]
	if m2.Arc == nil || m2.Arc.Plane != "G17" || !m2.Arc.Clockwise || math.Abs(m2.Arc.Radius-10) > 1e-6 || math.Abs(m2.Arc.Sweep-math.Pi) > 1e-6 {
		t.Fatalf("unexpected G2 ArcParams: %+v", m2.Arc)
	}

	// Move 3: G0 after M5 -> SpindleRPM is nil.
	m3 := r.Moves[3]
	if m3.SpindleRPM != nil {
		t.Fatalf("expected nil SpindleRPM after M5, got %v", *m3.SpindleRPM)
	}
}

func TestEstimatedSeconds(t *testing.T) {
	s := setup()
	// Start at (0,0,0):
	// 1) G0 X100 Y0 Z0 -> 100 mm at 2000 mm/min = 3.0 s
	// 2) G1 X100 Y60 Z80 F600 -> hypot(60,80) = 100 mm at 600 mm/min = 10.0 s
	// 3) G3 X80 Y60 Z70 I-10 J0 F120 -> radius=10, sweep=pi, dz=-10 -> hypot(10*pi, -10) at 120 mm/min
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"G0 X100 Y0 Z0",
		"G1 X100 Y60 Z80 F600",
		"G3 X80 Y60 Z70 I-10 J0 F120",
	}, "\n")
	r, err := Inspect([]byte(prog), s)
	if err != nil || !r.GeometryComplete {
		t.Fatalf("unexpected error: %v %+v", err, r)
	}
	helicalDist := math.Hypot(10*math.Pi, -10)
	want := (100.0/2000.0)*60.0 + (100.0/600.0)*60.0 + (helicalDist/120.0)*60.0
	if math.Abs(r.EstimatedSeconds-want) > 1e-6 {
		t.Fatalf("EstimatedSeconds = %.6f, want %.6f", r.EstimatedSeconds, want)
	}
}

func TestAllowMultiToolAndToolSegments(t *testing.T) {
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 X0 Y0 Z15",
		"G1 X20 Y10 Z-2 F200",
		"M5",
		"M6 T2",
		"M3 S18000",
		"G0 X50 Y40 Z15",
		"G1 X70 Y40 Z-4 F400",
		"M5",
		"M30",
	}, "\n")

	// Default (AllowMultiTool=false) still stops geometry at first M6.
	sDefault := setup()
	sDefault.IncludeMoves = true
	rDefault, err := Inspect([]byte(prog), sDefault)
	if err != nil {
		t.Fatal(err)
	}
	if rDefault.GeometryComplete || len(rDefault.Moves) != 0 {
		t.Fatalf("expected default AllowMultiTool=false to halt at M6, got moves=%d complete=%v", len(rDefault.Moves), rDefault.GeometryComplete)
	}

	// AllowMultiTool=true inspects all subsequent absolute G54 moves with Tool tags and ToolSegments.
	sMulti := setup()
	sMulti.IncludeMoves = true
	sMulti.AllowMultiTool = true
	r, err := Inspect([]byte(prog), sMulti)
	if err != nil {
		t.Fatal(err)
	}
	if !r.GeometryComplete {
		t.Fatalf("expected GeometryComplete=true with AllowMultiTool=true, got issues=%+v", r.Issues)
	}
	if len(r.Moves) != 4 {
		t.Fatalf("got %d moves, want 4", len(r.Moves))
	}
	for i, wantTool := range []int{1, 1, 2, 2} {
		if r.Moves[i].Tool == nil || *r.Moves[i].Tool != wantTool {
			t.Fatalf("move %d tool = %v, want %d", i, r.Moves[i].Tool, wantTool)
		}
	}
	if len(r.ToolSegments) != 2 {
		t.Fatalf("got %d tool segments, want 2: %+v", len(r.ToolSegments), r.ToolSegments)
	}
	seg1, seg2 := r.ToolSegments[0], r.ToolSegments[1]
	if seg1.Tool != 1 || seg1.StartLine != 2 || seg1.EndLine != 5 || seg1.MotionBlocks != 2 {
		t.Fatalf("unexpected seg1: %+v", seg1)
	}
	if seg1.WorkBounds["X"].Min != 0 || seg1.WorkBounds["X"].Max != 20 || seg1.WorkBounds["Z"].Min != -2 || seg1.WorkBounds["Z"].Max != 15 {
		t.Fatalf("unexpected seg1 work bounds: %+v", seg1.WorkBounds)
	}
	// Verify Tool 1 XY/Z does not leak into Tool 2 segment WorkBounds.
	if seg2.Tool != 2 || seg2.StartLine != 7 || seg2.EndLine != 10 || seg2.MotionBlocks != 2 {
		t.Fatalf("unexpected seg2: %+v", seg2)
	}
	if seg2.WorkBounds["X"].Min != 50 || seg2.WorkBounds["X"].Max != 70 || seg2.WorkBounds["Y"].Min != 40 || seg2.WorkBounds["Y"].Max != 40 || seg2.WorkBounds["Z"].Min != -4 || seg2.WorkBounds["Z"].Max != 15 {
		t.Fatalf("unexpected seg2 work bounds: %+v", seg2.WorkBounds)
	}
	// First move after M6 T2 should have unknown start (since M6 clears work position).
	if r.Moves[2].Start[0] != nil || r.Moves[2].Start[2] != nil {
		t.Fatalf("expected unknown start right after M6 T2, got %+v", r.Moves[2].Start)
	}
	// Second move after M6 T2 has full start and end.
	if r.Moves[3].Start[0] == nil || *r.Moves[3].Start[0] != 50 || r.Moves[3].End[2] == nil || *r.Moves[3].End[2] != -4 {
		t.Fatalf("expected full start/end on second move of T2, got %+v", r.Moves[3])
	}
}

func TestInspectEXTAndVacuumMCodes(t *testing.T) {
	s := setup()
	s.IncludeMoves = true
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"M851 S100",
		"M801 S75",
		"M3 S12000",
		"G0 X10 Y10 Z5",
		"S80 M851",
		"G1 X20 Y10 Z-1 F300",
		"M801",
		"M851",
		"M5",
		"M802",
		"M852",
		"M30",
	}, "\n")

	r, err := Inspect([]byte(prog), s)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if !r.GeometryComplete || len(r.Issues) != 0 {
		t.Fatalf("expected complete geometry with no issues, got complete=%v issues=%+v", r.GeometryComplete, r.Issues)
	}
	if r.SpindleRPM == nil || r.SpindleRPM.Min != 12000 || r.SpindleRPM.Max != 12000 {
		t.Fatalf("EXT/vacuum S values corrupted SpindleRPM: %+v", r.SpindleRPM)
	}
	if len(r.Moves) != 2 {
		t.Fatalf("got %d moves, want 2", len(r.Moves))
	}
	for i, mv := range r.Moves {
		if mv.SpindleRPM == nil || *mv.SpindleRPM != 12000 {
			t.Fatalf("move %d SpindleRPM = %v, want 12000", i, mv.SpindleRPM)
		}
	}

	type wantAction struct {
		line int
		code string
		val  *float64
	}
	want := []wantAction{
		{2, "M851", ptr(100)},
		{3, "M801", ptr(75)},
		{4, "M3", nil},
		{4, "S", ptr(12000)},
		{6, "M851", ptr(80)},
		{8, "M801", nil},
		{9, "M851", nil},
		{10, "M5", nil},
		{11, "M802", nil},
		{12, "M852", nil},
		{13, "M30", nil},
	}
	if len(r.Actions) != len(want) {
		t.Fatalf("got %d actions %+v, want %d", len(r.Actions), r.Actions, len(want))
	}
	for i, w := range want {
		got := r.Actions[i]
		if got.Line != w.line || got.Code != w.code {
			t.Fatalf("action[%d] = %+v, want line=%d code=%s", i, got, w.line, w.code)
		}
		if (got.Value == nil) != (w.val == nil) || (got.Value != nil && *got.Value != *w.val) {
			t.Fatalf("action[%d] value = %v, want %v", i, got.Value, w.val)
		}
	}

	// Program with only M851 S100 and no spindle command leaves SpindleRPM nil.
	rNoSpindle, err := Inspect([]byte("G21 G90 G54\nM851 S100\nG0 X5 Y5\nM852\nM30\n"), setup())
	if err != nil || !rNoSpindle.GeometryComplete {
		t.Fatalf("unexpected result: %+v err=%v", rNoSpindle, err)
	}
	if rNoSpindle.SpindleRPM != nil {
		t.Fatalf("expected nil SpindleRPM without spindle commands, got %+v", rNoSpindle.SpindleRPM)
	}

	// Invalid power ranges or ambiguous combinations fail geometry completeness.
	for _, bad := range []string{
		"M851 S101",
		"M851 S-1",
		"M801 S150",
		"M3 M851 S100",
		"M851 M801 S50",
		"G4 P1 M851 S100",
	} {
		rb, err := Inspect([]byte(bad), setup())
		if err != nil || rb.GeometryComplete || len(rb.Issues) == 0 {
			t.Fatalf("expected unsupported issue for %q, got complete=%v issues=%+v err=%v", bad, rb.GeometryComplete, rb.Issues, err)
		}
	}
}

func TestMultiToolWithEXTAndVacuumMCodes(t *testing.T) {
	prog := strings.Join([]string{
		"G21 G90 G54",
		"M6 T1",
		"M851 S100",
		"M3 S12000",
		"G1 X10 Y0 Z-1 F300",
		"M5",
		"M852",
		"M6 T2",
		"M801 S80",
		"M3 S16000",
		"G1 X20 Y0 Z-2 F400",
		"M5",
		"M802",
		"M30",
	}, "\n")

	out, plan, err := PrepareMultiToolProgram([]byte(prog), 1)
	if err != nil {
		t.Fatalf("PrepareMultiToolProgram failed: %v", err)
	}
	if plan.InitialTool != 1 || plan.ToolChanges != 1 || len(plan.Tools) != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if !strings.Contains(string(out), "M851 S100") || !strings.Contains(string(out), "M852") ||
		!strings.Contains(string(out), "M801 S80") || !strings.Contains(string(out), "M802") {
		t.Fatalf("prepared program dropped EXT/vacuum M-codes:\n%s", string(out))
	}

	// Sharing M6 with M851 on one line remains rejected.
	if _, _, err := PrepareMultiToolProgram([]byte("M6 T1 M851 S100\nM30\n"), 0); err == nil {
		t.Fatal("expected error for M6 T1 M851 S100 on the same line")
	}
}

func TestInspectCarveraPeripheralMCodes(t *testing.T) {
	prog := strings.Join([]string{
		"G21 G90 G54",
		"M821",
		"M822",
		"M831",
		"M832",
		"M841",
		"M842",
		"M30",
	}, "\n")
	r, err := Inspect([]byte(prog), setup())
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if !r.GeometryComplete || len(r.Issues) != 0 {
		t.Fatalf("expected clean inspection for M821-M842, got complete=%v issues=%+v", r.GeometryComplete, r.Issues)
	}
	want := []string{"M821", "M822", "M831", "M832", "M841", "M842", "M30"}
	if len(r.Actions) != len(want) {
		t.Fatalf("actions = %+v, want %v", r.Actions, want)
	}
	for i, code := range want {
		if r.Actions[i].Code != code {
			t.Fatalf("action[%d] = %q, want %q", i, r.Actions[i].Code, code)
		}
	}
}

func TestInspectG18G19ArcsAndHelices(t *testing.T) {
	// G18 (ZX plane, right-handed u=Z, v=X, helical w=Y):
	// From (X=10, Y=5, Z=0) to (X=-10, Y=5, Z=0) with center (X=0, Z=0):
	// G2 (CW viewed from +Y) arches UP to Z=+10; G3 (CCW) arches DOWN to Z=-10.
	s := setup()
	s.IncludeMoves = true
	rUp, err := Inspect([]byte("G21 G90 G54 G18\nG0 X10 Y5 Z0\nG2 X-10 Y5 Z0 I-10 K0 F300\n"), s)
	if err != nil || !rUp.GeometryComplete || len(rUp.Issues) != 0 {
		t.Fatalf("G18 G2 failed: err=%v complete=%v issues=%+v", err, rUp.GeometryComplete, rUp.Issues)
	}
	if math.Abs(rUp.MachineBounds["Z"].Min-0) > 1e-6 || math.Abs(rUp.MachineBounds["Z"].Max-10) > 1e-6 {
		t.Fatalf("G18 G2 Z bounds = %+v, want [0, 10]", rUp.MachineBounds["Z"])
	}
	if len(rUp.Moves) != 2 || rUp.Moves[1].Arc == nil || rUp.Moves[1].Arc.Plane != "G18" ||
		!rUp.Moves[1].Arc.Clockwise || math.Abs(rUp.Moves[1].Arc.Radius-10) > 1e-6 ||
		math.Abs(rUp.Moves[1].Arc.Sweep-math.Pi) > 1e-6 {
		t.Fatalf("unexpected G18 G2 ArcParams: %+v", rUp.Moves)
	}

	rDown, err := Inspect([]byte("G21 G90 G54 G18\nG0 X10 Y5 Z0\nG3 X-10 Y5 Z0 I-10 K0 F300\n"), s)
	if err != nil || !rDown.GeometryComplete {
		t.Fatalf("G18 G3 failed: err=%v complete=%v issues=%+v", err, rDown.GeometryComplete, rDown.Issues)
	}
	if math.Abs(rDown.MachineBounds["Z"].Min+10) > 1e-6 || math.Abs(rDown.MachineBounds["Z"].Max-0) > 1e-6 {
		t.Fatalf("G18 G3 Z bounds = %+v, want [-10, 0]", rDown.MachineBounds["Z"])
	}

	// G18 helical arc with Y movement and R-format G18 arc.
	rHelix18, err := Inspect([]byte("G21 G90 G54 G18\nG0 X10 Y0 Z0\nG2 X-10 Y10 Z0 R10 F120\n"), s)
	if err != nil || !rHelix18.GeometryComplete {
		t.Fatalf("G18 R helix failed: err=%v complete=%v issues=%+v", err, rHelix18.GeometryComplete, rHelix18.Issues)
	}
	if math.Abs(rHelix18.MachineBounds["Z"].Max-10) > 1e-6 || math.Abs(rHelix18.MachineBounds["Y"].Max-10) > 1e-6 {
		t.Fatalf("unexpected G18 helical bounds: %+v", rHelix18.MachineBounds)
	}
	want18Sec := (10.0/assumedRapidMMMin)*60.0 + (math.Hypot(10*math.Pi, 10)/120.0)*60.0
	if math.Abs(rHelix18.EstimatedSeconds-want18Sec) > 1e-6 {
		t.Fatalf("G18 helical EstimatedSeconds = %.6f, want %.6f", rHelix18.EstimatedSeconds, want18Sec)
	}

	// G19 (YZ plane, right-handed u=Y, v=Z, helical w=X):
	// From (X=5, Y=10, Z=0) to (X=5, Y=-10, Z=0) with center (Y=0, Z=0):
	// G3 (CCW viewed from +X) arches UP to Z=+10; G2 (CW) arches DOWN to Z=-10.
	r19Up, err := Inspect([]byte("G21 G90 G54 G19\nG0 X5 Y10 Z0\nG3 X5 Y-10 Z0 J-10 K0 F300\n"), s)
	if err != nil || !r19Up.GeometryComplete || len(r19Up.Issues) != 0 {
		t.Fatalf("G19 G3 failed: err=%v complete=%v issues=%+v", err, r19Up.GeometryComplete, r19Up.Issues)
	}
	if math.Abs(r19Up.MachineBounds["Z"].Min-0) > 1e-6 || math.Abs(r19Up.MachineBounds["Z"].Max-10) > 1e-6 {
		t.Fatalf("G19 G3 Z bounds = %+v, want [0, 10]", r19Up.MachineBounds["Z"])
	}
	if r19Up.Moves[1].Arc == nil || r19Up.Moves[1].Arc.Plane != "G19" || r19Up.Moves[1].Arc.Clockwise {
		t.Fatalf("unexpected G19 G3 ArcParams: %+v", r19Up.Moves[1].Arc)
	}

	r19Down, err := Inspect([]byte("G21 G90 G54 G19\nG0 X5 Y10 Z0\nG2 X15 Y-10 Z0 R10 F120\n"), s)
	if err != nil || !r19Down.GeometryComplete {
		t.Fatalf("G19 G2 R helix failed: err=%v complete=%v issues=%+v", err, r19Down.GeometryComplete, r19Down.Issues)
	}
	if math.Abs(r19Down.MachineBounds["Z"].Min+10) > 1e-6 || math.Abs(r19Down.MachineBounds["X"].Max-15) > 1e-6 {
		t.Fatalf("unexpected G19 G2 bounds: %+v", r19Down.MachineBounds)
	}
	want19Sec := (math.Hypot(5, 10)/assumedRapidMMMin)*60.0 + (math.Hypot(10*math.Pi, 10)/120.0)*60.0
	if math.Abs(r19Down.EstimatedSeconds-want19Sec) > 1e-6 {
		t.Fatalf("G19 helical EstimatedSeconds = %.6f, want %.6f", r19Down.EstimatedSeconds, want19Sec)
	}

	// Reject wrong center-offset letter for each plane and missing plane.
	for _, bad := range []string{
		"G17\nG0 X10 Y0 Z0\nG2 X-10 Y0 I-10 K0 F100",
		"G18\nG0 X10 Y0 Z0\nG2 X-10 Z0 I-10 J0 F100",
		"G19\nG0 X0 Y10 Z0\nG3 Y-10 Z0 I0 J-10 F100",
	} {
		rb, err := Inspect([]byte(bad), s)
		if err != nil || rb.GeometryComplete || !hasIssue(rb, "arc") {
			t.Fatalf("expected arc error for %q, got complete=%v issues=%+v err=%v", bad, rb.GeometryComplete, rb.Issues, err)
		}
	}
	sNoPlane := setup()
	sNoPlane.Plane = ""
	rb, err := Inspect([]byte("G0 X10 Y0 Z0\nG2 X-10 Y0 I-10 J0 F100"), sNoPlane)
	if err != nil || rb.GeometryComplete || !hasIssue(rb, "arc") {
		t.Fatalf("expected arc error with empty plane, got complete=%v issues=%+v err=%v", rb.GeometryComplete, rb.Issues, err)
	}
}

func TestInspectMultiToolGeometryComplete(t *testing.T) {
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X0 Y0",
		"G1 X20 Y10 Z-2 F300",
		"M5",
		"M6 T2",
		"M3 S18000",
		"G0 Z15",
		"G0 X40 Y30",
		"G1 X60 Y30 Z-4 F400",
		"M5",
		"M30",
	}, "\n")

	s := setup()
	s.IncludeMoves = true
	s.AllowMultiTool = true
	r, err := Inspect([]byte(prog), s)
	if err != nil {
		t.Fatal(err)
	}
	if !r.GeometryComplete {
		t.Fatalf("expected GeometryComplete=true after mid-job M6, got issues=%+v", r.Issues)
	}
	foundNote := false
	for _, note := range r.Notes {
		if strings.Contains(note, "M490.2") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatalf("expected non-blocking note about M490.2 measurement, got notes=%+v", r.Notes)
	}
	// XY travel limits after M6 must still be checked.
	overXY := strings.Replace(prog, "G1 X60 Y30 Z-4 F400", "G1 X150 Y30 Z-4 F400", 1)
	rOver, err := Inspect([]byte(overXY), s)
	if err != nil {
		t.Fatal(err)
	}
	if !hasIssue(rOver, "travel_limit") {
		t.Fatalf("expected post-M6 X travel_limit issue, got issues=%+v", rOver.Issues)
	}
	// Incremental move on unknown axis immediately after M6 still marks GeometryComplete=false.
	badG91 := strings.Join([]string{
		"G21 G90 G54 G17",
		"T1",
		"G0 X0 Y0 Z15",
		"M5",
		"M6 T2",
		"G91 G1 X10 F200",
		"M30",
	}, "\n")
	rG91, err := Inspect([]byte(badG91), s)
	if err != nil {
		t.Fatal(err)
	}
	if rG91.GeometryComplete {
		t.Fatalf("expected GeometryComplete=false for G91 move from unknown post-M6 position")
	}
	// Missing WCS offset after M6 still marks GeometryComplete=false.
	badWCS := strings.Join([]string{
		"G21 G90 G54 G17",
		"T1",
		"G0 X0 Y0 Z15",
		"M5",
		"M6 T2",
		"G56 G0 X10 Y10 Z15",
		"M30",
	}, "\n")
	rWCS, err := Inspect([]byte(badWCS), s)
	if err != nil {
		t.Fatal(err)
	}
	if rWCS.GeometryComplete {
		t.Fatalf("expected GeometryComplete=false when switching to unmapped WCS after M6")
	}
}

func TestInspectMoveCap100000(t *testing.T) {
	s := setup()
	s.IncludeMoves = true

	prog12k := "G21 G90 G54\n" + strings.Repeat("G1 X1 F300\n", 12000)
	r12k, err := Inspect([]byte(prog12k), s)
	if err != nil {
		t.Fatal(err)
	}
	if !r12k.GeometryComplete || r12k.MovesTruncated || len(r12k.Moves) != 12000 {
		t.Fatalf("12k moves unexpectedly truncated: complete=%v truncated=%v moves=%d", r12k.GeometryComplete, r12k.MovesTruncated, len(r12k.Moves))
	}

	prog100k := "G21 G90 G54\n" + strings.Repeat("G1 X1 F300\n", 100002)
	r100k, err := Inspect([]byte(prog100k), s)
	if err != nil {
		t.Fatal(err)
	}
	if !r100k.MovesTruncated || len(r100k.Moves) != 100000 || r100k.MotionBlocks != 100002 {
		t.Fatalf("100002 moves cap mismatch: truncated=%v moves=%d motionBlocks=%d", r100k.MovesTruncated, len(r100k.Moves), r100k.MotionBlocks)
	}
}

func TestInspectPostM6RepeatedWCSPreservesWorkZ(t *testing.T) {
	s := setup()
	s.AllowMultiTool = true
	s.IncludeMoves = true

	// After M6 T2, the first op establishes XYZ. A second same-tool op re-states
	// G17 G90 G54 before G0 Z15 -> G0 X... Y...; GeometryComplete must stay true
	// and every move after the first post-M6 re-positioning must retain known Z.
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 Z-1 F200",
		"G0 Z15",
		"M5",
		"M6 T2",
		"M3 S12000",
		"G0 Z15",
		"G0 X20 Y20",
		"G1 Z-2 F200",
		"G0 Z15",
		"M5",
		"G17 G90 G54",
		"M3 S12000",
		"G0 Z15",
		"G0 X30 Y30",
		"G1 Z-3 F200",
		"G0 Z15",
		"M5",
		"M30",
	}, "\n")

	r, err := Inspect([]byte(prog), s)
	if err != nil {
		t.Fatal(err)
	}
	if !r.GeometryComplete {
		t.Fatalf("expected GeometryComplete=true when post-M6 operation repeats active G54, issues=%+v", r.Issues)
	}
	// Check line 18 (G0 Z15 after repeated G54) has known start XYZ.
	found := false
	for _, mv := range r.Moves {
		if mv.Line == 18 {
			found = true
			for axis := 0; axis < 3; axis++ {
				if mv.Start[axis] == nil || mv.End[axis] == nil {
					t.Fatalf("line 18 move lost known axis %d after repeated G54: start=%+v end=%+v", axis, mv.Start, mv.End)
				}
			}
		}
	}
	if !found {
		t.Fatal("did not record move for line 18")
	}
}

func TestInspectPostM6G53ParkPreservesGeometryComplete(t *testing.T) {
	s := setup()
	s.AllowMultiTool = true
	s.IncludeMoves = true

	// Multi-tool program: T20 -> M6 T32 -> work cuts -> G53 G0 Z-2 park (and G53 XY park).
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"T20",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 Z-2 F200",
		"G1 X30 Y10 F400",
		"G0 Z15",
		"M5",
		"M6 T32",
		"M3 S16000",
		"G0 Z15",
		"G0 X20 Y20",
		"G1 Z-3 F250",
		"G1 X40 Y20 F500",
		"G0 Z15",
		"M5",
		"G53 G0 Z-2",
		"G53 G0 X-5 Y-5",
		"M30",
	}, "\n")

	r, err := Inspect([]byte(prog), s)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if !r.GeometryComplete {
		t.Fatalf("expected GeometryComplete=true after post-M6 G53 park, got issues=%+v", r.Issues)
	}
	if !r.UsesMachineCoordinates {
		t.Fatal("expected UsesMachineCoordinates=true")
	}
	// Verify G53 machine Z=-2 was checked against travel limits and recorded in MachineBounds.
	if b, ok := r.MachineBounds["Z"]; !ok || b.Min > -2 || b.Max < -2 {
		t.Fatalf("expected MachineBounds[Z] to include -2, got %+v", r.MachineBounds["Z"])
	}

	// G53 XY park (without Z) followed by G53 Z park and a subsequent absolute work move also stays complete.
	progFollowUp := strings.Join([]string{
		"G21 G90 G54 G17",
		"T20",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 Z-2 F200",
		"M5",
		"M6 T32",
		"M3 S16000",
		"G0 Z15",
		"G0 X20 Y20",
		"G1 Z-2 F200",
		"G0 Z15",
		"G53 G0 X-5 Y-5",
		"G53 G0 Z-2",
		"G0 X25 Y25",
		"G0 Z15",
		"G1 Z-1 F200",
		"M5",
		"M30",
	}, "\n")
	rFollow, err := Inspect([]byte(progFollowUp), s)
	if err != nil {
		t.Fatalf("Inspect follow-up failed: %v", err)
	}
	if !rFollow.GeometryComplete {
		t.Fatalf("expected GeometryComplete=true for post-M6 G53 XY/Z park + absolute work resume, issues=%+v", rFollow.Issues)
	}

	// Negative safety check 1: G53 Z exceeding travel limit still reports travel_limit.
	overLimit := strings.Replace(prog, "G53 G0 Z-2", "G53 G0 Z150", 1)
	rOver, err := Inspect([]byte(overLimit), s)
	if err != nil {
		t.Fatal(err)
	}
	if !hasIssue(rOver, "travel_limit") {
		t.Fatalf("expected travel_limit issue for out-of-range post-M6 G53 Z150, got issues=%+v", rOver.Issues)
	}

	// Negative safety check 2: Incremental G91 Z move right after post-M6 G53 Z-2
	// still marks GeometryComplete=false because work Z is unknown after machine-Z move with pending TLO.
	badInc := strings.Replace(prog, "G53 G0 X-5 Y-5", "G91 G1 Z-1 F200", 1)
	rBadInc, err := Inspect([]byte(badInc), s)
	if err != nil {
		t.Fatal(err)
	}
	if rBadInc.GeometryComplete {
		t.Fatal("expected GeometryComplete=false for G91 Z move after post-M6 G53 Z-2")
	}
}

func TestInspectOver1000ActionsNotTruncated(t *testing.T) {
	var b strings.Builder
	b.WriteString("G21 G90 G54 G17\n")
	b.WriteString("T1\n")
	b.WriteString("M3 S10000\n")
	b.WriteString("G0 Z10\n")
	b.WriteString("G0 X0 Y0\n")
	for i := 0; i < 400; i++ {
		b.WriteString("S12000\n")
		b.WriteString("G4 P0.1\n")
		b.WriteString("M851 S80\n")
	}
	b.WriteString("G1 X10 Y0 Z-1 F300\n")
	b.WriteString("G0 Z10\n")
	b.WriteString("M852\n")
	b.WriteString("M5\n")
	b.WriteString("M30\n")

	r, err := Inspect([]byte(b.String()), setup())
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if !r.GeometryComplete {
		t.Fatalf("expected GeometryComplete=true for 1200+ actions, got issues=%+v", r.Issues)
	}
	if r.DetailsTruncated {
		t.Fatalf("expected DetailsTruncated=false when only Actions exceeded 1000 (issues=%d)", len(r.Issues))
	}
	if r.TotalActions < 1200 {
		t.Fatalf("expected TotalActions >= 1200, got %d", r.TotalActions)
	}
	if len(r.Actions) != 1000 {
		t.Fatalf("expected Actions slice capped at 1000, got %d", len(r.Actions))
	}
	// Verify the final spindle state transition (M5) is preserved in Actions so downstream spindle-stop checks succeed.
	spindleOn := false
	for _, a := range r.Actions {
		switch a.Code {
		case "M3", "M4":
			spindleOn = true
		case "M5":
			spindleOn = false
		}
	}
	if spindleOn {
		t.Fatalf("expected final M5 preserved in Actions tail so spindle ends stopped; last action=%+v", r.Actions[len(r.Actions)-1])
	}
}

func TestPerAxisFeedLimitVectorMath(t *testing.T) {
	s := setup()
	xLim := s.Limits["X"]
	xLim.MaxFeed = ptr(3000)
	s.Limits["X"] = xLim
	yLim := s.Limits["Y"]
	yLim.MaxFeed = ptr(3000)
	s.Limits["Y"] = yLim
	zLim := s.Limits["Z"]
	zLim.MaxFeed = ptr(2000)
	s.Limits["Z"] = zLim

	// 3D ramp: X moves 100 mm while Z moves -1 mm at F2400 -> Z velocity is ~24 mm/min <= 2000.
	rRamp, err := Inspect([]byte("G21 G90 G54\nG0 X0 Y0 Z0\nG1 X100 Y0 Z-1 F2400\n"), s)
	if err != nil {
		t.Fatalf("Inspect ramp: %v", err)
	}
	if hasIssue(rRamp, "feed_limit") {
		t.Fatalf("expected 3D ramp Z component (~24 mm/min) to pass Z max=2000, got issues=%+v", rRamp.Issues)
	}

	// Pure vertical plunge at F2400 exceeds Z max=2000 -> must emit feed_limit.
	rPlunge, err := Inspect([]byte("G21 G90 G54\nG0 X0 Y0 Z0\nG1 Z-10 F2400\n"), s)
	if err != nil {
		t.Fatalf("Inspect plunge: %v", err)
	}
	if !hasIssue(rPlunge, "feed_limit") {
		t.Fatalf("expected pure Z plunge F2400 to trigger feed_limit for Z max=2000, got issues=%+v", rPlunge.Issues)
	}

	// Helical arc ramp: R=10 half-circle (~31.4 mm) with dZ=-0.5 at F2400 -> Z component ~38 mm/min <= 2000.
	rHelix, err := Inspect([]byte("G21 G90 G54 G17\nG0 X10 Y0 Z0\nG3 X-10 Y0 Z-0.5 I-10 J0 F2400\n"), s)
	if err != nil {
		t.Fatalf("Inspect helix: %v", err)
	}
	if hasIssue(rHelix, "feed_limit") {
		t.Fatalf("expected shallow helical ramp Z component to pass Z max=2000, got issues=%+v", rHelix.Issues)
	}
}
