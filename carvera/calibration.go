package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"cncdeck/workspace"
)

const (
	probeCalibrationSettingKey = "probe_calibration"
	probeCalibrationRecordKind = "probe-calibration"
	stockAngleSettingKey       = "stock_angle"
	stockAngleRecordKind       = "stock-angle"
)

// ErrProbeCalibrationNotFound is returned when no probe calibration has been stored.
var ErrProbeCalibrationNotFound = errors.New("probe calibration not found")

// ProbeCalibrationSpec configures a 3D probe calibration cycle against a
// precision ring bore or external gauge block.
type ProbeCalibrationSpec struct {
	ReferenceKind         string  `json:"reference_kind"` // "ring" or "block"
	KnownXMM              float64 `json:"known_x_mm"`
	KnownYMM              float64 `json:"known_y_mm"`
	NominalBallDiameterMM float64 `json:"nominal_ball_diameter_mm,omitempty"`
	ProbeDepthMM          float64 `json:"probe_depth_mm,omitempty"`
	SearchMM              float64 `json:"search_mm,omitempty"`
	ClearanceMM           float64 `json:"clearance_mm,omitempty"`
	FeedMMMin             float64 `json:"feed_mm_min,omitempty"`
}

// ProbeCalibration stores the measured effective probe ball diameter and X/Y
// directional pre-travel/runout offsets relative to nominal ball radius.
type ProbeCalibration struct {
	CalibratedBallDiameterMM float64   `json:"calibrated_ball_diameter_mm"`
	EffectiveBallXMM         float64   `json:"effective_ball_x_mm"`
	EffectiveBallYMM         float64   `json:"effective_ball_y_mm"`
	XRunoutOffsetMM          float64   `json:"x_runout_offset_mm"`
	YRunoutOffsetMM          float64   `json:"y_runout_offset_mm"`
	MeasuredSpanXMM          float64   `json:"measured_span_x_mm"`
	MeasuredSpanYMM          float64   `json:"measured_span_y_mm"`
	ReferenceKind            string    `json:"reference_kind"`
	CalibratedAt             time.Time `json:"calibrated_at"`
	Notes                    []string  `json:"notes,omitempty"`
}

// StockAngleSpec configures a 2-point stock edge skew measurement and optional
// WCS rotation command generation.
type StockAngleSpec struct {
	WCS           string  `json:"wcs"`
	Edge          string  `json:"edge"` // "front_y", "back_y", "left_x", "right_x"
	SpanMM        float64 `json:"span_mm"`
	SearchMM      float64 `json:"search_mm,omitempty"`
	FeedMMMin     float64 `json:"feed_mm_min,omitempty"`
	ApplyRotation bool    `json:"apply_rotation"`
	AutoStage     bool    `json:"auto_stage,omitempty"`
}

// StockAngleResult records the two edge contacts, the computed CCW rotation
// angle in degrees, and whether a WCS rotation command was applied.
type StockAngleResult struct {
	WCS             string     `json:"wcs"`
	Edge            string     `json:"edge"`
	Point1          [3]float64 `json:"point1_machine_mm"`
	Point2          [3]float64 `json:"point2_machine_mm"`
	AngleDegrees    float64    `json:"angle_degrees"`
	Applied         bool       `json:"applied"`
	RotationCommand string     `json:"rotation_command,omitempty"`
	Note            string     `json:"note,omitempty"`
	MeasuredAt      time.Time  `json:"measured_at"`
}

