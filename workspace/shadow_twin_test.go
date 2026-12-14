package workspace

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func shadowTestProgramAndTwin(t *testing.T) (*LiveShadowTwin, int) {
	t.Helper()
	setup := testSimSetup(80, 60, 20)
	// Line 6 is a moderate aluminum slot cut (~45% expected spindle load) so both
	// chip-packing overload (~98%) and broken-tool air-cut (0%) stand out cleanly.
	prog := []byte(`G21 G90 G17 G54
T1 M6
S12000 M3
G0 X-15 Y0 Z5
G1 Z-0.9 F100
G1 X15 Y0 F650
G1 X15 Y10 F650
G0 Z5
M5
M30
`)
	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 3.175, Flutes: 2, StickoutMM: 20.0, ToolMaterial: "carbide"}
	fp := DefaultMachineFingerprint()
	twin, err := NewLiveShadowTwin("job-shadow-1", setup, prog, CutSimOptions{
		Material: "aluminum_6061",
		Tools:    map[int]CutTool{1: tool},
	}, fp)
	if err != nil {
		t.Fatalf("NewLiveShadowTwin failed: %v", err)
	}
	return twin, 6
}

func TestLiveShadowTwinInSyncAndMonotonicIPS(t *testing.T) {
	twin, cutLine := shadowTestProgramAndTwin(t)

	exp100 := twin.ExpectedLoadPct(cutLine, 12000, 100)
	exp150 := twin.ExpectedLoadPct(cutLine, 12000, 150)
	expPower := twin.ExpectedPowerW(cutLine, 12000, 100)
	if exp100 < 15.0 || expPower < 30.0 {
		t.Fatalf("expected substantial cutting prediction on line %d, got load=%.1f%% power=%.1fW", cutLine, exp100, expPower)
	}
	if exp150 <= exp100 {
		t.Fatalf("expected 150%% feed override load (%.1f%%) > 100%% load (%.1f%%)", exp150, exp100)
	}

	t0 := time.Now().UTC()
	var st ShadowStatus
	// First 2 settled samples within ±3% of target RPM warm up speed settling;
	// the 3rd consecutive settled sample latches reachedSpeed and begins scoring.
	for i := 0; i < 2; i++ {
		exp := twin.ExpectedLoadPct(5, 12000, 100)
		st = twin.Observe(ShadowObservation{
			At:              t0.Add(time.Duration(i) * 500 * time.Millisecond),
			State:           "Run",
			LineNumber:      5,
			ActiveTool:      1,
			SpindleRPM:      12000,
			TargetRPM:       12000,
			SpindleLoadPct:  f64Ptr(exp),
			AcousticRPM:     11990,
			FeedMMMin:       700,
			FeedOverridePct: 100,
		})
		if st.SamplesObserved != 0 {
			t.Fatalf("expected 0 scored samples before 3 consecutive settled samples (i=%d), got %+v", i, st)
		}
	}
	for i, ln := range []int{5, 6, 7} {
		exp := twin.ExpectedLoadPct(ln, 12000, 100)
		st = twin.Observe(ShadowObservation{
			At:              t0.Add(time.Duration(i+2) * time.Second),
			State:           "Run",
			LineNumber:      ln,
			ActiveTool:      1,
			SpindleRPM:      12000,
			TargetRPM:       12000,
			SpindleLoadPct:  f64Ptr(exp + 1.5),
			AcousticRPM:     11980,
			FeedMMMin:       700,
			FeedOverridePct: 100,
		})
	}
	if !st.Active || st.Status != "in_sync" {
		t.Fatalf("expected active in_sync status, got %+v", st)
	}
	if st.LastCompletedLine != 7 {
		t.Fatalf("expected LastCompletedLine=7, got %d", st.LastCompletedLine)
	}
	if st.SamplesObserved != 3 || st.AnomalyCount != 0 {
		t.Fatalf("expected 3 samples and 0 anomalies, got %+v", st)
	}

	// Lower line number or Idle state must never regress LastCompletedLine.
	stIdle := twin.Observe(ShadowObservation{
		At:         t0.Add(5 * time.Second),
		State:      "Idle",
		LineNumber: 2,
	})
	if stIdle.LastCompletedLine != 7 {
		t.Fatalf("LastCompletedLine regressed from 7 to %d", stIdle.LastCompletedLine)
	}
	if stIdle.Active || stIdle.Status != "idle" {
		t.Fatalf("expected inactive idle status on Idle frame, got %+v", stIdle)
	}

	// Verify JSON serialization for GET /twin/shadow.
	if _, err := json.Marshal(stIdle); err != nil {
		t.Fatalf("ShadowStatus json.Marshal failed: %v", err)
	}
}

