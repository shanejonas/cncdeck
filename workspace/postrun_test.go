package workspace

import (
	"math"
	"strings"
	"testing"
	"time"
)

func testPostRunSetup() Setup {
	s := Default()
	s.Stock.Size = Vec3{80, 60, 15}
	s.Stock.Pose = Pose{Position: Vec3{120, 90, 10}}
	s.Stock.Material = "aluminum_6061"
	s.WorkOrigin = Pose{Position: Vec3{120, 90, 25}} // Top-center G54 Z=0
	return s
}

func TestToolSignatureIgnoresSlotAndStickout(t *testing.T) {
	t11 := CutTool{
		Number:       11,
		Kind:         "endmill",
		DiameterMM:   6.35,
		Flutes:       3,
		ToolMaterial: "carbide",
		StickoutMM:   22,
	}
	t3Renumbered := CutTool{
		Number:       3,
		Kind:         "endmill",
		DiameterMM:   6.35,
		Flutes:       3,
		ToolMaterial: "carbide",
		StickoutMM:   28,
	}
	if ToolSignature(t11) != ToolSignature(t3Renumbered) {
		t.Fatalf("expected identical tool signature across slot renumbering/stickout change, got %q vs %q", ToolSignature(t11), ToolSignature(t3Renumbered))
	}
	if ToolSignature(t11) != "endmill:d6.35:f3:carbide" {
		t.Fatalf("unexpected signature %q", ToolSignature(t11))
	}

	bullnose := t11
	bullnose.CornerRadiusMM = 0.5
	if ToolSignature(bullnose) == ToolSignature(t11) {
		t.Fatalf("expected corner radius to change signature, both were %q", ToolSignature(bullnose))
	}
	if ToolFamilySignature(t11) != "endmill:f3:carbide" {
		t.Fatalf("unexpected family signature %q", ToolFamilySignature(t11))
	}
}

func TestResolveToolCalibrationExactStickoutScalingAndFamilyFallback(t *testing.T) {
	refTool := CutTool{
		Number:       11,
		Kind:         "endmill",
		DiameterMM:   6.35,
		Flutes:       3,
		ToolMaterial: "carbide",
		StickoutMM:   20,
	}
	cal := CuttingCalibration{
		Material:            "aluminum_6061",
		ToolSignature:       ToolSignature(refTool),
		ReferenceStickoutMM: 20,
		Kc11Scale:           0.65,
		MaxForceN:           40,
		MaxPowerW:           175,
		AvoidChatterHz:      []float64{1800},
	}
	if err := ValidateCuttingCalibration(&cal); err != nil {
		t.Fatalf("validate calibration: %v", err)
	}

	// Same physical tool renumbered to slot 2 with 25 mm stickout -> force limit scales by (20/25)^3 = 0.512.
	longerTool := refTool
	longerTool.Number = 2
	longerTool.StickoutMM = 25
	resolved, ok := ResolveToolCalibration("6061-T6", longerTool, []CuttingCalibration{cal})
	if !ok {
		t.Fatalf("expected exact calibration match")
	}
	if resolved.MatchKind != "exact" {
		t.Fatalf("expected exact match, got %q", resolved.MatchKind)
	}
	wantForce := 40.0 * math.Pow(20.0/25.0, 3)
	if math.Abs(resolved.MaxForceN-wantForce) > 0.2 {
		t.Fatalf("expected stickout-scaled MaxForceN ~%.2f, got %.2f", wantForce, resolved.MaxForceN)
	}
	if len(resolved.AvoidChatterHz) != 1 || resolved.AvoidChatterHz[0] != 1800 {
		t.Fatalf("expected AvoidChatterHz to carry over on exact match, got %v", resolved.AvoidChatterHz)
	}

	// Different diameter in same family (3.175mm 3F carbide) -> family match applies Kc11Scale only.
	smallerTool := CutTool{
		Number:       5,
		Kind:         "endmill",
		DiameterMM:   3.175,
		Flutes:       3,
		ToolMaterial: "carbide",
		StickoutMM:   18,
	}
	famResolved, ok := ResolveToolCalibration("aluminum_6061", smallerTool, []CuttingCalibration{cal})
	if !ok {
		t.Fatalf("expected family calibration fallback")
	}
	if famResolved.MatchKind != "family" {
		t.Fatalf("expected family match, got %q", famResolved.MatchKind)
	}
	if math.Abs(famResolved.Kc11Scale-0.65) > 1e-6 {
		t.Fatalf("expected family Kc11Scale 0.65, got %.3f", famResolved.Kc11Scale)
	}
	if famResolved.MaxForceN != 0 || len(famResolved.AvoidChatterHz) != 0 {
		t.Fatalf("family fallback must not copy diameter-specific force/chatter limits, got %+v", famResolved)
	}
}

