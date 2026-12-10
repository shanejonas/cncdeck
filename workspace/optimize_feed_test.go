package workspace

import (
	"cncdeck/gcode"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func inspectMovesForTest(t *testing.T, program []byte) gcode.Report {
	t.Helper()
	zero := 0.0
	rep, err := gcode.Inspect(program, gcode.Setup{
		IncludeMoves:   true,
		AllowMultiTool: true,
		TLO:            &zero,
		G92:            []float64{0, 0, 0},
		WorkOffsets:    map[string][]float64{"G54": {0, 0, 0}},
	})
	if err != nil {
		t.Fatalf("gcode.Inspect failed: %v", err)
	}
	return rep
}

func assertIdenticalGeometry(t *testing.T, before, after gcode.Report) {
	t.Helper()
	if len(before.Moves) != len(after.Moves) {
		t.Fatalf("move count changed: before=%d after=%d", len(before.Moves), len(after.Moves))
	}
	for i := range before.Moves {
		bm, am := before.Moves[i], after.Moves[i]
		if bm.Line != am.Line || bm.Motion != am.Motion || bm.CoordinateSystem != am.CoordinateSystem || bm.MachineCoordinates != am.MachineCoordinates {
			t.Fatalf("move %d metadata mismatch: before=%+v after=%+v", i, bm, am)
		}
		for axis := 0; axis < 3; axis++ {
			if (bm.Start[axis] == nil) != (am.Start[axis] == nil) {
				t.Fatalf("move %d Start[%d] nil mismatch", i, axis)
			}
			if bm.Start[axis] != nil && math.Abs(*bm.Start[axis]-*am.Start[axis]) > 1e-9 {
				t.Fatalf("move %d Start[%d] changed: %.6f -> %.6f", i, axis, *bm.Start[axis], *am.Start[axis])
			}
			if (bm.End[axis] == nil) != (am.End[axis] == nil) {
				t.Fatalf("move %d End[%d] nil mismatch", i, axis)
			}
			if bm.End[axis] != nil && math.Abs(*bm.End[axis]-*am.End[axis]) > 1e-9 {
				t.Fatalf("move %d End[%d] changed: %.6f -> %.6f", i, axis, *bm.End[axis], *am.End[axis])
			}
		}
		if (bm.Arc == nil) != (am.Arc == nil) {
			t.Fatalf("move %d Arc presence changed", i)
		}
		if bm.Arc != nil {
			if math.Abs(bm.Arc.Center[0]-am.Arc.Center[0]) > 1e-9 ||
				math.Abs(bm.Arc.Center[1]-am.Arc.Center[1]) > 1e-9 ||
				math.Abs(bm.Arc.Radius-am.Arc.Radius) > 1e-9 ||
				bm.Arc.Clockwise != am.Arc.Clockwise ||
				math.Abs(bm.Arc.StartAngle-am.Arc.StartAngle) > 1e-9 ||
				math.Abs(bm.Arc.Sweep-am.Arc.Sweep) > 1e-9 {
				t.Fatalf("move %d Arc changed: before=%+v after=%+v", i, *bm.Arc, *am.Arc)
			}
		}
		if (bm.SpindleRPM == nil) != (am.SpindleRPM == nil) || (bm.SpindleRPM != nil && math.Abs(*bm.SpindleRPM-*am.SpindleRPM) > 1e-9) {
			t.Fatalf("move %d SpindleRPM changed", i)
		}
		if (bm.Tool == nil) != (am.Tool == nil) || (bm.Tool != nil && *bm.Tool != *am.Tool) {
			t.Fatalf("move %d Tool changed", i)
		}
	}
}

func TestOptimizeFeedAggressiveSlotCornerAndLightPass(t *testing.T) {
	setup := testSimSetup(80, 80, 20)
	tool := CutTool{
		Number:        1,
		Kind:          "endmill",
		DiameterMM:    3.175,
		FluteLengthMM: 12.0,
		StickoutMM:    24.0,
		Flutes:        2,
		ToolMaterial:  "carbide",
	}

	// Program in aluminum_6061:
	// - Aggressive 1.5 mm deep full slot at F900 (exceeds 28 N force and 0.025 mm deflection limits)
	// - Arc corner entry at F900
	// - Very light 0.5 mm stepover finish pass at shallow 0.4 mm depth and conservative F250 (eligible for acceleration)
	prog := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-20 Y0 Z5
G1 Z-1.5 F100
G1 X15 Y0 F900 ; aggressive full slot
G2 X18 Y-3 I0 J-3 F900 (corner arc)
G1 X18 Y-15 F900
G0 Z5
G0 X-15 Y0.5 Z5
G1 Z-0.4 F100
G1 X10 Y0.5 F250 ; light stepover finish pass
G0 Z5
M5
M30
`)

	res, err := OptimizeGCodeFeeds(
		setup,
		prog,
		CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "aluminum_6061",
			DefaultTool:  tool,
			MaxSnapshots: 4,
		},
		FeedOptimizeOptions{
			Material: "aluminum_6061",
		},
	)
	if err != nil {
		t.Fatalf("OptimizeGCodeFeeds failed: %v", err)
	}

	if res.OriginalSHA256 == "" || res.OptimizedSHA256 == "" || res.OriginalSHA256 == res.OptimizedSHA256 {
		t.Fatalf("expected distinct non-empty SHA256 hashes: orig=%q opt=%q", res.OriginalSHA256, res.OptimizedSHA256)
	}
	if res.ModifiedLines == 0 || res.SlowedLines == 0 {
		t.Fatalf("expected slowed lines on aggressive slot/corner, got modified=%d slowed=%d accel=%d",
			res.ModifiedLines, res.SlowedLines, res.AcceleratedLines)
	}
	if res.AcceleratedLines == 0 {
		t.Errorf("expected light finish pass to be accelerated; changes=%+v", res.Changes)
	}
	if res.ModifiedLines != res.SlowedLines+res.AcceleratedLines {
		t.Errorf("ModifiedLines (%d) != SlowedLines (%d) + AcceleratedLines (%d)",
			res.ModifiedLines, res.SlowedLines, res.AcceleratedLines)
	}

	// Measurable reduction in peak cutting force, deflection, and power.
	if res.OptimizedPeakForceN >= res.OriginalPeakForceN*0.85 {
		t.Errorf("expected measurable peak force reduction: orig=%.2f N opt=%.2f N",
			res.OriginalPeakForceN, res.OptimizedPeakForceN)
	}
	if res.OptimizedPeakDeflectionMM >= res.OriginalPeakDeflectionMM*0.85 {
		t.Errorf("expected measurable peak deflection reduction: orig=%.5f mm opt=%.5f mm",
			res.OriginalPeakDeflectionMM, res.OptimizedPeakDeflectionMM)
	}
	if res.OptimizedPeakPowerW >= res.OriginalPeakPowerW*0.85 {
		t.Errorf("expected measurable peak power reduction: orig=%.2f W opt=%.2f W",
			res.OriginalPeakPowerW, res.OptimizedPeakPowerW)
	}

	// BeforeSim must omit snapshots to keep payload compact while AfterSim keeps requested snapshots.
	if len(res.BeforeSim.Snapshots) != 0 {
		t.Errorf("expected BeforeSim.Snapshots to be empty, got %d", len(res.BeforeSim.Snapshots))
	}
	if len(res.AfterSim.Snapshots) == 0 {
		t.Errorf("expected AfterSim.Snapshots to be populated when MaxSnapshots=4")
	}

	// Verify 100% identical XYZ/IJK geometry via gcode.Inspect.
	beforeReport := inspectMovesForTest(t, prog)
	afterReport := inspectMovesForTest(t, []byte(res.OptimizedProgram))
	assertIdenticalGeometry(t, beforeReport, afterReport)

	// Verify comments were preserved.
	if !strings.Contains(res.OptimizedProgram, "; aggressive full slot") {
		t.Errorf("inline semicolon comment was lost:\n%s", res.OptimizedProgram)
	}
	if !strings.Contains(res.OptimizedProgram, "(corner arc)") {
		t.Errorf("inline parenthetical comment was lost:\n%s", res.OptimizedProgram)
	}

	// Verify JSON serialization succeeds without NaN/Inf.
	if _, err := json.Marshal(res); err != nil {
		t.Fatalf("json.Marshal(FeedOptimizeResult) failed: %v", err)
	}
}

func TestOptimizeFeedModalFeedPreservation(t *testing.T) {
	setup := testSimSetup(60, 60, 20)
	tool := CutTool{
		Number:       1,
		Kind:         "endmill",
		DiameterMM:   3.175,
		StickoutMM:   25.0,
		Flutes:       2,
		ToolMaterial: "carbide",
	}

	// Use CRLF endings and modal feeds:
	// - Line 6: heavy slot with explicit F900 (will be slowed)
	// - Line 7: modal G1 back across the ALREADY-CUT slot (removes 0 material -> unmodified, must restore F900!)
	// - Line 8: G0 rapid (must NOT get an F word inserted)
	// - Line 9: modal G1 air move (must keep F900 modally without redundant drift)
	// - Line 10: heavy slot inheriting modal F900 (no explicit F on line -> must insert optimized F!)
	// - Line 11: unmodified G1 plunge in air inheriting modal F900 -> must restore F900!
	prog := strings.Join([]string{
		"G21 G90 G17 G54",
		"T1 M6",
		"S12000 M3",
		"G0 X-15 Y0 Z5",
		"G1 Z-1.5 F100",
		"G1 X15 Y0 F900 ; slot 1",
		"G1 X-15 Y0 ; return in already-cleared slot",
		"G0 Z5",
		"G0 X-15 Y10",
		"G1 Z-1.5 F100",
		"G1 X15 Y10 F900",
		"G0 Z5",
		"G1 X0 Y0 ; air feed move after rapid without F",
		"M5",
		"M30",
		"",
	}, "\r\n")

	res, err := OptimizeGCodeFeeds(
		setup,
		[]byte(prog),
		CutSimOptions{
			ResolutionMM: 0.25,
			Material:     "aluminum_6061",
			DefaultTool:  tool,
		},
		FeedOptimizeOptions{
			Material:     "aluminum_6061",
			MaxFeedScale: 1.0, // disable acceleration to test pure slowing + modal restore
		},
	)
	if err != nil {
		t.Fatalf("OptimizeGCodeFeeds failed: %v", err)
	}

	beforeReport := inspectMovesForTest(t, []byte(prog))
	afterReport := inspectMovesForTest(t, []byte(res.OptimizedProgram))
	assertIdenticalGeometry(t, beforeReport, afterReport)

	// Verify CRLF preserved.
	if !strings.Contains(res.OptimizedProgram, "\r\n") {
		t.Errorf("expected CRLF line endings to be preserved")
	}

	// Verify G0 lines never had F inserted.
	for i, line := range strings.Split(res.OptimizedProgram, "\r\n") {
		if strings.HasPrefix(line, "G0 ") && strings.Contains(line, "F") {
			t.Errorf("line %d (G0) unexpectedly gained an F word: %q", i+1, line)
		}
	}

	// Map effective feeds from gcode.Inspect by line number.
	afterFeedByLine := map[int]float64{}
	for _, m := range afterReport.Moves {
		if m.Feed != nil {
			afterFeedByLine[m.Line] = *m.Feed
		}
	}

	// Line 6 (heavy slot 1) must be slowed below 900.
	if f := afterFeedByLine[6]; f >= 900.0 || f <= 0 {
		t.Errorf("line 6 feed = %.1f, want < 900", f)
	}
	// Line 7 (unmodified return move that inherited modal F900) MUST have F900 restored.
	if f := afterFeedByLine[7]; math.Abs(f-900.0) > 1e-6 {
		t.Errorf("line 7 (unmodified modal return) feed = %.1f, want restored 900.0\nProgram:\n%s", f, res.OptimizedProgram)
	}
	// Line 11 (heavy slot 2) must be slowed below 900.
	if f := afterFeedByLine[11]; f >= 900.0 || f <= 0 {
		t.Errorf("line 11 feed = %.1f, want < 900", f)
	}
	// Line 13 (unmodified air G1 after rapid without F) MUST have original modal F900 restored.
	if f := afterFeedByLine[13]; math.Abs(f-900.0) > 1e-6 {
		t.Errorf("line 13 (unmodified G1 after G0) feed = %.1f, want restored 900.0\nProgram:\n%s", f, res.OptimizedProgram)
	}
}

func TestOptimizeFeedValidationAndNoOp(t *testing.T) {
	setup := testSimSetup(60, 60, 20)
	mildProg := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-10 Y0 Z5
G1 Z-0.3 F80
G1 X10 Y0 F200
G0 Z5
M5
M30
`)

	// Gentle cut in delrin with MaxFeedScale=1.0 and high CornerEngagementDeg should be a clean no-op.
	res, err := OptimizeGCodeFeeds(
		setup,
		mildProg,
		CutSimOptions{
			ResolutionMM: 0.5,
			Material:     "delrin",
			DefaultTool:  CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, StickoutMM: 15.0, Flutes: 2},
		},
		FeedOptimizeOptions{
			Material:            "delrin",
			CornerEngagementDeg: 180.0,
			MaxFeedScale:        1.0,
		},
	)
	if err != nil {
		t.Fatalf("OptimizeGCodeFeeds(no-op) failed: %v", err)
	}
	if res.ModifiedLines != 0 || res.OptimizedProgram != string(mildProg) {
		t.Errorf("expected no-op on mild program, got modified=%d changes=%+v", res.ModifiedLines, res.Changes)
	}

	// Validation checks.
	badOpts := []FeedOptimizeOptions{
		{Material: "unobtanium"},
		{MinFeedScale: 0.05},
		{MinFeedScale: 1.2},
		{MaxFeedScale: 0.9},
		{MaxFeedScale: 3.0},
		{MinFeedMMMin: 500, MaxFeedMMMin: 100},
		{MaxForceN: -5},
		{MaxDeflectionMM: -0.01},
		{MaxPowerW: -10},
		{CornerEngagementDeg: 200},
	}
	for i, opt := range badOpts {
		if _, err := OptimizeGCodeFeeds(setup, mildProg, CutSimOptions{}, opt); err == nil {
			t.Errorf("badOpts[%d] (%+v): expected validation error, got nil", i, opt)
		}
	}
}

