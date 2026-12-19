package carvera

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"cncdeck/gcode"
	"cncdeck/workspace"
)

const lidOpenReviewProblem = "Enclosure lid is open; close the lid before starting this job."

type JobReviewOptions struct {
	AllowStockRapidOverride bool     `json:"allow_stock_rapid_override,omitempty"`
	PriorJobIDs             []string `json:"prior_job_ids,omitempty"`
}

type JobReview struct {
	ID                        string                     `json:"id,omitempty"`
	Job                       string                     `json:"job_id"`
	Revision                  int                        `json:"revision"`
	Expires                   time.Time                  `json:"expires_at"`
	WCS                       string                     `json:"wcs,omitempty"`
	OriginSource              string                     `json:"origin_source,omitempty"`
	Origin                    workspace.Vec3             `json:"g54"`
	Tool                      int                        `json:"tool"`
	Tools                     []int                      `json:"tools,omitempty"`
	MultiTool                 bool                       `json:"multi_tool,omitempty"`
	TLO                       float64                    `json:"tlo_mm"`
	ToolLibraryUsed           bool                       `json:"tool_library_used,omitempty"`
	EstimatedSeconds          float64                    `json:"estimated_seconds,omitempty"`
	Program                   gcode.Report               `json:"program"`
	Clearance                 *workspace.MoveClearance   `json:"move_clearance,omitempty"`
	ClearanceIssues           []workspace.ClearanceIssue `json:"clearance_issues,omitempty"`
	UncheckedMoves            int                        `json:"unchecked_moves"`
	StockRapidOverrideAllowed bool                       `json:"stock_rapid_override_allowed,omitempty"`
	StockRapidOverridden      bool                       `json:"stock_rapid_overridden,omitempty"`
	Problems                  []string                   `json:"problems"`
	Diagnostics               []DiagnosticItem           `json:"diagnostics,omitempty"`
	generation, epoch         uint64
	position                  workspace.Vec3
	cover                     bool
	lidClosed                 *bool
	usesSpindle               bool
	priorJobIDs               []string
	profile                   string
}

func onlyLidOpenProblem(p JobReview) bool {
	return len(p.Problems) == 1 && p.Problems[0] == lidOpenReviewProblem
}

// ReviewPriorJobIDs returns the prior job IDs attached to the active pending job review, if matching.
func (c *Controller) ReviewPriorJobIDs(reviewID string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jobPreview == nil || c.jobPreview.ID != reviewID || len(c.jobPreview.priorJobIDs) == 0 {
		return nil
	}
	out := make([]string, len(c.jobPreview.priorJobIDs))
	copy(out, c.jobPreview.priorJobIDs)
	return out
}

func (c *Controller) ReviewJob(ctx context.Context, jobID string, opts ...JobReviewOptions) (JobReview, error) {
	var opt JobReviewOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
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
		if errors.Is(err, sql.ErrNoRows) {
			return JobReview{}, ErrJobNotFound
		}
		return JobReview{}, err
	}
	if job.Kind != "job" || job.State != "ready" {
		return JobReview{}, errors.New("upload the program first")
	}
	data, err := c.programBytesForRecord(ctx, job)
	if err != nil {
		return JobReview{}, err
	}
	p, err := c.inspectJob(ctx, job, data, opt)
	if err != nil || (len(p.Problems) != 0 && !onlyLidOpenProblem(p)) {
		return p, err
	}
	p.ID = newID()
	p.Expires = time.Now().Add(5 * time.Minute)
	c.mu.Lock()
	c.jobPreview = &p
	c.mu.Unlock()
	return p, nil
}