func TestSimulateAndOptimizeUseLearnedCalibrations(t *testing.T) {
	setup := testPostRunSetup()
	tool := CutTool{
		Number:       11,
		Kind:         "endmill",
		DiameterMM:   6.35,
		Flutes:       3,
		ToolMaterial: "carbide",
		StickoutMM:   22,
	}
	gcode := strings.Join([]string{
		"G90 G21",
		"M6 T11",
		"M3 S12000",
		"G0 X-35 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X35 Y0 F500",
		"G1 Y2.0 F500",
		"G1 X-35 Y2.0 F500",
		"G0 Z10",
		"M5",
	}, "\n")

	baseSim, err := SimulateCut(setup, []byte(gcode), CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		Tools:        map[int]CutTool{11: tool},
	})
	if err != nil {
		t.Fatalf("base simulate: %v", err)
	}
	if baseSim.PeakForceN <= 0 || baseSim.PeakPowerW <= 0 {
		t.Fatalf("expected non-zero baseline physics, got force=%.2f power=%.2f", baseSim.PeakForceN, baseSim.PeakPowerW)
	}

	// Tooth-passing frequency at 12000 RPM, 3 flutes is 600 Hz; harmonic 3x = 1800 Hz.
	cal := CuttingCalibration{
		Material:            "aluminum_6061",
		ToolSignature:       ToolSignature(tool),
		ReferenceStickoutMM: 22,
		Kc11Scale:           0.55,
		AvoidChatterHz:      []float64{1800},
	}
	if err := ValidateCuttingCalibration(&cal); err != nil {
		t.Fatalf("validate calibration: %v", err)
	}

	calSim, err := SimulateCut(setup, []byte(gcode), CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		Tools:        map[int]CutTool{11: tool},
		Calibrations: []CuttingCalibration{cal},
	})
	if err != nil {
		t.Fatalf("calibrated simulate: %v", err)
	}
	if len(calSim.AppliedCalibrations) != 1 {
		t.Fatalf("expected 1 applied calibration, got %d", len(calSim.AppliedCalibrations))
	}
	ratio := calSim.PeakForceN / baseSim.PeakForceN
	if math.Abs(ratio-0.55) > 0.03 {
		t.Fatalf("expected PeakForceN ratio ~0.55, got %.3f (base=%.2f, cal=%.2f)", ratio, baseSim.PeakForceN, calSim.PeakForceN)
	}

	optRes, err := OptimizeGCodeFeeds(setup, []byte(gcode), CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "aluminum_6061",
		Tools:        map[int]CutTool{11: tool},
	}, FeedOptimizeOptions{
		Material:     "aluminum_6061",
		Calibrations: []CuttingCalibration{cal},
	})
	if err != nil {
		t.Fatalf("optimize with calibration: %v", err)
	}
	if len(optRes.AppliedCalibrations) != 1 {
		t.Fatalf("expected applied calibration on optimize result, got %v", optRes.AppliedCalibrations)
	}
	if len(optRes.ChatterAdvisories) == 0 {
		t.Fatalf("expected chatter advisory for 12000 RPM (600 Hz tooth-pass harmonic at 1800 Hz)")
	}
}