func TestResolveMaterialAliases(t *testing.T) {
	cases := map[string]string{
		"6061-T6":        "aluminum_6061",
		"aluminium_6061": "aluminum_6061",
		"Aluminum 6061":  "aluminum_6061",
		"7075-T6":        "aluminum_7075",
		"POM":            "delrin",
		"plastics_pom":   "delrin",
		"PCB":            "fr4",
		"FR-4":           "fr4",
		"softwood":       "hardwood",
	}
	for input, want := range cases {
		got, err := resolveMaterial(input)
		if err != nil {
			t.Errorf("resolveMaterial(%q) returned error: %v", input, err)
			continue
		}
		if got.Name != want {
			t.Errorf("resolveMaterial(%q).Name = %q, want %q", input, got.Name, want)
		}
	}
}

func TestOptimizeGCodeFeedsBeyondMaxMoveStats(t *testing.T) {
	setup := testSimSetup(60, 60, 20)
	var b strings.Builder
	b.WriteString("G21 G90 G17 G54\nT11 M6\nS12000 M3\nG0 X-20 Y-20 Z5\n")
	// Emit > maxMoveCutStats air moves before a heavy full-slot cut so we verify
	// OptiPath analyzes moves beyond line 5,000 rather than silently skipping them.
	for i := 0; i < maxMoveCutStats+150; i++ {
		if i%2 == 0 {
			b.WriteString("G1 X-19 Y-20 Z5 F600\n")
		} else {
			b.WriteString("G1 X-20 Y-20 Z5 F600\n")
		}
	}
	b.WriteString("G0 X-20 Y0 Z2\n")
	b.WriteString("G1 Z-1.5 F120\n")
	b.WriteString("G1 X20 Y0 F700\n")
	b.WriteString("G0 Z5\nM5\nM30\n")

	tool := CutTool{
		Number:        11,
		Kind:          "endmill",
		DiameterMM:    6.35,
		FluteLengthMM: 19.05,
		StickoutMM:    29.8,
		Flutes:        1,
		ToolMaterial:  "carbide",
	}
	res, err := OptimizeGCodeFeeds(
		setup,
		[]byte(b.String()),
		CutSimOptions{
			ResolutionMM: 0.75,
			Material:     "6061-T6",
			DefaultTool:  tool,
		},
		FeedOptimizeOptions{
			Material: "aluminium_6061",
		},
	)
	if err != nil {
		t.Fatalf("OptimizeGCodeFeeds(>maxMoveCutStats) failed: %v", err)
	}
	if res.OriginalPeakPowerW <= 200.0 {
		t.Fatalf("expected heavy late slot > 200 W before optimization, got %.1f W", res.OriginalPeakPowerW)
	}
	if res.OptimizedPeakPowerW >= res.OriginalPeakPowerW*0.75 {
		t.Fatalf("late slot beyond move %d was not optimized: peak power %.1f W -> %.1f W (modified=%d)",
			maxMoveCutStats, res.OriginalPeakPowerW, res.OptimizedPeakPowerW, res.ModifiedLines)
	}
	if len(res.BeforeSim.MoveStats) > maxMoveCutStats {
		t.Errorf("returned BeforeSim.MoveStats len=%d exceeds JSON cap %d", len(res.BeforeSim.MoveStats), maxMoveCutStats)
	}
	_ = fmt.Sprint(res.ModifiedLines)
}