func TestLiveShadowTwinDetectsAllThreeAnomalyCauses(t *testing.T) {
	t0 := time.Now().UTC()

	// 1. Unexpected high load (chip packing / dull tool) — must require >= 3 consecutive >= 3 sigma samples.
	t.Run("high_load_and_single_spike_rejection", func(t *testing.T) {
		twin, cutLine := shadowTestProgramAndTwin(t)
		exp := twin.ExpectedLoadPct(cutLine, 12000, 100)

		// Establish calm baseline.
		for i := 0; i < 3; i++ {
			twin.Observe(ShadowObservation{
				At: t0.Add(time.Duration(i) * time.Second), State: "Run", LineNumber: cutLine,
				SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: f64Ptr(exp), FeedOverridePct: 100,
			})
		}
		// Single spike must NOT trigger divergent.
		st1 := twin.Observe(ShadowObservation{
			At: t0.Add(4 * time.Second), State: "Run", LineNumber: cutLine,
			SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: f64Ptr(98.0), FeedOverridePct: 100,
		})
		if st1.Status == "divergent" {
			t.Fatalf("single spike should not trigger divergent: %+v", st1)
		}
		// Recover to normal.
		twin.Observe(ShadowObservation{
			At: t0.Add(5 * time.Second), State: "Run", LineNumber: cutLine,
			SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: f64Ptr(exp), FeedOverridePct: 100,
		})

		// Now sustain 3 consecutive high-load samples (using raw SpindlePWM near ceiling).
		var st ShadowStatus
		for i := 0; i < 3; i++ {
			st = twin.Observe(ShadowObservation{
				At: t0.Add(time.Duration(6+i) * time.Second), State: "Run", LineNumber: cutLine,
				SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: f64Ptr(0.895), FeedOverridePct: 100,
			})
		}
		if st.Status != "divergent" || st.AnomalyReason != "unexpected_high_load_chip_pack_or_dull_tool" {
			t.Fatalf("expected divergent high-load anomaly, got %+v", st)
		}
		if st.AnomalyCount != 1 {
			t.Fatalf("expected AnomalyCount=1 on 3rd sustained sample, got %d", st.AnomalyCount)
		}
	})

	// 2. Unexpected air cut (broken or short tool) on a heavy cutting line.
	t.Run("unexpected_air_cut", func(t *testing.T) {
		twin, cutLine := shadowTestProgramAndTwin(t)
		var st ShadowStatus
		// 2 warm-up settled samples + 3 scored divergent air-cut samples.
		for i := 0; i < 5; i++ {
			st = twin.Observe(ShadowObservation{
				At: t0.Add(time.Duration(i) * time.Second), State: "Run", LineNumber: cutLine,
				SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: f64Ptr(0.0), FeedOverridePct: 100,
			})
		}
		if st.Status != "divergent" || st.AnomalyReason != "unexpected_air_cut_broken_or_short_tool" {
			t.Fatalf("expected divergent air-cut anomaly, got %+v", st)
		}
	})

	// 3. Acoustic RPM bogging despite nominal PWM load.
	t.Run("acoustic_rpm_bogging", func(t *testing.T) {
		twin, cutLine := shadowTestProgramAndTwin(t)
		exp := twin.ExpectedLoadPct(cutLine, 12000, 100)
		var st ShadowStatus
		// 2 warm-up settled samples + 3 scored acoustic bogging samples.
		for i := 0; i < 5; i++ {
			st = twin.Observe(ShadowObservation{
				At: t0.Add(time.Duration(i) * time.Second), State: "Run", LineNumber: cutLine,
				SpindleRPM: 12000, TargetRPM: 12000, SpindleLoadPct: f64Ptr(exp),
				AcousticRPM: 9600, FeedOverridePct: 100,
			})
		}
		if st.Status != "divergent" || st.AnomalyReason != "acoustic_rpm_bogging" {
			t.Fatalf("expected divergent acoustic_rpm_bogging anomaly, got %+v", st)
		}
	})
}

