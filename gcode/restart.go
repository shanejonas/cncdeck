package gcode

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	maxRestartClearanceAbsMM = 1000.0
	maxRestartPlungeFeedMM   = 10000.0
	defaultEXTPower          = 100.0
)

// ReconstructedModal holds the active CNC modal state immediately before the
// target restart line. Coordinates and feed are normalized to millimeters and
// mm/min regardless of whether the source program uses G20 or G21.
type ReconstructedModal struct {
	Units            string      `json:"units"`
	DistanceMode     string      `json:"distance_mode"`
	Plane            string      `json:"plane"`
	CoordinateSystem string      `json:"coordinate_system"`
	Motion           string      `json:"motion"`
	Tool             int         `json:"tool"`
	SpindleState     string      `json:"spindle_state"`
	SpindleRPM       float64     `json:"spindle_rpm"`
	FeedMMMin        float64     `json:"feed_mm_min"`
	EXTOn            bool        `json:"ext_on"`
	EXTPower         float64     `json:"ext_power"`
	PositionXYZ      [3]*float64 `json:"position_xyz_mm"`
}

// RestartPlan describes a self-contained mid-job restart program and the
// modal state reconstructed from lines 1..(TargetLine-1) of the source program.
type RestartPlan struct {
	SourceSHA256   string             `json:"source_sha256"`
	TargetLine     int                `json:"target_line"`
	TotalLines     int                `json:"total_lines"`
	ClearanceZMM   float64            `json:"clearance_z_mm"`
	SafePlungeFeed float64            `json:"safe_plunge_feed_mm_min"`
	Modal          ReconstructedModal `json:"modal"`
	LeadInCommands []string           `json:"lead_in_commands"`
	ResumeXYZ      [3]float64         `json:"resume_xyz_mm"`
	RemainingLines int                `json:"remaining_lines"`
	Program        string             `json:"program"`
	ProgramSHA256  string             `json:"program_sha256"`
	Warnings       []string           `json:"warnings"`
}