func normalizeProbeCalibrationSpec(spec ProbeCalibrationSpec) (ProbeCalibrationSpec, error) {
	if spec.ReferenceKind != "ring" && spec.ReferenceKind != "block" {
		return spec, errors.New("reference_kind must be ring or block")
	}
	if spec.ReferenceKind == "ring" && spec.KnownYMM == 0 {
		spec.KnownYMM = spec.KnownXMM
	}
	if !finite(spec.KnownXMM) || spec.KnownXMM < 5 || spec.KnownXMM > 150 {
		return spec, errors.New("known_x_mm must be 5–150 mm")
	}
	if !finite(spec.KnownYMM) || spec.KnownYMM < 5 || spec.KnownYMM > 150 {
		return spec, errors.New("known_y_mm must be 5–150 mm")
	}
	if spec.NominalBallDiameterMM == 0 {
		spec.NominalBallDiameterMM = 2.0
	}
	if spec.ProbeDepthMM == 0 {
		spec.ProbeDepthMM = 4.0
	}
	if spec.SearchMM == 0 {
		spec.SearchMM = 10.0
	}
	if spec.ClearanceMM == 0 {
		spec.ClearanceMM = 5.0
	}
	if spec.FeedMMMin == 0 {
		spec.FeedMMMin = 30.0
	}
	if !finite(spec.NominalBallDiameterMM) || spec.NominalBallDiameterMM < 0.5 || spec.NominalBallDiameterMM > 10 {
		return spec, errors.New("nominal_ball_diameter_mm must be 0.5–10 mm")
	}
	if !finite(spec.ProbeDepthMM) || spec.ProbeDepthMM < 1 || spec.ProbeDepthMM > 30 {
		return spec, errors.New("probe_depth_mm must be 1–30 mm")
	}
	if !finite(spec.SearchMM) || spec.SearchMM < 1 || spec.SearchMM > 50 {
		return spec, errors.New("search_mm must be 1–50 mm")
	}
	if !finite(spec.ClearanceMM) || spec.ClearanceMM < 1 || spec.ClearanceMM > 50 {
		return spec, errors.New("clearance_mm must be 1–50 mm")
	}
	if !finite(spec.FeedMMMin) || spec.FeedMMMin < 10 || spec.FeedMMMin > 300 {
		return spec, errors.New("feed_mm_min must be 10–300 mm/min")
	}
	if spec.ReferenceKind == "ring" {
		if spec.KnownXMM <= spec.NominalBallDiameterMM || spec.KnownYMM <= spec.NominalBallDiameterMM {
			return spec, errors.New("ring gauge dimensions must exceed nominal_ball_diameter_mm")
		}
		maxHalf := math.Max(spec.KnownXMM, spec.KnownYMM)/2 - spec.NominalBallDiameterMM/2
		if spec.SearchMM < maxHalf {
			return spec, errors.New("search_mm is too small to reach the ring wall from center")
		}
	} else if spec.SearchMM <= spec.ClearanceMM {
		return spec, errors.New("search_mm must exceed clearance_mm to reach outside gauge block faces")
	}
	return spec, nil
}

func validateProbeCalibration(cal ProbeCalibration) error {
	for _, v := range []float64{
		cal.CalibratedBallDiameterMM,
		cal.EffectiveBallXMM,
		cal.EffectiveBallYMM,
		cal.XRunoutOffsetMM,
		cal.YRunoutOffsetMM,
		cal.MeasuredSpanXMM,
		cal.MeasuredSpanYMM,
	} {
		if !finite(v) {
			return errors.New("probe calibration values must be finite")
		}
	}
	if cal.CalibratedBallDiameterMM < 0.1 || cal.CalibratedBallDiameterMM > 15 {
		return errors.New("calibrated_ball_diameter_mm must be 0.1–15 mm")
	}
	if cal.EffectiveBallXMM < 0.1 || cal.EffectiveBallXMM > 15 || cal.EffectiveBallYMM < 0.1 || cal.EffectiveBallYMM > 15 {
		return errors.New("effective_ball_x_mm and effective_ball_y_mm must be 0.1–15 mm")
	}
	if cal.ReferenceKind != "" && cal.ReferenceKind != "ring" && cal.ReferenceKind != "block" && cal.ReferenceKind != "manual" {
		return errors.New("reference_kind must be ring, block, or manual")
	}
	return nil
}

// GetProbeCalibration loads the saved 3D probe calibration from SQLite settings.
func (c *Controller) GetProbeCalibration() (ProbeCalibration, error) {
	c.mu.Lock()
	var cal ProbeCalibration
	err := c.store.setting(probeCalibrationSettingKey, &cal)
	c.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return ProbeCalibration{}, ErrProbeCalibrationNotFound
	}
	if err != nil {
		return ProbeCalibration{}, err
	}
	return cal, nil
}

// SaveProbeCalibration validates and persists a 3D probe calibration in SQLite
// settings and publishes a "probe_calibration" event.
func (c *Controller) SaveProbeCalibration(cal ProbeCalibration) error {
	if err := validateProbeCalibration(cal); err != nil {
		return err
	}
	if cal.CalibratedAt.IsZero() {
		cal.CalibratedAt = time.Now().UTC()
	}
	c.mu.Lock()
	err := c.store.setSetting(probeCalibrationSettingKey, cal)
	if err != nil {
		c.fatal = err
		c.mu.Unlock()
		c.Events.Publish("storage_error", err.Error())
		return err
	}
	c.mu.Unlock()
	c.Events.Publish("probe_calibration", cal)
	return nil
}

