package gcode

import (
	"crypto/sha256"
	"fmt"
	"math"
	"strings"
	"testing"
)

func fullInspectSetup() Setup {
	minX, maxX := -300.0, 300.0
	minY, maxY := -300.0, 300.0
	minZ, maxZ := -150.0, 150.0
	maxFeed := 3000.0
	tlo := 0.0
	return Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{0, 0, 50},
		WorkOffsets: map[string][]float64{
			"G54": {0, 0, 0},
			"G55": {10, 20, 0},
		},
		G92: []float64{0, 0, 0},
		TLO: &tlo,
		Limits: map[string]Limit{
			"X": {Minimum: &minX, Maximum: &maxX, MaxFeed: &maxFeed},
			"Y": {Minimum: &minY, Maximum: &maxY, MaxFeed: &maxFeed},
			"Z": {Minimum: &minZ, Maximum: &maxZ, MaxFeed: &maxFeed},
		},
	}
}

func TestBuildRestartProgramStandardAndInspectPasses(t *testing.T) {
	src := strings.Join([]string{
		"G21 G90 G17 G54", // 1
		"T2",              // 2
		"M3 S12000",       // 3
		"G0 X10 Y20 Z5",   // 4
		"G1 Z-1.5 F200",   // 5
		"G1 X50 F600",     // 6
		"Y40",             // 7 (modal continuation of G1 F600)
		"G0 Z10",          // 8
		"M5",              // 9
		"M30",             // 10
	}, "\n")

	plan, err := BuildRestartProgram([]byte(src), 7, 12.0, 150.0)
	if err != nil {
		t.Fatalf("BuildRestartProgram failed: %v", err)
	}

	wantSrcSHA := fmt.Sprintf("%x", sha256.Sum256([]byte(src)))
	if plan.SourceSHA256 != wantSrcSHA {
		t.Fatalf("SourceSHA256 mismatch: got %s want %s", plan.SourceSHA256, wantSrcSHA)
	}
	if plan.TargetLine != 7 || plan.TotalLines != 10 || plan.RemainingLines != 4 {
		t.Fatalf("unexpected line counts: target=%d total=%d remaining=%d", plan.TargetLine, plan.TotalLines, plan.RemainingLines)
	}
	if plan.Modal.Units != "mm" || plan.Modal.DistanceMode != "G90" || plan.Modal.Plane != "G17" || plan.Modal.CoordinateSystem != "G54" {
		t.Fatalf("unexpected modal header: %+v", plan.Modal)
	}
	if plan.Modal.Tool != 2 || plan.Modal.SpindleState != "M3" || plan.Modal.SpindleRPM != 12000 || plan.Modal.FeedMMMin != 600 || plan.Modal.Motion != "G1" {
		t.Fatalf("unexpected modal state: %+v", plan.Modal)
	}
	if plan.ResumeXYZ != [3]float64{50, 20, -1.5} {
		t.Fatalf("unexpected ResumeXYZ: %v", plan.ResumeXYZ)
	}

	wantLeadIn := []string{
		"(CNCdeck safe restart from line 7)",
		"G21 G90 G17 G54",
		"G0 Z12",
		"T2",
		"M3 S12000",
		"G4 P2",
		"G0 X50 Y20",
		"G1 Z-1.5 F150",
		"G1 F600",
	}
	if len(plan.LeadInCommands) != len(wantLeadIn) {
		t.Fatalf("lead-in length got %d (%v), want %d (%v)", len(plan.LeadInCommands), plan.LeadInCommands, len(wantLeadIn), wantLeadIn)
	}
	for i := range wantLeadIn {
		if plan.LeadInCommands[i] != wantLeadIn[i] {
			t.Fatalf("lead-in[%d] = %q, want %q", i, plan.LeadInCommands[i], wantLeadIn[i])
		}
	}

	wantProgSHA := fmt.Sprintf("%x", sha256.Sum256([]byte(plan.Program)))
	if plan.ProgramSHA256 != wantProgSHA {
		t.Fatalf("ProgramSHA256 mismatch")
	}

	// Verify the generated restart program passes gcode.Inspect cleanly with zero issues.
	rep, err := Inspect([]byte(plan.Program), fullInspectSetup())
	if err != nil {
		t.Fatalf("Inspect returned error: %v", err)
	}
	if !rep.GeometryComplete || len(rep.Issues) != 0 {
		t.Fatalf("generated restart program failed Inspect: complete=%v issues=%+v\nProgram:\n%s", rep.GeometryComplete, rep.Issues, plan.Program)
	}

	// Confirm the resumed cutting move (original line 7: "Y40") starts at (50, 20, -1.5), ends at (50, 40, -1.5), at F600.
	foundResumed := false
	for _, mv := range rep.Moves {
		if mv.Motion == "G1" && mv.Start[0] != nil && mv.Start[1] != nil && mv.End[1] != nil &&
			*mv.Start[0] == 50 && *mv.Start[1] == 20 && *mv.End[1] == 40 {
			foundResumed = true
			if mv.Feed == nil || *mv.Feed != 600 {
				t.Fatalf("resumed move feed = %v, want 600", mv.Feed)
			}
			if mv.SpindleRPM == nil || *mv.SpindleRPM != 12000 {
				t.Fatalf("resumed move spindle = %v, want 12000", mv.SpindleRPM)
			}
			if mv.Tool == nil || *mv.Tool != 2 {
				t.Fatalf("resumed move tool = %v, want 2", mv.Tool)
			}
		}
	}
	if !foundResumed {
		t.Fatalf("did not find resumed move (50,20,-1.5)->(50,40,-1.5) in %+v", rep.Moves)
	}
}