// BuildRestartProgram reconstructs active modal state through targetLine-1 and
// generates a self-contained restart program that retracts safely to
// clearanceZMM, restores tool/EXT/spindle state, rapids in XY to ResumeXYZ,
// plunges at plungeFeedMMMin, restores feed and motion mode, and appends the
// original program lines from targetLine through the end of the file.
func BuildRestartProgram(data []byte, targetLine int, clearanceZMM float64, plungeFeedMMMin float64) (RestartPlan, error) {
	if len(data) == 0 || len(data) > MaxBytes {
		return RestartPlan{}, errors.New("program must contain 1–33554432 bytes")
	}
	if !finite(clearanceZMM) || math.Abs(clearanceZMM) > maxRestartClearanceAbsMM {
		return RestartPlan{}, fmt.Errorf("clearance Z must be finite and within ±%.0f mm", maxRestartClearanceAbsMM)
	}
	if !finite(plungeFeedMMMin) || plungeFeedMMMin <= 0 || plungeFeedMMMin > maxRestartPlungeFeedMM {
		return RestartPlan{}, fmt.Errorf("plunge feed must be positive and at most %.0f mm/min", maxRestartPlungeFeedMM)
	}

	lines := strings.Split(string(data), "\n")
	totalLines := len(lines)
	if targetLine < 1 || targetLine > totalLines {
		return RestartPlan{}, fmt.Errorf("target line %d is out of range 1..%d", targetLine, totalLines)
	}

	modal := ReconstructedModal{
		Plane:        "G17",
		SpindleState: "M5",
	}
	warnings := []string{}
	ended := false
	endLine := 0
	endCode := ""
	clearedByM6OrG53 := [3]bool{}

	for i := 0; i < targetLine-1; i++ {
		lineNum := i + 1
		if len(lines[i]) > 8192 {
			return RestartPlan{}, fmt.Errorf("line %d: exceeds 8192 bytes", lineNum)
		}
		ws, err := words(lines[i])
		if err != nil {
			return RestartPlan{}, fmt.Errorf("line %d: %w", lineNum, err)
		}
		if len(ws) == 0 {
			continue
		}
		if ended {
			return RestartPlan{}, fmt.Errorf("target line %d is past program end (%s on line %d)", targetLine, endCode, endLine)
		}

		machineBlock := false
		isDwell := false
		isEXTOn := false
		hasM6 := false
		hasS := false
		var sVal float64
		hasF := false
		var fVal float64
		axisSet := [3]bool{}
		axisVal := [3]float64{}

		for _, w := range ws {
			switch w.letter {
			case 'G':
				g := code('G', w.value)
				switch {
				case g == "G20":
					modal.Units = "inch"
				case g == "G21":
					modal.Units = "mm"
				case g == "G90" || g == "G91":
					modal.DistanceMode = g
				case g == "G17" || g == "G18" || g == "G19":
					modal.Plane = g
				case wcs(g):
					if modal.CoordinateSystem != "" && modal.CoordinateSystem != g {
						modal.PositionXYZ = [3]*float64{}
						clearedByM6OrG53 = [3]bool{}
					}
					modal.CoordinateSystem = g
				case g == "G0" || g == "G1" || g == "G2" || g == "G3":
					modal.Motion = g
				case g == "G53":
					machineBlock = true
				case g == "G4":
					isDwell = true
				}
			case 'M':
				m := code('M', w.value)
				switch m {
				case "M2", "M30":
					ended = true
					endLine = lineNum
					endCode = m
				case "M3", "M4":
					modal.SpindleState = m
				case "M5":
					modal.SpindleState = "M5"
				case "M6":
					hasM6 = true
				case "M851":
					isEXTOn = true
					modal.EXTOn = true
				case "M852":
					modal.EXTOn = false
				}
			case 'T':
				if math.Trunc(w.value) == w.value && w.value >= 0 && w.value <= 999999 {
					modal.Tool = int(w.value)
				}
			case 'S':
				hasS = true
				sVal = w.value
			case 'F':
				hasF = true
				fVal = w.value
			case 'X':
				axisSet[0] = true
				axisVal[0] = w.value
			case 'Y':
				axisSet[1] = true
				axisVal[1] = w.value
			case 'Z':
				axisSet[2] = true
				axisVal[2] = w.value
			}
		}

		scale := 1.0
		if modal.Units == "inch" {
			scale = 25.4
		}

		if hasM6 {
			// Tool change invalidates prior work-frame position until re-established.
			modal.PositionXYZ = [3]*float64{}
			clearedByM6OrG53 = [3]bool{true, true, true}
		}
		if isEXTOn {
			if hasS && sVal >= 0 {
				modal.EXTPower = sVal
			} else if modal.EXTPower == 0 {
				modal.EXTPower = defaultEXTPower
			}
		} else if hasS && !isDwell && sVal >= 0 {
			modal.SpindleRPM = sVal
		}
		if hasF && fVal > 0 {
			modal.FeedMMMin = fVal * scale
		}

		if isDwell {
			continue
		}
		if machineBlock {
			for a := 0; a < 3; a++ {
				if axisSet[a] {
					modal.PositionXYZ[a] = nil
					clearedByM6OrG53[a] = true
				}
			}
			continue
		}
		for a := 0; a < 3; a++ {
			if !axisSet[a] {
				continue
			}
			v := axisVal[a] * scale
			if modal.DistanceMode == "G91" {
				if modal.PositionXYZ[a] == nil {
					continue
				}
				modal.PositionXYZ[a] = ptr(*modal.PositionXYZ[a] + v)
				clearedByM6OrG53[a] = false
			} else {
				modal.PositionXYZ[a] = ptr(v)
				clearedByM6OrG53[a] = false
			}
		}
	}

	if ended {
		return RestartPlan{}, fmt.Errorf("target line %d is past program end (%s on line %d)", targetLine, endCode, endLine)
	}

	if len(lines[targetLine-1]) > 8192 {
		return RestartPlan{}, fmt.Errorf("line %d: exceeds 8192 bytes", targetLine)
	}
	targetWords, err := words(lines[targetLine-1])
	if err != nil {
		return RestartPlan{}, fmt.Errorf("line %d: %w", targetLine, err)
	}

	if modal.Units == "" {
		modal.Units = "mm"
		warnings = append(warnings, "Units (G20/G21) were not set before the target line; defaulting to millimeters (G21).")
	}
	if modal.DistanceMode == "" {
		modal.DistanceMode = "G90"
		warnings = append(warnings, "Distance mode (G90/G91) was not set before the target line; defaulting to absolute (G90).")
	}
	if modal.CoordinateSystem == "" {
		modal.CoordinateSystem = "G54"
		warnings = append(warnings, "Coordinate system (G54–G59) was not set before the target line; defaulting to G54.")
	}

	// Inspect targetLine for op-boundary commands, explicit XYZ, and motion/arc words.
	targetUnits := modal.Units
	targetDistance := modal.DistanceMode
	targetMachineBlock := false
	targetIsDwell := false
	targetHasMotion := false
	targetHasArcWord := false
	targetHasX, targetHasY, targetHasZ := false, false, false
	var targetXVal, targetYVal, targetZVal float64
	targetHasM5 := false
	targetHasM6 := false
	targetHasEnd := false
	targetHasSpindleStart := false
	targetHasTool := false
	targetHasEXT := false
	targetHasF := false
	for _, w := range targetWords {
		switch w.letter {
		case 'G':
			g := code('G', w.value)
			switch g {
			case "G20":
				targetUnits = "inch"
			case "G21":
				targetUnits = "mm"
			case "G90", "G91":
				targetDistance = g
			case "G0", "G1", "G2", "G3":
				targetHasMotion = true
			case "G53":
				targetMachineBlock = true
			case "G4":
				targetIsDwell = true
			}
		case 'M':
			switch code('M', w.value) {
			case "M5":
				targetHasM5 = true
			case "M6":
				targetHasM6 = true
			case "M2", "M30":
				targetHasEnd = true
			case "M3", "M4":
				targetHasSpindleStart = true
			case "M851", "M852":
				targetHasEXT = true
			}
		case 'T':
			if math.Trunc(w.value) == w.value && w.value >= 0 && w.value <= 999999 {
				targetHasTool = true
			}
		case 'F':
			targetHasF = true
		case 'I', 'J', 'K', 'R':
			targetHasArcWord = true
		case 'X':
			targetHasX = true
			targetXVal = w.value
		case 'Y':
			targetHasY = true
			targetYVal = w.value
		case 'Z':
			targetHasZ = true
			targetZVal = w.value
		}
	}

	targetScale := 1.0
	if targetUnits == "inch" {
		targetScale = 25.4
	}
	xyUnknown := modal.PositionXYZ[0] == nil || modal.PositionXYZ[1] == nil
	zUnknown := modal.PositionXYZ[2] == nil
	allMissingXYCleared := (!xyUnknown) ||
		((modal.PositionXYZ[0] != nil || clearedByM6OrG53[0]) &&
			(modal.PositionXYZ[1] != nil || clearedByM6OrG53[1]))
	allMissingZCleared := (!zUnknown) || clearedByM6OrG53[2]

	targetIsCommentOrBlank := len(targetWords) == 0
	targetHasAxis := targetHasX || targetHasY || targetHasZ
	targetIsMotionLine := !targetIsDwell && (targetHasAxis || targetHasArcWord)
	targetIsOpControl := targetHasM6 || targetHasM5 || targetHasEnd || targetMachineBlock
	targetIsZOnlyAbs := !targetMachineBlock && !targetIsDwell && targetDistance == "G90" &&
		targetHasZ && !targetHasX && !targetHasY && !targetHasArcWord
	targetIsSafeRetract := targetMachineBlock || (targetIsZOnlyAbs && targetZVal*targetScale >= clearanceZMM)
	targetIsExplicitAbsXY := !targetMachineBlock && !targetIsDwell && targetDistance == "G90" && targetHasX && targetHasY
	targetIsOpHeader := targetHasTool || targetHasSpindleStart

	allowUnknownXY := targetIsOpControl ||
		targetIsCommentOrBlank ||
		targetIsSafeRetract ||
		targetIsExplicitAbsXY ||
		targetIsOpHeader ||
		(allMissingXYCleared && (!targetIsMotionLine || targetIsZOnlyAbs))

	if xyUnknown && !allowUnknownXY {
		return RestartPlan{}, fmt.Errorf("cannot restart at line %d: X and Y position must be known before the target line", targetLine)
	}

	startsWithM6, stopsBeforeCut := peekRemainingBoundary(lines[targetLine-1:], clearanceZMM, modal.Units, modal.DistanceMode)

	hasExplicitTargetZ := targetHasZ && !targetMachineBlock && !targetIsDwell && targetDistance == "G90"
	opBoundaryAllowsUnknownZ := targetIsOpControl ||
		targetIsSafeRetract ||
		targetIsOpHeader ||
		startsWithM6 ||
		stopsBeforeCut ||
		(xyUnknown && allowUnknownXY) ||
		(allMissingZCleared && (!targetIsMotionLine || targetIsExplicitAbsXY || targetIsZOnlyAbs))

	var resumeZ float64
	hasResumeZ := false
	if modal.PositionXYZ[2] != nil {
		resumeZ = *modal.PositionXYZ[2]
		hasResumeZ = true
	} else if hasExplicitTargetZ {
		resumeZ = targetZVal * targetScale
		hasResumeZ = true
		if !opBoundaryAllowsUnknownZ {
			warnings = append(warnings, fmt.Sprintf("Z position was unknown before line %d; using explicit target-line Z (%.3f mm).", targetLine, resumeZ))
		}
	} else if !opBoundaryAllowsUnknownZ {
		return RestartPlan{}, fmt.Errorf("cannot restart at line %d: Z position is unknown before the target line and not explicitly specified in absolute mode on the target line", targetLine)
	}

	effectiveClearanceZ := clearanceZMM
	if hasResumeZ && effectiveClearanceZ < resumeZ {
		warnings = append(warnings, fmt.Sprintf("Requested clearance Z (%.3f mm) is below resume Z (%.3f mm); raised clearance retract to %.3f mm.", clearanceZMM, resumeZ, resumeZ))
		effectiveClearanceZ = resumeZ
	}

	var resumeXYZ [3]float64
	if !xyUnknown {
		resumeXYZ[0] = *modal.PositionXYZ[0]
		resumeXYZ[1] = *modal.PositionXYZ[1]
	} else if targetIsExplicitAbsXY {
		resumeXYZ[0] = targetXVal * targetScale
		resumeXYZ[1] = targetYVal * targetScale
	}
	if hasResumeZ {
		resumeXYZ[2] = resumeZ
	} else {
		resumeXYZ[2] = effectiveClearanceZ
	}

	spindleStoppedBelowClearance := modal.SpindleState == "M5" && (!hasResumeZ || resumeZ < effectiveClearanceZ)
	skipXYPlunge := xyUnknown ||
		!hasResumeZ ||
		targetIsOpControl ||
		targetIsSafeRetract ||
		targetIsOpHeader ||
		startsWithM6 ||
		stopsBeforeCut ||
		spindleStoppedBelowClearance ||
		(modal.SpindleState == "M5" && !targetIsMotionLine)

	if spindleStoppedBelowClearance && targetIsMotionLine && !targetIsOpControl && !targetIsSafeRetract && !startsWithM6 && !stopsBeforeCut {
		warnings = append(warnings, fmt.Sprintf("Spindle is stopped (M5) before line %d; omitted lead-in XY positioning and Z plunge to avoid plunging a non-spinning tool.", targetLine))
	}

	unitCode := "G21"
	unitDiv := 1.0
	if modal.Units == "inch" {
		unitCode = "G20"
		unitDiv = 25.4
	}

	skipToolRestore := startsWithM6 || targetHasM6 || targetHasTool || targetHasM5 || targetHasEnd
	skipEXTRestore := startsWithM6 || stopsBeforeCut || targetHasM6 || targetHasM5 || targetHasEnd || targetHasEXT
	skipSpindleRestore := startsWithM6 || stopsBeforeCut || targetHasM6 || targetHasM5 || targetHasEnd || targetHasSpindleStart

	leadIn := make([]string, 0, 12)
	// 1. Comment header
	leadIn = append(leadIn, fmt.Sprintf("(CNCdeck safe restart from line %d)", targetLine))
	// 2. Modal setup (always G90 during lead-in so positioning coordinates are absolute)
	leadIn = append(leadIn, fmt.Sprintf("%s G90 %s %s", unitCode, modal.Plane, modal.CoordinateSystem))
	// 3. Safe initial Z-only retract to clearanceZMM
	leadIn = append(leadIn, fmt.Sprintf("G0 Z%s", formatGCodeNumber(effectiveClearanceZ/unitDiv)))
	// 4. Tool declaration if tool > 0 (omitted at/before M6, M5, or program end)
	if modal.Tool > 0 && !skipToolRestore {
		leadIn = append(leadIn, fmt.Sprintf("T%d", modal.Tool))
	}
	// 5. EXT vacuum on if active (omitted at/before M6, M5, or program end)
	if modal.EXTOn && !skipEXTRestore {
		power := modal.EXTPower
		if power <= 0 {
			power = defaultEXTPower
		}
		leadIn = append(leadIn, fmt.Sprintf("M851 S%s", formatGCodeNumber(power)))
	}
	// 6. Spindle start + 2-second spin-up dwell if spindle was running.
	// Carvera Air runs Smoothieware in GRBL mode where G4 P<seconds> dwells in
	// seconds; gcode.Inspect accepts both G4 P and G4 S dwell forms.
	if (modal.SpindleState == "M3" || modal.SpindleState == "M4") && !skipSpindleRestore {
		if modal.SpindleRPM > 0 {
			leadIn = append(leadIn, fmt.Sprintf("%s S%s", modal.SpindleState, formatGCodeNumber(modal.SpindleRPM)))
		} else {
			leadIn = append(leadIn, modal.SpindleState)
			warnings = append(warnings, "Spindle was active before target line with S0 or unspecified RPM; verify spindle speed before running.")
		}
		leadIn = append(leadIn, "G4 P2")
	}

	if !skipXYPlunge {
		// 7. Rapid XY at clearanceZMM to ResumeXYZ.XY
		leadIn = append(leadIn, fmt.Sprintf("G0 X%s Y%s", formatGCodeNumber(resumeXYZ[0]/unitDiv), formatGCodeNumber(resumeXYZ[1]/unitDiv)))
		// 8. Controlled plunge + restore cutting feed and active motion mode
		leadIn = append(leadIn, fmt.Sprintf("G1 Z%s F%s", formatGCodeNumber(resumeXYZ[2]/unitDiv), formatGCodeNumber(plungeFeedMMMin/unitDiv)))

		switch modal.Motion {
		case "G0":
			if modal.FeedMMMin > 0 {
				leadIn = append(leadIn, fmt.Sprintf("G0 F%s", formatGCodeNumber(modal.FeedMMMin/unitDiv)))
			} else {
				leadIn = append(leadIn, "G0")
			}
		case "G1":
			if modal.FeedMMMin > 0 {
				leadIn = append(leadIn, fmt.Sprintf("G1 F%s", formatGCodeNumber(modal.FeedMMMin/unitDiv)))
			} else {
				warnings = append(warnings, "No cutting feed was set before the target line; plunge feed remains active until the program specifies F.")
			}
		case "G2", "G3":
			if modal.FeedMMMin > 0 {
				leadIn = append(leadIn, fmt.Sprintf("F%s", formatGCodeNumber(modal.FeedMMMin/unitDiv)))
			}
		default:
			if modal.FeedMMMin > 0 {
				leadIn = append(leadIn, fmt.Sprintf("F%s", formatGCodeNumber(modal.FeedMMMin/unitDiv)))
			}
		}
	} else if !startsWithM6 && !stopsBeforeCut && !targetHasM6 && !targetHasM5 && !targetHasEnd {
		// Restore modal feed/motion when continuing motion without a plunge lead-in.
		if modal.Motion == "G1" && targetIsMotionLine && !targetHasMotion {
			if modal.FeedMMMin > 0 {
				leadIn = append(leadIn, fmt.Sprintf("G1 F%s", formatGCodeNumber(modal.FeedMMMin/unitDiv)))
			} else {
				leadIn = append(leadIn, "G1")
			}
		} else if modal.FeedMMMin > 0 && targetIsMotionLine && !targetHasF {
			leadIn = append(leadIn, fmt.Sprintf("F%s", formatGCodeNumber(modal.FeedMMMin/unitDiv)))
		}
	}

	if modal.DistanceMode == "G91" && !startsWithM6 && !targetHasM6 && !targetHasEnd {
		leadIn = append(leadIn, "G91")
		warnings = append(warnings, "Program uses incremental distance mode (G91) at the target line; verify tool position before resuming.")
	}

	// 9. Original lines from targetLine through end of program.
	// Lead-in always ends in G0 or G1; if modal.Motion before targetLine was G2
	// or G3 and the first remaining motion line uses arc words without an
	// explicit motion code, inject the saved G2/G3 onto that line so the arc
	// executes in the intended direction and passes gcode.Inspect.
	remaining := append([]string(nil), lines[targetLine-1:]...)
	if modal.Motion == "G2" || modal.Motion == "G3" {
		for idx, ln := range remaining {
			ws, wErr := words(ln)
			if wErr != nil || len(ws) == 0 {
				continue
			}
			lineHasMotion := false
			lineHasArcWord := false
			lineHasAxis := false
			lineIsDwell := false
			lineStops := false
			for _, w := range ws {
				switch w.letter {
				case 'G':
					g := code('G', w.value)
					switch g {
					case "G0", "G1", "G2", "G3":
						lineHasMotion = true
					case "G4":
						lineIsDwell = true
					}
				case 'M':
					m := code('M', w.value)
					if m == "M2" || m == "M30" || m == "M6" {
						lineStops = true
					}
				case 'X', 'Y', 'Z':
					lineHasAxis = true
				case 'I', 'J', 'K', 'R':
					lineHasArcWord = true
				}
			}
			if lineStops || lineHasMotion {
				break
			}
			if lineIsDwell {
				continue
			}
			if lineHasArcWord {
				remaining[idx] = injectMotionCode(ln, modal.Motion)
				break
			}
			if lineHasAxis {
				break
			}
		}
	}

	allLines := make([]string, 0, len(leadIn)+len(remaining))
	allLines = append(allLines, leadIn...)
	allLines = append(allLines, remaining...)
	program := strings.Join(allLines, "\n")

	return RestartPlan{
		SourceSHA256:   fmt.Sprintf("%x", sha256.Sum256(data)),
		TargetLine:     targetLine,
		TotalLines:     totalLines,
		ClearanceZMM:   effectiveClearanceZ,
		SafePlungeFeed: plungeFeedMMMin,
		Modal:          modal,
		LeadInCommands: leadIn,
		ResumeXYZ:      resumeXYZ,
		RemainingLines: len(remaining),
		Program:        program,
		ProgramSHA256:  fmt.Sprintf("%x", sha256.Sum256([]byte(program))),
		Warnings:       warnings,
	}, nil
}