type probeReadySnapshot struct {
	generation uint64
	epoch      uint64
	activeTool int
	tlo        float64
	start      workspace.Vec3
	offsets    map[string][]float64
	rotations  map[string]float64
	profile    *MachineProfile
}

func (c *Controller) inspect3DProbeReady(ctx context.Context, purpose string) (probeReadySnapshot, error) {
	snap := probeReadySnapshot{epoch: c.haltEpoch.Load()}
	t, err := c.inspectTools(ctx)
	if err != nil {
		return snap, err
	}
	r := t.Status.Report
	if r == nil || !t.Status.Connected || t.Status.Stale || r.State != "Idle" || len(r.Machine) < 3 {
		return snap, fmt.Errorf("wait for fresh Idle status with machine XYZ coordinates before %s", purpose)
	}
	if len(r.Spindle) == 0 || r.Spindle[0] != 0 {
		return snap, fmt.Errorf("spindle must be stopped before %s", purpose)
	}
	if len(r.Feed) < 3 || r.Feed[2] != 100 {
		return snap, fmt.Errorf("set feed override to 100%% before %s", purpose)
	}
	if t.Units != "mm" || !slices.Contains(t.Modal, "G90") || !slices.Contains(t.Modal, "G94") {
		return snap, fmt.Errorf("%s requires millimeters (G21), absolute mode (G90), and feed-per-minute (G94)", purpose)
	}
	if err := jawModes(r); err != nil {
		return snap, err
	}
	if err := jawInputs(t.Diagnostic, false); err != nil {
		return snap, err
	}
	homed, err := c.homing(ctx)
	if err != nil {
		return snap, err
	}
	if !homed["X"] || !homed["Y"] || !homed["Z"] {
		return snap, fmt.Errorf("home XYZ before %s", purpose)
	}
	if t.ActiveTool == nil || t.TargetTool == nil || (*t.TargetTool != -1 && *t.TargetTool != *t.ActiveTool) {
		return snap, errors.New("active tool state is incomplete or a tool change is pending")
	}
	if *t.ActiveTool != 999990 {
		return snap, fmt.Errorf("%s requires active tool T999990 (3D probe)", purpose)
	}
	if t.TLOConsistent == nil || !*t.TLOConsistent || t.CoordinateTLO == nil {
		return snap, errors.New("tool length offset reports disagree or are unavailable")
	}

	snap.generation = t.Status.Generation
	snap.activeTool = *t.ActiveTool
	snap.tlo = *t.CoordinateTLO
	snap.start = workspace.Vec3(r.Machine[:3])
	snap.offsets = t.Offsets
	snap.rotations = t.Rotations
	if prof, err := c.profileFor(t.Identity); err == nil {
		snap.profile = &prof
	}
	return snap, nil
}

func checkTravelPoints(profile *MachineProfile, pts []ProbeWaypoint) error {
	if profile == nil {
		return nil
	}
	for _, wp := range pts {
		for axis, name := range []string{"X", "Y", "Z"} {
			lim := profile.Axes[name]
			if lim.Minimum != nil && wp.Position[axis] < *lim.Minimum {
				return fmt.Errorf("probe waypoint %q exceeds %s minimum travel limit (%.3f < %.3f mm)", wp.Label, name, wp.Position[axis], *lim.Minimum)
			}
			if lim.Maximum != nil {
				if wp.Position[axis] > *lim.Maximum {
					return fmt.Errorf("probe waypoint %q exceeds %s maximum travel limit (%.3f > %.3f mm)", wp.Label, name, wp.Position[axis], *lim.Maximum)
				}
			} else if lim.Minimum != nil && *lim.Minimum < 0 {
				const upper = 0.0
				if wp.Position[axis] > upper {
					return fmt.Errorf("probe waypoint %q exceeds %s maximum travel limit (%.3f > %.3f mm)", wp.Label, name, wp.Position[axis], upper)
				}
			}
		}
	}
	return nil
}

