package carvera

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const agentActivityCapacity = 50

// AgentAction records one agent-initiated MCP operation or safety transition
// for live top-bar status, optional UI Follow mode, and the #agent audit log.
type AgentAction struct {
	ID          string     `json:"id"`
	Tool        string     `json:"tool"`
	Summary     string     `json:"summary"`
	Status      string     `json:"status"`                 // running | done | waiting_human | error
	Phase       string     `json:"phase"`                  // physical | handoff | background | read
	TargetRoute string     `json:"target_route,omitempty"` // #setup | #prepare?tab=sim | #run | #tools | #pendant | #inspect | #agent
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	DurationMS  int64      `json:"duration_ms,omitempty"`
	Error       string     `json:"error,omitempty"`
}

type agentActivityHub struct {
	mu      sync.Mutex
	entries []AgentAction // newest first, capped at agentActivityCapacity
}

var (
	agentActivityHubs sync.Map // map[*Controller]*agentActivityHub
	agentActionSeq    atomic.Uint64
)

func agentActivityHubFor(c *Controller) *agentActivityHub {
	if existing, ok := agentActivityHubs.Load(c); ok {
		return existing.(*agentActivityHub)
	}
	fresh := &agentActivityHub{
		entries: make([]AgentAction, 0, agentActivityCapacity),
	}
	actual, loaded := agentActivityHubs.LoadOrStore(c, fresh)
	hub := actual.(*agentActivityHub)
	if !loaded && c != nil && c.ctx != nil && c.ctx.Err() == nil {
		go func() {
			<-c.ctx.Done()
			agentActivityHubs.Delete(c)
		}()
	}
	return hub
}

func nextAgentActionID() string {
	n := agentActionSeq.Add(1)
	return fmt.Sprintf("act-%d-%d", time.Now().UTC().UnixMilli(), n)
}

// BeginAgentAction records a new running agent action and publishes an
// "agent_action" SSE event. Returns the assigned action ID for FinishAgentAction.
func (c *Controller) BeginAgentAction(action AgentAction) AgentAction {
	if c == nil {
		return action
	}
	now := time.Now().UTC()
	if strings.TrimSpace(action.ID) == "" {
		action.ID = nextAgentActionID()
	}
	if action.StartedAt.IsZero() {
		action.StartedAt = now
	}
	if strings.TrimSpace(action.Status) == "" {
		action.Status = "running"
	}
	if strings.TrimSpace(action.Phase) == "" {
		action.Phase = "background"
	}

	hub := agentActivityHubFor(c)
	hub.mu.Lock()
	hub.entries = append([]AgentAction{action}, hub.entries...)
	if len(hub.entries) > agentActivityCapacity {
		hub.entries = hub.entries[:agentActivityCapacity]
	}
	hub.mu.Unlock()

	if c.Events != nil {
		c.Events.Publish("agent_action", action)
	}
	return action
}

// FinishAgentAction updates an in-flight action (matched by id) with its final
// status ("done", "waiting_human", or "error"), duration, and optional summary/route
// overrides, then publishes an updated "agent_action" SSE event.
func (c *Controller) FinishAgentAction(id, status, summary, targetRoute, errMsg string) {
	if c == nil || strings.TrimSpace(id) == "" {
		return
	}
	now := time.Now().UTC()
	hub := agentActivityHubFor(c)
	hub.mu.Lock()
	var updated AgentAction
	found := false
	for i := range hub.entries {
		if hub.entries[i].ID == id {
			if strings.TrimSpace(status) != "" {
				hub.entries[i].Status = status
			}
			if strings.TrimSpace(summary) != "" {
				hub.entries[i].Summary = summary
			}
			if strings.TrimSpace(targetRoute) != "" {
				hub.entries[i].TargetRoute = targetRoute
			}
			if strings.TrimSpace(errMsg) != "" {
				hub.entries[i].Error = errMsg
			}
			end := now
			hub.entries[i].EndedAt = &end
			dur := now.Sub(hub.entries[i].StartedAt).Milliseconds()
			if dur < 0 {
				dur = 0
			}
			hub.entries[i].DurationMS = dur
			updated = hub.entries[i]
			found = true
			break
		}
	}
	hub.mu.Unlock()

	if found && c.Events != nil {
		c.Events.Publish("agent_action", updated)
	}
}

