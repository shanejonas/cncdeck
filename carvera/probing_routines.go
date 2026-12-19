package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"cncdeck/protocol"
	"cncdeck/workspace"
)

var generalProbeSyntax = regexp.MustCompile(`^(?:G38\.2 [XYZ]-?[0-9]{1,2}\.[0-9]{3} F[0-9]{1,3}(?:\.[0-9]{1,2})?|G38\.3 Z-[0-9]{1,3}\.[0-9]{3} F[0-9]{1,3}(?:\.[0-9]{1,2})?|G53 G0 Z-[0-9]{1,3}(?:\.[0-9]{1,3})?|G53 G1 (?:[XYZ]-?[0-9]{1,3}\.[0-9]{3}|X-?[0-9]{1,3}\.[0-9]{3} Y-?[0-9]{1,3}\.[0-9]{3}) F(?:120|300|600|900|1200)|G10 L2 P[1-6] X-?[0-9]{1,3}\.[0-9]{4} Y-?[0-9]{1,3}\.[0-9]{4} Z-?[0-9]{1,3}\.[0-9]{4} R-?[0-9]{1,3}(?:\.[0-9]{1,4})?|G5[4-9])$`)

// GeneralProbeSpec configures a composable general probing routine.
type GeneralProbeSpec struct {
	Routine            string          `json:"routine"`
	WCS                string          `json:"wcs,omitempty"`
	SetOrigin          bool            `json:"set_origin"`
	AutoStage          bool            `json:"auto_stage,omitempty"`
	StageTarget        string          `json:"stage_target,omitempty"`
	TargetWCSXYZMM     *workspace.Vec3 `json:"target_wcs_xyz_mm,omitempty"`
	ParkAfter          bool            `json:"park_after,omitempty"`
	Corner             string          `json:"corner,omitempty"`
	Axis               string          `json:"axis,omitempty"`
	Feature            string          `json:"feature,omitempty"`
	ExpectedDiameterMM float64         `json:"expected_diameter_mm,omitempty"`
	ExpectedWidthMM    float64         `json:"expected_width_mm,omitempty"`
	ExpectedLengthMM   float64         `json:"expected_length_mm,omitempty"`
	ProbeDepthMM       float64         `json:"probe_depth_mm,omitempty"`
	ClearanceMM        float64         `json:"clearance_mm,omitempty"`
	SearchDistanceMM   float64         `json:"search_distance_mm,omitempty"`
	FeedMMMin          float64         `json:"feed_mm_min,omitempty"`
	BallDiameterMM     float64         `json:"ball_diameter_mm,omitempty"`
	PlateThicknessMM   float64         `json:"plate_thickness_mm,omitempty"`
}

// ProbeWaypoint describes a planned positioning or probing target in machine coordinates.
type ProbeWaypoint struct {
	Label    string         `json:"label"`
	Kind     string         `json:"kind"` // "move" or "probe"
	Position workspace.Vec3 `json:"position_machine_mm"`
}

// GeneralProbeReview is the validated, expiring plan returned by ReviewGeneralProbe.
type GeneralProbeReview struct {
	ID               string           `json:"id,omitempty"`
	Expires          time.Time        `json:"expires_at"`
	Generation       uint64           `json:"generation"`
	Session          string           `json:"session,omitempty"`
	Epoch            uint64           `json:"-"`
	Spec             GeneralProbeSpec `json:"spec"`
	ActiveTool       int              `json:"active_tool"`
	TLO              float64          `json:"tlo_mm"`
	Start            workspace.Vec3   `json:"start_machine_mm"`
	AutoStaged       bool             `json:"auto_staged,omitempty"`
	TransitZ         *float64         `json:"transit_z_machine_mm,omitempty"`
	StagePosition    *workspace.Vec3  `json:"stage_position_machine_mm,omitempty"`
	StageNote        string           `json:"stage_note,omitempty"`
	Waypoints        []ProbeWaypoint  `json:"waypoints"`
	ExistingOrigin   workspace.Vec3   `json:"existing_origin_machine_mm,omitempty"`
	existingRotation float64
}

// ProbedWCSOrigin summarizes the latest completed general probe origin(s) for one WCS.
type ProbedWCSOrigin struct {
	WCS            string         `json:"wcs"`
	Origin         workspace.Vec3 `json:"origin_machine_mm"`
	ProbedAxes     [3]bool        `json:"probed_axes"`
	ProbeTLO       float64        `json:"probe_tlo_mm"`
	Routines       []string       `json:"routines,omitempty"`
	LastRecordID   string         `json:"last_record_id"`
	Generation     uint64         `json:"generation"`
	UpdatedAt      time.Time      `json:"updated_at"`
	CurrentSession bool           `json:"current_session"`
}

// GeneralProbeResult stores the completed measurement and any applied WCS offset.
type GeneralProbeResult struct {
	Plan          GeneralProbeReview `json:"plan"`
	Contacts      []workspace.Vec3   `json:"contacts_machine_mm"`
	SurfaceZ      *float64           `json:"surface_z_machine_mm,omitempty"`
	CornerXY      *[2]float64        `json:"corner_xy_machine_mm,omitempty"`
	CenterXY      *[2]float64        `json:"center_xy_machine_mm,omitempty"`
	CenterAxis    *float64           `json:"center_axis_machine_mm,omitempty"`
	DiameterMM    *float64           `json:"diameter_mm,omitempty"`
	WidthMM       *float64           `json:"width_mm,omitempty"`
	LengthMM      *float64           `json:"length_mm,omitempty"`
	SpanMM        *float64           `json:"span_mm,omitempty"`
	WCS           string             `json:"wcs,omitempty"`
	AppliedOrigin *workspace.Vec3    `json:"applied_origin_machine_mm,omitempty"`
}

func wcsNumber(wcs string) (int, bool) {
	switch wcs {
	case "G54":
		return 1, true
	case "G55":
		return 2, true
	case "G56":
		return 3, true
	case "G57":
		return 4, true
	case "G58":
		return 5, true
	case "G59":
		return 6, true
	default:
		return 0, false
	}
}

func cornerDirections(corner string) (dirX, dirY float64, ok bool) {
	switch corner {
	case "front_left":
		return 1, 1, true
	case "front_right":
		return -1, 1, true
	case "back_left":
		return 1, -1, true
	case "back_right":
		return -1, -1, true
	default:
		return 0, 0, false
	}
}