// CalibrateProbe runs a 4-point center and span calibration against a known
// ring bore or external gauge block, computes effective X/Y ball diameters and
// radial runout offsets, persists the calibration to SQLite, and returns it.
func (c *Controller) CalibrateProbe(ctx context.Context, spec ProbeCalibrationSpec, confirmed bool) (ProbeCalibration, error) {
	if err := c.authorize(generalProbe); err != nil {
		return ProbeCalibration{}, err
	}
	if !confirmed {
		return ProbeCalibration{}, errors.New("confirm the probe calibration cycle before running")
	}
	spec, err := normalizeProbeCalibrationSpec(spec)
	if err != nil {
		return ProbeCalibration{}, err
	}
	if err := c.acquire(); err != nil {
		return ProbeCalibration{}, err
	}
	defer c.release()

	c.mu.Lock()
	c.jawRunning = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.jawRunning = false; c.mu.Unlock() }()

	snap, err := c.inspect3DProbeReady(ctx, "probe calibration")
	if err != nil {
		return ProbeCalibration{}, err
	}

	// Check planned travel envelope against machine profile when available.
	var planned []ProbeWaypoint
	if spec.ReferenceKind == "ring" {
		s := snap.start
		planned = []ProbeWaypoint{
			{Label: "-X ring wall", Position: workspace.Vec3{s[0] - spec.SearchMM, s[1], s[2]}},
			{Label: "+X ring wall", Position: workspace.Vec3{s[0] + spec.SearchMM, s[1], s[2]}},
			{Label: "-Y ring wall", Position: workspace.Vec3{s[0], s[1] - spec.SearchMM, s[2]}},
			{Label: "+Y ring wall", Position: workspace.Vec3{s[0], s[1] + spec.SearchMM, s[2]}},
			{Label: "retract clearance", Position: workspace.Vec3{s[0], s[1], s[2] + spec.ClearanceMM}},
		}
	} else {
		s := snap.start
		r := spec.NominalBallDiameterMM / 2
		offX := spec.KnownXMM/2 + r + spec.ClearanceMM
		offY := spec.KnownYMM/2 + r + spec.ClearanceMM
		safeZ := s[2] + spec.ClearanceMM
		lowZ := s[2] - spec.SearchMM - spec.ProbeDepthMM
		planned = []ProbeWaypoint{
			{Label: "top Z", Position: workspace.Vec3{s[0], s[1], s[2] - spec.SearchMM}},
			{Label: "-X block approach", Position: workspace.Vec3{s[0] - offX, s[1], safeZ}},
			{Label: "+X block approach", Position: workspace.Vec3{s[0] + offX, s[1], safeZ}},
			{Label: "-Y block approach", Position: workspace.Vec3{s[0], s[1] - offY, safeZ}},
			{Label: "+Y block approach", Position: workspace.Vec3{s[0], s[1] + offY, safeZ}},
			{Label: "side probe depth", Position: workspace.Vec3{s[0], s[1], lowZ}},
		}
	}
	if err := checkTravelPoints(snap.profile, planned); err != nil {
		return ProbeCalibration{}, err
	}

	recID := newID()
	rec, err := c.beginMachiningRecord(recID, probeCalibrationRecordKind, "calibrate probe ("+spec.ReferenceKind+")", spec)
	if err != nil {
		return ProbeCalibration{}, err
	}

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	var spanX, spanY float64
	err = c.session.transaction(runCtx, func(t *transaction) error {
		c.trackHalt(t)
		t.pollWhileWaiting = func() error { return c.dispatch(t.ctx, t, queryStatus, "") }
		if t.generation != snap.generation || t.haltEpoch != snap.epoch {
			return ErrDisconnected
		}
		if err := c.probeStateAt(t, snap.activeTool, snap.tlo, snap.start, false); err != nil {
			return err
		}

		if spec.ReferenceKind == "ring" {
			// Center in X, measure Y span and center in Y, then re-measure X
			// span across the true Y centerline so off-center starts do not
			// introduce chord error.
			hitNegX, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, snap.start, 0, -spec.SearchMM, true)
			if err != nil {
				return fmt.Errorf("-X ring wall: %w", err)
			}
			if err := c.probeMove(t, snap.activeTool, snap.tlo, snap.start, "x"); err != nil {
				return err
			}
			hitPosX, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, snap.start, 0, spec.SearchMM, true)
			if err != nil {
				return fmt.Errorf("+X ring wall: %w", err)
			}
			centerX := (hitNegX[0] + hitPosX[0]) / 2
			midX := workspace.Vec3{centerX, snap.start[1], snap.start[2]}
			if err := c.probeMove(t, snap.activeTool, snap.tlo, midX, "x"); err != nil {
				return err
			}

			hitNegY, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, midX, 1, -spec.SearchMM, true)
			if err != nil {
				return fmt.Errorf("-Y ring wall: %w", err)
			}
			if err := c.probeMove(t, snap.activeTool, snap.tlo, midX, "y"); err != nil {
				return err
			}
			hitPosY, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, midX, 1, spec.SearchMM, true)
			if err != nil {
				return fmt.Errorf("+Y ring wall: %w", err)
			}
			centerY := (hitNegY[1] + hitPosY[1]) / 2
			spanY = hitPosY[1] - hitNegY[1]

			center := workspace.Vec3{centerX, centerY, snap.start[2]}
			if err := c.probeMove(t, snap.activeTool, snap.tlo, center, "y"); err != nil {
				return err
			}

			hitNegX2, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, center, 0, -spec.SearchMM, true)
			if err != nil {
				return fmt.Errorf("-X ring diameter: %w", err)
			}
			if err := c.probeMove(t, snap.activeTool, snap.tlo, center, "x"); err != nil {
				return err
			}
			hitPosX2, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, center, 0, spec.SearchMM, true)
			if err != nil {
				return fmt.Errorf("+X ring diameter: %w", err)
			}
			spanX = hitPosX2[0] - hitNegX2[0]
			if err := c.probeMove(t, snap.activeTool, snap.tlo, center, "x"); err != nil {
				return err
			}
			retract := workspace.Vec3{centerX, centerY, snap.start[2] + spec.ClearanceMM}
			return c.probeMove(t, snap.activeTool, snap.tlo, retract, "z")
		}

		// External gauge block calibration.
		topHit, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, snap.start, 2, -spec.SearchMM, true)
		if err != nil {
			return fmt.Errorf("block top Z: %w", err)
		}
		safeZ := topHit[2] + spec.ClearanceMM
		sideZ := topHit[2] - spec.ProbeDepthMM
		drop := safeZ - sideZ
		if drop <= 0 || drop >= 100 {
			return errors.New("computed side descent falls outside 0–100 mm probe move range")
		}
		aboveStart := workspace.Vec3{snap.start[0], snap.start[1], safeZ}
		if err := c.probeMove(t, snap.activeTool, snap.tlo, aboveStart, "z"); err != nil {
			return err
		}

		radius := spec.NominalBallDiameterMM / 2
		offX := spec.KnownXMM/2 + radius + spec.ClearanceMM
		offY := spec.KnownYMM/2 + radius + spec.ClearanceMM

		probeFace := func(label string, app workspace.Vec3, axis int, dir float64) (float64, error) {
			if err := c.probeMove(t, snap.activeTool, snap.tlo, app, "xy"); err != nil {
				return 0, err
			}
			startAtDepth, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, app, 2, -drop, false)
			if err != nil {
				return 0, fmt.Errorf("%s descent: %w", label, err)
			}
			hit, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, startAtDepth, axis, dir*spec.SearchMM, true)
			if err != nil {
				return 0, fmt.Errorf("%s face: %w", label, err)
			}
			moveMode := "x"
			if axis == 1 {
				moveMode = "y"
			}
			if err := c.probeMove(t, snap.activeTool, snap.tlo, startAtDepth, moveMode); err != nil {
				return 0, err
			}
			if err := c.probeMove(t, snap.activeTool, snap.tlo, app, "z"); err != nil {
				return 0, err
			}
			return hit[axis], nil
		}

		hitNegX, err := probeFace("-X", workspace.Vec3{snap.start[0] - offX, snap.start[1], safeZ}, 0, 1)
		if err != nil {
			return err
		}
		hitPosX, err := probeFace("+X", workspace.Vec3{snap.start[0] + offX, snap.start[1], safeZ}, 0, -1)
		if err != nil {
			return err
		}
		spanX = hitPosX - hitNegX
		centerX := (hitNegX + hitPosX) / 2

		hitNegY, err := probeFace("-Y", workspace.Vec3{centerX, snap.start[1] - offY, safeZ}, 1, 1)
		if err != nil {
			return err
		}
		hitPosY, err := probeFace("+Y", workspace.Vec3{centerX, snap.start[1] + offY, safeZ}, 1, -1)
		if err != nil {
			return err
		}
		spanY = hitPosY - hitNegY
		centerY := (hitNegY + hitPosY) / 2

		return c.probeMove(t, snap.activeTool, snap.tlo, workspace.Vec3{centerX, centerY, safeZ}, "xy")
	})

	if err != nil {
		_, _ = c.finishMachiningRecord(rec, err, ProbeCalibration{ReferenceKind: spec.ReferenceKind})
		return ProbeCalibration{}, err
	}

	var effX, effY float64
	if spec.ReferenceKind == "ring" {
		effX = spec.KnownXMM - spanX
		effY = spec.KnownYMM - spanY
	} else {
		effX = spanX - spec.KnownXMM
		effY = spanY - spec.KnownYMM
	}
	if effX <= 0 || effY <= 0 {
		calcErr := fmt.Errorf("measured spans (X=%.4f, Y=%.4f mm) produced non-positive effective ball diameter (X=%.4f, Y=%.4f mm)", spanX, spanY, effX, effY)
		_, _ = c.finishMachiningRecord(rec, calcErr, ProbeCalibration{ReferenceKind: spec.ReferenceKind, MeasuredSpanXMM: spanX, MeasuredSpanYMM: spanY})
		return ProbeCalibration{}, calcErr
	}

	avgDia := (effX + effY) / 2
	asymmetry := math.Abs(effX - effY)
	cal := ProbeCalibration{
		CalibratedBallDiameterMM: avgDia,
		EffectiveBallXMM:         effX,
		EffectiveBallYMM:         effY,
		XRunoutOffsetMM:          (effX - spec.NominalBallDiameterMM) / 2,
		YRunoutOffsetMM:          (effY - spec.NominalBallDiameterMM) / 2,
		MeasuredSpanXMM:          spanX,
		MeasuredSpanYMM:          spanY,
		ReferenceKind:            spec.ReferenceKind,
		CalibratedAt:             time.Now().UTC(),
		Notes: []string{
			fmt.Sprintf("calibrated against %s reference (known X=%.3f mm, Y=%.3f mm)", spec.ReferenceKind, spec.KnownXMM, spec.KnownYMM),
			fmt.Sprintf("X/Y effective ball asymmetry: %.4f mm", asymmetry),
		},
	}
	if err := validateProbeCalibration(cal); err != nil {
		_, _ = c.finishMachiningRecord(rec, err, cal)
		return ProbeCalibration{}, err
	}

	if err := c.SaveProbeCalibration(cal); err != nil {
		_, _ = c.finishMachiningRecord(rec, err, cal)
		return ProbeCalibration{}, err
	}
	if _, err := c.finishMachiningRecord(rec, nil, cal); err != nil {
		return cal, err
	}
	return cal, nil
}

