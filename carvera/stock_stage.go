package carvera

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"cncdeck/simulator"
	"cncdeck/workspace"
)

type modeledStockBounds struct {
	Lo          workspace.Vec3
	Hi          workspace.Vec3
	NominalTopZ float64
	TransitZ    float64
	JawTopZ     float64
	HasJawCal   bool
}

// ResolvedPlateTransform describes the active plate-to-machine coordinate
// mapping resolved from saved MachineFromPlate or machine anchor settings plus
// the latest matching fixed-jaw indication.
type ResolvedPlateTransform struct {
	Pose           workspace.Pose `json:"pose"`
	ReferenceTLOMM float64        `json:"reference_tlo_mm"`
	HasJawCal      bool           `json:"has_jaw_cal"`
}

// ResolvedPlateTransform computes the active plate-to-machine transform for
// live 3D spindle display and simulation alignment without mutating workspace
// state. Returns (zero, false) when no explicit MachineFromPlate or valid
// machine profile anchor is available.
func (c *Controller) ResolvedPlateTransform() (ResolvedPlateTransform, bool) {
	s, err := c.Workspace()
	if err != nil {
		return ResolvedPlateTransform{}, false
	}
	tlo := 0.0
	if snap := c.session.snapshot(); snap.Report != nil && len(snap.Report.Tool) >= 2 && finite(snap.Report.Tool[1]) {
		tlo = snap.Report.Tool[1]
	}
	if s.MachineFromPlate != nil {
		return ResolvedPlateTransform{
			Pose:           *s.MachineFromPlate,
			ReferenceTLOMM: tlo,
			HasJawCal:      true,
		}, true
	}
	prof, err := c.Profile()
	if err != nil {
		if c.cfg.Capability == Simulation {
			prof = defaultSimulatorProfile(nil)
		} else {
			return ResolvedPlateTransform{}, false
		}
	}
	settings, err := c.anchorSettings(prof)
	if err != nil {
		return ResolvedPlateTransform{}, false
	}
	ax, err := jawSetting(settings, "coordinate.anchor1_x")
	if err != nil {
		return ResolvedPlateTransform{}, false
	}
	ay, err := jawSetting(settings, "coordinate.anchor1_y")
	if err != nil {
		return ResolvedPlateTransform{}, false
	}
	aw, err := jawSetting(settings, "coordinate.anchor_width")
	if err != nil || math.Abs(aw-15) > .001 || s.Plate.HoleMapID != workspace.Fixtures().ID {
		return ResolvedPlateTransform{}, false
	}
	plate := workspace.Pose{Position: workspace.Vec3{ax - 7.5 - aw/2, ay - 7.5 - aw/2, 0}}

	viseID := s.Stock.Holding.ViseID
	if viseID == "" {
		for _, v := range s.Vises {
			if v.Jaws.Fixed.Mounted {
				viseID = v.ID
				break
			}
		}
	}
	hasJawCal := false
	if viseID != "" {
		if v, vErr := jawVise(s, viseID); vErr == nil {
			if latest, err := c.LatestJawReading(v.ID); err == nil {
				record, _ := latest["record"].(*Record)
				if record != nil && latest["matches_fixed_setup"] == true {
					var jaw JawReading
					if json.Unmarshal(record.Result, &jaw) == nil && jaw.TopContact != nil && jaw.Fit != nil {
						face := plate.Apply(v.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, workspace.SmoothInsert().Inset, 0}))
						faceYaw := (plate.Yaw + v.Jaws.Fixed.Pose.Yaw) * math.Pi / 180
						nx, ny := -math.Sin(faceYaw), math.Cos(faceYaw)
						shift := (jaw.Fit.FaceMidXY[0]-face[0])*nx + (jaw.Fit.FaceMidXY[1]-face[1])*ny
						if math.Abs(shift) <= 4 {
							plate.Position[0] += shift * nx
							plate.Position[1] += shift * ny
							jawTopPlateZ := v.Jaws.Fixed.Pose.Position[2] + workspace.SmoothInsert().TopHeight
							refTLO := tlo
							if refTLO == 0 && jaw.Plan.TLO != 0 {
								refTLO = jaw.Plan.TLO
							}
							jawTopMachZ := (*jaw.TopContact)[2] + (refTLO - jaw.Plan.TLO)
							plate.Position[2] = jawTopMachZ - jawTopPlateZ
							tlo = refTLO
							hasJawCal = true
						}
					}
				}
			}
		}
	}
	if !hasJawCal && c.cfg.Capability == Simulation {
		plate.Position[2] = -87.35
	}
	if !hasJawCal && c.cfg.Capability != Simulation {
		// Still valid in XY from anchors; estimate Z from latest probed G54 if available.
		if probed, err := c.ProbedOrigins(); err == nil {
			if po, ok := probed["G54"]; ok && po.ProbedAxes[2] {
				_, hi := workspace.StockBox(s.Stock).Bounds()
				refTLO := po.ProbeTLO
				if tlo != 0 {
					refTLO = tlo
				}
				plate.Position[2] = (po.Origin[2] + refTLO) - hi[2]
				tlo = refTLO
			}
		}
	}
	return ResolvedPlateTransform{
		Pose:           plate,
		ReferenceTLOMM: tlo,
		HasJawCal:      hasJawCal,
	}, true
}

