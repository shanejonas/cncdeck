package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestOverridesIdleRunningPausedAndBounds(t *testing.T) {
	ctx := context.Background()

	// Test Idle overrides in both Simulation and Machining.
	c := machine(t, simulator.Faults{JobDuration: 1200 * time.Millisecond})

	res, err := c.SetFeedOverride(ctx, 135)
	if err != nil || res.Observed != 135 || res.Kind != "feed" {
		t.Fatalf("SetFeedOverride(135): %+v err=%v", res, err)
	}
	res, err = c.SetSpindleOverride(ctx, 75)
	if err != nil || res.Observed != 75 || res.Kind != "spindle" {
		t.Fatalf("SetSpindleOverride(75): %+v err=%v", res, err)
	}

	// Out-of-range overrides rejected before wire write.
	for _, bad := range []int{0, 9, 201} {
		if _, err := c.SetFeedOverride(ctx, bad); err == nil {
			t.Fatalf("expected error for feed override %d", bad)
		}
	}
	for _, bad := range []int{0, 49, 151} {
		if _, err := c.SetSpindleOverride(ctx, bad); err == nil {
			t.Fatalf("expected error for spindle override %d", bad)
		}
	}

	// Test live override while a job is actively running and while paused.
	job := prepared(t, c)
	op, err := c.StartJob(ctx, job.ID, "override-run-key")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, job.ID, "running")

	res, err = c.SetFeedOverride(ctx, 120)
	if err != nil || res.Observed != 120 {
		t.Fatalf("SetFeedOverride during Run failed: %+v err=%v", res, err)
	}
	res, err = c.SetSpindleOverride(ctx, 110)
	if err != nil || res.Observed != 110 {
		t.Fatalf("SetSpindleOverride during Run failed: %+v err=%v", res, err)
	}

	if _, err := c.JobAction(ctx, job.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	until(t, c, job.ID, "paused")
	res, err = c.SetFeedOverride(ctx, 85)
	if err != nil || res.Observed != 85 {
		t.Fatalf("SetFeedOverride during Pause failed: %+v err=%v", res, err)
	}
	if _, err := c.JobAction(ctx, job.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	until(t, c, op.ID, "completed")
}

func TestOverridesAndMDICapabilityBoundary(t *testing.T) {
	ctx := context.Background()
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
			c, err := Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()

			if _, err := c.SetFeedOverride(ctx, 100); !errors.Is(err, ErrForbidden) {
				t.Fatalf("SetFeedOverride under %s: got %v, want ErrForbidden", cap, err)
			}
			if _, err := c.SetSpindleOverride(ctx, 100); !errors.Is(err, ErrForbidden) {
				t.Fatalf("SetSpindleOverride under %s: got %v, want ErrForbidden", cap, err)
			}
			if _, err := c.RunMDI(ctx, MDIRequest{Command: "G54", Confirmed: true}); !errors.Is(err, ErrForbidden) {
				t.Fatalf("RunMDI under %s: got %v, want ErrForbidden", cap, err)
			}
		})
	}
}

