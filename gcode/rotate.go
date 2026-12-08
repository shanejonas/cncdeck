package gcode

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

const maxRotateNotes = 64

// RotateReport summarizes the XY coordinate rotation applied by RotateGCodeXY.
type RotateReport struct {
	AngleDegrees        float64    `json:"angle_degrees"`
	OriginXY            [2]float64 `json:"origin_xy_mm"`
	RotatedMoves        int        `json:"rotated_moves"`
	RotatedArcs         int        `json:"rotated_arcs"`
	SkippedMachineMoves int        `json:"skipped_machine_moves"`
	Notes               []string   `json:"notes"`
}

// RotateGCodeXY rotates work-coordinate XY moves and G17 I/J arc center
// offsets counter-clockwise by angleDegrees around (originX, originY) in mm.
// Modal X/Y positions are tracked so single-axis moves emit both rotated X and
// Y words, and single-offset G17 arcs emit both rotated I and J words. R-radius
// arcs keep their R word intact with rotated endpoints. Comments, headers,
// G53 machine-coordinate moves, M codes, F, S, T, and Z words are preserved.
func RotateGCodeXY(data []byte, originX, originY, angleDegrees float64) ([]byte, RotateReport, error) {
	if len(data) == 0 || len(data) > MaxBytes {
		return nil, RotateReport{}, errors.New("program must contain 1–33554432 bytes")
	}
	if !finite(originX) || !finite(originY) {
		return nil, RotateReport{}, errors.New("rotation origin must be finite")
	}
	if !finite(angleDegrees) || angleDegrees < -360 || angleDegrees > 360 {
		return nil, RotateReport{}, errors.New("rotation angle must be finite and between -360 and 360 degrees")
	}

	report := RotateReport{
		AngleDegrees: angleDegrees,
		OriginXY:     [2]float64{originX, originY},
		Notes:        []string{},
	}
	if angleDegrees == 0 {
		report.Notes = append(report.Notes, "Rotation angle is 0 degrees; program left unchanged.")
		out := make([]byte, len(data))
		copy(out, data)
		return out, report, nil
	}

	addNote := func(msg string) {
		if len(report.Notes) < maxRotateNotes {
			report.Notes = append(report.Notes, msg)
		}
	}

	rad := angleDegrees * math.Pi / 180.0
	cosA := math.Cos(rad)
	sinA := math.Sin(rad)

	raw := string(data)
	hasTrailingNewline := strings.HasSuffix(raw, "\n")
	trimmed := strings.TrimSuffix(raw, "\n")
	inputLines := strings.Split(trimmed, "\n")

	motion := ""
	distance := "G90"
	units := "mm"
	plane := "G17"
	var curX, curY float64
	var hasX, hasY bool
	ended := false

	outLines := make([]string, 0, len(inputLines))

	for idx, rawLine := range inputLines {
		lineNum := idx + 1
		cleanLine := strings.TrimSuffix(rawLine, "\r")

		ws, err := words(cleanLine)
		if err != nil {
			return nil, RotateReport{}, fmt.Errorf("line %d: %w", lineNum, err)
		}
		if len(ws) == 0 {
			outLines = append(outLines, cleanLine)
			continue
		}
		if ended {
			addNote(fmt.Sprintf("line %d: words after program end were left unchanged", lineNum))
			outLines = append(outLines, cleanLine)
			continue
		}

		values := make(map[byte]float64, len(ws))
		machineBlock := false
		noMotion := false
		motionExplicit := false
		hasM6 := false

		for _, w := range ws {
			if w.letter != 'G' && w.letter != 'M' && w.letter != 'N' {
				values[w.letter] = w.value
			}
			switch w.letter {
			case 'G':
				g := code('G', w.value)
				switch g {
				case "G0", "G1", "G2", "G3":
					motion = g
					motionExplicit = true
				case "G90", "G91":
					distance = g
				case "G20":
					units = "inch"
				case "G21":
					units = "mm"
				case "G17", "G18", "G19":
					plane = g
				case "G53":
					machineBlock = true
				case "G4":
					noMotion = true
				}
			case 'M':
				m := code('M', w.value)
				switch m {
				case "M6":
					hasM6 = true
				case "M2", "M30":
					ended = true
				}
			}
		}

		if hasM6 {
			hasX, hasY = false, false
		}

		_, setX := values['X']
		_, setY := values['Y']
		_, setZ := values['Z']
		hasAxis := setX || setY || setZ
		_, setI := values['I']
		_, setJ := values['J']
		_, setK := values['K']
		_, setR := values['R']
		hasArcWord := setI || setJ || setK || setR
		isArc := (motionExplicit || hasArcWord) && (motion == "G2" || motion == "G3")

		if noMotion || (!hasAxis && !isArc) {
			outLines = append(outLines, cleanLine)
			continue
		}

		if machineBlock {
			report.SkippedMachineMoves++
			outLines = append(outLines, cleanLine)
			continue
		}

		if isArc && plane != "G17" {
			return nil, RotateReport{}, fmt.Errorf("line %d: %s arcs cannot be rotated in XY", lineNum, plane)
		}

		if !setX && !setY && !(isArc && (setI || setJ)) {
			outLines = append(outLines, cleanLine)
			continue
		}

		scale := 1.0
		if units == "inch" {
			scale = 25.4
		}
		ox, oy := originX/scale, originY/scale

		var newX, newY, newI, newJ *float64

		if setX || setY {
			if distance == "G91" {
				dx, dy := 0.0, 0.0
				if setX {
					dx = values['X']
				}
				if setY {
					dy = values['Y']
				}
				rx := dx*cosA - dy*sinA
				ry := dx*sinA + dy*cosA
				newX = ptr(rx)
				newY = ptr(ry)
				if hasX {
					curX += dx
				}
				if hasY {
					curY += dy
				}
			} else {
				var tx, ty float64
				if setX {
					tx = values['X']
				} else if hasX {
					tx = curX
				} else {
					return nil, RotateReport{}, fmt.Errorf("line %d: cannot rotate Y move before X is established", lineNum)
				}
				if setY {
					ty = values['Y']
				} else if hasY {
					ty = curY
				} else {
					return nil, RotateReport{}, fmt.Errorf("line %d: cannot rotate X move before Y is established", lineNum)
				}
				curX, curY = tx, ty
				hasX, hasY = true, true
				dx := tx - ox
				dy := ty - oy
				rx := ox + dx*cosA - dy*sinA
				ry := oy + dx*sinA + dy*cosA
				newX = ptr(rx)
				newY = ptr(ry)
			}
		}

		if isArc {
			report.RotatedArcs++
			if setI || setJ {
				iv, jv := 0.0, 0.0
				if setI {
					iv = values['I']
				}
				if setJ {
					jv = values['J']
				}
				ri := iv*cosA - jv*sinA
				rj := iv*sinA + jv*cosA
				newI = ptr(ri)
				newJ = ptr(rj)
			}
		}

		outLines = append(outLines, rewriteLineXYIJ(cleanLine, newX, newY, newI, newJ))
		report.RotatedMoves++
	}

	result := strings.Join(outLines, "\n")
	if hasTrailingNewline {
		result += "\n"
	}
	return []byte(result), report, nil
}

