package carvera

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"cncdeck/gcode"
	"cncdeck/protocol"
)

var overrideSyntax = regexp.MustCompile(`^(?:M220 S(?:[1-9][0-9]|1[0-9]{2}|200)|M223 S(?:[5-9][0-9]|1[0-4][0-9]|150))$`)

// OverrideResult reports the requested and observed feed or spindle override percentage.
type OverrideResult struct {
	Kind      string `json:"kind"` // "feed" or "spindle"
	Requested int    `json:"requested_percent"`
	Observed  int    `json:"observed_percent"`
	Command   string `json:"command"`
}

// MDIRequest specifies a single-line manual data input command.
type MDIRequest struct {
	Command      string `json:"command"`
	Confirmed    bool   `json:"confirmed"`
	AllowSpindle bool   `json:"allow_spindle,omitempty"`
}

// MDIResult records the inspected command, motion flag, and firmware reply.
type MDIResult struct {
	Command      string       `json:"command"`
	AllowSpindle bool         `json:"allow_spindle,omitempty"`
	HasMotion    bool         `json:"has_motion"`
	Response     string       `json:"response,omitempty"`
	Inspection   gcode.Report `json:"inspection"`
}

// SetFeedOverride adjusts the live feed rate override (10–200%) via M220 and
// verifies the reported percentage in status F[2]. Allowed during Idle, Run,
// Hold, or Pause.
func (c *Controller) SetFeedOverride(ctx context.Context, percent int) (OverrideResult, error) {
	if err := c.authorize(setOverride); err != nil {
		return OverrideResult{}, err
	}
	if percent < 10 || percent > 200 {
		return OverrideResult{}, errors.New("feed override must be 10–200%")
	}
	return c.applyOverride(ctx, "feed", fmt.Sprintf("M220 S%d", percent), percent)
}

// SetSpindleOverride adjusts the live spindle speed override (50–150%) via M223
// and verifies the reported percentage in status S[2]. Allowed during Idle,
// Run, Hold, or Pause.
func (c *Controller) SetSpindleOverride(ctx context.Context, percent int) (OverrideResult, error) {
	if err := c.authorize(setOverride); err != nil {
		return OverrideResult{}, err
	}
	if percent < 50 || percent > 150 {
		return OverrideResult{}, errors.New("spindle override must be 50–150%")
	}
	return c.applyOverride(ctx, "spindle", fmt.Sprintf("M223 S%d", percent), percent)
}

func (c *Controller) applyOverride(ctx context.Context, kind, cmd string, percent int) (OverrideResult, error) {
	res := OverrideResult{Kind: kind, Requested: percent, Command: cmd}
	txCtx, cancel := c.timeout(ctx)
	defer cancel()

	epoch := c.haltEpoch.Load()
	err := c.session.transaction(txCtx, func(t *transaction) error {
		c.trackHalt(t)
		if t.haltEpoch != epoch {
			return ErrHalted
		}
		before, err := c.queryStatusInTx(t)
		if err != nil {
			return err
		}
		switch before.State {
		case "Idle", "Run", "Hold", "Pause":
		default:
			return fmt.Errorf("override requires Idle, Run, Hold, or Pause state (got %s)", before.State)
		}
		if err := c.ack(t, setOverride, cmd); err != nil {
			return err
		}
		after, err := c.queryStatusInTx(t)
		if err != nil {
			return err
		}
		var observed float64
		if kind == "feed" {
			if len(after.Feed) < 3 {
				return errors.New("status report does not include feed override")
			}
			observed = after.Feed[2]
		} else {
			if len(after.Spindle) < 3 {
				return errors.New("status report does not include spindle override")
			}
			observed = after.Spindle[2]
		}
		if math.Abs(observed-float64(percent)) > 1.0 {
			return fmt.Errorf("%s override verification mismatch: requested %d%%, observed %.0f%%", kind, percent, observed)
		}
		res.Observed = int(math.Round(observed))
		return nil
	})
	return res, err
}