type resolvedJawMachine struct {
	Setup     workspace.Setup
	Vise      workspace.Vise
	Plate     workspace.Pose
	TransitZ  float64
	JawTopZ   float64
	HasJawCal bool
}

func (c *Controller) resolvedFixedJawMachine(start workspace.Vec3, tlo float64, profile *MachineProfile) (resolvedJawMachine, error) {
	var out resolvedJawMachine
	s, err := c.Workspace()
	if err != nil {
		return out, err
	}
	viseID := s.Stock.Holding.ViseID
	if viseID == "" {
		for _, v := range s.Vises {
			if v.Jaws != nil && v.Jaws.Fixed.Mounted {
				viseID = v.ID
				break
			}
		}
	}
	if viseID == "" {
		return out, errors.New("mount and indicate a fixed jaw in Setup before using Auto-stage")
	}
	v, err := jawVise(s, viseID)
	if err != nil {
		return out, err
	}

	if profile == nil && c.cfg.Capability == Simulation {
		simProf := defaultSimulatorProfile(nil)
		profile = &simProf
	}
	var plate workspace.Pose
	transitZ := start[2]
	if profile != nil {
		pos, pl, err := c.jawPosition(s, v, *profile, start)
		if err != nil {
			return out, err
		}
		plate = pl
		transitZ = pos.Overhead[2]
	} else if s.MachineFromPlate != nil {
		plate = *s.MachineFromPlate
		if transitZ < -3 {
			transitZ = -3
		}
	} else {
		return out, errors.New("save a machine profile before using Auto-stage")
	}

	latest, err := c.LatestJawReading(v.ID)
	if err != nil {
		return out, err
	}
	record, _ := latest["record"].(*Record)
	if record != nil && latest["matches_fixed_setup"] == true {
		var jaw JawReading
		if err := json.Unmarshal(record.Result, &jaw); err == nil && jaw.TopContact != nil && jaw.Fit != nil {
			face := plate.Apply(v.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, workspace.SmoothInsert().Inset, 0}))
			faceYaw := (plate.Yaw + v.Jaws.Fixed.Pose.Yaw) * math.Pi / 180
			nx, ny := -math.Sin(faceYaw), math.Cos(faceYaw)
			shift := (jaw.Fit.FaceMidXY[0]-face[0])*nx + (jaw.Fit.FaceMidXY[1]-face[1])*ny
			if math.Abs(shift) > 4 {
				return out, errors.New("indicated fixed jaw face is more than 4 mm from saved mount; re-indicate before using Auto-stage")
			}
			plate.Position[0] += shift * nx
			plate.Position[1] += shift * ny
			jawTopPlateZ := v.Jaws.Fixed.Pose.Position[2] + workspace.SmoothInsert().TopHeight
			jawTopMachZ := (*jaw.TopContact)[2] + (tlo - jaw.Plan.TLO)
			plate.Position[2] = jawTopMachZ - jawTopPlateZ
			out.JawTopZ = jawTopMachZ
			out.HasJawCal = true
		}
	}
	if !out.HasJawCal {
		if c.cfg.Capability != Simulation {
			return out, errors.New("indicate the fixed jaw before using Auto-stage on hardware (or uncheck Auto-stage to probe from current position)")
		}
		// In simulation without a recorded jaw sweep, place plate top so stock top is reachable.
		plate.Position[2] = -87.35
		out.JawTopZ = plate.Position[2] + v.Jaws.Fixed.Pose.Position[2] + workspace.SmoothInsert().TopHeight
	}

	out.Setup = s
	out.Vise = v
	out.Plate = plate
	out.TransitZ = transitZ
	return out, nil
}