func normalizeGeneralProbeSpec(spec GeneralProbeSpec) (GeneralProbeSpec, error) {
	if spec.WCS == "" {
		spec.WCS = "G54"
	}
	if _, ok := wcsNumber(spec.WCS); !ok {
		return spec, errors.New("WCS must be G54 through G59")
	}
	if spec.ProbeDepthMM == 0 {
		spec.ProbeDepthMM = 4.0
	}
	if spec.ClearanceMM == 0 {
		spec.ClearanceMM = 5.0
	}
	if spec.SearchDistanceMM == 0 {
		spec.SearchDistanceMM = 15.0
	}
	if spec.FeedMMMin == 0 {
		spec.FeedMMMin = 60.0
	}
	if spec.BallDiameterMM == 0 {
		spec.BallDiameterMM = 2.0
	}
	if !finite(spec.ProbeDepthMM) || spec.ProbeDepthMM < 1 || spec.ProbeDepthMM > 30 {
		return spec, errors.New("probe depth must be 1–30 mm")
	}
	if !finite(spec.ClearanceMM) || spec.ClearanceMM < 1 || spec.ClearanceMM > 50 {
		return spec, errors.New("clearance must be 1–50 mm")
	}
	if !finite(spec.SearchDistanceMM) || spec.SearchDistanceMM < 1 || spec.SearchDistanceMM > 50 {
		return spec, errors.New("search distance must be 1–50 mm")
	}
	if !finite(spec.FeedMMMin) || spec.FeedMMMin < 10 || spec.FeedMMMin > 300 {
		return spec, errors.New("probe feed must be 10–300 mm/min")
	}
	if !finite(spec.BallDiameterMM) || spec.BallDiameterMM < 0.5 || spec.BallDiameterMM > 10 {
		return spec, errors.New("probe ball diameter must be 0.5–10 mm")
	}
	if !finite(spec.PlateThicknessMM) || spec.PlateThicknessMM < 0 || spec.PlateThicknessMM > 50 {
		return spec, errors.New("touchplate thickness must be 0–50 mm")
	}
	if spec.Routine != "z_surface" && spec.PlateThicknessMM != 0 {
		return spec, errors.New("touchplate thickness is only valid for Z surface probing")
	}
	switch spec.StageTarget {
	case "", "stock_top", "fixed_jaw_top", "vise_deck", "wcs_xyz":
	default:
		return spec, errors.New("stage target must be stock_top, fixed_jaw_top, vise_deck, or wcs_xyz")
	}
	if spec.TargetWCSXYZMM != nil {
		for _, v := range *spec.TargetWCSXYZMM {
			if !finite(v) || math.Abs(v) > 1000 {
				return spec, errors.New("target WCS coordinates must be finite numbers within ±1000 mm")
			}
		}
	}
	if spec.StageTarget == "wcs_xyz" && spec.TargetWCSXYZMM == nil {
		return spec, errors.New("target WCS coordinates are required when stage target is wcs_xyz")
	}
	switch spec.Routine {
	case "z_surface":
	case "xy_corner":
		if _, _, ok := cornerDirections(spec.Corner); !ok {
			return spec, errors.New("corner must be front_left, front_right, back_left, or back_right")
		}
	case "bore_center":
		if !finite(spec.ExpectedDiameterMM) || spec.ExpectedDiameterMM <= spec.BallDiameterMM || spec.ExpectedDiameterMM > 200 {
			return spec, errors.New("bore center requires an expected diameter greater than the probe ball diameter and at most 200 mm")
		}
		if spec.SearchDistanceMM < (spec.ExpectedDiameterMM-spec.BallDiameterMM)/2 {
			return spec, errors.New("search distance is too small to reach the expected bore wall from center")
		}
	case "boss_center":
		if spec.ExpectedWidthMM == 0 && spec.ExpectedLengthMM == 0 && spec.ExpectedDiameterMM > 0 {
			spec.ExpectedWidthMM = spec.ExpectedDiameterMM
			spec.ExpectedLengthMM = spec.ExpectedDiameterMM
		}
		if !(spec.AutoStage && spec.ExpectedWidthMM == 0 && spec.ExpectedLengthMM == 0) {
			if !finite(spec.ExpectedWidthMM) || !finite(spec.ExpectedLengthMM) ||
				spec.ExpectedWidthMM < 1 || spec.ExpectedWidthMM > 200 ||
				spec.ExpectedLengthMM < 1 || spec.ExpectedLengthMM > 200 {
				return spec, errors.New("boss center requires an expected width and length (or diameter) of 1–200 mm")
			}
		}
		if spec.SearchDistanceMM <= spec.ClearanceMM {
			return spec, errors.New("search distance must exceed clearance to reach outside boss faces")
		}
	case "web_pocket":
		if spec.Axis != "X" && spec.Axis != "Y" {
			return spec, errors.New("web/pocket probing requires axis X or Y")
		}
		if spec.Feature != "web" && spec.Feature != "pocket" {
			return spec, errors.New("web/pocket probing requires feature web or pocket")
		}
		if !finite(spec.ExpectedDiameterMM) || spec.ExpectedDiameterMM < 1 || spec.ExpectedDiameterMM > 200 {
			return spec, errors.New("web/pocket probing requires an expected span of 1–200 mm")
		}
		if spec.Feature == "pocket" {
			if spec.ExpectedDiameterMM <= spec.BallDiameterMM {
				return spec, errors.New("pocket expected span must exceed the probe ball diameter")
			}
			if spec.SearchDistanceMM < (spec.ExpectedDiameterMM-spec.BallDiameterMM)/2 {
				return spec, errors.New("search distance is too small to reach pocket walls from center")
			}
		} else if spec.SearchDistanceMM <= spec.ClearanceMM {
			return spec, errors.New("search distance must exceed clearance to reach outside web faces")
		}
	default:
		return spec, errors.New("routine must be z_surface, xy_corner, bore_center, boss_center, or web_pocket")
	}
	return spec, nil
}

