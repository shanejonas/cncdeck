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
