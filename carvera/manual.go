package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"cncdeck/protocol"
)

var manualJogSyntax = regexp.MustCompile(`^G53 G1 [XYZ]-?[0-9]{1,3}\.[0-9]{4} F[0-9]{1,3}\.[0-9]{4}$`)

type ManualRequest struct {
	Axis      string  `json:"axis"`
	Distance  float64 `json:"distance_mm"`
	Enabled   *bool   `json:"enabled"`
	Confirmed bool    `json:"confirmed"`
}

func (c *Controller) Manual(ctx context.Context, action string, q ManualRequest, key string) (Record, error) {
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return Record{}, ErrForbidden
	}
	if !q.Confirmed {
		return Record{}, errors.New("confirm the machine action")
	}
	input, _ := json.Marshal(q)
	scope := "manual:" + action
	c.mu.Lock()
	prior, found, err := c.store.request(scope, key, string(input))
	c.mu.Unlock()
	if found || err != nil {
		return prior, err
	}
	if err = c.acquire(); err != nil {
		return Record{}, err
	}

	owned := true
	defer func() {
		if owned {
			c.release()
		}
	}()

	r, err := c.readiness(ctx)
	if err != nil {
		return Record{}, err
	}
	profile, err := c.profileFor(r.Identity)
	if err != nil {
		if c.cfg.Capability == Simulation {
			xMin, yMin, zMin := -302.0, -212.0, -121.0
			xMax, yMax, zMax := 0.0, 0.0, 20.0
			profile = MachineProfile{
				Axes: map[string]AxisLimits{
					"X": {Minimum: &xMin, Maximum: &xMax},
					"Y": {Minimum: &yMin, Maximum: &yMax},
					"Z": {Minimum: &zMin, Maximum: &zMax},
				},
			}
		} else {
			return Record{}, err
		}
	}
	if err = checkManualState(r, action); err != nil {
		return Record{}, err
	}
	cmd := ""
	plan := MotionPlan{}
	limit := 15 * time.Second
	switch action {
	case "jog":
		if r.Homed == nil || !*r.Homed {
			return Record{}, errors.New("home XYZ before jogging")
		}
		if err = jawModes(r.Status.Report); err != nil {
			return Record{}, err
		}
		travel := profile.Axes[q.Axis]
		safeMin, safeMax, rawMin, rawMax, limitErr := jogAxisRange(q.Axis, travel)
		if limitErr != nil {
			return Record{}, limitErr
		}
		minLimit, maxLimit := safeMin, safeMax
		if idx := strings.Index("XYZ", q.Axis); idx >= 0 && r.Status.Report != nil && len(r.Status.Report.Machine) > idx {
			cur := r.Status.Report.Machine[idx]
			// If already parked between safeMax and rawMax (e.g. after clearing a home-switch alarm),
			// allow stepping away from the switch in the negative direction without trapping the axis.
			if cur > safeMax && cur <= rawMax && q.Distance < 0 {
				maxLimit = cur
			}
			if cur < safeMin && cur >= rawMin && q.Distance > 0 {
				minLimit = cur
			}
		}
		feed := 300.0
		if q.Axis == "Z" {
			feed = 120
		}
		if travel.MaxFeed != nil {
			feed = math.Min(feed, *travel.MaxFeed)
		}
		plan, err = planFromStatus(MoveSpec{
			Axis: q.Axis, Distance: q.Distance, Feed: feed, Units: "mm", CoordinateFrame: "machine",
			Minimum: &minLimit, Maximum: &maxLimit,
		}, r.Status)
		if err != nil {
			return Record{}, err
		}
		plan.SimulationOnly = false
		cmd = fmt.Sprintf("G53 G1 %s%.4f F%.4f", q.Axis, *plan.Destination, feed)
		limit = time.Duration(plan.TimeoutSeconds * float64(time.Second))
	case "home":
		cmd, limit = "$H", 3*time.Minute
	case "clear-alarm":
		cmd = "$X"
	case "ext":
		if q.Enabled == nil || r.Diagnostic.EXT == nil {
			return Record{}, errors.New("EXT state is unavailable")
		}
		cmd = "M852"
		if *q.Enabled {
			cmd = "M851 S100"
		}
	default:
		return Record{}, errors.New("unknown machine action")
	}

	c.mu.Lock()
	if prior, found, err = c.store.request(scope, key, string(input)); found || err != nil {
		c.mu.Unlock()
		return prior, err
	}
	data, _ := json.Marshal(q)
	record := Record{ID: newID(), Kind: "operation", State: "accepted", RequestedAction: action, Result: data}
	err = c.persist(&record)
	if err == nil {
		err = c.store.remember(scope, key, string(input), record.ID)
	}
	c.mu.Unlock()
	if err != nil {
		return Record{}, err
	}
	epoch := c.haltEpoch.Load()
	owned = false
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		released := false
		release := func() {
			if !released {
				released = true
				c.release()
			}
		}
		defer release()
		run, cancel := context.WithTimeout(c.ctx, limit)
		defer cancel()
		if c.transition(record.ID, "running", action, nil) != nil {
			return
		}
		err := c.runManual(run, r, epoch, action, cmd, plan)
		state, detail := "completed", "machine confirmed completion"
		if err != nil {
			state, detail = outcome(err), err.Error()
		}
		release()
		_ = c.transition(record.ID, state, detail, nil)
	}()
	switch action {
	case "home":
		c.supersedePendingProposals(func(p Proposal) bool {
			return p.Kind == "manual_home"
		}, "Superseded by direct homing.", record.ID)
	case "clear-alarm":
		c.supersedePendingProposals(func(p Proposal) bool {
			return p.Kind == "manual_clear_alarm"
		}, "Superseded by direct alarm clear.", record.ID)
	}
	return record, nil
}