func TestBuildRestartProgramEXTVacuumAndSpindleSeparation(t *testing.T) {
	src := strings.Join([]string{
		"G21 G90 G17 G55",
		"M851 S85",
		"M4 S9000",
		"G0 X5 Y15 Z4",
		"G1 Z-1 F120",
		"G1 X25 F450",
		"M5",
		"M852",
		"M30",
	}, "\n")

	// Restart at line 6 while EXT (S85) and CCW spindle (M4 S9000) are both active.
	plan, err := BuildRestartProgram([]byte(src), 6, 15, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Modal.EXTOn || plan.Modal.EXTPower != 85 {
		t.Fatalf("expected EXTOn=true EXTPower=85, got %+v", plan.Modal)
	}
	if plan.Modal.SpindleState != "M4" || plan.Modal.SpindleRPM != 9000 {
		t.Fatalf("M851 S85 corrupted spindle state: %+v", plan.Modal)
	}
	if !strings.Contains(plan.Program, "M851 S85\nM4 S9000\nG4 P2") {
		t.Fatalf("expected EXT before spindle+dwell in lead-in:\n%s", plan.Program)
	}

	// Restart at line 9 after M5 and M852 turned both off.
	planOff, err := BuildRestartProgram([]byte(src), 9, 15, 100)
	if err != nil {
		t.Fatal(err)
	}
	if planOff.Modal.EXTOn || planOff.Modal.SpindleState != "M5" {
		t.Fatalf("expected EXT off and spindle M5 at line 9, got %+v", planOff.Modal)
	}
	for _, cmd := range planOff.LeadInCommands {
		if strings.HasPrefix(cmd, "M851") || strings.HasPrefix(cmd, "M3") || strings.HasPrefix(cmd, "M4") || strings.HasPrefix(cmd, "G4") {
			t.Fatalf("unexpected spindle/EXT command %q when inactive", cmd)
		}
	}
}

func TestBuildRestartProgramExplicitTargetZ(t *testing.T) {
	// Z is unknown before line 4, but line 4 specifies explicit absolute Z-2.
	src := strings.Join([]string{
		"G21 G90 G17 G54",
		"M3 S10000",
		"G0 X12 Y34",
		"G1 Z-2 F180",
		"G1 X40 F500",
		"M5",
		"M30",
	}, "\n")

	plan, err := BuildRestartProgram([]byte(src), 4, 10, 120)
	if err != nil {
		t.Fatalf("expected explicit target-line Z to be accepted, got err: %v", err)
	}
	if plan.ResumeXYZ != [3]float64{12, 34, -2} {
		t.Fatalf("unexpected ResumeXYZ: %v", plan.ResumeXYZ)
	}
	rep, err := Inspect([]byte(plan.Program), fullInspectSetup())
	if err != nil || !rep.GeometryComplete || len(rep.Issues) != 0 {
		t.Fatalf("generated program failed Inspect: err=%v complete=%v issues=%+v", err, rep.GeometryComplete, rep.Issues)
	}

	// Line 4 without Z (only X) must be rejected when prior Z is unknown.
	srcNoZ := strings.Join([]string{
		"G21 G90 G17 G54",
		"G0 X12 Y34",
		"G1 X40 F500",
		"M30",
	}, "\n")
	if _, err := BuildRestartProgram([]byte(srcNoZ), 3, 10, 120); err == nil {
		t.Fatal("expected error when Z is unknown before targetLine and omitted on targetLine")
	}
}

func TestBuildRestartProgramIncrementalAndInchesPassInspect(t *testing.T) {
	// G91 incremental program.
	srcG91 := strings.Join([]string{
		"G21 G90 G17 G54",
		"G0 X10 Y10 Z5",
		"G91",
		"G1 X5 Y5 Z-6 F300",
		"G1 X10 Y0 F300",
		"G90",
		"M30",
	}, "\n")
	plan91, err := BuildRestartProgram([]byte(srcG91), 5, 10, 150)
	if err != nil {
		t.Fatalf("G91 restart failed: %v", err)
	}
	if plan91.ResumeXYZ != [3]float64{15, 15, -1} {
		t.Fatalf("G91 ResumeXYZ got %v, want [15 15 -1]", plan91.ResumeXYZ)
	}
	if plan91.LeadInCommands[len(plan91.LeadInCommands)-1] != "G91" {
		t.Fatalf("expected final lead-in command to restore G91, got %v", plan91.LeadInCommands)
	}
	rep91, err := Inspect([]byte(plan91.Program), fullInspectSetup())
	if err != nil || !rep91.GeometryComplete || len(rep91.Issues) != 0 {
		t.Fatalf("G91 restart program failed Inspect: err=%v complete=%v issues=%+v\n%s", err, rep91.GeometryComplete, rep91.Issues, plan91.Program)
	}

	// G20 inch program.
	srcInch := strings.Join([]string{
		"G20 G90 G17 G54",
		"M3 S12000",
		"G0 X1 Y2 Z0.5",
		"G1 Z-0.1 F10",
		"G1 X3 F20",
		"M5",
		"M30",
	}, "\n")
	planIn, err := BuildRestartProgram([]byte(srcInch), 5, 25.4, 127.0)
	if err != nil {
		t.Fatalf("G20 restart failed: %v", err)
	}
	if planIn.Modal.Units != "inch" {
		t.Fatalf("got units %q, want inch", planIn.Modal.Units)
	}
	if math.Abs(planIn.ResumeXYZ[0]-25.4) > 1e-6 || math.Abs(planIn.ResumeXYZ[1]-50.8) > 1e-6 || math.Abs(planIn.ResumeXYZ[2]-(-2.54)) > 1e-6 {
		t.Fatalf("unexpected inch ResumeXYZ in mm: %v", planIn.ResumeXYZ)
	}
	if math.Abs(planIn.Modal.FeedMMMin-254.0) > 1e-6 {
		t.Fatalf("expected FeedMMMin=254, got %.4f", planIn.Modal.FeedMMMin)
	}
	repIn, err := Inspect([]byte(planIn.Program), fullInspectSetup())
	if err != nil || !repIn.GeometryComplete || len(repIn.Issues) != 0 {
		t.Fatalf("G20 restart program failed Inspect: err=%v complete=%v issues=%+v\n%s", err, repIn.GeometryComplete, repIn.Issues, planIn.Program)
	}
}

func TestBuildRestartProgramArcAndClearanceChecks(t *testing.T) {
	// Program with an arc immediately before targetLine.
	srcArc := strings.Join([]string{
		"G21 G90 G17 G54",
		"M3 S12000",
		"G0 X0 Y0 Z5",
		"G1 Z-1 F200",
		"G2 X10 Y0 I5 J0 F500",
		"G1 X20 Y0",
		"M5",
		"M30",
	}, "\n")
	plan, err := BuildRestartProgram([]byte(srcArc), 6, 10, 150)
	if err != nil {
		t.Fatalf("arc restart failed: %v", err)
	}
	rep, err := Inspect([]byte(plan.Program), fullInspectSetup())
	if err != nil || !rep.GeometryComplete || len(rep.Issues) != 0 {
		t.Fatalf("arc restart program failed Inspect: err=%v complete=%v issues=%+v\n%s", err, rep.GeometryComplete, rep.Issues, plan.Program)
	}

	// Clearance Z lower than resume Z must be raised to resume Z instead of plunging on G0.
	planRaised, err := BuildRestartProgram([]byte(srcArc), 4, 2.0, 150)
	if err != nil {
		t.Fatalf("expected clearance raise, got err: %v", err)
	}
	if planRaised.ClearanceZMM != 5.0 {
		t.Fatalf("expected ClearanceZMM raised to 5.0, got %.3f", planRaised.ClearanceZMM)
	}
	if len(planRaised.Warnings) == 0 {
		t.Fatal("expected warning when requested clearanceZMM < resumeZ")
	}
}

func TestBuildRestartProgramRejections(t *testing.T) {
	src := strings.Join([]string{
		"G21 G90 G17 G54",
		"G0 X10 Y20 Z5",
		"G1 X30 F400",
		"M30",
		"(trailing comment)",
	}, "\n")

	cases := []struct {
		name   string
		data   []byte
		line   int
		clearZ float64
		plunge float64
	}{
		{"empty data", nil, 1, 10, 100},
		{"target line 0", []byte(src), 0, 10, 100},
		{"target line beyond end", []byte(src), 6, 10, 100},
		{"target line 1 unknown XY", []byte(src), 1, 10, 100},
		{"target line past M30", []byte(src), 5, 10, 100},
		{"non-positive plunge feed", []byte(src), 3, 10, 0},
		{"NaN clearance", []byte(src), 3, math.NaN(), 100},
		{"unknown Y before target", []byte("G21 G90 G54\nG0 X10 Z5\nG1 X20 F200\nM30"), 3, 10, 100},
		{"M6 clears position", []byte("G21 G90 G54\nG0 X10 Y10 Z5\nT2 M6\nG1 X20 F200\nM30"), 4, 10, 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildRestartProgram(tc.data, tc.line, tc.clearZ, tc.plunge); err == nil {
				t.Fatalf("case %q: expected error, got nil", tc.name)
			}
		})
	}
}

