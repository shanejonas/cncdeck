package workspace

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func f64Ptr(v float64) *float64 { return &v }

func TestMachineFingerprintDefaultsAndJSONRoundTrip(t *testing.T) {
	fp := DefaultMachineFingerprint()
	if fp.MaxSpindlePWM != 0.90 {
		t.Fatalf("expected MaxSpindlePWM 0.90, got %v", fp.MaxSpindlePWM)
	}
	if fp.ThermalDriftUMPerC != 1.5 {
		t.Fatalf("expected ThermalDriftUMPerC 1.5, got %v", fp.ThermalDriftUMPerC)
	}
	if len(fp.NoLoadPWMCurve) != 3 {
		t.Fatalf("expected 3 default PWM curve points, got %d", len(fp.NoLoadPWMCurve))
	}
	if len(fp.StructuralModes) < 2 {
		t.Fatalf("expected >= 2 seeded structural modes, got %d", len(fp.StructuralModes))
	}
	if got := fp.ExpectedBasePWM(7000); math.Abs(got-0.40) > 1e-6 {
		t.Fatalf("ExpectedBasePWM(7000) = %v, want 0.40", got)
	}
	if got := fp.ExpectedBasePWM(10000); math.Abs(got-0.56) > 1e-6 {
		t.Fatalf("ExpectedBasePWM(10000) = %v, want 0.56", got)
	}
	if got := fp.ExpectedBasePWM(12000); math.Abs(got-0.685) > 1e-6 {
		t.Fatalf("ExpectedBasePWM(12000) = %v, want 0.685", got)
	}
	mid := fp.ExpectedBasePWM(8500)
	if mid <= 0.40 || mid >= 0.56 {
		t.Fatalf("ExpectedBasePWM(8500) = %v should interpolate between 0.40 and 0.56", mid)
	}

	raw, err := json.Marshal(fp)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	var decoded MachineFingerprint
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if decoded.MaxSpindlePWM != fp.MaxSpindlePWM || len(decoded.StructuralModes) != len(fp.StructuralModes) {
		t.Fatalf("round-trip mismatch: got %+v", decoded)
	}
}

