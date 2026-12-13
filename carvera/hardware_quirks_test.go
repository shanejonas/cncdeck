package carvera

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"cncdeck/protocol"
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

func TestPreWriteCancelDoesNotDropTCPAndBusyConsoleGating(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{
		JobDuration:            2 * time.Second,
		BlockDiagnoseDuringJob: true,
	})
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatalf("initial Refresh: %v", err)
	}
	// Seed cached EXT state while Idle.
	if _, err := c.VacuumStatus(ctx); err != nil {
		t.Fatalf("initial VacuumStatus: %v", err)
	}
	genBefore := c.Status().Generation

	// 1. Pre-write cancelled context must return context.Canceled WITHOUT dropping TCP.
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Refresh(cancelledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Refresh(cancelled) = %v, want context.Canceled", err)
	}
	if _, err := c.Identity(cancelledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Identity(cancelled) = %v, want context.Canceled", err)
	}
	if _, err := c.Diagnostic(cancelledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Diagnostic(cancelled) = %v, want context.Canceled", err)
	}
	if got := c.Status().Generation; got != genBefore {
		t.Fatalf("pre-write cancel dropped TCP: gen before=%d after=%d", genBefore, got)
	}

	// 2. Start a job and verify Identity/Diagnostic/VacuumStatus reject or return cached
	// during Run, Pause, and Hold without sending model/version/diagnose and without dropping TCP.
	countConsoleCmds := func() int {
		n := 0
		for _, cmd := range c.sim.Commands() {
			if cmd == "model" || cmd == "version" || cmd == "diagnose" {
				n++
			}
		}
		return n
	}
	beforeBusy := countConsoleCmds()

	job := prepared(t, c)
	op, err := c.StartJob(ctx, job.ID, "busy-console-gating")
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	until(t, c, job.ID, "running")

	checkRejected := func(phase string) {
		t.Helper()
		if _, err := c.Identity(ctx); !errors.Is(err, ErrBusy) {
			t.Fatalf("Identity during %s: got %v, want ErrBusy", phase, err)
		}
		if _, err := c.Diagnostic(ctx); !errors.Is(err, ErrBusy) {
			t.Fatalf("Diagnostic during %s: got %v, want ErrBusy", phase, err)
		}
		if st, err := c.VacuumStatus(ctx); err != nil || st.EXTOn == nil {
			t.Fatalf("VacuumStatus during %s: got st=%+v err=%v", phase, st, err)
		}
		if got := c.Status().Generation; got != genBefore {
			t.Fatalf("console gating during %s dropped TCP: before=%d after=%d", phase, genBefore, got)
		}
	}

	checkRejected("Run")

	if _, err := c.JobAction(ctx, job.ID, "pause"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	until(t, c, job.ID, "paused")
	checkRejected("Pause")

	if _, err := c.Control(ctx, "hold"); err != nil {
		t.Fatalf("hold: %v", err)
	}
	// Refresh status so cached report reflects Hold state.
	_, _ = c.Refresh(ctx)
	checkRejected("Hold")

	if afterBusy := countConsoleCmds(); afterBusy != beforeBusy {
		t.Fatalf("sent %d model/version/diagnose commands while Run/Pause/Hold; expected 0", afterBusy-beforeBusy)
	}

	// Cleanly resume and finish the job on the same TCP generation.
	if _, err := c.Control(ctx, "resume"); err != nil {
		t.Fatalf("control resume: %v", err)
	}
	if _, err := c.JobAction(ctx, job.ID, "resume"); err != nil {
		t.Fatalf("job resume: %v", err)
	}
	until(t, c, op.ID, "completed")
	if got := c.Status().Generation; got != genBefore {
		t.Fatalf("TCP generation changed across Run/Pause/Hold: before=%d after=%d", genBefore, got)
	}
}

