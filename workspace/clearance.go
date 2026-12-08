package workspace

import (
	"cncdeck/gcode"
	"errors"
	"fmt"
	"math"
)

const (
	arcMaxSagittaMM = 0.05
	arcMinSegments  = 4
	arcMaxSegments  = 512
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
	Tool            *ToolEnvelope        `json:"tool,omitempty"`
	ToolEnvelopes   map[int]ToolEnvelope `json:"tool_envelopes,omitempty"`
	InitialPosition *Vec3                `json:"initial_work_position_mm,omitempty"`
}

func validateToolEnvelope(t ToolEnvelope) error {
	for _, v := range []float64{t.Diameter, t.Stickout, t.HolderDiameter, t.HolderLength} {
		if !finite(v) || v <= 0 || v > 500 {
			return errors.New("tool envelope dimensions must be positive and at most 500 mm")
		}
	}
	return nil
}

func (o ClearanceOptions) validate() error {
	if o.InitialPosition != nil && !validVec(*o.InitialPosition, false) {
		return errors.New("invalid assumed initial work position")
	}
	if o.Tool != nil {
		if err := validateToolEnvelope(*o.Tool); err != nil {
			return err
		}
	}
	for toolNum, env := range o.ToolEnvelopes {
		if toolNum < 0 {
			return errors.New("tool envelope number must be non-negative")
		}
		if err := validateToolEnvelope(env); err != nil {
			return fmt.Errorf("tool T%d: %w", toolNum, err)
		}
	}
	return nil
}

type ClearanceIssue struct {
	Line       int    `json:"line"`
	Code       string `json:"code"` // "fixture_overlap", "rapid_into_stock", "holder_stock_overlap"
	Obstacle   string `json:"obstacle"`
	Part       string `json:"part"` // "tool_tip", "exposed_tool", "holder", "rapid"
	Motion     string `json:"motion"`
	Tool       *int   `json:"tool,omitempty"`
	StartPlate Vec3   `json:"start_plate_mm"`
	EndPlate   Vec3   `json:"end_plate_mm"`
	Message    string `json:"message"`
}

type MoveCheck struct {
	Line             int      `json:"line"`
	Motion           string   `json:"motion"`
	Start            Vec3     `json:"start_plate_mm"`
	End              Vec3     `json:"end_plate_mm"`
	SampledPoints    []Vec3   `json:"sampled_plate_mm,omitempty"`
	PossibleOverlaps []string `json:"possible_overlaps"`
}
type MoveClearance struct {
	CoverageComplete bool             `json:"path_coverage_complete"`
	GeometryComplete bool             `json:"assembly_geometry_complete"`
	Tool             *ToolEnvelope    `json:"assumed_tool,omitempty"`
	InitialPosition  *Vec3            `json:"assumed_initial_work_position_mm,omitempty"`
	CheckedMoves     []MoveCheck      `json:"checked_moves"`
	Issues           []ClearanceIssue `json:"issues,omitempty"`
	Skipped          []gcode.Issue    `json:"skipped"`
	UnrecordedBlocks int              `json:"unrecorded_motion_blocks"`
	Warnings         []string         `json:"warnings"`
}

// CheckStraightMoves compares an interpreted path with the fixture boxes in s.
func CheckStraightMoves(s Setup, report gcode.Report) MoveClearance {
	return inspectMoves(s, report, ClearanceOptions{})
}

// CheckProgramMoves compares an interpreted path (including G17/G18/G19 circular
// and helical arcs) with fixture boxes and stock clearance rules using options.
func CheckProgramMoves(s Setup, report gcode.Report, options ClearanceOptions) MoveClearance {
	return inspectMoves(s, report, options)
}

func toolForMove(m gcode.Move, options ClearanceOptions) *ToolEnvelope {
	if m.Tool != nil {
		if env, ok := options.ToolEnvelopes[*m.Tool]; ok {
			e := env
			return &e
		}
	}
	return options.Tool
}

