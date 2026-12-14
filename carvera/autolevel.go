package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"cncdeck/gcode"
	"cncdeck/protocol"
	"cncdeck/workspace"
)

const surfaceMapRecordKind = "surface-map"

// ErrSurfaceMapNotFound is returned when a requested surface map ID does not exist.
var ErrSurfaceMapNotFound = errors.New("surface map not found")

var (
	surfaceMapReviewsMu sync.Mutex
	surfaceMapReviews   = map[string]*SurfaceMapReview{}
)

// SurfaceMapSpec configures a live Z surface probing grid in work coordinates.
type SurfaceMapSpec struct {
	WCS            string  `json:"wcs"`
	OriginX        float64 `json:"origin_x_mm"`
	OriginY        float64 `json:"origin_y_mm"`
	WidthX         float64 `json:"width_x_mm"`
	HeightY        float64 `json:"height_y_mm"`
	NX             int     `json:"nx"`
	NY             int     `json:"ny"`
	ClearanceZMM   float64 `json:"clearance_z_mm,omitempty"`
	SearchDepthMM  float64 `json:"search_depth_mm,omitempty"`
	FeedMMMin      float64 `json:"feed_mm_min,omitempty"`
	ReferenceZMode string  `json:"reference_z_mode,omitempty"` // "origin", "mean", or "zero"
}

// SurfaceMapReview is the validated, 2-minute expiring plan returned by ReviewSurfaceMap.
type SurfaceMapReview struct {
	ID                   string         `json:"id,omitempty"`
	Expires              time.Time      `json:"expires_at"`
	Generation           uint64         `json:"generation"`
	Epoch                uint64         `json:"-"`
	Spec                 SurfaceMapSpec `json:"spec"`
	ActiveTool           int            `json:"active_tool"`
	TLO                  float64        `json:"tlo_mm"`
	Start                workspace.Vec3 `json:"start_machine_mm"`
	WCSOrigin            workspace.Vec3 `json:"wcs_origin_machine_mm"`
	TotalPoints          int            `json:"total_points"`
	EstimatedDurationSec float64        `json:"estimated_duration_sec"`
	MinMachine           workspace.Vec3 `json:"min_machine_mm"`
	MaxMachine           workspace.Vec3 `json:"max_machine_mm"`
}

func normalizeSurfaceMapSpec(spec SurfaceMapSpec) (SurfaceMapSpec, error) {
	if spec.WCS == "" {
		spec.WCS = "G54"
	}
	if _, ok := wcsNumber(spec.WCS); !ok {
		return spec, errors.New("WCS must be G54 through G59")
	}
	if !finite(spec.OriginX) || !finite(spec.OriginY) {
		return spec, errors.New("origin_x_mm and origin_y_mm must be finite")
	}
	if !finite(spec.WidthX) || spec.WidthX <= 0 || spec.WidthX > 400 {
		return spec, errors.New("width_x_mm must be greater than 0 and at most 400 mm")
	}
	if !finite(spec.HeightY) || spec.HeightY <= 0 || spec.HeightY > 400 {
		return spec, errors.New("height_y_mm must be greater than 0 and at most 400 mm")
	}
	if spec.NX < 2 || spec.NX > 25 {
		return spec, errors.New("nx must be 2–25")
	}
	if spec.NY < 2 || spec.NY > 25 {
		return spec, errors.New("ny must be 2–25")
	}
	if spec.ClearanceZMM == 0 {
		spec.ClearanceZMM = 3.0
	}
	if spec.SearchDepthMM == 0 {
		spec.SearchDepthMM = 5.0
	}
	if spec.FeedMMMin == 0 {
		spec.FeedMMMin = 60.0
	}
	if spec.ReferenceZMode == "" {
		spec.ReferenceZMode = "origin"
	}
	if !finite(spec.ClearanceZMM) || spec.ClearanceZMM < 0.5 || spec.ClearanceZMM > 50 {
		return spec, errors.New("clearance_z_mm must be 0.5–50 mm")
	}
	if !finite(spec.SearchDepthMM) || spec.SearchDepthMM < 0.5 || spec.SearchDepthMM > 25 {
		return spec, errors.New("search_depth_mm must be 0.5–25 mm")
	}
	if !finite(spec.FeedMMMin) || spec.FeedMMMin < 10 || spec.FeedMMMin > 300 {
		return spec, errors.New("feed_mm_min must be 10–300 mm/min")
	}
	switch spec.ReferenceZMode {
	case "origin", "mean", "max", "zero":
	default:
		return spec, errors.New("reference_z_mode must be origin, mean, max, or zero")
	}
	return spec, nil
}