func TestIdentifyMachineFingerprintExtractsCurvesModesAndWear(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tool1 := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, Flutes: 2, StickoutMM: 20, ToolMaterial: "carbide"}
	sig1 := ToolSignature(tool1)

	var tel []PostRunTelemetrySample
	var acs []PostRunAcousticSample

	// Unpowered spindle + Idle samples that must be filtered out.
	tel = append(tel,
		PostRunTelemetrySample{At: t0, State: "Idle", LineNumber: 1, ActiveTool: 1, SpindleRPM: 0, TargetRPM: 0, SpindlePWM: f64Ptr(0.0), SpindleTempC: f64Ptr(23.0)},
		PostRunTelemetrySample{At: t0.Add(1 * time.Second), State: "Run", LineNumber: 2, ActiveTool: 1, SpindleRPM: 4000, TargetRPM: 8000, SpindlePWM: f64Ptr(0.90), SpindleTempC: f64Ptr(23.5)}, // spin-up spike
		PostRunTelemetrySample{At: t0.Add(2 * time.Second), State: "Run", LineNumber: 3, ActiveTool: 1, SpindleRPM: 8000, TargetRPM: 8000, SpindlePWM: f64Ptr(0.01), SpindleTempC: f64Ptr(24.0)}, // PWM <= 0.02 coasting
	)
	// False chatter while Idle (must be ignored).
	acs = append(acs, PostRunAcousticSample{At: t0, LineNumber: 1, ChatterIndex: 85.0, PeakChatterHz: 999.0})

	// Settled 8,000 RPM samples (after 10s spin-up settle) with baseline PWM ~0.46.
	for i := 0; i < 12; i++ {
		at := t0.Add(time.Duration(12+i) * time.Second)
		pwm := 0.46 + 0.005*float64(i%3)
		tel = append(tel, PostRunTelemetrySample{
			At:           at,
			State:        "Run",
			LineNumber:   10 + i,
			ActiveTool:   1,
			SpindleRPM:   8000,
			TargetRPM:    8000,
			SpindlePWM:   f64Ptr(pwm),
			BaselinePWM:  f64Ptr(0.46),
			DeltaPWM:     f64Ptr(pwm - 0.46),
			SpindleTempC: f64Ptr(25.0 + float64(i)*0.5),
			FeedMMMin:    500,
		})
	}
	// Transition to 12,000 RPM, allow 10s settle, then record settled cutting samples + real chatter around 2650 Hz.
	t12 := t0.Add(30 * time.Second)
	tel = append(tel, PostRunTelemetrySample{At: t12, State: "Run", LineNumber: 25, ActiveTool: 1, SpindleRPM: 9000, TargetRPM: 12000, SpindlePWM: f64Ptr(0.90)})
	for i := 0; i < 12; i++ {
		at := t12.Add(time.Duration(10+i) * time.Second)
		tel = append(tel, PostRunTelemetrySample{
			At:           at,
			State:        "Run",
			LineNumber:   30 + i,
			ActiveTool:   1,
			SpindleRPM:   12000,
			TargetRPM:    12000,
			SpindlePWM:   f64Ptr(0.76),
			BaselinePWM:  f64Ptr(0.70),
			DeltaPWM:     f64Ptr(0.06),
			SpindleTempC: f64Ptr(32.0 + float64(i)*0.5),
			FeedMMMin:    650,
		})
		if i < 6 {
			acs = append(acs, PostRunAcousticSample{
				At:            at,
				LineNumber:    30 + i,
				ChatterIndex:  48.0 + float64(i)*2.0,
				PeakChatterHz: 2630.0 + float64(i)*10.0,
			})
		}
	}

	rec := PostRunInput{
		JobID:         "job-1",
		JobName:       "bracket-op1",
		Material:      "aluminum_6061",
		MaxSpindlePWM: 0.90,
		Tools:         map[int]CutTool{1: tool1},
		Telemetry:     tel,
		Acoustics:     acs,
	}
	rep := PostRunReport{
		JobID:    "job-1",
		Material: "aluminum_6061",
		Summary: PostRunSummary{
			BaselinePWM: 0.70,
			StartTempC:  23.0,
			PeakTempC:   37.5,
		},
		Operations: []OpPostRunScorecard{
			{
				Name:                    "Op1_Pocket",
				Tool:                    1,
				ToolSignature:           sig1,
				CutSimMatchedSamples:    10,
				MatchedSamples:          12,
				EmpiricalLoadPctPerWatt: 0.65,
				ImpliedKc11Scale:        1.15,
			},
		},
	}

	fp := IdentifyMachineFingerprint([]PostRunInput{rec}, []PostRunReport{rep}, nil)
	if fp.RecordingCount != 1 {
		t.Fatalf("expected RecordingCount 1, got %d", fp.RecordingCount)
	}
	if fp.SampleCount != len(tel) {
		t.Fatalf("expected SampleCount %d, got %d", len(tel), fp.SampleCount)
	}

	// Check 8000 RPM and 12000 RPM bands fitted accurately.
	pwm8k := fp.ExpectedBasePWM(8000)
	if math.Abs(pwm8k-0.46) > 0.015 {
		t.Fatalf("expected 8000 RPM BasePWM near 0.46, got %.4f (curve=%+v)", pwm8k, fp.NoLoadPWMCurve)
	}
	pwm12k := fp.ExpectedBasePWM(12000)
	if math.Abs(pwm12k-0.70) > 0.015 {
		t.Fatalf("expected 12000 RPM BasePWM near 0.70, got %.4f (curve=%+v)", pwm12k, fp.NoLoadPWMCurve)
	}

	// Check chatter mode around 2655 Hz identified and Idle 999 Hz spike ignored.
	foundMode := false
	for _, m := range fp.StructuralModes {
		if math.Abs(m.FreqHz-999.0) < 100.0 {
			t.Fatalf("Idle acoustic spike 999 Hz leaked into StructuralModes: %+v", fp.StructuralModes)
		}
		if math.Abs(m.FreqHz-2655.0) <= 60.0 && m.Observations == 6 {
			foundMode = true
		}
	}
	if !foundMode {
		t.Fatalf("expected structural mode near 2655 Hz with 6 observations, got %+v", fp.StructuralModes)
	}

	// Check thermal & torque slope & tool wear.
	if fp.ObservedPeakTempC < 37.0 {
		t.Fatalf("expected ObservedPeakTempC >= 37.0, got %.1f", fp.ObservedPeakTempC)
	}
	if math.Abs(fp.TorqueSlopePWMPerW-0.0013) > 0.0002 {
		t.Fatalf("expected TorqueSlopePWMPerW near 0.0013 (0.65%%/W * 0.20 headroom), got %.6f", fp.TorqueSlopePWMPerW)
	}
	wear, ok := fp.ToolWear[sig1]
	if !ok {
		t.Fatalf("expected ToolWear entry for %s", sig1)
	}
	if wear.CuttingSeconds <= 10.0 || wear.WearFactor <= 1.0 || wear.AvgLoadDriftPct <= 0 {
		t.Fatalf("unexpected ToolWear state: %+v", wear)
	}

	// Blend a second recording with existing fingerprint and ensure counts & observations accumulate.
	fp2 := IdentifyMachineFingerprint([]PostRunInput{rec}, []PostRunReport{rep}, &fp)
	if fp2.RecordingCount != 2 {
		t.Fatalf("expected RecordingCount 2 after blending, got %d", fp2.RecordingCount)
	}
	if fp2.ToolWear[sig1].CuttingSeconds <= wear.CuttingSeconds {
		t.Fatalf("expected CuttingSeconds to accumulate: before=%.1f after=%.1f", wear.CuttingSeconds, fp2.ToolWear[sig1].CuttingSeconds)
	}
	if fp2.StructuralModes[0].Observations != 12 {
		t.Fatalf("expected blended mode Observations 12, got %d", fp2.StructuralModes[0].Observations)
	}
}

