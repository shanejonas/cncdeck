package carvera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"time"

	"cncdeck/protocol"
)

var loadCutterSyntax = regexp.MustCompile(`^(M6 T(?:0|[1-9][0-9]?|999990)|M490\.2|M491)$`)

type CutterChange struct {
	Tool    int      `json:"tool"`
	TLO     *float64 `json:"tlo_mm,omitempty"`
	Warning string   `json:"warning,omitempty"`
}

const tloDriftWarningThresholdMM = 0.15

var toolChangeStartTimeout = 10 * time.Second

// checkAndRecordToolTLO compares a newly measured tool length offset against
// the tool library's prior LastMeasuredTLO, emits a tlo_drift_warning event
// when the shift exceeds 0.15 mm, and records the new calibration.
func (c *Controller) checkAndRecordToolTLO(tool int, newTLO float64) string {
	var warning string
	if prev, err := c.GetTool(tool); err == nil && prev.LastMeasuredTLO != nil && *prev.LastMeasuredTLO != 0 {
		prevTLO := *prev.LastMeasuredTLO
		drift := math.Abs(newTLO - prevTLO)
		if drift > tloDriftWarningThresholdMM {
			warning = fmt.Sprintf("T%d measured TLO shifted by %.3f mm from last calibration (%.3f -> %.3f mm) — verify correct cutter and collar seating", tool, drift, prevTLO, newTLO)
			slog.Warn(warning, "tool", tool, "prev_tlo_mm", prevTLO, "new_tlo_mm", newTLO, "drift_mm", drift)
			if c.Events != nil {
				c.Events.Publish("tlo_drift_warning", map[string]any{
					"tool":        tool,
					"prev_tlo_mm": prevTLO,
					"new_tlo_mm":  newTLO,
					"drift_mm":    drift,
					"message":     warning,
				})
			}
		}
	}
	_ = c.RecordToolCalibration(tool, newTLO)
	return warning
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
		run, cancel := context.WithTimeout(c.ctx, 60*time.Minute)
		defer cancel()
		result, err := c.changeCutter(run, t, tool, epoch, rec.ID)
		if err == nil && result != nil {
			measurement.Warning = c.checkAndRecordToolTLO(tool, *result)
		}
		measurement.TLO = result
		release()
		_, _ = c.finishMachiningRecord(rec, err, measurement)
	}()
	supersedeNote := fmt.Sprintf("Superseded by direct tool preparation for T%d.", tool)
	if calibrateOnly {
		supersedeNote = fmt.Sprintf("Superseded by direct tool calibration for T%d.", tool)
	}
	c.supersedePendingProposals(func(p Proposal) bool {
		if calibrateOnly {
			if p.Kind != "calibrate_tool" {
				return false
			}
		} else if p.Kind != "prepare_tool" && p.Kind != "calibrate_tool" {
			return false
		}
		tNum, ok := proposalToolNumber(p)
		return ok && tNum == tool
	}, supersedeNote, rec.ID)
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
	seenToolWait := *before.ActiveTool == tool
	settledIdlePolls := 0
	startDeadline := time.Now().Add(toolChangeStartTimeout)
	for {
		pollWait := 250 * time.Millisecond
		if settledIdlePolls > 0 {
			pollWait = 350 * time.Millisecond
		} else if last == "Tool" {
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
		if (err != nil && errors.Is(err, ErrDisconnected)) || (err == nil && status.Generation != g) {
			if last == "Tool" && c.cfg.Timeout >= 2*time.Second {
				if nextGen, ok := c.waitForToolChangeReconnect(ctx, tool, epoch); ok {
					g = nextGen
					c.mu.Lock()
					c.toolChangeGeneration = nextGen
					c.mu.Unlock()
					continue
				}
			}
			if err != nil {
				return nil, err
			}
			return nil, ErrDisconnected
		}
		if err != nil {
			return nil, err
		}
		r := status.Report
		if r == nil || r.State == "Alarm" {
			return nil, errors.New("tool preparation stopped")
		}
		if r.State == "Tool" {
			settledIdlePolls = 0
			if last != "Tool" {
				seenToolWait = true
				if err = c.transition(id, "tool_change_wait", "Install the tool, then confirm it is installed.", nil); err != nil {
					return nil, err
				}
			}
		}
		if r.State == "Run" {
			settledIdlePolls = 0
			if last != "Run" {
				detail := "Moving to tool-change position."
				if seenToolWait {
					detail = "Measuring tool length."
				}
				if err = c.transition(id, "running", detail, nil); err != nil {
					return nil, err
				}
			}
		}
		if r.State == "Idle" && (last == "Run" || last == "Tool") {
			atcClear := strings.TrimSpace(r.Fields["A"]) == ""
			toolMatched := len(r.Tool) >= 3 && r.Tool[0] == float64(tool) && (r.Tool[2] == -1 || r.Tool[2] == float64(tool))
			if atcClear && toolMatched {
				settledIdlePolls++
			} else {
				settledIdlePolls = 0
			}
			if settledIdlePolls >= 2 {
				inspectDeadline := time.Now().Add(15 * time.Second)
				for {
					if c.haltEpoch.Load() != epoch {
						return nil, ErrHalted
					}
					t, _, err := c.machiningState(ctx)
					if err == nil {
						if t.Status.Generation != g {
							return nil, ErrDisconnected
						}
						if t.CurrentMeasurement == nil || t.ReferenceMeasurement == nil || *t.CurrentMeasurement >= 0 || *t.ReferenceMeasurement >= 0 ||
							!nearFloat(*t.CurrentMeasurement-*t.ReferenceMeasurement, *t.CoordinateTLO, .003) {
							return nil, errors.New("the tool length was not verified")
						}
						return t.CoordinateTLO, nil
					}
					if !isTransientToolInspectionErr(err) || !time.Now().Before(inspectDeadline) {
						return nil, err
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(300 * time.Millisecond):
					}
				}
			}
		} else if r.State != "Idle" {
			settledIdlePolls = 0
		}
		if r.State == "Idle" && last == "" && time.Now().After(startDeadline) {
			return nil, errors.New("the tool cycle did not complete")
		}
		if r.State != "Idle" {
			last = r.State
		}
	}
}

func isTransientToolInspectionErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrBusy) {
		return true
	}
	msg := err.Error()
	for _, substr := range []string{
		"tool inspection requires Idle state",
		"modal report lacks",
		"did not finish reporting active units",
		"tool or offset changed during inspection",
		"machine changed during the check",
		"wait for Idle",
	} {
		if strings.Contains(msg, substr) {
			return true
		}
	}
	return false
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

func (c *Controller) waitForToolChangeReconnect(ctx context.Context, tool int, epoch uint64) (uint64, bool) {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if c.haltEpoch.Load() != epoch {
			return 0, false
		}
		snap := c.session.snapshot()
		if snap.Connected && snap.Generation > 0 {
			st, err := c.toolChangeRefresh(ctx, snap.Generation, epoch)
			if err == nil && st.Connected && st.Report != nil && !st.Stale {
				switch st.Report.State {
				case "Tool", "Run":
					return st.Generation, true
				case "Idle":
					if len(st.Report.Tool) >= 3 && st.Report.Tool[0] == float64(tool) {
						return st.Generation, true
					}
				case "Alarm":
					return 0, false
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(250 * time.Millisecond):
		}
	}
	return 0, false
}

func (c *Controller) ConfirmCutter(ctx context.Context, confirmed bool) (map[string]bool, error) {
	result := map[string]bool{"accepted": false}
	c.mu.Lock()
	active, target := c.toolChangeRunning, c.toolChangeTarget
	generation, epoch := c.toolChangeGeneration, c.toolChangeEpoch
	jobRunning := c.machiningJob
	c.mu.Unlock()
	if (c.cfg.Capability != Machining && c.cfg.Capability != Simulation) || !confirmed {
		return result, ErrForbidden
	}
	if !active && !jobRunning {
		// Also permit confirming M490.2 when live controller status reports State == "Tool"
		// (for example, an active SD job after a daemon restart or TCP reconnect).
		snap := c.session.snapshot()
		inToolState := snap.Connected && snap.Report != nil && snap.Report.State == "Tool"
		if !inToolState {
			if st, err := c.Refresh(ctx); err == nil && st.Connected && st.Report != nil && st.Report.State == "Tool" {
				inToolState = true
			}
		}
		if !inToolState {
			return result, ErrForbidden
		}
	}
	confirmTimeout := max(15*time.Second, c.cfg.Timeout)
	ctx, cancel := context.WithTimeout(ctx, confirmTimeout)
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