func (c *Controller) queryStatusInTx(t *transaction) (protocol.Report, error) {
	if err := c.dispatch(t.ctx, t, queryStatus, ""); err != nil {
		return protocol.Report{}, err
	}
	for {
		f, err := t.next()
		if err != nil {
			return protocol.Report{}, err
		}
		if f.Type == protocol.Status {
			return protocol.ParseReport(string(f.Data))
		}
	}
}

func isAlarmRecoveryMDI(cmd string) bool {
	u := strings.ToUpper(strings.TrimSpace(cmd))
	return u == "$X" || u == "M999"
}

func validateMDICommand(cmd string) error {
	if err := singleCommand(cmd); err != nil {
		return err
	}
	if isAlarmRecoveryMDI(cmd) {
		return nil
	}
	report, err := gcode.Inspect([]byte(cmd), gcode.Setup{
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
	})
	if err != nil {
		return err
	}
	if report.Lines != 1 {
		return errors.New("MDI permits only a single G-code line")
	}
	for _, issue := range report.Issues {
		switch issue.Code {
		case "syntax", "unsupported", "tool_change", "tlo_change", "arc", "line_length", "after_end":
			return fmt.Errorf("MDI rejected (%s): %s", issue.Code, issue.Message)
		}
	}
	return nil
}

