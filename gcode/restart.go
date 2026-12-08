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
			} else {
				modal.PositionXYZ[a] = ptr(v)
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

	if modal.PositionXYZ[0] == nil || modal.PositionXYZ[1] == nil {
		return RestartPlan{}, fmt.Errorf("cannot restart at line %d: X and Y position must be known before the target line", targetLine)
	}

	// Inspect targetLine for explicit Z (when prior Z is unknown) and explicit motion/arc words.
	targetUnits := modal.Units
	targetDistance := modal.DistanceMode
	targetMachineBlock := false
	targetIsDwell := false
	targetHasMotion := false
	targetHasArcWord := false
	targetHasZ := false
	var targetZVal float64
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
		case 'I', 'J', 'K', 'R':
			targetHasArcWord = true
		case 'Z':
			targetHasZ = true
			targetZVal = w.value
		}
	}

	var resumeZ float64
	if modal.PositionXYZ[2] != nil {
		resumeZ = *modal.PositionXYZ[2]
	} else if targetHasZ && !targetMachineBlock && !targetIsDwell && targetDistance == "G90" {
		scale := 1.0
		if targetUnits == "inch" {
			scale = 25.4
		}
		resumeZ = targetZVal * scale
		warnings = append(warnings, fmt.Sprintf("Z position was unknown before line %d; using explicit target-line Z (%.3f mm).", targetLine, resumeZ))
	} else {
		return RestartPlan{}, fmt.Errorf("cannot restart at line %d: Z position is unknown before the target line and not explicitly specified in absolute mode on the target line", targetLine)
	}

	resumeXYZ := [3]float64{*modal.PositionXYZ[0], *modal.PositionXYZ[1], resumeZ}
	effectiveClearanceZ := clearanceZMM
	if effectiveClearanceZ < resumeZ {
		warnings = append(warnings, fmt.Sprintf("Requested clearance Z (%.3f mm) is below resume Z (%.3f mm); raised clearance retract to %.3f mm.", clearanceZMM, resumeZ, resumeZ))
		effectiveClearanceZ = resumeZ
	}

	unitCode := "G21"
	unitDiv := 1.0
	if modal.Units == "inch" {
		unitCode = "G20"
		unitDiv = 25.4
	}

	leadIn := make([]string, 0, 12)
	// 1. Comment header
	leadIn = append(leadIn, fmt.Sprintf("(CNCdeck safe restart from line %d)", targetLine))
	// 2. Modal setup (always G90 during lead-in so positioning coordinates are absolute)
	leadIn = append(leadIn, fmt.Sprintf("%s G90 %s %s", unitCode, modal.Plane, modal.CoordinateSystem))
	// 3. Safe initial Z-only retract to clearanceZMM
	leadIn = append(leadIn, fmt.Sprintf("G0 Z%s", formatGCodeNumber(effectiveClearanceZ/unitDiv)))
	// 4. Tool declaration if tool > 0
	if modal.Tool > 0 {
		leadIn = append(leadIn, fmt.Sprintf("T%d", modal.Tool))
	}
	// 5. EXT vacuum on if active
	if modal.EXTOn {
		power := modal.EXTPower
		if power <= 0 {
			power = defaultEXTPower
		}
		leadIn = append(leadIn, fmt.Sprintf("M851 S%s", formatGCodeNumber(power)))
	}
	// 6. Spindle start + 2-second spin-up dwell if spindle was running
	if modal.SpindleState == "M3" || modal.SpindleState == "M4" {
		if modal.SpindleRPM > 0 {
			leadIn = append(leadIn, fmt.Sprintf("%s S%s", modal.SpindleState, formatGCodeNumber(modal.SpindleRPM)))
		} else {
			leadIn = append(leadIn, modal.SpindleState)
			warnings = append(warnings, "Spindle was active before target line with S0 or unspecified RPM; verify spindle speed before running.")
		}
		leadIn = append(leadIn, "G4 P2")
	}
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
		if !targetHasMotion && targetHasArcWord {
			warnings = append(warnings, fmt.Sprintf("Target line %d relies on modal %s without an explicit arc code; add %s to line %d or choose the preceding arc start line.", targetLine, modal.Motion, modal.Motion, targetLine))
		}
	default:
		if modal.FeedMMMin > 0 {
			leadIn = append(leadIn, fmt.Sprintf("F%s", formatGCodeNumber(modal.FeedMMMin/unitDiv)))
		}
	}

	if modal.DistanceMode == "G91" {
		leadIn = append(leadIn, "G91")
		warnings = append(warnings, "Program uses incremental distance mode (G91) at the target line; verify tool position before resuming.")
	}

	// 9. Exact original lines from targetLine through end of program
	remaining := lines[targetLine-1:]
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

func formatGCodeNumber(v float64) string {
	rounded := math.Round(v*10000) / 10000
	if rounded == 0 {
		rounded = 0
	}
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}
