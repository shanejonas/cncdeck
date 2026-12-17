package carvera

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const autonomyPolicySettingKey = "autonomy_policy"

// AutonomyLevel controls which operations automated agents may execute directly
// versus propose for human operator approval.
type AutonomyLevel string

const (
	AutonomyObserve         AutonomyLevel = "observe"
	AutonomyPropose         AutonomyLevel = "propose"
	AutonomySupervisedProbe AutonomyLevel = "supervised_probe"
	AutonomySupervisedRun   AutonomyLevel = "supervised_run"
	AutonomyFull            AutonomyLevel = "autonomous"
	AutonomyFullSim         AutonomyLevel = "autonomous_sim"
)

// ActionClass identifies the category of controller operation being evaluated.
type ActionClass string

const (
	ActionRead       ActionClass = "read"
	ActionPlan       ActionClass = "plan"
	ActionUpload     ActionClass = "upload"
	ActionManualMove ActionClass = "manual_move"
	ActionProbe      ActionClass = "probe"
	ActionSetWCS     ActionClass = "set_wcs"
	ActionToolChange ActionClass = "tool_change"
	ActionJobStart   ActionClass = "job_start"
	ActionOverride   ActionClass = "override"
	ActionMDI        ActionClass = "mdi"
	ActionFirmware   ActionClass = "firmware"
)

// AutonomyPolicy stores the persisted agent autonomy settings for a machine target.
type AutonomyPolicy struct {
	Level             AutonomyLevel `json:"level"`
	MaxAgentJogMM     float64       `json:"max_agent_jog_mm"`
	AllowFeedOverride bool          `json:"allow_feed_override"`
	AllowMDI          bool          `json:"allow_mdi"`
	UpdatedAt         time.Time     `json:"updated_at"`
	UpdatedBy         string        `json:"updated_by,omitempty"`
}

// PolicyDecision is the outcome of evaluating an action class for an actor against AutonomyPolicy.
type PolicyDecision struct {
	Allowed          bool          `json:"allowed"`
	RequiresApproval bool          `json:"requires_approval"`
	Level            AutonomyLevel `json:"level"`
	Action           ActionClass   `json:"action"`
	Code             string        `json:"code,omitempty"`
	Reason           string        `json:"reason,omitempty"`
}

func validAutonomyLevel(level AutonomyLevel) bool {
	switch level {
	case AutonomyObserve, AutonomyPropose, AutonomySupervisedProbe, AutonomySupervisedRun, AutonomyFull, AutonomyFullSim:
		return true
	}
	return false
}

func validActionClass(action ActionClass) bool {
	switch action {
	case ActionRead, ActionPlan, ActionUpload, ActionManualMove, ActionProbe, ActionSetWCS,
		ActionToolChange, ActionJobStart, ActionOverride, ActionMDI, ActionFirmware:
		return true
	}
	return false
}

// DefaultAutonomyPolicyFor returns the recommended default settings for a given autonomy level.
func DefaultAutonomyPolicyFor(level AutonomyLevel) AutonomyPolicy {
	maxJog := 5.0
	if level == AutonomyFull || level == AutonomyFullSim {
		maxJog = 25.0
	}
	return AutonomyPolicy{
		Level:             level,
		MaxAgentJogMM:     maxJog,
		AllowFeedOverride: level == AutonomySupervisedRun || level == AutonomyFull || level == AutonomyFullSim,
		AllowMDI:          level == AutonomyFull || level == AutonomyFullSim,
	}
}

func defaultAutonomyPolicy() AutonomyPolicy {
	return DefaultAutonomyPolicyFor(AutonomyPropose)
}

func isHumanActor(actor string) bool {
	switch strings.ToLower(strings.TrimSpace(actor)) {
	case "human", "web", "operator":
		return true
	}
	return false
}

// Autonomy returns the current AutonomyPolicy, falling back to AutonomyPropose if none is saved.
// If a stored policy specifies autonomous_sim on non-simulator hardware, the returned effective level
// is downgraded to AutonomyPropose.
func (c *Controller) Autonomy() (AutonomyPolicy, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.autonomyLocked()
}