func TestLiveShadowTwinIgnoresUnpoweredSpindleAndConcurrentSafe(t *testing.T) {
	twin, cutLine := shadowTestProgramAndTwin(t)
	t0 := time.Now().UTC()

	// Unpowered spindle (PWM <= 0.02) and low RPM (< 1000) must be ignored.
	for i := 0; i < 5; i++ {
		st := twin.Observe(ShadowObservation{
			At: t0.Add(time.Duration(i) * time.Second), State: "Run", LineNumber: cutLine,
			SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: f64Ptr(0.01), SpindleLoadPct: f64Ptr(99.0),
		})
		if st.SamplesObserved != 0 || st.AnomalyCount != 0 {
			t.Fatalf("unpowered spindle sample should be ignored, got %+v", st)
		}
		stLow := twin.Observe(ShadowObservation{
			At: t0.Add(time.Duration(i) * time.Second), State: "Run", LineNumber: cutLine,
			SpindleRPM: 400, TargetRPM: 12000, SpindleLoadPct: f64Ptr(99.0),
		})
		if stLow.SamplesObserved != 0 || stLow.AnomalyCount != 0 {
			t.Fatalf("low RPM sample should be ignored, got %+v", stLow)
		}
	}

	// Concurrent stress test under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				twin.Observe(ShadowObservation{
					At:              t0.Add(time.Duration(i) * time.Millisecond),
					State:           "Run",
					LineNumber:      cutLine + (i % 2),
					SpindleRPM:      12000,
					TargetRPM:       12000,
					SpindleLoadPct:  f64Ptr(35.0),
					FeedOverridePct: 100,
				})
				_ = twin.Status()
				_ = twin.ExpectedLoadPct(cutLine, 12000, 100)
				_ = twin.ExpectedPowerW(cutLine, 12000, 100)
			}
		}(g)
	}
	wg.Wait()

	final := twin.Deactivate()
	// 400 samples total: first 2 settle reachedSpeed (3rd latches and scores), leaving 398 scored samples.
	if final.Active || final.Status != "idle" || final.SamplesObserved != 398 {
		t.Fatalf("unexpected final status after concurrent stress: %+v", final)
	}
}

func TestLiveShadowTwinIgnoresBLDCSpinupSurge(t *testing.T) {
	twin, cutLine := shadowTestProgramAndTwin(t)
	t0 := time.Now().UTC()

	// Simulate Carvera Air BLDC spin-up: RPM ramping toward 12000 while PWM is pegged at 0.90 and SpindleLoadPct is nil.
	for i, rpm := range []float64{3800, 7200, 10268, 11400, 11900} {
		st := twin.Observe(ShadowObservation{
			At:          t0.Add(time.Duration(i) * 200 * time.Millisecond),
			State:       "Run",
			LineNumber:  cutLine,
			SpindleRPM:  rpm,
			TargetRPM:   12000,
			SpindlePWM:  f64Ptr(0.90),
			FeedMMMin:   0,
		})
		if st.Status != "idle" || st.AnomalyCount != 0 || st.SamplesObserved != 0 {
			t.Fatalf("spin-up sample %d (rpm=%.0f) should stay armed/idle without divergence, got %+v", i, rpm, st)
		}
	}

	// Require 3 consecutive settled samples within ±3% of target RPM before latching reachedSpeed.
	expLoad := twin.ExpectedLoadPct(cutLine, 12000, 100)
	for i := 0; i < 2; i++ {
		st := twin.Observe(ShadowObservation{
			At:              t0.Add(time.Duration(2+i) * time.Second),
			State:           "Run",
			LineNumber:      cutLine,
			SpindleRPM:      12000,
			TargetRPM:       12000,
			SpindlePWM:      f64Ptr(0.71),
			SpindleLoadPct:  f64Ptr(expLoad),
			FeedOverridePct: 100,
		})
		if st.SamplesObserved != 0 {
			t.Fatalf("expected 0 scored samples before 3rd consecutive settled sample (i=%d), got %+v", i, st)
		}
	}
	st := twin.Observe(ShadowObservation{
		At:              t0.Add(4 * time.Second),
		State:           "Run",
		LineNumber:      cutLine,
		SpindleRPM:      12000,
		TargetRPM:       12000,
		SpindlePWM:      f64Ptr(0.71),
		SpindleLoadPct:  f64Ptr(expLoad),
		FeedOverridePct: 100,
	})
	if st.Status != "in_sync" || st.SamplesObserved != 1 {
		t.Fatalf("expected 3rd consecutive settled sample to enter in_sync, got %+v", st)
	}
}

