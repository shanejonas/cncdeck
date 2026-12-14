// Package gcode inspects a supported subset of G-code without executing it.
// Unknown execution or geometry is reported explicitly; this is not a collision
// simulator, firmware interpreter, or permission to start machining.
package gcode

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	MaxBytes          = 32 * 1024 * 1024
	maxRecordedMoves  = 100000
	assumedRapidMMMin = 2000.0
)

type Limit struct {
	Minimum *float64 `json:"minimum_mm"`
	Maximum *float64 `json:"maximum_mm"`
	MaxFeed *float64 `json:"max_feed_mm_min"`
}
type Setup struct {
	IncludeMoves     bool                 `json:"include_moves,omitempty"`
	MaxMoves         int                  `json:"max_moves,omitempty"`
	AllowMultiTool   bool                 `json:"allow_multi_tool,omitempty"`
	Units            string               `json:"units"`
	DistanceMode     string               `json:"distance_mode"`
	Plane            string               `json:"plane"`
	CoordinateSystem string               `json:"coordinate_system"`
	MachinePosition  []float64            `json:"machine_position_mm"`
	WorkOffsets      map[string][]float64 `json:"work_offsets_mm"`
	G92              []float64            `json:"g92_mm"`
	TLO              *float64             `json:"tlo_mm"`
	Rotations        map[string]float64   `json:"wcs_rotation_degrees"`
	Limits           map[string]Limit     `json:"limits"`
}
type Extent struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}
type Issue struct {
	Line    int    `json:"line"`
	Code    string `json:"code"`
	Message string `json:"message"`
}
type Action struct {
	Line  int      `json:"line"`
	Code  string   `json:"code"`
	Value *float64 `json:"value,omitempty"`
}

// ArcParams describes an interpreted circular or helical arc in G17 (XY),
// G18 (ZX), or G19 (YZ). Center and angles are expressed in the plane's
// right-handed (u, v) axes: G17=(X,Y), G18=(Z,X), G19=(Y,Z).
type ArcParams struct {
	Plane      string     `json:"plane,omitempty"`
	Center     [2]float64 `json:"center_mm"`
	Radius     float64    `json:"radius_mm"`
	Clockwise  bool       `json:"clockwise"`
	StartAngle float64    `json:"start_angle_rad"`
	Sweep      float64    `json:"sweep_rad"`
}

// ToolSegment summarizes motion blocks and work extents recorded under one tool.
type ToolSegment struct {
	Tool             int               `json:"tool"`
	StartLine        int               `json:"start_line"`
	EndLine          int               `json:"end_line"`
	MotionBlocks     int               `json:"motion_blocks"`
	EstimatedSeconds float64           `json:"estimated_seconds,omitempty"`
	WorkBounds       map[string]Extent `json:"work_bounds_mm,omitempty"`
}

// Move records interpreted endpoints and modal context. Nil coordinates remain unknown.
type Move struct {
	Line               int         `json:"line"`
	Motion             string      `json:"motion"`
	CoordinateSystem   string      `json:"coordinate_system"`
	MachineCoordinates bool        `json:"machine_coordinates"`
	Start              [3]*float64 `json:"start_mm"`
	End                [3]*float64 `json:"end_mm"`
	Arc                *ArcParams  `json:"arc,omitempty"`
	Feed               *float64    `json:"feed_mm_min,omitempty"`
	SpindleRPM         *float64    `json:"spindle_rpm,omitempty"`
	Tool               *int        `json:"tool,omitempty"`
}
type Report struct {
	SHA256                 string                       `json:"sha256"`
	Lines                  int                          `json:"lines"`
	MotionBlocks           int                          `json:"motion_blocks"`
	GeometryComplete       bool                         `json:"geometry_complete"`
	UsesMachineCoordinates bool                         `json:"uses_machine_coordinates,omitempty"`
	EstimatedSeconds       float64                      `json:"estimated_seconds,omitempty"`
	MachineBounds          map[string]Extent            `json:"machine_bounds_mm"`
	WorkBounds             map[string]map[string]Extent `json:"work_bounds_mm"`
	Units                  []string                     `json:"units_used"`
	CoordinateSystems      []string                     `json:"coordinate_systems"`
	Tools                  []int                        `json:"requested_tools"`
	ToolSegments           []ToolSegment                `json:"tool_segments,omitempty"`
	FeedMMMin              *Extent                      `json:"feed_mm_min"`
	SpindleRPM             *Extent                      `json:"spindle_rpm_commands"`
	Actions                []Action                     `json:"actions"`
	TotalActions           int                          `json:"total_actions,omitempty"`
	Issues                 []Issue                      `json:"issues"`
	DetailsTruncated       bool                         `json:"details_truncated"`
	Notes                  []string                     `json:"notes"`
	Moves                  []Move                       `json:"moves,omitempty"`
	MovesTruncated         bool                         `json:"moves_truncated,omitempty"`
}
type word struct {
	letter byte
	value  float64
}
type point [3]*float64