func checkManualState(r Readiness, action string) error {
	want := "Idle"
	if action == "clear-alarm" {
		want = "Alarm"
	}
	s := r.Status
	if !s.Connected || s.Stale || s.Report == nil || s.Report.State != want {
		return fmt.Errorf("wait for a fresh %s report", want)
	}
	d := r.Diagnostic
	if r.SpindleRPM == nil || *r.SpindleRPM != 0 || d == nil {
		return errors.New("wait for the spindle to stop")
	}
	for _, pin := range []*bool{d.EmergencyStop, d.SpindleOn, d.LaserOn} {
		if pin == nil || *pin {
			return errors.New("release E-stop and verify spindle and laser are off")
		}
	}
	if action == "jog" || action == "home" {
		if d.ProbeTriggered == nil || *d.ProbeTriggered || d.CalibrationTriggered == nil || *d.CalibrationTriggered {
			return errors.New("release the probe and tool setter before moving")
		}
	}
	return nil
}

func (c *Controller) runManual(ctx context.Context, before Readiness, epoch uint64, action, cmd string, plan MotionPlan) error {
	generation := before.Status.Generation
	err := c.session.transaction(ctx, func(t *transaction) error {
		c.trackHalt(t)
		if t.generation != generation || t.haltEpoch != epoch {
			return ErrDisconnected
		}
		if action == "clear-alarm" {
			var haltCode string
			if err := c.dispatch(t.ctx, t, queryStatus, ""); err != nil {
				return err
			}
			for {
				f, err := t.next()
				if err != nil {
					return err
				}
				if f.Type != protocol.Status {
					continue
				}
				r, err := protocol.ParseReport(string(f.Data))
				if err != nil || r.State != "Alarm" || len(r.Spindle) == 0 || r.Spindle[0] != 0 {
					return errors.New("the machine alarm changed before clearing it")
				}
				haltCode = strings.TrimSpace(r.Fields["H"])
				break
			}
			okMatch := func(line string) bool { return line == "ok" || strings.HasPrefix(line, "ok ") }
			// Try $X first; Carvera/Smoothieware HALT states (for example H:41)
			// often stay in Alarm after $X and require M999 to exit HALT.
			var firstErr error
			if err := c.dispatch(t.ctx, t, manualCommand, cmd); err != nil {
				return err
			}
			if _, err := readTextWithAlarm(t, okMatch, true); err != nil {
				firstErr = err
			}
			after, err := c.queryStatusInTx(t)
			if err != nil {
				return err
			}
			if after.State == "Idle" {
				return nil
			}
			if err := c.dispatch(t.ctx, t, manualCommand, "M999"); err != nil {
				return err
			}
			_, secondErr := readTextWithAlarm(t, okMatch, true)
			for i := 0; i < 6; i++ {
				after, err = c.queryStatusInTx(t)
				if err != nil {
					return err
				}
				if after.State == "Idle" {
					return nil
				}
				select {
				case <-t.stop:
					return ErrHalted
				case <-t.ctx.Done():
					return t.ctx.Err()
				case <-time.After(250 * time.Millisecond):
				}
			}
			if h := strings.TrimSpace(after.Fields["H"]); h != "" {
				haltCode = h
			}
			reason := after.State
			if haltCode != "" {
				reason = fmt.Sprintf("%s (H:%s)", after.State, haltCode)
			}
			if secondErr != nil {
				return fmt.Errorf("machine remained in %s after $X and M999 (%v) — check for a physical bind or power-cycle the controller", reason, secondErr)
			}
			if firstErr != nil {
				return fmt.Errorf("machine remained in %s after $X (%v) and M999 — check for a physical bind or power-cycle the controller", reason, firstErr)
			}
			return fmt.Errorf("machine remained in %s after $X and M999 — check for a physical bind or power-cycle the controller", reason)
		}
		if err := c.fresh(t); err != nil {
			return err
		}
		now := c.session.snapshot().Report
		if now == nil || !slices.Equal(now.Machine, before.Status.Report.Machine) {
			return errors.New("machine position changed before the command")
		}
		if action == "jog" {
			if err := jawModes(now); err != nil {
				return err
			}
		}
		t.pollWhileWaiting = func() error { return c.dispatch(t.ctx, t, queryStatus, "") }
		if err := c.ack(t, manualCommand, cmd); err != nil {
			return err
		}
		if action == "jog" || action == "home" {
			if err := c.ack(t, jawWait, ""); err != nil {
				return err
			}
		}
		return c.fresh(t)
	})
	if err != nil {
		return err
	}
	switch action {
	case "home":
		axes, err := c.homing(ctx)
		if err != nil {
			return err
		}
		if !axes["X"] || !axes["Y"] || !axes["Z"] {
			return errors.New("XYZ homing completion is unconfirmed")
		}
	case "jog":
		r := c.Status().Report
		i := strings.Index("XYZ", plan.Spec.Axis)
		if r == nil || len(r.Machine) < 3 || math.Abs(r.Machine[i]-*plan.Destination) > .01 {
			return errors.New("jog destination is unconfirmed")
		}
	case "ext":
		raw, err := c.Diagnostic(ctx)
		if err != nil {
			return err
		}
		d, err := protocol.ParseDiagnostic(raw)
		if err != nil || d.EXT == nil || *d.EXT != (cmd == "M851 S100") {
			return errors.New("EXT did not report the requested state")
		}
	}
	if c.session.snapshot().Generation != generation || c.haltEpoch.Load() != epoch {
		return ErrDisconnected
	}
	return nil
}