func TestReplyQueueDropsUnsolicitedStatusBeforeOverflow(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{})
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	genBefore := c.Status().Generation

	// Fill an active transaction's reply channel to >=768 and send a Status frame
	// through the live session; it must not overflow/drop TCP.
	err := c.session.transaction(ctx, func(tx *transaction) error {
		if cap(tx.replies) < 1024 {
			return fmt.Errorf("reply channel capacity = %d, want >= 1024", cap(tx.replies))
		}
		for i := 0; i < 800; i++ {
			tx.replies <- reply{frame: protocol.Frame{Type: protocol.Text, Data: []byte("ok\n")}}
		}
		// Trigger a live status frame while len(tx.replies) >= 768.
		if err := c.dispatch(tx.ctx, tx, queryStatus, ""); err != nil {
			return err
		}
		time.Sleep(50 * time.Millisecond)
		if len(tx.replies) != 800 {
			return fmt.Errorf("expected unsolicited status skipped at >=768, got len=%d", len(tx.replies))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Status().Generation; got != genBefore {
		t.Fatalf("TCP dropped on high status queue depth: before=%d after=%d", genBefore, got)
	}
}

func TestConfirmCutterAllowedInToolStateWithoutTrackedMachiningJob(t *testing.T) {
	ctx := context.Background()
	tool, target, tlo := 11, -1, -10.0
	c := machine(t, simulator.Faults{
		Version:      "2.2.0c",
		MotionDelay:  10 * time.Millisecond,
		ToolNumber:   &tool,
		TargetTool:   &target,
		ToolOffset:   &tlo,
		StockFixture: &simulator.StockFixture{},
	})

	prog := "G21 G90 G54 G17\nM6 T11\nM3 S12000\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F120\nG0 Z10\nM5\nM6 T1\nM3 S12000\nG0 Z10\nG1 Z-1 F120\nG0 Z10\nM5\nM30\n"
	prep, err := c.Prepare(ctx, "detached-tool-wait.nc", []byte(prog), "detached-tool-prep")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	until(t, c, prep.ID, "completed")
	op, err := c.StartJob(ctx, prep.JobID, "detached-tool-start")
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	until(t, c, prep.JobID, "tool_change_wait")

	// Simulate detached/reconnected controller state where machiningJob is false
	// while the physical machine is still parked in State == "Tool".
	c.mu.Lock()
	c.machiningJob = false
	c.mu.Unlock()

	res, err := c.ConfirmCutter(ctx, true)
	if err != nil || !res["accepted"] {
		t.Fatalf("ConfirmCutter in State==Tool with machiningJob==false failed: res=%+v err=%v", res, err)
	}
	until(t, c, prep.JobID, "completed")
	until(t, c, op.ID, "completed")
}

func TestStageProgramToSDRecoversFromTruncatedOrUntrackedCache(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{})
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	program := []byte("G21 G90 G54\nG0 Z10\nG1 X15 Y15 F300\nG0 Z10\nM5\nM30\n")
	sumHex := fmt.Sprintf("%x", sha256.Sum256(program))
	remote, err := c.stagedSDPath(sumHex, "cache-recover.nc")
	if err != nil {
		t.Fatal(err)
	}

	// Case A: Truncated SD file with no ownership row in SQLite (simulating DB reset / failed prior upload).
	truncated := program[:12]
	if err := c.session.transaction(ctx, func(t *transaction) error {
		if err := c.fresh(t); err != nil {
			return err
		}
		if err := c.simpleFile(t, makeDirectory, c.cfg.Directory); err != nil {
			return err
		}
		return c.uploadWire(t, remote, truncated)
	}); err != nil {
		t.Fatalf("seed truncated SD file: %v", err)
	}
	// Ensure no file ownership row exists in DB before staging.
	_ = c.store.forgetFile(remote)

	got, err := c.stageProgramToSD(ctx, remote, program, nil)
	if err != nil {
		t.Fatalf("stageProgramToSD did not recover from truncated/untracked SD cache: %v", err)
	}
	if !bytes.Equal(got, program) {
		t.Fatalf("readback mismatch after truncated recovery: got %q, want %q", string(got), string(program))
	}

	// Case B: Same-size corrupted bytes on SD -> readback mismatch triggers rm + clean re-upload once.
	corrupted := bytes.Repeat([]byte("X"), len(program))
	if err := c.session.transaction(ctx, func(t *transaction) error {
		if err := c.fresh(t); err != nil {
			return err
		}
		if err := c.simpleFile(t, deleteFile, remote); err != nil {
			return err
		}
		return c.uploadWire(t, remote, corrupted)
	}); err != nil {
		t.Fatalf("seed same-size corrupted SD file: %v", err)
	}

	got, err = c.stageProgramToSD(ctx, remote, program, nil)
	if err != nil {
		t.Fatalf("stageProgramToSD did not recover from corrupted same-size SD cache: %v", err)
	}
	if !bytes.Equal(got, program) {
		t.Fatalf("readback mismatch after corrupted recovery: got %q, want %q", string(got), string(program))
	}
}

func TestReviewJobStockRapidOverrideFixtureBlockAndRestartPrecarve(t *testing.T) {
	ctx := context.Background()
	box := &simulator.ProbeBox{
		Min: [2]float64{-140, -110},
		Max: [2]float64{-60, -50},
		Top: -30.0,
	}
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-5.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box:        box,
		},
	})
	setupProfile(t, c)
	verifyClosedCoverForReview(t, c)

	// Register a 6 mm endmill T1 in the tool library.
	if _, err := c.UpsertTool(ToolDefinition{
		Number:           1,
		Name:             "6mm 3F Endmill",
		Kind:             "endmill",
		DiameterMM:       6.0,
		FluteLengthMM:    18.0,
		StickoutMM:       25.0,
		Flutes:           3,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   25.0,
	}); err != nil {
		t.Fatalf("UpsertTool: %v", err)
	}

	// Place stock flush on the fixture plate (Z=12.7..32.7, X=60..140, Y=50..110) with
	// no obstructing vises so stock-only rapid checks are isolated from jaw hits, while
	// plunging below Z=-20 hits the SMW fixture plate (fixture_overlap).
	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	setup.Vises = nil
	setup.Stock.Removed = false
	setup.Stock.Size = workspace.Vec3{80, 60, 20}
	setup.Stock.Pose = workspace.Pose{Position: workspace.Vec3{100, 80, 12.7}}
	// Probed box front-left top is machine (-140, -110, -30); with ProbeTLO = -5.0,
	// machine origin + ProbeTLO = (-140, -110, -35), mapping to plate (60, 50, 32.7).
	plateToMachine := workspace.Pose{Position: workspace.Vec3{-200, -160, -67.7}, Yaw: 0}
	setup.MachineFromPlate = &plateToMachine
	if _, err := c.SaveWorkspace(setup); err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}

	// Probe front-left corner of box into G54.
	sim.SetPosition([3]float64{-135, -105, -22})
	probeRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "xy_corner",
		Corner:           "front_left",
		WCS:              "G54",
		SetOrigin:        true,
		BallDiameterMM:   2.0,
		ProbeDepthMM:     4.0,
		ClearanceMM:      5.0,
		SearchDistanceMM: 15.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe: %v", err)
	}
	if rec, err := c.RunGeneralProbe(ctx, probeRev.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe: state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}

	// Switch to calibrated cutter T1.
	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(1),
		ToolOffset: floatPtr(-10.0),
	})
	sim.SetPosition([3]float64{-100, -80, -10})

	// Program A: rapids horizontally through uncut stock (Z=-2) — ONLY blocker is rapid_into_stock.
	stockRapidProg := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X20 Y20",
		"G0 Z-2",
		"G0 X50 Y20",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	opA, err := c.Prepare(ctx, "stock-rapid.nc", []byte(stockRapidProg), "stock-rapid-a")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opA.ID, "completed")

	// Without override: hard-blocked, but StockRapidOverrideAllowed is true.
	revNoOverride, err := c.ReviewJob(ctx, opA.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(no override): %v", err)
	}
	if revNoOverride.ID != "" || len(revNoOverride.Problems) == 0 {
		t.Fatalf("expected rapid_into_stock to block without override: id=%q problems=%v", revNoOverride.ID, revNoOverride.Problems)
	}
	if !revNoOverride.StockRapidOverrideAllowed || revNoOverride.StockRapidOverridden {
		t.Fatalf("expected StockRapidOverrideAllowed=true Overridden=false, got allowed=%v overridden=%v problems=%v issues=%+v", revNoOverride.StockRapidOverrideAllowed, revNoOverride.StockRapidOverridden, revNoOverride.Problems, revNoOverride.ClearanceIssues)
	}

	// With AllowStockRapidOverride: succeeds with a valid preview ID while keeping warning diagnostic!
	revOverride, err := c.ReviewJob(ctx, opA.JobID, JobReviewOptions{AllowStockRapidOverride: true})
	if err != nil {
		t.Fatalf("ReviewJob(with override): %v", err)
	}
	if revOverride.ID == "" || len(revOverride.Problems) != 0 || !revOverride.StockRapidOverridden {
		t.Fatalf("expected override review to pass, got id=%q overridden=%v problems=%v", revOverride.ID, revOverride.StockRapidOverridden, revOverride.Problems)
	}
	foundWarning := false
	for _, d := range revOverride.Diagnostics {
		if d.Code == "rapid_into_stock" && d.Severity == SeverityWarning {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("expected rapid_into_stock warning diagnostic to remain visible, got %+v", revOverride.Diagnostics)
	}

	// Program B: collides with the fixture plate (Z=-28 goes 8 mm into the SMW fixture plate below stock).
	// Even WITH AllowStockRapidOverride, fixture_overlap MUST remain a hard blocker!
	fixtureCrashProg := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X20 Y20",
		"G1 Z-28 F100",
		"G1 X40 Y20 F200",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	opB, err := c.Prepare(ctx, "fixture-crash.nc", []byte(fixtureCrashProg), "fixture-crash-b")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opB.ID, "completed")
	revFixture, err := c.ReviewJob(ctx, opB.JobID, JobReviewOptions{AllowStockRapidOverride: true})
	if err != nil {
		t.Fatalf("ReviewJob(fixture crash): %v", err)
	}
	if revFixture.ID != "" || len(revFixture.Problems) == 0 || revFixture.StockRapidOverridden || revFixture.StockRapidOverrideAllowed {
		t.Fatalf("fixture collision must never be overridable: id=%q allowed=%v overridden=%v problems=%v", revFixture.ID, revFixture.StockRapidOverrideAllowed, revFixture.StockRapidOverridden, revFixture.Problems)
	}

	// Program C: Source program cuts a slot from X20..50 at Z=-3 in lines 1..8;
	// restart job targeting line 9 rapids down to Z=-2 inside the already-cut slot.
	// With RestartSourceJobID + RestartTargetLine, pre-carving lines 1..8 clears rapid_into_stock WITHOUT override!
	sourceProg := strings.Join([]string{
		"G21 G90 G54 G17", // 1
		"M6 T1",           // 2
		"M3 S12000",       // 3
		"G0 Z10",          // 4
		"G0 X20 Y20",      // 5
		"G1 Z-3 F120",     // 6
		"G1 X50 Y20 F400", // 7
		"G0 Z10",          // 8
		"G0 X20 Y20",      // 9
		"G0 Z-2",          // 10
		"G1 Z-5 F120",     // 11
		"G1 X50 Y20 F400", // 12
		"G0 Z10",          // 13
		"M5",              // 14
		"M30",             // 15
	}, "\n") + "\n"
	opSrc, err := c.Prepare(ctx, "source-full.nc", []byte(sourceProg), "source-full-c")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opSrc.ID, "completed")

	restartProg := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X20 Y20",
		"G0 Z-2",
		"G1 Z-5 F120",
		"G1 X50 Y20 F400",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	opRestart, err := c.Prepare(ctx, "restart-line-9.nc", []byte(restartProg), "restart-c", PrepareOptions{
		RestartSourceJobID: opSrc.JobID,
		RestartTargetLine:  9,
	})
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opRestart.ID, "completed")
	revRestart, err := c.ReviewJob(ctx, opRestart.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(restart precarve): %v", err)
	}
	if revRestart.ID == "" || len(revRestart.Problems) != 0 {
		t.Fatalf("expected restart precarve review to pass cleanly without override: id=%q problems=%v diags=%+v", revRestart.ID, revRestart.Problems, revRestart.Diagnostics)
	}

	// Program D: Safe first move starting with XY when machine Z is already well above 3 mm stock clearance.
	// Machine is at Z=-10, G54 Z=-30, TLO=-10 => work Z = -10 - (-30 + -10) = +30 mm (>= 3 mm clearance).
	safeXYFirstProg := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 X25 Y25",
		"G0 Z10",
		"G1 Z-1 F120",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	opSafeXY, err := c.Prepare(ctx, "safe-xy-first.nc", []byte(safeXYFirstProg), "safe-xy-first-d")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opSafeXY.ID, "completed")
	revSafeXY, err := c.ReviewJob(ctx, opSafeXY.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(safe XY first): %v", err)
	}
	if revSafeXY.ID == "" || len(revSafeXY.Problems) != 0 {
		t.Fatalf("expected XY-first move at Z=+30mm clearance to pass: id=%q problems=%v", revSafeXY.ID, revSafeXY.Problems)
	}

	// Program E: Unsafe first XY move while machine Z is below stock clearance (work Z = +1 mm < 3 mm).
	sim.SetPosition([3]float64{-100, -80, -39})
	revUnsafeXY, err := c.ReviewJob(ctx, opSafeXY.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(unsafe XY first): %v", err)
	}
	if revUnsafeXY.ID != "" || len(revUnsafeXY.Problems) == 0 {
		t.Fatalf("expected XY-first move below 3 mm clearance to be rejected: id=%q problems=%v", revUnsafeXY.ID, revUnsafeXY.Problems)
	}
}