func planGeneralProbeWaypoints(spec GeneralProbeSpec, start workspace.Vec3) []ProbeWaypoint {
	radius := spec.BallDiameterMM / 2
	search := spec.SearchDistanceMM
	depth := spec.ProbeDepthMM
	clearance := spec.ClearanceMM

	at := func(x, y, z float64) workspace.Vec3 { return workspace.Vec3{x, y, z} }
	var wps []ProbeWaypoint
	wps = append(wps, ProbeWaypoint{Label: "start", Kind: "move", Position: start})

	switch spec.Routine {
	case "z_surface":
		wps = append(wps,
			ProbeWaypoint{Label: "probe -Z surface", Kind: "probe", Position: at(start[0], start[1], start[2]-search)},
			ProbeWaypoint{Label: "retract Z clearance", Kind: "move", Position: at(start[0], start[1], start[2]+clearance)},
		)
	case "xy_corner":
		dirX, dirY, _ := cornerDirections(spec.Corner)
		step := search * 0.75
		xOut := start[0] - dirX*step
		yOut := start[1] - dirY*step
		safeZ := start[2] + clearance
		lowZ := start[2] - search - depth
		wps = append(wps,
			ProbeWaypoint{Label: "probe -Z top", Kind: "probe", Position: at(start[0], start[1], start[2]-search)},
			ProbeWaypoint{Label: "retract Z clearance", Kind: "move", Position: at(start[0], start[1], safeZ)},
			ProbeWaypoint{Label: "approach X outside", Kind: "move", Position: at(xOut, start[1], safeZ)},
			ProbeWaypoint{Label: "descend X side", Kind: "probe", Position: at(xOut, start[1], lowZ)},
			ProbeWaypoint{Label: "probe X face", Kind: "probe", Position: at(xOut+dirX*search, start[1], lowZ)},
			ProbeWaypoint{Label: "approach Y outside", Kind: "move", Position: at(start[0], yOut, safeZ)},
			ProbeWaypoint{Label: "descend Y side", Kind: "probe", Position: at(start[0], yOut, lowZ)},
			ProbeWaypoint{Label: "probe Y face", Kind: "probe", Position: at(start[0], yOut+dirY*search, lowZ)},
		)
	case "bore_center":
		wps = append(wps,
			ProbeWaypoint{Label: "probe -X wall", Kind: "probe", Position: at(start[0]-search, start[1], start[2])},
			ProbeWaypoint{Label: "probe +X wall", Kind: "probe", Position: at(start[0]+search, start[1], start[2])},
			ProbeWaypoint{Label: "probe -Y wall", Kind: "probe", Position: at(start[0], start[1]-search, start[2])},
			ProbeWaypoint{Label: "probe +Y wall", Kind: "probe", Position: at(start[0], start[1]+search, start[2])},
			ProbeWaypoint{Label: "retract Z clearance", Kind: "move", Position: at(start[0], start[1], start[2]+clearance)},
		)
	case "boss_center":
		offX := spec.ExpectedWidthMM/2 + radius + clearance
		offY := spec.ExpectedLengthMM/2 + radius + clearance
		safeZ := start[2] + clearance
		lowZ := start[2] - search - depth
		wps = append(wps,
			ProbeWaypoint{Label: "probe -Z top", Kind: "probe", Position: at(start[0], start[1], start[2]-search)},
			ProbeWaypoint{Label: "retract Z clearance", Kind: "move", Position: at(start[0], start[1], safeZ)},
			ProbeWaypoint{Label: "approach -X side", Kind: "move", Position: at(start[0]-offX, start[1], safeZ)},
			ProbeWaypoint{Label: "descend -X side", Kind: "probe", Position: at(start[0]-offX, start[1], lowZ)},
			ProbeWaypoint{Label: "probe -X face", Kind: "probe", Position: at(start[0]-offX+search, start[1], lowZ)},
			ProbeWaypoint{Label: "approach +X side", Kind: "move", Position: at(start[0]+offX, start[1], safeZ)},
			ProbeWaypoint{Label: "descend +X side", Kind: "probe", Position: at(start[0]+offX, start[1], lowZ)},
			ProbeWaypoint{Label: "probe +X face", Kind: "probe", Position: at(start[0]+offX-search, start[1], lowZ)},
			ProbeWaypoint{Label: "approach -Y side", Kind: "move", Position: at(start[0], start[1]-offY, safeZ)},
			ProbeWaypoint{Label: "descend -Y side", Kind: "probe", Position: at(start[0], start[1]-offY, lowZ)},
			ProbeWaypoint{Label: "probe -Y face", Kind: "probe", Position: at(start[0], start[1]-offY+search, lowZ)},
			ProbeWaypoint{Label: "approach +Y side", Kind: "move", Position: at(start[0], start[1]+offY, safeZ)},
			ProbeWaypoint{Label: "descend +Y side", Kind: "probe", Position: at(start[0], start[1]+offY, lowZ)},
			ProbeWaypoint{Label: "probe +Y face", Kind: "probe", Position: at(start[0], start[1]+offY-search, lowZ)},
		)
	case "web_pocket":
		axisIdx := 0
		if spec.Axis == "Y" {
			axisIdx = 1
		}
		if spec.Feature == "pocket" {
			negPt, posPt := start, start
			negPt[axisIdx] -= search
			posPt[axisIdx] += search
			wps = append(wps,
				ProbeWaypoint{Label: "probe -" + spec.Axis + " wall", Kind: "probe", Position: negPt},
				ProbeWaypoint{Label: "probe +" + spec.Axis + " wall", Kind: "probe", Position: posPt},
				ProbeWaypoint{Label: "retract Z clearance", Kind: "move", Position: at(start[0], start[1], start[2]+clearance)},
			)
		} else {
			off := spec.ExpectedDiameterMM/2 + radius + clearance
			safeZ := start[2] + clearance
			lowZ := start[2] - search - depth
			negApp, posApp := start, start
			negApp[axisIdx] -= off
			negApp[2] = safeZ
			posApp[axisIdx] += off
			posApp[2] = safeZ
			negLow, posLow := negApp, posApp
			negLow[2] = lowZ
			posLow[2] = lowZ
			negEnd, posEnd := negLow, posLow
			negEnd[axisIdx] += search
			posEnd[axisIdx] -= search
			wps = append(wps,
				ProbeWaypoint{Label: "probe -Z top", Kind: "probe", Position: at(start[0], start[1], start[2]-search)},
				ProbeWaypoint{Label: "retract Z clearance", Kind: "move", Position: at(start[0], start[1], safeZ)},
				ProbeWaypoint{Label: "approach -" + spec.Axis + " face", Kind: "move", Position: negApp},
				ProbeWaypoint{Label: "descend -" + spec.Axis + " face", Kind: "probe", Position: negLow},
				ProbeWaypoint{Label: "probe -" + spec.Axis + " face", Kind: "probe", Position: negEnd},
				ProbeWaypoint{Label: "approach +" + spec.Axis + " face", Kind: "move", Position: posApp},
				ProbeWaypoint{Label: "descend +" + spec.Axis + " face", Kind: "probe", Position: posLow},
				ProbeWaypoint{Label: "probe +" + spec.Axis + " face", Kind: "probe", Position: posEnd},
			)
		}
	}
	if spec.ParkAfter && len(wps) > 0 {
		last := wps[len(wps)-1].Position
		wps = append(wps, ProbeWaypoint{Label: "park clearance Z", Kind: "move", Position: at(last[0], last[1], -2.0)})
	}
	return wps
}

// ReviewGeneralProbe validates live machine readiness, checks planned waypoints
// against profile travel limits when a profile exists, and issues a 2-minute
// expiring review ID required by RunGeneralProbe.
func (c *Controller) ReviewGeneralProbe(ctx context.Context, spec GeneralProbeSpec) (GeneralProbeReview, error) {
	if err := c.authorize(generalProbe); err != nil {
		return GeneralProbeReview{}, err
	}
	spec, err := normalizeGeneralProbeSpec(spec)
	if err != nil {
		return GeneralProbeReview{}, err
	}
	if err := c.acquire(); err != nil {
		return GeneralProbeReview{}, err
	}
	defer c.release()

	review, err := c.inspectGeneralProbe(ctx, spec)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generalProbePreview = nil
	if err != nil {
		return review, err
	}
	review.ID = newID()
	review.Expires = time.Now().Add(2 * time.Minute)
	saved := review
	saved.Waypoints = slices.Clone(review.Waypoints)
	c.generalProbePreview = &saved
	return review, nil
}

