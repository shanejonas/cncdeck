package workspace

import (
	"cncdeck/gcode"
	"strings"
	"testing"
)

func TestRunPreFlightGauntletSafeProgramReady(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	// Conservative multi-tool aluminum program with gentle depth (0.4 mm), arc, and generous clearances.
	prog := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-10 Y-5 Z5
G1 Z-0.4 F80
G1 X10 Y-5 F320
G3 X10 Y5 I0 J5 F320
G1 X-10 Y5 F320
G0 Z5
T2 M6
S11000 M3
G0 X-6 Y0 Z5
G1 Z-0.3 F80
G1 X6 Y0 F280
G0 Z5
M5
M30
`)
	tools := map[int]CutTool{
		1: {Number: 1, Kind: "endmill", DiameterMM: 4.0, FluteLengthMM: 12.0, StickoutMM: 16.0, Flutes: 2, ToolMaterial: "carbide"},
		2: {Number: 2, Kind: "endmill", DiameterMM: 3.175, FluteLengthMM: 12.0, StickoutMM: 16.0, Flutes: 2, ToolMaterial: "carbide"},
	}

	scorecard, err := RunPreFlightGauntlet(setup, prog, GauntletOptions{
		Material:       "aluminum_6061",
		Tools:          tools,
		RestartSamples: 5,
	})
	if err != nil {
		t.Fatalf("RunPreFlightGauntlet failed: %v", err)
	}
	if scorecard.TotalScenarios != 7 {
		t.Fatalf("expected 7 gauntlet scenarios, got %d", scorecard.TotalScenarios)
	}
	if scorecard.DurationMS >= 3000 {
		t.Fatalf("expected gauntlet to complete in < 3000 ms, took %d ms", scorecard.DurationMS)
	}
	if scorecard.RestartTestedCount == 0 || scorecard.RestartableCount != scorecard.RestartTestedCount {
		t.Fatalf("expected all restart lines to pass, got %d/%d (scenario=%+v)", scorecard.RestartableCount, scorecard.RestartTestedCount, scorecard.Scenarios[len(scorecard.Scenarios)-1])
	}
	if scorecard.Verdict != "ready" || scorecard.SurvivalRatePct != 100.0 {
		t.Fatalf("expected verdict=ready and 100%% survival, got verdict=%q survival=%.1f%% risks=%v scenarios=%+v",
			scorecard.Verdict, scorecard.SurvivalRatePct, scorecard.TopRisks, scorecard.Scenarios)
	}
}

func TestRunPreFlightGauntletCatchesHazardousAndMarginFailures(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, FluteLengthMM: 12.0, StickoutMM: 18.0, Flutes: 2, ToolMaterial: "carbide"}

	// Case 1: Rapid plunge directly into uncut stock must yield "blocked".
	rapidCrashProg := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X0 Y0 Z5
G0 Z-2.0
G1 X15 Y0 F400
G0 Z5
M5
M30
`)
	scCrash, err := RunPreFlightGauntlet(setup, rapidCrashProg, GauntletOptions{
		Material: "aluminum_6061",
		Tools:    map[int]CutTool{1: tool},
	})
	if err != nil {
		t.Fatalf("RunPreFlightGauntlet crash test failed: %v", err)
	}
	if scCrash.Verdict != "blocked" {
		t.Fatalf("expected blocked verdict for rapid into uncut stock, got %q (risks=%v)", scCrash.Verdict, scCrash.TopRisks)
	}
	foundRapid := false
	for _, r := range scCrash.TopRisks {
		if strings.Contains(r, "rapid_into_uncut_stock") {
			foundRapid = true
			break
		}
	}
	if !foundRapid {
		t.Fatalf("expected rapid_into_uncut_stock in TopRisks, got %v", scCrash.TopRisks)
	}

	// Case 2: Thin stock (3 mm) machined down to Z=-2.85 passes nominal baseline,
	// but proud_collar_tlo (-0.25 mm Z shift -> effective Z=-3.10) punches through into parallels!
	thinSetup := testSimSetup(80, 60, 3.0)
	nearThroughProg := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-8 Y0 Z5