func ptr(v float64) *float64 { return &v }

func checkAxisFeedLimits(p *inspector, line int, start, end point, arcParams *ArcParams) {
	axes := [3]string{"X", "Y", "Z"}
	feed := *p.feed
	if arcParams != nil {
		arcLen := arcParams.Radius * arcParams.Sweep
		hIdx := 2
		switch arcParams.Plane {
		case "G18":
			hIdx = 1
		case "G19":
			hIdx = 0
		}
		var dh float64
		if start[hIdx] != nil && end[hIdx] != nil {
			dh = math.Abs(*end[hIdx] - *start[hIdx])
		}
		totalLen := math.Hypot(arcLen, dh)
		if totalLen > 0 {
			for i, axis := range axes {
				l := p.setup.Limits[axis]
				if l.MaxFeed == nil {
					continue
				}
				var axisFeed float64
				if i == hIdx {
					if dh == 0 {
						continue
					}
					axisFeed = (dh / totalLen) * feed
				} else {
					if arcLen == 0 {
						continue
					}
					axisFeed = (arcLen / totalLen) * feed
				}
				if axisFeed > *l.MaxFeed+1e-6 {
					p.issue(line, "feed_limit", axis+" commanded feed exceeds its configured maximum; firmware may limit it", false)
				}
			}
			return
		}
	}

	allKnown := true
	var d [3]float64
	for i := 0; i < 3; i++ {
		if end[i] != nil {
			if start[i] == nil {
				allKnown = false
				break
			}
			d[i] = *end[i] - *start[i]
		}
	}
	if allKnown {
		dist := math.Sqrt(d[0]*d[0] + d[1]*d[1] + d[2]*d[2])
		if dist > 0 {
			for i, axis := range axes {
				l := p.setup.Limits[axis]
				if l.MaxFeed == nil || d[i] == 0 {
					continue
				}
				axisFeed := (math.Abs(d[i]) / dist) * feed
				if axisFeed > *l.MaxFeed+1e-6 {
					p.issue(line, "feed_limit", axis+" commanded feed exceeds its configured maximum; firmware may limit it", false)
				}
			}
			return
		}
	}

	for i, axis := range axes {
		l := p.setup.Limits[axis]
		if l.MaxFeed != nil && feed > *l.MaxFeed && end[i] != nil && (start[i] == nil || *start[i] != *end[i]) {
			p.issue(line, "feed_limit", axis+" commanded feed exceeds its configured maximum; firmware may limit it", false)
		}
	}
}
func finite(v float64) bool  { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func wcs(s string) bool {
	switch s {
	case "G54", "G55", "G56", "G57", "G58", "G59", "G59.1", "G59.2", "G59.3":
		return true
	}
	return false
}
func code(letter byte, v float64) string { return string(letter) + strconv.FormatFloat(v, 'f', -1, 64) }

func words(line string) ([]word, error) {
	var clean strings.Builder
	depth := 0
	for _, r := range line {
		if r == ';' && depth == 0 {
			break
		}
		if r == '(' {
			depth++
			continue
		}
		if r == ')' {
			depth--
			if depth < 0 {
				return nil, errors.New("unmatched comment terminator")
			}
			continue
		}
		if depth > 0 {
			continue
		}
		if r < 32 && r != '\t' && r != '\r' {
			return nil, errors.New("control character in program")
		}
		clean.WriteRune(r)
	}
	if depth != 0 {
		return nil, errors.New("unterminated comment")
	}
	s := strings.ToUpper(strings.TrimSpace(clean.String()))
	if s == "" || s == "%" {
		return nil, nil
	}
	var result []word
	for i := 0; i < len(s); {
		if s[i] == ' ' || s[i] == '\t' || s[i] == '\r' {
			i++
			continue
		}
		letter := s[i]
		if letter < 'A' || letter > 'Z' {
			return nil, errors.New("macros, expressions, optional blocks or nonnumeric syntax are not interpreted")
		}
		i++
		start := i
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		dots, digits := 0, 0
		for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.') {
			if s[i] == '.' {
				dots++
			} else {
				digits++
			}
			i++
		}
		if digits == 0 || dots > 1 {
			return nil, errors.New("invalid numeric word")
		}
		v, err := strconv.ParseFloat(s[start:i], 64)
		if err != nil || !finite(v) || math.Abs(v) > 1e9 {
			return nil, errors.New("numeric word is invalid or exceeds 1e9")
		}
		result = append(result, word{letter, v})
	}
	return result, nil
}