// RunMDI validates and executes a single controlled G-code line in Machining or
// Simulation mode, persisting an audit record with Kind "mdi".
func (c *Controller) RunMDI(ctx context.Context, req MDIRequest) (Record, error) {
	if err := c.authorize(mdiCommand); err != nil {
		return Record{}, err
	}
	if !req.Confirmed {
		return Record{}, errors.New("confirm the MDI command before execution")
	}
	if strings.ContainsAny(req.Command, "\r\n") {
		return Record{}, errors.New("MDI permits only a single G-code line")
	}
	cmd := strings.TrimSpace(req.Command)
	if err := validateMDICommand(cmd); err != nil {
		return Record{}, err
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()

	if isAlarmRecoveryMDI(cmd) {
		return c.runAlarmRecoveryMDI(ctx, strings.ToUpper(cmd))
	}

	t, err := c.inspectTools(ctx)
	if err != nil {
		if snap := c.session.snapshot(); snap.Report != nil && snap.Report.State == "Alarm" {
			return Record{}, errors.New("machine is in Alarm state — send M999 or $X to clear the alarm before running G-code MDI")
		}
		return Record{}, err
	}
	r := t.Status.Report
	if r == nil || !t.Status.Connected || t.Status.Stale || len(r.Machine) < 3 {
		return Record{}, errors.New("MDI requires fresh Idle status with machine XYZ coordinates")
	}
	if t.Diagnostic.EmergencyStop == nil || *t.Diagnostic.EmergencyStop {
		return Record{}, errors.New("release E-stop before running MDI")
	}

	distMode := "G90"
	if slices.Contains(t.Modal, "G91") {
		distMode = "G91"
	}
	plane := "G17"
	for _, word := range t.Modal {
		if word == "G17" || word == "G18" || word == "G19" {
			plane = word
		}
	}
	setup := gcode.Setup{
		Units:            t.Units,
		DistanceMode:     distMode,
		Plane:            plane,
		CoordinateSystem: t.CoordinateSystem,
		WorkOffsets:      t.Offsets,
		G92:              t.Offsets["G92"],
		TLO:              t.CoordinateTLO,
		Rotations:        t.Rotations,
		MachinePosition:  slices.Clone(r.Machine[:3]),
		Limits:           map[string]gcode.Limit{},
	}
	if profile, err := c.profileFor(t.Identity); err == nil {
		for _, axis := range []string{"X", "Y", "Z"} {
			lim := profile.Axes[axis]
			if lim.Minimum == nil && lim.Maximum == nil && lim.MaxFeed == nil {
				continue
			}
			setup.Limits[axis] = axisLimitsForInspection(lim)
		}
	}

	report, err := gcode.Inspect([]byte(cmd), setup)
	if err != nil {
		return Record{}, err
	}
	for _, issue := range report.Issues {
		switch issue.Code {
		case "syntax", "unsupported", "travel_limit", "tool_change", "tlo_change", "arc", "unknown_modal_state", "line_length", "after_end":
			return Record{}, fmt.Errorf("MDI rejected (%s): %s", issue.Code, issue.Message)
		}
	}

	startsSpindle := false
	stopsSpindle := false
	for _, action := range report.Actions {
		switch action.Code {
		case "M3", "M4":
			startsSpindle = true
		case "M5":
			stopsSpindle = true
		}
	}
	hasMotion := report.MotionBlocks > 0
	// Firmware 2.2.0c reports State "Run" with feed 0 while the spindle is spinning;
	// allow non-motion spindle stop/speed changes (M5, M3/M4) when axes are stationary.
	spindleOnlyMDI := !hasMotion && (startsSpindle || stopsSpindle)
	axesStationary := len(r.Feed) == 0 || r.Feed[0] == 0
	if r.State != "Idle" && !(spindleOnlyMDI && r.State == "Run" && axesStationary) {
		return Record{}, errors.New("MDI requires fresh Idle status with machine XYZ coordinates")
	}
	if startsSpindle && !req.AllowSpindle {
		return Record{}, errors.New("spindle start (M3/M4) requires allow_spindle confirmation")
	}
	if startsSpindle {
		if t.Diagnostic.CoverInput == nil {
			return Record{}, errors.New("Cover input is unavailable; verify enclosure lid before starting the spindle.")
		}
		if check, err := c.verifiedInput("cover", t.Identity); err == nil {
			if *t.Diagnostic.CoverInput != check.Samples[0].Value {
				return Record{}, errors.New("Close the enclosure lid before starting the spindle.")
			}
		} else if c.cfg.Capability == Simulation {
			if !*t.Diagnostic.CoverInput {
				return Record{}, errors.New("Close the enclosure lid before starting the spindle.")
			}
		} else {
			return Record{}, errors.New("Verify cover input polarity in System → Physical input commissioning before starting the spindle.")
		}
	}
	if report.SpindleRPM != nil && report.SpindleRPM.Max > 24000 {
		return Record{}, errors.New("spindle speed exceeds 24,000 RPM")
	}

	if hasMotion || startsSpindle {
		if t.Diagnostic.ProbeTriggered == nil || *t.Diagnostic.ProbeTriggered ||
			t.Diagnostic.CalibrationTriggered == nil || *t.Diagnostic.CalibrationTriggered {
			return Record{}, errors.New("release the probe and tool setter before motion or spindle commands")
		}
	}
	if hasMotion {
		homed, err := c.homing(ctx)
		if err != nil {
			return Record{}, err
		}
		if !homed["X"] || !homed["Y"] || !homed["Z"] {
			return Record{}, errors.New("home XYZ before MDI motion")
		}
	}

	res := MDIResult{
		Command:      cmd,
		AllowSpindle: req.AllowSpindle,
		HasMotion:    hasMotion,
		Inspection:   report,
	}
	rec, err := c.beginMachiningRecord(newID(), "mdi", cmd, res)
	if err != nil {
		return Record{}, err
	}

	limit := c.cfg.Timeout
	if hasMotion {
		limit = 2 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	generation := t.Status.Generation
	epoch := c.haltEpoch.Load()
	err = c.session.transaction(runCtx, func(tx *transaction) error {
		c.trackHalt(tx)
		if tx.generation != generation || tx.haltEpoch != epoch {
			return ErrDisconnected
		}
		before, err := c.queryStatusInTx(tx)
		if err != nil {
			return err
		}
		beforeStationary := len(before.Feed) == 0 || before.Feed[0] == 0
		if before.State != "Idle" && !(spindleOnlyMDI && before.State == "Run" && beforeStationary) {
			return ErrBusy
		}
		tx.pollWhileWaiting = func() error { return c.dispatch(tx.ctx, tx, queryStatus, "") }
		if err := c.dispatch(tx.ctx, tx, mdiCommand, cmd); err != nil {
			return err
		}
		reply, err := readText(tx, func(line string) bool { return line == "ok" || strings.HasPrefix(line, "ok ") })
		if err != nil {
			return err
		}
		res.Response = strings.TrimSpace(reply)
		if hasMotion {
			if err := c.ack(tx, jawWait, ""); err != nil {
				return err
			}
		}
		_, err = c.queryStatusInTx(tx)
		return err
	})
	if err == nil {
		if targetWCS := mdiTargetWCS(cmd); targetWCS != "" {
			c.setActiveWCS(targetWCS)
		}
	}

	return c.finishMachiningRecord(rec, err, res)
}

func mdiTargetWCS(cmd string) string {
	// Strip inline (...) and ; comments before scanning for G54..G59 modal words.
	var clean strings.Builder
	depth := 0
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if ch == ';' {
			break
		}
		if ch == '(' {
			depth++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 {
			clean.WriteByte(ch)
		}
	}
	upper := strings.ToUpper(clean.String())
	found := ""
	for i := 0; i < len(upper); i++ {
		if upper[i] != 'G' {
			continue
		}
		j := i + 1
		for j < len(upper) && upper[j] >= '0' && upper[j] <= '9' {
			j++
		}
		if j == i+1 || (j < len(upper) && upper[j] == '.') {
			continue
		}
		digits := strings.TrimLeft(upper[i+1:j], "0")
		if digits == "" {
			digits = "0"
		}
		word := "G" + digits
		if isWCS(word) {
			found = word
		}
		i = j - 1
	}
	return found
}

func (c *Controller) runAlarmRecoveryMDI(ctx context.Context, cmd string) (Record, error) {
	ready, err := c.readiness(ctx)
	if err != nil {
		return Record{}, err
	}
	r := ready.Status.Report
	if r == nil || !ready.Status.Connected || ready.Status.Stale {
		return Record{}, errors.New("wait for fresh machine status before sending alarm recovery MDI")
	}
	if r.State != "Alarm" {
		return Record{}, fmt.Errorf("%s is only permitted when the machine is in Alarm state (currently %s)", cmd, r.State)
	}
	if ready.Diagnostic == nil || ready.Diagnostic.EmergencyStop == nil || *ready.Diagnostic.EmergencyStop {
		return Record{}, errors.New("release E-stop before clearing alarm via MDI")
	}
	if ready.SpindleRPM == nil || *ready.SpindleRPM != 0 {
		return Record{}, errors.New("wait for the spindle to stop before clearing alarm via MDI")
	}

	res := MDIResult{
		Command: cmd,
	}
	rec, err := c.beginMachiningRecord(newID(), "mdi", cmd, res)
	if err != nil {
		return Record{}, err
	}

	runCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()

	generation := ready.Status.Generation
	epoch := c.haltEpoch.Load()
	err = c.session.transaction(runCtx, func(tx *transaction) error {
		c.trackHalt(tx)
		if tx.generation != generation || tx.haltEpoch != epoch {
			return ErrDisconnected
		}
		before, err := c.queryStatusInTx(tx)
		if err != nil {
			return err
		}
		if before.State != "Alarm" {
			return fmt.Errorf("machine left Alarm state before %s ran (now %s)", cmd, before.State)
		}
		tx.pollWhileWaiting = func() error { return c.dispatch(tx.ctx, tx, queryStatus, "") }
		if err := c.dispatch(tx.ctx, tx, mdiCommand, cmd); err != nil {
			return err
		}
		reply, err := readTextWithAlarm(tx, func(line string) bool { return line == "ok" || strings.HasPrefix(line, "ok ") }, true)
		if err != nil {
			return err
		}
		res.Response = strings.TrimSpace(reply)
		_, err = c.queryStatusInTx(tx)
		return err
	})

	return c.finishMachiningRecord(rec, err, res)
}