func TestAnalyzePostRunHeadroomAndChatterScenarios(t *testing.T) {
	setup := testPostRunSetup()
	tool := CutTool{
		Number:       11,
		Kind:         "endmill",
		DiameterMM:   6.35,
		Flutes:       3,
		ToolMaterial: "carbide",
		StickoutMM:   22,
	}
	gcode := strings.Join([]string{
		"G90 G21",
		"(Op1_Face_Top)",
		"M6 T11",
		"M3 S12000",
		"G0 X-35 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X35 Y0 F600",   // line 7
		"G1 Y2.0 F600",     // line 8
		"G1 X-35 Y2.0 F600", // line 9
		"(Op2_Pocket_Chatter)",
		"G1 Z-2.0 F120",
		"G1 X35 Y4.0 F600",  // line 12
		"G1 X-35 Y6.0 F600", // line 13
		"G0 Z10",
		"M5",
	}, "\n")

	t0 := time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)
	loadLow := 12.0
	loadMid := 18.0
	dpwmLow := 0.04
	basePWM := 0.25
	tempStart := 32.0
	tempEnd := 36.5

	// Scenario 1: Abundant spindle headroom (low measured load vs CutSim power).
	var tele []PostRunTelemetrySample
	for i := 0; i < 12; i++ {
		line := 7
		if i%2 == 1 {
			line = 9
		}
		tmp := tempStart + float64(i)*0.3
		tele = append(tele, PostRunTelemetrySample{
			At:             t0.Add(time.Duration(i) * time.Second),
			State:          "Run",
			LineNumber:     line,
			ActiveTool:     11,
			SpindleRPM:     11980,
			TargetRPM:      12000,
			SpindleTempC:   &tmp,
			BaselinePWM:    &basePWM,
			DeltaPWM:       &dpwmLow,
			SpindleLoadPct: &loadLow,
			FeedMMMin:      600,
		})
	}
	tele[len(tele)-1].SpindleTempC = &tempEnd

	report, err := AnalyzePostRun(PostRunInput{
		JobID:     "job-headroom",
		JobName:   "test_headroom.nc",
		Material:  "aluminum_6061",
		Setup:     setup,
		Program:   []byte(gcode),
		Tools:     map[int]CutTool{11: tool},
		ToolNames: map[int]string{11: "Speed Tiger 1/4 3F"},
		StartedAt: t0,
		EndedAt:   t0.Add(30 * time.Second),
		Telemetry: tele,
	})
	if err != nil {
		t.Fatalf("AnalyzePostRun headroom: %v", err)
	}
	if !report.SimulationAvailable {
		t.Fatalf("expected simulation available, err=%q", report.SimulationError)
	}
	if len(report.Operations) < 1 {
		t.Fatalf("expected operations parsed")
	}
	if len(report.ProposedCalibrations) != 1 {
		t.Fatalf("expected 1 calibration proposal, got %d", len(report.ProposedCalibrations))
	}
	prop := report.ProposedCalibrations[0]
	if prop.ToolSignature != "endmill:d6.35:f3:carbide" {
		t.Fatalf("expected physical tool signature, got %q", prop.ToolSignature)
	}
	if prop.Bottleneck != "headroom_abundant" {
		t.Fatalf("expected headroom_abundant bottleneck, got %q", prop.Bottleneck)
	}
	// Asymmetric damping must not drop Kc11Scale below 0.72 in a single run.
	if prop.Proposed.Kc11Scale < 0.72 || prop.Proposed.Kc11Scale >= 1.0 {
		t.Fatalf("expected conservatively damped Kc11Scale in [0.72, 1.0), got %.2f", prop.Proposed.Kc11Scale)
	}

	// Scenario 2: Chatter-limited run with acoustic chatter spikes around 1820 Hz.
	var chatterTele []PostRunTelemetrySample
	var acoustics []PostRunAcousticSample
	for i := 0; i < 10; i++ {
		at := t0.Add(time.Duration(i) * time.Second)
		line := 12
		if i%2 == 1 {
			line = 13
		}
		chatterTele = append(chatterTele, PostRunTelemetrySample{
			At:             at,
			State:          "Run",
			LineNumber:     line,
			ActiveTool:     11,
			SpindleRPM:     11900,
			TargetRPM:      12000,
			BaselinePWM:    &basePWM,
			DeltaPWM:       &dpwmLow,
			SpindleLoadPct: &loadMid,
			FeedMMMin:      600,
		})
		acoustics = append(acoustics, PostRunAcousticSample{
			At:            at,
			LineNumber:    line,
			RMSdB:         -18,
			ChatterIndex:  62,
			PeakChatterHz: 1820,
			ChatterActive: true,
			ToothFreqHz:   600,
		})
	}
	chatterReport, err := AnalyzePostRun(PostRunInput{
		JobID:     "job-chatter",
		JobName:   "test_chatter.nc",
		Material:  "aluminum_6061",
		Setup:     setup,
		Program:   []byte(gcode),
		Tools:     map[int]CutTool{11: tool},
		StartedAt: t0,
		EndedAt:   t0.Add(20 * time.Second),
		Telemetry: chatterTele,
		Acoustics: acoustics,
	})
	if err != nil {
		t.Fatalf("AnalyzePostRun chatter: %v", err)
	}
	if len(chatterReport.ProposedCalibrations) != 1 {
		t.Fatalf("expected 1 chatter proposal, got %d", len(chatterReport.ProposedCalibrations))
	}
	cp := chatterReport.ProposedCalibrations[0]
	if cp.Bottleneck != "chatter_limited" {
		t.Fatalf("expected chatter_limited, got %q", cp.Bottleneck)
	}
	if len(cp.Proposed.AvoidChatterHz) == 0 {
		t.Fatalf("expected AvoidChatterHz populated")
	}
	if len(cp.SuggestedRPMs) == 0 {
		t.Fatalf("expected SuggestedRPMs for chatter avoidance")
	}
}

