package carvera

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cncdeck/protocol"
)

type ToolInspection struct {
	Identity             map[string]string         `json:"identity"`
	Reports              map[string]string         `json:"reports"`
	Status               Status                    `json:"status"`
	Modal                []string                  `json:"modal"`
	Units                string                    `json:"units"`
	CoordinateSystem     string                    `json:"coordinate_system"`
	Offsets              map[string][]float64      `json:"offsets_mm"`
	Rotations            map[string]float64        `json:"wcs_rotation_degrees"`
	ActiveTool           *int                      `json:"active_tool"`
	TargetTool           *int                      `json:"target_tool"`
	StatusTLO            *float64                  `json:"status_tlo_mm"`
	CoordinateTLO        *float64                  `json:"coordinate_tlo_mm"`
	TLOConsistent        *bool                     `json:"tlo_reports_consistent"`
	CurrentMeasurement   *float64                  `json:"current_tool_measurement_mm"`
	ReferenceMeasurement *float64                  `json:"reference_tool_measurement_mm"`
	SetterPosition       []float64                 `json:"setter_position_machine_mm,omitempty"`
	SetterOffsets        []float64                 `json:"setter_one_off_offsets_mm,omitempty"`
	LastProbe            *protocol.ProbeResult     `json:"last_probe,omitempty"`
	Diagnostic           protocol.DiagnosticReport `json:"diagnostic"`
	Notes                []string                  `json:"notes"`
}

func (c *Controller) inspectionText(ctx context.Context, op intent) (string, error) {
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	var text string
	err := c.session.transaction(ctx, func(t *transaction) error {
		if err := c.dispatch(ctx, t, op, ""); err != nil {
			return err
		}
		var err error
		text, err = readText(t, func(s string) bool { return s == "ok" || strings.HasPrefix(s, "ok ") })
		return err
	})
	return text, err
}

func (c *Controller) InspectTools(ctx context.Context) (ToolInspection, error) {
	if err := c.acquire(); err != nil {
		return ToolInspection{}, err
	}
	defer c.release()
	return c.inspectTools(ctx)
}
func (c *Controller) inspectTools(ctx context.Context) (ToolInspection, error) {
	r := ToolInspection{Reports: map[string]string{}, Offsets: map[string][]float64{}, Rotations: map[string]float64{}, Notes: []string{"An offset value does not prove that the installed tool was physically calibrated. Last probe data may predate this session or come from homing.", "Active and target tools come from status T fields; modal $G tool reporting is separate."}}
	start, err := c.Refresh(ctx)
	if err != nil {
		return r, err
	}
	if start.Report != nil {
		st := start.Report.State
		if st == "Run" {
			c.mu.Lock()
			playing := c.jobPlaying
			toolChanging := c.toolChangeRunning
			c.mu.Unlock()
			feedMoving := len(start.Report.Feed) > 0 && start.Report.Feed[0] > 0
			sdPlaying := len(start.Report.Progress) >= 4 && start.Report.Progress[3] == 1
			spindleRunning := len(start.Report.Spindle) > 0 && start.Report.Spindle[0] > 0
			if toolChanging || playing || feedMoving || sdPlaying || !spindleRunning {
				return r, fmt.Errorf("tool inspection requires Idle state (machine is %s)", st)
			}
		} else if st != "Idle" {
			return r, fmt.Errorf("tool inspection requires Idle state (machine is %s)", st)
		}
	}
	r.Identity, err = c.Identity(ctx)
	if err != nil {
		return r, err
	}
	if !strings.HasPrefix(r.Identity["model"], "CA1,") || !communityProfile(r.Identity["version"]) {
		return r, errors.New("tool inspection supports CA1 community 2.2.0c")
	}
	modalDelays := []time.Duration{150 * time.Millisecond, 300 * time.Millisecond, 500 * time.Millisecond}
	for attempt := 0; attempt < len(modalDelays)+1; attempt++ {
		modal, err := c.inspectionText(ctx, queryModal)
		if err != nil {
			return r, err
		}
		r.Reports["$G"] = modal
		r.Modal = nil
		r.Units = ""
		r.CoordinateSystem = ""
		for _, line := range strings.Split(modal, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[G") && strings.HasSuffix(line, "]") {
				if r.Modal != nil {
					return r, errors.New("multiple modal reports")
				}
				r.Modal = strings.Fields(strings.Trim(line, "[]"))
			}
		}
		for _, word := range r.Modal {
			if word == "G21" {
				r.Units = "mm"
			}
			if word == "G20" {
				r.Units = "inch"
			}
			if isWCS(word) {
				r.CoordinateSystem = word
			}
		}
		if r.Units != "" && r.CoordinateSystem != "" {
			break
		}
		if attempt < len(modalDelays) {
			// Carvera occasionally returns an empty/partial $G reply right as
			// $H or M6 finishes; retry with stepped settle pauses.
			select {
			case <-ctx.Done():
				return r, ctx.Err()
			case <-time.After(modalDelays[attempt]):
			}
		}
	}
	if r.Units == "" || r.CoordinateSystem == "" {
		return r, errors.New("Controller did not finish reporting active units and coordinate system ($G); wait a moment and retry.")
	}
	c.setActiveWCS(r.CoordinateSystem)
	offsets, err := c.inspectionText(ctx, queryOffsets)
	if err != nil {
		return r, err
	}
	r.Reports["$#"] = offsets
	if err := parseOffsets(&r, offsets); err != nil {
		return r, err
	}
	setter, err := c.inspectionText(ctx, queryToolLength)
	if err != nil {
		return r, err
	}
	r.Reports["M493.4"] = setter
	if err := parseSetter(&r, setter); err != nil {
		return r, err
	}
	raw, err := c.Diagnostic(ctx)
	if err != nil {
		return r, err
	}
	r.Diagnostic, err = protocol.ParseDiagnostic(raw)
	if err != nil {
		return r, err
	}
	r.Status, err = c.Refresh(ctx)
	if err != nil {
		return r, err
	}
	if r.Diagnostic.EXT != nil {
		vacuumRuntimeFor(c).setLastEXT(r.Diagnostic.EXT, r.Status.Generation)
	}
	if r.Status.Generation != start.Generation {
		return r, ErrDisconnected
	}
	if start.Report == nil || r.Status.Report == nil || len(start.Report.Tool) < 3 || len(r.Status.Report.Tool) < 3 {
		return r, errors.New("tool status is incomplete")
	}
	for i := 0; i < 3; i++ {
		if start.Report.Tool[i] != r.Status.Report.Tool[i] {
			return r, errors.New("tool or offset changed during inspection")
		}
	}
	t := r.Status.Report.Tool
	if !finite(t[0]) || !finite(t[1]) || !finite(t[2]) || math.Trunc(t[0]) != t[0] || math.Trunc(t[2]) != t[2] || t[0] < -1 || t[0] > 999999 || t[2] < -1 || t[2] > 999999 {
		return r, errors.New("invalid tool number in status")
	}
	active, target := int(t[0]), int(t[2])
	tlo := t[1]
	r.ActiveTool = &active
	r.TargetTool = &target
	r.StatusTLO = &tlo
	if r.CoordinateTLO != nil {
		same := math.Abs(*r.CoordinateTLO-tlo) <= 0.002
		r.TLOConsistent = &same
	}
	return r, nil
}

