package carvera

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"cncdeck/protocol"
)

const vacuumPolicySettingKey = "vacuum_policy"

// VacuumPolicy controls CNCdeck's native EXT solid-state relay dust-collector
// automation for Carvera Air jobs.
type VacuumPolicy struct {
	AutoEXT               bool      `json:"auto_ext"`
	CooldownSeconds       int       `json:"cooldown_seconds"`
	PauseDuringToolChange bool      `json:"pause_during_tool_change"`
	PowerPercent          int       `json:"power_percent"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// VacuumStatus reports the live EXT output state, firmware auto-EXT settings
// from config.txt, the active CNCdeck vacuum policy, and any active post-job
// cooldown timer.
type VacuumStatus struct {
	EXTOn           *bool        `json:"ext_on"`
	FirmwareAutoEXT *bool        `json:"firmware_auto_ext"`
	FirmwareEXTPin  string       `json:"firmware_ext_pin,omitempty"`
	Policy          VacuumPolicy `json:"policy"`
	CooldownActive  bool         `json:"cooldown_active"`
	CooldownEndsAt  *time.Time   `json:"cooldown_ends_at,omitempty"`
	Note            string       `json:"note,omitempty"`
}

// DefaultVacuumPolicy returns the default CNCdeck EXT vacuum policy.
func DefaultVacuumPolicy() VacuumPolicy {
	return VacuumPolicy{
		AutoEXT:               false,
		CooldownSeconds:       10,
		PauseDuringToolChange: true,
		PowerPercent:          100,
	}
}

type vacuumRuntime struct {
	mu             sync.Mutex
	cooldownActive bool
	cooldownEndsAt *time.Time
	cooldownStop   chan struct{}
	cooldownSeq    uint64
	lastEXT        *bool
	lastEXTGen     uint64
}

var vacuumRuntimes sync.Map // map[*Controller]*vacuumRuntime

func vacuumRuntimeFor(c *Controller) *vacuumRuntime {
	if existing, ok := vacuumRuntimes.Load(c); ok {
		return existing.(*vacuumRuntime)
	}
	fresh := &vacuumRuntime{}
	actual, loaded := vacuumRuntimes.LoadOrStore(c, fresh)
	rt := actual.(*vacuumRuntime)
	if !loaded && c != nil && c.ctx != nil && c.ctx.Err() == nil {
		go func() {
			<-c.ctx.Done()
			rt.cancelCooldown()
			vacuumRuntimes.Delete(c)
		}()
	}
	return rt
}

func (rt *vacuumRuntime) cancelCooldown() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.cancelCooldownLocked()
}

func (rt *vacuumRuntime) cancelCooldownLocked() {
	if rt.cooldownStop != nil {
		close(rt.cooldownStop)
		rt.cooldownStop = nil
	}
	rt.cooldownActive = false
	rt.cooldownEndsAt = nil
}

func (rt *vacuumRuntime) clearCooldown(seq uint64) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !rt.cooldownActive || rt.cooldownSeq != seq {
		return false
	}
	rt.cooldownActive = false
	rt.cooldownEndsAt = nil
	rt.cooldownStop = nil
	return true
}

func (rt *vacuumRuntime) snapshotCooldown() (bool, *time.Time) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !rt.cooldownActive || rt.cooldownEndsAt == nil {
		return false, nil
	}
	t := *rt.cooldownEndsAt
	return true, &t
}

func (rt *vacuumRuntime) setLastEXT(ext *bool, generation uint64) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if ext == nil {
		rt.lastEXT = nil
		rt.lastEXTGen = 0
		return
	}
	v := *ext
	rt.lastEXT = &v
	rt.lastEXTGen = generation
}

func (rt *vacuumRuntime) getLastEXTWithGen() (*bool, uint64) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return cloneBoolPtr(rt.lastEXT), rt.lastEXTGen
}

func (rt *vacuumRuntime) getLastEXT() *bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.lastEXT == nil {
		return nil
	}
	v := *rt.lastEXT
	return &v
}

func parseConfigBool(raw string) *bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		v := true
		return &v
	case "false", "0", "no", "off":
		v := false
		return &v
	default:
		return nil
	}
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func (c *Controller) firmwareEXTSettings() (autoEXT *bool, extEnabled *bool, pin string) {
	if c.store == nil || c.store.db == nil {
		return nil, nil, ""
	}
	var settings map[string]string
	c.mu.Lock()
	var profile MachineProfile
	if err := c.store.setting("profile", &profile); err == nil && len(profile.Settings) > 0 {
		settings = profile.Settings
	} else {
		var cfg Configuration
		if err := c.store.setting("current-configuration", &cfg); err == nil && len(cfg.Settings) > 0 {
			settings = cfg.Settings
		}
	}
	c.mu.Unlock()
	if len(settings) == 0 {
		return nil, nil, ""
	}
	return parseConfigBool(settings["auto_ext_out"]),
		parseConfigBool(settings["switch.extendout.enable"]),
		strings.TrimSpace(settings["switch.extendout.output_pin"])
}

func vacuumNote(policy VacuumPolicy, fwAuto *bool, fwEnabled *bool) string {
	var notes []string
	if fwEnabled != nil && !*fwEnabled {
		notes = append(notes, "firmware switch.extendout.enable is false; EXT output is disabled in config.txt")
	}
	if fwAuto != nil && *fwAuto {
		notes = append(notes, "firmware auto_ext_out is true; CNCdeck skips automatic EXT toggling during jobs")
	}
	if policy.PowerPercent != 100 {
		notes = append(notes, "SSR EXT control dispatches M851 S100 for reliable relay switching")
	}
	return strings.Join(notes, "; ")
}

// VacuumPolicy returns the persisted VacuumPolicy, falling back to
// DefaultVacuumPolicy when no policy has been saved for this target.
func (c *Controller) VacuumPolicy() (VacuumPolicy, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store == nil || c.store.db == nil {
		return DefaultVacuumPolicy(), nil
	}
	var p VacuumPolicy
	err := c.store.setting(vacuumPolicySettingKey, &p)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultVacuumPolicy(), nil
	}
	if err != nil {
		return VacuumPolicy{}, err
	}
	if p.CooldownSeconds < 0 || p.CooldownSeconds > 120 {
		p.CooldownSeconds = 10
	}
	if p.PowerPercent < 1 || p.PowerPercent > 100 {
		p.PowerPercent = 100
	}
	return p, nil
}

// SetVacuumPolicy validates and persists the vacuum policy for this target and
// publishes a "vacuum_policy" event.
func (c *Controller) SetVacuumPolicy(p VacuumPolicy) (VacuumPolicy, error) {
	if p.CooldownSeconds < 0 || p.CooldownSeconds > 120 {
		return VacuumPolicy{}, errors.New("cooldown_seconds must be 0–120")
	}
	if p.PowerPercent == 0 {
		p.PowerPercent = 100
	}
	if p.PowerPercent < 1 || p.PowerPercent > 100 {
		return VacuumPolicy{}, errors.New("power_percent must be 1–100")
	}
	p.UpdatedAt = time.Now().UTC()

	c.mu.Lock()
	err := c.store.setSetting(vacuumPolicySettingKey, p)
	c.mu.Unlock()
	if err != nil {
		return VacuumPolicy{}, err
	}
	if c.Events != nil {
		c.Events.Publish("vacuum_policy", p)
	}
	return p, nil
}

// VacuumStatus reads the live diagnostic EXT bit, the saved profile's
// auto_ext_out and switch.extendout.output_pin values, and active cooldown
// state.
func (c *Controller) VacuumStatus(ctx context.Context) (VacuumStatus, error) {
	policy, err := c.VacuumPolicy()
	if err != nil {
		return VacuumStatus{}, err
	}
	fwAuto, fwEnabled, fwPin := c.firmwareEXTSettings()
	rt := vacuumRuntimeFor(c)
	active, endsAt := rt.snapshotCooldown()

	status := VacuumStatus{
		FirmwareAutoEXT: fwAuto,
		FirmwareEXTPin:  fwPin,
		Policy:          policy,
		CooldownActive:  active,
		CooldownEndsAt:  endsAt,
		Note:            vacuumNote(policy, fwAuto, fwEnabled),
	}

	cachedEXT, cachedGen := rt.getLastEXTWithGen()
	snap := c.session.snapshot()
	// Never poll console "diagnose" while a job/operation owns the controller,
	// immediately post-reconnect before fresh status arrives, or in any state
	// other than Idle/Alarm; reuse the cached EXT state.
	if !snap.Connected || len(c.owner) > 0 || (cachedEXT != nil && cachedGen == snap.Generation) {
		status.EXTOn = cachedEXT
		return status, nil
	}
	if snap.Report == nil {
		if snap.Generation > 1 || cachedEXT != nil {
			status.EXTOn = cachedEXT
			return status, nil
		}
		refreshed, rerr := c.Refresh(ctx)
		if rerr != nil || !refreshed.Connected || refreshed.Stale || refreshed.Report == nil {
			status.EXTOn = cachedEXT
			return status, nil
		}
		snap = refreshed.Snapshot
	}
	if snap.Stale || snap.Report == nil || (snap.Report.State != "Idle" && snap.Report.State != "Alarm") {
		status.EXTOn = cachedEXT
		return status, nil
	}

	raw, err := c.Diagnostic(ctx)
	if err != nil {
		return status, err
	}
	diag, err := protocol.ParseDiagnostic(raw)
	if err != nil {
		return status, err
	}
	status.EXTOn = cloneBoolPtr(diag.EXT)
	rt.setLastEXT(diag.EXT, snap.Generation)
	return status, nil
}

func (c *Controller) queryDiagnosticInTx(t *transaction) (protocol.DiagnosticReport, error) {
	if err := c.dispatch(t.ctx, t, queryDiagnostic, ""); err != nil {
		return protocol.DiagnosticReport{}, err
	}
	var raw string
	for {
		f, err := t.next()
		if err != nil {
			return protocol.DiagnosticReport{}, err
		}
		if f.Type == protocol.Diagnostic {
			raw += string(f.Data)
			if len(raw) > 16384 {
				return protocol.DiagnosticReport{}, errors.New("diagnostic response too large")
			}
			if strings.Contains(raw, "}") {
				return protocol.ParseDiagnostic(raw)
			}
		}
	}
}

// SetEXTLive toggles the Carvera EXT output (M851 S100 or M852) during Idle,
// Run, Pause, Hold, or Tool (M6 tool-change wait) under Machining or Simulation
// without requiring the exclusive controller owner token, then verifies the
// diagnostic EXT state.
func (c *Controller) SetEXTLive(ctx context.Context, enabled bool) (VacuumStatus, error) {
	if err := c.authorize(manualCommand); err != nil {
		return VacuumStatus{}, err
	}
	policy, err := c.VacuumPolicy()
	if err != nil {
		return VacuumStatus{}, err
	}
	rt := vacuumRuntimeFor(c)
	rt.cancelCooldown()

	cmd := "M852"
	if enabled {
		cmd = "M851 S100"
	}

	txCtx, cancel := c.timeout(ctx)
	defer cancel()

	epoch := c.haltEpoch.Load()
	var verifiedEXT *bool
	err = c.session.transaction(txCtx, func(t *transaction) error {
		c.trackHalt(t)
		if t.haltEpoch != epoch {
			return ErrHalted
		}
		before, err := c.queryStatusInTx(t)
		if err != nil {
			return err
		}
		switch before.State {
		case "Idle", "Run", "Pause", "Hold", "Tool":
		default:
			return fmt.Errorf("EXT toggle requires Idle, Run, Pause, Hold, or Tool state (got %s)", before.State)
		}
		if err := c.ack(t, manualCommand, cmd); err != nil {
			return err
		}
		if before.State == "Idle" {
			diag, err := c.queryDiagnosticInTx(t)
			if err != nil {
				return err
			}
			if diag.EXT == nil || *diag.EXT != enabled {
				return errors.New("EXT did not report the requested state")
			}
			verifiedEXT = cloneBoolPtr(diag.EXT)
		} else {
			// Carvera firmware blocks console "diagnose" while an SD job is in
			// Run/Tool/Pause/Hold, causing a 5s deadline timeout that drops the
			// live TCP session. Trust the firmware's "ok" reply for M851/M852.
			v := enabled
			verifiedEXT = &v
		}
		return nil
	})
	if err != nil {
		return VacuumStatus{}, err
	}

	rt.setLastEXT(verifiedEXT, c.session.snapshot().Generation)
	fwAuto, fwEnabled, fwPin := c.firmwareEXTSettings()
	active, endsAt := rt.snapshotCooldown()
	status := VacuumStatus{
		EXTOn:           verifiedEXT,
		FirmwareAutoEXT: fwAuto,
		FirmwareEXTPin:  fwPin,
		Policy:          policy,
		CooldownActive:  active,
		CooldownEndsAt:  endsAt,
		Note:            vacuumNote(policy, fwAuto, fwEnabled),
	}
	if c.Events != nil {
		c.Events.Publish("vacuum", status)
	}
	return status, nil
}

func (c *Controller) shouldAutoControlEXT() (VacuumPolicy, bool, error) {
	policy, err := c.VacuumPolicy()
	if err != nil {
		return VacuumPolicy{}, false, err
	}
	if !policy.AutoEXT {
		return policy, false, nil
	}
	fwAuto, _, _ := c.firmwareEXTSettings()
	if fwAuto != nil && *fwAuto {
		return policy, false, nil
	}
	return policy, true, nil
}

// VacuumOnJobStart cancels any running post-job cooldown timer and turns EXT on
// when AutoEXT is enabled and firmware auto_ext_out is not active.
func (c *Controller) VacuumOnJobStart(ctx context.Context) error {
	vacuumRuntimeFor(c).cancelCooldown()
	_, active, err := c.shouldAutoControlEXT()
	if err != nil || !active {
		return err
	}
	_, err = c.SetEXTLive(ctx, true)
	return err
}

// VacuumOnToolWait pauses EXT during a manual tool-change wait when AutoEXT and
// PauseDuringToolChange are enabled and firmware auto_ext_out is not active.
func (c *Controller) VacuumOnToolWait(ctx context.Context) error {
	vacuumRuntimeFor(c).cancelCooldown()
	policy, active, err := c.shouldAutoControlEXT()
	if err != nil || !active || !policy.PauseDuringToolChange {
		return err
	}
	_, err = c.SetEXTLive(ctx, false)
	return err
}

// VacuumOnJobResume cancels any cooldown timer and turns EXT back on when
// AutoEXT is enabled and firmware auto_ext_out is not active.
func (c *Controller) VacuumOnJobResume(ctx context.Context) error {
	vacuumRuntimeFor(c).cancelCooldown()
	_, active, err := c.shouldAutoControlEXT()
	if err != nil || !active {
		return err
	}
	_, err = c.SetEXTLive(ctx, true)
	return err
}

// VacuumOnJobEnd turns EXT off immediately when CooldownSeconds is 0, or starts
// a cancellable non-blocking cooldown timer using c.ctx when CooldownSeconds > 0.
// It skips auto-toggling when AutoEXT is disabled or firmware auto_ext_out is true.
func (c *Controller) VacuumOnJobEnd(ctx context.Context) error {
	policy, active, err := c.shouldAutoControlEXT()
	if err != nil || !active {
		return err
	}
	if policy.CooldownSeconds <= 0 {
		vacuumRuntimeFor(c).cancelCooldown()
		_, err = c.SetEXTLive(ctx, false)
		return err
	}
	c.startVacuumCooldown(time.Duration(policy.CooldownSeconds) * time.Second)
	return nil
}

func (c *Controller) startVacuumCooldown(d time.Duration) {
	rt := vacuumRuntimeFor(c)
	rt.mu.Lock()
	rt.cancelCooldownLocked()
	stopCh := make(chan struct{})
	rt.cooldownSeq++
	seq := rt.cooldownSeq
	endsAt := time.Now().UTC().Add(d)
	rt.cooldownActive = true
	rt.cooldownEndsAt = &endsAt
	rt.cooldownStop = stopCh
	rt.mu.Unlock()

	if c.Events != nil {
		policy, _ := c.VacuumPolicy()
		fwAuto, fwEnabled, fwPin := c.firmwareEXTSettings()
		c.Events.Publish("vacuum", VacuumStatus{
			EXTOn:           rt.getLastEXT(),
			FirmwareAutoEXT: fwAuto,
			FirmwareEXTPin:  fwPin,
			Policy:          policy,
			CooldownActive:  true,
			CooldownEndsAt:  &endsAt,
			Note:            vacuumNote(policy, fwAuto, fwEnabled),
		})
	}

	if c.ctx == nil || c.ctx.Err() != nil {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-c.ctx.Done():
			rt.clearCooldown(seq)
			return
		case <-stopCh:
			return
		case <-timer.C:
			if !rt.clearCooldown(seq) {
				return
			}
			if c.ctx.Err() != nil {
				return
			}
			// Never turn off dust extraction while another operation owns the
			// controller, while disconnected, or in any state other than Idle.
			snap := c.session.snapshot()
			if len(c.owner) > 0 || !snap.Connected || snap.Report == nil || snap.Report.State != "Idle" {
				return
			}
			_, _ = c.SetEXTLive(c.ctx, false)
		}
	}()
}