func (c *Controller) inspectGeneralProbe(ctx context.Context, spec GeneralProbeSpec) (GeneralProbeReview, error) {
	review := GeneralProbeReview{Spec: spec, Epoch: c.haltEpoch.Load()}
	t, err := c.inspectTools(ctx)
	if err != nil {
		return review, err
	}
	r := t.Status.Report
	if r == nil || !t.Status.Connected || t.Status.Stale || r.State != "Idle" || len(r.Machine) < 3 {
		return review, errors.New("wait for fresh Idle status with machine XYZ coordinates")
	}
	if len(r.Spindle) == 0 || r.Spindle[0] != 0 {
		return review, errors.New("spindle must be stopped before probing")
	}
	if len(r.Feed) < 3 || r.Feed[2] != 100 {
		return review, errors.New("set feed override to 100% before probing")
	}
	if t.Units != "mm" || !slices.Contains(t.Modal, "G90") || !slices.Contains(t.Modal, "G94") {
		return review, errors.New("probing requires millimeters (G21), absolute mode (G90), and feed-per-minute (G94)")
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
		return review, errors.New("home XYZ before probing")
	}
	if t.ActiveTool == nil || t.TargetTool == nil || (*t.TargetTool != -1 && *t.TargetTool != *t.ActiveTool) {
		return review, errors.New("active tool state is incomplete or a tool change is pending")
	}
	if t.TLOConsistent == nil || !*t.TLOConsistent || t.CoordinateTLO == nil {
		return review, errors.New("tool length offset reports disagree or are unavailable")
	}
	activeTool := *t.ActiveTool
	if spec.Routine == "z_surface" {
		if activeTool != 999990 && activeTool != 0 {
			return review, errors.New("z_surface requires active tool T999990 (3D probe) or T0 (wired touchplate)")
		}
	} else if activeTool != 999990 {
		return review, fmt.Errorf("%s requires active tool T999990 (3D probe)", spec.Routine)
	}
	if wcsOff := t.Offsets[spec.WCS]; len(wcsOff) >= 3 {
		review.ExistingOrigin = workspace.Vec3{wcsOff[0], wcsOff[1], wcsOff[2]}
	} else if spec.SetOrigin || (spec.AutoStage && (spec.StageTarget == "wcs_xyz" || spec.TargetWCSXYZMM != nil)) {
		return review, fmt.Errorf("%s offset is unavailable in $# report", spec.WCS)
	}
	review.existingRotation = t.Rotations[spec.WCS]

	review.Generation = t.Status.Generation
	review.Session = c.machiningSession
	review.ActiveTool = activeTool
	review.TLO = *t.CoordinateTLO
	review.Start = workspace.Vec3(r.Machine[:3])

	var profilePtr *MachineProfile
	if profile, err := c.profileFor(t.Identity); err == nil {
		pCopy := profile
		profilePtr = &pCopy
	}

	probeOrigin := review.Start
	var stageWaypoints []ProbeWaypoint
	if spec.AutoStage {
		stagePos, transitZ, note, err := c.planGeneralProbeAutoStage(&spec, review.Start, review.TLO, profilePtr, review.ExistingOrigin, review.existingRotation)
		if err != nil {
			return review, err
		}
		review.Spec = spec
		review.AutoStaged = true
		tz := transitZ
		sp := stagePos
		review.TransitZ = &tz
		review.StagePosition = &sp
		review.StageNote = note
		stageWaypoints = append(stageWaypoints,
			ProbeWaypoint{Label: "retract clearance Z", Kind: "move", Position: workspace.Vec3{review.Start[0], review.Start[1], transitZ}},
			ProbeWaypoint{Label: "transit XY to stage", Kind: "move", Position: workspace.Vec3{stagePos[0], stagePos[1], transitZ}},
			ProbeWaypoint{Label: "protected Z descent to stage", Kind: "probe", Position: stagePos},
		)
		probeOrigin = stagePos
	}
	review.Waypoints = append(stageWaypoints, planGeneralProbeWaypoints(spec, probeOrigin)...)

	if err := checkTravelPoints(profilePtr, review.Waypoints); err != nil {
		return review, err
	}

	end, err := c.Refresh(ctx)
	if err != nil {
		return review, err
	}
	if end.Generation != review.Generation || end.Report == nil || end.Report.State != "Idle" ||
		!slices.Equal(end.Report.Machine, r.Machine) || !slices.Equal(end.Report.Tool, r.Tool) {
		return review, errors.New("machine state changed during probe review")
	}
	return review, nil
}

// RunGeneralProbe executes a previously reviewed probing routine after
// re-verifying generation, halt epoch, tool, and starting position.
func (c *Controller) RunGeneralProbe(ctx context.Context, reviewID string, confirmed bool) (Record, error) {
	if err := c.authorize(generalProbe); err != nil {
		return Record{}, err
	}
	if !confirmed || reviewID == "" {
		return Record{}, errors.New("review and confirm the probe routine before running")
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()

	c.mu.Lock()
	p := c.generalProbePreview
	c.generalProbePreview = nil
	if p == nil || p.ID != reviewID || time.Now().After(p.Expires) {
		c.mu.Unlock()
		return Record{}, errors.New("review a fresh probe routine before running")
	}
	c.jawRunning = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.jawRunning = false; c.mu.Unlock() }()

	current, err := c.inspectGeneralProbe(ctx, p.Spec)
	if err != nil {
		return Record{}, err
	}
	if current.Generation != p.Generation || current.Epoch != p.Epoch ||
		current.ActiveTool != p.ActiveTool || math.Abs(current.TLO-p.TLO) > 0.002 ||
		!nearVec3(current.Start, p.Start, jawPositionTolerance) || time.Now().After(p.Expires) {
		return Record{}, errors.New("machine state changed; review the probe routine again")
	}

	res := GeneralProbeResult{Plan: *p, Contacts: []workspace.Vec3{}}
	rec, err := c.beginMachiningRecord(reviewID, "general-probe", "probe "+p.Spec.Routine, res)
	if err != nil {
		return Record{}, err
	}
	c.SupersedePendingProposals(func(prop Proposal) bool {
		if prop.Kind != "general_probe" && prop.Kind != "run_general_probe" {
			return false
		}
		if len(prop.Payload) == 0 {
			return false
		}
		var req struct {
			ReviewID string `json:"review_id"`
			ID       string `json:"id"`
		}
		if json.Unmarshal(prop.Payload, &req) != nil {
			return false
		}
		pid := strings.TrimSpace(req.ReviewID)
		if pid == "" {
			pid = strings.TrimSpace(req.ID)
		}
		return pid == reviewID
	}, "Superseded by direct probe execution.", rec.ID)

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	var plannedOrigin *workspace.Vec3
	err = c.session.transaction(runCtx, func(t *transaction) error {
		c.trackHalt(t)
		t.pollWhileWaiting = func() error { return c.dispatch(t.ctx, t, queryStatus, "") }
		if t.generation != p.Generation || t.haltEpoch != p.Epoch {
			return ErrDisconnected
		}
		if err := c.generalProbeAt(t, *p, p.Start, false); err != nil {
			return err
		}
		execPlan := *p
		if p.AutoStaged && p.StagePosition != nil {
			transitZ := p.Start[2]
			if p.TransitZ != nil {
				transitZ = *p.TransitZ
			}
			if err := c.execAutoStageTransit(t, p.ActiveTool, p.TLO, p.Start, *p.StagePosition, transitZ); err != nil {
				return err
			}
			execPlan.Start = *p.StagePosition
		}
		var origin *workspace.Vec3
		var runErr error
		switch execPlan.Spec.Routine {
		case "z_surface":
			origin, runErr = c.execZSurface(t, execPlan, &res)
		case "xy_corner":
			origin, runErr = c.execXYCorner(t, execPlan, &res)
		case "bore_center":
			origin, runErr = c.execBoreCenter(t, execPlan, &res)
		case "boss_center":
			origin, runErr = c.execBossCenter(t, execPlan, &res)
		case "web_pocket":
			origin, runErr = c.execWebPocket(t, execPlan, &res)
		default:
			return errors.New("unknown probe routine")
		}
		if runErr != nil {
			return runErr
		}
		if p.Spec.SetOrigin && origin != nil {
			wcsNum, ok := wcsNumber(p.Spec.WCS)
			if !ok {
				return errors.New("invalid WCS")
			}
			var cmd string
			if math.Abs(p.existingRotation) < 0.0005 {
				cmd = fmt.Sprintf("G10 L2 P%d X%.4f Y%.4f Z%.4f R0", wcsNum, origin[0], origin[1], origin[2])
			} else {
				cmd = fmt.Sprintf("G10 L2 P%d X%.4f Y%.4f Z%.4f R%.4f", wcsNum, origin[0], origin[1], origin[2], p.existingRotation)
			}
			if err := c.ack(t, generalProbe, cmd); err != nil {
				return err
			}
			if err := c.ack(t, generalProbe, p.Spec.WCS); err != nil {
				return err
			}
			plannedOrigin = origin
		}
		if p.Spec.ParkAfter {
			if err := c.ack(t, generalProbe, "G53 G0 Z-2"); err != nil {
				return fmt.Errorf("park clearance Z: %w", err)
			}
			if err := c.ack(t, jawWait, ""); err != nil {
				return fmt.Errorf("park clearance wait: %w", err)
			}
		}
		return nil
	})

	if err == nil && plannedOrigin != nil {
		check, checkErr := c.inspectTools(ctx)
		switch {
		case checkErr != nil:
			err = checkErr
		case check.Status.Generation != p.Generation:
			err = ErrDisconnected
		case check.CoordinateSystem != p.Spec.WCS:
			err = fmt.Errorf("machine did not select %s", p.Spec.WCS)
		default:
			err = verifyWCS(check, p.Spec.WCS, *plannedOrigin, p.existingRotation)
		}
		if err == nil {
			res.WCS = p.Spec.WCS
			res.AppliedOrigin = plannedOrigin
			c.setActiveWCS(p.Spec.WCS)
		}
	}

	return c.finishMachiningRecord(rec, err, res)
}

