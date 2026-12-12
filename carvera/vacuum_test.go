package carvera

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestVacuumPolicyDefaultsValidationAndEvents(t *testing.T) {
	c := machine(t, simulator.Faults{})

	def, err := c.VacuumPolicy()
	if err != nil {
		t.Fatalf("VacuumPolicy default failed: %v", err)
	}
	if def.AutoEXT || def.CooldownSeconds != 10 || !def.PauseDuringToolChange || def.PowerPercent != 100 {
		t.Fatalf("unexpected default vacuum policy: %+v", def)
	}

	evCh, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	saved, err := c.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       15,
		PauseDuringToolChange: false,
		PowerPercent:          0, // defaults to 100
	})
	if err != nil {
		t.Fatalf("SetVacuumPolicy failed: %v", err)
	}
	if !saved.AutoEXT || saved.CooldownSeconds != 15 || saved.PauseDuringToolChange || saved.PowerPercent != 100 || saved.UpdatedAt.IsZero() {
		t.Fatalf("unexpected saved policy: %+v", saved)
	}

	loaded, err := c.VacuumPolicy()
	if err != nil {
		t.Fatalf("VacuumPolicy reload failed: %v", err)
	}
	if loaded.AutoEXT != saved.AutoEXT || loaded.CooldownSeconds != 15 || loaded.PauseDuringToolChange || loaded.PowerPercent != 100 {
		t.Fatalf("reloaded policy mismatch: %+v", loaded)
	}

	// Verify "vacuum_policy" event published.
	select {
	case ev := <-evCh:
		if ev.Kind != "vacuum_policy" {
			t.Fatalf("expected vacuum_policy event, got %q", ev.Kind)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for vacuum_policy event")
	}

	// Reject out-of-range values.
	for _, bad := range []VacuumPolicy{
		{CooldownSeconds: -1, PowerPercent: 100},
		{CooldownSeconds: 121, PowerPercent: 100},
		{CooldownSeconds: 10, PowerPercent: -1},
		{CooldownSeconds: 10, PowerPercent: 101},
	} {
		if _, err := c.SetVacuumPolicy(bad); err == nil {
			t.Fatalf("expected error for invalid policy %+v", bad)
		}
	}
}

