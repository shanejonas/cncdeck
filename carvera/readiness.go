package carvera

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"cncdeck/protocol"
)

type Readiness struct {
	Status          Status                     `json:"status"`
	Identity        map[string]string          `json:"identity"`
	IdentityChanged bool                       `json:"identity_changed"`
	Profile         string                     `json:"profile"`
	Diagnostic      *protocol.DiagnosticReport `json:"diagnostic"`
	HomedAxes       map[string]bool            `json:"homed_axes"`
	Homed           *bool                      `json:"homed"`
	LidClosed       *bool                      `json:"lid_closed"`
	SpindleRPM      *float64                   `json:"spindle_rpm"`
	Armed           bool                       `json:"armed"`
	MotionAllowed   bool                       `json:"motion_allowed"`
	Blockers        []string                   `json:"blockers"`
	Notes           []string                   `json:"notes"`
	Diagnostics     []DiagnosticItem           `json:"diagnostics,omitempty"`
}

func communityProfile(version string) bool {
	return version == "2.2.0c" || version == "SIMULATOR-2.2.0c"
}

func (c *Controller) homing(ctx context.Context) (map[string]bool, error) {
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	var axes map[string]bool
	err := c.session.transaction(ctx, func(t *transaction) error {
		if err := c.dispatch(ctx, t, queryHoming, ""); err != nil {
			return err
		}
		_, err := readText(t, func(line string) bool {
			if parsed, e := protocol.ParseHoming(line); e == nil {
				axes = parsed
			}
			return line == "ok" || strings.HasPrefix(line, "ok ")
		})
		if err == nil && axes == nil {
			return errors.New("G28.6 did not report homing state")
		}
		return err
	})
	return axes, err
}

func (c *Controller) Readiness(ctx context.Context) (Readiness, error) {
	if err := c.acquire(); err != nil {
		return Readiness{}, err
	}
	defer c.release()
	return c.readiness(ctx)
}