func TestAnalyzePostRunMaxPWM090RingdownAndL0Gating(t *testing.T) {
	setup := testPostRunSetup()
	tool := CutTool{Number: 11, Kind: "endmill", DiameterMM: 6.35, Flutes: 3, ToolMaterial: "carbide", StickoutMM: 22}
	gcode := strings.Join([]string{
		"G90 G21",
		"(Op1_Face)",
		"M6 T11",
		"M3 S12000",
		"G0 X-35 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X35 Y0 F600",
		"M5",
	}, "\n")

	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	base := 0.65
	pwm90 := 0.90
	pwm84 := 0.84
	pwm78 := 0.78
	pwm75 := 0.75
	dpwmHigh := 0.25
	dpwmCut := 0.10

	tele := []PostRunTelemetrySample{
		// Spin-up overshoot + monotonic decay + L0 rapid spin-up ticks must NOT dominate Summary.PeakLoadPct.
		{At: t0.Add(0 * time.Second), State: "Idle", LineNumber: 0, SpindleRPM: 0, TargetRPM: 0},
		{At: t0.Add(1 * time.Second), State: "Run", LineNumber: 0, SpindleRPM: 4000, TargetRPM: 12000, SpindlePWM: &pwm90, BaselinePWM: &base, DeltaPWM: &dpwmHigh, FeedMMMin: 0},
		{At: t0.Add(2 * time.Second), State: "Run", LineNumber: 0, SpindleRPM: 12869, TargetRPM: 12000, SpindlePWM: &pwm90, BaselinePWM: &base, DeltaPWM: &dpwmHigh, FeedMMMin: 0},
		{At: t0.Add(5 * time.Second), State: "Run", LineNumber: 0, SpindleRPM: 12200, TargetRPM: 12000, SpindlePWM: &pwm84, BaselinePWM: &base, DeltaPWM: &dpwmHigh, FeedMMMin: 0},
		{At: t0.Add(7 * time.Second), State: "Run", LineNumber: 0, SpindleRPM: 12050, TargetRPM: 12000, SpindlePWM: &pwm78, BaselinePWM: &base, DeltaPWM: &dpwmHigh, FeedMMMin: 0},
		// Even at t=11s (settled), LineNumber=0 mid-air rapid tick must not pollute Summary.PeakLoadPct when line numbers exist.
		{At: t0.Add(11 * time.Second), State: "Run", LineNumber: 0, SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &pwm90, BaselinePWM: &base, DeltaPWM: &dpwmHigh, FeedMMMin: 0},
		// Real cutting ticks on line 7: PWM=0.75 above base 0.65 -> delta=0.10, headroom=0.90-0.65=0.25 -> load=40.0%.
		{At: t0.Add(12 * time.Second), State: "Run", LineNumber: 7, ActiveTool: 11, SpindleRPM: 11980, TargetRPM: 12000, SpindlePWM: &pwm75, BaselinePWM: &base, DeltaPWM: &dpwmCut, FeedMMMin: 600},
		{At: t0.Add(13 * time.Second), State: "Run", LineNumber: 7, ActiveTool: 11, SpindleRPM: 11980, TargetRPM: 12000, SpindlePWM: &pwm75, BaselinePWM: &base, DeltaPWM: &dpwmCut, FeedMMMin: 600},
		{At: t0.Add(14 * time.Second), State: "Run", LineNumber: 7, ActiveTool: 11, SpindleRPM: 11980, TargetRPM: 12000, SpindlePWM: &pwm75, BaselinePWM: &base, DeltaPWM: &dpwmCut, FeedMMMin: 600},
	}

	rep, err := AnalyzePostRun(PostRunInput{
		JobID:     "job-ringdown-postrun",
		JobName:   "ringdown.nc",
		Material:  "aluminum_6061",
		Setup:     setup,
		Program:   []byte(gcode),
		Tools:     map[int]CutTool{11: tool},
		Telemetry: tele,
	})
	if err != nil {
		t.Fatalf("AnalyzePostRun: %v", err)
	}
	if math.Abs(rep.Summary.PeakLoadPct-40.0) > 0.2 {
		t.Fatalf("expected Summary.PeakLoadPct=40.0%% (0.10/(0.90-0.65)) with L0 & ring-down excluded, got %.1f%%", rep.Summary.PeakLoadPct)
	}
	if math.Abs(rep.Summary.PeakDeltaPWM-0.10) > 0.002 {
		t.Fatalf("expected Summary.PeakDeltaPWM=0.100, got %.3f", rep.Summary.PeakDeltaPWM)
	}

	// Verify explicit MaxSpindlePWM=1.0 (Carvera C1) scales against 1.0 ceiling instead of 0.90.
	repC1, err := AnalyzePostRun(PostRunInput{
		JobID:         "job-c1-postrun",
		JobName:       "ringdown.nc",
		Material:      "aluminum_6061",
		MaxSpindlePWM: 1.0,
		Setup:         setup,
		Program:       []byte(gcode),
		Tools:         map[int]CutTool{11: tool},
		Telemetry:     tele,
	})
	if err != nil {
		t.Fatalf("AnalyzePostRun C1: %v", err)
	}
	wantC1 := math.Round((0.10/(1.0-0.65))*1000) / 10 // 28.6%
	if math.Abs(repC1.Summary.PeakLoadPct-wantC1) > 0.2 {
		t.Fatalf("expected C1 PeakLoadPct=%.1f%%, got %.1f%%", wantC1, repC1.Summary.PeakLoadPct)
	}
}