func nearVec3(a, b workspace.Vec3, tol float64) bool {
	for i := 0; i < 3; i++ {
		if math.Abs(a[i]-b[i]) > tol {
			return false
		}
	}
	return true
}

func verifyWCS(t ToolInspection, wcs string, want workspace.Vec3, wantRotation float64) error {
	got := t.Offsets[wcs]
	rotation, hasRotation := t.Rotations[wcs]
	if len(got) < 3 || !hasRotation || math.Abs(rotation-wantRotation) > 0.001 {
		return fmt.Errorf("%s offset or rotation is unavailable", wcs)
	}
	for i, x := range want {
		if math.Abs(got[i]-x) > 0.002 {
			return fmt.Errorf("machine %s offset differs from the measured origin", wcs)
		}
	}
	return nil
}

func generalProbeAxes(spec GeneralProbeSpec) [3]bool {
	switch spec.Routine {
	case "z_surface", "surface_map_max_z":
		return [3]bool{false, false, true}
	case "xy_corner", "boss_center":
		return [3]bool{true, true, true}
	case "bore_center":
		return [3]bool{true, true, false}
	case "web_pocket":
		if spec.Axis == "Y" {
			return [3]bool{false, true, false}
		}
		return [3]bool{true, false, false}
	default:
		return [3]bool{true, true, true}
	}
}

func (c *Controller) generalProbeSessionMatches(res GeneralProbeResult, generation uint64) bool {
	if generation == 0 || res.Plan.Generation != generation {
		return false
	}
	return res.Plan.Session == "" || res.Plan.Session == c.machiningSession
}

type parsedGeneralProbe struct {
	rec Record
	res GeneralProbeResult
}

func (c *Controller) loadCompletedGeneralProbes() ([]parsedGeneralProbe, error) {
	c.mu.Lock()
	rows, err := c.store.list("general-probe")
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var out []parsedGeneralProbe
	for _, row := range rows {
		if row.State != "completed" {
			continue
		}
		var res GeneralProbeResult
		if json.Unmarshal(row.Result, &res) != nil || res.WCS == "" || res.AppliedOrigin == nil {
			continue
		}
		if _, ok := wcsNumber(res.WCS); !ok {
			continue
		}
		out = append(out, parsedGeneralProbe{rec: row, res: res})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].rec.CreatedAt.Equal(out[j].rec.CreatedAt) {
			return out[i].rec.CreatedAt.Before(out[j].rec.CreatedAt)
		}
		if !out[i].rec.UpdatedAt.Equal(out[j].rec.UpdatedAt) {
			return out[i].rec.UpdatedAt.Before(out[j].rec.UpdatedAt)
		}
		return out[i].rec.ID < out[j].rec.ID
	})
	return out, nil
}

func mergeProbedOrigin(dst *ProbedWCSOrigin, item parsedGeneralProbe, currentSession bool) {
	axes := generalProbeAxes(item.res.Plan.Spec)
	if dst.LastRecordID == "" {
		*dst = ProbedWCSOrigin{
			WCS:            item.res.WCS,
			Origin:         *item.res.AppliedOrigin,
			ProbedAxes:     axes,
			ProbeTLO:       item.res.Plan.TLO,
			Routines:       []string{item.res.Plan.Spec.Routine},
			LastRecordID:   item.rec.ID,
			Generation:     item.res.Plan.Generation,
			UpdatedAt:      item.rec.UpdatedAt,
			CurrentSession: currentSession,
		}
		return
	}
	for i := 0; i < 3; i++ {
		if axes[i] {
			dst.Origin[i] = item.res.AppliedOrigin[i]
			dst.ProbedAxes[i] = true
		} else if !dst.ProbedAxes[i] {
			dst.Origin[i] = item.res.AppliedOrigin[i]
		}
	}
	if axes[2] {
		dst.ProbeTLO = item.res.Plan.TLO
	}
	if item.res.Plan.Spec.Routine != "" && !slices.Contains(dst.Routines, item.res.Plan.Spec.Routine) {
		dst.Routines = append(dst.Routines, item.res.Plan.Spec.Routine)
	}
	dst.LastRecordID = item.rec.ID
	dst.Generation = item.res.Plan.Generation
	dst.UpdatedAt = item.rec.UpdatedAt
	dst.CurrentSession = currentSession
}

