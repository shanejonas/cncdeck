package carvera

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"cncdeck/gcode"
	"cncdeck/workspace"
)

type JobReview struct {
	ID                string                     `json:"id,omitempty"`
	Job               string                     `json:"job_id"`
	Revision          int                        `json:"revision"`
	Expires           time.Time                  `json:"expires_at"`
	Origin            workspace.Vec3             `json:"g54"`
	Tool              int                        `json:"tool"`
	Tools             []int                      `json:"tools,omitempty"`
	MultiTool         bool                       `json:"multi_tool,omitempty"`
	TLO               float64                    `json:"tlo_mm"`
	ToolLibraryUsed   bool                       `json:"tool_library_used,omitempty"`
	EstimatedSeconds  float64                    `json:"estimated_seconds,omitempty"`
	Program           gcode.Report               `json:"program"`
	Clearance         *workspace.MoveClearance   `json:"move_clearance,omitempty"`
	ClearanceIssues   []workspace.ClearanceIssue `json:"clearance_issues,omitempty"`
	UncheckedMoves    int                        `json:"unchecked_moves"`
	Problems          []string                   `json:"problems"`
	Diagnostics       []DiagnosticItem           `json:"diagnostics,omitempty"`
	generation, epoch uint64
	position          workspace.Vec3
	cover             bool
	profile           string
}

func (c *Controller) ReviewJob(ctx context.Context, jobID string) (JobReview, error) {
	if c.cfg.Capability != Machining {
		return JobReview{}, ErrForbidden
	}
	if err := c.acquire(); err != nil {
		return JobReview{}, err
	}
	defer c.release()
	c.mu.Lock()
	c.jobPreview = nil
	c.mu.Unlock()
	job, err := c.Record(jobID)
	if err != nil {
		return JobReview{}, err
	}
	if job.Kind != "job" || job.State != "ready" {
		return JobReview{}, errors.New("upload the program first")
	}
	data, err := c.download(ctx, job.File)
	if err != nil {
		return JobReview{}, err
	}
	p, err := c.inspectJob(ctx, job, data)
	if err != nil || len(p.Problems) != 0 {
		return p, err
	}
	p.ID = newID()
	p.Expires = time.Now().Add(5 * time.Minute)
	c.mu.Lock()
	c.jobPreview = &p
	c.mu.Unlock()
	return p, nil
}