func sampleArcG54(start, end Vec3, arc *gcode.ArcParams) []Vec3 {
	n := arcMinSegments
	if arc.Radius > arcMaxSagittaMM && arc.Sweep > 0 {
		cosHalf := 1.0 - arcMaxSagittaMM/arc.Radius
		maxStep := 2.0 * math.Acos(cosHalf)
		if maxStep > 0 {
			needed := int(math.Ceil(arc.Sweep / maxStep))
			if needed > n {
				n = needed
			}
		}
	}
	if n > arcMaxSegments {
		n = arcMaxSegments
	}
	uAxis, vAxis, wAxis := 0, 1, 2
	switch arc.Plane {
	case "G18":
		uAxis, vAxis, wAxis = 2, 0, 1
	case "G19":
		uAxis, vAxis, wAxis = 1, 2, 0
	}
	pts := make([]Vec3, n+1)
	pts[0] = start
	pts[n] = end
	dw := end[wAxis] - start[wAxis]
	for k := 1; k < n; k++ {
		frac := float64(k) / float64(n)
		theta := arc.StartAngle + frac*arc.Sweep
		if arc.Clockwise {
			theta = arc.StartAngle - frac*arc.Sweep
		}
		var pt Vec3
		pt[uAxis] = arc.Center[0] + arc.Radius*math.Cos(theta)
		pt[vAxis] = arc.Center[1] + arc.Radius*math.Sin(theta)
		pt[wAxis] = start[wAxis] + dw*frac
		pts[k] = pt
	}
	return pts
}

