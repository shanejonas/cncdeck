package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	approvalRecordKind = "approval"
	defaultProposalTTL = 10 * time.Minute
	maxProposalTTL     = 24 * time.Hour
)

// Proposal lifecycle states.
const (
	ProposalPending   = "pending"
	ProposalApproved  = "approved"
	ProposalRejected  = "rejected"
	ProposalExpired   = "expired"
	ProposalExecuting = "executing"
	ProposalCompleted = "completed"
	ProposalFailed    = "failed"
)

var (
	ErrProposalNotFound = errors.New("approval proposal not found")
	ErrProposalExpired  = errors.New("approval proposal has expired")
	ErrProposalDecided  = errors.New("approval proposal is no longer pending")
)

// Proposal represents an agent-submitted machine action awaiting human operator approval.
type Proposal struct {
	ID                string          `json:"id"`
	State             string          `json:"state"`
	Actor             string          `json:"actor"`
	Action            ActionClass     `json:"action"`
	Kind              string          `json:"kind"`
	Title             string          `json:"title"`
	Summary           string          `json:"summary"`
	Payload           json.RawMessage `json:"payload,omitempty"`
	ReviewSummary     json.RawMessage `json:"review_summary,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	ExpiresAt         time.Time       `json:"expires_at"`
	DecidedAt         *time.Time      `json:"decided_at,omitempty"`
	DecidedBy         string          `json:"decided_by,omitempty"`
	DecisionNote      string          `json:"decision_note,omitempty"`
	ExecutionRecordID string          `json:"execution_record_id,omitempty"`
	Error             string          `json:"error,omitempty"`
}

// ProposalRequest contains the caller-supplied fields when creating an approval proposal.
type ProposalRequest struct {
	Actor         string          `json:"actor"`
	Action        ActionClass     `json:"action"`
	Kind          string          `json:"kind"`
	Title         string          `json:"title"`
	Summary       string          `json:"summary"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	ReviewSummary json.RawMessage `json:"review_summary,omitempty"`
	TTL           time.Duration   `json:"ttl,omitempty"`
}

func recordStateForProposal(state string) string {
	switch state {
	case ProposalPending:
		// "ready" is recognized by store.reconcile() so pending proposals survive restarts.
		return "ready"
	case ProposalApproved, ProposalExecuting:
		return "running"
	case ProposalCompleted:
		return "completed"
	case ProposalRejected:
		return "canceled"
	case ProposalExpired:
		return "superseded"
	case ProposalFailed:
		return "failed"
	default:
		return "unknown"
	}
}

func cloneProposal(p Proposal) Proposal {
	if p.Payload != nil {
		p.Payload = append(json.RawMessage(nil), p.Payload...)
	}
	if p.ReviewSummary != nil {
		p.ReviewSummary = append(json.RawMessage(nil), p.ReviewSummary...)
	}
	if p.DecidedAt != nil {
		ts := *p.DecidedAt
		p.DecidedAt = &ts
	}
	return p
}

func (c *Controller) saveProposalLocked(p Proposal, rec *Record) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if rec == nil {
		rec = &Record{
			ID:              p.ID,
			Kind:            approvalRecordKind,
			RequestedAction: p.Kind,
			Name:            p.Title,
			CreatedAt:       p.CreatedAt,
		}
	}
	rec.Kind = approvalRecordKind
	rec.RequestedAction = p.Kind
	rec.Name = p.Title
	rec.State = recordStateForProposal(p.State)
	rec.Error = p.Error
	rec.Result = raw
	rec.Observations = append(rec.Observations, Observation{
		At:     time.Now().UTC(),
		State:  p.State,
		Detail: p.DecisionNote,
	})
	if len(rec.Observations) > 64 {
		rec.Observations = rec.Observations[len(rec.Observations)-64:]
	}
	if err := c.store.save(rec); err != nil {
		c.fatal = err
		c.Events.Publish("storage_error", err.Error())
		return err
	}
	return nil
}

func decodeProposalRecord(rec Record) (Proposal, error) {
	var p Proposal
	if err := json.Unmarshal(rec.Result, &p); err != nil {
		return Proposal{}, err
	}
	// If the service restarted while this proposal was executing, reflect the interrupted state.
	if rec.State == "unknown" && (p.State == ProposalExecuting || p.State == ProposalApproved) {
		p.State = ProposalFailed
		if p.Error == "" {
			p.Error = rec.Error
			if p.Error == "" {
				p.Error = "service restarted while proposal was executing; outcome is unknown"
			}
		}
	}
	return p, nil
}