func (c *Controller) modeledStockMachineBounds(start workspace.Vec3, tlo, radius float64, profile *MachineProfile) (modeledStockBounds, error) {
	var out modeledStockBounds
	jaw, err := c.resolvedFixedJawMachine(start, tlo, profile)
	if err != nil {
		return out, err
	}
	s := jaw.Setup
	if s.Stock.Removed {
		return out, errors.New("stock is marked removed in Setup; unmark removed or disable Auto-stage")
	}
	yaw := jaw.Plate.Yaw + s.Stock.Pose.Yaw
	if math.Abs(yaw-math.Round(yaw/90)*90) > 1.0 {
		return out, errors.New("auto-stage requires modeled stock within 1° of machine X and Y")
	}

	box := workspace.StockBox(s.Stock)
	box.Pose = workspace.Pose{Position: jaw.Plate.Apply(box.Pose.Position), Yaw: yaw}
	lo, hi := box.Bounds()
	out.Lo = lo
	out.Hi = hi
	out.NominalTopZ = hi[2]
	out.TransitZ = jaw.TransitZ
	out.JawTopZ = jaw.JawTopZ
	out.HasJawCal = jaw.HasJawCal
	if radius <= 0 {
		radius = 1.0
	}
	if c.sim != nil {
		c.sim.SetProbeBox(&simulator.ProbeBox{
			Min: [2]float64{out.Lo[0], out.Lo[1]},
			Max: [2]float64{out.Hi[0], out.Hi[1]},
			Top: out.NominalTopZ,
		})
	}
	return out, nil
}

func transitZForProfile(start workspace.Vec3, profile *MachineProfile) float64 {
	clearance := -3.0
	if profile != nil {
		if z, err := jawSetting(profile.Settings, "coordinate.clearance_z"); err == nil {
			clearance = z
		}
	}
	transitZ := clearance
	if start[2] > clearance && start[2] <= 0 {
		transitZ = start[2]
	}
	return transitZ
}

