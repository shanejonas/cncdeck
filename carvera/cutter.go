package carvera

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"cncdeck/protocol"
)

var loadCutterSyntax = regexp.MustCompile(`^(M6 T(?:0|[1-9][0-9]?|999990)|M490\.2|M491)$`)

type CutterChange struct {
	Tool int      `json:"tool"`
	TLO  *float64 `json:"tlo_mm,omitempty"`
}

func (c *Controller) PrepareTool(ctx context.Context, tool int, confirmed bool) (Record, error) {
	return c.prepareTool(ctx, tool, confirmed, false)
}

// CalibrateTool measures the installed tool only if the expected ID is active.
func (c *Controller) CalibrateTool(ctx context.Context, tool int, confirmed bool) (Record, error) {
	return c.prepareTool(ctx, tool, confirmed, true)
}

func (c *Controller) prepareTool(ctx context.Context, tool int, confirmed, calibrateOnly bool) (Record, error) {
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return Record{}, ErrForbidden
	}
	if (tool < 0 || tool > 99) && tool != 999990 || !confirmed {
		return Record{}, errors.New("confirm tool preparation for Probe, 3D Probe, or cutter T1–T99")
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	t, _, err := c.machiningState(ctx)
	if err != nil {
		c.release()
		return Record{}, err
	}
	if t.ActiveTool == nil || t.TargetTool == nil {
		c.release()
		return Record{}, errors.New("tool status is unavailable")
	}
	if calibrateOnly && (*t.TargetTool != -1 && *t.TargetTool != *t.ActiveTool) {
		c.release()
		return Record{}, errors.New("another tool change is pending")
	}
	if calibrateOnly && *t.ActiveTool != tool {
		c.release()
		return Record{}, errors.New("the active tool changed; check it before calibrating")
	}
	measurement := CutterChange{Tool: tool}
	rec, err := c.beginMachiningRecord(newID(), "tool-change", "prepare tool", measurement)
	if err != nil {
		c.release()
		return Record{}, err
	}
	epoch := c.haltEpoch.Load()
	c.mu.Lock()
	c.toolChangeRunning = true
	c.toolChangeTarget = tool
	c.toolChangeGeneration = t.Status.Generation
	c.toolChangeEpoch = epoch
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		released := false
		release := func() {
			if released {
				return
			}
			released = true
			c.mu.Lock()
			c.toolChangeRunning = false
			c.toolChangeTarget = 0
			c.mu.Unlock()
			c.release()
		}
		defer release()
		run, cancel := context.WithTimeout(c.ctx, 6*time.Minute)
		defer cancel()
		result, err := c.changeCutter(run, t, tool, epoch, rec.ID)
		if err == nil && result != nil {
			_ = c.RecordToolCalibration(tool, *result)
		}
		measurement.TLO = result
		release()
		_, _ = c.finishMachiningRecord(rec, err, measurement)
	}()
	return rec, nil
}

func (c *Controller) changeCutter(ctx context.Context, before ToolInspection, tool int, epoch uint64, id string) (*float64, error) {
	g := before.Status.Generation
	cmd := fmt.Sprintf("M6 T%d", tool)
	if *before.ActiveTool == tool {
		cmd = "M491"
	}
	send, cancel := c.timeout(ctx)
	err := c.session.transaction(send, func(t *transaction) error {
		c.trackHalt(t)
		if t.generation != g || t.haltEpoch != epoch {
			return ErrDisconnected
		}
		if err := c.fresh(t); err != nil {
			return err
		}
		status := c.session.snapshot().Report
		if status == nil || len(status.Tool) < 3 || status.Tool[0] != float64(*before.ActiveTool) || status.Tool[2] != float64(*before.TargetTool) {
			return errors.New("the active or target tool changed before preparation")
		}
		return c.ack(t, loadCutter, cmd)
	})
	cancel()
	if err != nil {
		return nil, err
	}
	last := ""
	startDeadline := time.Now().Add(10 * time.Second)
	for {
		pollWait := 250 * time.Millisecond
		if last == "Tool" {
			pollWait = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollWait):
		}
		if c.haltEpoch.Load() != epoch {
			return nil, ErrHalted
		}
		status, err := c.toolChangeRefresh(ctx, g, epoch)
		if err != nil {
			return nil, err
		}
		if status.Generation != g {
			return nil, ErrDisconnected
		}
		r := status.Report
		if r == nil || r.State == "Alarm" {
			return nil, errors.New("tool preparation stopped")
		}
		if r.State == "Tool" && last != "Tool" {
			if err = c.transition(id, "tool_change_wait", "Install the tool, then confirm it is installed.", nil); err != nil {
				return nil, err
			}
		}
		if r.State == "Run" && last != "Run" {
			if err = c.transition(id, "running", "Measuring tool length.", nil); err != nil {
				return nil, err
			}
		}
		if r.State == "Idle" && (last == "Run" || last == "Tool") && len(r.Tool) >= 3 && r.Tool[0] == float64(tool) {
			t, _, err := c.machiningState(ctx)
			if err != nil {
				return nil, err
			}
			if t.Status.Generation != g {
				return nil, ErrDisconnected
			}
			if t.CurrentMeasurement == nil || t.ReferenceMeasurement == nil || *t.CurrentMeasurement >= 0 || *t.ReferenceMeasurement >= 0 ||
				!nearFloat(*t.CurrentMeasurement-*t.ReferenceMeasurement, *t.CoordinateTLO, .003) {
				return nil, errors.New("the tool length was not verified")
			}
			return t.CoordinateTLO, nil
		}
		if r.State == "Idle" && time.Now().After(startDeadline) {
			return nil, errors.New("the tool cycle did not complete")
		}
		if r.State != "Idle" {
			last = r.State
		}
	}
}

func (c *Controller) toolChangeRefresh(ctx context.Context, generation, epoch uint64) (Status, error) {
	waitLimit := c.cfg.Timeout
	if waitLimit >= 2*time.Second {
		waitLimit = max(45*time.Second, waitLimit)
	} else {
		waitLimit = max(15*time.Second, waitLimit)
	}
	pollCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	retryEvery := min(1500*time.Millisecond, waitLimit/3)
	err := c.session.transaction(pollCtx, func(t *transaction) error {
		c.trackHalt(t)
		if t.generation != generation || t.haltEpoch != epoch {
			return ErrDisconnected
		}
		return c.queryStatusWithRetry(t, retryEvery)
	})
	return c.Status(), err
}

func (c *Controller) ConfirmCutter(ctx context.Context, confirmed bool) (map[string]bool, error) {
	result := map[string]bool{"accepted": false}
	c.mu.Lock()
	active, target := c.toolChangeRunning, c.toolChangeTarget
	generation, epoch := c.toolChangeGeneration, c.toolChangeEpoch
	jobRunning := c.machiningJob
	c.mu.Unlock()
	if (c.cfg.Capability != Machining && c.cfg.Capability != Simulation) || (!active && !jobRunning) || !confirmed {
		return result, ErrForbidden
	}
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	err := c.session.transaction(ctx, func(t *transaction) error {
		c.trackHalt(t)
		if active && (epoch != t.haltEpoch || generation != t.generation) {
			return ErrHalted
		}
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
			if err != nil || r.State != "Tool" || len(r.Tool) < 3 || len(r.Spindle) == 0 || r.Spindle[0] != 0 {
				return errors.New("the mill is not waiting for a tool change")
			}
			if active && r.Tool[2] != float64(target) {
				return errors.New("the mill is not waiting for this tool")
			}
			return c.ack(t, loadCutter, "M490.2")
		}
	})
	result["accepted"] = err == nil
	return result, err
}