func TestComputeStabilityLobesStickoutAndDiameterPhysics(t *testing.T) {
	fp := DefaultMachineFingerprint()
	shortTool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, Flutes: 2, StickoutMM: 16.0, ToolMaterial: "carbide"}
	longTool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, Flutes: 2, StickoutMM: 30.0, ToolMaterial: "carbide"}
	stiffTool := CutTool{Number: 2, Kind: "endmill", DiameterMM: 6.0, Flutes: 2, StickoutMM: 20.0, ToolMaterial: "carbide"}

	repShort := ComputeStabilityLobes(fp, shortTool, "aluminum_6061", 6000, 15000, 250)
	repLong := ComputeStabilityLobes(fp, longTool, "aluminum_6061", 6000, 15000, 250)
	repStiff := ComputeStabilityLobes(fp, stiffTool, "aluminum_6061", 6000, 15000, 250)
	repDelrin := ComputeStabilityLobes(fp, shortTool, "delrin", 6000, 15000, 250)

	expectedPoints := int((15000-6000)/250) + 1
	if len(repShort.Points) != expectedPoints {
		t.Fatalf("expected %d lobe points, got %d", expectedPoints, len(repShort.Points))
	}
	if repShort.RecommendedRPM < 6000 || repShort.RecommendedRPM > 15000 {
		t.Fatalf("RecommendedRPM out of range: %v", repShort.RecommendedRPM)
	}
	if repShort.RecommendedDOCMM <= 0 || !strings.Contains(repShort.Advice, "T1") {
		t.Fatalf("unexpected recommendation/advice: doc=%v advice=%q", repShort.RecommendedDOCMM, repShort.Advice)
	}

	// Confirm genuine lobe modulation across RPMs (peaks vs valleys).
	minDOC, maxDOC := math.Inf(1), 0.0
	for _, pt := range repShort.Points {
		if pt.MaxStableDOCMM < minDOC {
			minDOC = pt.MaxStableDOCMM
		}
		if pt.MaxStableDOCMM > maxDOC {
			maxDOC = pt.MaxStableDOCMM
		}
	}
	if maxDOC <= minDOC*1.15 {
		t.Fatalf("expected distinct stability lobe peaks/valleys, got min=%.3f max=%.3f", minDOC, maxDOC)
	}

	// Verify stickout^3 physics: 30 mm stickout must have strictly lower stable DOC than 16 mm stickout.
	if repLong.RecommendedDOCMM >= repShort.RecommendedDOCMM*0.65 {
		t.Fatalf("expected 30mm stickout stable DOC (%.3f) much lower than 16mm stickout (%.3f)", repLong.RecommendedDOCMM, repShort.RecommendedDOCMM)
	}
	// Verify diameter^4 physics: 6 mm endmill must have higher stable DOC than 3.175 mm endmill.
	if repStiff.RecommendedDOCMM <= repLong.RecommendedDOCMM {
		t.Fatalf("expected 6mm endmill stable DOC (%.3f) > 3.175mm long endmill (%.3f)", repStiff.RecommendedDOCMM, repLong.RecommendedDOCMM)
	}
	// Verify softer material allows deeper stable cut.
	if repDelrin.RecommendedDOCMM <= repShort.RecommendedDOCMM {
		t.Fatalf("expected delrin stable DOC (%.3f) > aluminum_6061 (%.3f)", repDelrin.RecommendedDOCMM, repShort.RecommendedDOCMM)
	}
	// Verify default stability-lobe range stays at or below Carvera Air's 13,000 RPM ceiling.
	repDefault := ComputeStabilityLobes(fp, shortTool, "aluminum_6061", 0, 0, 0)
	if repDefault.RPMMax > 13000 || repDefault.RecommendedRPM > 13000 {
		t.Fatalf("expected default stability lobes <= 13000 RPM, got max=%.0f recommended=%.0f", repDefault.RPMMax, repDefault.RecommendedRPM)
	}
}