func TestEXTLiveStatesAndCapabilityBoundary(t *testing.T) {
	ctx := context.Background()

	// Simulation: toggle in Idle, Run (while job owns c.owner), Pause, and Hold.
	c := machine(t, simulator.Faults{JobDuration: 1500 * time.Millisecond})

	st, err := c.SetEXTLive(ctx, true)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("SetEXTLive(true) in Idle: %+v err=%v", st, err)
	}
	st, err = c.SetEXTLive(ctx, false)
	if err != nil || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("SetEXTLive(false) in Idle: %+v err=%v", st, err)
	}

	// Start a job so c.owner is held and machine state is Run.
	job := prepared(t, c)
	op, err := c.StartJob(ctx, job.ID, "ext-live-run")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, job.ID, "running")

	st, err = c.SetEXTLive(ctx, true)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("SetEXTLive(true) during Run: %+v err=%v", st, err)
	}

	// Pause job -> Pause state.
	if _, err := c.JobAction(ctx, job.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	until(t, c, job.ID, "paused")

	st, err = c.SetEXTLive(ctx, false)
	if err != nil || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("SetEXTLive(false) during Pause: %+v err=%v", st, err)
	}

	// Feed Hold -> Hold state.
	if _, err := c.Control(ctx, "hold"); err != nil {
		t.Fatal(err)
	}
	st, err = c.SetEXTLive(ctx, true)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("SetEXTLive(true) during Hold: %+v err=%v", st, err)
	}
	if _, err := c.Control(ctx, "resume"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.JobAction(ctx, job.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	until(t, c, op.ID, "completed")

	// Alarm state rejects SetEXTLive.
	cAlarm := machine(t, simulator.Faults{})
	if _, err := cAlarm.Control(ctx, "halt"); err != nil {
		t.Fatalf("halt into Alarm failed: %v", err)
	}
	if _, err := cAlarm.SetEXTLive(ctx, true); err == nil || !strings.Contains(err.Error(), "Alarm") {
		t.Fatalf("expected Alarm state rejection, got %v", err)
	}

	// Machining capability permits SetEXTLive.
	mc, _ := openMachiningController(t, simulator.Faults{})
	st, err = mc.SetEXTLive(ctx, true)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("SetEXTLive(true) under Machining: %+v err=%v", st, err)
	}
	st, err = mc.SetEXTLive(ctx, false)
	if err != nil || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("SetEXTLive(false) under Machining: %+v err=%v", st, err)
	}

	// Non-machining hardware capabilities reject SetEXTLive with ErrForbidden.
	for _, cap := range []Capability{ReadOnly, Storage, FirmwareMaintenance, JawIndication} {
		t.Run(string(cap), func(t *testing.T) {
			f := simulator.Faults{}
			if cap == JawIndication {
				f.Version = "2.2.0c"
			}
			sim, err := simulator.Start(f)
			if err != nil {
				t.Fatal(err)
			}
			defer sim.Close()
			cfg := Config{Target: sim.Address(), Capability: cap, Timeout: time.Second, PollInterval: time.Hour}
			if cap == JawIndication {
				cfg.Protocol = "framed"
				cfg.ExpectedModel = "CA1, 2, 0, 0"
				cfg.ExpectedFirmware = "2.2.0c"
			}
			ctrl, err := Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer ctrl.Close()

			if _, err := ctrl.SetEXTLive(ctx, true); !errors.Is(err, ErrForbidden) {
				t.Fatalf("SetEXTLive under %s: got %v, want ErrForbidden", cap, err)
			}
		})
	}
}