func TestBuildRestartProgramOpBoundariesAfterM6AndG53(t *testing.T) {
	// Multi-op program with M6 tool change and G53 park between operations.
	src := strings.Join([]string{
		"G21 G90 G17 G54", // 1
		"T11",             // 2
		"M3 S12000",       // 3
		"G0 Z15",          // 4
		"G0 X10 Y10",      // 5
		"G1 Z-2 F150",     // 6
		"G1 X30 Y10 F400", // 7
		"G0 Z15",          // 8
		"M5",              // 9
		"G53 G0 Z-2",      // 10
		"M6 T1",           // 11
		"(Op 2: Contour)", // 12
		"M3 S12000",       // 13
		"G0 Z15",          // 14
		"G0 X20 Y30",      // 15
		"G1 Z-2 F150",     // 16
		"G1 X40 Y30 F400", // 17
		"G0 Z15",          // 18
		"M5",              // 19
		"M30",             // 20
	}, "\n")

	for _, tc := range []struct {
		name      string
		line      int
		wantTool1 bool
		wantM3    bool
	}{
		{"comment right after M6 T1", 12, true, false},
		{"M3 right after M6 T1", 13, true, false},
		{"G0 Z15 retract right after M6 T1 + M3", 14, true, true},
		{"explicit absolute XY right after M6 T1", 15, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := BuildRestartProgram([]byte(src), tc.line, 12.0, 150.0)
			if err != nil {
				t.Fatalf("BuildRestartProgram(line %d) failed: %v", tc.line, err)
			}
			for _, cmd := range plan.LeadInCommands {
				if strings.HasPrefix(cmd, "G0 X") || strings.HasPrefix(cmd, "G1 Z") {
					t.Fatalf("unexpected XY/plunge lead-in %q at op boundary line %d:\n%v", cmd, tc.line, plan.LeadInCommands)
				}
			}
			hasTool1 := false
			hasM3 := false
			for _, cmd := range plan.LeadInCommands {
				if cmd == "T1" {
					hasTool1 = true
				}
				if strings.HasPrefix(cmd, "M3") {
					hasM3 = true
				}
			}
			if hasTool1 != tc.wantTool1 {
				t.Fatalf("lead-in T1=%v, want %v; lead-in=%v", hasTool1, tc.wantTool1, plan.LeadInCommands)
			}
			if hasM3 != tc.wantM3 {
				t.Fatalf("lead-in M3=%v, want %v; lead-in=%v", hasM3, tc.wantM3, plan.LeadInCommands)
			}
			rep, err := Inspect([]byte(plan.Program), fullInspectSetup())
			if err != nil {
				t.Fatalf("Inspect failed: %v", err)
			}
			if !rep.GeometryComplete || len(rep.Issues) != 0 {
				t.Fatalf("restart program failed Inspect: complete=%v issues=%+v\nProgram:\n%s", rep.GeometryComplete, rep.Issues, plan.Program)
			}
		})
	}

	// Restart at comment line right after G53 park (before M6 T1).
	srcG53 := strings.Join([]string{
		"G21 G90 G17 G54",
		"T11",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 Z-2 F150",
		"M5",
		"G53 G0 X-5 Y-5",
		"G53 G0 Z-2",
		"(Post-park Op 2)", // line 10
		"M6 T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X20 Y30",
		"G1 Z-2 F150",
		"G0 Z15",
		"M5",
		"M30",
	}, "\n")
	planPark, err := BuildRestartProgram([]byte(srcG53), 10, 12.0, 150.0)
	if err != nil {
		t.Fatalf("BuildRestartProgram after G53 park failed: %v", err)
	}
	for _, cmd := range planPark.LeadInCommands {
		if strings.HasPrefix(cmd, "G0 X") || strings.HasPrefix(cmd, "G1 Z") || cmd == "T11" || strings.HasPrefix(cmd, "M3") {
			t.Fatalf("unexpected lead-in command %q before M6 T1 after G53 park: %v", cmd, planPark.LeadInCommands)
		}
	}
	sMulti := fullInspectSetup()
	sMulti.AllowMultiTool = true
	repPark, err := Inspect([]byte(planPark.Program), sMulti)
	if err != nil || !repPark.GeometryComplete {
		t.Fatalf("post-G53 restart program failed Inspect: err=%v complete=%v issues=%+v\n%s", err, repPark.GeometryComplete, repPark.Issues, planPark.Program)
	}
}