func (c *Controller) planGeneralProbeAutoStage(spec *GeneralProbeSpec, start workspace.Vec3, tlo float64, profile *MachineProfile, wcsOrigin workspace.Vec3, wcsRotation float64) (workspace.Vec3, float64, string, error) {
	const approachAboveTop = 8.0
	const viseDeckOffsetFromLedgeMM = 40.0 // Clear flat SMW fixed vise body deck behind the 14.6 mm insert (+40 mm X on 270° vise).

	stageTarget := spec.StageTarget
	if stageTarget == "" && (spec.Routine == "bore_center" || spec.Routine == "web_pocket") && spec.TargetWCSXYZMM != nil {
		stageTarget = "wcs_xyz"
	}

	switch stageTarget {
	case "fixed_jaw_top":
		if spec.Routine != "z_surface" {
			return workspace.Vec3{}, 0, "", errors.New("stage target fixed_jaw_top is only supported for Z surface probing")
		}
		jaw, err := c.resolvedFixedJawMachine(start, tlo, profile)
		if err != nil {
			return workspace.Vec3{}, 0, "", err
		}
		insertCenter := jaw.Plate.Apply(jaw.Vise.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, workspace.SmoothInsert().FixedOffset[1], 0}))
		stageZ := math.Min(jaw.TransitZ, jaw.JawTopZ+approachAboveTop)
		if stageZ < jaw.JawTopZ+2.0 {
			return workspace.Vec3{}, 0, "", fmt.Errorf("indicated fixed jaw top (Z %.2f mm) leaves less than 2 mm Z clearance below transit Z (%.2f mm)", jaw.JawTopZ, jaw.TransitZ)
		}
		if spec.SearchDistanceMM < (stageZ-jaw.JawTopZ)+6.0 {
			spec.SearchDistanceMM = math.Min(50.0, math.Ceil((stageZ-jaw.JawTopZ)+8.0))
		}
		stage := workspace.Vec3{insertCenter[0], insertCenter[1], stageZ}
		note := fmt.Sprintf("Auto-staged over fixed jaw insert top (X %.2f, Y %.2f, Z %.2f mm; nominal jaw top Z %.2f mm)", stage[0], stage[1], stage[2], jaw.JawTopZ)
		return stage, jaw.TransitZ, note, nil

	case "vise_deck":
		if spec.Routine != "z_surface" {
			return workspace.Vec3{}, 0, "", errors.New("stage target vise_deck is only supported for Z surface probing")
		}
		jaw, err := c.resolvedFixedJawMachine(start, tlo, profile)
		if err != nil {
			return workspace.Vec3{}, 0, "", err
		}
		deckXY := jaw.Plate.Apply(jaw.Vise.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, viseDeckOffsetFromLedgeMM, 0}))
		deckDrop := workspace.SmoothInsert().TopHeight - workspace.Fixtures().Components[1].Max[2]
		deckTopZ := jaw.JawTopZ - deckDrop
		stageZ := math.Min(jaw.TransitZ, deckTopZ+approachAboveTop)
		if stageZ < deckTopZ+2.0 {
			return workspace.Vec3{}, 0, "", fmt.Errorf("modeled vise deck (Z %.2f mm) leaves less than 2 mm Z clearance below transit Z (%.2f mm)", deckTopZ, jaw.TransitZ)
		}
		if spec.SearchDistanceMM < (stageZ-deckTopZ)+6.0 {
			spec.SearchDistanceMM = math.Min(50.0, math.Ceil((stageZ-deckTopZ)+8.0))
		}
		stage := workspace.Vec3{deckXY[0], deckXY[1], stageZ}
		note := fmt.Sprintf("Auto-staged over SMW fixed vise body deck (X %.2f, Y %.2f, Z %.2f mm; nominal deck Z %.2f mm)", stage[0], stage[1], stage[2], deckTopZ)
		return stage, jaw.TransitZ, note, nil

	case "wcs_xyz":
		if spec.TargetWCSXYZMM == nil {
			return workspace.Vec3{}, 0, "", errors.New("target WCS coordinates are required for wcs_xyz auto-stage")
		}
		transitZ := transitZForProfile(start, profile)
		rad := wcsRotation * math.Pi / 180.0
		cosR, sinR := math.Cos(rad), math.Sin(rad)
		tgt := *spec.TargetWCSXYZMM
		tx := wcsOrigin[0] + cosR*tgt[0] - sinR*tgt[1]
		ty := wcsOrigin[1] + sinR*tgt[0] + cosR*tgt[1]
		tz := wcsOrigin[2] + tlo + tgt[2]

		if spec.Routine == "bore_center" || (spec.Routine == "web_pocket" && spec.Feature == "pocket") {
			if tz > transitZ-1.0 {
				return workspace.Vec3{}, 0, "", fmt.Errorf("target WCS Z (machine Z %.2f mm) leaves less than 1 mm clearance below transit Z (%.2f mm)", tz, transitZ)
			}
			stage := workspace.Vec3{tx, ty, tz}
			note := fmt.Sprintf("Auto-staged into %s at %s (%.2f, %.2f, %.2f) -> machine (X %.2f, Y %.2f, Z %.2f mm)", spec.Routine, spec.WCS, tgt[0], tgt[1], tgt[2], stage[0], stage[1], stage[2])
			return stage, transitZ, note, nil
		}

		stageZ := math.Min(transitZ, tz+approachAboveTop)
		if stageZ < tz+2.0 {
			return workspace.Vec3{}, 0, "", fmt.Errorf("target WCS Z (machine Z %.2f mm) leaves less than 2 mm Z clearance below transit Z (%.2f mm)", tz, transitZ)
		}
		if spec.SearchDistanceMM < (stageZ-tz)+6.0 {
			spec.SearchDistanceMM = math.Min(50.0, math.Ceil((stageZ-tz)+8.0))
		}
		stage := workspace.Vec3{tx, ty, stageZ}
		note := fmt.Sprintf("Auto-staged over %s target (%.2f, %.2f, %.2f) -> machine (X %.2f, Y %.2f, Z %.2f mm)", spec.WCS, tgt[0], tgt[1], tgt[2], stage[0], stage[1], stage[2])
		return stage, transitZ, note, nil
	}

	if spec.Routine == "bore_center" || spec.Routine == "web_pocket" {
		return workspace.Vec3{}, 0, "", fmt.Errorf("auto-stage for %s requires target WCS coordinates", spec.Routine)
	}

	radius := spec.BallDiameterMM / 2
	bounds, err := c.modeledStockMachineBounds(start, tlo, radius, profile)
	if err != nil {
		return workspace.Vec3{}, 0, "", err
	}
	stageZ := math.Min(bounds.TransitZ, bounds.NominalTopZ+approachAboveTop)
	if stageZ < bounds.NominalTopZ+2.0 {
		return workspace.Vec3{}, 0, "", fmt.Errorf("modeled stock top (Z %.2f mm) leaves less than 2 mm Z clearance below transit Z (%.2f mm)", bounds.NominalTopZ, bounds.TransitZ)
	}
	if spec.SearchDistanceMM < (stageZ-bounds.NominalTopZ)+6.0 {
		spec.SearchDistanceMM = math.Min(50.0, math.Ceil((stageZ-bounds.NominalTopZ)+8.0))
	}

	cx := (bounds.Lo[0] + bounds.Hi[0]) / 2
	cy := (bounds.Lo[1] + bounds.Hi[1]) / 2

	switch spec.Routine {
	case "z_surface":
		stage := workspace.Vec3{cx, cy, stageZ}
		note := fmt.Sprintf("Auto-staged over stock center (X %.2f, Y %.2f, Z %.2f mm; nominal top Z %.2f mm)", stage[0], stage[1], stage[2], bounds.NominalTopZ)
		return stage, bounds.TransitZ, note, nil

	case "xy_corner":
		dirX, dirY, ok := cornerDirections(spec.Corner)
		if !ok {
			return workspace.Vec3{}, 0, "", errors.New("corner must be front_left, front_right, back_left, or back_right")
		}
		inboard := math.Min(5.0, spec.SearchDistanceMM*0.35)
		edgeX := bounds.Lo[0]
		if dirX < 0 {
			edgeX = bounds.Hi[0]
		}
		edgeY := bounds.Lo[1]
		if dirY < 0 {
			edgeY = bounds.Hi[1]
		}
		sx := edgeX + dirX*inboard
		sy := edgeY + dirY*inboard
		if bounds.Hi[0]-bounds.Lo[0] < 2*inboard+2 || bounds.Hi[1]-bounds.Lo[1] < 2*inboard+2 {
			sx, sy = cx, cy
		}
		stage := workspace.Vec3{sx, sy, stageZ}
		note := fmt.Sprintf("Auto-staged over %s corner (X %.2f, Y %.2f, Z %.2f mm; nominal top Z %.2f mm)", spec.Corner, stage[0], stage[1], stage[2], bounds.NominalTopZ)
		return stage, bounds.TransitZ, note, nil

	case "boss_center":
		if spec.ExpectedWidthMM <= 0 {
			spec.ExpectedWidthMM = bounds.Hi[0] - bounds.Lo[0]
		}
		if spec.ExpectedLengthMM <= 0 {
			spec.ExpectedLengthMM = bounds.Hi[1] - bounds.Lo[1]
		}
		stage := workspace.Vec3{cx, cy, stageZ}
		note := fmt.Sprintf("Auto-staged over stock center for boss probe (X %.2f, Y %.2f, Z %.2f mm)", stage[0], stage[1], stage[2])
		return stage, bounds.TransitZ, note, nil

	default:
		return workspace.Vec3{}, 0, "", fmt.Errorf("auto-stage from modeled stock supports z_surface, xy_corner, and boss_center (uncheck Auto-stage for %s)", spec.Routine)
	}
}

