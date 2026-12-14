package carvera

import (
	"context"
	"errors"
	"slices"
	"strings"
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

	// Armed simulator should allow both motion and cutting with zero blockers.
	r, err = c.ArmMotion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.MotionAllowed || !r.CuttingAllowed || len(r.Blockers) != 0 {
		t.Fatalf("expected armed simulator motion & cutting allowed, got motion=%v cutting=%v blockers=%v diags=%+v", r.MotionAllowed, r.CuttingAllowed, r.Blockers, r.Diagnostics)
	}

	// Fault diagnostics on simulator (Unhomed and SpindleRPM are initialized at simulator start).
	faulted := machine(t, simulator.Faults{Unhomed: true, OpenCover: true, EmergencyStop: true, SpindleRPM: 1200, ProbeInput: true, CalibrationInput: true})
	r, err = faulted.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed || r.CuttingAllowed {
		t.Fatal("faulted simulator should not allow motion or cutting")
	}
	for _, code := range []string{DiagNotHomed, DiagEstopActive, DiagSpindleActive, DiagNotArmed} {
		if !hasDiagnostic(r.Diagnostics, code, SeverityBlocker) {
			t.Fatalf("expected blocker diagnostic %q, got %+v", code, r.Diagnostics)
		}
	}
	for _, code := range []string{DiagLidOpen, DiagProbeTriggered, DiagSetterTriggered} {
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

	// Before cover input verification, Machining permits non-spindle motion (probing/jogging)
	// while disallowing cutting and emitting a lid_unverified warning.
	r, err := c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.MotionAllowed {
		t.Fatalf("machining with unverified lid should allow non-spindle motion, got blockers=%v", r.Blockers)
	}
	if r.CuttingAllowed {
		t.Fatal("machining with unverified lid must report CuttingAllowed=false")
	}
	if slices.Contains(r.Blockers, "Physical motion is disabled in this executable.") {
		t.Fatalf("machining capability must not report physical motion disabled: %v", r.Blockers)
	}
	if slices.Contains(r.Blockers, "Motion session is not armed.") {
		t.Fatalf("machining capability must not require simulator arming: %v", r.Blockers)
	}
	if !hasDiagnostic(r.Diagnostics, DiagLidUnverified, SeverityWarning) {
		t.Fatalf("expected lid_unverified warning, got %+v", r.Diagnostics)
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

	// Now homed, idle, safe Machining session with closed lid allows both motion and cutting.
	r, err = c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.MotionAllowed || !r.CuttingAllowed || len(r.Blockers) != 0 {
		t.Fatalf("expected Machining MotionAllowed=true CuttingAllowed=true, got motion=%v cutting=%v blockers=%v diags=%+v", r.MotionAllowed, r.CuttingAllowed, r.Blockers, r.Diagnostics)
	}

	// Open lid keeps non-spindle MotionAllowed=true while blocking CuttingAllowed=false with lid_open warning.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", OpenCover: true})
	r, err = c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.MotionAllowed || r.CuttingAllowed || !hasDiagnostic(r.Diagnostics, DiagLidOpen, SeverityWarning) {
		t.Fatalf("expected open cover MotionAllowed=true CuttingAllowed=false with lid_open warning, got motion=%v cutting=%v diags=%+v", r.MotionAllowed, r.CuttingAllowed, r.Diagnostics)
	}
	if !strings.Contains(strings.Join(r.Notes, " "), "Enclosure lid is open") {
		t.Fatalf("expected 'Enclosure lid is open' note, got %v", r.Notes)
	}

	// E-stop blocks Machining with estop_active.
	sim.SetFaults(simulator.Faults{Version: "2.2.0c", EmergencyStop: true})
	r, err = c.Readiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.MotionAllowed || r.CuttingAllowed || !hasDiagnostic(r.Diagnostics, DiagEstopActive, SeverityBlocker) {
		t.Fatalf("expected estop_active blocker, got allowed=%v cutting=%v diags=%+v", r.MotionAllowed, r.CuttingAllowed, r.Diagnostics)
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
	if r.MotionAllowed || r.CuttingAllowed {
		t.Fatal("ReadOnly should not allow motion or cutting")
	}
	if !slices.Contains(r.Blockers, "Physical motion is disabled in this executable.") {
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
	if !strings.Contains(strings.Join(r.Blockers, " "), "Setup & stock → Indicate") {
		t.Fatalf("expected updated nav copy 'Setup & stock → Indicate', got %v", r.Blockers)
	}
	if !hasDiagnostic(r.Diagnostics, DiagCapabilityRestricted, SeverityBlocker) {
		t.Fatalf("expected capability_restricted diagnostic for JawIndication, got %+v", r.Diagnostics)
	}
}

func TestReadinessDisconnectedEmitsBlocker(t *testing.T) {
	ctx := context.Background()
	c, err := Open(ctx, Config{
		Target:       "127.0.0.1:1",
		Protocol:     "framed",
		Capability:   ReadOnly,
		AllowOffline: true,
		Timeout:      200 * time.Millisecond,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	r, err := c.Readiness(ctx)
	if !errors.Is(err, ErrDisconnected) {
		t.Fatalf("expected ErrDisconnected, got %v", err)
	}
	if !hasDiagnostic(r.Diagnostics, DiagDisconnected, SeverityBlocker) {
		t.Fatalf("expected disconnected blocker diagnostic when offline, got %+v", r.Diagnostics)
	}
}