type stockEdgeConfig struct {
	searchAxis   int
	searchDir    float64
	traverseAxis int
	traverseDir  float64
}

func stockEdgeSpecConfig(edge string) (stockEdgeConfig, bool) {
	switch edge {
	case "front_y":
		return stockEdgeConfig{searchAxis: 1, searchDir: 1, traverseAxis: 0, traverseDir: 1}, true
	case "back_y":
		return stockEdgeConfig{searchAxis: 1, searchDir: -1, traverseAxis: 0, traverseDir: 1}, true
	case "left_x":
		return stockEdgeConfig{searchAxis: 0, searchDir: 1, traverseAxis: 1, traverseDir: 1}, true
	case "right_x":
		return stockEdgeConfig{searchAxis: 0, searchDir: -1, traverseAxis: 1, traverseDir: 1}, true
	default:
		return stockEdgeConfig{}, false
	}
}

func normalizeStockAngleSpec(spec StockAngleSpec) (StockAngleSpec, stockEdgeConfig, error) {
	if spec.WCS == "" {
		spec.WCS = "G54"
	}
	if _, ok := wcsNumber(spec.WCS); !ok {
		return spec, stockEdgeConfig{}, errors.New("WCS must be G54 through G59")
	}
	edgeCfg, ok := stockEdgeSpecConfig(spec.Edge)
	if !ok {
		return spec, stockEdgeConfig{}, errors.New("edge must be front_y, back_y, left_x, or right_x")
	}
	if !finite(spec.SpanMM) || spec.SpanMM < 10 || spec.SpanMM > 200 {
		return spec, stockEdgeConfig{}, errors.New("span_mm must be 10–200 mm")
	}
	if spec.SearchMM == 0 {
		spec.SearchMM = 10.0
	}
	if spec.FeedMMMin == 0 {
		spec.FeedMMMin = 30.0
	}
	if !finite(spec.SearchMM) || spec.SearchMM < 1 || spec.SearchMM > 50 {
		return spec, stockEdgeConfig{}, errors.New("search_mm must be 1–50 mm")
	}
	if !finite(spec.FeedMMMin) || spec.FeedMMMin < 10 || spec.FeedMMMin > 300 {
		return spec, stockEdgeConfig{}, errors.New("feed_mm_min must be 10–300 mm/min")
	}
	return spec, edgeCfg, nil
}