type inspector struct {
	report                                          Report
	setup                                           Setup
	units, distance, plane, coord, motion, feedMode string
	machine, work                                   point
	tlo                                             *float64
	pendingToolChangeTLO                            bool
	postM6UnknownAxis                               [3]bool
	notedPendingTLO                                 bool
	feed                                            *float64
	spindleSpeed                                    *float64
	spindleStopped                                  bool
	currentTool                                     *int
	activeSeg                                       int
	geometry                                        bool
	ended                                           bool
	unitSet, wcsSet                                 map[string]bool
	tools                                           map[int]bool
	limitsMissing                                   map[string]bool
}

func (p *inspector) issue(line int, code, message string, geometry bool) {
	if len(p.report.Issues) < 1000 {
		p.report.Issues = append(p.report.Issues, Issue{line, code, message})
	} else {
		p.report.DetailsTruncated = true
	}
	if geometry {
		p.report.GeometryComplete = false
	}
}
func (p *inspector) action(line int, code string, value *float64) {
	p.report.TotalActions++
	if len(p.report.Actions) < 1000 {
		p.report.Actions = append(p.report.Actions, Action{line, code, value})
		return
	}
	// Once the 1,000-entry detail slice is full, keep the final spindle state
	// transition visible at the tail without setting DetailsTruncated.
	if code == "M3" || code == "M4" || code == "M5" {
		p.report.Actions[len(p.report.Actions)-1] = Action{line, code, value}
	}
}
func addExtent(m map[string]Extent, key string, v float64) {
	e, ok := m[key]
	if !ok {
		e = Extent{v, v}
	} else {
		e.Min = math.Min(e.Min, v)
		e.Max = math.Max(e.Max, v)
	}
	m[key] = e
}
func rangeValue(e **Extent, v float64) {
	if *e == nil {
		*e = &Extent{v, v}
	} else {
		(*e).Min = math.Min((*e).Min, v)
		(*e).Max = math.Max((*e).Max, v)
	}
}
func (p *inspector) hasBaseOffsets() bool {
	v := p.setup.WorkOffsets[p.coord]
	return len(v) >= 3 && len(p.setup.G92) >= 3 && p.setup.Rotations[p.coord] == 0
}
func (p *inspector) offset(axis int) *float64 {
	if !p.hasBaseOffsets() {
		return nil
	}
	v := p.setup.WorkOffsets[p.coord]
	result := v[axis] - p.setup.G92[axis]
	if axis == 2 {
		if p.tlo == nil {
			return nil
		}
		result += *p.tlo
	}
	return ptr(result)
}
func (p *inspector) convert(src point, toMachine bool) point {
	var dst point
	for i, v := range src {
		offset := p.offset(i)
		if v == nil || offset == nil {
			continue
		}
		x := *v
		if toMachine {
			x += *offset
		} else {
			x -= *offset
		}
		dst[i] = ptr(x)
	}
	return dst
}
func (p *inspector) beginToolSegment(tool, line int, forceNewAfterMotion bool) {
	if p.activeSeg >= 0 {
		seg := &p.report.ToolSegments[p.activeSeg]
		if seg.Tool == tool && (!forceNewAfterMotion || seg.MotionBlocks == 0) {
			if line > seg.EndLine {
				seg.EndLine = line
			}
			return
		}
	}
	p.report.ToolSegments = append(p.report.ToolSegments, ToolSegment{
		Tool:      tool,
		StartLine: line,
		EndLine:   line,
	})
	p.activeSeg = len(p.report.ToolSegments) - 1
}