func TestMDIExecutionValidationAndAudit(t *testing.T) {
	ctx := context.Background()
	c, sim := openMachiningController(t, simulator.Faults{MotionDelay: 5 * time.Millisecond})
	setupProfile(t, c)
	sim.SetPosition([3]float64{-10, -10, -5})

	// Unconfirmed rejected.
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G55", Confirmed: false}); err == nil {
		t.Fatal("expected error for unconfirmed MDI")
	}

	// Modal command executes and persists Kind "mdi" audit record.
	rec, err := c.RunMDI(ctx, MDIRequest{Command: "G55", Confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Kind != "mdi" || rec.State != "completed" {
		t.Fatalf("unexpected MDI record: %+v", rec)
	}
	tools, err := c.InspectTools(ctx)
	if err != nil || tools.CoordinateSystem != "G55" {
		t.Fatalf("G55 not applied: %v err=%v", tools.CoordinateSystem, err)
	}

	// Motion command executes with M400 and reaches destination.
	rec, err = c.RunMDI(ctx, MDIRequest{Command: "G53 G1 X-25 Y-30 F300", Confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	var mdiRes MDIResult
	if err := json.Unmarshal(rec.Result, &mdiRes); err != nil {
		t.Fatal(err)
	}
	if !mdiRes.HasMotion {
		t.Fatal("expected HasMotion=true")
	}
	st, err := c.Refresh(ctx)
	if err != nil || math.Abs(st.Report.Machine[0]-(-25)) > 0.01 || math.Abs(st.Report.Machine[1]-(-30)) > 0.01 {
		t.Fatalf("unexpected position after MDI move: %v err=%v", st.Report.Machine, err)
	}

	// Travel limit violation rejected (default simulator x_min is -300).
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G53 G1 X-350 F300", Confirmed: true}); err == nil || !strings.Contains(err.Error(), "travel_limit") {
		t.Fatalf("expected travel_limit rejection, got %v", err)
	}

	// Syntax errors, macros, unknown M-codes, M6, G43, chaining rejected.
	for _, bad := range []string{
		"#1=5",
		"G0 X[1+2]",
		"M999",
		"M6 T2",
		"G43 H1",
		"G0 X-10; M3",
		"G0 X-10\nM3",
		"G28",
	} {
		if _, err := c.RunMDI(ctx, MDIRequest{Command: bad, Confirmed: true}); err == nil {
			t.Fatalf("expected MDI rejection for %q", bad)
		}
	}

	// Spindle start rejected unless AllowSpindle == true.
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "M3 S10000", Confirmed: true}); err == nil {
		t.Fatal("expected M3 to fail without AllowSpindle")
	}
	rec, err = c.RunMDI(ctx, MDIRequest{Command: "M3 S10000", Confirmed: true, AllowSpindle: true})
	if err != nil || rec.State != "completed" {
		t.Fatalf("expected M3 with AllowSpindle to succeed: %+v err=%v", rec, err)
	}
	st, err = c.Refresh(ctx)
	if err != nil || st.Report.Spindle[0] != 10000 {
		t.Fatalf("expected spindle 10000 RPM, got %v err=%v", st.Report.Spindle, err)
	}
	// M5 stops spindle even when spindle is currently spinning.
	rec, err = c.RunMDI(ctx, MDIRequest{Command: "M5", Confirmed: true})
	if err != nil || rec.State != "completed" {
		t.Fatalf("expected M5 to succeed: %+v err=%v", rec, err)
	}
	st, err = c.Refresh(ctx)
	if err != nil || st.Report.Spindle[0] != 0 {
		t.Fatalf("expected spindle 0 RPM after M5, got %v err=%v", st.Report.Spindle, err)
	}

	// Triggered probe blocks motion MDI, but allows pure modal MDI.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", ProbeInput: true})
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G53 G1 X-20 F300", Confirmed: true}); err == nil {
		t.Fatal("expected motion MDI to fail when probe input is triggered")
	}
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G54", Confirmed: true}); err != nil {
		t.Fatalf("expected pure modal MDI to succeed when probe input is triggered, got %v", err)
	}

	// Active E-stop blocks even pure modal MDI.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", EmergencyStop: true})
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G54", Confirmed: true}); err == nil {
		t.Fatal("expected MDI to fail when E-stop is active")
	}
}