func (c *Controller) planStockAngleAutoStage(spec StockAngleSpec, edgeCfg stockEdgeConfig, start workspace.Vec3, tlo, radius float64, profile *MachineProfile) (stagePos workspace.Vec3, transitZ float64, retractZ float64, err error) {
	bounds, err := c.modeledStockMachineBounds(start, tlo, radius, profile)
	if err != nil {
		return workspace.Vec3{}, 0, 0, err
	}
	edgeLen := bounds.Hi[edgeCfg.traverseAxis] - bounds.Lo[edgeCfg.traverseAxis]
	if spec.SpanMM > edgeLen-4.0 {
		return workspace.Vec3{}, 0, 0, fmt.Errorf("span_mm (%.1f mm) must leave at least 2 mm margin at each end of the %.1f mm stock edge", spec.SpanMM, edgeLen)
	}

	standoff := radius + 5.0
	if spec.SearchMM < standoff+4.0 {
		return workspace.Vec3{}, 0, 0, fmt.Errorf("search_mm (%.1f mm) must be at least %.1f mm for auto-stage standoff", spec.SearchMM, standoff+4.0)
	}

	stageZ := bounds.NominalTopZ - 4.0
	if bounds.HasJawCal && stageZ < bounds.JawTopZ+3.0 {
		return workspace.Vec3{}, 0, 0, fmt.Errorf("auto-stage probe depth (Z %.2f mm) is too close to the fixed jaw top (Z %.2f mm); uncheck Auto-stage or use taller stock/parallels", stageZ, bounds.JawTopZ)
	}
	if stageZ > bounds.TransitZ-1.0 {
		return workspace.Vec3{}, 0, 0, fmt.Errorf("auto-stage probe depth (Z %.2f mm) exceeds transit clearance Z (%.2f mm)", stageZ, bounds.TransitZ)
	}

	stagePos[2] = stageZ
	traverseMid := (bounds.Lo[edgeCfg.traverseAxis] + bounds.Hi[edgeCfg.traverseAxis]) / 2
	stagePos[edgeCfg.traverseAxis] = traverseMid - edgeCfg.traverseDir*(spec.SpanMM/2)
	if edgeCfg.searchDir > 0 {
		stagePos[edgeCfg.searchAxis] = bounds.Lo[edgeCfg.searchAxis] - standoff
	} else {
		stagePos[edgeCfg.searchAxis] = bounds.Hi[edgeCfg.searchAxis] + standoff
	}

	retractZ = math.Min(bounds.TransitZ, bounds.NominalTopZ+8.0)
	return stagePos, bounds.TransitZ, retractZ, nil
}