func isWCS(s string) bool {
	switch s {
	case "G54", "G55", "G56", "G57", "G58", "G59", "G59.1", "G59.2", "G59.3":
		return true
	}
	return false
}
func numberList(s string) ([]float64, error) {
	var out []float64
	for _, f := range strings.Split(s, ",") {
		v, err := strconv.ParseFloat(strings.TrimSpace(f), 64)
		if err != nil || !finite(v) {
			return nil, errors.New("invalid numeric inspection response")
		}
		out = append(out, v)
	}
	return out, nil
}
func parseOffsets(r *ToolInspection, text string) error {
	scale := 1.0
	if r.Units == "inch" {
		scale = 25.4
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[") || !strings.HasSuffix(line, "]") {
			continue
		}
		key, value, ok := strings.Cut(strings.Trim(line, "[]"), ":")
		if !ok {
			return errors.New("malformed offset report")
		}
		if key == "TL0" {
			key = "TLO"
		}
		if seen[key] {
			return errors.New("duplicate offset report")
		}
		seen[key] = true
		if key == "PRB" {
			p, err := protocol.ParseProbe(line)
			if err != nil {
				return err
			}
			for i := range p.Position {
				p.Position[i] *= scale
			}
			r.LastProbe = &p
			continue
		}
		if key != "TLO" && key != "G92" && !isWCS(key) {
			continue
		}
		values, err := numberList(value)
		if err != nil {
			return err
		}
		if key == "TLO" {
			if len(values) != 1 {
				return errors.New("malformed TLO report")
			}
			v := values[0] * scale
			r.CoordinateTLO = &v
			continue
		}
		if len(values) < 3 || len(values) > 6 {
			return errors.New("invalid coordinate offset dimensions")
		}
		for i := 0; i < 3; i++ {
			values[i] *= scale
		}
		if isWCS(key) && len(values) == 6 {
			r.Rotations[key] = values[5]
			values = values[:5]
		}
		r.Offsets[key] = values
	}
	if r.CoordinateTLO == nil || r.Offsets[r.CoordinateSystem] == nil || r.Offsets["G92"] == nil {
		return errors.New("missing active coordinate or TLO report")
	}
	return nil
}

var measurementPattern = regexp.MustCompile(`^current tool offset \[([^\]]+)\] , reference tool offset \[([^\]]+)\]$`)
var positionPattern = regexp.MustCompile(`X\[([^\]]+)\] Y\[([^\]]+)\] Z\[([^\]]+)\]`)