func TestComputeStabilityLobesWithCalibrationsAppliesKc11AndAvoidChatterHz(t *testing.T) {
	fp := DefaultMachineFingerprint()
	tool := CutTool{Number: 32, Kind: "chamfer", DiameterMM: 3.175, Flutes: 2, StickoutMM: 19.0, TipAngleDeg: 90, ToolMaterial: "carbide"}
	base := ComputeStabilityLobes(fp, tool, "aluminum_6061", 6000, 15000, 250)

	// Pick a frequency that the baseline RecommendedRPM directly excites (an integer harmonic of its tooth-passing freq).
	baseToothHz := base.RecommendedRPM * float64(tool.Flutes) / 60.0
	avoidHz := math.Round(baseToothHz * 6.0) // exact 6th tooth-pass harmonic of baseline RPM
	if avoidHz < 1200 {
		avoidHz = math.Round(baseToothHz * 10.0)
	}

	cals := []CuttingCalibration{
		{
			ID:                  CalibrationKey("aluminum_6061", ToolSignature(tool)),
			Material:            "aluminum_6061",
			ToolSignature:       ToolSignature(tool),
			ToolFamily:          ToolFamilySignature(tool),
			ReferenceStickoutMM: 19.0,
			Kc11Scale:           0.72,
			AvoidChatterHz:      []float64{avoidHz},
		},
	}

	calRep := ComputeStabilityLobesWithCalibrations(fp, tool, "aluminum_6061", 6000, 15000, 250, cals)

	// 1. RecommendedRPM must steer clear of the ±8% tooth-passing harmonic band around avoidHz.
	calToothHz := calRep.RecommendedRPM * float64(tool.Flutes) / 60.0
	harm := math.Round(avoidHz / calToothHz)
	if harm < 1 {
		harm = 1
	}
	if rel := math.Abs(avoidHz-harm*calToothHz) / avoidHz; rel <= 0.08 {
		t.Fatalf("expected calibrated RecommendedRPM %.0f to avoid %.0f Hz (±8%%), got harmonic %.0f×%.1f Hz (rel=%.3f)",
			calRep.RecommendedRPM, avoidHz, harm, calToothHz, rel)
	}

	// 2. Lower Kc11Scale (0.72) must raise average stable DOC when no new avoid mode is added.
	kcOnly := []CuttingCalibration{
		{
			ID:                  CalibrationKey("aluminum_6061", ToolSignature(tool)),
			Material:            "aluminum_6061",
			ToolSignature:       ToolSignature(tool),
			ToolFamily:          ToolFamilySignature(tool),
			ReferenceStickoutMM: 19.0,
			Kc11Scale:           0.72,
		},
	}
	kcRep := ComputeStabilityLobesWithCalibrations(fp, tool, "aluminum_6061", 6000, 15000, 250, kcOnly)
	var baseAvg, kcAvg float64
	for i := range base.Points {
		baseAvg += base.Points[i].MaxStableDOCMM
		kcAvg += kcRep.Points[i].MaxStableDOCMM
	}
	if kcAvg <= baseAvg*1.15 {
		t.Fatalf("expected Kc11Scale=0.72 to raise mean stable DOC significantly, got base=%.3f kc=%.3f",
			baseAvg/float64(len(base.Points)), kcAvg/float64(len(kcRep.Points)))
	}
}