func TestAnalyzePostRunPreservesMeasuredTelemetryOnZeroCutSimAndBlocksStockMismatch(t *testing.T) {
	setup := testPostRunSetup()
	// Shift WorkOrigin 200 mm away from stock so 100% of cutting moves fall outside stock XY box.
	setup.WorkOrigin = Pose{Position: Vec3{320, 290, 25}}
	tool := CutTool{Number: 11, Kind: "endmill", DiameterMM: 6.35, Flutes: 3, ToolMaterial: "carbide", StickoutMM: 22}
	gcode := strings.Join([]string{
		"G90 G21",
		"(Op1_Shifted_Cut)",
		"M6 T11",
		"M3 S12000",
		"G0 X-20 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X20 Y0 F600",
		"G1 X20 Y10 F600",
		"M5",
	}, "\n")

	t0 := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)
	base := 0.65
	pwm80 := 0.80 // delta=0.15, headroom=0.25 -> 60% load
	dpwm := 0.15
	var tele []PostRunTelemetrySample
	for i := 0; i < 6; i++ {
		tele = append(tele, PostRunTelemetrySample{
			At:          t0.Add(time.Duration(i) * time.Second),
			State:       "Run",
			LineNumber:  7,
			ActiveTool:  11,
			SpindleRPM:  11760, // 2% droop
			TargetRPM:   12000,
			SpindlePWM:  &pwm80,
			BaselinePWM: &base,
			DeltaPWM:    &dpwm,
			FeedMMMin:   600,
		})
	}

	rep, err := AnalyzePostRun(PostRunInput{
		JobID:     "job-stock-mismatch",
		JobName:   "shifted.nc",
		Material:  "aluminum_6061",
		Setup:     setup,
		Program:   []byte(gcode),
		Tools:     map[int]CutTool{11: tool},
		Telemetry: tele,
	})
	if err != nil {
		t.Fatalf("AnalyzePostRun: %v", err)
	}
	if !rep.StockOriginMismatch || rep.OutOfStockMovePct <= 25.0 {
		t.Fatalf("expected StockOriginMismatch=true and OutOfStockMovePct>25%%, got mismatch=%v pct=%.1f", rep.StockOriginMismatch, rep.OutOfStockMovePct)
	}
	foundWarn := false
	for _, w := range rep.Warnings {
		if strings.Contains(w, "stock_origin_mismatch") {
			foundWarn = true
			break
		}
	}
	if !foundWarn {
		t.Fatalf("expected stock_origin_mismatch warning in report.Warnings, got %v", rep.Warnings)
	}
	if len(rep.ProposedCalibrations) != 0 {
		t.Fatalf("expected 0 Kc11 proposals when stock origin mismatches, got %+v", rep.ProposedCalibrations)
	}
	// Real measured cutting telemetry MUST NOT be discarded even when CutSim removed 0 mm^3!
	if len(rep.Operations) != 1 {
		t.Fatalf("expected 1 op, got %d", len(rep.Operations))
	}
	op := rep.Operations[0]
	if op.MatchedSamples != 6 || op.CutSimMatchedSamples != 0 {
		t.Fatalf("expected MatchedSamples=6 and CutSimMatchedSamples=0, got matched=%d cutsim=%d", op.MatchedSamples, op.CutSimMatchedSamples)
	}
	if math.Abs(op.MeasuredPeakLoadPct-60.0) > 0.2 || math.Abs(op.MeasuredMaxRPMDroopPct-2.0) > 0.2 {
		t.Fatalf("expected real measured load 60%% and droop 2%% preserved, got %+v", op)
	}
}