func TestContinuousJogReleasesOwnerOnStalledReply(t *testing.T) {
	origTimeout := continuousJogCmdTimeout
	origGrace := continuousJogStopGrace
	continuousJogCmdTimeout = 250 * time.Millisecond
	continuousJogStopGrace = 100 * time.Millisecond
	t.Cleanup(func() {
		continuousJogCmdTimeout = origTimeout
		continuousJogStopGrace = origGrace
	})

	c := openContinuousJogController(t, simulator.Faults{MotionDelay: 10 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Start continuous jog and verify it is active.
	st, err := c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: -300})
	if err != nil || !st.Active {
		t.Fatalf("ContinuousJog start: st=%+v err=%v", st, err)
	}

	// Inject silent status replies so pollContinuousJogStatus stalls.
	c.sim.SetFaults(simulator.Faults{MotionDelay: 10 * time.Millisecond, SilentStatus: true})

	// Keep sending heartbeats briefly so watchdog does not mask the stalled reply timeout.
	deadline := time.Now().Add(3 * time.Second)
	terminated := false
	for time.Now().Before(deadline) {
		if !c.ContinuousJogState().Active && !c.IsBusy() {
			terminated = true
			break
		}
		_, _ = c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: -300})
		time.Sleep(50 * time.Millisecond)
	}
	if !terminated {
		t.Fatalf("continuous jog deadlocked on stalled reply: active=%v busy=%v state=%+v", c.ContinuousJogState().Active, c.IsBusy(), c.ContinuousJogState())
	}

	// Restore simulator and confirm session recovers and lock is free.
	c.sim.SetFaults(simulator.Faults{})
	waitForReconnectIdle(t, c, 3*time.Second)
	if c.IsBusy() {
		t.Fatal("c.owner still held after stalled continuous jog termination")
	}
}

