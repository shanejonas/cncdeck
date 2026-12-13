package carvera

import (
	"context"
	"testing"
	"time"

	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestHardwareQuirkBlockDiagnoseDuringRunDoesNotDropSession(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{
		JobDuration:            1500 * time.Millisecond,
		BlockDiagnoseDuringJob: true,
	})
	if _, err := c.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       0,
		PauseDuringToolChange: true,
		PowerPercent:          100,
	}); err != nil {
		t.Fatal(err)
	}

	genBefore := c.Status().Generation
	job := prepared(t, c)
	op, err := c.StartJob(ctx, job.ID, "block-diag-run")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, job.ID, "running")

	// Live EXT toggle during Run must not call console "diagnose" and must not drop TCP.
	st, err := c.SetEXTLive(ctx, true)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("SetEXTLive(true) during Run with BlockDiagnoseDuringJob failed: %+v err=%v", st, err)
	}
	if got := c.Status().Generation; got != genBefore {
		t.Fatalf("expected session generation %d to remain intact during Run, got %d", genBefore, got)
	}
	until(t, c, op.ID, "completed")
	if got := c.Status().Generation; got != genBefore {
		t.Fatalf("expected session generation %d to remain intact through completion, got %d", genBefore, got)
	}
}

func TestHardwareQuirkClearAlarmFallsBackToM999(t *testing.T) {
	ctx := context.Background()
	c, _ := openMachiningController(t, simulator.Faults{
		HaltRequiresM999: true,
	})
	setupProfile(t, c)

	if _, err := c.Control(ctx, "halt"); err != nil {
		t.Fatalf("halt failed: %v", err)
	}
	st, err := c.Refresh(ctx)
	if err != nil || st.Report.State != "Alarm" {
		t.Fatalf("expected Alarm state, got %+v err=%v", st, err)
	}

	rec, err := c.Manual(ctx, "clear-alarm", ManualRequest{Confirmed: true}, "clear-m999-fallback")
	if err != nil {
		t.Fatalf("Manual clear-alarm failed: %v", err)
	}
	until(t, c, rec.ID, "completed")
	st, err = c.Refresh(ctx)
	if err != nil || st.Report.State != "Idle" {
		t.Fatalf("expected Idle after $X -> M999 fallback, got %+v err=%v", st, err)
	}
}

func TestWatchdogIgnoresRetainedTargetRPMWhenSpindleOffAndThrottlesParkedFlightSamples(t *testing.T) {
	c := machine(t, simulator.Faults{})
	c.BeginFlightRecording("job-quirks", "quirks.nc")

	base := time.Now().UTC().Add(-2 * time.Hour)
	zeroPWM := 0.0
	spinupPWM := 0.90
	cutPWM := 0.71
	basePWM := 0.70

	// 1. Simulate Carvera M5 retract/M490.2 moves: State="Run", retained TargetRPM=11000, SpindleRPM=0, PWM=0.000.
	for i := 0; i < 10; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At:         base.Add(time.Duration(i) * time.Second),
			State:      "Run",
			TargetRPM:  11000,
			SpindleRPM: 0,
			SpindlePWM: &zeroPWM,
		})
	}
	if alerts := c.RecentWatchdogAlerts(); len(alerts) != 0 {
		t.Fatalf("expected 0 false rpm_droop alerts when PWM=0 (M5 off), got %+v", alerts)
	}

	// 2. Spin-up ramp with PWM=0.90 surge must NOT pollute steady-state PeakPWM.
	c.RecordTelemetrySample(TelemetrySample{
		At:         base.Add(11 * time.Second),
		State:      "Run",
		TargetRPM:  12000,
		SpindleRPM: 4000,
		SpindlePWM: &spinupPWM,
	})
	c.RecordTelemetrySample(TelemetrySample{
		At:         base.Add(12 * time.Second),
		State:      "Run",
		TargetRPM:  12000,
		SpindleRPM: 12000,
		SpindlePWM: &basePWM,
	})
	c.RecordTelemetrySample(TelemetrySample{
		At:         base.Add(13 * time.Second),
		State:      "Run",
		TargetRPM:  12000,
		SpindleRPM: 12000,
		SpindlePWM: &cutPWM,
	})

	// 3. Simulate 100 rapid parked Tool samples over 10 seconds -> only 1 parked sample should be stored.
	for i := 0; i < 100; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At:         base.Add(20*time.Second + time.Duration(i)*100*time.Millisecond),
			State:      "Tool",
			TargetRPM:  12000,
			SpindleRPM: 0,
			SpindlePWM: &zeroPWM,
		})
	}

	rec, err := c.FinishFlightRecording("job-quirks")
	if err != nil {
		t.Fatalf("FinishFlightRecording failed: %v", err)
	}
	if rec.PeakPWM > 0.75 {
		t.Fatalf("expected spin-up PWM=0.90 surge excluded from PeakPWM, got %.3f", rec.PeakPWM)
	}
	toolSamples := 0
	for _, s := range rec.Samples {
		if s.State == "Tool" {
			toolSamples++
		}
	}
	if toolSamples > 2 {
		t.Fatalf("expected parked Tool samples to be throttled (<=2), got %d", toolSamples)
	}
}

func TestParseGCodeOperationsPrefersOperationHeaderOverToolComment(t *testing.T) {
	prog := `
(Makera Carvera Air CNCdeck)
G21 G90 G17 G54
(OPERATION: Op1_Chamfer_Outer - 2D CHAMFER - G54)
(T32 T32 _ Monster 1/8 in 2F 90deg Chamfer Mi - CHAMFER MILL D3.175)
M6 T32
G0 Z15
G1 X10 Y10 Z-2 F400
(OPERATION: Op1_Thread_M3 - THREAD - G54)
(T50 T50 _ Makera M3 Threadmill d2.42x9mm - SINGLE-FORM THREAD MILL D2.42)
M6 T50
G0 Z15
G1 X-19 Y-26 Z-9 F200
M30
`
	ops := workspace.ParseGCodeOperations([]byte(prog))
	if len(ops) != 2 {
		t.Fatalf("expected 2 operations, got %d: %+v", len(ops), ops)
	}
	if ops[0].Name != "Op1_Chamfer_Outer" || ops[0].Tool != 32 {
		t.Fatalf("op[0] = %+v, want Op1_Chamfer_Outer T32", ops[0])
	}
	if ops[1].Name != "Op1_Thread_M3" || ops[1].Tool != 50 {
		t.Fatalf("op[1] = %+v, want Op1_Thread_M3 T50", ops[1])
	}
}