func (c *Controller) autonomyLocked() (AutonomyPolicy, error) {
	if c.store == nil || c.store.db == nil {
		return defaultAutonomyPolicy(), nil
	}
	var p AutonomyPolicy
	err := c.store.setting(autonomyPolicySettingKey, &p)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultAutonomyPolicy(), nil
	}
	if err != nil {
		return AutonomyPolicy{}, err
	}
	if !validAutonomyLevel(p.Level) {
		return defaultAutonomyPolicy(), nil
	}
	if p.Level == AutonomyFullSim && c.cfg.Capability != Simulation {
		p.Level = AutonomyPropose
	}
	if !finite(p.MaxAgentJogMM) || p.MaxAgentJogMM < 0.1 || p.MaxAgentJogMM > 25.0 {
		p.MaxAgentJogMM = 5.0
	}
	return p, nil
}

// SetAutonomy validates and persists the autonomy policy and publishes an "autonomy" event.
// Setting autonomous_sim on physical hardware (Capability != Simulation) is rejected.
func (c *Controller) SetAutonomy(policy AutonomyPolicy) (AutonomyPolicy, error) {
	if !validAutonomyLevel(policy.Level) {
		return AutonomyPolicy{}, fmt.Errorf("invalid autonomy level %q", policy.Level)
	}
	if policy.Level == AutonomyFullSim && c.cfg.Capability != Simulation {
		return AutonomyPolicy{}, errors.New("autonomous_sim is only permitted when running the simulator")
	}
	if policy.MaxAgentJogMM == 0 {
		policy.MaxAgentJogMM = 5.0
	}
	if !finite(policy.MaxAgentJogMM) || policy.MaxAgentJogMM < 0.1 || policy.MaxAgentJogMM > 25.0 {
		return AutonomyPolicy{}, errors.New("max_agent_jog_mm must be between 0.1 and 25.0 mm")
	}
	policy.UpdatedBy = strings.TrimSpace(policy.UpdatedBy)
	if utf8.RuneCountInString(policy.UpdatedBy) > 80 {
		return AutonomyPolicy{}, errors.New("updated_by must be at most 80 characters")
	}
	policy.UpdatedAt = time.Now().UTC()

	c.mu.Lock()
	err := c.store.setSetting(autonomyPolicySettingKey, policy)
	c.mu.Unlock()
	if err != nil {
		return AutonomyPolicy{}, err
	}
	c.Events.Publish("autonomy", policy)
	return policy, nil
}