func TestDeleteJobRefCountsSharedSDFileAndCleansProgramBlobs(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{})
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	prog := []byte("G21 G90 G54\nG0 Z10\nG1 X5 F100\nG0 Z10\nM5\nM30\n")
	op1, err := c.Prepare(ctx, "shared.nc", prog, "refcount-1")
	if err != nil {
		t.Fatal(err)
	}
	op2, err := c.Prepare(ctx, "shared.nc", prog, "refcount-2")
	if err != nil {
		t.Fatal(err)
	}
	job1, err := c.Record(op1.JobID)
	if err != nil {
		t.Fatal(err)
	}
	job2, err := c.Record(op2.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if job1.File != job2.File || job1.SHA256 != job2.SHA256 {
		t.Fatalf("expected identical content-addressed SD path and SHA256: %+v vs %+v", job1, job2)
	}

	// Stage the shared file onto SD.
	if _, err := c.stageProgramToSD(ctx, job1.File, prog, nil); err != nil {
		t.Fatalf("stageProgramToSD: %v", err)
	}

	// Delete job 1: shared SD file and program_blob must remain for job 2.
	if err := c.DeleteJob(ctx, job1.ID); err != nil {
		t.Fatalf("DeleteJob(job1): %v", err)
	}
	files, err := c.ListFiles(ctx)
	if err != nil || len(files) != 1 {
		t.Fatalf("expected shared SD file retained after deleting 1 of 2 jobs, got files=%+v err=%v", files, err)
	}
	if _, err := c.ProgramBlobBySHA256(job1.SHA256); err != nil {
		t.Fatalf("expected program blob retained while job2 references it: %v", err)
	}

	// Delete job 2: now SD file and program_blob must both be removed.
	if err := c.DeleteJob(ctx, job2.ID); err != nil {
		t.Fatalf("DeleteJob(job2): %v", err)
	}
	files, err = c.ListFiles(ctx)
	if err != nil || len(files) != 0 {
		t.Fatalf("expected shared SD file deleted after last referencing job removed, got files=%+v err=%v", files, err)
	}
	if _, err := c.store.programBlob(job1.SHA256); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected unreferenced program_blob deleted from SQLite, got err=%v", err)
	}
}