func TestBuildRestartProgramAtM6DoesNotPlungePreviousTool(t *testing.T) {
	// Even if previous tool T1 last cut at Z=-2 (below clearance), restarting at M6 T2
	// or M5 before M6 T2 must emit ONLY safe Z retract + modal header without plunging T1.
	src := strings.Join([]string{
		"G21 G90 G17 G54", // 1
		"T1",              // 2
		"M3 S12000",       // 3
		"G0 Z15",          // 4
		"G0 X10 Y10",      // 5
		"G1 Z-2 F150",     // 6
		"G1 X30 Y10 F400", // 7
		"M5",              // 8
		"(Op 2: Tool 2)",  // 9
		"M6 T2",           // 10
		"M3 S18000",       // 11
		"G0 Z15",          // 12
		"G0 X50 Y40",      // 13
		"G1 Z-4 F200",     // 14
		"G0 Z15",          // 15
		"M5",              // 16
		"M30",             // 17
	}, "\n")

	sMulti := fullInspectSetup()
	sMulti.AllowMultiTool = true

	for _, line := range []int{8, 9, 10} {
		plan, err := BuildRestartProgram([]byte(src), line, 12.0, 150.0)
		if err != nil {
			t.Fatalf("BuildRestartProgram(line %d) failed: %v", line, err)
		}
		wantLeadIn := []string{
			fmt.Sprintf("(CNCdeck safe restart from line %d)", line),
			"G21 G90 G17 G54",
			"G0 Z12",
		}
		if len(plan.LeadInCommands) != len(wantLeadIn) {
			t.Fatalf("line %d lead-in = %v, want %v", line, plan.LeadInCommands, wantLeadIn)
		}
		for i := range wantLeadIn {
			if plan.LeadInCommands[i] != wantLeadIn[i] {
				t.Fatalf("line %d lead-in[%d] = %q, want %q", line, i, plan.LeadInCommands[i], wantLeadIn[i])
			}
		}
		rep, err := Inspect([]byte(plan.Program), sMulti)
		if err != nil || !rep.GeometryComplete {
			t.Fatalf("line %d restart failed Inspect: err=%v complete=%v issues=%+v\n%s", line, err, rep.GeometryComplete, rep.Issues, plan.Program)
		}
	}
}