// liveOriginFromReport recovers the active WCS origin in machine coordinates
// from a live status report, accounting for the report's active WCS rotation
// angle R (rotZ(R) * WPos + Origin = MPos) and optionally subtracting tool
// length offset from Z when includeTLO is true.
func liveOriginFromReport(r *protocol.Report, includeTLO bool) (workspace.Vec3, bool) {
	if r == nil || len(r.Machine) < 3 || len(r.Work) < 3 {
		return workspace.Vec3{}, false
	}
	rotDeg := 0.0
	if rawR := strings.TrimSpace(r.Fields["R"]); rawR != "" {
		if parsed, err := strconv.ParseFloat(rawR, 64); err == nil && finite(parsed) {
			rotDeg = parsed
		}
	}
	rad := rotDeg * math.Pi / 180.0
	cosR, sinR := math.Cos(rad), math.Sin(rad)
	wx, wy := r.Work[0], r.Work[1]
	origin := workspace.Vec3{
		r.Machine[0] - (cosR*wx - sinR*wy),
		r.Machine[1] - (sinR*wx + cosR*wy),
		r.Machine[2] - r.Work[2],
	}
	if includeTLO {
		if len(r.Tool) < 2 || !finite(r.Tool[1]) {
			return workspace.Vec3{}, false
		}
		origin[2] -= r.Tool[1]
	}
	return origin, true
}

func (c *Controller) probedOriginMatchesLiveStatus(po ProbedWCSOrigin) bool {
	if po.LastRecordID == "" || (!po.ProbedAxes[0] && !po.ProbedAxes[1] && !po.ProbedAxes[2]) {
		return false
	}
	activeWCS := c.ActiveWCS()
	if activeWCS != "" && po.WCS != activeWCS {
		return false
	}
	status := c.session.snapshot()
	if !status.Connected || status.Report == nil || len(status.Report.Machine) < 3 || len(status.Report.Work) < 3 {
		return false
	}
	live, ok := liveOriginFromReport(status.Report, false)
	if !ok {
		return false
	}
	if len(status.Report.Tool) >= 2 && finite(status.Report.Tool[1]) {
		live[2] -= status.Report.Tool[1]
	} else if po.ProbedAxes[2] {
		return false
	}
	for i := 0; i < 3; i++ {
		if po.ProbedAxes[i] && math.Abs(live[i]-po.Origin[i]) > 0.01 {
			return false
		}
	}
	return true
}

// probedOriginsForGeneration returns completed general-probe WCS origins from
// the current controller session and specified connection generation (or a
// recent persisted probe verified against the live machine's active WCS offset
// after a daemon restart).
func (c *Controller) probedOriginsForGeneration(generation uint64) (map[string]ProbedWCSOrigin, error) {
	items, err := c.loadCompletedGeneralProbes()
	if err != nil {
		return nil, err
	}
	out := map[string]ProbedWCSOrigin{}
	latestAny := map[string]ProbedWCSOrigin{}
	for _, item := range items {
		anyCur, exists := latestAny[item.res.WCS]
		if exists && anyCur.Generation != item.res.Plan.Generation {
			anyCur = ProbedWCSOrigin{}
		}
		mergeProbedOrigin(&anyCur, item, false)
		latestAny[item.res.WCS] = anyCur

		if !c.generalProbeSessionMatches(item.res, generation) {
			continue
		}
		cur := out[item.res.WCS]
		mergeProbedOrigin(&cur, item, true)
		out[item.res.WCS] = cur
	}
	for wcs, cand := range latestAny {
		if _, has := out[wcs]; !has && c.probedOriginMatchesLiveStatus(cand) {
			cand.CurrentSession = true
			out[wcs] = cand
		}
	}
	return out, nil
}

// ProbedOrigins returns a map of WCS (G54–G59) to its latest completed
// general-probe origin summary for display in setup and run views.
func (c *Controller) ProbedOrigins() (map[string]ProbedWCSOrigin, error) {
	items, err := c.loadCompletedGeneralProbes()
	if err != nil {
		return nil, err
	}
	status := c.session.snapshot()
	liveGen := uint64(0)
	if status.Connected {
		liveGen = status.Generation
	}
	out := map[string]ProbedWCSOrigin{}
	for _, item := range items {
		isCurrent := liveGen != 0 && c.generalProbeSessionMatches(item.res, liveGen)
		cur, exists := out[item.res.WCS]
		if exists && cur.Generation != item.res.Plan.Generation {
			// A newer connection generation supersedes older probe results for this WCS.
			cur = ProbedWCSOrigin{}
		}
		mergeProbedOrigin(&cur, item, isCurrent)
		out[item.res.WCS] = cur
	}
	for wcs, cur := range out {
		if !cur.CurrentSession && c.probedOriginMatchesLiveStatus(cur) {
			cur.CurrentSession = true
			out[wcs] = cur
		}
	}
	return out, nil
}

