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

	// Real-hardware autonomous mode is permitted on Machining hardware, permits
	// software motion/tool staging/job start/MDI/overrides, still gates firmware,
	// and automatically steps down to supervised_run on Alarm transition.
	saved, err := hw.SetAutonomy(DefaultAutonomyPolicyFor(AutonomyFull))
	if err != nil {
		t.Fatalf("expected autonomous to succeed on physical hardware, got %v", err)
	}
	if saved.Level != AutonomyFull || !saved.AllowFeedOverride || !saved.AllowMDI || saved.MaxAgentJogMM != 25.0 {
		t.Fatalf("unexpected autonomous default policy: %+v", saved)
	}
	for _, allowed := range []ActionClass{
		ActionUpload, ActionManualMove, ActionProbe, ActionSetWCS,
		ActionToolChange, ActionJobStart, ActionOverride, ActionMDI,
	} {
		dec, err := hw.EvaluateAutonomy(allowed, "mcp")
		if err != nil || !dec.Allowed || dec.RequiresApproval {
			t.Fatalf("autonomous should allow %s directly, got %+v err=%v", allowed, dec, err)
		}
	}
	fwDec, err := hw.EvaluateAutonomy(ActionFirmware, "mcp")
	if err != nil || fwDec.Allowed || !fwDec.RequiresApproval {
		t.Fatalf("autonomous must keep firmware human-approved, got %+v err=%v", fwDec, err)
	}

	// Alarm transition must auto-downgrade autonomous -> supervised_run, reset AllowMDI & MaxAgentJogMM, and log an agent action.
	hw.RecordTelemetrySample(TelemetrySample{At: time.Now().UTC(), State: "Idle"})
	hw.RecordTelemetrySample(TelemetrySample{At: time.Now().UTC().Add(time.Second), State: "Alarm"})
	afterAlarm, err := hw.Autonomy()
	if err != nil {
		t.Fatal(err)
	}
	if afterAlarm.Level != AutonomySupervisedRun || afterAlarm.AllowMDI || afterAlarm.MaxAgentJogMM > 5.0 || afterAlarm.UpdatedBy != "safety-auto-downgrade" {
		t.Fatalf("expected Alarm to auto-downgrade autonomous -> supervised_run (AllowMDI=false, MaxAgentJog<=5), got %+v", afterAlarm)
	}
	acts := hw.AgentActivity(5)
	if len(acts) == 0 || acts[0].Tool != "autonomy_safety" || acts[0].Status != "error" {
		t.Fatalf("expected safety-auto-downgrade AgentAction recorded, got %+v", acts)
	}

	// Re-arm autonomous and verify normal machine disconnect / power-off does NOT downgrade autonomous.
	if _, err := hw.SetAutonomy(DefaultAutonomyPolicyFor(AutonomyFull)); err != nil {
		t.Fatal(err)
	}
	if hw.session.onDrop != nil {
		hw.session.onDrop(ErrDisconnected)
	}
	afterDrop, err := hw.Autonomy()
	if err != nil {
		t.Fatal(err)
	}
	if afterDrop.Level != AutonomyFull || !afterDrop.AllowMDI || afterDrop.MaxAgentJogMM != 25.0 {
		t.Fatalf("expected normal disconnect to preserve autonomous policy, got %+v", afterDrop)
	}

	// Re-arm autonomous and verify a watchdog safety hold fault also auto-downgrades.
	if _, err := hw.SetAutonomy(DefaultAutonomyPolicyFor(AutonomyFull)); err != nil {
		t.Fatal(err)
	}
	if _, err := hw.SetWatchdogPolicy(WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    25,
		MinTargetRPM:       3000,
		ConsecutiveSamples: 2,
		MaxSpindleTempC:    60,
		Action:             "hold",
	}); err != nil {
		t.Fatal(err)
	}
	hot := 75.0
	hw.RecordTelemetrySample(TelemetrySample{
		At:           time.Now().UTC().Add(2 * time.Second),
		State:        "Run",
		SpindleTempC: &hot,
	})
	hw.RecordTelemetrySample(TelemetrySample{
		At:           time.Now().UTC().Add(3 * time.Second),
		State:        "Run",
		SpindleTempC: &hot,
	})
	afterWatchdog, err := hw.Autonomy()
	if err != nil {
		t.Fatal(err)
	}
	if afterWatchdog.Level != AutonomySupervisedRun || afterWatchdog.AllowMDI || afterWatchdog.MaxAgentJogMM > 5.0 || afterWatchdog.UpdatedBy != "safety-auto-downgrade" {
		t.Fatalf("expected watchdog hold fault to auto-downgrade autonomous -> supervised_run, got %+v", afterWatchdog)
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
