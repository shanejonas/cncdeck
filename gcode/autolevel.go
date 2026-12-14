package gcode

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	minAutoLevelGridDim = 2
	maxAutoLevelGridDim = 50
	defaultMaxSegmentMM = 2.0
	minMaxSegmentMM     = 0.25
	maxMaxSegmentMM     = 20.0
	warpSafeZMarginMM   = 1.0
	maxWarpNotes        = 64
)

// SurfaceGrid stores a probed rectangular grid of work-coordinate Z heights
// used for bilinear surface interpolation and G-code Z auto-leveling.
// Z is indexed as Z[row][col], where row spans [0, NY-1] along Y from
// OriginY to OriginY+HeightY and col spans [0, NX-1] along X from OriginX
// to OriginX+WidthX.
type SurfaceGrid struct {
	ID         string      `json:"id,omitempty"`
	WCS        string      `json:"wcs"`
	OriginX    float64     `json:"origin_x_mm"`
	OriginY    float64     `json:"origin_y_mm"`
	WidthX     float64     `json:"width_x_mm"`
	HeightY    float64     `json:"height_y_mm"`
	NX         int         `json:"nx"`
	NY         int         `json:"ny"`
	Z             [][]float64 `json:"z_mm"`
	BaseOriginZMM *float64    `json:"base_origin_z_mm,omitempty"`
	ReferenceZ    float64     `json:"reference_z_mm"`
	MinZ       float64     `json:"min_z_mm"`
	MaxZ       float64     `json:"max_z_mm"`
	RangeZ     float64     `json:"range_z_mm"`
	CreatedAt  time.Time   `json:"created_at,omitempty"`
}

// WarpReport summarizes the modifications applied by WarpGCode.
type WarpReport struct {
	OriginalLines   int      `json:"original_lines"`
	OutputLines     int      `json:"output_lines"`
	SubdividedMoves int      `json:"subdivided_moves"`
	WarpedPoints    int      `json:"warped_points"`
	MinOffsetMM     float64  `json:"min_offset_mm"`
	MaxOffsetMM     float64  `json:"max_offset_mm"`
	Notes           []string `json:"notes"`
}

// Validate checks that the surface grid dimensions, WCS, coordinates, and Z
// matrix values are finite and within supported ranges.
func (g SurfaceGrid) Validate() error {
	if g.WCS != "" && !isStandardWCS(g.WCS) {
		return errors.New("surface grid WCS must be G54 through G59")
	}
	if !finite(g.OriginX) || !finite(g.OriginY) || !finite(g.ReferenceZ) {
		return errors.New("surface grid origin and reference Z must be finite")
	}
	if !finite(g.WidthX) || g.WidthX <= 0 || !finite(g.HeightY) || g.HeightY <= 0 {
		return errors.New("surface grid width_x_mm and height_y_mm must be finite and positive")
	}
	if g.NX < minAutoLevelGridDim || g.NX > maxAutoLevelGridDim {
		return fmt.Errorf("surface grid nx must be %d–%d", minAutoLevelGridDim, maxAutoLevelGridDim)
	}
	if g.NY < minAutoLevelGridDim || g.NY > maxAutoLevelGridDim {
		return fmt.Errorf("surface grid ny must be %d–%d", minAutoLevelGridDim, maxAutoLevelGridDim)
	}
	if len(g.Z) != g.NY {
		return fmt.Errorf("surface grid Z has %d rows, want %d", len(g.Z), g.NY)
	}
	for row := 0; row < g.NY; row++ {
		if len(g.Z[row]) != g.NX {
			return fmt.Errorf("surface grid Z row %d has %d columns, want %d", row, len(g.Z[row]), g.NX)
		}
		for col := 0; col < g.NX; col++ {
			if !finite(g.Z[row][col]) {
				return fmt.Errorf("surface grid Z[%d][%d] is not finite", row, col)
			}
		}
	}
	return nil
}

// ComputeStats recalculates MinZ, MaxZ, and RangeZ from the Z matrix.
func (g *SurfaceGrid) ComputeStats() {
	if len(g.Z) == 0 || len(g.Z[0]) == 0 {
		g.MinZ, g.MaxZ, g.RangeZ = 0, 0, 0
		return
	}
	minZ := g.Z[0][0]
	maxZ := g.Z[0][0]
	for _, row := range g.Z {
		for _, v := range row {
			if v < minZ {
				minZ = v
			}
			if v > maxZ {
				maxZ = v
			}
		}
	}
	g.MinZ = minZ
	g.MaxZ = maxZ
	g.RangeZ = maxZ - minZ
}