func TestAnalyzePostRunBlocksContinuationSkimKc11Poisoning(t *testing.T) {
	setup := testPostRunSetup()
	tool := CutTool{Number: 11, Kind: "endmill", DiameterMM: 6.35, Flutes: 3, ToolMaterial: "carbide", StickoutMM: 22}
	// Deep heavy slot in solid stock so CutSim predicts > 200 W, while measured load is tiny (< 10%) like a continuation skim.
	gcode := strings.Join([]string{
		"G90 G21",
		"(Op1_Continuation_Skim)",
		"M6 T11",
		"M3 S12000",
		"G0 X-35 Y0 Z5",
		"G1 Z-4.0 F200",
		"G1 X35 Y0 F900",
		"G1 X-35 Y0 F900",
		"M5",
	}, "\n")

	t0 := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	base := 0.65
	pwmLow := 0.66 // delta=0.01 / 0.25 = 4% measured load
	dpwm := 0.01
	var tele []PostRunTelemetrySample
	for i := 0; i < 8; i++ {
		tele = append(tele, PostRunTelemetrySample{
			At:          t0.Add(time.Duration(i) * time.Second),
			State:       "Run",
			LineNumber:  7,
			ActiveTool:  11,
			SpindleRPM:  12000,
			TargetRPM:   12000,
			SpindlePWM:  &pwmLow,
			BaselinePWM: &base,
			DeltaPWM:    &dpwm,
			FeedMMMin:   900,
		})
	}

	rep, err := AnalyzePostRun(PostRunInput{
		JobID:     "job-skim",
		JobName:   "skim.nc",
		Material:  "aluminum_6061",
		Setup:     setup,
		Program:   []byte(gcode),
		Tools:     map[int]CutTool{11: tool},
		Telemetry: tele,
	})
	if err != nil {
		t.Fatalf("AnalyzePostRun: %v", err)
	}
	if len(rep.Operations) != 1 || rep.Operations[0].PredictedP95PowerW <= 200.0 {
		t.Fatalf("test setup expected PredictedP95PowerW > 200W, got %+v", rep.Operations)
	}
	if len(rep.ProposedCalibrations) != 0 {
		t.Fatalf("expected continuation-skim downward Kc11 proposal blocked, got %+v", rep.ProposedCalibrations)
	}
	foundSkimWarn := false
	for _, w := range rep.Warnings {
		if strings.Contains(w, "continuation_skim_detected") {
			foundSkimWarn = true
			break
		}
	}
	if !foundSkimWarn {
		t.Fatalf("expected continuation_skim_detected warning, got %v", rep.Warnings)
	}
}

