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
		s.Limits[k] = gcode.Limit{Minimum: l.Minimum, Maximum: l.Maximum, MaxFeed: l.MaxFeed}
	}
	status := r.Tools.Status
	if status.Report == nil || status.Stale || status.Report.State != "Idle" {
		r.Problems = append(r.Problems, "machine is not freshly Idle")
	}
	// Status positions follow the status C units flag. Never interpret an
	// unrecognized report as millimeters or borrow a stale coordinate.
	if status.Report != nil && len(status.Report.Machine) >= 3 {
		fields := strings.Split(status.Report.Fields["C"], ",")
		if len(fields) >= 3 && fields[2] == "0" {
			s.MachinePosition = append([]float64(nil), status.Report.Machine[:3]...)
		} else {
			r.Problems = append(r.Problems, "status coordinate units are unconfirmed")
		}
	}
	if r.Tools.TLOConsistent == nil || !*r.Tools.TLOConsistent {
		s.TLO = nil
		r.Problems = append(r.Problems, "TLO reports do not agree")
	}
	if r.Tools.Diagnostic.ProbeTriggered == nil || *r.Tools.Diagnostic.ProbeTriggered {
		r.Problems = append(r.Problems, "probe input is triggered or unknown")
	}
	if r.Tools.Diagnostic.CalibrationTriggered == nil || *r.Tools.Diagnostic.CalibrationTriggered {
		r.Problems = append(r.Problems, "tool-setter input is triggered or unknown")
	}
	if r.Tools.Diagnostic.SpindleOn == nil || *r.Tools.Diagnostic.SpindleOn || r.Tools.Diagnostic.LaserOn == nil || *r.Tools.Diagnostic.LaserOn {
		r.Problems = append(r.Problems, "spindle or laser enable is on or unknown")
	}
	if status.Report == nil || len(status.Report.Spindle) == 0 || status.Report.Spindle[0] != 0 {
		r.Problems = append(r.Problems, "zero spindle RPM is unconfirmed")
	}
	if r.Tools.Diagnostic.EmergencyStop == nil || *r.Tools.Diagnostic.EmergencyStop {
		r.Problems = append(r.Problems, "emergency-stop input is active or unknown")
	}
	if check, err := c.verifiedInput("cover", r.Tools.Identity); err != nil {
		r.Problems = append(r.Problems, "cover input has not been verified")
	} else if r.Tools.Diagnostic.CoverInput == nil || *r.Tools.Diagnostic.CoverInput != check.Samples[0].Value {
		r.Problems = append(r.Problems, "cover is open or its input is unknown")
	}
	homed, err := c.homing(ctx)
	if err != nil {
		return r, err
	}
	if !homed["X"] || !homed["Y"] || !homed["Z"] {
		s.MachinePosition = nil
		r.Problems = append(r.Problems, "XYZ homing is unconfirmed; starting machine position is not used")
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
	return r, err
}