func TestOptimizeGCodeFeedsClampsExcessivePlunge(t *testing.T) {
	setup := testSimSetup(60, 60, 20)
	prog := []byte(`G21 G90 G17 G54
T11 M6
S12000 M3
G0 X0 Y0 Z2
G1 Z-1.0 F240
G1 X15 Y0 F400
G0 Z5
M5
M30
`)
	tool := CutTool{
		Number:        11,
		Kind:          "endmill",
		DiameterMM:    6.35,
		FluteLengthMM: 19.05,
		StickoutMM:    29.8,
		Flutes:        1,
		ToolMaterial:  "carbide",
	}
	res, err := OptimizeGCodeFeeds(
		setup,
		prog,
		CutSimOptions{
			ResolutionMM: 0.5,
			Material:     "6061-T6",
			DefaultTool:  tool,
		},
		FeedOptimizeOptions{
			Material:     "6061-T6",
			MaxFeedScale: 1.0,
		},
	)
	if err != nil {
		t.Fatalf("OptimizeGCodeFeeds(plunge) failed: %v", err)
	}
	beforePlungeWarns := 0
	for _, w := range res.BeforeSim.Warnings {
		if w.Code == "excessive_plunge_rate" {
			beforePlungeWarns++
		}
	}
	if beforePlungeWarns == 0 {
		t.Fatalf("expected excessive_plunge_rate warning before optimization, got %+v", res.BeforeSim.Warnings)
	}
	for _, w := range res.AfterSim.Warnings {
		if w.Code == "excessive_plunge_rate" {
			t.Errorf("unexpected excessive_plunge_rate warning after optimization: %+v", w)
		}
	}
}
