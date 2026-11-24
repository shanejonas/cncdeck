package carvera

import (
	"cncdeck/workspace"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

func (c *Controller) PlanWorkspace(q workspace.PlanRequest) (workspace.Plan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, e := c.workspace()
	if e != nil {
		return workspace.Plan{}, e
	}
	p, e := workspace.PlanMeasurement(s, q)
	if e != nil {
		return p, e
	}
	p.ID = newID()
	b, e := json.Marshal(p)
	if e != nil {
		return p, e
	}
	r := Record{ID: p.ID, Kind: "workspace-plan", State: "ready", Result: b, Observations: []Observation{{time.Now().UTC(), "ready", "Software-only contact plan"}}}
	return p, c.store.save(&r)
}
func (c *Controller) SimulateWorkspace(q workspace.SimulationRequest) (workspace.Measurement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, e := c.workspace()
	if e != nil {
		return workspace.Measurement{}, e
	}
	r, e := c.store.get(q.PlanID)
	if e != nil {
		return workspace.Measurement{}, e
	}
	if r.Kind != "workspace-plan" {
		return workspace.Measurement{}, errors.New("not a workspace plan")
	}
	var p workspace.Plan
	if e = json.Unmarshal(r.Result, &p); e != nil {
		return workspace.Measurement{}, e
	}
	if p.Revision != s.Revision {
		return workspace.Measurement{}, fmt.Errorf("%w: setup revision changed; make a new plan", ErrBusy)
	}
	m, e := workspace.Simulate(p, q)
	if e != nil {
		return m, e
	}
	m.ID = newID()
	b, e := json.Marshal(m)
	if e != nil {
		return m, e
	}
	record := Record{ID: m.ID, Kind: "workspace-measurement", State: m.State, Result: b, Observations: []Observation{{time.Now().UTC(), m.State, "Simulated contacts only; no physical measurement or setup change"}}}
	return m, c.store.save(&record)
}
func (c *Controller) WorkspaceMeasurements() ([]Record, error) {
	return c.store.list("workspace-measurement")
}