func TestFatalStorageErrorRecoveryAndSafetyCommandsAllowed(t *testing.T) {
	c := machine(t, simulator.Faults{})
	c.mu.Lock()
	c.fatal = errors.New("database is locked (SQLITE_BUSY)")
	c.mu.Unlock()

	// Safety and active-job recovery commands must never be bricked by transient c.fatal.
	for _, op := range []intent{queryStatus, haltControl, holdControl, pauseJob, abortJob, loadCutter} {
		if err := c.authorize(op); err != nil {
			t.Fatalf("authorize(%v) blocked by transient c.fatal: %v", op, err)
		}
	}
	if err := c.authorize(playJob); err == nil {
		t.Fatal("expected playJob blocked while c.fatal is set")
	}

	// A subsequent successful DB save must clear c.fatal automatically.
	rec := Record{ID: newID(), Kind: "operation", State: "completed"}
	c.mu.Lock()
	err := c.persist(&rec)
	c.mu.Unlock()
	if err != nil {
		t.Fatalf("persist recovery failed: %v", err)
	}
	if st := c.Status(); st.StorageError != "" {
		t.Fatalf("expected c.fatal cleared after successful save, got %q", st.StorageError)
	}
	if err := c.authorize(playJob); err != nil {
		t.Fatalf("expected playJob authorized after c.fatal cleared, got %v", err)
	}
}