// peekRemainingBoundary scans remaining lines starting at targetLine to detect
// whether the program immediately enters a tool change (M6) or stops
// (M5/M2/M30/M6) before any XY or below-clearance Z motion.
func peekRemainingBoundary(remaining []string, clearanceZMM float64, initialUnits, initialDistance string) (startsWithM6 bool, stopsBeforeCut bool) {
	units := initialUnits
	dist := initialDistance
	if dist == "" {
		dist = "G90"
	}
	sawStop := false
	for _, ln := range remaining {
		ws, err := words(ln)
		if err != nil || len(ws) == 0 {
			continue
		}
		var hasM6, hasM5, hasEnd, hasSpindleStart, hasG53, hasDwell bool
		var hasX, hasY, hasZ, hasArc bool
		var zVal float64
		for _, w := range ws {
			switch w.letter {
			case 'G':
				g := code('G', w.value)
				switch g {
				case "G20":
					units = "inch"
				case "G21":
					units = "mm"
				case "G90", "G91":
					dist = g
				case "G53":
					hasG53 = true
				case "G4":
					hasDwell = true
				}
			case 'M':
				switch code('M', w.value) {
				case "M6":
					hasM6 = true
				case "M5":
					hasM5 = true
				case "M2", "M30":
					hasEnd = true
				case "M3", "M4":
					hasSpindleStart = true
				}
			case 'X':
				hasX = true
			case 'Y':
				hasY = true
			case 'Z':
				hasZ = true
				zVal = w.value
			case 'I', 'J', 'K', 'R':
				hasArc = true
			}
		}
		if hasM6 {
			return true, true
		}
		if hasEnd {
			return false, true
		}
		if hasM5 {
			sawStop = true
			continue
		}
		if hasSpindleStart {
			return false, sawStop
		}
		if hasDwell || hasG53 {
			continue
		}
		if hasX || hasY || hasArc {
			return false, sawStop
		}
		if hasZ {
			scale := 1.0
			if units == "inch" {
				scale = 25.4
			}
			if dist == "G90" && zVal*scale >= clearanceZMM {
				continue
			}
			return false, sawStop
		}
	}
	return false, sawStop
}

// injectMotionCode inserts an explicit motion code (such as G2 or G3) onto line
// after any leading whitespace, parenthesized comments, and N line number.
func injectMotionCode(line, motion string) string {
	i := 0
	n := len(line)
	for i < n {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if line[i] == '(' {
			depth := 0
			for i < n {
				if line[i] == '(' {
					depth++
				} else if line[i] == ')' {
					depth--
					i++
					if depth == 0 {
						break
					}
					continue
				}
				i++
			}
			continue
		}
		if line[i] == 'N' || line[i] == 'n' {
			j := i + 1
			for j < n && ((line[j] >= '0' && line[j] <= '9') || line[j] == '.' || line[j] == '+' || line[j] == '-') {
				j++
			}
			if j > i+1 {
				i = j
				continue
			}
		}
		break
	}
	prefix := line[:i]
	suffix := line[i:]
	if len(prefix) > 0 && prefix[len(prefix)-1] != ' ' && prefix[len(prefix)-1] != '\t' {
		prefix += " "
	}
	return prefix + motion + " " + suffix
}

func formatGCodeNumber(v float64) string {
	rounded := math.Round(v*10000) / 10000
	if rounded == 0 {
		rounded = 0
	}
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}
