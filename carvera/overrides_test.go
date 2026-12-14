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

func verifyClosedCoverForMDI(t *testing.T, c *Controller, sim *simulator.Server, base simulator.Faults) {
	t.Helper()
	ctx := context.Background()
	base.Version = "2.2.0c"
	rec, err := c.BeginInputCheck(ctx, "cover")
	if err != nil {
		t.Fatalf("BeginInputCheck(cover): %v", err)
	}
	for i, state := range []string{"closed", "open", "closed"} {
		f := base
		f.OpenCover = i == 1
		sim.SetFaults(f)
		rec, err = c.SampleInput(ctx, rec.ID, state)
		if err != nil {
			t.Fatalf("SampleInput(cover %s): %v", state, err)
		}
	}
	if rec.State != "completed" {
		t.Fatalf("expected completed cover check, got %+v", rec)
	}
	sim.SetFaults(base)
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
	// Spindle start also requires verified closed enclosure lid.
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "M3 S10000", Confirmed: true, AllowSpindle: true}); err == nil {
		t.Fatal("expected M3 to fail when cover input polarity is unverified")
	}
	verifyClosedCoverForMDI(t, c, sim, simulator.Faults{MotionDelay: 5 * time.Millisecond})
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
	verifyClosedCoverForMDI(t, c, sim, simulator.Faults{SpindleRunState: true})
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

func TestMDIAndPreflightImplicitZeroUpperLimitAndLidGate(t *testing.T) {
	ctx := context.Background()
	// Physical Carvera Air config.txt specifies only soft_endstop.*_min (no *_max).
	cfgText := "soft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n"
	c, sim := openMachiningController(t, simulator.Faults{
		Version:     "2.2.0c",
		MotionDelay: 5 * time.Millisecond,
		ConfigText:  cfgText,
	})
	setupProfile(t, c)
	verifyClosedCoverForMDI(t, c, sim, simulator.Faults{
		Version:     "2.2.0c",
		MotionDelay: 5 * time.Millisecond,
		ConfigText:  cfgText,
	})
	sim.SetPosition([3]float64{-10, -10, -5})

	// 1. Valid negative machine-coordinate move emits ZERO unknown_limits issues.
	rec, err := c.RunMDI(ctx, MDIRequest{Command: "G53 G0 X-50", Confirmed: true})
	if err != nil {
		t.Fatalf("RunMDI(G53 G0 X-50): %v", err)
	}
	var mdiRes MDIResult
	if err := json.Unmarshal(rec.Result, &mdiRes); err != nil {
		t.Fatalf("unmarshal MDIResult: %v", err)
	}
	for _, iss := range mdiRes.Inspection.Issues {
		if iss.Code == "unknown_limits" {
			t.Fatalf("expected zero unknown_limits issues with implicit 0.0 max, got %+v", mdiRes.Inspection.Issues)
		}
	}

	// 2. Positive out-of-range moves G53 G0 X+50 and G53 G0 Z+50 MUST be rejected with travel_limit!
	for _, badCmd := range []string{"G53 G0 X+50", "G53 G0 Z+50"} {
		if _, err := c.RunMDI(ctx, MDIRequest{Command: badCmd, Confirmed: true}); err == nil || !strings.Contains(err.Error(), "travel_limit") {
			t.Fatalf("expected travel_limit rejection for %q, got %v", badCmd, err)
		}
	}

	// 3. Preflight also applies implicit 0.0 upper limit (no unknown_limits on X-50, travel_limit on X+50).
	pfOK, err := c.Preflight(ctx, []byte("G21 G90 G54\nG53 G0 X-50\n"))
	if err != nil {
		t.Fatalf("Preflight(X-50): %v", err)
	}
	for _, iss := range pfOK.Program.Issues {
		if iss.Code == "unknown_limits" {
			t.Fatalf("Preflight emitted unexpected unknown_limits: %+v", pfOK.Program.Issues)
		}
	}
	pfBad, err := c.Preflight(ctx, []byte("G21 G90 G54\nG53 G0 X+50\n"))
	if err != nil {
		t.Fatalf("Preflight(X+50): %v", err)
	}
	foundTravel := false
	for _, iss := range pfBad.Program.Issues {
		if iss.Code == "travel_limit" {
			foundTravel = true
		}
	}
	if !foundTravel {
		t.Fatalf("expected Preflight to flag travel_limit on X+50, got issues=%+v", pfBad.Program.Issues)
	}

	// 4. Open lid blocks M3 spindle start even with AllowSpindle:true, while permitting spindle-off motion & M5.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", MotionDelay: 5 * time.Millisecond, ConfigText: cfgText, OpenCover: true})
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "M3 S10000", Confirmed: true, AllowSpindle: true}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "lid") {
		t.Fatalf("expected open lid to block M3 MDI, got %v", err)
	}
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "G53 G0 X-30", Confirmed: true}); err != nil {
		t.Fatalf("expected spindle-off motion MDI to work with open lid, got %v", err)
	}
	if _, err := c.RunMDI(ctx, MDIRequest{Command: "M5", Confirmed: true}); err != nil {
		t.Fatalf("expected M5 spindle stop to work with open lid, got %v", err)
	}
}