func TestVacuumFirmwareConfigAndAutoSkip(t *testing.T) {
	ctx := context.Background()

	// Verify configSettings exposes firmware EXT keys without secrets.
	cfgText := strings.Join([]string{
		"wifi.password supersecret",
		"soft_endstop.x_min -300",
		"soft_endstop.x_max 0",
		"soft_endstop.y_min -200",
		"soft_endstop.y_max 0",
		"soft_endstop.z_min -120",
		"soft_endstop.z_max 20",
		"switch.extendout.enable true",
		"switch.extendout.output_pin 1.25",
		"auto_ext_out true",
	}, "\n")
	parsed, err := configSettings([]byte(cfgText))
	if err != nil {
		t.Fatalf("configSettings failed: %v", err)
	}
	if parsed["switch.extendout.enable"] != "true" ||
		parsed["switch.extendout.output_pin"] != "1.25" ||
		parsed["auto_ext_out"] != "true" {
		t.Fatalf("missing EXT settings: %+v", parsed)
	}
	if _, leaked := parsed["wifi.password"]; leaked {
		t.Fatal("secret leaked into public settings")
	}

	// Backup configuration + save profile with auto_ext_out true.
	c, _ := openMachiningController(t, simulator.Faults{ConfigText: cfgText})
	setupProfile(t, c)

	if _, err := c.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       5,
		PauseDuringToolChange: true,
		PowerPercent:          100,
	}); err != nil {
		t.Fatal(err)
	}

	st, err := c.VacuumStatus(ctx)
	if err != nil {
		t.Fatalf("VacuumStatus failed: %v", err)
	}
	if st.FirmwareAutoEXT == nil || !*st.FirmwareAutoEXT {
		t.Fatalf("expected FirmwareAutoEXT=true, got %+v", st.FirmwareAutoEXT)
	}
	if st.FirmwareEXTPin != "1.25" {
		t.Fatalf("expected FirmwareEXTPin=1.25, got %q", st.FirmwareEXTPin)
	}
	if st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("expected EXTOn=false initially, got %+v", st.EXTOn)
	}

	// Lifecycle helpers must skip auto-toggling when firmware auto_ext_out is true.
	if err := c.VacuumOnJobStart(ctx); err != nil {
		t.Fatalf("VacuumOnJobStart failed: %v", err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("expected EXT to stay off when firmware auto_ext_out=true, got %+v err=%v", st, err)
	}
	if err := c.VacuumOnJobEnd(ctx); err != nil {
		t.Fatalf("VacuumOnJobEnd failed: %v", err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || st.CooldownActive {
		t.Fatalf("expected no cooldown when firmware auto_ext_out=true, got %+v err=%v", st, err)
	}
}

func TestVacuumLifecycleAndCooldown(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{})

	if _, err := c.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       1,
		PauseDuringToolChange: true,
		PowerPercent:          100,
	}); err != nil {
		t.Fatal(err)
	}

	// Job start turns EXT on.
	if err := c.VacuumOnJobStart(ctx); err != nil {
		t.Fatalf("VacuumOnJobStart: %v", err)
	}
	st, err := c.VacuumStatus(ctx)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("expected EXT on after job start: %+v err=%v", st, err)
	}

	// Tool change wait turns EXT off when PauseDuringToolChange is true.
	if err := c.VacuumOnToolWait(ctx); err != nil {
		t.Fatalf("VacuumOnToolWait: %v", err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("expected EXT off during tool wait: %+v err=%v", st, err)
	}

	// Job resume turns EXT back on.
	if err := c.VacuumOnJobResume(ctx); err != nil {
		t.Fatalf("VacuumOnJobResume: %v", err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("expected EXT on after resume: %+v err=%v", st, err)
	}

	// Job end starts non-blocking cooldown timer (EXT stays on until timer expires).
	if err := c.VacuumOnJobEnd(ctx); err != nil {
		t.Fatalf("VacuumOnJobEnd: %v", err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || !st.CooldownActive || st.CooldownEndsAt == nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("expected active cooldown with EXT still on: %+v err=%v", st, err)
	}

	// Wait for 1-second cooldown to turn EXT off.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err = c.VacuumStatus(ctx)
		if err == nil && !st.CooldownActive && st.EXTOn != nil && !*st.EXTOn {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st.CooldownActive || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("cooldown did not turn EXT off: %+v", st)
	}

	// Cooldown cancelled when a new job starts.
	if _, err := c.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       30,
		PauseDuringToolChange: false,
		PowerPercent:          100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.VacuumOnJobStart(ctx); err != nil {
		t.Fatal(err)
	}
	// PauseDuringToolChange=false keeps EXT on during tool wait.
	if err := c.VacuumOnToolWait(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("expected EXT to remain on when PauseDuringToolChange=false: %+v err=%v", st, err)
	}

	if err := c.VacuumOnJobEnd(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || !st.CooldownActive {
		t.Fatalf("expected cooldown active: %+v err=%v", st, err)
	}
	if err := c.VacuumOnJobStart(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || st.CooldownActive || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("expected cooldown cancelled by new job start: %+v err=%v", st, err)
	}

	// Cooldown cancelled by manual off.
	if err := c.VacuumOnJobEnd(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.SetEXTLive(ctx, false)
	if err != nil || st.CooldownActive || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("expected manual off to cancel cooldown: %+v err=%v", st, err)
	}

	// CooldownSeconds=0 turns EXT off immediately.
	if _, err := c.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       0,
		PauseDuringToolChange: true,
		PowerPercent:          100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.VacuumOnJobStart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.VacuumOnJobEnd(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.VacuumStatus(ctx)
	if err != nil || st.CooldownActive || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("expected immediate EXT off with CooldownSeconds=0: %+v err=%v", st, err)
	}
}

func TestVacuumStatusSkipsDiagnosticWhileJobRunning(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{JobDuration: 1200 * time.Millisecond})

	// Initial idle VacuumStatus populates cached EXT state.
	if _, err := c.VacuumStatus(ctx); err != nil {
		t.Fatalf("initial VacuumStatus: %v", err)
	}
	countDiag := func() int {
		n := 0
		for _, cmd := range c.sim.Commands() {
			if cmd == "diagnose" {
				n++
			}
		}
		return n
	}
	beforeRun := countDiag()
	if beforeRun == 0 {
		t.Fatal("expected initial idle VacuumStatus to query diagnose")
	}
	// Repeated idle VacuumStatus calls on the same connection generation must
	// reuse the cached EXT state without polling diagnose again.
	for i := 0; i < 3; i++ {
		if _, err := c.VacuumStatus(ctx); err != nil {
			t.Fatalf("cached idle VacuumStatus #%d: %v", i, err)
		}
	}
	if afterIdle := countDiag(); afterIdle != beforeRun {
		t.Fatalf("idle VacuumStatus sent %d extra diagnose command(s); expected 0", afterIdle-beforeRun)
	}

	// Start a job and call VacuumStatus repeatedly while it is running.
	job := prepared(t, c)
	op, err := c.StartJob(ctx, job.ID, "vac-no-diag-during-run")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, job.ID, "running")
	for i := 0; i < 5; i++ {
		st, err := c.VacuumStatus(ctx)
		if err != nil {
			t.Fatalf("VacuumStatus during run #%d failed: %v", i, err)
		}
		if st.EXTOn == nil {
			t.Fatalf("expected cached EXTOn during run, got nil")
		}
	}
	if afterRun := countDiag(); afterRun != beforeRun {
		t.Fatalf("VacuumStatus sent %d diagnose command(s) during an active job; must send 0", afterRun-beforeRun)
	}
	until(t, c, op.ID, "completed")
}

func TestVacuumPausesDuringLiveMidJobToolChangeWait(t *testing.T) {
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

	if _, err := c.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       0,
		PauseDuringToolChange: true,
		PowerPercent:          100,
	}); err != nil {
		t.Fatalf("SetVacuumPolicy: %v", err)
	}

	prog := "G21 G90 G54 G17\nM6 T11\nM3 S12000\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F120\nG1 X20 Y10 F400\nG0 Z10\nM5\nM6 T1\nM3 S12000\nG0 Z10\nG1 Z-1 F120\nG0 Z10\nM5\nM30\n"
	prep, err := c.Prepare(ctx, "vac-multitool.nc", []byte(prog), "vac-mt-prep")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	until(t, c, prep.ID, "completed")

	startOp, err := c.StartJob(ctx, prep.JobID, "vac-mt-start")
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	until(t, c, prep.JobID, "tool_change_wait")

	// Machine is in firmware State: "Tool" — Auto-EXT must have turned EXT off.
	st, err := c.VacuumStatus(ctx)
	if err != nil {
		t.Fatalf("VacuumStatus during tool_change_wait: %v", err)
	}
	if st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("expected EXT vacuum OFF during M6 tool_change_wait (State: Tool), got %+v", st)
	}

	// Manual toggle in Tool state must also succeed.
	if st, err = c.SetEXTLive(ctx, true); err != nil || st.EXTOn == nil || !*st.EXTOn {
		t.Fatalf("SetEXTLive(true) in Tool state failed: %+v err=%v", st, err)
	}
	if st, err = c.SetEXTLive(ctx, false); err != nil || st.EXTOn == nil || *st.EXTOn {
		t.Fatalf("SetEXTLive(false) in Tool state failed: %+v err=%v", st, err)
	}

	// ConfirmCutter (UI "Confirm T1 installed") must also work during tool_change_wait
	// even when the job was started via StartJob (POST /jobs/{id}/start).
	if _, err := c.ConfirmCutter(ctx, true); err != nil {
		t.Fatalf("ConfirmCutter during tool_change_wait: %v", err)
	}
	until(t, c, prep.JobID, "completed")
	until(t, c, startOp.ID, "completed")
}