// ProbeStockAngle probes two points separated by SpanMM along the chosen stock
// edge, computes the exact CCW skew angle in degrees via atan2, optionally
// writes G10 L2 P<wcs> ... R<angle> when permitted by the active probe command
// filter, and persists the result as a "stock-angle" record.
func (c *Controller) ProbeStockAngle(ctx context.Context, spec StockAngleSpec, confirmed bool) (StockAngleResult, error) {
	if err := c.authorize(generalProbe); err != nil {
		return StockAngleResult{}, err
	}
	if !confirmed {
		return StockAngleResult{}, errors.New("confirm the stock angle probe before running")
	}
	spec, edgeCfg, err := normalizeStockAngleSpec(spec)
	if err != nil {
		return StockAngleResult{}, err
	}
	if err := c.acquire(); err != nil {
		return StockAngleResult{}, err
	}
	defer c.release()

	c.mu.Lock()
	c.jawRunning = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.jawRunning = false; c.mu.Unlock() }()

	snap, err := c.inspect3DProbeReady(ctx, "stock angle probing")
	if err != nil {
		return StockAngleResult{}, err
	}

	var existingOrigin workspace.Vec3
	if off := snap.offsets[spec.WCS]; len(off) >= 3 {
		existingOrigin = workspace.Vec3{off[0], off[1], off[2]}
	} else if spec.ApplyRotation {
		return StockAngleResult{}, fmt.Errorf("%s offset is unavailable in $# report", spec.WCS)
	}

	start1 := snap.start
	var transitZ, retractZ float64
	var travelCheck []ProbeWaypoint
	if spec.AutoStage {
		radius := 1.0
		if cal, calErr := c.GetProbeCalibration(); calErr == nil && cal.CalibratedBallDiameterMM > 0 {
			radius = cal.CalibratedBallDiameterMM / 2
		}
		var stageErr error
		start1, transitZ, retractZ, stageErr = c.planStockAngleAutoStage(spec, edgeCfg, snap.start, snap.tlo, radius, snap.profile)
		if stageErr != nil {
			return StockAngleResult{}, stageErr
		}
		travelCheck = append(travelCheck,
			ProbeWaypoint{Label: "retract clearance Z", Position: workspace.Vec3{snap.start[0], snap.start[1], transitZ}},
			ProbeWaypoint{Label: "transit XY to stock edge", Position: workspace.Vec3{start1[0], start1[1], transitZ}},
			ProbeWaypoint{Label: "protected descent to edge", Position: start1},
		)
	}
	probe1End := start1
	probe1End[edgeCfg.searchAxis] += edgeCfg.searchDir * spec.SearchMM
	start2 := start1
	start2[edgeCfg.traverseAxis] += edgeCfg.traverseDir * spec.SpanMM
	probe2End := start2
	probe2End[edgeCfg.searchAxis] += edgeCfg.searchDir * spec.SearchMM

	travelCheck = append(travelCheck,
		ProbeWaypoint{Label: "point 1 start", Position: start1},
		ProbeWaypoint{Label: "point 1 search end", Position: probe1End},
		ProbeWaypoint{Label: "point 2 start", Position: start2},
		ProbeWaypoint{Label: "point 2 search end", Position: probe2End},
	)
	if spec.AutoStage {
		travelCheck = append(travelCheck, ProbeWaypoint{Label: "retract above stock", Position: workspace.Vec3{start2[0], start2[1], retractZ}})
	}
	if err := checkTravelPoints(snap.profile, travelCheck); err != nil {
		return StockAngleResult{}, err
	}

	res := StockAngleResult{
		WCS:  spec.WCS,
		Edge: spec.Edge,
	}
	rec, err := c.beginMachiningRecord(newID(), stockAngleRecordKind, "probe stock angle "+spec.Edge, res)
	if err != nil {
		return StockAngleResult{}, err
	}

	runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	searchMoveMode := "x"
	traverseMoveMode := "y"
	if edgeCfg.searchAxis == 1 {
		searchMoveMode = "y"
		traverseMoveMode = "x"
	}

	err = c.session.transaction(runCtx, func(t *transaction) error {
		c.trackHalt(t)
		t.pollWhileWaiting = func() error { return c.dispatch(t.ctx, t, queryStatus, "") }
		if t.generation != snap.generation || t.haltEpoch != snap.epoch {
			return ErrDisconnected
		}
		if err := c.probeStateAt(t, snap.activeTool, snap.tlo, snap.start, false); err != nil {
			return err
		}
		if spec.AutoStage {
			if err := c.execAutoStageTransit(t, snap.activeTool, snap.tlo, snap.start, start1, transitZ); err != nil {
				return err
			}
		}

		hit1, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, start1, edgeCfg.searchAxis, edgeCfg.searchDir*spec.SearchMM, true)
		if err != nil {
			return fmt.Errorf("point 1 contact: %w", err)
		}
		if err := c.probeMove(t, snap.activeTool, snap.tlo, start1, searchMoveMode); err != nil {
			return err
		}
		if err := c.probeMove(t, snap.activeTool, snap.tlo, start2, traverseMoveMode); err != nil {
			return err
		}
		hit2, err := c.probeSeek(t, snap.activeTool, snap.tlo, spec.FeedMMMin, start2, edgeCfg.searchAxis, edgeCfg.searchDir*spec.SearchMM, true)
		if err != nil {
			return fmt.Errorf("point 2 contact: %w", err)
		}
		if err := c.probeMove(t, snap.activeTool, snap.tlo, start2, searchMoveMode); err != nil {
			return err
		}
		if spec.AutoStage {
			if err := c.probeMove(t, snap.activeTool, snap.tlo, workspace.Vec3{start2[0], start2[1], retractZ}, "z-fast"); err != nil {
				return err
			}
		}

		res.Point1 = hit1
		res.Point2 = hit2
		dx := hit2[0] - hit1[0]
		dy := hit2[1] - hit1[1]
		if edgeCfg.searchAxis == 1 {
			res.AngleDegrees = math.Atan2(dy, dx) * 180 / math.Pi
		} else {
			res.AngleDegrees = math.Atan2(-dx, dy) * 180 / math.Pi
		}
		res.MeasuredAt = time.Now().UTC()

		wcsNum, _ := wcsNumber(spec.WCS)
		if math.Abs(res.AngleDegrees) < 0.0005 {
			res.RotationCommand = fmt.Sprintf("G10 L2 P%d X%.4f Y%.4f Z%.4f R0", wcsNum, existingOrigin[0], existingOrigin[1], existingOrigin[2])
		} else {
			res.RotationCommand = fmt.Sprintf("G10 L2 P%d X%.4f Y%.4f Z%.4f R%.4f", wcsNum, existingOrigin[0], existingOrigin[1], existingOrigin[2], res.AngleDegrees)
		}

		if spec.ApplyRotation {
			if generalProbeSyntax.MatchString(res.RotationCommand) {
				if err := c.ack(t, generalProbe, res.RotationCommand); err != nil {
					return err
				}
				if err := c.ack(t, generalProbe, spec.WCS); err != nil {
					return err
				}
				res.Applied = true
			} else {
				res.Applied = false
				res.Note = "formatted WCS rotation command did not match the allowed generalProbe G10 L2 syntax, so WCS rotation was not written to the controller"
			}
		}
		return nil
	})

	if _, saveErr := c.finishMachiningRecord(rec, err, res); saveErr != nil {
		return res, saveErr
	}
	if err != nil {
		return res, err
	}
	c.mu.Lock()
	if setErr := c.store.setSetting(stockAngleSettingKey, res); setErr != nil {
		c.fatal = setErr
		c.mu.Unlock()
		c.Events.Publish("storage_error", setErr.Error())
		return res, setErr
	}
	c.mu.Unlock()
	if res.Applied {
		c.setActiveWCS(spec.WCS)
	}
	c.Events.Publish("stock_angle", res)
	return res, nil
}

// LatestStockAngle returns the most recently saved stock skew measurement, or
// nil with a nil error when no stock skew measurement has been recorded yet.
func (c *Controller) LatestStockAngle() (*StockAngleResult, error) {
	c.mu.Lock()
	var res StockAngleResult
	err := c.store.setting(stockAngleSettingKey, &res)
	if err == nil {
		c.mu.Unlock()
		return &res, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		c.mu.Unlock()
		return nil, err
	}
	rows, err := c.store.list(stockAngleRecordKind)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var latest *Record
	var latestRes StockAngleResult
	for _, row := range rows {
		if row.State != "completed" {
			continue
		}
		var parsed StockAngleResult
		if json.Unmarshal(row.Result, &parsed) != nil {
			continue
		}
		if latest == nil || row.UpdatedAt.After(latest.UpdatedAt) {
			r := row
			latest = &r
			latestRes = parsed
		}
	}
	if latest == nil {
		return nil, nil
	}
	return &latestRes, nil
}
