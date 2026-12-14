package carvera

import (
	"context"
	"errors"
	"slices"
	"strings"

	"cncdeck/gcode"
)

type Preflight struct {
	Program  gcode.Report   `json:"program"`
	Tools    ToolInspection `json:"tools"`
	Profile  MachineProfile `json:"profile"`
	Problems []string       `json:"setup_problems"`
}

func axisLimitsForInspection(l AxisLimits) gcode.Limit {
	lim := gcode.Limit{
		Minimum: l.Minimum,
		Maximum: l.Maximum,
		MaxFeed: l.MaxFeed,
	}
	if lim.Maximum == nil && lim.Minimum != nil && *lim.Minimum < 0 {
		upper := 0.0
		lim.Maximum = &upper
	}
	return lim
}

func programStartsSpindle(report gcode.Report) bool {
	for _, action := range report.Actions {
		if action.Code == "M3" || action.Code == "M4" {
			return true
		}
	}
	return false
}

func (c *Controller) Preflight(ctx context.Context, data []byte) (Preflight, error) {
	if len(data) == 0 || len(data) > gcode.MaxBytes {
		return Preflight{}, errors.New("invalid program size")
	}
	if err := c.acquire(); err != nil {
		return Preflight{}, err
	}
	defer c.release()
	r := Preflight{Problems: []string{}}
	var err error
	r.Tools, err = c.inspectTools(ctx)
	if err != nil {
		return r, err
	}
	r.Profile, err = c.profileFor(r.Tools.Identity)
	if err != nil {
		return r, err
	}
	s := gcode.Setup{Units: r.Tools.Units, CoordinateSystem: r.Tools.CoordinateSystem, WorkOffsets: r.Tools.Offsets, G92: r.Tools.Offsets["G92"], TLO: r.Tools.CoordinateTLO, Rotations: r.Tools.Rotations, Limits: map[string]gcode.Limit{}}
	for _, m := range r.Tools.Modal {
		switch m {
		case "G90", "G91":
			s.DistanceMode = m
		case "G17", "G18", "G19":
			s.Plane = m
		}
	}
	for k, l := range r.Profile.Axes {
		s.Limits[k] = axisLimitsForInspection(l)
	}
	status := r.Tools.Status
	if status.Report == nil || status.Stale || status.Report.State != "Idle" {
		r.Problems = append(r.Problems, "Machine is not freshly Idle.")
	}
	// Status positions follow the status C units flag. Never interpret an
	// unrecognized report as millimeters or borrow a stale coordinate.
	if status.Report != nil && len(status.Report.Machine) >= 3 {
		fields := strings.Split(status.Report.Fields["C"], ",")
		if len(fields) >= 3 && fields[2] == "0" {
			s.MachinePosition = append([]float64(nil), status.Report.Machine[:3]...)
		} else {
			r.Problems = append(r.Problems, "Status coordinate units are unconfirmed.")
		}
	}
	if r.Tools.TLOConsistent == nil || !*r.Tools.TLOConsistent {
		s.TLO = nil
		r.Problems = append(r.Problems, "TLO reports do not agree.")
	}
	if r.Tools.Diagnostic.ProbeTriggered == nil || *r.Tools.Diagnostic.ProbeTriggered {
		r.Problems = append(r.Problems, "Probe input is triggered or unknown.")
	}
	if r.Tools.Diagnostic.CalibrationTriggered == nil || *r.Tools.Diagnostic.CalibrationTriggered {
		r.Problems = append(r.Problems, "Tool-setter input is triggered or unknown.")
	}
	if r.Tools.Diagnostic.SpindleOn == nil || *r.Tools.Diagnostic.SpindleOn || r.Tools.Diagnostic.LaserOn == nil || *r.Tools.Diagnostic.LaserOn {
		r.Problems = append(r.Problems, "Spindle or laser enable is on or unknown.")
	}
	if status.Report == nil || len(status.Report.Spindle) == 0 || status.Report.Spindle[0] != 0 {
		r.Problems = append(r.Problems, "Zero spindle RPM is unconfirmed.")
	}
	if r.Tools.Diagnostic.EmergencyStop == nil || *r.Tools.Diagnostic.EmergencyStop {
		r.Problems = append(r.Problems, "Emergency-stop input is active or unknown.")
	}
	homed, err := c.homing(ctx)
	if err != nil {
		return r, err
	}
	if !homed["X"] || !homed["Y"] || !homed["Z"] {
		s.MachinePosition = nil
		r.Problems = append(r.Problems, "XYZ homing is unconfirmed; starting machine position is not used.")
	}
	end, err := c.Refresh(ctx)
	if err != nil {
		return r, err
	}
	if end.Generation != status.Generation {
		return r, ErrDisconnected
	}
	if end.Report == nil || status.Report == nil || end.Report.State != status.Report.State || !slices.Equal(end.Report.Machine, status.Report.Machine) || !slices.Equal(end.Report.Tool, status.Report.Tool) {
		return r, errors.New("machine state, position, tool or TLO changed during preflight")
	}
	r.Program, err = gcode.Inspect(data, s)
	if err != nil {
		return r, err
	}
	if programStartsSpindle(r.Program) {
		if check, err := c.verifiedInput("cover", r.Tools.Identity); err != nil {
			r.Problems = append(r.Problems, "Cover input polarity has not been verified for spindle cutting.")
		} else if r.Tools.Diagnostic.CoverInput == nil || *r.Tools.Diagnostic.CoverInput != check.Samples[0].Value {
			r.Problems = append(r.Problems, "Enclosure lid is open or its input is unknown.")
		}
	}
	return r, nil
}