func estimateSurfaceMapDurationSec(spec SurfaceMapSpec) float64 {
	totalPts := float64(spec.NX * spec.NY)
	xyDist := float64(spec.NY)*spec.WidthX + spec.HeightY
	xyTimeSec := xyDist / (300.0 / 60.0)
	probeTravel := spec.ClearanceZMM + spec.SearchDepthMM
	probeDownSec := totalPts * (probeTravel / (spec.FeedMMMin / 60.0))
	retractUpSec := totalPts * (probeTravel / (120.0 / 60.0))
	overheadSec := totalPts * 0.5
	return xyTimeSec + probeDownSec + retractUpSec + overheadSec
}

func storeSurfaceMapReview(sessionKey string, review *SurfaceMapReview) {
	surfaceMapReviewsMu.Lock()
	defer surfaceMapReviewsMu.Unlock()
	now := time.Now()
	for k, v := range surfaceMapReviews {
		if v == nil || now.After(v.Expires) {
			delete(surfaceMapReviews, k)
		}
	}
	if review == nil {
		delete(surfaceMapReviews, sessionKey)
		return
	}
	cp := *review
	surfaceMapReviews[sessionKey] = &cp
}

func takeSurfaceMapReview(sessionKey, reviewID string) (*SurfaceMapReview, bool) {
	surfaceMapReviewsMu.Lock()
	defer surfaceMapReviewsMu.Unlock()
	p := surfaceMapReviews[sessionKey]
	delete(surfaceMapReviews, sessionKey)
	if p == nil || p.ID != reviewID || time.Now().After(p.Expires) {
		return nil, false
	}
	return p, true
}

// ReviewSurfaceMap validates live machine readiness, checks all grid probe
// positions against machine travel limits when a profile exists, and issues a
// 2-minute expiring review required by RunSurfaceMap.
func (c *Controller) ReviewSurfaceMap(ctx context.Context, spec SurfaceMapSpec) (SurfaceMapReview, error) {
	if err := c.authorize(generalProbe); err != nil {
		return SurfaceMapReview{}, err
	}
	spec, err := normalizeSurfaceMapSpec(spec)
	if err != nil {
		return SurfaceMapReview{}, err
	}
	if err := c.acquire(); err != nil {
		return SurfaceMapReview{}, err
	}
	defer c.release()

	review, err := c.inspectSurfaceMap(ctx, spec)
	if err != nil {
		storeSurfaceMapReview(c.machiningSession, nil)
		return review, err
	}
	review.ID = newID()
	review.Expires = time.Now().Add(2 * time.Minute)
	storeSurfaceMapReview(c.machiningSession, &review)
	return review, nil
}