func (p *inspector) record(line int, work, machine point) {
	if p.report.WorkBounds[p.coord] == nil {
		p.report.WorkBounds[p.coord] = map[string]Extent{}
	}
	for i, axis := range []string{"X", "Y", "Z"} {
		if work[i] != nil {
			addExtent(p.report.WorkBounds[p.coord], axis, *work[i])
			if p.activeSeg >= 0 {
				seg := &p.report.ToolSegments[p.activeSeg]
				if seg.WorkBounds == nil {
					seg.WorkBounds = map[string]Extent{}
				}
				addExtent(seg.WorkBounds, axis, *work[i])
			}
		}
		if machine[i] == nil {
			allowPendingZ := i == 2 && p.pendingToolChangeTLO && work[2] != nil && p.hasBaseOffsets()
			allowPostM6Axis := p.pendingToolChangeTLO && work[i] == nil && p.postM6UnknownAxis[i] && p.hasBaseOffsets()
			if !allowPendingZ && !allowPostM6Axis {
				p.report.GeometryComplete = false
			}
			continue
		}
		v := *machine[i]
		addExtent(p.report.MachineBounds, axis, v)
		limit, ok := p.setup.Limits[axis]
		if !ok || limit.Minimum == nil || limit.Maximum == nil {
			if !p.limitsMissing[axis] {
				p.issue(line, "unknown_limits", "Travel limits are incomplete for "+axis, false)
				p.limitsMissing[axis] = true
			}
		}
		if limit.Minimum != nil && v < *limit.Minimum {
			p.issue(line, "travel_limit", fmt.Sprintf("%s %.4f mm is below minimum %.4f", axis, v, *limit.Minimum), false)
		}
		if limit.Maximum != nil && v > *limit.Maximum {
			p.issue(line, "travel_limit", fmt.Sprintf("%s %.4f mm is above maximum %.4f", axis, v, *limit.Maximum), false)
		}
	}
}