func inspectMoves(s Setup, report gcode.Report, options ClearanceOptions) MoveClearance {
	out := MoveClearance{CoverageComplete: report.GeometryComplete && !report.MovesTruncated, Tool: options.Tool, InitialPosition: options.InitialPosition, CheckedMoves: []MoveCheck{}, Skipped: []gcode.Issue{}, UnrecordedBlocks: report.MotionBlocks - len(report.Moves), Warnings: []string{
		"Software preview only. A clear result does not approve physical motion or establish collision safety.",
		"Uses oriented component boxes and conservative swept tool/holder envelopes, never the visual mesh. Box corners can over-report overlaps.",
		"Fixture inserts, fasteners above modeled surfaces, spindle, cables and the machine enclosure are incomplete. Registration, live offsets and tool dimensions remain unverified.",
		"G0 is checked as a straight segment; the actual controller rapid trajectory is unverified. G2/G3 arcs are sampled into chords with at most 0.05 mm radial sagitta (4 to 512 segments per arc). Stock cutting/removal is not simulated; stock plus placement uncertainty is checked for rapids and holders only.",
	}}
	if options.Tool == nil && len(options.ToolEnvelopes) == 0 {
		out.Warnings = append(out.Warnings, "No tool envelope supplied: only the tool-tip centerline is compared with fixtures. Cutter and holder clearance are unchecked.")
	}
	if out.UnrecordedBlocks > 0 {
		out.CoverageComplete = false
		out.Warnings = append(out.Warnings, fmt.Sprintf("%d motion blocks have no interpreted path (unknown state, unsupported commands or 100,000-move output limit); see program issues.", out.UnrecordedBlocks))
	}
	obstacles := Obstacles(s)
	var stock Box
	if !s.Stock.Removed {
		stock = StockBox(s.Stock)
		for i := range stock.Min {
			stock.Min[i] -= s.Stock.Uncertainty
			stock.Max[i] += s.Stock.Uncertainty
		}
	}
	usedCenterlineFallback := false
	for _, m := range report.Moves {
		reason := ""
		if m.MachineCoordinates || m.CoordinateSystem != "G54" {
			reason = "Only planned G54 moves are mapped into the plate frame."
		} else if m.Motion != "G0" && m.Motion != "G1" && m.Motion != "G2" && m.Motion != "G3" {
			reason = "Motion mode is not supported for individual-move clearance."
		} else if (m.Motion == "G2" || m.Motion == "G3") && m.Arc == nil {
			reason = "Arc/helical move lacks arc parameters; this move cannot be checked."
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
		var startG54, endG54 Vec3
		for i := range startG54 {
			startG54[i], endG54[i] = *m.Start[i], *m.End[i]
		}
		a, b := s.WorkOrigin.Apply(startG54), s.WorkOrigin.Apply(endG54)
		check := MoveCheck{Line: m.Line, Motion: m.Motion, Start: a, End: b, PossibleOverlaps: []string{}}
		var platePts []Vec3
		if m.Arc != nil {
			g54Pts := sampleArcG54(startG54, endG54, m.Arc)
			platePts = make([]Vec3, len(g54Pts))
			for i, pt := range g54Pts {
				platePts[i] = s.WorkOrigin.Apply(pt)
			}
			check.SampledPoints = platePts
		} else {
			platePts = []Vec3{a, b}
		}

		tool := toolForMove(m, options)
		if tool == nil && len(options.ToolEnvelopes) > 0 {
			usedCenterlineFallback = true
		}

		seen := map[string]bool{}
		recordHit := func(label, code, obstacleName, part string, segA, segB Vec3, message string) {
			if seen[label] {
				return
			}
			seen[label] = true
			check.PossibleOverlaps = append(check.PossibleOverlaps, label)
			var toolCopy *int
			if m.Tool != nil {
				t := *m.Tool
				toolCopy = &t
			}
			out.Issues = append(out.Issues, ClearanceIssue{
				Line:       m.Line,
				Code:       code,
				Obstacle:   obstacleName,
				Part:       part,
				Motion:     m.Motion,
				Tool:       toolCopy,
				StartPlate: segA,
				EndPlate:   segB,
				Message:    message,
			})
		}

		for k := 0; k < len(platePts)-1; k++ {
			segA, segB := platePts[k], platePts[k+1]
			for _, obstacle := range obstacles {
				if tool == nil {
					if _, hit := SegmentBox(segA, segB, obstacle, 0); hit {
						recordHit(
							obstacle.Name+" · tool tip",
							"fixture_overlap",
							obstacle.Name,
							"tool_tip",
							segA, segB,
							fmt.Sprintf("Line %d (%s): tool tip may overlap %s", m.Line, m.Motion, obstacle.Name),
						)
					}
					continue
				}
				if sweptHits(segA, segB, obstacle, tool.Diameter/2, 0, tool.Stickout) {
					recordHit(
						obstacle.Name+" · exposed tool",
						"fixture_overlap",
						obstacle.Name,
						"exposed_tool",
						segA, segB,
						fmt.Sprintf("Line %d (%s): exposed tool may overlap %s", m.Line, m.Motion, obstacle.Name),
					)
				}
				if sweptHits(segA, segB, obstacle, tool.HolderDiameter/2, tool.Stickout, tool.Stickout+tool.HolderLength) {
					recordHit(
						obstacle.Name+" · holder",
						"fixture_overlap",
						obstacle.Name,
						"holder",
						segA, segB,
						fmt.Sprintf("Line %d (%s): tool holder may overlap %s", m.Line, m.Motion, obstacle.Name),
					)
				}
			}
			if !s.Stock.Removed {
				// A straight upward retract may begin inside a cut. A rapid
				// down or sideways into the stock still counts as an overlap.
				up := segA[0] == segB[0] && segA[1] == segB[1] && segB[2] > segA[2]
				if m.Motion == "G0" && !up {
					hit := false
					if tool == nil {
						_, hit = SegmentBox(segA, segB, stock, 0)
					} else {
						hit = sweptHits(segA, segB, stock, tool.Diameter/2, 0, tool.Stickout)
					}
					if hit {
						recordHit(
							"estimated stock · rapid",
							"rapid_into_stock",
							"estimated stock",
							"rapid",
							segA, segB,
							fmt.Sprintf("Line %d (G0): rapid move may enter estimated stock", m.Line),
						)
					}
				}
				if tool != nil && sweptHits(segA, segB, stock, tool.HolderDiameter/2, tool.Stickout, tool.Stickout+tool.HolderLength) {
					recordHit(
						"estimated stock · holder",
						"holder_stock_overlap",
						"estimated stock",
						"holder",
						segA, segB,
						fmt.Sprintf("Line %d (%s): tool holder may overlap estimated stock", m.Line, m.Motion),
					)
				}
			}
		}
		out.CheckedMoves = append(out.CheckedMoves, check)
	}
	if usedCenterlineFallback {
		out.Warnings = append(out.Warnings, "One or more moves had no matching tool envelope and were checked using the tool-tip centerline only.")
	}
	return out
}