func TestAnalyzePostRunFiltersIdleToolAcousticSpikesAndEmptyOpDiagnostic(t *testing.T) {
	setup := testPostRunSetup()
	tool := CutTool{Number: 11, Kind: "endmill", DiameterMM: 6.35, Flutes: 3, ToolMaterial: "carbide", StickoutMM: 22}
	gcode := strings.Join([]string{
		"G90 G21",
		"(Op1_Face_Real)",
		"M6 T11",
		"M3 S12000",
		"G0 X-30 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X30 Y0 F500", // line 7
		"G0 Z15",
		"(Op2_Dropped_M3_Thread)",
		"G0 X0 Y0 Z15", // rapid only -> 0 cutting moves!
		"M5",
	}, "\n")

	t0 := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	load := 25.0
	tele := []PostRunTelemetrySample{
		{At: t0.Add(0 * time.Second), State: "Tool", LineNumber: 7, ActiveTool: 11, SpindleRPM: 0, TargetRPM: 12000, FeedMMMin: 0},
		{At: t0.Add(5 * time.Second), State: "Run", LineNumber: 7, ActiveTool: 11, SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: &load, FeedMMMin: 500},
		{At: t0.Add(6 * time.Second), State: "Run", LineNumber: 7, ActiveTool: 11, SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: &load, FeedMMMin: 500},
		{At: t0.Add(7 * time.Second), State: "Run", LineNumber: 7, ActiveTool: 11, SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: &load, FeedMMMin: 500},
		{At: t0.Add(20 * time.Second), State: "Run", LineNumber: 7, ActiveTool: 11, SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: &load, FeedMMMin: 500},
	}
	acoustics := []PostRunAcousticSample{
		// Wrench clank during Tool wait at t=0s with leaked LineNumber=7 -> MUST be ignored.
		{At: t0.Add(100 * time.Millisecond), LineNumber: 7, RMSdB: -12, ChatterIndex: 92, PeakChatterHz: 2100, ChatterActive: true},
		// Normal quiet cut during Run at t=5..7s.
		{At: t0.Add(5 * time.Second), LineNumber: 7, RMSdB: -30, ChatterIndex: 15, PeakChatterHz: 900},
		// Stale line-matched spike at t=14s (6s away from t=20s, nearest telemetry is t=7s which is Run,
		// so validAcoustics keeps it, OR wait: test nearestAcoustic timestamp proximity >1.5s!).
		// Here at t=14s, nearest telemetry is t=20s (6s away) and t=7s (7s away); neither Run sample at t=5..7s nor t=20s is within 1.5s!
		{At: t0.Add(14 * time.Second), LineNumber: 7, RMSdB: -15, ChatterIndex: 88, PeakChatterHz: 1950, ChatterActive: true},
	}

	rep, err := AnalyzePostRun(PostRunInput{
		JobID:     "job-acoustic-filter",
		JobName:   "filter.nc",
		Material:  "aluminum_6061",
		Setup:     setup,
		Program:   []byte(gcode),
		Tools:     map[int]CutTool{11: tool},
		Telemetry: tele,
		Acoustics: acoustics,
	})
	if err != nil {
		t.Fatalf("AnalyzePostRun: %v", err)
	}
	// Tool-wait spike (92) must be ignored in Summary.PeakChatterIndex.
	if rep.Summary.PeakChatterIndex >= 90 {
		t.Fatalf("expected Tool-wait acoustic spike (92) filtered from Summary.PeakChatterIndex, got %.1f", rep.Summary.PeakChatterIndex)
	}
	if len(rep.Operations) != 2 {
		t.Fatalf("expected 2 operations, got %d", len(rep.Operations))
	}
	// Op1 must NOT match either the Tool-wait spike (92) or the >1.5s stale spike (88).
	if rep.Operations[0].MeasuredPeakChatterIndex >= 50 {
		t.Fatalf("expected Op1 MeasuredPeakChatterIndex < 50 (stale/Tool spikes excluded), got %.1f", rep.Operations[0].MeasuredPeakChatterIndex)
	}
	// Op2 has 0 cutting moves on aligned stock -> must emit empty_operation diagnostic warning!
	if len(rep.Operations[1].Warnings) == 0 || !strings.Contains(rep.Operations[1].Warnings[0], "empty_operation") {
		t.Fatalf("expected empty_operation diagnostic warning on Op2, got %+v", rep.Operations[1].Warnings)
	}
}

