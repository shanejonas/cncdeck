package carvera

import (
	"context"
	"slices"
	"testing"
	"time"

	"cncdeck/simulator"
)

func hasDiagnostic(items []DiagnosticItem, code, severity string) bool {
	for _, d := range items {
		if d.Code == code && (severity == "" || d.Severity == severity) {
			return true
		}
	}
	return false
}

func TestReadinessSimulationDiagnosticsAndArming(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{})

	// Unarmed simulator should report not_armed blocker.
	r, err := c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed {
		t.Fatal("unarmed simulator should not allow motion")
	}
	if !hasDiagnostic(r.Diagnostics, DiagNotArmed, SeverityBlocker) {
		t.Fatalf("expected not_armed diagnostic, got %+v", r.Diagnostics)
	}

	// Armed simulator should allow motion with zero blockers.
	r, err = c.ArmMotion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.MotionAllowed || len(r.Blockers) != 0 {
		t.Fatalf("expected armed simulator motion allowed, got blockers=%v diags=%+v", r.Blockers, r.Diagnostics)
	}

	// Fault diagnostics on simulator (Unhomed and SpindleRPM are initialized at simulator start).
	faulted := machine(t, simulator.Faults{Unhomed: true, OpenCover: true, EmergencyStop: true, SpindleRPM: 1200, ProbeInput: true, CalibrationInput: true})
	r, err = faulted.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed {
		t.Fatal("faulted simulator should not allow motion")
	}
	for _, code := range []string{DiagNotHomed, DiagLidOpen, DiagEstopActive, DiagSpindleActive, DiagNotArmed} {
		if !hasDiagnostic(r.Diagnostics, code, SeverityBlocker) {
			t.Fatalf("expected blocker diagnostic %q, got %+v", code, r.Diagnostics)
		}
	}
	for _, code := range []string{DiagProbeTriggered, DiagSetterTriggered} {
		if !hasDiagnostic(r.Diagnostics, code, SeverityWarning) {
			t.Fatalf("expected warning diagnostic %q, got %+v", code, r.Diagnostics)
		}
	}
}

func TestReadinessMachiningCapability(t *testing.T) {
	ctx := context.Background()
	sim, err := simulator.StartProtocol("framed", simulator.Faults{Version: "2.2.0c"})
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()

	c, err := Open(ctx, Config{
		Target:                 sim.Address(),
		Protocol:               "framed",
		Capability:             Machining,
		ExpectedModel:          "CA1, 2, 0, 0",
		ExpectedFirmware:       "2.2.0c",
		ConfigurationDirectory: t.TempDir(),
		PollInterval:           time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Before cover input verification, Machining should block ONLY on unverified lid,
	// never on "physical motion is disabled" or simulator-only "motion session is not armed".
	r, err := c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed {
		t.Fatal("machining with unverified lid should not report MotionAllowed")
	}
	if slices.Contains(r.Blockers, "physical motion is disabled in this executable") {
		t.Fatalf("machining capability must not report physical motion disabled: %v", r.Blockers)
	}
	if slices.Contains(r.Blockers, "motion session is not armed") {
		t.Fatalf("machining capability must not require simulator arming: %v", r.Blockers)
	}
	if !hasDiagnostic(r.Diagnostics, DiagLidUnverified, SeverityBlocker) {
		t.Fatalf("expected lid_unverified blocker, got %+v", r.Diagnostics)
	}

	// Save profile and complete cover input check.
	setupProfile(t, c)
	rec, err := c.BeginInputCheck(ctx, "cover")
	if err != nil {
		t.Fatal(err)
	}
	for i, state := range []string{"closed", "open", "closed"} {
		sim.SetFaults(simulator.Faults{Version: "2.2.0c", OpenCover: i == 1})
		rec, err = c.SampleInput(ctx, rec.ID, state)
		if err != nil {
			t.Fatalf("cover sample %s: %v", state, err)
		}
	}
	if rec.State != "completed" {
		t.Fatalf("expected completed cover check, got %+v", rec)
	}

	// Now homed, idle, safe Machining session must report MotionAllowed: true!
	r, err = c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.MotionAllowed || len(r.Blockers) != 0 {
		t.Fatalf("expected Machining MotionAllowed=true, got blockers=%v diags=%+v", r.Blockers, r.Diagnostics)
	}

	// Open lid blocks Machining with lid_open.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", OpenCover: true})
	r, err = c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed || !hasDiagnostic(r.Diagnostics, DiagLidOpen, SeverityBlocker) {
		t.Fatalf("expected lid_open blocker on open cover, got allowed=%v diags=%+v", r.MotionAllowed, r.Diagnostics)
	}

	// E-stop blocks Machining with estop_active.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", EmergencyStop: true})
	r, err = c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed || !hasDiagnostic(r.Diagnostics, DiagEstopActive, SeverityBlocker) {
		t.Fatalf("expected estop_active blocker, got allowed=%v diags=%+v", r.MotionAllowed, r.Diagnostics)
	}

	// Unhomed blocks Machining with not_homed (initialized at simulator start).
	unhomedSim, err := simulator.StartProtocol("framed", simulator.Faults{Version: "2.2.0c", Unhomed: true})
	if err != nil {
		t.Fatal(err)
	}
	defer unhomedSim.Close()
	unhomedCtrl, err := Open(ctx, Config{
		Target:                 unhomedSim.Address(),
		Protocol:               "framed",
		Capability:             Machining,
		ExpectedModel:          "CA1, 2, 0, 0",
		ExpectedFirmware:       "2.2.0c",
		ConfigurationDirectory: t.TempDir(),
		PollInterval:           time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unhomedCtrl.Close()
	r, err = unhomedCtrl.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed || !hasDiagnostic(r.Diagnostics, DiagNotHomed, SeverityBlocker) {
		t.Fatalf("expected not_homed blocker, got allowed=%v diags=%+v", r.MotionAllowed, r.Diagnostics)
	}
}

func TestReadinessReadOnlyAndJawIndicationCapabilities(t *testing.T) {
	ctx := context.Background()
	sim, err := simulator.StartProtocol("framed", simulator.Faults{Version: "2.2.0c"})
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()

	// ReadOnly capability.
	ro, err := Open(ctx, Config{
		Target:       sim.Address(),
		Protocol:     "framed",
		Capability:   ReadOnly,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := ro.Readiness(ctx)
	ro.Close()
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed {
		t.Fatal("ReadOnly should not allow motion")
	}
	if !slices.Contains(r.Blockers, "physical motion is disabled in this executable") {
		t.Fatalf("expected disabled blocker for ReadOnly, got %v", r.Blockers)
	}
	if !hasDiagnostic(r.Diagnostics, DiagCapabilityRestricted, SeverityBlocker) {
		t.Fatalf("expected capability_restricted diagnostic, got %+v", r.Diagnostics)
	}

	// JawIndication capability.
	jaw, err := Open(ctx, Config{
		Target:           sim.Address(),
		Protocol:         "framed",
		Capability:       JawIndication,
		ExpectedModel:    "CA1, 2, 0, 0",
		ExpectedFirmware: "2.2.0c",
		PollInterval:     time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err = jaw.Readiness(ctx)
	jaw.Close()
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed {
		t.Fatal("JawIndication should not allow general motion")
	}
	if !hasDiagnostic(r.Diagnostics, DiagCapabilityRestricted, SeverityBlocker) {
		t.Fatalf("expected capability_restricted diagnostic for JawIndication, got %+v", r.Diagnostics)
	}
}
