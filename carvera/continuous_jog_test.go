package carvera

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestValidContinuousJogCommand(t *testing.T) {
	valid := []string{
		"G53 G1 X-12.3450 F600.0000",
		"G53 G1 Y-5.0000 F120.0000",
		"G53 G1 Z-10.2500 F300.0000",
		"G53 G1 X-10.0000 Y-20.0000 F1800.0000",
		"G53 G1 X-1.0000 Y-2.0000 Z-3.0000 F450.5000",
	}
	for _, cmd := range valid {
		if !validContinuousJogCommand(cmd) {
			t.Fatalf("expected valid continuous jog command: %q", cmd)
		}
	}
	invalid := []string{
		"G53 G1 F600.0000",
		"G53 G0 X-10.0000 F600.0000",
		"G1 X-10.0000 F600.0000",
		"G53 G1 X-10.0000 F600.0000\nM3 S10000",
		"G53 G1 X-10.0000 F10000.0000",
		"$J -c X-1",
	}
	for _, cmd := range invalid {
		if validContinuousJogCommand(cmd) {
			t.Fatalf("expected invalid continuous jog command: %q", cmd)
		}
	}
}

func TestClampContinuousVelocity(t *testing.T) {
	caps := [3]float64{1800, 1800, 600}
	// Tiny noise snaps to zero.
	got := clampContinuousVelocity(0.2, -0.3, 0.1, caps)
	if got != [3]float64{0, 0, 0} {
		t.Fatalf("expected zeroed noise, got %v", got)
	}
	// Over-limit diagonal preserves 45-degree ratio and caps vector magnitude at 1800.
	got = clampContinuousVelocity(2500, -2500, 900, caps)
	xyMag := math.Hypot(got[0], got[1])
	if math.Abs(xyMag-1800) > 1e-6 {
		t.Fatalf("expected XY magnitude 1800, got %v (%v)", xyMag, got)
	}
	if math.Abs(got[0]+got[1]) > 1e-6 {
		t.Fatalf("expected equal diagonal components, got %v", got)
	}
	if got[2] != 600 {
		t.Fatalf("expected Z clamped to 600, got %v", got[2])
	}
}

func TestSlewAxisVelocity(t *testing.T) {
	// Immediate minStart kick from rest.
	v := slewAxisVelocity(0, -1000, 0.05, 3600, 7200, 120)
	if v != -120 {
		t.Fatalf("expected -120 initial kick, got %v", v)
	}
	// Smooth acceleration ramp.
	v2 := slewAxisVelocity(v, -1000, 0.05, 3600, 7200, 120)
	if v2 != -300 {
		t.Fatalf("expected -300 after 50 ms accel, got %v", v2)
	}
	// Faster deceleration toward zero.
	v3 := slewAxisVelocity(-600, 0, 0.05, 3600, 7200, 120)
	if math.Abs(v3-(-240)) > 1e-9 {
		t.Fatalf("expected -240 after 50 ms decel, got %v", v3)
	}
}

func TestJogAxisRangeCarveraAirBuffer(t *testing.T) {
	zMin := -121.0
	sMin, sMax, rMin, rMax, err := jogAxisRange("Z", AxisLimits{Minimum: &zMin, Maximum: nil})
	if err != nil {
		t.Fatalf("jogAxisRange implicit max: %v", err)
	}
	if sMin != -120.0 || sMax != -2.0 || rMin != -121.0 || rMax != 0.0 {
		t.Fatalf("expected safe [-120,-2] / raw [-121,0], got safe=[%v,%v] raw=[%v,%v]", sMin, sMax, rMin, rMax)
	}

	zMax := 0.0
	sMin, sMax, _, _, err = jogAxisRange("Z", AxisLimits{Minimum: &zMin, Maximum: &zMax})
	if err != nil {
		t.Fatalf("jogAxisRange explicit max: %v", err)
	}
	if sMin != -121.0 || sMax != 0.0 {
		t.Fatalf("expected explicit [-121,0], got [%v,%v]", sMin, sMax)
	}
}

func openContinuousJogController(t *testing.T, faults simulator.Faults) *Controller {
	t.Helper()
	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Database:        filepath.Join(dir, "state.db"),
		SimulatorFaults: faults,
		PollInterval:    200 * time.Millisecond,
		Timeout:         4 * time.Second,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatalf("initial Refresh: %v", err)
	}
	return c
}