func TestLiveShadowTwinSuppressesStaleStockOrNonG54AirCutAt100PctExpectedLoad(t *testing.T) {
	setup := testSimSetup(80, 60, 20)
	// Heavy G55 program whose CutSim expected load saturates at 100% against un-updated stock.
	prog := []byte(`G21 G90 G17 G55
T1 M6
S12000 M3
G0 X-15 Y0 Z5
G1 Z-4.0 F200
G1 X15 Y0 F900
G0 Z5
M5
M30
`)
	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 6.35, Flutes: 3, StickoutMM: 20.0, ToolMaterial: "carbide"}
	twin, err := NewLiveShadowTwin("job-g55-skim", setup, prog, CutSimOptions{
		Material: "aluminum_6061",
		Tools:    map[int]CutTool{1: tool},
	}, DefaultMachineFingerprint())
	if err != nil {
		t.Fatalf("NewLiveShadowTwin failed: %v", err)
	}
	if exp := twin.ExpectedLoadPct(6, 12000, 100); exp < 99.0 {
		t.Fatalf("expected saturated >=99%% CutSim load on stale-stock test line, got %.1f%%", exp)
	}

	t0 := time.Now().UTC()
	var st ShadowStatus
	for i := 0; i < 8; i++ {
		st = twin.Observe(ShadowObservation{
			At:              t0.Add(time.Duration(i) * time.Second),
			State:           "Run",
			LineNumber:      6,
			ActiveTool:      1,
			SpindleRPM:      12000,
			TargetRPM:       12000,
			SpindleLoadPct:  f64Ptr(1.5),
			FeedMMMin:       900,
			FeedOverridePct: 100,
		})
	}
	if st.Status == "divergent" || st.AnomalyCount != 0 {
		t.Fatalf("expected G55 stale-stock 100%% expected load not to trigger false air-cut divergence, got %+v", st)
	}
}

func TestLiveShadowTwinIgnoresSharpToolLighterThanModel(t *testing.T) {
	twin, cutLine := shadowTestProgramAndTwin(t)
	t0 := time.Now().UTC()

	// Cutting metal at 10% load when default kc11 predicted ~45% is a sharp cutter,
	// not a broken tool / air cut (which sits near 0–3.5%).
	var st ShadowStatus
	for i := 0; i < 6; i++ {
		st = twin.Observe(ShadowObservation{
			At:              t0.Add(time.Duration(i) * time.Second),
			State:           "Run",
			LineNumber:      cutLine,
			SpindleRPM:      12000,
			TargetRPM:       12000,
			SpindleLoadPct:  f64Ptr(10.0),
			AcousticRPM:     12000,
			FeedOverridePct: 100,
		})
	}
	if st.Status != "in_sync" || st.AnomalyCount != 0 {
		t.Fatalf("expected 10%% active cutting load to remain in_sync without air-cut anomaly, got %+v", st)
	}
}

func TestLiveShadowTwinIgnoresHighRateBLDCOvershootAfterToolChange(t *testing.T) {
	twin, cutLine := shadowTestProgramAndTwin(t)
	t0 := time.Now().UTC()

	// Simulate 10 Hz Carvera Air BLDC spin-up after M6 T32: accelerates through
	// target RPM (12500) in 0.7 s, overshoots to 13350 while PWM decays 0.90 -> 0.79,
	// then settles at 12500 RPM / 12.8% load. Must stay clean with 0 divergence.
	steps := []struct {
		ms   int
		rpm  float64
		pwm  float64
		load float64
	}{
		{0, 9600, 0.900, 95},
		{100, 10200, 0.900, 95},
		{200, 10800, 0.900, 95},
		{300, 11400, 0.897, 94},
		{400, 11900, 0.889, 92},
		{500, 12180, 0.874, 86.7},
		{600, 12315, 0.874, 86.7},
		{700, 12490, 0.865, 82.1},
		{800, 12660, 0.855, 76.9},
		{900, 12850, 0.844, 71.3},
		{1000, 13020, 0.833, 65.6},
		{1100, 13200, 0.807, 52.3},
		{1200, 13350, 0.792, 44.6},
		{2500, 12500, 0.730, 12.8},
		{3500, 12500, 0.730, 12.8},
		{4600, 12500, 0.730, 12.8},
	}
	for _, s := range steps {
		st := twin.Observe(ShadowObservation{
			At:              t0.Add(time.Duration(s.ms) * time.Millisecond),
			State:           "Run",
			LineNumber:      cutLine,
			ActiveTool:      32,
			SpindleRPM:      s.rpm,
			TargetRPM:       12500,
			SpindlePWM:      f64Ptr(s.pwm),
			SpindleLoadPct:  f64Ptr(s.load),
			FeedMMMin:       480,
			FeedOverridePct: 100,
		})
		if st.Status == "divergent" || st.AnomalyCount != 0 {
			t.Fatalf("unexpected divergence during 10 Hz BLDC spin-up overshoot at +%dms: %+v", s.ms, st)
		}
	}
}