func TestPredictVirtualFAIDeterministicAndPhysicsDriven(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	// Program with heavy slot near (0,0,-2) so deflection is substantial around the bore feature.
	prog := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-12 Y0 Z5
G1 Z-2.0 F100
G1 X12 Y0 F750
G2 X12 Y0 I-6 J0 F750
G0 Z5
M5
M30
`)
	longTool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, Flutes: 2, StickoutMM: 28.0, ToolMaterial: "carbide"}
	opts := CutSimOptions{
		Material: "aluminum_6061",
		Tools:    map[int]CutTool{1: longTool},
	}
	fp := DefaultMachineFingerprint()
	fp.ObservedPeakTempC = 38.0

	features := []VirtualFAIFeature{
		{Name: "Main Bore", Kind: "bore", NominalMM: 12.0, TolerancePlusMM: 0.05, ToleranceMinusMM: 0.05, Position: Vec3{0, 0, -2}},
		{Name: "Outer Boss", Kind: "boss", NominalMM: 25.0, TolerancePlusMM: 0.10, ToleranceMinusMM: 0.10, Position: Vec3{0, 0, -2}},
		{Name: "Top Height", Kind: "height", NominalMM: 18.0, TolerancePlusMM: 0.05, ToleranceMinusMM: 0.05, Position: Vec3{0, 0, -2}},
		{Name: "Op2 Flip Bore", Kind: "bore", NominalMM: 12.0, TolerancePlusMM: 0.05, ToleranceMinusMM: 0.05, Position: Vec3{0, 0, -2}, Op2Flip: true},
	}

	rep1, err := PredictVirtualFAI(setup, prog, opts, fp, features, 200)
	if err != nil {
		t.Fatalf("PredictVirtualFAI failed: %v", err)
	}
	rep2, err := PredictVirtualFAI(setup, prog, opts, fp, features, 200)
	if err != nil {
		t.Fatalf("second PredictVirtualFAI failed: %v", err)
	}

	// Deterministic seed must yield identical statistics.
	if rep1.OverallPassProbabilityPct != rep2.OverallPassProbabilityPct {
		t.Fatalf("non-deterministic OverallPassProbabilityPct: %v vs %v", rep1.OverallPassProbabilityPct, rep2.OverallPassProbabilityPct)
	}
	for i := range rep1.Features {
		if rep1.Features[i] != rep2.Features[i] {
			t.Fatalf("feature %d non-deterministic: %+v vs %+v", i, rep1.Features[i], rep2.Features[i])
		}
	}

	bore := rep1.Features[0]
	boss := rep1.Features[1]
	height := rep1.Features[2]
	flipBore := rep1.Features[3]

	// High-deflection cutter makes bores undersized and bosses oversized.
	if bore.PredictedMeanMM >= bore.NominalMM {
		t.Fatalf("expected deflected bore to measure undersized (< %.3f), got %.4f (localDefl=%.4f)", bore.NominalMM, bore.PredictedMeanMM, bore.LocalDeflectionMM)
	}
	if boss.PredictedMeanMM <= boss.NominalMM {
		t.Fatalf("expected deflected boss to measure oversized (> %.3f), got %.4f", boss.NominalMM, boss.PredictedMeanMM)
	}
	if bore.DominantErrorSource != "deflection" {
		t.Fatalf("expected deflection to dominate long-stickout bore error, got %q", bore.DominantErrorSource)
	}
	if height.DominantErrorSource != "thermal" && height.DominantErrorSource != "probe_datum" {
		t.Fatalf("expected thermal or probe_datum to dominate Z height error, got %q", height.DominantErrorSource)
	}
	if bore.CI95LowMM >= bore.CI95HighMM {
		t.Fatalf("invalid 95%% CI: [%.4f, %.4f]", bore.CI95LowMM, bore.CI95HighMM)
	}

	// On a realistic finishing cut (low deflection), Op2Flip bore-center datum transfer
	// must measurably increase predicted standard deviation.
	finishProg := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-6 Y0 Z5
G1 Z-0.4 F80
G1 X6 Y0 F300
G0 Z5
M5
M30
`)
	stiffTool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, Flutes: 2, StickoutMM: 16.0, ToolMaterial: "carbide"}
	finishOpts := CutSimOptions{Material: "aluminum_6061", Tools: map[int]CutTool{1: stiffTool}}
	flipFeats := []VirtualFAIFeature{
		{Name: "Op1 Bore", Kind: "bore", NominalMM: 12.0, TolerancePlusMM: 0.05, ToleranceMinusMM: 0.05, Position: Vec3{0, 0, -0.4}, Op2Flip: false},
		{Name: "Op2 Flip Bore", Kind: "bore", NominalMM: 12.0, TolerancePlusMM: 0.05, ToleranceMinusMM: 0.05, Position: Vec3{0, 0, -0.4}, Op2Flip: true},
	}
	flipRep, err := PredictVirtualFAI(setup, finishProg, finishOpts, fp, flipFeats, 400)
	if err != nil {
		t.Fatalf("PredictVirtualFAI flip comparison failed: %v", err)
	}
	if flipRep.Features[1].PredictedStdMM <= flipRep.Features[0].PredictedStdMM {
		t.Fatalf("expected Op2Flip bore std (%.4f) > single-op bore std (%.4f)", flipRep.Features[1].PredictedStdMM, flipRep.Features[0].PredictedStdMM)
	}
	_ = flipBore

	// Verify trial count clamping (10 -> 50, 999 -> 500).
	clampedLo, err := PredictVirtualFAI(setup, prog, opts, fp, features[:1], 10)
	if err != nil || clampedLo.Trials != 50 {
		t.Fatalf("expected trials clamped to 50, got %d (err=%v)", clampedLo.Trials, err)
	}
	clampedHi, err := PredictVirtualFAI(setup, prog, opts, fp, features[:1], 999)
	if err != nil || clampedHi.Trials != 500 {
		t.Fatalf("expected trials clamped to 500, got %d (err=%v)", clampedHi.Trials, err)
	}
}