// EvaluateAutonomy decides whether actor may perform action directly, must submit an approval
// proposal, or is blocked under the current AutonomyPolicy.
// Human actors ("human", "web", "operator") bypass agent approval gating and remain subject
// to normal controller capability and safety checks.
func (c *Controller) EvaluateAutonomy(action ActionClass, actor string) (PolicyDecision, error) {
	if !validActionClass(action) {
		return PolicyDecision{}, fmt.Errorf("unknown action class %q", action)
	}
	policy, err := c.Autonomy()
	if err != nil {
		return PolicyDecision{}, err
	}
	if isHumanActor(actor) {
		return PolicyDecision{
			Allowed:          true,
			RequiresApproval: false,
			Level:            policy.Level,
			Action:           action,
			Reason:           "human operator bypasses agent autonomy approval gate",
		}, nil
	}

	decision := PolicyDecision{
		Level:  policy.Level,
		Action: action,
	}

	// Read and plan actions are allowed at every level.
	if action == ActionRead || action == ActionPlan {
		decision.Allowed = true
		decision.Reason = "read-only inspection and planning are permitted"
		return decision, nil
	}

	// Observe level prohibits all mutations and proposals.
	if policy.Level == AutonomyObserve {
		decision.Allowed = false
		decision.RequiresApproval = false
		decision.Code = DiagAutonomyBlocked
		decision.Reason = "autonomy level observe permits read-only inspection and planning only"
		return decision, nil
	}

	// MDI is disallowed unless explicitly enabled in policy.
	if action == ActionMDI {
		if !policy.AllowMDI {
			decision.Allowed = false
			decision.RequiresApproval = false
			decision.Code = DiagAutonomyBlocked
			decision.Reason = "MDI is disabled by autonomy policy"
			return decision, nil
		}
		if policy.Level == AutonomyPropose {
			decision.Allowed = false
			decision.RequiresApproval = true
			decision.Code = DiagApprovalRequired
			decision.Reason = "MDI requires human operator approval in propose mode"
			return decision, nil
		}
		decision.Allowed = true
		decision.Reason = "MDI is explicitly enabled by autonomy policy"
		return decision, nil
	}

	// Feed/spindle override requires policy.AllowFeedOverride outside observe/propose.
	if action == ActionOverride {
		if policy.Level == AutonomyPropose || !policy.AllowFeedOverride {
			decision.Allowed = false
			decision.RequiresApproval = true
			decision.Code = DiagApprovalRequired
			decision.Reason = "override adjustment requires human operator approval"
			return decision, nil
		}
		decision.Allowed = true
		decision.Reason = "override adjustment is enabled by autonomy policy"
		return decision, nil
	}

	switch policy.Level {
	case AutonomyPropose:
		if action == ActionUpload {
			decision.Allowed = true
			decision.Reason = "uploading and staging programs is permitted in propose mode"
			return decision, nil
		}
		decision.Allowed = false
		decision.RequiresApproval = true
		decision.Code = DiagApprovalRequired
		decision.Reason = fmt.Sprintf("action %s requires human operator approval in propose mode", action)
		return decision, nil

	case AutonomySupervisedProbe:
		switch action {
		case ActionUpload, ActionManualMove, ActionProbe, ActionSetWCS:
			decision.Allowed = true
			decision.Reason = fmt.Sprintf("action %s is permitted in supervised_probe mode", action)
			return decision, nil
		default:
			decision.Allowed = false
			decision.RequiresApproval = true
			decision.Code = DiagApprovalRequired
			decision.Reason = fmt.Sprintf("action %s requires human operator approval in supervised_probe mode", action)
			return decision, nil
		}

	case AutonomySupervisedRun:
		switch action {
		case ActionUpload, ActionManualMove, ActionProbe, ActionSetWCS, ActionJobStart:
			decision.Allowed = true
			decision.Reason = fmt.Sprintf("action %s is permitted in supervised_run mode", action)
			return decision, nil
		default:
			decision.Allowed = false
			decision.RequiresApproval = true
			decision.Code = DiagApprovalRequired
			decision.Reason = fmt.Sprintf("action %s requires human operator approval in supervised_run mode", action)
			return decision, nil
		}

	case AutonomyFull:
		if action == ActionFirmware {
			decision.Allowed = false
			decision.RequiresApproval = true
			decision.Code = DiagApprovalRequired
			decision.Reason = "firmware changes always require human operator approval"
			return decision, nil
		}
		decision.Allowed = true
		decision.Reason = fmt.Sprintf("action %s is permitted in autonomous mode", action)
		return decision, nil

	case AutonomyFullSim:
		if c.cfg.Capability != Simulation {
			decision.Allowed = false
			decision.RequiresApproval = true
			decision.Code = DiagApprovalRequired
			decision.Reason = "autonomous_sim cannot run on physical hardware; approval required"
			return decision, nil
		}
		decision.Allowed = true
		decision.Reason = fmt.Sprintf("action %s is permitted in autonomous_sim mode on simulator", action)
		return decision, nil
	}

	decision.Allowed = false
	decision.Code = DiagAutonomyBlocked
	decision.Reason = "unrecognized autonomy level"
	return decision, nil
}

// downgradeAutonomousOnFault automatically steps an active autonomous policy
// back down to supervised_run (resetting AllowMDI=false and clamping
// MaxAgentJogMM <= 5.0 mm) whenever an alarm, watchdog halt/hold, or emergency
// halt occurs, so a faulted machine never resumes unattended autonomous motion
// without explicit operator re-arming. Normal machine power-offs / disconnects
// do not trigger a downgrade.
func (c *Controller) downgradeAutonomousOnFault(reason string) bool {
	if c == nil {
		return false
	}
	pol, err := c.Autonomy()
	if err != nil || pol.Level != AutonomyFull {
		return false
	}
	pol.Level = AutonomySupervisedRun
	pol.AllowMDI = false
	if pol.MaxAgentJogMM > 5.0 {
		pol.MaxAgentJogMM = 5.0
	}
	pol.UpdatedBy = "safety-auto-downgrade"
	if _, err := c.SetAutonomy(pol); err != nil {
		return false
	}
	msg := strings.TrimSpace(reason)
	if msg == "" {
		msg = "machine fault detected"
	}
	c.RecordAgentAction(AgentAction{
		Tool:        "autonomy_safety",
		Summary:     "Autonomy downgraded to Supervised Run: " + msg,
		Status:      "error",
		Phase:       "handoff",
		TargetRoute: "#agent",
		Error:       msg,
	})
	return true
}
