package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

type MoveSpec struct {
	Axis            string   `json:"axis"`
	Distance        float64  `json:"distance"`
	Feed            float64  `json:"feed"`
	Units           string   `json:"units"`
	CoordinateFrame string   `json:"coordinate_frame"`
	Minimum         *float64 `json:"minimum"`
	Maximum         *float64 `json:"maximum"`
}
type MotionPlan struct {
	Action         string    `json:"action"`
	Spec           *MoveSpec `json:"spec,omitempty"`
	Start          *float64  `json:"start,omitempty"`
	Destination    *float64  `json:"destination,omitempty"`
	Commands       []string  `json:"commands"`
	TimeoutSeconds float64   `json:"timeout_seconds"`
	SimulationOnly bool      `json:"simulation_only"`
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func PlanMove(s MoveSpec, start float64) (MotionPlan, error) {
	p := MotionPlan{Action: "move", Spec: &s, Start: &start, SimulationOnly: true}
	if len(s.Axis) != 1 || !strings.Contains("XYZ", s.Axis) || s.Units != "mm" || s.CoordinateFrame != "machine" {
		return p, errors.New("move requires X/Y/Z, mm units and machine coordinates")
	}
	if !finite(start) || !finite(s.Distance) || math.Abs(s.Distance) < 0.001 || math.Abs(s.Distance) > 5 || !finite(s.Feed) || s.Feed < 1 || s.Feed > 300 {
		return p, errors.New("move limits: distance 0.001–5 mm, feed 1–300 mm/min")
	}
	if s.Minimum == nil || s.Maximum == nil || !finite(*s.Minimum) || !finite(*s.Maximum) || *s.Minimum >= *s.Maximum {
		return p, errors.New("explicit minimum and maximum machine positions are required")
	}
	dest := math.Round((start+s.Distance)*10000) / 10000
	if !finite(dest) || start < *s.Minimum || start > *s.Maximum || dest < *s.Minimum || dest > *s.Maximum {
		return p, errors.New("start or destination is outside the supplied travel limits")
	}
	p.Destination = &dest
	p.Commands = []string{"M120", "G21", "G90", fmt.Sprintf("G53 G1 %s%.4f F%.4f", s.Axis, dest, s.Feed), "M400", "M121"}
	p.TimeoutSeconds = math.Ceil(2*math.Abs(s.Distance)/s.Feed*60 + 15)
	return p, nil
}
func PlanHome() MotionPlan {
	return MotionPlan{Action: "home", Commands: []string{"$H", "M400"}, TimeoutSeconds: 180, SimulationOnly: true}
}

func (c *Controller) PreviewMove(ctx context.Context, s MoveSpec) (MotionPlan, error) {
	status, err := c.Refresh(ctx)
	if err != nil {
		return MotionPlan{}, err
	}
	return planFromStatus(s, status)
}
func planFromStatus(s MoveSpec, status Status) (MotionPlan, error) {
	axis := strings.Index("XYZ", s.Axis)
	if len(s.Axis) != 1 || axis < 0 || status.Stale || status.Report == nil || len(status.Report.Machine) < 3 {
		return MotionPlan{}, errors.New("fresh XYZ machine coordinates are required")
	}
	fields := strings.Split(status.Report.Fields["C"], ",")
	if len(fields) < 3 || fields[2] != "0" {
		return MotionPlan{}, errors.New("status coordinates must be confirmed in millimeters")
	}
	return PlanMove(s, status.Report.Machine[axis])
}

func (c *Controller) Home(ctx context.Context, key string) (Record, error) {
	return c.motion(ctx, nil, key)
}
func (c *Controller) Move(ctx context.Context, s MoveSpec, key string) (Record, error) {
	if s.Minimum != nil {
		v := *s.Minimum
		s.Minimum = &v
	}
	if s.Maximum != nil {
		v := *s.Maximum
		s.Maximum = &v
	}
	return c.motion(ctx, &s, key)
}

func (c *Controller) motion(ctx context.Context, spec *MoveSpec, key string) (Record, error) {
	op := homeAxes
	action := "home"
	if spec != nil {
		op = moveAxis
		action = "move"
	}
	if err := c.authorize(op); err != nil {
		return Record{}, err
	}
	input, _ := json.Marshal(spec)
	c.mu.Lock()
	previous, ok, err := c.store.request(action, key, string(input))
	c.mu.Unlock()
	if ok || err != nil {
		return previous, err
	}
	if err = c.acquire(); err != nil {
		return Record{}, err
	}
	r, err := c.readiness(ctx)
	if err != nil {
		c.release()
		return Record{}, err
	}
	for _, reason := range r.Blockers {
		if spec == nil && reason == "XYZ homing is unconfirmed" {
			continue
		}
		c.release()
		return Record{}, fmt.Errorf("motion refused: %s", reason)
	}
	plan := PlanHome()
	if spec != nil {
		plan, err = planFromStatus(*spec, r.Status)
		if err != nil {
			c.release()
			return Record{}, err
		}
	}
	c.mu.Lock()
	// A competing request may have completed its readiness check first.
	if old, ok, e := c.store.request(action, key, string(input)); ok || e != nil {
		c.mu.Unlock()
		c.release()
		return old, e
	}
	record := Record{ID: newID(), Kind: "operation", State: "accepted", RequestedAction: action}
	record.Result, _ = json.Marshal(plan)
	err = c.persist(&record)
	if err == nil {
		err = c.store.remember(action, key, string(input), record.ID)
	}
	c.mu.Unlock()
	if err != nil {
		c.release()
		return Record{}, err
	}
	g := r.Status.Generation
	epoch := c.haltEpoch.Load()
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
		ctx, cancel := context.WithTimeout(c.ctx, time.Duration(plan.TimeoutSeconds*float64(time.Second)))
		defer cancel()
		err := c.session.transaction(ctx, func(t *transaction) error {
			c.trackHalt(t)
			if t.generation != g || t.haltEpoch != epoch {
				return ErrDisconnected
			}
			c.mu.Lock()
			armed := c.armedGeneration == g && c.armedEpoch == epoch && time.Now().Before(c.armedUntil)
			c.mu.Unlock()
			if !armed {
				return ErrHalted
			}
			if err := c.fresh(t); err != nil {
				return err
			}
			if err := c.transition(record.ID, "running", "executing simulated "+action, plan); err != nil {
				return err
			}
			for _, command := range plan.Commands {
				if err := c.ack(t, op, command); err != nil {
					return err
				}
			}
			return c.fresh(t)
		})
		if err == nil && spec == nil {
			var axes map[string]bool
			axes, err = c.homing(ctx)
			if err == nil && (!axes["X"] || !axes["Y"] || !axes["Z"]) {
				err = errors.New("homing completion unconfirmed")
			}
		}
		if err == nil && spec != nil {
			status := c.Status()
			index := strings.Index("XYZ", spec.Axis)
			if status.Generation != g || status.Stale || status.Report == nil || len(status.Report.Machine) < 3 || math.Abs(status.Report.Machine[index]-*plan.Destination) > 0.001 {
				err = errors.New("move destination unconfirmed")
			}
		}
		if err == nil && (c.session.snapshot().Generation != g || c.haltEpoch.Load() != epoch) {
			err = ErrDisconnected
		}
		if err != nil {
			c.mu.Lock()
			c.armedGeneration = 0
			c.mu.Unlock()
			release()
			_ = c.transition(record.ID, outcome(err), err.Error(), plan)
			return
		}
		release()
		_ = c.transition(record.ID, "completed", "simulated completion observed", plan)
	}()
	return record, nil
}