func Inspect(data []byte, setup Setup) (Report, error) {
	if len(data) == 0 || len(data) > MaxBytes {
		return Report{}, errors.New("program must contain 1–33554432 bytes")
	}
	if setup.Units != "" && setup.Units != "mm" && setup.Units != "inch" {
		return Report{}, errors.New("setup units must be mm or inch")
	}
	if setup.DistanceMode != "" && setup.DistanceMode != "G90" && setup.DistanceMode != "G91" {
		return Report{}, errors.New("invalid setup distance mode")
	}
	if setup.Plane != "" && setup.Plane != "G17" && setup.Plane != "G18" && setup.Plane != "G19" {
		return Report{}, errors.New("invalid setup plane")
	}
	if setup.CoordinateSystem != "" && !wcs(setup.CoordinateSystem) {
		return Report{}, errors.New("invalid setup coordinate system")
	}
	for _, values := range append([][]float64{setup.MachinePosition, setup.G92}, mapValues(setup.WorkOffsets)...) {
		for _, v := range values {
			if !finite(v) || math.Abs(v) > 1e9 {
				return Report{}, errors.New("invalid setup coordinate")
			}
		}
	}
	if len(setup.MachinePosition) != 0 && len(setup.MachinePosition) != 3 {
		return Report{}, errors.New("setup machine position requires XYZ")
	}
	if len(setup.G92) != 0 && len(setup.G92) < 3 {
		return Report{}, errors.New("setup G92 requires XYZ")
	}
	if setup.TLO != nil && !finite(*setup.TLO) {
		return Report{}, errors.New("invalid setup TLO")
	}
	for _, r := range setup.Rotations {
		if !finite(r) {
			return Report{}, errors.New("invalid setup rotation")
		}
	}
	for _, l := range setup.Limits {
		for _, v := range []*float64{l.Minimum, l.Maximum, l.MaxFeed} {
			if v != nil && !finite(*v) {
				return Report{}, errors.New("invalid limit")
			}
		}
		if l.Minimum != nil && l.Maximum != nil && *l.Minimum >= *l.Maximum {
			return Report{}, errors.New("travel minimum must be below maximum")
		}
	}
	p := inspector{setup: setup, units: setup.Units, distance: setup.DistanceMode, plane: setup.Plane, coord: setup.CoordinateSystem, tlo: setup.TLO, activeSeg: -1, geometry: true, feedMode: "G94", unitSet: map[string]bool{}, wcsSet: map[string]bool{}, tools: map[int]bool{}, limitsMissing: map[string]bool{}}
	p.report = Report{SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), GeometryComplete: true, MachineBounds: map[string]Extent{}, WorkBounds: map[string]map[string]Extent{}, Actions: []Action{}, Issues: []Issue{}, Notes: []string{"Inspection sends no machine commands. Geometry covers linear moves and G17/G18/G19 circular or helical arcs with supported modal state. Unknown commands can invalidate subsequent estimates. No stock, fixture, cutter, backlash or collision model is included. Current setup values are a snapshot, not a guarantee of later execution state."}}
	if len(setup.MachinePosition) == 3 {
		for i, v := range setup.MachinePosition {
			p.machine[i] = ptr(v)
		}
		p.work = p.convert(p.machine, false)
	}
	for i, line := range strings.Split(string(data), "\n") {
		p.report.Lines = i + 1
		if len(line) > 8192 {
			p.issue(i+1, "line_length", "Line exceeds 8192 bytes", true)
			p.geometry = false
			continue
		}
		w, err := words(line)
		if err != nil {
			p.issue(i+1, "syntax", err.Error(), true)
			p.geometry = false
			continue
		}
		if len(w) == 0 {
			continue
		}
		if p.ended {
			p.issue(i+1, "after_end", "Words after program end were not interpreted", true)
			continue
		}
		p.block(i+1, w)
	}
	if !p.geometry {
		p.report.GeometryComplete = false
	}
	for u := range p.unitSet {
		p.report.Units = append(p.report.Units, u)
	}
	sort.Strings(p.report.Units)
	for w := range p.wcsSet {
		p.report.CoordinateSystems = append(p.report.CoordinateSystems, w)
	}
	sort.Strings(p.report.CoordinateSystems)
	for t := range p.tools {
		p.report.Tools = append(p.report.Tools, t)
	}
	sort.Ints(p.report.Tools)
	return p.report, nil
}
func mapValues(m map[string][]float64) [][]float64 {
	var out [][]float64
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func (p *inspector) block(line int, ws []word) {
	values := map[byte]float64{}
	machineBlock := false
	noMotion := false
	motionExplicit := false
	hasM6 := false
	hasSpindleStart := false
	auxCode := ""
	groups := map[string]bool{}
	unknown := func(s string) {
		p.issue(line, "unsupported", s+" is not interpreted; subsequent geometry is incomplete", true)
		p.geometry = false
	}
	modal := func(group string) {
		if groups[group] {
			unknown("multiple " + group + " words")
		}
		groups[group] = true
	}
	for _, w := range ws {
		if w.letter != 'G' && w.letter != 'M' && w.letter != 'N' {
			if _, ok := values[w.letter]; ok {
				unknown("duplicate " + string(w.letter) + " word")
			}
			values[w.letter] = w.value
		}
		if w.letter == 'G' {
			g := code('G', w.value)
			switch {
			case g == "G20" || g == "G21":
				modal("units")
				p.units = "mm"
				if g == "G20" {
					p.units = "inch"
				}
			case g == "G90" || g == "G91":
				modal("distance")
				p.distance = g
			case g == "G17" || g == "G18" || g == "G19":
				modal("plane")
				p.plane = g
			case wcs(g):
				modal("coordinate system")
				if g != p.coord {
					prevCoord := p.coord
					prevWorkZ := p.work[2]
					p.coord = g
					p.work = p.convert(p.machine, false)
					if p.work[2] == nil && prevWorkZ != nil && p.pendingToolChangeTLO && prevCoord != "" {
						oldOff := p.setup.WorkOffsets[prevCoord]
						newOff := p.setup.WorkOffsets[g]
						if len(oldOff) >= 3 && len(newOff) >= 3 && p.setup.Rotations[prevCoord] == 0 && p.setup.Rotations[g] == 0 {
							p.work[2] = ptr(*prevWorkZ + oldOff[2] - newOff[2])
						}
					}
				}
			case g == "G0" || g == "G1" || g == "G2" || g == "G3":
				modal("motion")
				p.motion = g
				motionExplicit = true
			case g == "G53":
				machineBlock = true
				p.report.UsesMachineCoordinates = true
			case g == "G94":
				modal("feed mode")
				if p.feedMode != g {
					p.feed = nil
				}
				p.feedMode = g
			case g == "G93":
				modal("feed mode")
				p.feed = nil
				p.feedMode = g
				p.issue(line, "inverse_time_feed", "Inverse-time feed is not evaluated in mm/min", false)
			case g == "G4":
				noMotion = true
				p.action(line, g, nil)
			case g == "G43" || g == "G43.1" || g == "G49":
				p.action(line, g, nil)
				p.issue(line, "tlo_change", "Tool offset changes require a new physical TLO check", true)
				p.tlo = nil
				unknown(g)
			default:
				unknown(g)
			}
		}
		if w.letter == 'M' {
			m := code('M', w.value)
			switch m {
			case "M3", "M4":
				p.action(line, m, nil)
				p.spindleStopped = false
				hasSpindleStart = true
			case "M5":
				p.action(line, m, nil)
				p.spindleStopped = true
			case "M7", "M8", "M9", "M0", "M1", "M802", "M821", "M822", "M831", "M832", "M841", "M842", "M852":
				p.action(line, m, nil)
			case "M801", "M851":
				if auxCode != "" {
					unknown("multiple auxiliary output M-codes")
				}
				auxCode = m
			case "M2", "M30":
				p.action(line, m, nil)
				p.ended = true
			case "M6":
				p.action(line, m, nil)
				hasM6 = true
			default:
				p.action(line, m, nil)
				unknown(m)
			}
		}
		if !strings.ContainsRune("NGMXYZIJKRFSTP", rune(w.letter)) {
			unknown(string(w.letter) + " word")
		}
	}
	if p.units != "" {
		p.unitSet[p.units] = true
	}
	if p.coord != "" {
		p.wcsSet[p.coord] = true
	}
	scale := 1.0
	if p.units == "inch" {
		scale = 25.4
	}
	if v, ok := values['T']; ok {
		if math.Trunc(v) != v || v < 0 || v > 999999 {
			unknown("invalid tool number")
		} else {
			t := int(v)
			p.tools[t] = true
			p.currentTool = &t
			p.action(line, "T", ptr(v))
			if !hasM6 {
				p.beginToolSegment(t, line, false)
			}
		}
	}
	if hasM6 {
		if !p.setup.AllowMultiTool {
			p.issue(line, "tool_change", "Manual tool change and a new TLO check are required", true)
			p.tlo = nil
			p.work = point{}
			p.machine = point{}
			p.geometry = false
		} else {
			p.issue(line, "tool_change", "Manual tool change requires a physical tool-setter TLO check before cutting", false)
			p.tlo = nil
			p.pendingToolChangeTLO = true
			p.postM6UnknownAxis = [3]bool{true, true, true}
			if !p.notedPendingTLO {
				p.report.Notes = append(p.report.Notes, "Post-M6 machine-Z limits depend on physical M490.2 tool-setter measurement at tool change.")
				p.notedPendingTLO = true
			}
			p.machine = point{}
			p.work = point{}
			if p.currentTool != nil {
				p.beginToolSegment(*p.currentTool, line, true)
			}
		}
	}
	if auxCode != "" {
		if hasSpindleStart {
			unknown(auxCode + " combined with spindle M-code")
		}
		if noMotion {
			unknown(auxCode + " combined with dwell")
		}
		if v, ok := values['S']; ok {
			if v < 0 || v > 100 {
				unknown(auxCode + " power outside 0–100")
			} else {
				p.action(line, auxCode, ptr(v))
			}
		} else {
			p.action(line, auxCode, nil)
		}
	}
	if v, ok := values['S']; ok && !noMotion && auxCode == "" {
		if v < 0 {
			unknown("negative spindle speed")
		} else {
			p.spindleSpeed = ptr(v)
			rangeValue(&p.report.SpindleRPM, v)
			p.action(line, "S", ptr(v))
		}
	}
	if v, ok := values['F']; ok {
		if v <= 0 {
			unknown("non-positive feed")
		} else if p.units != "" && p.feedMode == "G94" {
			p.feed = ptr(v * scale)
			rangeValue(&p.report.FeedMMMin, *p.feed)
		} else {
			p.feed = nil
			p.issue(line, "unknown_feed", "Feed cannot be resolved to mm/min", false)
		}
	}
	hasAxis := false
	for _, axis := range []byte{'X', 'Y', 'Z'} {
		_, ok := values[axis]
		hasAxis = hasAxis || ok
	}
	hasArcWord := false
	for _, letter := range []byte{'I', 'J', 'K', 'R'} {
		if _, ok := values[letter]; ok {
			hasArcWord = true
		}
	}
	hasArc := (motionExplicit || hasArcWord) && (p.motion == "G2" || p.motion == "G3")
	if noMotion {
		if hasAxis || motionExplicit || hasArcWord {
			unknown("motion combined with dwell")
		}
		return
	}
	if _, ok := values['P']; ok {
		unknown("P outside a supported dwell")
	}
	if hasArcWord && p.motion != "G2" && p.motion != "G3" {
		unknown("arc parameters without arc motion")
	}
	if !hasAxis && !hasArc {
		return
	}
	p.report.MotionBlocks++
	if !p.geometry {
		return
	}
	if p.units == "" || p.distance == "" || p.motion == "" || (!machineBlock && p.coord == "") {
		p.issue(line, "unknown_modal_state", "Motion requires known units, distance mode, coordinate system and motion mode", true)
		p.machine = point{}
		p.work = point{}
		return
	}
	if machineBlock && (p.distance != "G90" || (p.motion != "G0" && p.motion != "G1")) {
		unknown("G53 without absolute linear motion")
		return
	}
	start := p.work
	if machineBlock {
		start = p.machine
	}
	end := start
	for i, axis := range []byte{'X', 'Y', 'Z'} {
		if v, ok := values[axis]; ok {
			v *= scale
			if p.distance == "G91" {
				if start[i] == nil {
					end[i] = nil
					p.postM6UnknownAxis[i] = false
					continue
				}
				v += *start[i]
			}
			end[i] = ptr(v)
		}
	}
	if p.motion != "G0" && p.feedMode == "G94" && p.feed == nil {
		p.issue(line, "unknown_feed", "Cutting feed is not established by the program or setup", false)
	}
	points := []point{start, end}
	var arcParams *ArcParams
	if p.motion == "G2" || p.motion == "G3" {
		var err error
		points, arcParams, err = arc(start, end, values, scale, p.motion == "G2", p.plane)
		if err != nil {
			p.issue(line, "arc", err.Error(), true)
			p.geometry = false
			return
		}
	}
	if p.feed != nil && p.motion != "G0" {
		checkAxisFeedLimits(p, line, start, end, arcParams)
	}
	prevWork := p.work
	_, zCommanded := values['Z']
	for _, q := range points {
		if machineBlock {
			w := p.convert(q, false)
			// After M6 with pending TLO, work Z cannot be derived from machine Z.
			// Preserve known pre-block work Z for the move start (before G53 moves Z)
			// or when this G53 block does not move Z, so valid G53 parks do not
			// clear GeometryComplete.
			if w[2] == nil && p.pendingToolChangeTLO && prevWork[2] != nil && (!zCommanded || q[2] == nil) {
				w[2] = prevWork[2]
			}
			p.record(line, w, q)
		} else {
			p.record(line, q, p.convert(q, true))
		}
	}
	segDur := segmentDurationSeconds(p.motion, start, end, arcParams, p.feed)
	p.report.EstimatedSeconds += segDur
	if p.activeSeg >= 0 {
		seg := &p.report.ToolSegments[p.activeSeg]
		seg.MotionBlocks++
		seg.EndLine = line
		seg.EstimatedSeconds += segDur
	}
	if p.setup.IncludeMoves {
		limit := maxRecordedMoves
		if p.setup.MaxMoves > 0 {
			limit = p.setup.MaxMoves
		}
		if len(p.report.Moves) < limit {
			mv := Move{
				Line:               line,
				Motion:             p.motion,
				CoordinateSystem:   p.coord,
				MachineCoordinates: machineBlock,
				Start:              start,
				End:                end,
				Arc:                arcParams,
			}
			if p.motion != "G0" && p.feed != nil {
				mv.Feed = ptr(*p.feed)
			}
			if p.spindleSpeed != nil && !p.spindleStopped {
				mv.SpindleRPM = ptr(*p.spindleSpeed)
			}
			if p.currentTool != nil {
				t := *p.currentTool
				mv.Tool = &t
			}
			p.report.Moves = append(p.report.Moves, mv)
		} else {
			p.report.MovesTruncated = true
		}
	}
	if machineBlock {
		p.machine = end
		p.work = p.convert(end, false)
		if p.work[2] == nil && p.pendingToolChangeTLO {
			if !zCommanded && prevWork[2] != nil {
				p.work[2] = prevWork[2]
			} else if zCommanded && p.machine[2] != nil {
				// Machine Z changed while TLO is pending; work Z is unknown until
				// re-established by a subsequent absolute work-frame Z move.
				p.postM6UnknownAxis[2] = true
			}
		}
	} else {
		p.work = end
		p.machine = p.convert(end, true)
	}
	for i := 0; i < 3; i++ {
		if p.work[i] != nil {
			p.postM6UnknownAxis[i] = false
		}
	}
}

func segmentDurationSeconds(motion string, start, end point, arcParams *ArcParams, feed *float64) float64 {
	var dist float64
	if arcParams != nil {
		_, _, wAxis, _, _, _, ok := arcPlaneAxes(arcParams.Plane)
		if !ok {
			wAxis = 2
		}
		dw := 0.0
		if start[wAxis] != nil && end[wAxis] != nil {
			dw = *end[wAxis] - *start[wAxis]
		} else if start[wAxis] != nil || end[wAxis] != nil {
			return 0
		}
		dist = math.Hypot(arcParams.Radius*arcParams.Sweep, dw)
	} else {
		var d [3]float64
		for i := 0; i < 3; i++ {
			if start[i] != nil && end[i] != nil {
				d[i] = *end[i] - *start[i]
			} else if start[i] != nil || end[i] != nil {
				return 0
			}
		}
		dist = math.Sqrt(d[0]*d[0] + d[1]*d[1] + d[2]*d[2])
	}
	if dist <= 0 {
		return 0
	}
	var speed float64
	if motion == "G0" {
		speed = assumedRapidMMMin
	} else if feed != nil && *feed > 0 {
		speed = *feed
	} else {
		return 0
	}
	return (dist / speed) * 60.0
}

func angle(v float64) float64 {
	v = math.Mod(v, 2*math.Pi)
	if v < 0 {
		v += 2 * math.Pi
	}
	return v
}

// arcPlaneAxes returns the right-handed (u, v) in-plane axes, helical axis w,
// center offset word letters for u and v, and the rejected offset letter.
func arcPlaneAxes(plane string) (uAxis, vAxis, wAxis int, uKey, vKey, badKey byte, ok bool) {
	switch plane {
	case "G17":
		return 0, 1, 2, 'I', 'J', 'K', true
	case "G18":
		return 2, 0, 1, 'K', 'I', 'J', true
	case "G19":
		return 1, 2, 0, 'J', 'K', 'I', true
	default:
		return 0, 0, 0, 0, 0, 0, false
	}
}

func arc(start, end point, v map[byte]float64, scale float64, cw bool, plane string) ([]point, *ArcParams, error) {
	uAxis, vAxis, wAxis, uKey, vKey, badKey, ok := arcPlaneAxes(plane)
	if !ok {
		return nil, nil, errors.New("arc requires a known plane (G17, G18, or G19)")
	}
	if start[uAxis] == nil || start[vAxis] == nil || end[uAxis] == nil || end[vAxis] == nil {
		return nil, nil, fmt.Errorf("arc start and end coordinates must be known for %s", plane)
	}
	if _, bad := v[badKey]; bad {
		return nil, nil, fmt.Errorf("%c is not supported for %s arcs", badKey, plane)
	}
	u0, v0, u1, v1 := *start[uAxis], *start[vAxis], *end[uAxis], *end[vAxis]
	ou, ouok := v[uKey]
	ov, ovok := v[vKey]
	r, rok := v['R']
	cu, cv := u0+ou*scale, v0+ov*scale
	sweepFor := func(cu, cv float64) float64 {
		a0, a1 := math.Atan2(v0-cv, u0-cu), math.Atan2(v1-cv, u1-cu)
		if cw {
			return angle(a0 - a1)
		}
		return angle(a1 - a0)
	}
	if rok {
		if ouok || ovok {
			return nil, nil, fmt.Errorf("arc mixes R and %c/%c", uKey, vKey)
		}
		r *= scale
		du, dv := u1-u0, v1-v0
		d := math.Hypot(du, dv)
		if d == 0 || r == 0 || d > 2*math.Abs(r)+1e-6 {
			return nil, nil, errors.New("invalid radius arc")
		}
		h := math.Sqrt(math.Max(0, r*r-d*d/4))
		cu, cv = (u0+u1)/2-dv/d*h, (v0+v1)/2+du/d*h
		if (sweepFor(cu, cv) > math.Pi) != (r < 0) {
			cu, cv = (u0+u1)/2+dv/d*h, (v0+v1)/2-du/d*h
		}
	} else if !ouok && !ovok {
		return nil, nil, errors.New("arc lacks center or radius")
	}
	radius := math.Hypot(u0-cu, v0-cv)
	if radius == 0 || math.Abs(math.Hypot(u1-cu, v1-cv)-radius) > math.Max(0.005, radius*0.0001) {
		return nil, nil, errors.New("arc radius differs between start and end")
	}
	a0 := math.Atan2(v0-cv, u0-cu)
	sweep := sweepFor(cu, cv)
	if !rok && math.Hypot(u1-u0, v1-v0) < 1e-9 {
		sweep = 2 * math.Pi
	}
	out := []point{start, end}
	for n := 0; n < 4; n++ {
		a := float64(n) * math.Pi / 2
		d := angle(a - a0)
		if cw {
			d = angle(a0 - a)
		}
		if d <= sweep+1e-9 {
			var q point
			q[uAxis] = ptr(cu + radius*math.Cos(a))
			q[vAxis] = ptr(cv + radius*math.Sin(a))
			if start[wAxis] != nil && end[wAxis] != nil && sweep > 0 {
				q[wAxis] = ptr(*start[wAxis] + (*end[wAxis]-*start[wAxis])*d/sweep)
			}
			out = append(out, q)
		}
	}
	params := &ArcParams{
		Plane:      plane,
		Center:     [2]float64{cu, cv},
		Radius:     radius,
		Clockwise:  cw,
		StartAngle: a0,
		Sweep:      sweep,
	}
	return out, params, nil
}