// CreateProposal validates and persists a new pending approval proposal, publishing "approval_created".
// Returns an error when the autonomy policy is set to observe.
func (c *Controller) CreateProposal(req ProposalRequest) (Proposal, error) {
	policy, err := c.Autonomy()
	if err != nil {
		return Proposal{}, err
	}
	if policy.Level == AutonomyObserve {
		return Proposal{}, errors.New("autonomy level observe forbids creating approval proposals")
	}
	if !validActionClass(req.Action) {
		return Proposal{}, fmt.Errorf("unknown action class %q", req.Action)
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" || utf8.RuneCountInString(kind) > 64 {
		return Proposal{}, errors.New("proposal kind must contain 1–64 characters")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || utf8.RuneCountInString(title) > 160 {
		return Proposal{}, errors.New("proposal title must contain 1–160 characters")
	}
	summary := strings.TrimSpace(req.Summary)
	if utf8.RuneCountInString(summary) > 1000 {
		return Proposal{}, errors.New("proposal summary must be at most 1000 characters")
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "agent"
	}
	if utf8.RuneCountInString(actor) > 64 {
		return Proposal{}, errors.New("proposal actor must be at most 64 characters")
	}
	if len(req.Payload) > 0 && !json.Valid(req.Payload) {
		return Proposal{}, errors.New("proposal payload must be valid JSON")
	}
	if len(req.ReviewSummary) > 0 && !json.Valid(req.ReviewSummary) {
		return Proposal{}, errors.New("proposal review_summary must be valid JSON")
	}
	ttl := req.TTL
	if ttl <= 0 {
		ttl = defaultProposalTTL
	}
	if ttl > maxProposalTTL {
		return Proposal{}, errors.New("proposal TTL must be at most 24 hours")
	}

	now := time.Now().UTC()
	prop := Proposal{
		ID:            newID(),
		State:         ProposalPending,
		Actor:         actor,
		Action:        req.Action,
		Kind:          kind,
		Title:         title,
		Summary:       summary,
		Payload:       append(json.RawMessage(nil), req.Payload...),
		ReviewSummary: append(json.RawMessage(nil), req.ReviewSummary...),
		CreatedAt:     now,
		ExpiresAt:     now.Add(ttl),
	}

	c.mu.Lock()
	err = c.saveProposalLocked(prop, nil)
	c.mu.Unlock()
	if err != nil {
		return Proposal{}, err
	}
	c.Events.Publish("approval_created", prop)
	return cloneProposal(prop), nil
}

// ListProposals returns stored proposals ordered newest first.
// Any pending proposal whose ExpiresAt has passed is marked expired before returning.
// If state is non-empty, only proposals matching that state are returned.
func (c *Controller) ListProposals(state string) ([]Proposal, error) {
	c.mu.Lock()
	rows, err := c.store.list(approvalRecordKind)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	now := time.Now().UTC()
	expiredEvents := make([]Proposal, 0)
	out := make([]Proposal, 0, len(rows))
	for _, rec := range rows {
		prop, err := decodeProposalRecord(rec)
		if err != nil {
			c.mu.Unlock()
			return nil, err
		}
		if prop.State == ProposalPending && !now.Before(prop.ExpiresAt) {
			prop.State = ProposalExpired
			if err := c.saveProposalLocked(prop, &rec); err != nil {
				c.mu.Unlock()
				return nil, err
			}
			expiredEvents = append(expiredEvents, cloneProposal(prop))
		}
		if state == "" || prop.State == state {
			out = append(out, cloneProposal(prop))
		}
	}
	c.mu.Unlock()

	for _, exp := range expiredEvents {
		c.Events.Publish("approval_updated", exp)
	}
	slices.SortFunc(out, func(a, b Proposal) int {
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.Before(b.CreatedAt) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// GetProposal retrieves a single proposal by ID, lazily expiring it if past ExpiresAt.
func (c *Controller) GetProposal(id string) (Proposal, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	if errors.Is(err, sql.ErrNoRows) {
		c.mu.Unlock()
		return Proposal{}, ErrProposalNotFound
	}
	if err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	if rec.Kind != approvalRecordKind {
		c.mu.Unlock()
		return Proposal{}, ErrProposalNotFound
	}
	prop, err := decodeProposalRecord(rec)
	if err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	expired := false
	if prop.State == ProposalPending && !time.Now().UTC().Before(prop.ExpiresAt) {
		prop.State = ProposalExpired
		if err := c.saveProposalLocked(prop, &rec); err != nil {
			c.mu.Unlock()
			return Proposal{}, err
		}
		expired = true
	}
	c.mu.Unlock()
	if expired {
		c.Events.Publish("approval_updated", prop)
	}
	return cloneProposal(prop), nil
}

// RejectProposal transitions a pending proposal to rejected and publishes "approval_updated".
func (c *Controller) RejectProposal(id, decidedBy, note string) (Proposal, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	if errors.Is(err, sql.ErrNoRows) {
		c.mu.Unlock()
		return Proposal{}, ErrProposalNotFound
	}
	if err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	if rec.Kind != approvalRecordKind {
		c.mu.Unlock()
		return Proposal{}, ErrProposalNotFound
	}
	prop, err := decodeProposalRecord(rec)
	if err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	now := time.Now().UTC()
	if prop.State == ProposalPending && !now.Before(prop.ExpiresAt) {
		prop.State = ProposalExpired
		_ = c.saveProposalLocked(prop, &rec)
		c.mu.Unlock()
		c.Events.Publish("approval_updated", prop)
		return cloneProposal(prop), ErrProposalExpired
	}
	if prop.State != ProposalPending {
		c.mu.Unlock()
		return cloneProposal(prop), ErrProposalDecided
	}
	decider := strings.TrimSpace(decidedBy)
	if decider == "" {
		decider = "operator"
	}
	prop.State = ProposalRejected
	prop.DecidedAt = &now
	prop.DecidedBy = decider
	prop.DecisionNote = strings.TrimSpace(note)
	if err := c.saveProposalLocked(prop, &rec); err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	c.mu.Unlock()
	c.Events.Publish("approval_updated", prop)
	return cloneProposal(prop), nil
}

// ApproveProposal transitions a pending proposal through approved -> executing -> completed/failed,
// running executor (or the built-in action dispatcher when executor is nil) and publishing
// "approval_updated" events.
func (c *Controller) ApproveProposal(ctx context.Context, id, decidedBy, note string, executor func(context.Context, Proposal) (string, error)) (Proposal, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	if errors.Is(err, sql.ErrNoRows) {
		c.mu.Unlock()
		return Proposal{}, ErrProposalNotFound
	}
	if err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	if rec.Kind != approvalRecordKind {
		c.mu.Unlock()
		return Proposal{}, ErrProposalNotFound
	}
	prop, err := decodeProposalRecord(rec)
	if err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	now := time.Now().UTC()
	if prop.State == ProposalPending && !now.Before(prop.ExpiresAt) {
		prop.State = ProposalExpired
		_ = c.saveProposalLocked(prop, &rec)
		c.mu.Unlock()
		c.Events.Publish("approval_updated", prop)
		return cloneProposal(prop), ErrProposalExpired
	}
	if prop.State != ProposalPending {
		c.mu.Unlock()
		return cloneProposal(prop), ErrProposalDecided
	}

	decider := strings.TrimSpace(decidedBy)
	if decider == "" {
		decider = "operator"
	}
	prop.DecidedAt = &now
	prop.DecidedBy = decider
	prop.DecisionNote = strings.TrimSpace(note)
	prop.State = ProposalApproved
	if err := c.saveProposalLocked(prop, &rec); err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	prop.State = ProposalExecuting
	if err := c.saveProposalLocked(prop, &rec); err != nil {
		c.mu.Unlock()
		return Proposal{}, err
	}
	c.mu.Unlock()
	c.Events.Publish("approval_updated", prop)

	if executor == nil {
		executor = c.executeProposal
	}
	execRecordID, execErr := executor(ctx, cloneProposal(prop))

	c.mu.Lock()
	if latest, getErr := c.store.get(id); getErr == nil {
		rec = latest
	}
	if execErr != nil {
		prop.State = ProposalFailed
		prop.Error = execErr.Error()
		if execRecordID != "" {
			prop.ExecutionRecordID = execRecordID
		}
	} else {
		prop.State = ProposalCompleted
		prop.ExecutionRecordID = execRecordID
		prop.Error = ""
	}
	saveErr := c.saveProposalLocked(prop, &rec)
	c.mu.Unlock()
	if saveErr != nil {
		return cloneProposal(prop), saveErr
	}
	c.Events.Publish("approval_updated", prop)
	return cloneProposal(prop), execErr
}

func (c *Controller) executeProposal(ctx context.Context, prop Proposal) (string, error) {
	key := "approval:" + prop.ID
	switch prop.Kind {
	case "manual_jog":
		var req ManualRequest
		if len(prop.Payload) > 0 {
			if err := json.Unmarshal(prop.Payload, &req); err != nil {
				return "", fmt.Errorf("invalid manual_jog payload: %w", err)
			}
		}
		if c.cfg.Capability == Simulation {
			_, _ = c.ArmMotion(ctx)
			minLim, maxLim := -350.0, 350.0
			feed := 300.0
			if req.Axis == "Z" {
				feed = 120.0
			}
			rec, err := c.Move(ctx, MoveSpec{
				Axis:            req.Axis,
				Distance:        req.Distance,
				Feed:            feed,
				Units:           "mm",
				CoordinateFrame: "machine",
				Minimum:         &minLim,
				Maximum:         &maxLim,
			}, key)
			return rec.ID, err
		}
		req.Confirmed = true
		rec, err := c.Manual(ctx, "jog", req, key)
		return rec.ID, err

	case "manual_home":
		if c.cfg.Capability == Simulation {
			_, _ = c.ArmMotion(ctx)
			rec, err := c.Home(ctx, key)
			return rec.ID, err
		}
		rec, err := c.Manual(ctx, "home", ManualRequest{Confirmed: true}, key)
		return rec.ID, err

	case "manual_clear_alarm":
		rec, err := c.Manual(ctx, "clear-alarm", ManualRequest{Confirmed: true}, key)
		return rec.ID, err

	case "manual_ext", "set_ext_vacuum":
		var req ManualRequest
		if len(prop.Payload) > 0 {
			if err := json.Unmarshal(prop.Payload, &req); err != nil {
				return "", fmt.Errorf("invalid manual_ext payload: %w", err)
			}
		}
		if req.Enabled != nil {
			_, err := c.SetEXTLive(ctx, *req.Enabled)
			return "", err
		}
		req.Confirmed = true
		rec, err := c.Manual(ctx, "ext", req, key)
		return rec.ID, err

	case "prepare_tool":
		var req struct {
			Tool int `json:"tool"`
		}
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid prepare_tool payload: %w", err)
		}
		rec, err := c.PrepareTool(ctx, req.Tool, true)
		return rec.ID, err

	case "calibrate_tool":
		var req struct {
			Tool int `json:"tool"`
		}
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid calibrate_tool payload: %w", err)
		}
		rec, err := c.CalibrateTool(ctx, req.Tool, true)
		return rec.ID, err

	case "start_job":
		var req struct {
			JobID    string `json:"job_id"`
			ReviewID string `json:"review_id"`
		}
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid start_job payload: %w", err)
		}
		if c.cfg.Capability == Machining {
			rec, err := c.StartReviewedJob(req.JobID, key, req.ReviewID, true)
			return rec.ID, err
		}
		rec, err := c.StartJob(ctx, req.JobID, key)
		return rec.ID, err

	case "stock_probe":
		var req struct {
			ReviewID string `json:"review_id"`
			ID       string `json:"id"`
		}
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid stock_probe payload: %w", err)
		}
		reviewID := req.ReviewID
		if reviewID == "" {
			reviewID = req.ID
		}
		rec, err := c.MeasureStock(ctx, reviewID, true)
		return rec.ID, err

	case "set_g54":
		var req struct {
			MeasurementID string `json:"measurement_id"`
			ID            string `json:"id"`
		}
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid set_g54 payload: %w", err)
		}
		measurementID := req.MeasurementID
		if measurementID == "" {
			measurementID = req.ID
		}
		rec, err := c.ApplyStockOrigin(ctx, measurementID, true)
		return rec.ID, err

	case "jaw_indication":
		var req struct {
			ReviewID string `json:"review_id"`
			ID       string `json:"id"`
		}
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid jaw_indication payload: %w", err)
		}
		reviewID := req.ReviewID
		if reviewID == "" {
			reviewID = req.ID
		}
		rec, err := c.RunJawSweep(ctx, reviewID, true)
		return rec.ID, err

	case "general_probe":
		var reviewReq struct {
			ReviewID string `json:"review_id"`
			ID       string `json:"id"`
		}
		if json.Unmarshal(prop.Payload, &reviewReq) == nil {
			reviewID := reviewReq.ReviewID
			if reviewID == "" {
				reviewID = reviewReq.ID
			}
			if reviewID != "" {
				rec, err := c.RunGeneralProbe(ctx, reviewID, true)
				return rec.ID, err
			}
		}
		var spec ProbeSpec
		if err := json.Unmarshal(prop.Payload, &spec); err != nil {
			return "", fmt.Errorf("invalid general_probe payload: %w", err)
		}
		rec, err := c.Probe(ctx, spec, key)
		return rec.ID, err

	case "mdi_command":
		var req MDIRequest
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid mdi_command payload: %w", err)
		}
		req.Confirmed = true
		rec, err := c.RunMDI(ctx, req)
		return rec.ID, err

	case "set_override":
		var req struct {
			Kind    string `json:"kind"` // "feed" or "spindle"
			Percent int    `json:"percent"`
		}
		if err := json.Unmarshal(prop.Payload, &req); err != nil {
			return "", fmt.Errorf("invalid set_override payload: %w", err)
		}
		switch req.Kind {
		case "feed":
			_, err := c.SetFeedOverride(ctx, req.Percent)
			return "", err
		case "spindle":
			_, err := c.SetSpindleOverride(ctx, req.Percent)
			return "", err
		default:
			return "", fmt.Errorf("unknown override kind %q", req.Kind)
		}

	default:
		return "", fmt.Errorf("no built-in executor for proposal kind %q", prop.Kind)
	}
}