type wordSpan struct {
	letter byte
	start  int
	end    int
}

func formatRotatedCoord(letter byte, v float64) string {
	if math.Abs(v) < 0.00005 {
		v = 0
	}
	return fmt.Sprintf("%c%.4f", letter, v)
}

func rewriteLineXYIJ(line string, newX, newY, newI, newJ *float64) string {
	var spans []wordSpan
	present := map[byte]bool{}
	depth := 0
	semicolonIdx := -1

	for i := 0; i < len(line); {
		ch := line[i]
		if ch == ';' && depth == 0 {
			semicolonIdx = i
			break
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth > 0 {
			i++
			continue
		}
		upper := ch
		if upper >= 'a' && upper <= 'z' {
			upper -= 'a' - 'A'
		}
		if upper >= 'A' && upper <= 'Z' {
			j := i + 1
			if j < len(line) && (line[j] == '+' || line[j] == '-') {
				j++
			}
			digits := 0
			for j < len(line) && ((line[j] >= '0' && line[j] <= '9') || line[j] == '.') {
				if line[j] >= '0' && line[j] <= '9' {
					digits++
				}
				j++
			}
			if digits > 0 {
				spans = append(spans, wordSpan{letter: upper, start: i, end: j})
				present[upper] = true
				i = j
				continue
			}
		}
		i++
	}

	var b strings.Builder
	b.Grow(len(line) + 32)
	pos := 0
	wroteX, wroteY, wroteI, wroteJ := false, false, false, false

	for _, sp := range spans {
		switch sp.letter {
		case 'X':
			if newX != nil {
				b.WriteString(line[pos:sp.start])
				b.WriteString(formatRotatedCoord('X', *newX))
				wroteX = true
				if newY != nil && !present['Y'] && !wroteY {
					b.WriteByte(' ')
					b.WriteString(formatRotatedCoord('Y', *newY))
					wroteY = true
				}
				pos = sp.end
			}
		case 'Y':
			if newY != nil {
				b.WriteString(line[pos:sp.start])
				if newX != nil && !present['X'] && !wroteX {
					b.WriteString(formatRotatedCoord('X', *newX))
					b.WriteByte(' ')
					wroteX = true
				}
				b.WriteString(formatRotatedCoord('Y', *newY))
				wroteY = true
				pos = sp.end
			}
		case 'I':
			if newI != nil {
				b.WriteString(line[pos:sp.start])
				b.WriteString(formatRotatedCoord('I', *newI))
				wroteI = true
				if newJ != nil && !present['J'] && !wroteJ {
					b.WriteByte(' ')
					b.WriteString(formatRotatedCoord('J', *newJ))
					wroteJ = true
				}
				pos = sp.end
			}
		case 'J':
			if newJ != nil {
				b.WriteString(line[pos:sp.start])
				if newI != nil && !present['I'] && !wroteI {
					b.WriteString(formatRotatedCoord('I', *newI))
					b.WriteByte(' ')
					wroteI = true
				}
				b.WriteString(formatRotatedCoord('J', *newJ))
				wroteJ = true
				pos = sp.end
			}
		}
	}

	var extra []string
	if newX != nil && !wroteX {
		extra = append(extra, formatRotatedCoord('X', *newX))
	}
	if newY != nil && !wroteY {
		extra = append(extra, formatRotatedCoord('Y', *newY))
	}
	if newI != nil && !wroteI {
		extra = append(extra, formatRotatedCoord('I', *newI))
	}
	if newJ != nil && !wroteJ {
		extra = append(extra, formatRotatedCoord('J', *newJ))
	}

	if len(extra) == 0 {
		b.WriteString(line[pos:])
		return b.String()
	}

	if semicolonIdx >= 0 && semicolonIdx >= pos {
		codeTail := strings.TrimRight(line[pos:semicolonIdx], " \t")
		b.WriteString(codeTail)
		b.WriteByte(' ')
		b.WriteString(strings.Join(extra, " "))
		b.WriteByte(' ')
		b.WriteString(line[semicolonIdx:])
		return b.String()
	}

	b.WriteString(strings.TrimRight(line[pos:], " \t"))
	b.WriteByte(' ')
	b.WriteString(strings.Join(extra, " "))
	return b.String()
}