func TestParseGCodeOperationsIgnoresTopHeaderCommentsBeforeMotion(t *testing.T) {
	// Top-of-file program title comment containing "Op2" / "Face" plus safe Z rapid
	// before the first real operation must NOT split into a bogus seg[0] clip.
	prog := strings.Join([]string{
		"(Op2 Stage 2A HatFace - 6061-T6 aluminum)",
		"(Roughing 2 layers)",
		"G21 G90 G17 G55",
		"M6 T11",
		"M3 S12000",
		"G0 Z15",
		"(Rough_Layer_1_2)",
		"G0 X-20 Y0",
		"G1 Z-1.0 F120",
		"G1 X20 Y0 F600",
		"(Rough_Layer_2_2)",
		"G1 Z-2.0 F120",
		"G1 X-20 Y0 F600",
		"G0 Z15",
		"M5",
		"M30",
	}, "\n")

	ops := ParseGCodeOperations([]byte(prog))
	if len(ops) != 2 {
		t.Fatalf("expected exactly 2 operations (no bogus seg[0] header split), got %d: %+v", len(ops), ops)
	}
	if ops[0].Name != "Rough_Layer_1_2" || ops[0].StartLine != 1 {
		t.Fatalf("expected ops[0] = Rough_Layer_1_2 starting at line 1, got %+v", ops[0])
	}
	if ops[1].Name != "Rough_Layer_2_2" {
		t.Fatalf("expected ops[1] = Rough_Layer_2_2, got %+v", ops[1])
	}

	// Explicit "(OPERATION: ...)" at top of file IS still honored.
	explicitProg := strings.Join([]string{
		"(OPERATION: Op2_WetMirror - FACE - G55)",
		"G21 G90 G17 G55",
		"M6 T11",
		"M3 S11000",
		"G1 X20 Y0 Z-0.035 F500",
		"M30",
	}, "\n")
	explicitOps := ParseGCodeOperations([]byte(explicitProg))
	if len(explicitOps) != 1 || explicitOps[0].Name != "Op2_WetMirror" {
		t.Fatalf("expected explicit top-of-file OPERATION honored, got %+v", explicitOps)
	}
}