func (c *Controller) generalProbeAt(t *transaction, review GeneralProbeReview, want workspace.Vec3, permitContact bool) error {
	if err := c.fresh(t); err != nil {
		return err
	}
	r := c.session.snapshot().Report
	if r == nil || len(r.Tool) < 3 || int(r.Tool[0]) != review.ActiveTool ||
		(int(r.Tool[2]) != -1 && int(r.Tool[2]) != review.ActiveTool) ||
		math.Abs(r.Tool[1]-review.TLO) > 0.002 ||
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

func (c *Controller) generalProbeMove(t *transaction, review GeneralProbeReview, dest workspace.Vec3, mode string) error {
	var cmd string
	switch mode {
	case "x":
		cmd = fmt.Sprintf("G53 G1 X%.3f F300", dest[0])
	case "y":
		cmd = fmt.Sprintf("G53 G1 Y%.3f F300", dest[1])
	case "xy":
		cmd = fmt.Sprintf("G53 G1 X%.3f Y%.3f F300", dest[0], dest[1])
	case "z":
		cmd = fmt.Sprintf("G53 G1 Z%.3f F120", dest[2])
	default:
		return errors.New("unknown probe move mode")
	}
	if err := c.ack(t, generalProbe, cmd); err != nil {
		return err
	}
	if err := c.ack(t, jawWait, ""); err != nil {
		return err
	}
	return c.generalProbeAt(t, review, dest, false)
}

func (c *Controller) generalProbeSeek(t *transaction, review GeneralProbeReview, start workspace.Vec3, axis int, travel float64, expectContact bool) (workspace.Vec3, error) {
	code := "G38.2"
	if !expectContact {
		code = "G38.3"
	}
	cmd := fmt.Sprintf("%s %c%.3f F%.1f", code, "XYZ"[axis], travel, review.Spec.FeedMMMin)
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
	return pt, c.generalProbeAt(t, review, pt, expectContact)
}

func (c *Controller) execZSurface(t *transaction, p GeneralProbeReview, res *GeneralProbeResult) (*workspace.Vec3, error) {
	hit, err := c.generalProbeSeek(t, p, p.Start, 2, -p.Spec.SearchDistanceMM, true)
	if err != nil {
		return nil, err
	}
	res.Contacts = append(res.Contacts, hit)
	retract := workspace.Vec3{hit[0], hit[1], hit[2] + p.Spec.ClearanceMM}
	if err := c.generalProbeMove(t, p, retract, "z"); err != nil {
		return nil, err
	}
	surfaceZ := hit[2] - p.Spec.PlateThicknessMM
	res.SurfaceZ = &surfaceZ
	origin := p.ExistingOrigin
	origin[2] = surfaceZ - p.TLO
	return &origin, nil
}

func (c *Controller) execXYCorner(t *transaction, p GeneralProbeReview, res *GeneralProbeResult) (*workspace.Vec3, error) {
	dirX, dirY, _ := cornerDirections(p.Spec.Corner)
	radius := p.Spec.BallDiameterMM / 2
	search := p.Spec.SearchDistanceMM
	step := search * 0.75

	topHit, err := c.generalProbeSeek(t, p, p.Start, 2, -search, true)
	if err != nil {
		return nil, fmt.Errorf("top Z: %w", err)
	}
	res.Contacts = append(res.Contacts, topHit)
	safeZ := topHit[2] + p.Spec.ClearanceMM
	sideZ := topHit[2] - p.Spec.ProbeDepthMM
	drop := safeZ - sideZ

	aboveStart := workspace.Vec3{p.Start[0], p.Start[1], safeZ}
	if err := c.generalProbeMove(t, p, aboveStart, "z"); err != nil {
		return nil, err
	}

	// X face
	xApp := workspace.Vec3{p.Start[0] - dirX*step, p.Start[1], safeZ}
	if err := c.generalProbeMove(t, p, xApp, "xy"); err != nil {
		return nil, err
	}
	xStart, err := c.generalProbeSeek(t, p, xApp, 2, -drop, false)
	if err != nil {
		return nil, fmt.Errorf("X side descent: %w", err)
	}
	xHit, err := c.generalProbeSeek(t, p, xStart, 0, dirX*search, true)
	if err != nil {
		return nil, fmt.Errorf("X face: %w", err)
	}
	res.Contacts = append(res.Contacts, xHit)
	edgeX := xHit[0] + dirX*radius
	if err := c.generalProbeMove(t, p, xStart, "x"); err != nil {
		return nil, err
	}
	if err := c.generalProbeMove(t, p, xApp, "z"); err != nil {
		return nil, err
	}

	// Y face
	yApp := workspace.Vec3{p.Start[0], p.Start[1] - dirY*step, safeZ}
	if err := c.generalProbeMove(t, p, yApp, "xy"); err != nil {
		return nil, err
	}
	yStart, err := c.generalProbeSeek(t, p, yApp, 2, -drop, false)
	if err != nil {
		return nil, fmt.Errorf("Y side descent: %w", err)
	}
	yHit, err := c.generalProbeSeek(t, p, yStart, 1, dirY*search, true)
	if err != nil {
		return nil, fmt.Errorf("Y face: %w", err)
	}
	res.Contacts = append(res.Contacts, yHit)
	edgeY := yHit[1] + dirY*radius
	if err := c.generalProbeMove(t, p, yStart, "y"); err != nil {
		return nil, err
	}
	if err := c.generalProbeMove(t, p, yApp, "z"); err != nil {
		return nil, err
	}

	cornerPt := workspace.Vec3{edgeX, edgeY, safeZ}
	if err := c.generalProbeMove(t, p, cornerPt, "xy"); err != nil {
		return nil, err
	}

	topZ := topHit[2]
	res.SurfaceZ = &topZ
	corner := [2]float64{edgeX, edgeY}
	res.CornerXY = &corner
	origin := workspace.Vec3{edgeX, edgeY, topZ - p.TLO}
	return &origin, nil
}

func (c *Controller) execBoreCenter(t *transaction, p GeneralProbeReview, res *GeneralProbeResult) (*workspace.Vec3, error) {
	radius := p.Spec.BallDiameterMM / 2
	search := p.Spec.SearchDistanceMM

	hitNegX, err := c.generalProbeSeek(t, p, p.Start, 0, -search, true)
	if err != nil {
		return nil, fmt.Errorf("-X wall: %w", err)
	}
	res.Contacts = append(res.Contacts, hitNegX)
	if err := c.generalProbeMove(t, p, p.Start, "x"); err != nil {
		return nil, err
	}
	hitPosX, err := c.generalProbeSeek(t, p, p.Start, 0, search, true)
	if err != nil {
		return nil, fmt.Errorf("+X wall: %w", err)
	}
	res.Contacts = append(res.Contacts, hitPosX)

	centerX := (hitNegX[0] + hitPosX[0]) / 2
	midX := workspace.Vec3{centerX, p.Start[1], p.Start[2]}
	if err := c.generalProbeMove(t, p, midX, "x"); err != nil {
		return nil, err
	}

	hitNegY, err := c.generalProbeSeek(t, p, midX, 1, -search, true)
	if err != nil {
		return nil, fmt.Errorf("-Y wall: %w", err)
	}
	res.Contacts = append(res.Contacts, hitNegY)
	if err := c.generalProbeMove(t, p, midX, "y"); err != nil {
		return nil, err
	}
	hitPosY, err := c.generalProbeSeek(t, p, midX, 1, search, true)
	if err != nil {
		return nil, fmt.Errorf("+Y wall: %w", err)
	}
	res.Contacts = append(res.Contacts, hitPosY)

	centerY := (hitNegY[1] + hitPosY[1]) / 2
	diameter := (hitPosY[1] - hitNegY[1]) + 2*radius
	if diameter <= 0 {
		return nil, errors.New("bore contacts produced a non-positive diameter")
	}

	centerAtDepth := workspace.Vec3{centerX, centerY, p.Start[2]}
	if err := c.generalProbeMove(t, p, centerAtDepth, "y"); err != nil {
		return nil, err
	}
	retract := workspace.Vec3{centerX, centerY, p.Start[2] + p.Spec.ClearanceMM}
	if err := c.generalProbeMove(t, p, retract, "z"); err != nil {
		return nil, err
	}

	center := [2]float64{centerX, centerY}
	res.CenterXY = &center
	res.DiameterMM = &diameter
	origin := p.ExistingOrigin
	origin[0], origin[1] = centerX, centerY
	return &origin, nil
}

func (c *Controller) execBossCenter(t *transaction, p GeneralProbeReview, res *GeneralProbeResult) (*workspace.Vec3, error) {
	radius := p.Spec.BallDiameterMM / 2
	search := p.Spec.SearchDistanceMM
	offX := p.Spec.ExpectedWidthMM/2 + radius + p.Spec.ClearanceMM
	offY := p.Spec.ExpectedLengthMM/2 + radius + p.Spec.ClearanceMM

	topHit, err := c.generalProbeSeek(t, p, p.Start, 2, -search, true)
	if err != nil {
		return nil, fmt.Errorf("top Z: %w", err)
	}
	res.Contacts = append(res.Contacts, topHit)
	safeZ := topHit[2] + p.Spec.ClearanceMM
	sideZ := topHit[2] - p.Spec.ProbeDepthMM
	drop := safeZ - sideZ

	aboveStart := workspace.Vec3{p.Start[0], p.Start[1], safeZ}
	if err := c.generalProbeMove(t, p, aboveStart, "z"); err != nil {
		return nil, err
	}

	probeSide := func(label string, app workspace.Vec3, axis int, dir float64) (float64, error) {
		if err := c.generalProbeMove(t, p, app, "xy"); err != nil {
			return 0, err
		}
		start, err := c.generalProbeSeek(t, p, app, 2, -drop, false)
		if err != nil {
			return 0, fmt.Errorf("%s descent: %w", label, err)
		}
		hit, err := c.generalProbeSeek(t, p, start, axis, dir*search, true)
		if err != nil {
			return 0, fmt.Errorf("%s face: %w", label, err)
		}
		res.Contacts = append(res.Contacts, hit)
		moveMode := "x"
		if axis == 1 {
			moveMode = "y"
		}
		if err := c.generalProbeMove(t, p, start, moveMode); err != nil {
			return 0, err
		}
		if err := c.generalProbeMove(t, p, app, "z"); err != nil {
			return 0, err
		}
		return hit[axis] + dir*radius, nil
	}

	minX, err := probeSide("-X", workspace.Vec3{p.Start[0] - offX, p.Start[1], safeZ}, 0, 1)
	if err != nil {
		return nil, err
	}
	maxX, err := probeSide("+X", workspace.Vec3{p.Start[0] + offX, p.Start[1], safeZ}, 0, -1)
	if err != nil {
		return nil, err
	}
	width := maxX - minX
	if width <= 0 {
		return nil, errors.New("boss X faces produced a non-positive width")
	}
	centerX := (minX + maxX) / 2

	minY, err := probeSide("-Y", workspace.Vec3{centerX, p.Start[1] - offY, safeZ}, 1, 1)
	if err != nil {
		return nil, err
	}
	maxY, err := probeSide("+Y", workspace.Vec3{centerX, p.Start[1] + offY, safeZ}, 1, -1)
	if err != nil {
		return nil, err
	}
	length := maxY - minY
	if length <= 0 {
		return nil, errors.New("boss Y faces produced a non-positive length")
	}
	centerY := (minY + maxY) / 2

	if err := c.generalProbeMove(t, p, workspace.Vec3{centerX, centerY, safeZ}, "xy"); err != nil {
		return nil, err
	}

	topZ := topHit[2]
	res.SurfaceZ = &topZ
	center := [2]float64{centerX, centerY}
	res.CenterXY = &center
	res.WidthMM = &width
	res.LengthMM = &length
	origin := workspace.Vec3{centerX, centerY, topZ - p.TLO}
	return &origin, nil
}

func (c *Controller) execWebPocket(t *transaction, p GeneralProbeReview, res *GeneralProbeResult) (*workspace.Vec3, error) {
	radius := p.Spec.BallDiameterMM / 2
	search := p.Spec.SearchDistanceMM
	axisIdx := 0
	moveMode := "x"
	if p.Spec.Axis == "Y" {
		axisIdx = 1
		moveMode = "y"
	}

	var center, span float64
	if p.Spec.Feature == "pocket" {
		hitNeg, err := c.generalProbeSeek(t, p, p.Start, axisIdx, -search, true)
		if err != nil {
			return nil, fmt.Errorf("-%s pocket wall: %w", p.Spec.Axis, err)
		}
		res.Contacts = append(res.Contacts, hitNeg)
		if err := c.generalProbeMove(t, p, p.Start, moveMode); err != nil {
			return nil, err
		}
		hitPos, err := c.generalProbeSeek(t, p, p.Start, axisIdx, search, true)
		if err != nil {
			return nil, fmt.Errorf("+%s pocket wall: %w", p.Spec.Axis, err)
		}
		res.Contacts = append(res.Contacts, hitPos)
		center = (hitNeg[axisIdx] + hitPos[axisIdx]) / 2
		span = (hitPos[axisIdx] - hitNeg[axisIdx]) + 2*radius
		if span <= 0 {
			return nil, errors.New("pocket contacts produced a non-positive span")
		}
		mid := p.Start
		mid[axisIdx] = center
		if err := c.generalProbeMove(t, p, mid, moveMode); err != nil {
			return nil, err
		}
		retract := mid
		retract[2] = p.Start[2] + p.Spec.ClearanceMM
		if err := c.generalProbeMove(t, p, retract, "z"); err != nil {
			return nil, err
		}
	} else {
		topHit, err := c.generalProbeSeek(t, p, p.Start, 2, -search, true)
		if err != nil {
			return nil, fmt.Errorf("top Z: %w", err)
		}
		res.Contacts = append(res.Contacts, topHit)
		safeZ := topHit[2] + p.Spec.ClearanceMM
		sideZ := topHit[2] - p.Spec.ProbeDepthMM
		drop := safeZ - sideZ
		off := p.Spec.ExpectedDiameterMM/2 + radius + p.Spec.ClearanceMM

		aboveStart := workspace.Vec3{p.Start[0], p.Start[1], safeZ}
		if err := c.generalProbeMove(t, p, aboveStart, "z"); err != nil {
			return nil, err
		}

		negApp := aboveStart
		negApp[axisIdx] -= off
		if err := c.generalProbeMove(t, p, negApp, moveMode); err != nil {
			return nil, err
		}
		negStart, err := c.generalProbeSeek(t, p, negApp, 2, -drop, false)
		if err != nil {
			return nil, fmt.Errorf("-%s web descent: %w", p.Spec.Axis, err)
		}
		hitNeg, err := c.generalProbeSeek(t, p, negStart, axisIdx, search, true)
		if err != nil {
			return nil, fmt.Errorf("-%s web face: %w", p.Spec.Axis, err)
		}
		res.Contacts = append(res.Contacts, hitNeg)
		minFace := hitNeg[axisIdx] + radius
		if err := c.generalProbeMove(t, p, negStart, moveMode); err != nil {
			return nil, err
		}
		if err := c.generalProbeMove(t, p, negApp, "z"); err != nil {
			return nil, err
		}

		posApp := aboveStart
		posApp[axisIdx] += off
		if err := c.generalProbeMove(t, p, posApp, moveMode); err != nil {
			return nil, err
		}
		posStart, err := c.generalProbeSeek(t, p, posApp, 2, -drop, false)
		if err != nil {
			return nil, fmt.Errorf("+%s web descent: %w", p.Spec.Axis, err)
		}
		hitPos, err := c.generalProbeSeek(t, p, posStart, axisIdx, -search, true)
		if err != nil {
			return nil, fmt.Errorf("+%s web face: %w", p.Spec.Axis, err)
		}
		res.Contacts = append(res.Contacts, hitPos)
		maxFace := hitPos[axisIdx] - radius
		if err := c.generalProbeMove(t, p, posStart, moveMode); err != nil {
			return nil, err
		}
		if err := c.generalProbeMove(t, p, posApp, "z"); err != nil {
			return nil, err
		}

		span = maxFace - minFace
		if span <= 0 {
			return nil, errors.New("web faces produced a non-positive span")
		}
		center = (minFace + maxFace) / 2
		mid := aboveStart
		mid[axisIdx] = center
		if err := c.generalProbeMove(t, p, mid, moveMode); err != nil {
			return nil, err
		}
		topZ := topHit[2]
		res.SurfaceZ = &topZ
	}

	res.CenterAxis = &center
	res.SpanMM = &span
	origin := p.ExistingOrigin
	origin[axisIdx] = center
	return &origin, nil
}
