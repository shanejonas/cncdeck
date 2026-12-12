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