func (c *Controller) readiness(ctx context.Context) (Readiness, error) {
	r := Readiness{Status: c.Status(), Blockers: []string{}, Notes: []string{}, Diagnostics: []DiagnosticItem{}}
	g := r.Status.Generation
	id, err := c.Identity(ctx)
	r.Identity = id
	if err != nil {
		return r, err
	}
	c.mu.Lock()
	r.IdentityChanged = c.identityChanged
	c.mu.Unlock()
	if r.IdentityChanged {
		msg := "machine identity or firmware changed; restart and inspect again"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerIdentityChanged(msg))
	}
	if communityProfile(id["version"]) && strings.HasPrefix(id["model"], "CA1,") {
		r.Profile = "community-2.2.0c"
		r.HomedAxes, err = c.homing(ctx)
		if err != nil {
			msg := "homing query: " + err.Error()
			r.Notes = append(r.Notes, msg)
			r.Diagnostics = append(r.Diagnostics, NewWarning(DiagNotHomed, msg, ""))
		} else {
			all := true
			known := true
			for _, axis := range []string{"X", "Y", "Z"} {
				v, ok := r.HomedAxes[axis]
				known = known && ok
				all = all && v
			}
			if known {
				r.Homed = &all
			}
		}
		raw, e := c.Diagnostic(ctx)
		if e == nil {
			var d protocol.DiagnosticReport
			d, e = protocol.ParseDiagnostic(raw)
			if e == nil {
				r.Diagnostic = &d
			}
		}
		if e != nil {
			msg := "diagnostic query: " + e.Error()
			r.Notes = append(r.Notes, msg)
			r.Diagnostics = append(r.Diagnostics, NewWarning(DiagUnsupportedFirmware, msg, "Verify controller diagnostics response and connection."))
		}
	} else {
		msg := "typed inspection has not been verified for this model and firmware"
		r.Notes = append(r.Notes, msg)
		r.Diagnostics = append(r.Diagnostics, NewWarning(DiagUnsupportedFirmware, msg, ""))
	}
	r.Status, err = c.Refresh(ctx)
	if err != nil {
		return r, err
	}
	if r.Status.Generation != g {
		return r, ErrDisconnected
	}
	if r.Status.Report != nil && len(r.Status.Report.Spindle) > 0 {
		v := r.Status.Report.Spindle[0]
		r.SpindleRPM = &v
	}
	// Pin polarity is configurable. A cover input is not proof of a closed lid.
	if c.cfg.Capability == Simulation && r.Diagnostic != nil {
		r.LidClosed = r.Diagnostic.CoverInput
	}
	if r.Diagnostic != nil && r.Diagnostic.CoverInput != nil {
		if check, e := c.verifiedInput("cover", id); e == nil {
			closed := *r.Diagnostic.CoverInput == check.Samples[0].Value
			r.LidClosed = &closed
			r.Notes = append(r.Notes, "Cover polarity uses the saved operator input check; configuration changes require a new profile and check.")
		}
	}
	if r.LidClosed == nil {
		r.Notes = append(r.Notes, "cover input polarity is unverified; lid position is unknown")
	}
	if r.Profile == "" {
		msg := "unsupported firmware or model"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerUnsupportedFirmware(msg))
	}
	if !r.Status.Connected || r.Status.Stale {
		msg := "fresh connection status required"
		r.Blockers = append(r.Blockers, msg)
		if !r.Status.Connected {
			r.Diagnostics = append(r.Diagnostics, BlockerDisconnected(msg))
		} else {
			r.Diagnostics = append(r.Diagnostics, BlockerStaleStatus(msg))
		}
	}
	if r.Status.Report == nil || r.Status.Report.State != "Idle" {
		msg := "machine must be Idle"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerNotIdle(msg))
	}
	if r.Homed == nil || !*r.Homed {
		msg := "XYZ homing is unconfirmed"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerNotHomed(msg))
	}
	if r.SpindleRPM == nil || *r.SpindleRPM != 0 {
		msg := "zero spindle speed is unconfirmed"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerSpindleActive(msg))
	}
	if r.Diagnostic == nil || r.Diagnostic.SpindleOn == nil || *r.Diagnostic.SpindleOn || r.Diagnostic.LaserOn == nil || *r.Diagnostic.LaserOn {
		msg := "spindle and laser must be confirmed off"
		r.Blockers = append(r.Blockers, msg)
		if r.Diagnostic != nil && r.Diagnostic.LaserOn != nil && *r.Diagnostic.LaserOn {
			r.Diagnostics = append(r.Diagnostics, BlockerLaserActive("laser output is active"))
		}
		if r.Diagnostic == nil || r.Diagnostic.SpindleOn == nil || *r.Diagnostic.SpindleOn || r.Diagnostic.LaserOn == nil {
			r.Diagnostics = append(r.Diagnostics, BlockerSpindleActive(msg))
		}
	}
	if r.Diagnostic == nil || r.Diagnostic.EmergencyStop == nil || *r.Diagnostic.EmergencyStop {
		msg := "emergency-stop input must be clear"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerEstopActive(msg))
	}
	if r.Diagnostic != nil && r.Diagnostic.ProbeTriggered != nil && *r.Diagnostic.ProbeTriggered {
		r.Diagnostics = append(r.Diagnostics, NewWarning(DiagProbeTriggered, "probe input is triggered", ""))
	}
	if r.Diagnostic != nil && r.Diagnostic.CalibrationTriggered != nil && *r.Diagnostic.CalibrationTriggered {
		r.Diagnostics = append(r.Diagnostics, NewWarning(DiagSetterTriggered, "tool-setter input is triggered", ""))
	}
	if r.LidClosed == nil || !*r.LidClosed {
		msg := "closed lid is unconfirmed"
		r.Blockers = append(r.Blockers, msg)
		if r.LidClosed == nil {
			r.Diagnostics = append(r.Diagnostics, BlockerLidUnverified(msg))
		} else {
			r.Diagnostics = append(r.Diagnostics, BlockerLidOpen(msg))
		}
	}
	c.mu.Lock()
	r.Armed = c.armedGeneration == g && c.armedEpoch == c.haltEpoch.Load() && time.Now().Before(c.armedUntil)
	c.mu.Unlock()
	if c.cfg.Capability == Simulation && !r.Armed {
		msg := "motion session is not armed"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerNotArmed(msg))
	}
	switch c.cfg.Capability {
	case Simulation, Machining:
	case JawIndication:
		msg := "only the reviewed fixed-jaw sweep is available in Workspace → Indicate"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerCapabilityRestricted(msg))
	default:
		msg := "physical motion is disabled in this executable"
		r.Blockers = append(r.Blockers, msg)
		r.Diagnostics = append(r.Diagnostics, BlockerCapabilityRestricted(msg))
	}
	r.MotionAllowed = len(r.Blockers) == 0
	return r, nil
}

// ArmMotion exists only for the embedded simulator. It is never persisted.
func (c *Controller) ArmMotion(ctx context.Context) (Readiness, error) {
	if c.cfg.Capability != Simulation {
		return Readiness{}, ErrForbidden
	}
	if err := c.acquire(); err != nil {
		return Readiness{}, err
	}
	defer c.release()
	r, err := c.readiness(ctx)
	if err != nil {
		return r, err
	}
	for _, reason := range r.Blockers {
		if reason != "motion session is not armed" && reason != "XYZ homing is unconfirmed" {
			return r, fmt.Errorf("cannot arm: %s", reason)
		}
	}
	c.mu.Lock()
	c.armedGeneration = r.Status.Generation
	c.armedEpoch = c.haltEpoch.Load()
	c.armedUntil = time.Now().Add(10 * time.Minute)
	c.mu.Unlock()
	return c.readiness(ctx)
}