func TestBuildRestartProgramSpindleM5AndRetractNeverPlunge(t *testing.T) {
	// Spindle stopped (M5) while tool is at Z=-2 (below clearance Z=12).
	srcStopped := strings.Join([]string{
		"G21 G90 G17 G54", // 1
		"T1",              // 2
		"M3 S12000",       // 3
		"G0 Z15",          // 4
		"G0 X10 Y10",      // 5
		"G1 Z-2 F150",     // 6
		"G1 X30 Y10 F400", // 7
		"M5",              // 8
		"G0 Z15",          // 9
		"M30",             // 10
	}, "\n")

	for _, line := range []int{9, 10} {
		plan, err := BuildRestartProgram([]byte(srcStopped), line, 12.0, 150.0)
		if err != nil {
			t.Fatalf("BuildRestartProgram(line %d) failed: %v", line, err)
		}
		for _, cmd := range plan.LeadInCommands {
			if strings.HasPrefix(cmd, "G0 X") || strings.HasPrefix(cmd, "G1 Z") || strings.HasPrefix(cmd, "M3") || strings.HasPrefix(cmd, "G4") {
				t.Fatalf("line %d emitted hazardous lead-in %q while spindle is M5: %v", line, cmd, plan.LeadInCommands)
			}
		}
		rep, err := Inspect([]byte(plan.Program), fullInspectSetup())
		if err != nil || !rep.GeometryComplete || len(rep.Issues) != 0 {
			t.Fatalf("line %d restart failed Inspect: err=%v complete=%v issues=%+v\n%s", line, err, rep.GeometryComplete, rep.Issues, plan.Program)
		}
	}

	// Even if a cutting line appears after M5 while Z=-2 < clearanceZ=12,
	// restart must NOT emit a G1 Z-2 plunge with a stopped spindle.
	srcCutAfterM5 := strings.Join([]string{
		"G21 G90 G17 G54",
		"T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 Z-2 F150",
		"M5",
		"G1 X30 Y10 F400", // line 8 with stopped spindle and resumeZ=-2 < clearanceZ=12
		"G0 Z15",
		"M30",
	}, "\n")
	planM5Cut, err := BuildRestartProgram([]byte(srcCutAfterM5), 8, 12.0, 150.0)
	if err != nil {
		t.Fatalf("BuildRestartProgram(line 8) failed: %v", err)
	}
	for _, cmd := range planM5Cut.LeadInCommands {
		if strings.HasPrefix(cmd, "G0 X") || strings.HasPrefix(cmd, "G1 Z") {
			t.Fatalf("plunge/XY lead-in %q emitted while spindle is M5: %v", cmd, planM5Cut.LeadInCommands)
		}
	}

	// Restart at an above-clearance retract move (G0 Z15 >= clearanceZ=12) while spindle is M3
	// must NOT plunge down to Z=-2 only to immediately retract to Z=15.
	srcRetract := strings.Join([]string{
		"G21 G90 G17 G54",
		"T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 Z-2 F150",
		"G1 X30 Y10 F400",
		"G0 Z15", // line 8: retract >= clearanceZ=12 before second pocket
		"G0 X50 Y50",
		"G1 Z-2 F150",
		"G1 X70 Y50 F400",
		"G0 Z15",
		"M5",
		"M30",
	}, "\n")
	planRetract, err := BuildRestartProgram([]byte(srcRetract), 8, 12.0, 150.0)
	if err != nil {
		t.Fatalf("BuildRestartProgram(retract line 8) failed: %v", err)
	}
	for _, cmd := range planRetract.LeadInCommands {
		if strings.HasPrefix(cmd, "G0 X") || strings.HasPrefix(cmd, "G1 Z") {
			t.Fatalf("retract line 8 unexpectedly plunged: %q in %v", cmd, planRetract.LeadInCommands)
		}
	}
	// Because pocket 2 follows without another M3, spindle M3 must still be restored.
	if !strings.Contains(planRetract.Program, "M3 S12000\nG4 P2") {
		t.Fatalf("expected spindle M3 S12000 + G4 P2 restored for continuing pocket:\n%s", planRetract.Program)
	}
	repRet, err := Inspect([]byte(planRetract.Program), fullInspectSetup())
	if err != nil || !repRet.GeometryComplete || len(repRet.Issues) != 0 {
		t.Fatalf("retract restart failed Inspect: err=%v complete=%v issues=%+v\n%s", err, repRet.GeometryComplete, repRet.Issues, planRetract.Program)
	}
}