// execAutoStageTransit safely retracts to transitZ, transits XY to stagePos at
// clearance height, and performs a protected G38.3 descent down to stagePos[2]
// so any unexpected contact immediately halts the descent.
func (c *Controller) execAutoStageTransit(t *transaction, activeTool int, tlo float64, curPos, stagePos workspace.Vec3, transitZ float64) error {
	if curPos[2] < transitZ-jawPositionTolerance {
		up := workspace.Vec3{curPos[0], curPos[1], transitZ}
		if err := c.probeMove(t, activeTool, tlo, up, "z-fast"); err != nil {
			return fmt.Errorf("auto-stage Z retract: %w", err)
		}
		curPos = up
	}
	if math.Abs(curPos[0]-stagePos[0]) > jawPositionTolerance || math.Abs(curPos[1]-stagePos[1]) > jawPositionTolerance {
		over := workspace.Vec3{stagePos[0], stagePos[1], curPos[2]}
		if err := c.probeMove(t, activeTool, tlo, over, "xy-fast"); err != nil {
			return fmt.Errorf("auto-stage XY transit: %w", err)
		}
		curPos = over
	}
	dz := stagePos[2] - curPos[2]
	if dz < -jawPositionTolerance {
		if _, err := c.probeSeek(t, activeTool, tlo, 240, curPos, 2, dz, false); err != nil {
			return fmt.Errorf("auto-stage protected descent: %w", err)
		}
	} else if dz > jawPositionTolerance {
		if err := c.probeMove(t, activeTool, tlo, stagePos, "z-fast"); err != nil {
			return fmt.Errorf("auto-stage Z move: %w", err)
		}
	}
	return nil
}