// UpdateAgentActionStatus updates an in-flight action's status without marking
// it finished (for example switching between "running" and "waiting_human").
func (c *Controller) UpdateAgentActionStatus(id, status, targetRoute string) {
	if c == nil || strings.TrimSpace(id) == "" || strings.TrimSpace(status) == "" {
		return
	}
	hub := agentActivityHubFor(c)
	hub.mu.Lock()
	var updated AgentAction
	changed := false
	for i := range hub.entries {
		if hub.entries[i].ID == id {
			if hub.entries[i].Status != status || (strings.TrimSpace(targetRoute) != "" && hub.entries[i].TargetRoute != targetRoute) {
				hub.entries[i].Status = status
				if strings.TrimSpace(targetRoute) != "" {
					hub.entries[i].TargetRoute = targetRoute
				}
				updated = hub.entries[i]
				changed = true
			}
			break
		}
	}
	hub.mu.Unlock()

	if changed && c.Events != nil {
		c.Events.Publish("agent_action", updated)
	}
}

// TrackAgentActionRecord watches an asynchronous controller record (such as
// manual_home, calibrate_tool, probe_stock, or start_job) and updates the
// corresponding AgentAction through waiting_human -> done/error once the
// physical machine operation actually finishes.
func (c *Controller) TrackAgentActionRecord(actionID, recordID string) {
	if c == nil || strings.TrimSpace(actionID) == "" || strings.TrimSpace(recordID) == "" {
		return
	}
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		check := func() bool {
			rec, err := c.Record(recordID)
			if err != nil {
				c.FinishAgentAction(actionID, "done", "", "", "")
				return true
			}
			switch strings.ToLower(strings.TrimSpace(rec.State)) {
			case "completed", "succeeded":
				c.FinishAgentAction(actionID, "done", "", "", "")
				return true
			case "failed", "halted", "canceled", "cancelled", "aborted", "error", "unknown":
				c.FinishAgentAction(actionID, "error", "", "", rec.Error)
				return true
			case "tool_change_wait", "waiting_for_cutter", "paused", "hold":
				c.UpdateAgentActionStatus(actionID, "waiting_human", "#run")
				return false
			default:
				c.UpdateAgentActionStatus(actionID, "running", "")
				return false
			}
		}
		if check() {
			return
		}
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if check() {
					return
				}
			}
		}
	}()
}

// RecordAgentAction records a single completed/instantaneous agent action
// (such as a safety downgrade or handoff notice) and publishes it over SSE.
func (c *Controller) RecordAgentAction(action AgentAction) AgentAction {
	if c == nil {
		return action
	}
	now := time.Now().UTC()
	if strings.TrimSpace(action.ID) == "" {
		action.ID = nextAgentActionID()
	}
	if action.StartedAt.IsZero() {
		action.StartedAt = now
	}
	if action.EndedAt == nil {
		end := now
		action.EndedAt = &end
	}
	if strings.TrimSpace(action.Status) == "" {
		action.Status = "done"
	}
	if strings.TrimSpace(action.Phase) == "" {
		action.Phase = "background"
	}

	hub := agentActivityHubFor(c)
	hub.mu.Lock()
	hub.entries = append([]AgentAction{action}, hub.entries...)
	if len(hub.entries) > agentActivityCapacity {
		hub.entries = hub.entries[:agentActivityCapacity]
	}
	hub.mu.Unlock()

	if c.Events != nil {
		c.Events.Publish("agent_action", action)
	}
	return action
}

// AgentActivity returns recent agent actions (newest first, up to limit; 0 returns all stored).
func (c *Controller) AgentActivity(limit int) []AgentAction {
	if c == nil {
		return []AgentAction{}
	}
	hub := agentActivityHubFor(c)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	n := len(hub.entries)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]AgentAction, n)
	copy(out, hub.entries[:n])
	return out
}