func TestBuildRestartProgramModalArcInjectionPassesInspect(t *testing.T) {
	cases := []struct {
		name        string
		src         []string
		targetLine  int
		wantContain string
	}{
		{
			name: "modal G2 arc directly on target line",
			src: []string{
				"G21 G90 G17 G54",
				"T1",
				"M3 S12000",
				"G0 X0 Y0 Z5",
				"G1 Z-1 F150",
				"G2 X10 Y0 I5 J0 F500",
				"X20 Y0 I5 J0", // line 7: relies on modal G2
				"X30 Y0 I5 J0", // line 8: also relies on modal G2
				"G0 Z10",
				"M5",
				"M30",
			},
			targetLine:  7,
			wantContain: "\nG2 X20 Y0 I5 J0\nX30 Y0 I5 J0\n",
		},
		{
			name: "modal G3 arc after comment and N line number",
			src: []string{
				"G21 G90 G17 G54",
				"T1",
				"M3 S12000",
				"G0 X0 Y0 Z5",
				"G1 Z-1 F150",
				"G3 X10 Y0 I5 J0 F500",
				"(second CCW arc)", // line 7: comment before modal G3 line
				"N100 X20 Y0 I5 J0",
				"G0 Z10",
				"M5",
				"M30",
			},
			targetLine:  7,
			wantContain: "\n(second CCW arc)\nN100 G3 X20 Y0 I5 J0\n",
		},
		{
			name: "modal G3 full-circle I/J only",
			src: []string{
				"G21 G90 G17 G54",
				"T1",
				"M3 S12000",
				"G0 X10 Y0 Z5",
				"G1 Z-1 F150",
				"G3 I-10 J0 F400",
				"I-10 J0", // line 7: full-circle modal G3
				"G0 Z10",
				"M5",
				"M30",
			},
			targetLine:  7,
			wantContain: "\nG3 I-10 J0\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := BuildRestartProgram([]byte(strings.Join(tc.src, "\n")), tc.targetLine, 10.0, 150.0)
			if err != nil {
				t.Fatalf("BuildRestartProgram failed: %v", err)
			}
			if !strings.Contains(plan.Program, tc.wantContain) {
				t.Fatalf("expected program to contain %q, got:\n%s", tc.wantContain, plan.Program)
			}
			rep, err := Inspect([]byte(plan.Program), fullInspectSetup())
			if err != nil {
				t.Fatalf("Inspect returned error: %v", err)
			}
			if !rep.GeometryComplete || len(rep.Issues) != 0 {
				t.Fatalf("modal arc restart failed Inspect: complete=%v issues=%+v\nProgram:\n%s", rep.GeometryComplete, rep.Issues, plan.Program)
			}
		})
	}
}
