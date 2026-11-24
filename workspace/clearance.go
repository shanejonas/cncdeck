package workspace

import (
	"cncdeck/gcode"
	"errors"
	"fmt"
)

// ToolEnvelope describes assumed maximum cylindrical extents above the tool tip.
// It is not a calibrated tool record. No visual mesh is used for these checks.
type ToolEnvelope struct {
	Diameter       float64 `json:"diameter_mm"`
	Stickout       float64 `json:"stickout_mm"`
	HolderDiameter float64 `json:"holder_diameter_mm"`
	HolderLength   float64 `json:"holder_length_mm"`
}
type ClearanceOptions struct {
	Tool            *ToolEnvelope `json:"tool,omitempty"`
	InitialPosition *Vec3         `json:"initial_work_position_mm,omitempty"`
}

func (o ClearanceOptions) validate() error {
	if o.InitialPosition != nil && !validVec(*o.InitialPosition, false) {
		return errors.New("invalid assumed initial work position")
	}
	if o.Tool != nil {
		for _, v := range []float64{o.Tool.Diameter, o.Tool.Stickout, o.Tool.HolderDiameter, o.Tool.HolderLength} {
			if !finite(v) || v <= 0 || v > 500 {
				return errors.New("tool envelope dimensions must be positive and at most 500 mm")
			}
		}
	}
	return nil
}

type MoveCheck struct {
	Line             int      `json:"line"`
	Motion           string   `json:"motion"`
	Start            Vec3     `json:"start_plate_mm"`
	End              Vec3     `json:"end_plate_mm"`
	PossibleOverlaps []string `json:"possible_overlaps"`
}
type MoveClearance struct {
	CoverageComplete bool          `json:"path_coverage_complete"`
	GeometryComplete bool          `json:"assembly_geometry_complete"`
	Tool             *ToolEnvelope `json:"assumed_tool,omitempty"`
	InitialPosition  *Vec3         `json:"assumed_initial_work_position_mm,omitempty"`
	CheckedMoves     []MoveCheck   `json:"checked_moves"`
	Skipped          []gcode.Issue `json:"skipped"`
	UnrecordedBlocks int           `json:"unrecorded_motion_blocks"`
	Warnings         []string      `json:"warnings"`
}

// CheckStraightMoves compares an interpreted path with the fixture boxes in s.
func CheckStraightMoves(s Setup, report gcode.Report) MoveClearance {
	return inspectMoves(s, report, ClearanceOptions{})
}

func inspectMoves(s Setup, report gcode.Report, options ClearanceOptions) MoveClearance {
	out := MoveClearance{CoverageComplete: report.GeometryComplete && !report.MovesTruncated, Tool: options.Tool, InitialPosition: options.InitialPosition, CheckedMoves: []MoveCheck{}, Skipped: []gcode.Issue{}, UnrecordedBlocks: report.MotionBlocks - len(report.Moves), Warnings: []string{
		"Software preview only. A clear result does not approve physical motion or establish collision safety.",
		"Uses oriented component boxes and conservative swept tool/holder envelopes, never the visual mesh. Box corners can over-report overlaps.",
		"Fixture inserts, fasteners above modeled surfaces, spindle, cables and the machine enclosure are incomplete. Registration, live offsets and tool dimensions remain unverified.",
		"G0 is checked as a straight segment; the actual controller rapid trajectory is unverified. Stock cutting/removal is not simulated; stock plus placement uncertainty is checked for rapids and holders only.",
	}}
	if options.Tool == nil {
		out.Warnings = append(out.Warnings, "No tool envelope supplied: only the tool-tip centerline is compared with fixtures. Cutter and holder clearance are unchecked.")
	}
	if out.UnrecordedBlocks > 0 {
		out.CoverageComplete = false
		out.Warnings = append(out.Warnings, fmt.Sprintf("%d motion blocks have no interpreted path (unknown state, unsupported commands or 10,000-move output limit); see program issues.", out.UnrecordedBlocks))
	}
	obstacles := Obstacles(s)
	for _, m := range report.Moves {
		reason := ""
		if m.MachineCoordinates || m.CoordinateSystem != "G54" {
			reason = "Only planned G54 moves are mapped into the plate frame."
		} else if m.Motion != "G0" && m.Motion != "G1" {
			reason = "Arc/helical paths are not checked for individual-move clearance."
		}
		for i := 0; i < 3; i++ {
			if m.Start[i] == nil || m.End[i] == nil {
				reason = "Start or end XYZ is unknown; this move cannot be checked."
			}
		}
		if reason != "" {
			out.Skipped = append(out.Skipped, gcode.Issue{Line: m.Line, Code: "clearance_unsupported", Message: reason})
			out.CoverageComplete = false
			continue
		}
		var a, b Vec3
		for i := range a {
			a[i], b[i] = *m.Start[i], *m.End[i]
		}
		a, b = s.WorkOrigin.Apply(a), s.WorkOrigin.Apply(b)
		check := MoveCheck{Line: m.Line, Motion: m.Motion, Start: a, End: b, PossibleOverlaps: []string{}}
		for _, obstacle := range obstacles {
			if options.Tool == nil {
				if _, hit := SegmentBox(a, b, obstacle, 0); hit {
					check.PossibleOverlaps = append(check.PossibleOverlaps, obstacle.Name+" · tool tip")
				}
				continue
			}
			tool := options.Tool
			if sweptHits(a, b, obstacle, tool.Diameter/2, 0, tool.Stickout) {
				check.PossibleOverlaps = append(check.PossibleOverlaps, obstacle.Name+" · exposed tool")
			}
			if sweptHits(a, b, obstacle, tool.HolderDiameter/2, tool.Stickout, tool.Stickout+tool.HolderLength) {
				check.PossibleOverlaps = append(check.PossibleOverlaps, obstacle.Name+" · holder")
			}
		}
		if !s.Stock.Removed {
			stock := StockBox(s.Stock)
			for i := range stock.Min {
				stock.Min[i] -= s.Stock.Uncertainty
				stock.Max[i] += s.Stock.Uncertainty
			}
			// A straight upward retract may begin inside a cut. A rapid
			// down or sideways into the stock still counts as an overlap.
			up := a[0] == b[0] && a[1] == b[1] && b[2] > a[2]
			if m.Motion == "G0" && !up {
				hit := false
				if options.Tool == nil {
					_, hit = SegmentBox(a, b, stock, 0)
				} else {
					hit = sweptHits(a, b, stock, options.Tool.Diameter/2, 0, options.Tool.Stickout)
				}
				if hit {
					check.PossibleOverlaps = append(check.PossibleOverlaps, "estimated stock · rapid")
				}
			}
			if options.Tool != nil && sweptHits(a, b, stock, options.Tool.HolderDiameter/2, options.Tool.Stickout, options.Tool.Stickout+options.Tool.HolderLength) {
				check.PossibleOverlaps = append(check.PossibleOverlaps, "estimated stock · holder")
			}
		}
		out.CheckedMoves = append(out.CheckedMoves, check)
	}
	return out
}