func TestContinuousJogRampAndStop(t *testing.T) {
	c := openContinuousJogController(t, simulator.Faults{MotionDelay: 15 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Home first so machine position is confirmed at (0,0,0).
	rec, err := c.Manual(ctx, "home", ManualRequest{Confirmed: true}, "home-1")
	if err != nil {
		t.Fatalf("home: %v", err)
	}
	until(t, c, rec.ID, "completed")

	// Start continuous jog in -X and ramp up speed mid-stream.
	st, err := c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: -360})
	if err != nil {
		t.Fatalf("ContinuousJog start: %v", err)
	}
	if !st.Active || st.SessionID == "" {
		t.Fatalf("expected active session, got %+v", st)
	}

	for i := range 6 {
		time.Sleep(55 * time.Millisecond)
		vx := -360.0
		if i >= 2 {
			vx = -1500.0
		}
		st, err = c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: vx, VY: -300})
		if err != nil {
			t.Fatalf("ContinuousJog heartbeat %d: %v", i, err)
		}
		if !st.Active {
			t.Fatalf("expected active session on heartbeat %d, got %+v", i, st)
		}
	}

	final := c.StopContinuousJog(ctx)
	if final.Active {
		t.Fatalf("expected stopped status, got %+v", final)
	}
	if final.Segments < 2 {
		t.Fatalf("expected multiple pipelined segments, got %d", final.Segments)
	}
	if final.StopReason != "stopped" {
		t.Fatalf("expected stop_reason=stopped, got %q", final.StopReason)
	}

	status, err := c.Refresh(ctx)
	if err != nil {
		t.Fatalf("Refresh after stop: %v", err)
	}
	if status.Report == nil || status.Report.State != "Idle" {
		t.Fatalf("expected Idle after stop, got %+v", status.Report)
	}
	if status.Report.Machine[0] >= -1.0 || status.Report.Machine[1] >= -0.2 {
		t.Fatalf("expected noticeable -X and -Y travel, got MPos=%v", status.Report.Machine)
	}

	// Verify lock was released cleanly by running a discrete step jog right after.
	stepRec, err := c.Manual(ctx, "jog", ManualRequest{Confirmed: true, Axis: "Z", Distance: -1}, "step-after-cont")
	if err != nil {
		t.Fatalf("Manual jog after continuous stop: %v", err)
	}
	until(t, c, stepRec.ID, "completed")
}

func TestContinuousJogSoftLimitClampAndWatchdog(t *testing.T) {
	c := openContinuousJogController(t, simulator.Faults{MotionDelay: 15 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// At (0,0,0), X max limit is 0.0 -> pushing +X must clamp cleanly without alarm.
	st, err := c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: 600})
	if err != nil {
		t.Fatalf("ContinuousJog at soft wall: %v", err)
	}
	if !st.Active {
		t.Fatalf("expected active session, got %+v", st)
	}

	deadline := time.Now().Add(800 * time.Millisecond)
	sawClamp := false
	for time.Now().Before(deadline) {
		time.Sleep(55 * time.Millisecond)
		st, err = c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: 600})
		if err != nil {
			t.Fatalf("heartbeat at soft wall: %v", err)
		}
		if slices.Contains(st.ClampedAxes, "X") {
			sawClamp = true
			break
		}
	}
	if !sawClamp {
		t.Fatalf("expected X soft-limit clamp, last status=%+v", st)
	}
	if st.TargetPos[0] > 0.0001 {
		t.Fatalf("X exceeded soft limit 0.0: %+v", st.TargetPos)
	}

	// Stop sending heartbeats -> watchdog (300 ms) must auto-stop the session and release the lock.
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		if !c.ContinuousJogState().Active {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if c.ContinuousJogState().Active {
		t.Fatal("expected watchdog to stop continuous jog after missing heartbeats")
	}

	// Machine must still be Idle and unlocked.
	status, err := c.Refresh(ctx)
	if err != nil || status.Report == nil || status.Report.State != "Idle" {
		t.Fatalf("expected Idle after watchdog stop, got err=%v status=%+v", err, status.Report)
	}
}

func TestContinuousJogHaltAndRefusals(t *testing.T) {
	c := openContinuousJogController(t, simulator.Faults{MotionDelay: 20 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: false, VX: -300}); err == nil {
		t.Fatal("expected unconfirmed continuous jog to be refused")
	}
	if _, err := c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: math.NaN()}); err == nil {
		t.Fatal("expected NaN velocity to be refused")
	}

	// Start continuous jog and interrupt with Control("halt").
	if _, err := c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: -600}); err != nil {
		t.Fatalf("ContinuousJog start: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	if _, err := c.Control(ctx, "halt"); err != nil {
		t.Fatalf("Halt during continuous jog: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !c.ContinuousJogState().Active {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if c.ContinuousJogState().Active {
		t.Fatal("expected Halt to abort active continuous jog session")
	}
}

func TestContinuousJogRefusesUnhomedAndEstop(t *testing.T) {
	cUnhomed := openContinuousJogController(t, simulator.Faults{Unhomed: true})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := cUnhomed.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: -300}); err == nil {
		t.Fatal("expected unhomed machine to refuse continuous jog")
	}

	cEstop := openContinuousJogController(t, simulator.Faults{EmergencyStop: true})
	if _, err := cEstop.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: -300}); err == nil {
		t.Fatal("expected E-stop active to refuse continuous jog")
	}
}