func parseSetter(r *ToolInspection, text string) error {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if m := measurementPattern.FindStringSubmatch(line); m != nil {
			v, err := numberList(m[1] + "," + m[2])
			if err != nil {
				return err
			}
			if r.CurrentMeasurement != nil {
				return errors.New("duplicate tool measurement")
			}
			r.CurrentMeasurement = &v[0]
			r.ReferenceMeasurement = &v[1]
		}
		if strings.Contains(line, "position") {
			if m := positionPattern.FindStringSubmatch(line); m != nil {
				v, err := numberList(strings.Join(m[1:], ","))
				if err != nil {
					return err
				}
				if strings.HasPrefix(line, "one-off") {
					r.SetterOffsets = v
				} else {
					r.SetterPosition = v
				}
			}
		}
	}
	if r.CurrentMeasurement == nil {
		return errors.New("M493.4 did not report tool measurements")
	}
	return nil
}

type ToolCheckSpec struct {
	ExpectedTool *int     `json:"expected_tool,omitempty"`
	ExpectedTLO  *float64 `json:"expected_tlo_mm,omitempty"`
	Tolerance    float64  `json:"tolerance_mm,omitempty"`
	ProbeType    string   `json:"probe_type,omitempty"`
}
type ToolCheck struct {
	Inspection ToolInspection `json:"inspection"`
	Passed     bool           `json:"passed"`
	Problems   []string       `json:"problems"`
}

func (c *Controller) CheckTools(ctx context.Context, q ToolCheckSpec) (ToolCheck, error) {
	if !finite(q.Tolerance) || q.Tolerance < 0 || q.Tolerance > 1 || (q.ExpectedTLO != nil && !finite(*q.ExpectedTLO)) {
		return ToolCheck{}, errors.New("invalid TLO expectation or tolerance (0–1 mm)")
	}
	if q.ExpectedTool != nil && (*q.ExpectedTool < 0 || *q.ExpectedTool > 999999) {
		return ToolCheck{}, errors.New("expected tool must be 0–999999")
	}
	if q.ProbeType != "" && q.ProbeType != "wired-touchplate" && q.ProbeType != "wireless-probe" {
		return ToolCheck{}, errors.New("probe type must be wired-touchplate or wireless-probe")
	}
	if q.Tolerance == 0 {
		q.Tolerance = 0.002
	}
	if err := c.acquire(); err != nil {
		return ToolCheck{}, err
	}
	defer c.release()
	t, err := c.inspectTools(ctx)
	r := ToolCheck{Inspection: t, Problems: []string{}}
	if err != nil {
		return r, err
	}
	if q.ExpectedTool == nil {
		r.Problems = append(r.Problems, "Expected tool was not supplied.")
	} else if t.ActiveTool == nil || *t.ActiveTool != *q.ExpectedTool {
		r.Problems = append(r.Problems, "Active tool differs from expected tool.")
	}
	if t.TLOConsistent == nil || !*t.TLOConsistent {
		r.Problems = append(r.Problems, "Status and coordinate TLO reports disagree or are incomplete.")
	}
	if q.ExpectedTLO != nil && (t.StatusTLO == nil || math.Abs(*q.ExpectedTLO-*t.StatusTLO) > q.Tolerance) {
		r.Problems = append(r.Problems, "TLO differs from expected value.")
	}
	if q.ProbeType != "" {
		if q.ProbeType == "wireless-probe" && (q.ExpectedTool == nil || (*q.ExpectedTool != 9999 && *q.ExpectedTool < 999990)) {
			r.Problems = append(r.Problems, "Wireless probe requires tool 9999 or 999990–999999; no tool selection was sent.")
		}
		if t.Diagnostic.ProbeTriggered == nil || *t.Diagnostic.ProbeTriggered {
			r.Problems = append(r.Problems, "Probe input is triggered or unknown.")
		}
		if t.Diagnostic.CalibrationTriggered == nil || *t.Diagnostic.CalibrationTriggered {
			r.Problems = append(r.Problems, "Tool-setter input is triggered or unknown.")
		}
		if check, err := c.verifiedInput("probe", t.Identity); err != nil {
			r.Problems = append(r.Problems, "Manual probe release/contact/release check has not been verified for this profile.")
		} else if t.Status.Report == nil || !slices.Equal(check.Tool, t.Status.Report.Tool) {
			r.Problems = append(r.Problems, "Tool or TLO changed since the manual probe check; repeat the input check.")
		}
		if t.Status.Report == nil || t.Status.Report.State != "Idle" || len(t.Status.Report.Spindle) == 0 || t.Status.Report.Spindle[0] != 0 || t.Diagnostic.SpindleOn == nil || *t.Diagnostic.SpindleOn || t.Diagnostic.LaserOn == nil || *t.Diagnostic.LaserOn {
			r.Problems = append(r.Problems, "Machine must be Idle with spindle and laser off.")
		}
	}
	r.Passed = len(r.Problems) == 0
	return r, nil
}

func (c *Controller) setActiveWCS(wcs string) {
	if !isWCS(wcs) {
		return
	}
	c.mu.Lock()
	c.lastWCS = wcs
	c.mu.Unlock()
}

// ActiveWCS returns the most recently observed modal work coordinate system
// (G54–G59) without querying the machine. Empty string if not yet observed.
func (c *Controller) ActiveWCS() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastWCS
}
