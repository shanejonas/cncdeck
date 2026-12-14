package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestApprovalLifecycleApproveRejectAndExpiry(t *testing.T) {
	c := machine(t, simulator.Faults{})

	// Observe level forbids creating proposals.
	if _, err := c.SetAutonomy(AutonomyPolicy{Level: AutonomyObserve}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionManualMove,
		Kind:    "manual_jog",
		Title:   "Jog X +1 mm",
		Summary: "Step X axis +1 mm",
		Payload: json.RawMessage(`{"axis":"X","distance_mm":1}`),
	}); err == nil {
		t.Fatal("observe level must forbid creating proposals")
	}

	// Switch back to propose level.
	if _, err := c.SetAutonomy(AutonomyPolicy{Level: AutonomyPropose}); err != nil {
		t.Fatal(err)
	}

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	p1, err := c.CreateProposal(ProposalRequest{
		Actor:         "mcp",
		Action:        ActionManualMove,
		Kind:          "manual_jog",
		Title:         "Jog X +2 mm",
		Summary:       "Move X toward fixture",
		Payload:       json.RawMessage(`{"axis":"X","distance_mm":2}`),
		ReviewSummary: json.RawMessage(`{"clearance":"ok"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if p1.State != ProposalPending || p1.ID == "" || p1.ExpiresAt.Before(p1.CreatedAt) {
		t.Fatalf("unexpected proposal: %+v", p1)
	}

	select {
	case ev := <-events:
		if ev.Kind != "approval_created" {
			t.Fatalf("expected approval_created event, got %q", ev.Kind)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for approval_created")
	}

	// Create a second proposal that will be rejected.
	time.Sleep(5 * time.Millisecond)
	p2, err := c.CreateProposal(ProposalRequest{
		Actor:   "agent",
		Action:  ActionToolChange,
		Kind:    "prepare_tool",
		Title:   "Load T2",
		Summary: "Prepare 1/8 endmill",
		Payload: json.RawMessage(`{"tool":2}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// List newest first.
	pending, err := c.ListProposals(ProposalPending)
	if err != nil || len(pending) != 2 || pending[0].ID != p2.ID || pending[1].ID != p1.ID {
		t.Fatalf("unexpected pending list: %+v err=%v", pending, err)
	}

	// Reject p2.
	rej, err := c.RejectProposal(p2.ID, "alice", "wrong tool number")
	if err != nil {
		t.Fatal(err)
	}
	if rej.State != ProposalRejected || rej.DecidedBy != "alice" || rej.DecisionNote != "wrong tool number" || rej.DecidedAt == nil {
		t.Fatalf("unexpected rejected proposal: %+v", rej)
	}
	if _, err := c.RejectProposal(p2.ID, "alice", "again"); !errors.Is(err, ErrProposalDecided) {
		t.Fatalf("expected ErrProposalDecided, got %v", err)
	}

	// Approve p1 with a custom executor that succeeds.
	called := false
	approved, err := c.ApproveProposal(context.Background(), p1.ID, "bob", "looks safe", func(ctx context.Context, prop Proposal) (string, error) {
		called = true
		if prop.State != ProposalExecuting {
			t.Errorf("expected proposal state executing inside executor, got %q", prop.State)
		}
		return "rec-12345", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called || approved.State != ProposalCompleted || approved.ExecutionRecordID != "rec-12345" || approved.DecidedBy != "bob" {
		t.Fatalf("unexpected approved proposal: %+v", approved)
	}
	if _, err := c.ApproveProposal(context.Background(), p1.ID, "bob", "retry", nil); !errors.Is(err, ErrProposalDecided) {
		t.Fatalf("expected ErrProposalDecided on double-approve, got %v", err)
	}

	// Approve with failing executor marks proposal failed.
	pFail, err := c.CreateProposal(ProposalRequest{
		Action: ActionProbe,
		Kind:   "stock_probe",
		Title:  "Probe stock",
	})
	if err != nil {
		t.Fatal(err)
	}
	failedProp, err := c.ApproveProposal(context.Background(), pFail.ID, "bob", "run", func(ctx context.Context, prop Proposal) (string, error) {
		return "", errors.New("probe contact failed")
	})
	if err == nil {
		t.Fatal("expected execution error")
	}
	if failedProp.State != ProposalFailed || failedProp.Error != "probe contact failed" {
		t.Fatalf("unexpected failed proposal: %+v", failedProp)
	}

	// Expiry behavior.
	pExp, err := c.CreateProposal(ProposalRequest{
		Action: ActionManualMove,
		Kind:   "manual_home",
		Title:  "Expiring home",
		TTL:    15 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	expiredList, err := c.ListProposals(ProposalExpired)
	if err != nil || len(expiredList) != 1 || expiredList[0].ID != pExp.ID {
		t.Fatalf("expected pExp to be lazily expired: %+v err=%v", expiredList, err)
	}
	if _, err := c.ApproveProposal(context.Background(), pExp.ID, "bob", "", nil); !errors.Is(err, ErrProposalDecided) {
		t.Fatalf("expected ErrProposalDecided for already-expired proposal, got %v", err)
	}

	// Expiry triggered directly on ApproveProposal before ListProposals runs.
	pExp2, err := c.CreateProposal(ProposalRequest{
		Action: ActionManualMove,
		Kind:   "manual_home",
		Title:  "Direct expiry",
		TTL:    15 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	expProp, err := c.ApproveProposal(context.Background(), pExp2.ID, "bob", "", nil)
	if !errors.Is(err, ErrProposalExpired) || expProp.State != ProposalExpired {
		t.Fatalf("expected ErrProposalExpired, got prop=%+v err=%v", expProp, err)
	}
}

func TestApprovalBuiltInDispatcherAndRestartPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "approvals.db")
	c, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	// Pending proposal survives close and reopen (reconcile must not mark it unknown).
	pendingProp, err := c.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionManualMove,
		Kind:    "manual_home",
		Title:   "Home axes",
		Summary: "Run homing cycle",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()

	c2, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	reloaded, err := c2.GetProposal(pendingProp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State != ProposalPending {
		t.Fatalf("expected pending proposal after restart, got %+v", reloaded)
	}

	// Arm simulator and execute manual_home through nil built-in dispatcher.
	if _, err := c2.ArmMotion(context.Background()); err != nil {
		t.Fatal(err)
	}
	doneHome, err := c2.ApproveProposal(context.Background(), pendingProp.ID, "operator", "home now", nil)
	if err != nil {
		t.Fatalf("built-in manual_home dispatch failed: %v", err)
	}
	if doneHome.State != ProposalCompleted || doneHome.ExecutionRecordID == "" {
		t.Fatalf("unexpected completed home proposal: %+v", doneHome)
	}
	until(t, c2, doneHome.ExecutionRecordID, "completed")

	// Built-in start_job dispatch.
	job := prepared(t, c2)
	payload, _ := json.Marshal(map[string]string{"job_id": job.ID})
	jobProp, err := c2.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionJobStart,
		Kind:    "start_job",
		Title:   "Start prepared job",
		Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneJob, err := c2.ApproveProposal(context.Background(), jobProp.ID, "operator", "run cut", nil)
	if err != nil {
		t.Fatalf("built-in start_job dispatch failed: %v", err)
	}
	if doneJob.State != ProposalCompleted || doneJob.ExecutionRecordID == "" {
		t.Fatalf("unexpected completed start_job proposal: %+v", doneJob)
	}
	until(t, c2, doneJob.ExecutionRecordID, "completed")

	// Built-in unknown kind fails cleanly.
	unknownProp, err := c2.CreateProposal(ProposalRequest{
		Action: ActionMDI,
		Kind:   "mdi_command",
		Title:  "Custom MDI",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c2.ApproveProposal(context.Background(), unknownProp.ID, "operator", "", nil)
	if err == nil || res.State != ProposalFailed {
		t.Fatalf("expected failure for unsupported built-in kind, got res=%+v err=%v", res, err)
	}
}

func TestApprovalDeduplicationErrBusyAndReconciliation(t *testing.T) {
	ctx := context.Background()
	tool, target, tlo := 11, -1, -10.0
	c, sim := openMachiningController(t, simulator.Faults{
		Version:      "2.2.0c",
		MotionDelay:  10 * time.Millisecond,
		ToolNumber:   &tool,
		TargetTool:   &target,
		ToolOffset:   &tlo,
		StockFixture: &simulator.StockFixture{},
	})
	setupProfile(t, c)

	if _, err := c.SetAutonomy(AutonomyPolicy{Level: AutonomyPropose}); err != nil {
		t.Fatal(err)
	}

	// 1. Deduplication: identical pending kind + canonical payload returns same ID and refreshes metadata.
	p1, err := c.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionManualMove,
		Kind:    "manual_jog",
		Title:   "Jog X +5",
		Summary: "Initial",
		Payload: json.RawMessage(`{"axis":"X", "distance_mm": 5}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	p1Dup, err := c.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionManualMove,
		Kind:    "manual_jog",
		Title:   "Jog X +5 (updated)",
		Summary: "Updated summary",
		Payload: json.RawMessage(`{"distance_mm":5,"axis":"X"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if p1Dup.ID != p1.ID || p1Dup.Title != "Jog X +5 (updated)" || p1Dup.Summary != "Updated summary" {
		t.Fatalf("expected deduplicated proposal with same ID %q, got %+v", p1.ID, p1Dup)
	}
	pending, err := c.ListProposals(ProposalPending)
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected 1 pending proposal after dedup, got %d (%+v)", len(pending), pending)
	}

	// 2. ErrBusy before dispatch leaves proposal pending instead of permanently failing it.
	busyRes, err := c.ApproveProposal(ctx, p1.ID, "operator", "try while busy", func(ctx context.Context, prop Proposal) (string, error) {
		return "", ErrBusy
	})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy, got %v", err)
	}
	if busyRes.State != ProposalPending || busyRes.Error != "" {
		t.Fatalf("expected ErrBusy to leave proposal pending, got %+v", busyRes)
	}
	// Retry once machine is idle succeeds.
	okRes, err := c.ApproveProposal(ctx, p1.ID, "operator", "retry", func(ctx context.Context, prop Proposal) (string, error) {
		return "rec-ok", nil
	})
	if err != nil || okRes.State != ProposalCompleted || okRes.ExecutionRecordID != "rec-ok" {
		t.Fatalf("expected retry after ErrBusy to complete, got %+v err=%v", okRes, err)
	}

	// 3. ApproveProposal on prepare_tool(11) when T11 is already loaded & Idle with valid TLO
	// resolves cleanly as completed without sending M491 or M6!
	cmdsBefore := len(sim.Commands())
	pLoaded, err := c.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionToolChange,
		Kind:    "prepare_tool",
		Title:   "Prepare tool T11",
		Payload: json.RawMessage(`{"tool":11}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := c.ApproveProposal(ctx, pLoaded.ID, "operator", "", nil)
	if err != nil {
		t.Fatalf("ApproveProposal for already-loaded T11 failed: %v", err)
	}
	if reconciled.State != ProposalCompleted || !strings.Contains(reconciled.DecisionNote, "already loaded") {
		t.Fatalf("expected already-loaded reconciliation, got %+v", reconciled)
	}
	for _, cmd := range sim.Commands()[cmdsBefore:] {
		if strings.HasPrefix(cmd, "M491") || strings.HasPrefix(cmd, "M6") {
			t.Fatalf("expected no redundant M491/M6 when tool already loaded, saw %q", cmd)
		}
	}

	// 4. ApproveProposal on prepare_tool(2) when T2 tool change is already in-flight resolves as superseded.
	pInFlight, err := c.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionToolChange,
		Kind:    "prepare_tool",
		Title:   "Prepare tool T2",
		Payload: json.RawMessage(`{"tool":2}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.toolChangeRunning = true
	c.toolChangeTarget = 2
	c.mu.Unlock()
	supInFlight, err := c.ApproveProposal(ctx, pInFlight.ID, "operator", "", nil)
	c.mu.Lock()
	c.toolChangeRunning = false
	c.toolChangeTarget = 0
	c.mu.Unlock()
	if err != nil {
		t.Fatalf("ApproveProposal while matching tool change in-flight failed: %v", err)
	}
	if supInFlight.State != ProposalSuperseded || !strings.Contains(supInFlight.DecisionNote, "already in progress") {
		t.Fatalf("expected in-flight tool change to resolve as superseded, got %+v", supInFlight)
	}

	// 5. Direct Manual("home") supersedes pending manual_home proposal.
	pHome, err := c.CreateProposal(ProposalRequest{
		Actor:  "mcp",
		Action: ActionManualMove,
		Kind:   "manual_home",
		Title:  "Home XYZ",
	})
	if err != nil {
		t.Fatal(err)
	}
	homeRec, err := c.Manual(ctx, "home", ManualRequest{Confirmed: true}, "direct-home-key")
	if err != nil {
		t.Fatalf("Manual(home): %v", err)
	}
	until(t, c, homeRec.ID, "completed")
	gotHome, err := c.GetProposal(pHome.ID)
	if err != nil || gotHome.State != ProposalSuperseded || gotHome.ExecutionRecordID != homeRec.ID {
		t.Fatalf("expected manual_home proposal to be superseded by direct Manual(home), got %+v err=%v", gotHome, err)
	}

	// 6. Direct Manual("clear-alarm") supersedes pending manual_clear_alarm proposal.
	if _, err := c.Control(ctx, "halt"); err != nil {
		t.Fatalf("halt: %v", err)
	}
	pClear, err := c.CreateProposal(ProposalRequest{
		Actor:  "mcp",
		Action: ActionManualMove,
		Kind:   "manual_clear_alarm",
		Title:  "Clear alarm",
	})
	if err != nil {
		t.Fatal(err)
	}
	clearRec, err := c.Manual(ctx, "clear-alarm", ManualRequest{Confirmed: true}, "direct-clear-key")
	if err != nil {
		t.Fatalf("Manual(clear-alarm): %v", err)
	}
	until(t, c, clearRec.ID, "completed")
	gotClear, err := c.GetProposal(pClear.ID)
	if err != nil || gotClear.State != ProposalSuperseded || gotClear.ExecutionRecordID != clearRec.ID {
		t.Fatalf("expected manual_clear_alarm proposal to be superseded, got %+v err=%v", gotClear, err)
	}

	// 7. Re-home after alarm clear, then verify direct CalibrateTool supersedes pending calibrate_tool proposal.
	reHomeRec, err := c.Manual(ctx, "home", ManualRequest{Confirmed: true}, "direct-rehome-key")
	if err != nil {
		t.Fatalf("Manual(re-home): %v", err)
	}
	until(t, c, reHomeRec.ID, "completed")
	pCal, err := c.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionToolChange,
		Kind:    "calibrate_tool",
		Title:   "Calibrate T11",
		Payload: json.RawMessage(`{"tool":11}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	calRec, err := c.CalibrateTool(ctx, 11, true)
	if err != nil {
		t.Fatalf("CalibrateTool(11): %v", err)
	}
	until(t, c, calRec.ID, "completed")
	gotCal, err := c.GetProposal(pCal.ID)
	if err != nil || gotCal.State != ProposalSuperseded || gotCal.ExecutionRecordID != calRec.ID {
		t.Fatalf("expected calibrate_tool proposal to be superseded, got %+v err=%v", gotCal, err)
	}

	// 8. Direct StartJob supersedes pending start_job proposal for the same job_id.
	cSim := machine(t, simulator.Faults{})
	job := prepared(t, cSim)
	jobPayload, _ := json.Marshal(map[string]string{"job_id": job.ID})
	pJob, err := cSim.CreateProposal(ProposalRequest{
		Actor:   "mcp",
		Action:  ActionJobStart,
		Kind:    "start_job",
		Title:   "Start job",
		Payload: jobPayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	startOp, err := cSim.StartJob(ctx, job.ID, "direct-start-job-key")
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	until(t, cSim, startOp.ID, "completed")
	gotJobProp, err := cSim.GetProposal(pJob.ID)
	if err != nil || gotJobProp.State != ProposalSuperseded || gotJobProp.ExecutionRecordID != startOp.ID {
		t.Fatalf("expected start_job proposal to be superseded by direct StartJob, got %+v err=%v", gotJobProp, err)
	}
}
