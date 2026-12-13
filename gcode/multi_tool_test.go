package gcode

import (
	"reflect"
	"strings"
	"testing"
)

func TestPrepareMultiToolProgram(t *testing.T) {
	multi := strings.Join([]string{
		"G21 G90 G54",
		"M6 T1 (6mm roughing)",
		"M3 S12000",
		"G0 X0 Y0 Z10",
		"G1 X20 Y0 Z-2 F300",
		"M5",
		"N10 T2 M6",
		"M3 S18000",
		"G0 X10 Y10 Z10",
		"G1 X30 Y10 Z-1 F400",
		"M5",
		"M6 T1",
		"M3 S14000",
		"G1 X40 F200",
		"M5",
		"M30",
	}, "\n")

	t.Run("loaded tool matches initial tool rewrites only first M6", func(t *testing.T) {
		out, plan, err := PrepareMultiToolProgram([]byte(multi), 1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if plan.InitialTool != 1 || plan.ToolChanges != 2 || !reflect.DeepEqual(plan.Tools, []int{1, 2, 1}) {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		lines := strings.Split(string(out), "\n")
		if lines[1] != "T1" {
			t.Fatalf("expected first M6 T1 rewritten to T1, got %q", lines[1])
		}
		if lines[6] != "N10 T2 M6" {
			t.Fatalf("expected second tool change intact, got %q", lines[6])
		}
		if lines[11] != "M6 T1" {
			t.Fatalf("expected later return to T1 kept as M6 T1, got %q", lines[11])
		}
	})

	t.Run("loaded tool zero keeps all M6 intact", func(t *testing.T) {
		out, plan, err := PrepareMultiToolProgram([]byte(multi), 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if plan.InitialTool != 1 || plan.ToolChanges != 3 || !reflect.DeepEqual(plan.Tools, []int{1, 2, 1}) {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		if string(out) != multi {
			t.Fatalf("expected program unchanged when loadedTool is 0")
		}
	})

	t.Run("loaded tool differs from initial tool keeps all M6 intact", func(t *testing.T) {
		out, plan, err := PrepareMultiToolProgram([]byte(multi), 2)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if plan.InitialTool != 1 || plan.ToolChanges != 3 {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		if string(out) != multi {
			t.Fatalf("expected program unchanged when loadedTool != InitialTool")
		}
	})

	t.Run("single tool already loaded leaves zero tool changes", func(t *testing.T) {
		prog := "G21 G90 G54\nT3 M6\nM3 S10000\nG0 Z10\nM5\nM30\n%"
		out, plan, err := PrepareMultiToolProgram([]byte(prog), 3)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if plan.InitialTool != 3 || plan.ToolChanges != 0 || !reflect.DeepEqual(plan.Tools, []int{3}) {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		want := "G21 G90 G54\nT3\nM3 S10000\nG0 Z10\nM5\nM30\n%"
		if string(out) != want {
			t.Fatalf("got %q, want %q", string(out), want)
		}
	})

	t.Run("pre-rewritten initial T1 with subsequent M6 T2", func(t *testing.T) {
		prog := "G21 G90 G54\nT1\nM3 S12000\nG1 X10 F100\nM5\nM6 T2\nM3 S15000\nG1 X20 F100\nM5\nM30"
		out, plan, err := PrepareMultiToolProgram([]byte(prog), 2)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if plan.InitialTool != 1 || plan.ToolChanges != 1 || !reflect.DeepEqual(plan.Tools, []int{1, 2}) {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		if string(out) != prog {
			t.Fatalf("second tool M6 T2 must not be rewritten when InitialTool is 1")
		}
	})

	t.Run("no tools and no spindle", func(t *testing.T) {
		prog := "G21 G90 G54\nG0 X10 Y10 Z10\nM30"
		out, plan, err := PrepareMultiToolProgram([]byte(prog), 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if plan.InitialTool != 0 || plan.ToolChanges != 0 || len(plan.Tools) != 0 {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		if string(out) != prog {
			t.Fatalf("unexpected output: %q", string(out))
		}
	})

	t.Run("collapses consecutive same-tool M6 lines", func(t *testing.T) {
		camcraft := strings.Join([]string{
			"G21 G90 G54",
			"M6 T1 (op 1 roughing)",
			"M3 S12000",
			"G0 X0 Y0 Z10",
			"G1 X20 F300",
			"M5",
			"M6 T1 (op 2 same tool)",
			"M3 S14000",
			"G1 X40 F300",
			"M5",
			"M6 T2 (op 3 finishing)",
			"M3 S18000",
			"G1 X60 F400",
			"M5",
			"T2 M6 (op 4 same tool)",
			"M3 S18000",
			"G1 X80 F400",
			"M5",
			"M30",
		}, "\n")

		// With T1 already loaded: both T1 M6 lines and second T2 M6 collapse; only first M6 T2 remains.
		outLoaded, planLoaded, err := PrepareMultiToolProgram([]byte(camcraft), 1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if planLoaded.InitialTool != 1 || planLoaded.ToolChanges != 1 || !reflect.DeepEqual(planLoaded.Tools, []int{1, 2}) {
			t.Fatalf("unexpected plan (loaded=1): %+v", planLoaded)
		}
		lines := strings.Split(string(outLoaded), "\n")
		if lines[1] != "T1" || lines[6] != "T1" || lines[10] != "M6 T2 (op 3 finishing)" || lines[14] != "T2" {
			t.Fatalf("unexpected rewritten lines (loaded=1): [1]=%q [6]=%q [10]=%q [14]=%q", lines[1], lines[6], lines[10], lines[14])
		}

		// With loadedTool=0: first T1 M6 and first T2 M6 remain; redundant second T1 and second T2 collapse.
		outZero, planZero, err := PrepareMultiToolProgram([]byte(camcraft), 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if planZero.InitialTool != 1 || planZero.ToolChanges != 2 || !reflect.DeepEqual(planZero.Tools, []int{1, 2}) {
			t.Fatalf("unexpected plan (loaded=0): %+v", planZero)
		}
		zlines := strings.Split(string(outZero), "\n")
		if zlines[1] != "M6 T1 (op 1 roughing)" || zlines[6] != "T1" || zlines[10] != "M6 T2 (op 3 finishing)" || zlines[14] != "T2" {
			t.Fatalf("unexpected rewritten lines (loaded=0): [1]=%q [6]=%q [10]=%q [14]=%q", zlines[1], zlines[6], zlines[10], zlines[14])
		}
	})

	t.Run("two operations with same single tool already loaded", func(t *testing.T) {
		prog := "G21 G90 G54\nM6 T3\nM3 S12000\nG1 X10 F200\nM5\nM6 T3\nM3 S12000\nG1 X20 F200\nM5\nM30"
		out, plan, err := PrepareMultiToolProgram([]byte(prog), 3)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if plan.InitialTool != 3 || plan.ToolChanges != 0 || !reflect.DeepEqual(plan.Tools, []int{3}) {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		if strings.Contains(string(out), "M6") {
			t.Fatalf("expected all redundant M6 T3 collapsed, got:\n%s", string(out))
		}
	})

	t.Run("standalone T1 only collapses subsequent M6 T1 when T1 is loaded", func(t *testing.T) {
		prog := "G21 G90 G54\nT1\nM3 S12000\nG1 X10 F200\nM5\nM6 T1\nM3 S12000\nG1 X20 F200\nM5\nM30"
		// When T1 is already loaded, the redundant M6 T1 collapses to T1.
		outLoaded, planLoaded, err := PrepareMultiToolProgram([]byte(prog), 1)
		if err != nil {
			t.Fatalf("unexpected error (loaded=1): %v", err)
		}
		if planLoaded.InitialTool != 1 || planLoaded.ToolChanges != 0 || !reflect.DeepEqual(planLoaded.Tools, []int{1}) {
			t.Fatalf("unexpected plan (loaded=1): %+v", planLoaded)
		}
		if strings.Contains(string(outLoaded), "M6") {
			t.Fatalf("expected redundant M6 T1 collapsed when loadedTool=1, got:\n%s", string(outLoaded))
		}

		// When loadedTool is 0 (unknown), standalone T1 does not load a tool so M6 T1 must stay intact.
		outZero, planZero, err := PrepareMultiToolProgram([]byte(prog), 0)
		if err != nil {
			t.Fatalf("unexpected error (loaded=0): %v", err)
		}
		if planZero.InitialTool != 1 || planZero.ToolChanges != 1 || !reflect.DeepEqual(planZero.Tools, []int{1}) {
			t.Fatalf("unexpected plan (loaded=0): %+v", planZero)
		}
		if !strings.Contains(string(outZero), "M6 T1") {
			t.Fatalf("expected M6 T1 preserved when loadedTool=0, got:\n%s", string(outZero))
		}
	})

	t.Run("standalone T2 pre-select never strips following M6 T2", func(t *testing.T) {
		// Multi-tool program with standalone T1/T2 pre-select lines before M6.
		prog := strings.Join([]string{
			"G21 G90 G54",
			"T1",
			"M6 T1",
			"M3 S12000",
			"G0 X0 Y0 Z10",
			"G1 X20 F300",
			"M5",
			"T2",
			"M6 T2",
			"M3 S18000",
			"G0 X10 Y10 Z10",
			"G1 X30 F400",
			"M5",
			"M30",
		}, "\n")

		// With T1 loaded: redundant M6 T1 deduplicates to T1, while T2 -> M6 T2 preserves M6 T2.
		out1, plan1, err := PrepareMultiToolProgram([]byte(prog), 1)
		if err != nil {
			t.Fatalf("unexpected error (loaded=1): %v", err)
		}
		if plan1.InitialTool != 1 || plan1.ToolChanges != 1 || !reflect.DeepEqual(plan1.Tools, []int{1, 2}) {
			t.Fatalf("unexpected plan (loaded=1): %+v", plan1)
		}
		lines1 := strings.Split(string(out1), "\n")
		if lines1[2] != "T1" {
			t.Fatalf("expected redundant M6 T1 rewritten to T1, got %q", lines1[2])
		}
		if lines1[8] != "M6 T2" {
			t.Fatalf("standalone T2 pre-select stripped M6 T2 (loaded=1): got %q", lines1[8])
		}

		// With loadedTool=0: both M6 T1 and M6 T2 remain intact.
		out0, plan0, err := PrepareMultiToolProgram([]byte(prog), 0)
		if err != nil {
			t.Fatalf("unexpected error (loaded=0): %v", err)
		}
		if plan0.InitialTool != 1 || plan0.ToolChanges != 2 || !reflect.DeepEqual(plan0.Tools, []int{1, 2}) {
			t.Fatalf("unexpected plan (loaded=0): %+v", plan0)
		}
		lines0 := strings.Split(string(out0), "\n")
		if lines0[2] != "M6 T1" || lines0[8] != "M6 T2" {
			t.Fatalf("expected both M6 lines preserved when loadedTool=0, got [2]=%q [8]=%q", lines0[2], lines0[8])
		}

		// Minimal T2 followed immediately by M6 T2 with loadedTool=1 and loadedTool=0.
		preselectOnly := "G21 G90 G54\nT2\nM6 T2\nM3 S12000\nG1 X10 F200\nM5\nM30"
		for _, loaded := range []int{0, 1} {
			out, plan, err := PrepareMultiToolProgram([]byte(preselectOnly), loaded)
			if err != nil {
				t.Fatalf("unexpected error (loaded=%d): %v", loaded, err)
			}
			if plan.InitialTool != 2 || plan.ToolChanges != 1 || !reflect.DeepEqual(plan.Tools, []int{2}) {
				t.Fatalf("unexpected plan (loaded=%d): %+v", loaded, plan)
			}
			if !strings.Contains(string(out), "M6 T2") {
				t.Fatalf("expected M6 T2 preserved after standalone T2 (loaded=%d), got:\n%s", loaded, string(out))
			}
		}

		// Lookahead T2 pre-select while T1 is cutting must also keep M6 T2 intact.
		lookahead := "G21 G90 G54\nM6 T1\nM3 S12000\nT2\nG1 X10 F200\nM5\nM6 T2\nM3 S16000\nG1 X20 F300\nM5\nM30"
		outLA, planLA, err := PrepareMultiToolProgram([]byte(lookahead), 1)
		if err != nil {
			t.Fatalf("unexpected error (lookahead): %v", err)
		}
		if planLA.ToolChanges != 1 || !strings.Contains(string(outLA), "M6 T2") {
			t.Fatalf("lookahead T2 pre-select stripped M6 T2: plan=%+v out:\n%s", planLA, string(outLA))
		}
	})
}

func TestPrepareMultiToolProgramRejections(t *testing.T) {
	cases := []struct {
		name       string
		program    string
		loadedTool int
	}{
		{"empty program", "", 0},
		{"negative loaded tool", "G0 X1", -1},
		{"loaded tool over 99", "G0 X1", 100},
		{"M6 without tool", "M6\nM30", 0},
		{"M6 with tool 0", "M6 T0\nM30", 0},
		{"M6 with tool 100", "M6 T100\nM30", 0},
		{"M6 with fractional tool", "M6 T1.5\nM30", 0},
		{"M6 with motion on same line", "M6 T1 G0 Z10\nM30", 0},
		{"M6 with duplicate T", "M6 T1 T2\nM30", 0},
		{"multiple M codes on line", "S12000 M3 M5\nM30", 0},
		{"M5 and M6 on same line", "M3 S12000\nM5 M6 T2\nM5\nM30", 0},
		{"commands after M30", "G0 Z10\nM30\nG0 Z-10", 0},
		{"commands after M2", "G0 Z10\nM2\nG0 X5", 0},
		{"missing M5 before M6 after M3", "M6 T1\nM3 S12000\nG1 X10 F100\nM6 T2\nM5\nM30", 0},
		{"missing M5 before M6 after M4", "M6 T1\nM4 S12000\nG1 X10 F100\nM6 T2\nM5\nM30", 0},
		{"missing M5 after last M3", "M6 T1\nM3 S12000\nG1 X10 F100\nM5\nM6 T2\nM3 S15000\nG1 X20 F100\nM30", 0},
		{"missing M5 at EOF without M30", "M3 S12000\nG1 X10 F100", 0},
		{"syntax error", "G0 X10 (unterminated", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := PrepareMultiToolProgram([]byte(tc.program), tc.loadedTool); err == nil {
				t.Fatalf("expected error for %s (%q)", tc.name, tc.program)
			}
		})
	}
}