func TestTLODriftSanityCheckPublishesWarning(t *testing.T) {
	c := machine(t, simulator.Faults{})
	prevTLO := -15.0
	if _, err := c.UpsertTool(ToolDefinition{
		Number:           1,
		Name:             "1/8 Flat Endmill",
		Kind:             "endmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12.0,
		StickoutMM:       20.0,
		Flutes:           2,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   25.0,
		LastMeasuredTLO:  &prevTLO,
	}); err != nil {
		t.Fatalf("UpsertTool: %v", err)
	}

	ch, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	// Small shift (0.05 mm <= 0.15 mm) must NOT emit a warning.
	if w := c.checkAndRecordToolTLO(1, -15.05); w != "" {
		t.Fatalf("unexpected drift warning for 0.05 mm shift: %q", w)
	}

	// Large shift (0.35 mm > 0.15 mm) MUST emit tlo_drift_warning event and return warning text.
	w := c.checkAndRecordToolTLO(1, -15.40)
	if !strings.Contains(w, "T1 measured TLO shifted by 0.350 mm") {
		t.Fatalf("unexpected drift warning text: %q", w)
	}

	foundEvent := false
	deadline := time.After(time.Second)
	for !foundEvent {
		select {
		case ev := <-ch:
			if ev.Kind == "tlo_drift_warning" {
				var payload map[string]any
				if err := json.Unmarshal(ev.Data, &payload); err != nil {
					t.Fatal(err)
				}
				if msg, _ := payload["message"].(string); !strings.Contains(msg, "T1 measured TLO shifted") {
					t.Fatalf("unexpected event payload: %+v", payload)
				}
				foundEvent = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for tlo_drift_warning event")
		}
	}
}