// Interpolate clamps (x, y) to the grid rectangle and performs exact bilinear
// interpolation across the surrounding 4 probed points.
func (g SurfaceGrid) Interpolate(x, y float64) float64 {
	if g.NX < 2 || g.NY < 2 || g.WidthX <= 0 || g.HeightY <= 0 || len(g.Z) < g.NY {
		return 0
	}
	cx := clampFloat(x, g.OriginX, g.OriginX+g.WidthX)
	cy := clampFloat(y, g.OriginY, g.OriginY+g.HeightY)

	u := ((cx - g.OriginX) / g.WidthX) * float64(g.NX-1)
	v := ((cy - g.OriginY) / g.HeightY) * float64(g.NY-1)

	ix := int(math.Floor(u))
	if ix < 0 {
		ix = 0
	}
	if ix > g.NX-2 {
		ix = g.NX - 2
	}
	iy := int(math.Floor(v))
	if iy < 0 {
		iy = 0
	}
	if iy > g.NY-2 {
		iy = g.NY - 2
	}

	if len(g.Z[iy]) < g.NX || len(g.Z[iy+1]) < g.NX {
		return 0
	}

	fx := clampFloat(u-float64(ix), 0, 1)
	fy := clampFloat(v-float64(iy), 0, 1)

	z00 := g.Z[iy][ix]
	z10 := g.Z[iy][ix+1]
	z01 := g.Z[iy+1][ix]
	z11 := g.Z[iy+1][ix+1]

	z0 := z00*(1-fx) + z10*fx
	z1 := z01*(1-fx) + z11*fx
	return z0*(1-fy) + z1*fy
}

