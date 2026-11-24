package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"cncdeck/protocol"
)

type InputSample struct {
	State string    `json:"operator_state"`
	Value bool      `json:"reported_value"`
	At    time.Time `json:"at"`
}
type InputVerification struct {
	Input              string            `json:"input"`
	ProfileFingerprint string            `json:"profile_fingerprint"`
	Identity           map[string]string `json:"identity"`
	Generation         uint64            `json:"generation"`
	Position           []float64         `json:"machine_position"`
	Tool               []float64         `json:"tool"`
	Steps              []string          `json:"steps"`
	Samples            []InputSample     `json:"samples"`
	Verified           bool              `json:"verified"`
}

func inputValue(name string, d protocol.DiagnosticReport) *bool {
	switch name {
	case "cover":
		return d.CoverInput
	case "probe":
		return d.ProbeTriggered
	case "toolsetter":
		return d.CalibrationTriggered
	case "estop":
		return d.EmergencyStop
	}
	return nil
}
func (c *Controller) inputObservation(ctx context.Context, input string) (Status, protocol.DiagnosticReport, error) {
	s, err := c.Refresh(ctx)
	if err != nil {
		return s, protocol.DiagnosticReport{}, err
	}
	raw, err := c.Diagnostic(ctx)
	if err != nil {
		return s, protocol.DiagnosticReport{}, err
	}
	d, err := protocol.ParseDiagnostic(raw)
	if err != nil {
		return s, d, err
	}
	if s.Report == nil || s.Stale || len(s.Report.Spindle) == 0 || s.Report.Spindle[0] != 0 || len(s.Report.Machine) < 3 || d.SpindleOn == nil || *d.SpindleOn || d.LaserOn == nil || *d.LaserOn {
		return s, d, errors.New("input checks require stopped axes, spindle and laser")
	}
	if s.Report.State != "Idle" && !(input == "estop" && s.Report.State == "Alarm") {
		return s, d, ErrBusy
	}
	if c.session.snapshot().Generation != s.Generation {
		return s, d, ErrDisconnected
	}
	if inputValue(input, d) == nil {
		return s, d, errors.New("input is absent or unknown in diagnostic report")
	}
	return s, d, nil
}

func (c *Controller) BeginInputCheck(ctx context.Context, input string) (Record, error) {
	steps := []string{"released", "pressed", "released"}
	switch input {
	case "cover":
		steps = []string{"closed", "open", "closed"}
	case "probe", "toolsetter", "estop":
	default:
		return Record{}, errors.New("input must be cover, probe, toolsetter, or estop")
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()
	id, err := c.Identity(ctx)
	if err != nil {
		return Record{}, err
	}
	p, err := c.profileFor(id)
	if err != nil {
		return Record{}, fmt.Errorf("save a current machine profile before verifying inputs: %w", err)
	}
	s, _, err := c.inputObservation(ctx, input)
	if err != nil {
		return Record{}, err
	}
	v := InputVerification{Input: input, ProfileFingerprint: p.Fingerprint, Identity: id, Generation: s.Generation, Position: s.Report.Machine, Tool: s.Report.Tool, Steps: steps, Samples: []InputSample{}}
	b, _ := json.Marshal(v)
	r := Record{ID: newID(), Kind: "input-check", State: "sampling", RequestedAction: input, Result: b}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Starting a replacement check retires the old verification, including
	// when the replacement later fails or the operator stops partway through.
	delete(p.InputChecks, input)
	if err := c.store.setSetting("profile", p); err != nil {
		return r, err
	}
	return r, c.persist(&r)
}

// SampleInput requires the operator to name the physical state. Three fresh
// stable readings are required at each step; no automatic input actuation occurs.
func (c *Controller) SampleInput(ctx context.Context, id, state string) (Record, error) {
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()
	r, err := c.Record(id)
	if err != nil {
		return r, err
	}
	if r.Kind != "input-check" || r.State != "sampling" {
		return r, errors.New("input check is not awaiting samples")
	}
	var v InputVerification
	if err := json.Unmarshal(r.Result, &v); err != nil {
		return r, err
	}
	if len(v.Samples) >= len(v.Steps) || state != v.Steps[len(v.Samples)] {
		return r, errors.New("operator state must match the next requested step")
	}
	fail := func(e error) (Record, error) {
		_ = c.transition(id, "failed", e.Error(), v)
		r, _ := c.Record(id)
		return r, e
	}
	if time.Since(r.CreatedAt) > 10*time.Minute {
		return fail(errors.New("input check expired after ten minutes"))
	}
	p, err := c.Profile()
	if err != nil || p.Fingerprint != v.ProfileFingerprint {
		return fail(errors.New("machine profile changed during input check"))
	}
	identity, err := c.Identity(ctx)
	if err != nil {
		return fail(err)
	}
	if identity["model"] != v.Identity["model"] || identity["version"] != v.Identity["version"] {
		return fail(errors.New("identity changed during input check"))
	}
	if _, err := c.profileFor(identity); err != nil {
		return fail(err)
	}
	var value bool
	for i := 0; i < 3; i++ {
		s, d, e := c.inputObservation(ctx, v.Input)
		if e != nil {
			return fail(e)
		}
		if s.Generation != v.Generation {
			return fail(ErrDisconnected)
		}
		if !slices.Equal(s.Report.Machine, v.Position) || !slices.Equal(s.Report.Tool, v.Tool) {
			return fail(errors.New("position, tool, or TLO changed during input check"))
		}
		current := *inputValue(v.Input, d)
		if i > 0 && value != current {
			return r, errors.New("input was not stable; hold the requested state and sample again")
		}
		value = current
		if i < 2 {
			select {
			case <-ctx.Done():
				return r, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	v.Samples = append(v.Samples, InputSample{State: state, Value: value, At: time.Now().UTC()})
	resultState := "sampling"
	if len(v.Samples) == 3 {
		if v.Samples[0].Value != v.Samples[2].Value || v.Samples[0].Value == v.Samples[1].Value {
			return fail(errors.New("input did not change and return as expected"))
		}
		if v.Input != "cover" && (v.Samples[0].Value || !v.Samples[1].Value) {
			return fail(errors.New("firmware input polarity does not match released/pressed; inspect wiring and configuration"))
		}
		v.Verified = true
		resultState = "completed"
	}
	if err := c.transition(id, resultState, fmt.Sprintf("operator reported %s; three stable readings observed", state), v); err != nil {
		return r, err
	}
	if v.Verified {
		c.mu.Lock()
		defer c.mu.Unlock()
		var current MachineProfile
		if err := c.store.setting("profile", &current); err != nil {
			return r, err
		}
		if current.Fingerprint != p.Fingerprint {
			return r, errors.New("profile changed before verification was saved")
		}
		if current.InputChecks == nil {
			current.InputChecks = map[string]string{}
		}
		current.InputChecks[v.Input] = id
		if err := c.store.setSetting("profile", current); err != nil {
			return r, err
		}
		return c.store.get(id)
	}
	return c.Record(id)
}

func (c *Controller) verifiedInput(input string, identity map[string]string) (InputVerification, error) {
	p, err := c.profileFor(identity)
	if err != nil {
		return InputVerification{}, err
	}
	r, err := c.Record(p.InputChecks[input])
	if err != nil {
		return InputVerification{}, err
	}
	var v InputVerification
	err = json.Unmarshal(r.Result, &v)
	if err != nil || r.Kind != "input-check" || r.State != "completed" || !v.Verified || v.ProfileFingerprint != p.Fingerprint || len(v.Samples) != 3 {
		return v, errors.New("no matching completed input verification")
	}
	return v, nil
}