func (c *Controller) inspectSurfaceMap(ctx context.Context, spec SurfaceMapSpec) (SurfaceMapReview, error) {
	review := SurfaceMapReview{
		Spec:                 spec,
		Epoch:                c.haltEpoch.Load(),
		TotalPoints:          spec.NX * spec.NY,
		EstimatedDurationSec: estimateSurfaceMapDurationSec(spec),
	}
	t, err := c.inspectTools(ctx)
	if err != nil {
		return review, err
	}
	r := t.Status.Report
	if r == nil || !t.Status.Connected || t.Status.Stale || r.State != "Idle" || len(r.Machine) < 3 {
		return review, errors.New("wait for fresh Idle status with machine XYZ coordinates")
	}
	if len(r.Spindle) == 0 || r.Spindle[0] != 0 {
		return review, errors.New("spindle must be stopped before surface mapping")
	}
	if len(r.Feed) < 3 || r.Feed[2] != 100 {
		return review, errors.New("set feed override to 100% before surface mapping")
	}
	if t.Units != "mm" || !slices.Contains(t.Modal, "G90") || !slices.Contains(t.Modal, "G94") {
		return review, errors.New("surface mapping requires millimeters (G21), absolute mode (G90), and feed-per-minute (G94)")
	}
	if err := jawModes(r); err != nil {
		return review, err
	}
	if err := jawInputs(t.Diagnostic, false); err != nil {
		return review, err
	}
	homed, err := c.homing(ctx)
	if err != nil {
		return review, err
	}
	if !homed["X"] || !homed["Y"] || !homed["Z"] {
		return review, errors.New("home XYZ before surface mapping")
	}
	if t.ActiveTool == nil || t.TargetTool == nil || (*t.TargetTool != -1 && *t.TargetTool != *t.ActiveTool) {
		return review, errors.New("active tool state is incomplete or a tool change is pending")
	}
	if t.TLOConsistent == nil || !*t.TLOConsistent || t.CoordinateTLO == nil {
		return review, errors.New("tool length offset reports disagree or are unavailable")
	}
	activeTool := *t.ActiveTool
	if activeTool != 999990 && activeTool != 0 {
		return review, errors.New("surface mapping requires active tool T999990 (3D probe) or T0 (wired Z probe)")
	}
	wcsOff := t.Offsets[spec.WCS]
	if len(wcsOff) < 3 {
		return review, fmt.Errorf("%s offset is unavailable in $# report", spec.WCS)
	}
	if rot, ok := t.Rotations[spec.WCS]; ok && rot != 0 {
		return review, fmt.Errorf("%s has non-zero rotation (%.4f deg); zero rotation is required for surface mapping", spec.WCS, rot)
	}

	review.Generation = t.Status.Generation
	review.ActiveTool = activeTool
	review.TLO = *t.CoordinateTLO
	review.Start = workspace.Vec3(r.Machine[:3])
	review.WCSOrigin = workspace.Vec3{wcsOff[0], wcsOff[1], wcsOff[2]}

	minX := review.WCSOrigin[0] + spec.OriginX
	maxX := minX + spec.WidthX
	minY := review.WCSOrigin[1] + spec.OriginY
	maxY := minY + spec.HeightY
	clearanceMachZ := review.WCSOrigin[2] + review.TLO + spec.ClearanceZMM
	searchBottomMachZ := review.WCSOrigin[2] + review.TLO - spec.SearchDepthMM

	review.MinMachine = workspace.Vec3{minX, minY, searchBottomMachZ}
	review.MaxMachine = workspace.Vec3{maxX, maxY, clearanceMachZ}

	for _, coord := range []float64{minX, maxX, minY, maxY, clearanceMachZ, searchBottomMachZ} {
		if math.Abs(coord) >= 1000 {
			return review, fmt.Errorf("grid machine coordinate %.3f mm exceeds ±999.999 mm probe move format", coord)
		}
	}

	if profile, err := c.profileFor(t.Identity); err == nil {
		corners := []struct {
			label string
			pos   workspace.Vec3
		}{
			{"start at clearance", workspace.Vec3{review.Start[0], review.Start[1], clearanceMachZ}},
			{"grid min XY at clearance", workspace.Vec3{minX, minY, clearanceMachZ}},
			{"grid max XY at clearance", workspace.Vec3{maxX, maxY, clearanceMachZ}},
			{"grid min XY at search bottom", workspace.Vec3{minX, minY, searchBottomMachZ}},
			{"grid max XY at search bottom", workspace.Vec3{maxX, maxY, searchBottomMachZ}},
		}
		for _, pt := range corners {
			for axis, name := range []string{"X", "Y", "Z"} {
				lim := profile.Axes[name]
				if lim.Minimum != nil && pt.pos[axis] < *lim.Minimum {
					return review, fmt.Errorf("%s exceeds %s minimum travel limit (%.3f < %.3f mm)", pt.label, name, pt.pos[axis], *lim.Minimum)
				}
				if lim.Maximum != nil {
					if pt.pos[axis] > *lim.Maximum {
						return review, fmt.Errorf("%s exceeds %s maximum travel limit (%.3f > %.3f mm)", pt.label, name, pt.pos[axis], *lim.Maximum)
					}
				} else if lim.Minimum != nil && *lim.Minimum < 0 {
					// The homed Air's positive travel ends at machine zero.
					upper := 0.0
					if pt.pos[axis] > upper {
						return review, fmt.Errorf("%s exceeds %s maximum travel limit (%.3f > %.3f mm)", pt.label, name, pt.pos[axis], upper)
					}
				}
			}
		}
	}

	end, err := c.Refresh(ctx)
	if err != nil {
		return review, err
	}
	if end.Generation != review.Generation || end.Report == nil || end.Report.State != "Idle" ||
		!slices.Equal(end.Report.Machine, r.Machine) || !slices.Equal(end.Report.Tool, r.Tool) {
		return review, errors.New("machine state changed during surface map review")
	}
	return review, nil
}

