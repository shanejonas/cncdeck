package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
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