// WarpGCode applies Z auto-leveling to a G-code program using bilinear
// interpolation over grid. Cutting linear moves (G1 in G90 millimeter mode
// with Z at or below grid max relative height + 1.0 mm) longer than
// maxSegmentMM in XY are subdivided into equal segments, and each warped Z
// receives Z + (grid.Interpolate(x, y) - grid.ReferenceZ).
// Comments, headers, M codes, G0 rapids, and non-matching WCS blocks are
// preserved. Arc endpoints (G2/G3) at cutting depth have their end Z warped,
// and arcs longer than maxSegmentMM are flagged in WarpReport.Notes.
func WarpGCode(data []byte, grid SurfaceGrid, maxSegmentMM float64) ([]byte, WarpReport, error) {
	if len(data) == 0 || len(data) > MaxBytes {
		return nil, WarpReport{}, errors.New("program must contain 1–33554432 bytes")
	}
	if err := grid.Validate(); err != nil {
		return nil, WarpReport{}, err
	}
	if maxSegmentMM == 0 {
		maxSegmentMM = defaultMaxSegmentMM
	}
	if !finite(maxSegmentMM) || maxSegmentMM < minMaxSegmentMM || maxSegmentMM > maxMaxSegmentMM {
		return nil, WarpReport{}, fmt.Errorf("max_segment_mm must be %.2f–%.0f mm", minMaxSegmentMM, maxMaxSegmentMM)
	}

	grid.ComputeStats()
	safeZ := (grid.MaxZ - grid.ReferenceZ) + warpSafeZMarginMM

	raw := string(data)
	hasTrailingNewline := strings.HasSuffix(raw, "\n")
	trimmed := strings.TrimSuffix(raw, "\n")
	inputLines := strings.Split(trimmed, "\n")

	report := WarpReport{
		OriginalLines: len(inputLines),
		Notes:         []string{},
	}

	addNote := func(msg string) {
		if len(report.Notes) < maxWarpNotes {
			report.Notes = append(report.Notes, msg)
		}
	}

	recordOffset := func(offset float64) {
		if report.WarpedPoints == 0 {
			report.MinOffsetMM = offset
			report.MaxOffsetMM = offset
		} else {
			if offset < report.MinOffsetMM {
				report.MinOffsetMM = offset
			}
			if offset > report.MaxOffsetMM {
				report.MaxOffsetMM = offset
			}
		}
		report.WarpedPoints++
	}

	// Modal state tracks unwarped work coordinates in mm.
	motion := ""
	distance := "G90"
	units := "mm"
	plane := "G17"
	coord := "G54"
	var curX, curY, curZ float64
	var hasX, hasY, hasZ bool
	notedG20 := false
	notedG91 := false
	notedOtherWCS := false

	outLines := make([]string, 0, len(inputLines))

	for idx, rawLine := range inputLines {
		lineNum := idx + 1
		cleanLine := strings.TrimSuffix(rawLine, "\r")

		ws, err := words(cleanLine)
		if err != nil {
			addNote(fmt.Sprintf("line %d: passed through unparsed (%s)", lineNum, err.Error()))
			outLines = append(outLines, cleanLine)
			continue
		}
		if len(ws) == 0 {
			outLines = append(outLines, cleanLine)
			continue
		}

		values := make(map[byte]float64, len(ws))
		machineBlock := false
		noMotion := false
		motionExplicit := false
		hasM6 := false
		var nonMotionPreamble []string

		for _, w := range ws {
			if w.letter != 'G' && w.letter != 'M' && w.letter != 'N' {
				values[w.letter] = w.value
			}
			switch w.letter {
			case 'G':
				g := code('G', w.value)
				switch {
				case g == "G0" || g == "G1" || g == "G2" || g == "G3":
					motion = g
					motionExplicit = true
				case g == "G90" || g == "G91":
					distance = g
					nonMotionPreamble = append(nonMotionPreamble, g)
				case g == "G20":
					units = "inch"
					nonMotionPreamble = append(nonMotionPreamble, g)
				case g == "G21":
					units = "mm"
					nonMotionPreamble = append(nonMotionPreamble, g)
				case g == "G17" || g == "G18" || g == "G19":
					plane = g
					nonMotionPreamble = append(nonMotionPreamble, g)
				case g == "G53":
					machineBlock = true
				case wcs(g):
					coord = g
					nonMotionPreamble = append(nonMotionPreamble, g)
				case g == "G4":
					noMotion = true
				default:
					nonMotionPreamble = append(nonMotionPreamble, g)
				}
			case 'M':
				m := code('M', w.value)
				if m == "M6" {
					hasM6 = true
				}
				nonMotionPreamble = append(nonMotionPreamble, m)
			case 'S', 'T':
				nonMotionPreamble = append(nonMotionPreamble, formatWord(w.letter, w.value))
			}
		}

		if hasM6 {
			hasX, hasY, hasZ = false, false, false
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
		hasArc := (motionExplicit || hasArcWord) && (motion == "G2" || motion == "G3")

		if noMotion || (!hasAxis && !hasArc) {
			outLines = append(outLines, cleanLine)
			continue
		}

		if machineBlock {
			outLines = append(outLines, cleanLine)
			continue
		}

		scale := 1.0
		if units == "inch" {
			scale = 25.4
		}

		startX, startY, startZ := curX, curY, curZ
		startHasX, startHasY, startHasZ := hasX, hasY, hasZ

		endX, endY, endZ := curX, curY, curZ
		endHasX, endHasY, endHasZ := hasX, hasY, hasZ

		if setX {
			vx := values['X'] * scale
			if distance == "G91" {
				if startHasX {
					endX = startX + vx
					endHasX = true
				} else {
					endHasX = false
				}
			} else {
				endX = vx
				endHasX = true
			}
		}
		if setY {
			vy := values['Y'] * scale
			if distance == "G91" {
				if startHasY {
					endY = startY + vy
					endHasY = true
				} else {
					endHasY = false
				}
			} else {
				endY = vy
				endHasY = true
			}
		}
		if setZ {
			vz := values['Z'] * scale
			if distance == "G91" {
				if startHasZ {
					endZ = startZ + vz
					endHasZ = true
				} else {
					endHasZ = false
				}
			} else {
				endZ = vz
				endHasZ = true
			}
		}

		// Always update unwarped modal position for subsequent blocks.
		curX, curY, curZ = endX, endY, endZ
		hasX, hasY, hasZ = endHasX, endHasY, endHasZ

		// Only warp G1 cutting moves and G2/G3 arcs in G90 millimeter mode
		// belonging to the surface grid's WCS.
		if motion == "G0" || motion == "" {
			outLines = append(outLines, cleanLine)
			continue
		}
		if grid.WCS != "" && coord != grid.WCS {
			if !notedOtherWCS {
				addNote(fmt.Sprintf("line %d: skipped warping moves in %s (surface grid is in %s)", lineNum, coord, grid.WCS))
				notedOtherWCS = true
			}
			outLines = append(outLines, cleanLine)
			continue
		}
		if units != "mm" {
			if !notedG20 {
				addNote(fmt.Sprintf("line %d: skipped warping moves in G20 inch mode", lineNum))
				notedG20 = true
			}
			outLines = append(outLines, cleanLine)
			continue
		}
		if distance != "G90" {
			if !notedG91 {
				addNote(fmt.Sprintf("line %d: skipped warping moves in G91 incremental mode", lineNum))
				notedG91 = true
			}
			outLines = append(outLines, cleanLine)
			continue
		}

		// Cutting check: require known XY and Z at or below safeZ.
		if !endHasX || !endHasY || !endHasZ || endZ > safeZ {
			outLines = append(outLines, cleanLine)
			continue
		}

		if motion == "G2" || motion == "G3" {
			offset := grid.Interpolate(endX, endY) - grid.ReferenceZ
			warpedZ := endZ + offset
			recordOffset(offset)
			outLines = append(outLines, rewriteLineZ(cleanLine, warpedZ))

			if startHasX && startHasY && plane == "G17" {
				startPt := point{ptr(startX), ptr(startY), nil}
				endPt := point{ptr(endX), ptr(endY), nil}
				if _, arcParams, err := arc(startPt, endPt, values, 1.0, motion == "G2", plane); err == nil && arcParams != nil {
					arcLen := arcParams.Radius * arcParams.Sweep
					if arcLen > maxSegmentMM {
						addNote(fmt.Sprintf("line %d: %s arc length %.2f mm exceeds max_segment_mm %.2f mm; only arc end Z was warped", lineNum, motion, arcLen, maxSegmentMM))
					}
				}
			}
			continue
		}

		// Linear G1 cutting move.
		distXY := 0.0
		if startHasX && startHasY {
			distXY = math.Hypot(endX-startX, endY-startY)
		}

		if distXY <= maxSegmentMM || !startHasX || !startHasY {
			offset := grid.Interpolate(endX, endY) - grid.ReferenceZ
			warpedZ := endZ + offset
			recordOffset(offset)
			outLines = append(outLines, rewriteLineZ(cleanLine, warpedZ))
			continue
		}

		// Subdivide G1 move into equal XY segments of at most maxSegmentMM.
		const maxWarpOutputLines = 250000
		stepsFloat := math.Ceil(distXY / maxSegmentMM)
		if math.IsNaN(stepsFloat) || math.IsInf(stepsFloat, 0) || stepsFloat > maxWarpOutputLines || int64(len(outLines))+int64(stepsFloat) > maxWarpOutputLines {
			return nil, WarpReport{}, fmt.Errorf("autolevel warp exceeded maximum output limit of %d lines (move length %.1f mm with segment %.3f mm)", maxWarpOutputLines, distXY, maxSegmentMM)
		}
		steps := int(stepsFloat)
		if steps < 2 {
			steps = 2
		}
		report.SubdividedMoves++

		if len(nonMotionPreamble) > 0 {
			outLines = append(outLines, strings.Join(nonMotionPreamble, " "))
		}
		feedSuffix := ""
		if fVal, ok := values['F']; ok {
			feedSuffix = " " + formatWord('F', fVal)
		}
		trailingComment := extractTrailingComment(cleanLine)

		segStartZ := endZ
		if startHasZ {
			segStartZ = startZ
		}

		for k := 1; k <= steps; k++ {
			frac := float64(k) / float64(steps)
			px := startX + (endX-startX)*frac
			py := startY + (endY-startY)*frac
			pz := segStartZ + (endZ-segStartZ)*frac

			outZ := pz
			if pz <= safeZ || k == steps {
				offset := grid.Interpolate(px, py) - grid.ReferenceZ
				outZ = pz + offset
				recordOffset(offset)
			}

			var sb strings.Builder
			fmt.Fprintf(&sb, "G1 X%.4f Y%.4f Z%.4f", px, py, outZ)
			if k == 1 && feedSuffix != "" {
				sb.WriteString(feedSuffix)
			}
			if k == 1 && trailingComment != "" {
				sb.WriteByte(' ')
				sb.WriteString(trailingComment)
			}
			outLines = append(outLines, sb.String())
		}
	}

	report.OutputLines = len(outLines)
	output := strings.Join(outLines, "\n")
	if hasTrailingNewline {
		output += "\n"
	}
	return []byte(output), report, nil
}

func isStandardWCS(s string) bool {
	switch s {
	case "G54", "G55", "G56", "G57", "G58", "G59":
		return true
	}
	return false
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func formatWord(letter byte, v float64) string {
	return string(letter) + strconv.FormatFloat(v, 'f', -1, 64)
}

func extractTrailingComment(line string) string {
	depth := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ';':
			if depth == 0 {
				return strings.TrimSpace(line[i:])
			}
		}
	}
	return ""
}

// rewriteLineZ replaces the Z word in a G-code line outside comments with
// newZ, or appends Z<newZ> before any trailing semicolon comment when Z is
// absent (modal Z).
func rewriteLineZ(line string, newZ float64) string {
	formatted := fmt.Sprintf("Z%.4f", newZ)
	depth := 0
	semicolonIdx := -1
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == ';' && depth == 0 {
			semicolonIdx = i
			break
		}
		if ch == '(' {
			depth++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth > 0 {
			continue
		}
		if ch == 'Z' || ch == 'z' {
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
				return line[:i] + formatted + line[j:]
			}
		}
	}
	if semicolonIdx >= 0 {
		codePart := strings.TrimRight(line[:semicolonIdx], " \t")
		commentPart := line[semicolonIdx:]
		return codePart + " " + formatted + " " + commentPart
	}
	return strings.TrimRight(line, " \t") + " " + formatted
}