// RunSurfaceMap executes a previously reviewed surface probing grid in
// serpentine order, persists the completed gcode.SurfaceGrid as a
// "surface-map" record in SQLite, and publishes a "surface_map" event.
func (c *Controller) RunSurfaceMap(ctx context.Context, reviewID string, confirmed bool) (Record, error) {
	if err := c.authorize(generalProbe); err != nil {
		return Record{}, err
	}
	if !confirmed || reviewID == "" {
		return Record{}, errors.New("review and confirm the surface map before running")
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()

	p, ok := takeSurfaceMapReview(c.machiningSession, reviewID)
	if !ok {
		return Record{}, errors.New("review a fresh surface map before running")
	}

	c.mu.Lock()
	c.jawRunning = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.jawRunning = false; c.mu.Unlock() }()

	current, err := c.inspectSurfaceMap(ctx, p.Spec)
	if err != nil {
		return Record{}, err
	}
	if current.Generation != p.Generation || current.Epoch != p.Epoch ||
		current.ActiveTool != p.ActiveTool || math.Abs(current.TLO-p.TLO) > 0.002 ||
		!nearVec3(current.Start, p.Start, jawPositionTolerance) ||
		!nearVec3(current.WCSOrigin, p.WCSOrigin, 0.002) ||
		time.Now().After(p.Expires) {
		return Record{}, errors.New("machine state changed; review the surface map again")
	}

	grid := gcode.SurfaceGrid{
		ID:      reviewID,
		WCS:     p.Spec.WCS,
		OriginX: p.Spec.OriginX,
		OriginY: p.Spec.OriginY,
		WidthX:  p.Spec.WidthX,
		HeightY: p.Spec.HeightY,
		NX:      p.Spec.NX,
		NY:      p.Spec.NY,
		Z:       make([][]float64, p.Spec.NY),
	}
	for row := 0; row < p.Spec.NY; row++ {
		grid.Z[row] = make([]float64, p.Spec.NX)
	}

	rec, err := c.beginMachiningRecord(reviewID, surfaceMapRecordKind, "surface map "+p.Spec.WCS, grid)
	if err != nil {
		return Record{}, err
	}

	timeout := 10 * time.Minute
	if est := time.Duration(p.EstimatedDurationSec*3) * time.Second; est > timeout {
		timeout = est
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	clearanceMachZ := p.WCSOrigin[2] + p.TLO + p.Spec.ClearanceZMM
	probeTravelZ := -(p.Spec.ClearanceZMM + p.Spec.SearchDepthMM)
	stepX := p.Spec.WidthX / float64(p.Spec.NX-1)
	stepY := p.Spec.HeightY / float64(p.Spec.NY-1)

	err = c.session.transaction(runCtx, func(t *transaction) error {
		c.trackHalt(t)
		t.pollWhileWaiting = func() error { return c.dispatch(t.ctx, t, queryStatus, "") }
		if t.generation != p.Generation || t.haltEpoch != p.Epoch {
			return ErrDisconnected
		}
		if err := c.probeStateAt(t, p.ActiveTool, p.TLO, p.Start, false); err != nil {
			return err
		}

		curPos := p.Start
		if math.Abs(curPos[2]-clearanceMachZ) > jawPositionTolerance {
			target := workspace.Vec3{curPos[0], curPos[1], clearanceMachZ}
			if err := c.probeMove(t, p.ActiveTool, p.TLO, target, "z"); err != nil {
				return fmt.Errorf("move to clearance Z: %w", err)
			}
			curPos = target
		}

		for row := 0; row < p.Spec.NY; row++ {
			workY := p.Spec.OriginY + float64(row)*stepY
			machY := p.WCSOrigin[1] + workY

			colStart, colEnd, colStep := 0, p.Spec.NX, 1
			if row%2 == 1 {
				colStart, colEnd, colStep = p.Spec.NX-1, -1, -1
			}

			for col := colStart; col != colEnd; col += colStep {
				workX := p.Spec.OriginX + float64(col)*stepX
				machX := p.WCSOrigin[0] + workX
				above := workspace.Vec3{machX, machY, clearanceMachZ}

				if math.Abs(curPos[0]-machX) > jawPositionTolerance || math.Abs(curPos[1]-machY) > jawPositionTolerance {
					if err := c.probeMove(t, p.ActiveTool, p.TLO, above, "xy"); err != nil {
						return fmt.Errorf("move to grid (%d,%d): %w", col, row, err)
					}
					curPos = above
				}

				hit, err := c.probeSeek(t, p.ActiveTool, p.TLO, p.Spec.FeedMMMin, curPos, 2, probeTravelZ, true)
				if err != nil {
					return fmt.Errorf("probe grid (%d,%d): %w", col, row, err)
				}
				grid.Z[row][col] = hit[2] - p.WCSOrigin[2] - p.TLO

				if err := c.probeMove(t, p.ActiveTool, p.TLO, above, "z-fast"); err != nil {
					return fmt.Errorf("retract from grid (%d,%d): %w", col, row, err)
				}
				curPos = above
			}
		}

		grid.ComputeStats()
		baseOriginZ := p.WCSOrigin[2]
		grid.BaseOriginZMM = &baseOriginZ
		switch p.Spec.ReferenceZMode {
		case "origin":
			grid.ReferenceZ = grid.Z[0][0]
		case "mean":
			var sum float64
			for _, r := range grid.Z {
				for _, v := range r {
					sum += v
				}
			}
			grid.ReferenceZ = sum / float64(p.Spec.NX*p.Spec.NY)
		case "max":
			grid.ReferenceZ = grid.MaxZ
		case "zero":
			grid.ReferenceZ = 0
		}
		grid.CreatedAt = time.Now().UTC()
		return nil
	})

	finalRec, saveErr := c.finishMachiningRecord(rec, err, grid)
	if saveErr != nil {
		return finalRec, saveErr
	}
	if err == nil {
		c.Events.Publish("surface_map", grid)
	}
	return finalRec, nil
}

// ListSurfaceMaps returns all completed surface maps ordered newest first.
func (c *Controller) ListSurfaceMaps() ([]gcode.SurfaceGrid, error) {
	c.mu.Lock()
	rows, err := c.store.list(surfaceMapRecordKind)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := make([]gcode.SurfaceGrid, 0, len(rows))
	for _, rec := range rows {
		if rec.State != "completed" {
			continue
		}
		var grid gcode.SurfaceGrid
		if err := json.Unmarshal(rec.Result, &grid); err != nil {
			return nil, err
		}
		if grid.ID == "" {
			grid.ID = rec.ID
		}
		if grid.CreatedAt.IsZero() {
			grid.CreatedAt = rec.CreatedAt
		}
		out = append(out, grid)
	}
	slices.SortFunc(out, func(a, b gcode.SurfaceGrid) int {
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.Before(b.CreatedAt) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// GetSurfaceMap retrieves a completed surface map by ID.
func (c *Controller) GetSurfaceMap(id string) (gcode.SurfaceGrid, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	c.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return gcode.SurfaceGrid{}, ErrSurfaceMapNotFound
	}
	if err != nil {
		return gcode.SurfaceGrid{}, err
	}
	if rec.Kind != surfaceMapRecordKind || rec.State != "completed" {
		return gcode.SurfaceGrid{}, ErrSurfaceMapNotFound
	}
	var grid gcode.SurfaceGrid
	if err := json.Unmarshal(rec.Result, &grid); err != nil {
		return gcode.SurfaceGrid{}, err
	}
	if grid.ID == "" {
		grid.ID = rec.ID
	}
	if grid.CreatedAt.IsZero() {
		grid.CreatedAt = rec.CreatedAt
	}
	return grid, nil
}

// SurfaceMapApplyZResult summarizes updating a WCS Z origin to the maximum Z
// measured in a completed surface map.
type SurfaceMapApplyZResult struct {
	MapID             string         `json:"map_id"`
	WCS               string         `json:"wcs"`
	PreviousOriginZMM float64        `json:"previous_origin_z_mm"`
	NewOriginZMM      float64        `json:"new_origin_z_mm"`
	DeltaZMM          float64        `json:"delta_z_mm"`
	MaxZMM            float64        `json:"max_z_mm"`
	AppliedOrigin     workspace.Vec3 `json:"applied_origin_machine_mm"`
}

// ApplySurfaceMapMaxZ updates the target WCS Z origin so that Z=0 sits at the
// highest measured point (MaxZ) of the stored surface map. When the map records
// its capture-time WCS Z origin (BaseOriginZMM), repeated calls are idempotent.
func (c *Controller) ApplySurfaceMapMaxZ(ctx context.Context, mapID, targetWCS string) (SurfaceMapApplyZResult, error) {
	if err := c.authorize(generalProbe); err != nil {
		return SurfaceMapApplyZResult{}, err
	}
	grid, err := c.GetSurfaceMap(mapID)
	if err != nil {
		return SurfaceMapApplyZResult{}, err
	}
	grid.ComputeStats()
	wcs := strings.TrimSpace(strings.ToUpper(targetWCS))
	if wcs == "" {
		wcs = grid.WCS
	}
	if wcs == "" {
		wcs = "G54"
	}
	wcsNum, ok := wcsNumber(wcs)
	if !ok {
		return SurfaceMapApplyZResult{}, errors.New("WCS must be G54 through G59")
	}
	if err := c.acquire(); err != nil {
		return SurfaceMapApplyZResult{}, err
	}
	defer c.release()

	t, err := c.inspectTools(ctx)
	if err != nil {
		return SurfaceMapApplyZResult{}, err
	}
	r := t.Status.Report
	if r == nil || r.State != "Idle" {
		return SurfaceMapApplyZResult{}, errors.New("machine must be freshly Idle to set WCS Z from surface map")
	}
	off := t.Offsets[wcs]
	if len(off) < 3 {
		return SurfaceMapApplyZResult{}, fmt.Errorf("%s offset is unavailable in $# report", wcs)
	}
	existing := workspace.Vec3{off[0], off[1], off[2]}
	rot := t.Rotations[wcs]

	baseZ := existing[2]
	if grid.BaseOriginZMM != nil && finite(*grid.BaseOriginZMM) {
		baseZ = *grid.BaseOriginZMM
	}
	newZ := baseZ + grid.MaxZ
	if !finite(newZ) || math.Abs(newZ) >= 1000 {
		return SurfaceMapApplyZResult{}, fmt.Errorf("computed Z origin %.3f mm is out of range", newZ)
	}
	target := workspace.Vec3{existing[0], existing[1], newZ}

	err = c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		if tx.generation != t.Status.Generation {
			return ErrDisconnected
		}
		var cmd string
		if math.Abs(rot) < 0.0005 {
			cmd = fmt.Sprintf("G10 L2 P%d X%.4f Y%.4f Z%.4f R0", wcsNum, target[0], target[1], target[2])
		} else {
			cmd = fmt.Sprintf("G10 L2 P%d X%.4f Y%.4f Z%.4f R%.4f", wcsNum, target[0], target[1], target[2], rot)
		}
		if err := c.ack(tx, generalProbe, cmd); err != nil {
			return err
		}
		return c.ack(tx, generalProbe, wcs)
	})
	if err != nil {
		return SurfaceMapApplyZResult{}, err
	}

	check, err := c.inspectTools(ctx)
	if err != nil {
		return SurfaceMapApplyZResult{}, err
	}
	if check.Status.Generation != t.Status.Generation {
		return SurfaceMapApplyZResult{}, ErrDisconnected
	}
	if check.CoordinateSystem != wcs {
		return SurfaceMapApplyZResult{}, fmt.Errorf("machine did not select %s", wcs)
	}
	if err := verifyWCS(check, wcs, target, rot); err != nil {
		return SurfaceMapApplyZResult{}, err
	}
	c.setActiveWCS(wcs)
	if c.store != nil {
		var tlo float64
		if check.CoordinateTLO != nil {
			tlo = *check.CoordinateTLO
		}
		probeRecResult := GeneralProbeResult{
			Plan: GeneralProbeReview{
				Spec:       GeneralProbeSpec{Routine: "surface_map_max_z", WCS: wcs, SetOrigin: true},
				Generation: check.Status.Generation,
				Session:    c.machiningSession,
				TLO:        tlo,
			},
			WCS:           wcs,
			AppliedOrigin: &target,
		}
		if rec, recErr := c.beginMachiningRecord(newID(), "general-probe", "apply surface map max Z", probeRecResult); recErr == nil {
			_, _ = c.finishMachiningRecord(rec, nil, probeRecResult)
		}
	}
	return SurfaceMapApplyZResult{
		MapID:             grid.ID,
		WCS:               wcs,
		PreviousOriginZMM: existing[2],
		NewOriginZMM:      target[2],
		DeltaZMM:          target[2] - existing[2],
		MaxZMM:            grid.MaxZ,
		AppliedOrigin:     target,
	}, nil
}

// WarpProgramWithSurfaceMap loads a stored surface map by ID and warps the
// given G-code program using bilinear Z interpolation.
func (c *Controller) WarpProgramWithSurfaceMap(mapID string, program []byte, maxSegmentMM float64) ([]byte, gcode.WarpReport, error) {
	grid, err := c.GetSurfaceMap(mapID)
	if err != nil {
		return nil, gcode.WarpReport{}, err
	}
	return gcode.WarpGCode(program, grid, maxSegmentMM)
}

// probeStateAt verifies fresh Idle status, unchanged tool/TLO/spindle/override,
// machine position within jawPositionTolerance, and probe input state.
func (c *Controller) probeStateAt(t *transaction, activeTool int, tlo float64, want workspace.Vec3, permitContact bool) error {
	if err := c.fresh(t); err != nil {
		return err
	}
	r := c.session.snapshot().Report
	if r == nil || len(r.Tool) < 3 || int(r.Tool[0]) != activeTool ||
		(int(r.Tool[2]) != -1 && int(r.Tool[2]) != activeTool) ||
		math.Abs(r.Tool[1]-tlo) > 0.002 ||
		len(r.Spindle) == 0 || r.Spindle[0] != 0 ||
		len(r.Machine) < 3 || len(r.Feed) < 3 || r.Feed[2] != 100 {
		return errors.New("tool, TLO, spindle, or feed override changed during probing")
	}
	if err := jawModes(r); err != nil {
		return err
	}
	for i, x := range want {
		if math.Abs(r.Machine[i]-x) > jawPositionTolerance {
			return fmt.Errorf("machine did not reach planned %c position (got %.3f, want %.3f)", "XYZ"[i], r.Machine[i], x)
		}
	}
	if err := c.dispatch(t.ctx, t, queryDiagnostic, ""); err != nil {
		return err
	}
	for {
		f, e := t.next()
		if e != nil {
			return e
		}
		if f.Type == protocol.Status {
			rep, e := protocol.ParseReport(string(f.Data))
			if e != nil || rep.State != "Idle" {
				return errors.New("machine left Idle during input check")
			}
			continue
		}
		if f.Type != protocol.Diagnostic {
			continue
		}
		d, e := protocol.ParseDiagnostic(string(f.Data))
		if e != nil {
			return e
		}
		return jawInputs(d, permitContact)
	}
}

func (c *Controller) probeMove(t *transaction, activeTool int, tlo float64, dest workspace.Vec3, mode string) error {
	var cmd string
	switch mode {
	case "x":
		cmd = fmt.Sprintf("G53 G1 X%.3f F300", dest[0])
	case "y":
		cmd = fmt.Sprintf("G53 G1 Y%.3f F300", dest[1])
	case "xy":
		cmd = fmt.Sprintf("G53 G1 X%.3f Y%.3f F300", dest[0], dest[1])
	case "xy-fast":
		cmd = fmt.Sprintf("G53 G1 X%.3f Y%.3f F1200", dest[0], dest[1])
	case "z":
		cmd = fmt.Sprintf("G53 G1 Z%.3f F120", dest[2])
	case "z-fast":
		cmd = fmt.Sprintf("G53 G1 Z%.3f F600", dest[2])
	default:
		return errors.New("unknown probe move mode")
	}
	if err := c.ack(t, generalProbe, cmd); err != nil {
		return err
	}
	if err := c.ack(t, jawWait, ""); err != nil {
		return err
	}
	return c.probeStateAt(t, activeTool, tlo, dest, false)
}

func (c *Controller) probeSeek(t *transaction, activeTool int, tlo, feed float64, start workspace.Vec3, axis int, travel float64, expectContact bool) (workspace.Vec3, error) {
	code := "G38.2"
	if !expectContact {
		code = "G38.3"
	}
	cmd := fmt.Sprintf("%s %c%.3f F%.1f", code, "XYZ"[axis], travel, feed)
	if err := c.dispatch(t.ctx, t, generalProbe, cmd); err != nil {
		return start, err
	}
	raw, err := readJawProbe(t)
	if err != nil {
		return start, err
	}
	pt := workspace.Vec3(raw.Position)
	if raw.Contact != expectContact {
		if expectContact {
			return pt, errors.New("probe did not make contact within search distance")
		}
		return pt, errors.New("unexpected probe contact during descent")
	}
	dist := (pt[axis] - start[axis]) * math.Copysign(1, travel)
	if dist < -jawPositionTolerance || dist > math.Abs(travel)+jawPositionTolerance {
		return pt, errors.New("probe contact fell outside commanded travel")
	}
	for i := 0; i < 3; i++ {
		if i != axis && math.Abs(pt[i]-start[i]) > jawPositionTolerance {
			return pt, errors.New("probe deviated off commanded axis")
		}
	}
	return pt, c.probeStateAt(t, activeTool, tlo, pt, expectContact)
}