G1 Z-1.0 F80
G1 X8 Y0 F300
G1 Z-2.0 F80
G1 X-8 Y0 F300
G1 Z-2.85 F80
G1 X8 Y0 F300
G0 Z5
M5
M30
`)
	scMargin, err := RunPreFlightGauntlet(thinSetup, nearThroughProg, GauntletOptions{
		Material: "aluminum_6061",
		Tools:    map[int]CutTool{1: tool},
	})
	if err != nil {
		t.Fatalf("RunPreFlightGauntlet margin test failed: %v", err)
	}
	var baselinePassed, tloFailedThrough bool
	for _, sc := range scMargin.Scenarios {
		if sc.Name == "nominal_baseline" {
			baselinePassed = sc.Passed
		}
		if sc.Name == "proud_collar_tlo" && !sc.Passed {
			for _, w := range sc.CriticalWarnings {
				if strings.Contains(w, "through_cut_into_parallels") {
					tloFailedThrough = true
				}
			}
		}
	}
	if !baselinePassed {
		t.Fatalf("expected nominal_baseline to pass at Z=-2.85 on 3.0mm stock, scenarios=%+v", scMargin.Scenarios)
	}
	if !tloFailedThrough {
		t.Fatalf("expected proud_collar_tlo (-0.25mm) to catch through_cut_into_parallels, scenarios=%+v", scMargin.Scenarios)
	}
	if scMargin.Verdict == "ready" {
		t.Fatalf("expected non-ready verdict when proud_collar_tlo fails, got %q", scMargin.Verdict)
	}
}

func TestOptimizeProgramParetoTradeoffFrontier(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	// Program with both an aggressive 1.4 mm slot (high force/deflection) and a light 0.4 mm skim pass (acceleratable).
	prog := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-18 Y0 Z5
G1 Z-1.4 F90
G1 X18 Y0 F850
G0 Z5
G0 X-18 Y0.5 Z5
G1 Z-0.4 F90
G1 X18 Y0.5 F220
G0 Z5
M5
M30
`)
	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, FluteLengthMM: 12.0, StickoutMM: 22.0, Flutes: 2, ToolMaterial: "carbide"}
	fp := DefaultMachineFingerprint()

	rep, err := OptimizeProgramPareto(setup, prog, fp, ParetoOptions{
		Material:        "aluminum_6061",
		Tools:           map[int]CutTool{1: tool},
		EnableRPMTuning: true,
	})
	if err != nil {
		t.Fatalf("OptimizeProgramPareto failed: %v", err)
	}
	if len(rep.Candidates) < 3 {
		t.Fatalf("expected at least 3 Pareto candidates, got %d", len(rep.Candidates))
	}
	if rep.RecommendedID == "" {
		t.Fatalf("expected non-empty RecommendedID")
	}

	byID := map[string]ParetoCandidate{}
	paretoCount := 0
	zero := 0.0
	for _, c := range rep.Candidates {
		byID[c.ID] = c
		if c.ParetoOptimal {
			paretoCount++
		}
		if len(c.OptimizedProgram) == 0 {
			t.Fatalf("candidate %q returned empty OptimizedProgram", c.ID)
		}
		if c.TradeoffSummary == "" {
			t.Fatalf("candidate %q returned empty TradeoffSummary", c.ID)
		}
		insp, iErr := gcode.Inspect([]byte(c.OptimizedProgram), gcode.Setup{
			CoordinateSystem: "G54",
			AllowMultiTool:   true,
			TLO:              &zero,
			G92:              []float64{0, 0, 0},
			WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		})
		blocking := 0
		for _, iss := range insp.Issues {
			if iss.Code != "tool_change" && iss.Code != "unknown_limits" {
				blocking++
			}
		}
		if iErr != nil || !insp.GeometryComplete || blocking > 0 {
			t.Fatalf("candidate %q produced invalid G-code: err=%v complete=%v issues=%v", c.ID, iErr, insp.GeometryComplete, insp.Issues)
		}
	}
	if paretoCount == 0 {
		t.Fatalf("expected at least one ParetoOptimal candidate")
	}

	fast, okFast := byID["fastest_safe"]
	bal, okBal := byID["balanced"]
	quiet, okQuiet := byID["mirror_quiet"]
	if !okFast || !okBal || !okQuiet {
		t.Fatalf("expected fastest_safe, balanced, and mirror_quiet candidates; got keys %v", byID)
	}
	if bal.CycleTimeSec <= 0 {
		t.Fatalf("expected positive balanced CycleTimeSec, got %v", bal.CycleTimeSec)
	}

	// Verify physical tradeoff ordering: mirror_quiet must have lower or equal force & deflection than fastest_safe,
	// and fastest_safe must run at least as fast as mirror_quiet.
	if quiet.PeakForceN > fast.PeakForceN+0.5 {
		t.Fatalf("expected mirror_quiet PeakForceN (%.1f) <= fastest_safe (%.1f)", quiet.PeakForceN, fast.PeakForceN)
	}
	if quiet.PeakDeflectionMM > fast.PeakDeflectionMM+0.001 {
		t.Fatalf("expected mirror_quiet PeakDeflectionMM (%.4f) <= fastest_safe (%.4f)", quiet.PeakDeflectionMM, fast.PeakDeflectionMM)
	}
	if fast.CycleTimeSec > quiet.CycleTimeSec+0.2 {
		t.Fatalf("expected fastest_safe CycleTimeSec (%.1f) <= mirror_quiet (%.1f)", fast.CycleTimeSec, quiet.CycleTimeSec)
	}
}

func TestGauntletMidJobRestartSupportsG55(t *testing.T) {
	setup := testSimSetup(64, 76.5, 25)

	prog := []byte(strings.Join([]string{
		"G90 G21 G17 G55",
		"G0 Z15.000",
		"M6 T11",
		"M3 S12000",
		"G0 X-20 Y-20 Z15.000",
		"G1 X-20 Y-20 Z-0.400 F200",
		"G1 X20 Y-20 Z-0.400 F500",
		"G1 X20 Y-17 Z-0.400 F500",
		"G1 X-20 Y-17 Z-0.400 F500",
		"G0 Z15.000",
		"M5",
		"M30",
	}, "\n"))

	sc, err := RunPreFlightGauntlet(setup, prog, GauntletOptions{
		Material:       "aluminum_6061",
		ResolutionMM:   0.75,
		RestartSamples: 2,
		Tools: map[int]CutTool{
			11: {Number: 11, Kind: "endmill", DiameterMM: 6.35, FluteLengthMM: 19.05, StickoutMM: 29.8, Flutes: 1},
		},
	})
	if err != nil {
		t.Fatalf("RunPreFlightGauntlet: %v", err)
	}
	for _, s := range sc.Scenarios {
		if s.Name == "mid_job_restart_gauntlet" {
			if !s.Passed {
				t.Fatalf("mid_job_restart_gauntlet failed on G55 program: %s (%v)", s.Summary, s.CriticalWarnings)
			}
			return
		}
	}
	t.Fatal("mid_job_restart_gauntlet scenario missing")
}