func (c *Controller) inspectJob(ctx context.Context, job Record, data []byte, opt JobReviewOptions) (JobReview, error) {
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
	smwContactValid := !s.Stock.Removed && s.Stock.Holding.SeatState == "planned" && workspace.CheckContact(s).Valid
	records, err := c.StockRecords()
	if err != nil {
		return p, err
	}
	var applied AppliedOrigin
	var measured StockReading
	originRec, measurementRec := records["origin"], records["measurement"]
	hasMeasuredStock := measurementRec != nil && measurementRec.State == "completed" &&
		json.Unmarshal(measurementRec.Result, &measured) == nil && measured.G54 != nil
	smwOriginValid := smwContactValid &&
		originRec != nil && originRec.State == "completed" &&
		json.Unmarshal(originRec.Result, &applied) == nil && applied.Revision == s.Revision &&
		hasMeasuredStock && measurementRec.ID == applied.MeasurementID

	t, profile, err := c.machiningState(ctx)
	if err != nil {
		return p, err
	}
	probedByWCS, err := c.probedOriginsForGeneration(t.Status.Generation)
	if err != nil {
		return p, err
	}
	if !smwOriginValid && len(probedByWCS) == 0 {
		if !smwContactValid {
			return p, errors.New("place stock and fit the adjustable jaw before running a job")
		}
		return p, errors.New("locate stock and set G54 for the current setup")
	}
	var lidClosed *bool
	if t.Diagnostic.CoverInput != nil {
		p.cover = *t.Diagnostic.CoverInput
		if cover, e := c.verifiedInput("cover", t.Identity); e == nil {
			closed := *t.Diagnostic.CoverInput == cover.Samples[0].Value
			lidClosed = &closed
		} else if c.cfg.Capability == Simulation {
			closed := *t.Diagnostic.CoverInput
			lidClosed = &closed
		}
	}
	p.generation, p.epoch = t.Status.Generation, c.haltEpoch.Load()
	p.position = workspace.Vec3(t.Status.Report.Machine[:3])
	p.lidClosed = lidClosed
	p.profile = profile.Fingerprint
	if len(opt.PriorJobIDs) > 0 {
		seenPrior := map[string]bool{}
		for _, pid := range opt.PriorJobIDs {
			pid = strings.TrimSpace(pid)
			if pid == "" || pid == job.ID || seenPrior[pid] {
				continue
			}
			seenPrior[pid] = true
			p.priorJobIDs = append(p.priorJobIDs, pid)
		}
	}

	activeWCS := t.CoordinateSystem
	probed, hasProbed := probedByWCS[activeWCS]
	useSMW := smwOriginValid && (!hasProbed || (activeWCS == "G54" && originRec.UpdatedAt.After(probed.UpdatedAt)))

	var wcsRotation float64
	if useSMW {
		activeWCS = "G54"
		p.WCS = "G54"
		p.OriginSource = "smw_stock"
		p.Origin = applied.G54
		if err = verifyG54(t, p.Origin); err != nil {
			return p, err
		}
		if t.CoordinateSystem != "G54" {
			return p, errors.New("select G54 before reviewing the job")
		}
	} else if hasProbed {
		if _, ok := wcsNumber(activeWCS); !ok {
			return p, fmt.Errorf("select a valid coordinate system (G54–G59) before reviewing the job")
		}
		got := t.Offsets[activeWCS]
		if len(got) < 3 {
			return p, fmt.Errorf("%s offset is unavailable", activeWCS)
		}
		for i := 0; i < 3; i++ {
			if probed.ProbedAxes[i] && math.Abs(got[i]-probed.Origin[i]) > 0.002 {
				return p, fmt.Errorf("machine %s offset differs from the probed origin", activeWCS)
			}
		}
		p.WCS = activeWCS
		p.OriginSource = "probe_routine"
		p.Origin = workspace.Vec3{got[0], got[1], got[2]}
		wcsRotation = t.Rotations[activeWCS]
	} else if len(probedByWCS) > 0 {
		keys := make([]string, 0, len(probedByWCS))
		for k := range probedByWCS {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return p, fmt.Errorf("select a probed coordinate system (%s) or probe %s before reviewing the job", strings.Join(keys, ", "), activeWCS)
	} else if !smwContactValid {
		return p, errors.New("place stock and fit the adjustable jaw before running a job")
	} else {
		return p, errors.New("locate stock and set G54 for the current setup")
	}

	// When the machine is already verified Idle, a leftover TargetTool from a
	// previously halted M6 does not mean a tool change is in progress; check
	// ActiveTool and verified TLO consistency instead.
	if t.ActiveTool == nil || *t.ActiveTool < 1 || *t.ActiveTool > 99 ||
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

	inspectRotations := maps.Clone(t.Rotations)
	inspectMachinePos := slices.Clone(t.Status.Report.Machine[:3])
	if wcsRotation != 0 {
		if inspectRotations == nil {
			inspectRotations = map[string]float64{}
		}
		inspectRotations[activeWCS] = 0
		rad := wcsRotation * math.Pi / 180
		cosR, sinR := math.Cos(rad), math.Sin(rad)
		dx := inspectMachinePos[0] - p.Origin[0]
		dy := inspectMachinePos[1] - p.Origin[1]
		inspectMachinePos[0] = p.Origin[0] + dx*cosR + dy*sinR
		inspectMachinePos[1] = p.Origin[1] - dx*sinR + dy*cosR
	}

	opts := gcode.Setup{
		Units: "mm", DistanceMode: "G90", Plane: plane, CoordinateSystem: activeWCS, WorkOffsets: t.Offsets, G92: t.Offsets["G92"],
		TLO: t.CoordinateTLO, Rotations: inspectRotations, MachinePosition: inspectMachinePos,
		Limits: map[string]gcode.Limit{}, IncludeMoves: true, MaxMoves: 500000, AllowMultiTool: p.MultiTool,
	}
	for _, axis := range []string{"X", "Y", "Z"} {
		l := profile.Axes[axis]
		if l.Minimum == nil {
			return p, fmt.Errorf("missing configured %s travel minimum", axis)
		}
		if wcsRotation != 0 && (axis == "X" || axis == "Y") {
			// Travel limits for rotated XY are checked below after applying wcsRotation.
			wideMin, wideMax := -1e6, 1e6
			opts.Limits[axis] = gcode.Limit{Minimum: &wideMin, Maximum: &wideMax, MaxFeed: l.MaxFeed}
		} else {
			lim := axisLimitsForInspection(l)
			if lim.Maximum == nil {
				upper := 0.0
				lim.Maximum = &upper
			}
			opts.Limits[axis] = lim
		}
	}
	p.Program, err = gcode.Inspect(data, opts)
	if err != nil {
		return p, err
	}
	if wcsRotation != 0 {
		checkRotatedXYTravel(&p.Program, p.Origin, wcsRotation, profile)
		p.Diagnostics = append(p.Diagnostics, NewInfo(
			"wcs_rotation_active",
			fmt.Sprintf("%s has an active WCS rotation of %.4f°; machine XY travel limits were verified with rotation applied.", activeWCS, wcsRotation),
			"",
		))
	}
	p.EstimatedSeconds = p.Program.EstimatedSeconds
	if !p.Program.GeometryComplete || p.Program.MotionBlocks == 0 || p.Program.DetailsTruncated || p.Program.MovesTruncated {
		p.Problems = append(p.Problems, "The program needs a complete supported XYZ path.")
		p.Diagnostics = append(p.Diagnostics, NewBlocker("program_incomplete", "The program needs a complete supported XYZ path.", "Check the G-code issues list and verify all moves use supported XYZ syntax."))
	}
	if !slices.Equal(p.Program.CoordinateSystems, []string{activeWCS}) || !slices.Equal(p.Program.Units, []string{"mm"}) {
		msg := fmt.Sprintf("The job must use millimeters and %s.", activeWCS)
		p.Problems = append(p.Problems, msg)
		p.Diagnostics = append(p.Diagnostics, NewBlocker("unsupported_units_or_wcs", msg, fmt.Sprintf("Post-process the program in millimeters (G21) using %s.", activeWCS)))
	}
	if len(p.Program.Tools) > 0 {
		initialTool := toolPlan.InitialTool
		if initialTool == 0 {
			initialTool = p.Program.Tools[0]
		}
		if initialTool != p.Tool {
			msg := fmt.Sprintf("The program starts with T%d, but T%d is loaded.", initialTool, p.Tool)
			p.Problems = append(p.Problems, msg)
			p.Diagnostics = append(p.Diagnostics, NewBlocker(DiagToolMismatch, msg, ""))
		}
	}
	for _, i := range p.Program.Issues {
		if p.MultiTool && i.Code == "tool_change" {
			continue
		}
		msg := fmt.Sprintf("Line %d: %s", i.Line, i.Message)
		if i.Code == "feed_limit" {
			p.Diagnostics = append(p.Diagnostics, DiagnosticItem{
				Code:            i.Code,
				Severity:        SeverityWarning,
				Message:         msg,
				Line:            i.Line,
				SuggestedAction: "Firmware will clamp axis speed to its configured maximum.",
			})
			continue
		}
		if len(p.Problems) == 12 {
			break
		}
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
				zLim := opts.Limits["Z"]
				exceedsUpper := zLim.Maximum != nil && estMax > *zLim.Maximum+0.001
				exceedsLower := zLim.Minimum != nil && estMin < *zLim.Minimum-0.001
				if exceedsUpper || exceedsLower {
					p.Diagnostics = append(p.Diagnostics, NewWarning(
						"multi_tool_estimated_z_limit_exceeded",
						fmt.Sprintf("T%d estimated post-M6 machine Z bounds from stored TLO (%.3f mm): %.3f to %.3f mm exceeds configured Z limits (%.3f to %.3f mm)", toolNum, *def.LastMeasuredTLO, estMin, estMax, *zLim.Minimum, *zLim.Maximum),
						"Lower clearance Z height or shorten tool stickout before resuming after this M6 tool change.",
					))
				} else {
					p.Diagnostics = append(p.Diagnostics, NewInfo(
						"multi_tool_estimated_z_bounds",
						fmt.Sprintf("T%d estimated post-M6 machine Z bounds from stored TLO (%.3f mm): %.3f to %.3f mm", toolNum, *def.LastMeasuredTLO, estMin, estMax),
						"Actual post-M6 Z limits are set by M490.2 tool-setter calibration at tool change.",
					))
				}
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
	if rpm := p.Program.SpindleRPM; rpm != nil {
		maxRPM := 24000.0
		if raw := strings.TrimSpace(profile.Settings["spindle.max_rpm"]); raw != "" {
			if parsed, parseErr := strconv.ParseFloat(raw, 64); parseErr == nil && finite(parsed) && parsed > 0 {
				maxRPM = parsed
			}
		}
		if rpm.Max > maxRPM {
			msg := fmt.Sprintf("Program spindle speed (%.0f RPM) exceeds %.0f RPM.", rpm.Max, maxRPM)
			p.Problems = append(p.Problems, msg)
			p.Diagnostics = append(p.Diagnostics, NewBlocker("spindle_rpm_limit", msg, "Lower the spindle RPM in CAM to stay within the machine limit."))
		} else if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(profile.Model)), "CA1") && rpm.Max > defaultCarveraAirSpindleRPM {
			p.Diagnostics = append(p.Diagnostics, NewWarning(
				"spindle_rpm_above_air_rating",
				fmt.Sprintf("Program commands %.0f RPM, above Carvera Air's %.0f RPM spindle rating; firmware clamps higher speeds and increases chip load.", rpm.Max, defaultCarveraAirSpindleRPM),
				"Use 13,000 RPM or lower for Carvera Air jobs.",
			))
		}
	}
	spindleOn := false
	usesSpindle := false
	for _, action := range p.Program.Actions {
		switch action.Code {
		case "M3", "M4":
			spindleOn = true
			usesSpindle = true
		case "M5":
			spindleOn = false
		}
	}
	p.usesSpindle = usesSpindle
	if spindleOn {
		p.Problems = append(p.Problems, "End the program with M5 to stop the spindle.")
	}

	if len(p.Program.Moves) > 0 {
		first := p.Program.Moves[0]
		minClearZ := 3.0
		if first.MachineCoordinates {
			minClearZ = p.Origin[2] + p.TLO + 3.0
		}
		movesXY := false
		for _, axis := range []int{0, 1} {
			if first.Start[axis] == nil || first.End[axis] == nil || !nearFloat(*first.Start[axis], *first.End[axis], .001) {
				movesXY = true
				break
			}
		}
		zStart := first.Start[2]
		zEnd := first.End[2]
		startAtClearance := zStart != nil && *zStart >= minClearZ-0.001
		endAtClearance := zEnd != nil && *zEnd >= minClearZ-0.001
		if movesXY {
			// Enforce safe start (no XY travel below stock clearance), while allowing
			// a first XY move when Z is already at or above clearance throughout.
			if !startAtClearance {
				p.Problems = append(p.Problems, "Start the program with a Z-only move before moving XY.")
			}
			if !endAtClearance {
				p.Problems = append(p.Problems, "First Z move must end at least 3 mm above the measured stock.")
			}
		} else if !endAtClearance {
			p.Problems = append(p.Problems, "First Z move must end at least 3 mm above the measured stock.")
		}
	}
	clearanceOpts := workspace.ClearanceOptions{
		Tool:                 c.ToolEnvelopeFor(p.Tool),
		ToolEnvelopes:        c.AllToolEnvelopes(),
		CutTools:             c.AllCutTools(),
		SimulateStockRemoval: true,
		ProbedStockTop:       useSMW || (hasProbed && probed.ProbedAxes[2]),
	}
	p.ToolLibraryUsed = clearanceOpts.Tool != nil || len(clearanceOpts.ToolEnvelopes) > 0

	hasPlatePose := false
	if useSMW {
		// Program coordinates locate the cutter tip. The plate's Z estimate
		// was obtained with the calibrated probe and is in its carriage frame.
		zero := p.Origin
		zero[2] += measured.Plan.ProbeTLO
		s.WorkOrigin = workspace.Pose{Position: measured.Plan.Plate.Inverse(zero), Yaw: -measured.Plan.Plate.Yaw}
		hasPlatePose = true
	} else if smwContactValid && hasMeasuredStock && measured.Plan.Revision == s.Revision {
		zero := p.Origin
		zero[2] += measured.Plan.ProbeTLO
		s.WorkOrigin = workspace.Pose{Position: measured.Plan.Plate.Inverse(zero), Yaw: -measured.Plan.Plate.Yaw + wcsRotation}
		hasPlatePose = true
	} else if s.MachineFromPlate != nil && !s.Stock.Removed {
		zero := p.Origin
		zero[2] += probed.ProbeTLO
		s.WorkOrigin = workspace.Pose{Position: s.MachineFromPlate.Inverse(zero), Yaw: -s.MachineFromPlate.Yaw + wcsRotation}
		hasPlatePose = true
	} else if pt, ok := c.ResolvedPlateTransform(); ok && pt.HasJawCal && !s.Stock.Removed {
		zero := p.Origin
		refTLO := pt.ReferenceTLOMM
		if refTLO == 0 {
			refTLO = probed.ProbeTLO
		}
		zero[2] += refTLO
		s.WorkOrigin = workspace.Pose{Position: pt.Pose.Inverse(zero), Yaw: -pt.Pose.Yaw + wcsRotation}
		hasPlatePose = true
	}

	if hasPlatePose {
		rad := wcsRotation * math.Pi / 180
		cosR, sinR := math.Cos(rad), math.Sin(rad)
		normalizeMoves := func(moves []gcode.Move) []gcode.Move {
			out := slices.Clone(moves)
			for i, move := range out {
				if move.MachineCoordinates {
					move.MachineCoordinates = false
					move.CoordinateSystem = "G54"
					convertPt := func(pt [3]*float64) [3]*float64 {
						var res [3]*float64
						if pt[0] != nil && pt[1] != nil {
							dx := *pt[0] - p.Origin[0]
							dy := *pt[1] - p.Origin[1]
							wx := dx*cosR + dy*sinR
							wy := -dx*sinR + dy*cosR
							res[0], res[1] = &wx, &wy
						} else {
							if pt[0] != nil {
								v := *pt[0] - p.Origin[0]
								res[0] = &v
							}
							if pt[1] != nil {
								v := *pt[1] - p.Origin[1]
								res[1] = &v
							}
						}
						if pt[2] != nil {
							v := *pt[2] - (p.Origin[2] + p.TLO)
							res[2] = &v
						}
						return res
					}
					move.Start = convertPt(move.Start)
					move.End = convertPt(move.End)
					out[i] = move
				} else if move.CoordinateSystem == activeWCS {
					move.CoordinateSystem = "G54"
					out[i] = move
				}
			}
			return out
		}

		path := p.Program
		path.Moves = normalizeMoves(path.Moves)

		var precarveMoves []gcode.Move
		for _, priorID := range p.priorJobIDs {
			priorJob, priorErr := c.Record(priorID)
			if priorErr != nil || priorJob.Kind != "job" {
				p.Diagnostics = append(p.Diagnostics, NewWarning(
					"prior_job_unavailable",
					fmt.Sprintf("Could not find prior job %s to pre-carve into remaining stock.", priorID),
					"Check that prior_job_ids references prepared or completed jobs.",
				))
				continue
			}
			priorData, blobErr := c.programBytesForRecord(ctx, priorJob)
			if blobErr != nil || len(priorData) == 0 {
				p.Diagnostics = append(p.Diagnostics, NewWarning(
					"prior_job_unavailable",
					fmt.Sprintf("Could not load program bytes for prior job %s; checking against uncut stock.", priorID),
					"Verify stock clearance visually or use allow_stock_rapid_override if only rapid_into_stock is flagged.",
				))
				continue
			}
			srcOpts := opts
			srcOpts.AllowMultiTool = true
			srcReport, inspErr := gcode.Inspect(priorData, srcOpts)
			if inspErr != nil {
				continue
			}
			added := 0
			for _, m := range normalizeMoves(srcReport.Moves) {
				if m.Motion != "G1" && m.Motion != "G2" && m.Motion != "G3" {
					continue
				}
				if m.Line > 0 {
					m.Line = -m.Line
				} else {
					m.Line = -1
				}
				precarveMoves = append(precarveMoves, m)
				added++
			}
			if added > 0 {
				p.Diagnostics = append(p.Diagnostics, NewInfo(
					"prior_job_stock_precarved",
					fmt.Sprintf("Pre-carved %d cutting moves from prior job %s into the remaining-stock clearance grid.", added, priorID),
					"",
				))
			}
		}
		if job.RestartSourceJobID != "" && job.RestartTargetLine > 1 {
			if srcJob, srcErr := c.Record(job.RestartSourceJobID); srcErr == nil && srcJob.Kind == "job" {
				if srcData, blobErr := c.programBytesForRecord(ctx, srcJob); blobErr == nil && len(srcData) > 0 {
					srcOpts := opts
					srcOpts.AllowMultiTool = true
					if srcReport, inspErr := gcode.Inspect(srcData, srcOpts); inspErr == nil {
						for _, m := range normalizeMoves(srcReport.Moves) {
							if m.Line >= job.RestartTargetLine {
								continue
							}
							if m.Motion != "G1" && m.Motion != "G2" && m.Motion != "G3" {
								continue
							}
							if m.Line > 0 {
								m.Line = -m.Line
							} else {
								m.Line = -1
							}
							precarveMoves = append(precarveMoves, m)
						}
						if len(precarveMoves) > 0 {
							p.Diagnostics = append(p.Diagnostics, NewInfo(
								"restart_stock_precarved",
								fmt.Sprintf("Pre-carved %d cutting moves from lines 1–%d of source job %s into the remaining-stock clearance grid.", len(precarveMoves), job.RestartTargetLine-1, job.RestartSourceJobID),
								"",
							))
						}
					}
				} else {
					p.Diagnostics = append(p.Diagnostics, NewWarning(
						"restart_source_unavailable",
						fmt.Sprintf("Could not load source program %s to pre-carve lines 1–%d; checking against uncut stock.", job.RestartSourceJobID, job.RestartTargetLine-1),
						"Verify stock clearance visually or use allow_stock_rapid_override if only rapid_into_stock is flagged.",
					))
				}
			}
		}

		checkPath := path
		if len(precarveMoves) > 0 {
			checkPath.Moves = append(precarveMoves, path.Moves...)
			checkPath.MotionBlocks = path.MotionBlocks + len(precarveMoves)
		}
		clearance := workspace.CheckProgramMoves(s, checkPath, clearanceOpts)
		if len(precarveMoves) > 0 {
			filteredChecked := make([]workspace.MoveCheck, 0, len(path.Moves))
			for _, mc := range clearance.CheckedMoves {
				if mc.Line > 0 {
					filteredChecked = append(filteredChecked, mc)
				}
			}
			clearance.CheckedMoves = filteredChecked
			filteredIssues := make([]workspace.ClearanceIssue, 0, len(clearance.Issues))
			for _, iss := range clearance.Issues {
				if iss.Line > 0 {
					filteredIssues = append(filteredIssues, iss)
				}
			}
			clearance.Issues = filteredIssues
			filteredSkipped := make([]gcode.Issue, 0, len(clearance.Skipped))
			for _, sk := range clearance.Skipped {
				if sk.Line > 0 {
					filteredSkipped = append(filteredSkipped, sk)
				}
			}
			clearance.Skipped = filteredSkipped
		}
		p.Clearance = &clearance
		p.ClearanceIssues = clearance.Issues
		p.UncheckedMoves = len(clearance.Skipped) + clearance.UnrecordedBlocks

		hasOtherBlockers := len(p.Problems) > 0
		stockRapidCount := 0
		for _, issue := range clearance.Issues {
			if issue.Code == "rapid_into_stock" {
				stockRapidCount++
			} else {
				hasOtherBlockers = true
			}
		}
		overridePermitted := stockRapidCount > 0 && !hasOtherBlockers
		p.StockRapidOverrideAllowed = overridePermitted
		overrideActive := overridePermitted && opt.AllowStockRapidOverride
		p.StockRapidOverridden = overrideActive

		for _, issue := range clearance.Issues {
			if overrideActive && issue.Code == "rapid_into_stock" {
				p.Diagnostics = append(p.Diagnostics, DiagnosticItem{
					Code:            issue.Code,
					Severity:        SeverityWarning,
					Message:         issue.Message + " (acknowledged via stock rapid override)",
					Line:            issue.Line,
					Coordinates:     []float64{issue.StartPlate[0], issue.StartPlate[1], issue.StartPlate[2]},
					SuggestedAction: SuggestedActionFor(issue.Code),
				})
				continue
			}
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
	} else {
		p.Diagnostics = append(p.Diagnostics, NewInfo(
			"fixture_clearance_unchecked",
			fmt.Sprintf("Fixture clearance was not checked against SMW jaws because %s was set by 3D probing without an indicated plate registration.", activeWCS),
			"Verify clamp, vise, and spoilboard clearance visually before starting the job.",
		))
	}
	if p.usesSpindle && p.lidClosed != nil && !*p.lidClosed {
		p.Problems = append(p.Problems, lidOpenReviewProblem)
		p.Diagnostics = append(p.Diagnostics, BlockerLidOpen(lidOpenReviewProblem))
	}
	return p, nil
}

func checkRotatedXYTravel(program *gcode.Report, origin workspace.Vec3, angleDeg float64, profile MachineProfile) {
	rad := angleDeg * math.Pi / 180
	cosR, sinR := math.Cos(rad), math.Sin(rad)

	xLim := profile.Axes["X"]
	yLim := profile.Axes["Y"]
	xMaxLim, yMaxLim := 0.0, 0.0
	if xLim.Maximum != nil {
		xMaxLim = *xLim.Maximum
	}
	if yLim.Maximum != nil {
		yMaxLim = *yLim.Maximum
	}

	var hasX, hasY bool
	var xExt, yExt gcode.Extent
	recordXY := func(line int, mx, my float64, reportedX, reportedY *bool) {
		if !hasX {
			xExt = gcode.Extent{Min: mx, Max: mx}
			hasX = true
		} else {
			xExt.Min = math.Min(xExt.Min, mx)
			xExt.Max = math.Max(xExt.Max, mx)
		}
		if !hasY {
			yExt = gcode.Extent{Min: my, Max: my}
			hasY = true
		} else {
			yExt.Min = math.Min(yExt.Min, my)
			yExt.Max = math.Max(yExt.Max, my)
		}
		if !*reportedX {
			if xLim.Minimum != nil && mx < *xLim.Minimum {
				program.Issues = append(program.Issues, gcode.Issue{Line: line, Code: "travel_limit", Message: fmt.Sprintf("X %.4f mm is below minimum %.4f", mx, *xLim.Minimum)})
				*reportedX = true
			} else if mx > xMaxLim {
				program.Issues = append(program.Issues, gcode.Issue{Line: line, Code: "travel_limit", Message: fmt.Sprintf("X %.4f mm is above maximum %.4f", mx, xMaxLim)})
				*reportedX = true
			}
		}
		if !*reportedY {
			if yLim.Minimum != nil && my < *yLim.Minimum {
				program.Issues = append(program.Issues, gcode.Issue{Line: line, Code: "travel_limit", Message: fmt.Sprintf("Y %.4f mm is below minimum %.4f", my, *yLim.Minimum)})
				*reportedY = true
			} else if my > yMaxLim {
				program.Issues = append(program.Issues, gcode.Issue{Line: line, Code: "travel_limit", Message: fmt.Sprintf("Y %.4f mm is above maximum %.4f", my, yMaxLim)})
				*reportedY = true
			}
		}
	}

	for _, mv := range program.Moves {
		pts := sampleMoveXYPoints(mv)
		var reportedX, reportedY bool
		for _, pt := range pts {
			var mx, my float64
			if mv.MachineCoordinates {
				mx, my = pt[0], pt[1]
			} else {
				mx = origin[0] + pt[0]*cosR - pt[1]*sinR
				my = origin[1] + pt[0]*sinR + pt[1]*cosR
			}
			recordXY(mv.Line, mx, my, &reportedX, &reportedY)
		}
	}

	if program.MachineBounds == nil {
		program.MachineBounds = map[string]gcode.Extent{}
	}
	if hasX {
		program.MachineBounds["X"] = xExt
	}
	if hasY {
		program.MachineBounds["Y"] = yExt
	}
}

func sampleMoveXYPoints(mv gcode.Move) [][2]float64 {
	if mv.Arc != nil && mv.Start[0] != nil && mv.Start[1] != nil && mv.End[0] != nil && mv.End[1] != nil {
		uAxis, vAxis := 0, 1
		switch mv.Arc.Plane {
		case "G18":
			uAxis, vAxis = 2, 0
		case "G19":
			uAxis, vAxis = 1, 2
		}
		steps := int(math.Ceil(mv.Arc.Sweep / (math.Pi / 18)))
		if steps < 16 {
			steps = 16
		}
		if steps > 512 {
			steps = 512
		}
		start := [3]float64{*mv.Start[0], *mv.Start[1], 0}
		end := [3]float64{*mv.End[0], *mv.End[1], 0}
		if mv.Start[2] != nil {
			start[2] = *mv.Start[2]
		}
		if mv.End[2] != nil {
			end[2] = *mv.End[2]
		}
		pts := make([][2]float64, 0, steps+1)
		for k := 0; k <= steps; k++ {
			frac := float64(k) / float64(steps)
			theta := mv.Arc.StartAngle + frac*mv.Arc.Sweep
			if mv.Arc.Clockwise {
				theta = mv.Arc.StartAngle - frac*mv.Arc.Sweep
			}
			pt := [3]float64{
				start[0] + (end[0]-start[0])*frac,
				start[1] + (end[1]-start[1])*frac,
				start[2] + (end[2]-start[2])*frac,
			}
			pt[uAxis] = mv.Arc.Center[0] + mv.Arc.Radius*math.Cos(theta)
			pt[vAxis] = mv.Arc.Center[1] + mv.Arc.Radius*math.Sin(theta)
			pts = append(pts, [2]float64{pt[0], pt[1]})
		}
		return pts
	}
	var pts [][2]float64
	if mv.Start[0] != nil && mv.Start[1] != nil {
		pts = append(pts, [2]float64{*mv.Start[0], *mv.Start[1]})
	}
	if mv.End[0] != nil && mv.End[1] != nil {
		pts = append(pts, [2]float64{*mv.End[0], *mv.End[1]})
	}
	return pts
}

func nearFloat(a, b, tol float64) bool { return a-b <= tol && b-a <= tol }

func stripLidOpenReviewFindings(r JobReview) JobReview {
	if len(r.Problems) > 0 {
		filtered := make([]string, 0, len(r.Problems))
		for _, prob := range r.Problems {
			if prob != lidOpenReviewProblem {
				filtered = append(filtered, prob)
			}
		}
		r.Problems = filtered
	}
	if len(r.Diagnostics) > 0 {
		filtered := make([]DiagnosticItem, 0, len(r.Diagnostics))
		for _, diag := range r.Diagnostics {
			if diag.Code == DiagLidOpen && diag.Message == lidOpenReviewProblem {
				continue
			}
			filtered = append(filtered, diag)
		}
		if len(filtered) == 0 {
			r.Diagnostics = nil
		} else {
			r.Diagnostics = filtered
		}
	}
	return r
}

func sameJobReview(prior, current JobReview) bool {
	if !nearVec3(prior.position, current.position, 0.005) {
		return false
	}
	// Never allow a spindle program to start while the enclosure lid is open.
	if current.usesSpindle && current.lidClosed != nil && !*current.lidClosed {
		return false
	}
	// Allow reviewing with the lid open, then closing the lid before StartReviewedJob.
	if prior.lidClosed != nil && !*prior.lidClosed && current.lidClosed != nil && *current.lidClosed {
		prior = stripLidOpenReviewFindings(prior)
	}
	current.ID, current.Expires = prior.ID, prior.Expires
	current.position = prior.position
	current.cover = prior.cover
	current.lidClosed = prior.lidClosed
	return reflect.DeepEqual(prior, current)
}