func TestMDIRunStateSpindleAndAuxiliaryMCodes(t *testing.T) {
	ctx := context.Background()
	// Match real Carvera 2.2.0c behavior where M3 transitions reported state to "Run" with feed 0.
	c, sim := openMachiningController(t, simulator.Faults{SpindleRunState: true})
	setupProfile(t, c)
	sim.SetPosition([3]float64{-10, -10, -5})

	// Carvera Air wired 3D probe power rail (M831/M832) works via MDI.
	for _, cmd := range []string{"M831", "M832"} {
		rec, err := c.RunMDI(ctx, MDIRequest{Command: cmd, Confirmed: true})
		if err != nil || rec.State != "completed" {
			t.Fatalf("expected MDI %s to succeed, got %+v err=%v", cmd, rec, err)
		}
	}

	// Start spindle -> simulator enters State "Run" with Feed 0.
	rec, err := c.RunMDI(ctx, MDIRequest{Command: "M3 S3000", Confirmed: true, AllowSpindle: true})
	if err != nil || rec.State != "completed" {
		t.Fatalf("M3 S3000 failed: %+v err=%v", rec, err)
	}
	st, err := c.Refresh(ctx)
	if err != nil || st.Report.State != "Run" || st.Report.Spindle[0] != 3000 {
		t.Fatalf("expected Run at 3000 RPM, got state=%q spindle=%v err=%v", st.Report.State, st.Report.Spindle, err)
	}

	// Changing spindle speed while stationary in Run state succeeds.
	rec, err = c.RunMDI(ctx, MDIRequest{Command: "M3 S12000", Confirmed: true, AllowSpindle: true})
	if err != nil || rec.State != "completed" {
		t.Fatalf("M3 S12000 while Run/stationary failed: %+v err=%v", rec, err)
	}
	st, err = c.Refresh(ctx)
	if err != nil || st.Report.State != "Run" || st.Report.Spindle[0] != 12000 {
		t.Fatalf("expected Run at 12000 RPM, got state=%q spindle=%v err=%v", st.Report.State, st.Report.Spindle, err)
	}

	// Motion MDI remains rejected while state is Run.
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G53 G1 X-20 F300", Confirmed: true}); err == nil {
		t.Fatal("expected motion MDI to be rejected while state is Run")
	}

	// M5 cleanly stops spindle from Run state back to Idle and 0 RPM.
	rec, err = c.RunMDI(ctx, MDIRequest{Command: "M5", Confirmed: true})
	if err != nil || rec.State != "completed" {
		t.Fatalf("M5 while Run/stationary failed: %+v err=%v", rec, err)
	}
	st, err = c.Refresh(ctx)
	if err != nil || st.Report.State != "Idle" || st.Report.Spindle[0] != 0 {
		t.Fatalf("expected Idle at 0 RPM after M5, got state=%q spindle=%v err=%v", st.Report.State, st.Report.Spindle, err)
	}
}

func TestMDIAlarmRecovery(t *testing.T) {
	ctx := context.Background()
	c, sim := openMachiningController(t, simulator.Faults{})
	setupProfile(t, c)

	// Trigger Alarm via halt.
	if _, err := c.Control(ctx, "halt"); err != nil {
		t.Fatalf("halt failed: %v", err)
	}
	st, err := c.Refresh(ctx)
	if err != nil || st.Report.State != "Alarm" {
		t.Fatalf("expected Alarm state after halt, got %+v err=%v", st, err)
	}

	// Motion MDI must stay blocked in Alarm.
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G53 G1 Z-5 F100", Confirmed: true}); err == nil {
		t.Fatal("expected motion MDI to fail in Alarm state")
	}

	// E-stop active blocks M999 recovery.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", EmergencyStop: true})
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "M999", Confirmed: true}); err == nil {
		t.Fatal("expected M999 to fail while E-stop is active")
	}

	// Releasing E-stop allows M999 to clear Alarm back to Idle.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c"})
	rec, err := c.RunMDI(ctx, MDIRequest{Command: "M999", Confirmed: true})
	if err != nil || rec.State != "completed" {
		t.Fatalf("expected M999 to clear Alarm, got %+v err=%v", rec, err)
	}
	st, err = c.Refresh(ctx)
	if err != nil || st.Report.State != "Idle" {
		t.Fatalf("expected Idle after M999, got %+v err=%v", st, err)
	}

	// Alarm recovery commands are rejected once back in Idle.
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "$X", Confirmed: true}); err == nil {
		t.Fatal("expected $X to be rejected in Idle state")
	}
}