func TestIdentifyMachineFingerprintIgnoresRingdownPoisonedBaseline(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	var tel []PostRunTelemetrySample
	// Reproduces real Carvera Air Op 2 Stage 2C spin-up ring-down at S11000:
	// RPM overshoots to 12152, PID brakes PWM down to 0.622 at t+5s (poisoning legacy
	// BaselinePWM=0.622), then settles to true steady free-spin air PWM 0.640.
	ringdown := []struct {
		sec int
		rpm float64
		pwm float64
	}{
		{0, 0, 0.220},
		{1, 3500, 0.900},
		{2, 8995, 0.896},
		{3, 11577, 0.805},
		{4, 12152, 0.698},
		{5, 11234, 0.622}, // PID braking trough that poisoned legacy running-min baseline
		{6, 11017, 0.627},
		{7, 10949, 0.635},
		{8, 10962, 0.639},
	}
	for i, s := range ringdown {
		tel = append(tel, PostRunTelemetrySample{
			At:          t0.Add(time.Duration(s.sec) * time.Second),
			State:       "Run",
			LineNumber:  10 + i,
			SpindleRPM:  s.rpm,
			TargetRPM:   11000,
			SpindlePWM:  f64Ptr(s.pwm),
			BaselinePWM: f64Ptr(0.622),
			FeedMMMin:   720,
		})
	}
	// Steady settled air + 0.05 mm skim samples at true free-spin 0.640 (with poisoned BaselinePWM=0.622).
	for i := 0; i < 20; i++ {
		tel = append(tel, PostRunTelemetrySample{
			At:          t0.Add(time.Duration(10+i) * time.Second),
			State:       "Run",
			LineNumber:  30 + i,
			SpindleRPM:  11000,
			TargetRPM:   11000,
			SpindlePWM:  f64Ptr(0.640),
			BaselinePWM: f64Ptr(0.622),
			FeedMMMin:   720,
		})
	}

	fp := IdentifyMachineFingerprint([]PostRunInput{{
		JobID:         "op2-stage2c-ringdown",
		Material:      "aluminum_6061",
		MaxSpindlePWM: 0.90,
		Telemetry:     tel,
	}}, nil, nil)

	got11k := fp.ExpectedBasePWM(11000)
	if math.Abs(got11k-0.640) > 0.004 {
		t.Fatalf("expected true-air 11000 RPM BasePWM near 0.640 (ignoring 0.622 ringdown trough), got %.4f", got11k)
	}
}