func (c *Controller) inspectJob(ctx context.Context, job Record, data []byte) (JobReview, error) {
	p := JobReview{Job: job.ID, Problems: []string{}}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != job.SHA256 {
		return p, errors.New("program changed after upload")
	}
	dataForPlayback, toolPlan, err := gcode.PrepareMultiToolProgram(data, 0)
	if err != nil {
		return p, err
	}
	// Prepare strips only the initial M6 when loaded; check that no initial M6 remains before the first cut.
	if toolPlan.InitialTool > 0 {
		strippedFirst, _, stripErr := gcode.PrepareMultiToolProgram(data, toolPlan.InitialTool)
		if stripErr != nil {
			return p, stripErr
		}
		if !bytes.Equal(strippedFirst, data) && !bytes.Equal(dataForPlayback, data) {
			return p, errors.New("upload the program again with live jobs enabled")
		}
	} else if !bytes.Equal(dataForPlayback, data) {
		return p, errors.New("upload the program again with live jobs enabled")
	}
	p.Tools = toolPlan.Tools
	p.MultiTool = len(toolPlan.Tools) > 1
	s, err := c.Workspace()
	if err != nil {
		return p, err
	}
	p.Revision = s.Revision
	if s.Stock.Removed || s.Stock.Holding.SeatState != "planned" || !workspace.CheckContact(s).Valid {
		return p, errors.New("place stock and fit the adjustable jaw before running a job")
	}
	records, err := c.StockRecords()
	if err != nil {
		return p, err
	}
	var applied AppliedOrigin
	var measured StockReading
	origin, measurement := records["origin"], records["measurement"]
	if origin == nil || origin.State != "completed" || json.Unmarshal(origin.Result, &applied) != nil || applied.Revision != s.Revision ||
		measurement == nil || measurement.State != "completed" || measurement.ID != applied.MeasurementID ||
		json.Unmarshal(measurement.Result, &measured) != nil || measured.G54 == nil {
		return p, errors.New("locate stock and set G54 for the current setup")
	}
	t, profile, err := c.machiningState(ctx)
	if err != nil {
		return p, err
	}
	if t.Diagnostic.CoverInput == nil {
		return p, errors.New("cover input is unavailable")
	}
	if cover, e := c.verifiedInput("cover", t.Identity); e == nil && *t.Diagnostic.CoverInput != cover.Samples[0].Value {
		return p, errors.New("close the lid")
	}
	p.generation, p.epoch = t.Status.Generation, c.haltEpoch.Load()
	p.position = workspace.Vec3(t.Status.Report.Machine[:3])
	p.cover, p.profile = *t.Diagnostic.CoverInput, profile.Fingerprint
	p.Origin = applied.G54
	if err = verifyG54(t, p.Origin); err != nil {
		return p, err
	}
	if t.CoordinateSystem != "G54" {
		return p, errors.New("select G54 before reviewing the job")
	}
	if t.ActiveTool == nil || *t.ActiveTool < 1 || *t.ActiveTool > 99 ||
		t.TargetTool == nil || (*t.TargetTool != -1 && *t.TargetTool != *t.ActiveTool) ||
		t.CurrentMeasurement == nil || t.ReferenceMeasurement == nil ||
		*t.CurrentMeasurement >= 0 || *t.ReferenceMeasurement >= 0 ||
		!nearFloat(*t.CurrentMeasurement-*t.ReferenceMeasurement, *t.CoordinateTLO, .003) {
		return p, errors.New("load and calibrate cutter T1–T99 before reviewing the job")
	}
	p.Tool, p.TLO = *t.ActiveTool, *t.CoordinateTLO
	plane := ""
	for _, word := range t.Modal {
		if word == "G17" || word == "G18" || word == "G19" {
			plane = word
		}
	}
	opts := gcode.Setup{
		Units: "mm", DistanceMode: "G90", Plane: plane, CoordinateSystem: "G54", WorkOffsets: t.Offsets, G92: t.Offsets["G92"],
		TLO: t.CoordinateTLO, Rotations: t.Rotations, MachinePosition: slices.Clone(t.Status.Report.Machine[:3]),
		Limits: map[string]gcode.Limit{}, IncludeMoves: true, AllowMultiTool: p.MultiTool,
	}
	for _, axis := range []string{"X", "Y", "Z"} {
		l := profile.Axes[axis]
		if l.Minimum == nil {
			return p, fmt.Errorf("missing configured %s travel minimum", axis)
		}
		// The homed Air's positive travel ends at machine zero.
		upper := 0.0
		if l.Maximum != nil {
			upper = *l.Maximum
		}
		opts.Limits[axis] = gcode.Limit{Minimum: l.Minimum, Maximum: &upper, MaxFeed: l.MaxFeed}
	}
	p.Program, err = gcode.Inspect(data, opts)
	if err != nil {
		return p, err
	}
	p.EstimatedSeconds = p.Program.EstimatedSeconds
	if !p.Program.GeometryComplete || p.Program.MotionBlocks == 0 || p.Program.DetailsTruncated || p.Program.MovesTruncated {
		p.Problems = append(p.Problems, "the program needs a complete supported XYZ path")
		p.Diagnostics = append(p.Diagnostics, NewBlocker("program_incomplete", "the program needs a complete supported XYZ path", "Check the G-code issues list and verify all moves use supported XYZ syntax."))
	}
	if !slices.Equal(p.Program.CoordinateSystems, []string{"G54"}) || !slices.Equal(p.Program.Units, []string{"mm"}) {
		p.Problems = append(p.Problems, "the job must use millimeters and G54")
		p.Diagnostics = append(p.Diagnostics, NewBlocker("unsupported_units_or_wcs", "the job must use millimeters and G54", "Post-process the program in millimeters (G21) using G54."))
	}
	if len(p.Program.Tools) > 0 {
		initialTool := toolPlan.InitialTool
		if initialTool == 0 {
			initialTool = p.Program.Tools[0]
		}
		if initialTool != p.Tool {
			msg := fmt.Sprintf("the program starts with T%d, but T%d is loaded", initialTool, p.Tool)
			p.Problems = append(p.Problems, msg)
			p.Diagnostics = append(p.Diagnostics, NewBlocker(DiagToolMismatch, msg, ""))
		}
	}
	for _, i := range p.Program.Issues {
		if p.MultiTool && i.Code == "tool_change" {
			continue
		}
		if len(p.Problems) == 12 {
			break
		}
		msg := fmt.Sprintf("Line %d: %s", i.Line, i.Message)
		p.Problems = append(p.Problems, msg)
		p.Diagnostics = append(p.Diagnostics, DiagnosticItem{Code: i.Code, Severity: SeverityBlocker, Message: msg, Line: i.Line})
	}
	if p.MultiTool {
		seenSubsequent := map[int]bool{}
		for _, toolNum := range p.Tools[1:] {
			if seenSubsequent[toolNum] {
				continue
			}
			seenSubsequent[toolNum] = true
			def, toolErr := c.GetTool(toolNum)
			if toolErr != nil || def.LastMeasuredTLO == nil {
				continue
			}
			var zMin, zMax float64
			hasZ := false
			for segIdx, seg := range p.Program.ToolSegments {
				if segIdx == 0 || seg.Tool != toolNum {
					continue
				}
				ext, ok := seg.WorkBounds["Z"]
				if !ok {
					continue
				}
				if !hasZ {
					zMin, zMax = ext.Min, ext.Max
					hasZ = true
				} else {
					zMin = min(zMin, ext.Min)
					zMax = max(zMax, ext.Max)
				}
			}
			if hasZ {
				estMin := p.Origin[2] + *def.LastMeasuredTLO + zMin
				estMax := p.Origin[2] + *def.LastMeasuredTLO + zMax
				p.Diagnostics = append(p.Diagnostics, NewInfo(
					"multi_tool_estimated_z_bounds",
					fmt.Sprintf("T%d estimated post-M6 machine Z bounds from stored TLO (%.3f mm): %.3f to %.3f mm", toolNum, *def.LastMeasuredTLO, estMin, estMax),
					"Actual post-M6 Z limits are set by M490.2 tool-setter calibration at tool change.",
				))
			} else {
				p.Diagnostics = append(p.Diagnostics, NewInfo(
					"multi_tool_estimated_z_bounds",
					fmt.Sprintf("T%d has stored TLO %.3f mm in the tool library for post-M6 reference", toolNum, *def.LastMeasuredTLO),
					"Actual post-M6 Z limits are set by M490.2 tool-setter calibration at tool change.",
				))
			}
		}
		p.Diagnostics = append(p.Diagnostics, NewWarning(
			"multi_tool_z_limits_pending",
			"Post-M6 machine-Z soft limits depend on M490.2 tool-setter calibration at tool change.",
			"Verify tool stickout and clearance before resuming after each M6 tool-change pause.",
		))
	}
	if rpm := p.Program.SpindleRPM; rpm != nil && rpm.Max > 24000 {
		p.Problems = append(p.Problems, "program spindle speed exceeds 24,000 RPM")
	}
	spindleOn := false
	for _, action := range p.Program.Actions {
		switch action.Code {
		case "M3", "M4":
			spindleOn = true
		case "M5":
			spindleOn = false
		}
	}
	if spindleOn {
		p.Problems = append(p.Problems, "end the program with M5 to stop the spindle")
	}

	if len(p.Program.Moves) > 0 {
		first := p.Program.Moves[0]
		// Begin by establishing Z clearance before the initial lateral move.
		for _, axis := range []int{0, 1} {
			if first.Start[axis] == nil || first.End[axis] == nil || !nearFloat(*first.Start[axis], *first.End[axis], .001) {
				p.Problems = append(p.Problems, "start the program with a Z-only move before moving XY")
				break
			}
		}
		z := first.End[2]
		if z == nil || (first.MachineCoordinates && *z < p.Origin[2]+p.TLO+3) || (!first.MachineCoordinates && *z < 3) {
			p.Problems = append(p.Problems, "first Z move must end at least 3 mm above the measured stock")
		}
	}
	// Program coordinates locate the cutter tip. The plate's Z estimate
	// was obtained with the calibrated probe and is in its carriage frame.
	zero := p.Origin
	zero[2] += measured.Plan.ProbeTLO
	s.WorkOrigin = workspace.Pose{Position: measured.Plan.Plate.Inverse(zero), Yaw: -measured.Plan.Plate.Yaw}
	path := p.Program
	path.Moves = slices.Clone(path.Moves)
	for i, move := range path.Moves {
		if !move.MachineCoordinates {
			continue
		}
		move.MachineCoordinates = false
		move.CoordinateSystem = "G54"
		for axis := range p.Origin {
			offset := p.Origin[axis]
			if axis == 2 {
				offset += p.TLO
			}
			if move.Start[axis] != nil {
				value := *move.Start[axis] - offset
				move.Start[axis] = &value
			}
			if move.End[axis] != nil {
				value := *move.End[axis] - offset
				move.End[axis] = &value
			}
		}
		path.Moves[i] = move
	}
	clearanceOpts := workspace.ClearanceOptions{
		Tool:          c.ToolEnvelopeFor(p.Tool),
		ToolEnvelopes: c.AllToolEnvelopes(),
	}
	p.ToolLibraryUsed = clearanceOpts.Tool != nil || len(clearanceOpts.ToolEnvelopes) > 0
	clearance := workspace.CheckProgramMoves(s, path, clearanceOpts)
	p.Clearance = &clearance
	p.ClearanceIssues = clearance.Issues
	p.UncheckedMoves = len(clearance.Skipped) + clearance.UnrecordedBlocks
	for _, issue := range clearance.Issues {
		if len(p.Problems) < 12 {
			p.Problems = append(p.Problems, fmt.Sprintf("Line %d: possible overlap with %s (%s)", issue.Line, issue.Obstacle, issue.Part))
		}
		p.Diagnostics = append(p.Diagnostics, DiagnosticItem{
			Code:            issue.Code,
			Severity:        SeverityBlocker,
			Message:         issue.Message,
			Line:            issue.Line,
			Coordinates:     []float64{issue.StartPlate[0], issue.StartPlate[1], issue.StartPlate[2]},
			SuggestedAction: SuggestedActionFor(issue.Code),
		})
	}
	return p, nil
}

func nearFloat(a, b, tol float64) bool { return a-b <= tol && b-a <= tol }

func sameJobReview(prior, current JobReview) bool {
	current.ID, current.Expires = prior.ID, prior.Expires
	return reflect.DeepEqual(prior, current)
}
