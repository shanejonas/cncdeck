package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"cncdeck/protocol"
)

type ProbeSpec struct {
	Axis            string  `json:"axis"`
	Direction       int     `json:"direction"`
	Travel          float64 `json:"travel"`
	Feed            float64 `json:"feed"`
	Retract         float64 `json:"retract"`
	Units           string  `json:"units"`
	CoordinateFrame string  `json:"coordinate_frame"`
	Tool            string  `json:"tool"`
	ExpectedTool    *int    `json:"expected_tool,omitempty"`
	// Origin is the desired work coordinate at contact, e.g. plate thickness.
	// Nil means measure only. Only explicit G54 origin updates are supported.
	Origin *float64 `json:"origin,omitempty"`
}
type ProbePlan struct {
	Spec           ProbeSpec `json:"spec"`
	Setup          []string  `json:"setup"`
	Search         string    `json:"search"`
	AfterContact   []string  `json:"after_contact"`
	ResultFrame    string    `json:"result_frame"`
	Input          string    `json:"input"`
	TimeoutSeconds float64   `json:"timeout_seconds"`
}

func PlanProbe(s ProbeSpec) (ProbePlan, error) {
	if s.Axis != "X" && s.Axis != "Y" && s.Axis != "Z" {
		return ProbePlan{}, errors.New("axis must be X, Y or Z")
	}
	if s.Direction != -1 && s.Direction != 1 {
		return ProbePlan{}, errors.New("direction must be -1 or 1")
	}
	if s.Units != "mm" {
		return ProbePlan{}, errors.New("only explicit millimeter units are supported")
	}
	if s.CoordinateFrame != "G54" {
		return ProbePlan{}, errors.New("coordinate_frame must be G54")
	}
	if s.Tool != "wired-touchplate" && s.Tool != "wireless-probe" {
		return ProbePlan{}, errors.New("tool must explicitly identify wired-touchplate or wireless-probe")
	}
	if s.ExpectedTool != nil && (*s.ExpectedTool < 0 || *s.ExpectedTool > 999999) {
		return ProbePlan{}, errors.New("expected_tool must be 0–999999")
	}
	if s.Tool == "wireless-probe" && (s.ExpectedTool == nil || (*s.ExpectedTool != 9999 && *s.ExpectedTool < 999990)) {
		return ProbePlan{}, errors.New("wireless probe requires expected_tool 9999 or 999990–999999; tool 0 needs configuration verification")
	}
	for _, v := range []float64{s.Travel, s.Feed, s.Retract} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return ProbePlan{}, errors.New("probe distances and feed must be finite and positive")
		}
	}
	if s.Travel < 0.001 || s.Retract < 0.001 || s.Travel > 50 || s.Feed < 1 || s.Feed > 300 || s.Retract > s.Travel {
		return ProbePlan{}, errors.New("probe limits: travel/retract >=0.001 mm, travel <=50 mm, feed 1–300 mm/min, retract <=travel")
	}
	if s.Origin != nil && (math.IsNaN(*s.Origin) || math.IsInf(*s.Origin, 0) || math.Abs(*s.Origin) > 1000) {
		return ProbePlan{}, errors.New("origin must be finite and within +/-1000 mm")
	}
	p := ProbePlan{Spec: s, Setup: []string{"M120", "G21", "G54", "G91"}, Search: fmt.Sprintf("G38.2 %s%.4f F%.4f", s.Axis, float64(s.Direction)*s.Travel, s.Feed), ResultFrame: "machine/mm", Input: "firmware probe pin (diagnostic P[0]); existing tool is not changed", TimeoutSeconds: math.Ceil(1.5*(s.Travel+s.Retract)/s.Feed*60 + 10)}
	if s.Origin != nil {
		p.AfterContact = append(p.AfterContact, fmt.Sprintf("G10 L20 P1 %s%.4f", s.Axis, *s.Origin))
	}
	p.AfterContact = append(p.AfterContact, "G91", fmt.Sprintf("G1 %s%.4f F%.4f", s.Axis, -float64(s.Direction)*s.Retract, s.Feed), "M400", "M121")
	return p, nil
}
func (c *Controller) Probe(ctx context.Context, spec ProbeSpec, key string) (Record, error) {
	if err := c.authorize(probeCommand); err != nil {
		return Record{}, err
	}
	if spec.Origin != nil {
		v := *spec.Origin
		spec.Origin = &v
	}
	if spec.ExpectedTool != nil {
		v := *spec.ExpectedTool
		spec.ExpectedTool = &v
	}
	plan, err := PlanProbe(spec)
	if err != nil {
		return Record{}, err
	}
	encoded, _ := json.Marshal(spec)
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok, e := c.store.request("probe", key, string(encoded)); ok || e != nil {
		return r, e
	}
	if err = c.acquire(); err != nil {
		return Record{}, err
	}
	r := Record{ID: newID(), Kind: "operation", State: "accepted", RequestedAction: "probe"}
	r.Result, _ = json.Marshal(plan)
	if err = c.persist(&r); err != nil {
		c.release()
		return Record{}, err
	}
	if err = c.store.remember("probe", key, string(encoded), r.ID); err != nil {
		c.release()
		return Record{}, err
	}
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
		var result protocol.ProbeResult
		err := c.session.transaction(ctx, func(t *transaction) error {
			c.trackHalt(t)
			if err := c.fresh(t); err != nil {
				return err
			}
			status := c.Status()
			if spec.ExpectedTool != nil && (status.Report == nil || len(status.Report.Tool) == 0 || status.Report.Tool[0] != float64(*spec.ExpectedTool)) {
				return errors.New("current tool does not match expected_tool; no tool change was sent")
			}
			if err := c.dispatch(ctx, t, queryDiagnostic, ""); err != nil {
				return err
			}
			for {
				f, err := t.next()
				if err != nil {
					return err
				}
				if f.Type != protocol.Diagnostic {
					continue
				}
				d, err := protocol.ParseDiagnostic(string(f.Data))
				if err != nil {
					return err
				}
				if d.ProbeTriggered == nil || *d.ProbeTriggered {
					return errors.New("probe input is triggered or unknown; no movement sent")
				}
				break
			}
			if err := c.transition(r.ID, "running", "exclusive probing sequence started", plan); err != nil {
				return err
			}
			for _, command := range plan.Setup {
				if err := c.ack(t, probeCommand, command); err != nil {
					return err
				}
			}
			if err := c.dispatch(ctx, t, probeCommand, plan.Search); err != nil {
				return err
			}
			var buf string
			gotContact, gotAck := false, false
			for !gotContact || !gotAck {
				f, e := t.next()
				if e != nil {
					return e
				}
				if f.Type == protocol.Status {
					report, e := protocol.ParseReport(string(f.Data))
					if e == nil && report.State == "Alarm" {
						return errors.New("halt/alarm during probe; no retract sent")
					}
					continue
				}
				if f.Type != protocol.Text {
					continue
				}
				buf += string(f.Data)
				if len(buf) > 16384 {
					return errors.New("probe response too long")
				}
				for {
					line, rest, ok := strings.Cut(buf, "\n")
					if !ok {
						break
					}
					buf = rest
					line = strings.TrimSpace(line)
					lower := strings.ToLower(line)
					if strings.HasPrefix(lower, "error") || strings.HasPrefix(lower, "alarm") {
						return errors.New(line)
					}
					if strings.HasPrefix(line, "[PRB:") {
						var err error
						result, err = protocol.ParseProbe(line)
						if err != nil {
							return err
						}
						if !result.Contact {
							return errors.New("probe completed without contact; no retract sent")
						}
						gotContact = true
					}
					if line == "ok" {
						gotAck = true
					}
				}
			}
			if err := c.transition(r.ID, "contact", "contact measured; retract not yet confirmed", result); err != nil {
				return err
			}
			for _, command := range plan.AfterContact {
				if err := c.ack(t, probeCommand, command); err != nil {
					return err
				}
			}
			return c.fresh(t)
		})
		if err != nil {
			release()
			_ = c.transition(r.ID, outcome(err), err.Error(), map[string]any{"plan": plan, "measurement": result, "retract_confirmed": false})
			return
		}
		release()
		_ = c.transition(r.ID, "completed", "planner barrier acknowledged and fresh Idle observed (simulated)", map[string]any{"plan": plan, "measurement": result, "retract_confirmed": true})
	}()
	return r, nil
}
