package carvera

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestAutonomyDefaultsAndValidation(t *testing.T) {
	c := machine(t, simulator.Faults{})

	pol, err := c.Autonomy()
	if err != nil {
		t.Fatal(err)
	}
	if pol.Level != AutonomyPropose || pol.MaxAgentJogMM != 5.0 || pol.AllowFeedOverride || pol.AllowMDI {
		t.Fatalf("unexpected default autonomy policy: %+v", pol)
	}

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	saved, err := c.SetAutonomy(AutonomyPolicy{
		Level:             AutonomySupervisedRun,
		MaxAgentJogMM:     10.0,
		AllowFeedOverride: true,
		AllowMDI:          false,
		UpdatedBy:         "operator-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Level != AutonomySupervisedRun || saved.MaxAgentJogMM != 10.0 || !saved.AllowFeedOverride || saved.UpdatedAt.IsZero() {
		t.Fatalf("unexpected saved policy: %+v", saved)
	}

	select {
	case ev := <-events:
		if ev.Kind != "autonomy" {
			t.Fatalf("expected autonomy event, got %q", ev.Kind)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for autonomy event")
	}

	// Default MaxAgentJogMM when zero.
	saved, err = c.SetAutonomy(AutonomyPolicy{Level: AutonomySupervisedProbe})
	if err != nil || saved.MaxAgentJogMM != 5.0 {
		t.Fatalf("expected default MaxAgentJogMM=5.0, got %+v err=%v", saved, err)
	}

	// Validation errors.
	if _, err := c.SetAutonomy(AutonomyPolicy{Level: "invalid"}); err == nil {
		t.Fatal("accepted invalid autonomy level")
	}
	for _, badJog := range []float64{-1, 0.05, 25.1, math.NaN(), math.Inf(1)} {
		if _, err := c.SetAutonomy(AutonomyPolicy{Level: AutonomyPropose, MaxAgentJogMM: badJog}); err == nil {
			t.Fatalf("accepted invalid MaxAgentJogMM %v", badJog)
		}
	}
}

func TestAutonomyFullSimForbiddenOnHardware(t *testing.T) {
	sim, err := simulator.StartProtocol("framed", simulator.Faults{Version: "2.2.0c"})
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()

	dbPath := filepath.Join(t.TempDir(), "hw.db")
	hw, err := Open(context.Background(), Config{
		Target:           sim.Address(),
		Protocol:         "framed",
		Capability:       Machining,
		ExpectedModel:    "CA1, 2, 0, 0",
		ExpectedFirmware: "2.2.0c",
		Database:         dbPath,
		PollInterval:     time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer hw.Close()

	if _, err := hw.SetAutonomy(AutonomyPolicy{Level: AutonomyFullSim}); err == nil {
		t.Fatal("autonomous_sim must be rejected on physical hardware")
	}

	// Defense-in-depth: even if autonomous_sim were written directly to storage,
	// Autonomy() on physical hardware downgrades effective level to propose.
	if err := hw.store.setSetting(autonomyPolicySettingKey, AutonomyPolicy{Level: AutonomyFullSim, MaxAgentJogMM: 5}); err != nil {
		t.Fatal(err)
	}
	got, err := hw.Autonomy()
	if err != nil {
		t.Fatal(err)
	}
	if got.Level != AutonomyPropose {
		t.Fatalf("expected hardware downgrade to propose, got %q", got.Level)
	}

	// On the embedded simulator, autonomous_sim is permitted.
	simCtrl := machine(t, simulator.Faults{})
	if _, err := simCtrl.SetAutonomy(DefaultAutonomyPolicyFor(AutonomyFullSim)); err != nil {
		t.Fatalf("expected autonomous_sim to succeed on simulator, got %v", err)
	}
}

func TestAutonomyEvaluationMatrix(t *testing.T) {
	c := machine(t, simulator.Faults{})

	type expect struct {
		allowed  bool
		approval bool
	}

	matrix := []struct {
		name   string
		policy AutonomyPolicy
		checks map[ActionClass]expect
	}{
		{
			name:   "observe",
			policy: AutonomyPolicy{Level: AutonomyObserve},
			checks: map[ActionClass]expect{
				ActionRead:       {true, false},
				ActionPlan:       {true, false},
				ActionUpload:     {false, false},
				ActionManualMove: {false, false},
				ActionProbe:      {false, false},
				ActionSetWCS:     {false, false},
				ActionToolChange: {false, false},
				ActionJobStart:   {false, false},
				ActionOverride:   {false, false},
				ActionMDI:        {false, false},
				ActionFirmware:   {false, false},
			},
		},
		{
			name:   "propose",
			policy: AutonomyPolicy{Level: AutonomyPropose},
			checks: map[ActionClass]expect{
				ActionRead:       {true, false},
				ActionPlan:       {true, false},
				ActionUpload:     {true, false},
				ActionManualMove: {false, true},
				ActionProbe:      {false, true},
				ActionSetWCS:     {false, true},
				ActionToolChange: {false, true},
				ActionJobStart:   {false, true},
				ActionOverride:   {false, true},
				ActionMDI:        {false, false},
				ActionFirmware:   {false, true},
			},
		},
		{
			name:   "supervised_probe",
			policy: AutonomyPolicy{Level: AutonomySupervisedProbe, AllowFeedOverride: false, AllowMDI: false},
			checks: map[ActionClass]expect{
				ActionRead:       {true, false},
				ActionPlan:       {true, false},
				ActionUpload:     {true, false},
				ActionManualMove: {true, false},
				ActionProbe:      {true, false},
				ActionSetWCS:     {true, false},
				ActionToolChange: {false, true},
				ActionJobStart:   {false, true},
				ActionOverride:   {false, true},
				ActionMDI:        {false, false},
				ActionFirmware:   {false, true},
			},
		},
		{
			name:   "supervised_run",
			policy: DefaultAutonomyPolicyFor(AutonomySupervisedRun),
			checks: map[ActionClass]expect{
				ActionRead:       {true, false},
				ActionPlan:       {true, false},
				ActionUpload:     {true, false},
				ActionManualMove: {true, false},
				ActionProbe:      {true, false},
				ActionSetWCS:     {true, false},
				ActionToolChange: {false, true},
				ActionJobStart:   {true, false},
				ActionOverride:   {true, false},
				ActionMDI:        {false, false},
				ActionFirmware:   {false, true},
			},
		},
		{
			name:   "autonomous_sim_with_mdi",
			policy: AutonomyPolicy{Level: AutonomyFullSim, AllowFeedOverride: true, AllowMDI: true},
			checks: map[ActionClass]expect{
				ActionRead:       {true, false},
				ActionPlan:       {true, false},
				ActionUpload:     {true, false},
				ActionManualMove: {true, false},
				ActionProbe:      {true, false},
				ActionSetWCS:     {true, false},
				ActionToolChange: {true, false},
				ActionJobStart:   {true, false},
				ActionOverride:   {true, false},
				ActionMDI:        {true, false},
				ActionFirmware:   {true, false},
			},
		},
	}

	for _, tc := range matrix {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.SetAutonomy(tc.policy); err != nil {
				t.Fatal(err)
			}
			for action, want := range tc.checks {
				dec, err := c.EvaluateAutonomy(action, "mcp")
				if err != nil {
					t.Fatalf("action %s: %v", action, err)
				}
				if dec.Allowed != want.allowed || dec.RequiresApproval != want.approval {
					t.Fatalf("level=%s action=%s: got allowed=%v approval=%v (code=%s), want allowed=%v approval=%v",
						tc.policy.Level, action, dec.Allowed, dec.RequiresApproval, dec.Code, want.allowed, want.approval)
				}
			}
			// Human actors always bypass agent approval gating.
			for _, actor := range []string{"human", "web", "operator", " Human "} {
				dec, err := c.EvaluateAutonomy(ActionJobStart, actor)
				if err != nil || !dec.Allowed || dec.RequiresApproval {
					t.Fatalf("human actor %q should bypass agent gating: %+v err=%v", actor, dec, err)
				}
			}
		})
	}

	if _, err := c.EvaluateAutonomy(ActionClass("bogus"), "agent"); err == nil {
		t.Fatal("expected error for unknown action class")
	}
}
