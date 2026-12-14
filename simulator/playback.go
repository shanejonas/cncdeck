package simulator

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	plannerAlphaMaxRateMMMin = 3000.0 // Carvera Air max rapid rate (mm/min)
	plannerAccelMMPerSec2    = 500.0  // Smoothieware acceleration (mm/s^2)
	plannerJunctionDevMM     = 0.05   // Smoothieware junction_deviation (mm)
)

// LineCutLoad supplies physics cutting loads for a single 1-based G-code line,
// injected via Server.SetCutPhysicsProvider (for example from CutSim) without
// creating an import cycle between simulator and workspace.
type LineCutLoad struct {
	Line             int
	SpindlePowerW    float64
	CuttingForceN    float64
	DeflectionMM     float64
	EngagementDeg    float64
	RemovedVolumeMM3 float64
	SteepTightHelix  bool
	RapidIntoStock   bool
	FixtureCollision bool
}

// CutPhysicsProvider computes per-line cutting loads for an uploaded NC program.
type CutPhysicsProvider func(program []byte) map[int]LineCutLoad

// SetCutPhysicsProvider registers an optional callback that provides cutting
// load and collision data per G-code line during accurate playback.
func (s *Server) SetCutPhysicsProvider(fn CutPhysicsProvider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cutPhysicsProvider = fn
}

type playbackBlockKind int

const (
	blockMotionLinear playbackBlockKind = iota
	blockMotionArcCW
	blockMotionArcCCW
	blockDwell
	blockSpindleOn
	blockSpindleOff
	blockToolChange
	blockVacuumOn
	blockVacuumOff
	blockProgramEnd
)

type playbackBlock struct {
	lineNum       int
	kind          playbackBlockKind
	isRapid       bool
	startPos      [3]float64
	endPos        [3]float64
	arcCenterXY   [2]float64
	arcStartAngle float64
	arcSweepRad   float64
	arcRadius     float64
	distanceMM    float64
	entryTangent  [3]float64
	exitTangent   [3]float64
	feedMMMin     float64
	junctionMMMin float64 // max corner speed into next block
	dwellSec      float64
	spindleRPM    float64
	tool          int
	flutesHint    int
}

var fluteHintPattern = regexp.MustCompile(`(?i)\b([1-6])F\b`)

func parseFluteHint(comment string) int {
	m := fluteHintPattern.FindStringSubmatch(comment)
	if len(m) != 2 {
		return 0
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v < 1 || v > 6 {
		return 0
	}
	return v
}

func workToMachineXY(wx, wy float64, offset [3]float64, rotDeg float64) (float64, float64) {
	if rotDeg == 0 {
		return offset[0] + wx, offset[1] + wy
	}
	rad := rotDeg * math.Pi / 180.0
	c, sn := math.Cos(rad), math.Sin(rad)
	return offset[0] + c*wx - sn*wy, offset[1] + sn*wx + c*wy
}

func machineToWorkXY(mx, my float64, offset [3]float64, rotDeg float64) (float64, float64) {
	dx, dy := mx-offset[0], my-offset[1]
	if rotDeg == 0 {
		return dx, dy
	}
	rad := rotDeg * math.Pi / 180.0
	c, sn := math.Cos(rad), math.Sin(rad)
	return c*dx + sn*dy, -sn*dx + c*dy
}

func parseAccurateBlocks(
	data []byte,
	start [3]float64,
	offsets [6][3]float64,
	rotations [6]float64,
	activeWCS int,
	tlo float64,
) ([]playbackBlock, int) {
	rawLines := strings.Split(string(data), "\n")
	totalLines := len(rawLines)
	if totalLines > 0 && strings.TrimSpace(rawLines[totalLines-1]) == "" {
		totalLines--
	}

	var blocks []playbackBlock
	cur := start
	motion := 0 // 0=G0, 1=G1, 2=G2, 3=G3
	absolute := true
	scale := 1.0
	wcs := activeWCS
	if wcs < 0 || wcs >= 6 {
		wcs = 0
	}
	feedMMMin := 600.0
	modalRPM := 10000.0
	pendingTool := -1
	flutesHint := 2

	for idx, rawLine := range rawLines {
		lineNum := idx + 1
		var clean strings.Builder
		var comment strings.Builder
		depth := 0
		for _, r := range rawLine {
			if r == ';' && depth == 0 {
				comment.WriteString(rawLine[strings.IndexRune(rawLine, ';')+1:])
				break
			}
			if r == '(' {
				depth++
				continue
			}
			if r == ')' {
				if depth > 0 {
					depth--
				}
				continue
			}
			if depth == 0 {
				clean.WriteRune(r)
			} else {
				comment.WriteRune(r)
			}
		}
		if fh := parseFluteHint(comment.String()); fh > 0 {
			flutesHint = fh
		}
		line := strings.ToUpper(strings.TrimSpace(clean.String()))
		if line == "" || line == "%" {
			continue
		}

		machineBlock := false
		hasM6 := false
		hasM3 := false
		hasM4 := false
		hasM5 := false
		hasM30 := false
		hasM851 := false
		hasM852 := false
		hasG4 := false
		hasAxis := false
		hasIJ := false
		hasR := false
		var pVal, sVal, rVal float64
		hasP, hasS := false, false
		var vals [3]float64
		var setAxis [3]bool
		var ijVals [2]float64

		for i := 0; i < len(line); {
			if line[i] == ' ' || line[i] == '\t' || line[i] == '\r' {
				i++
				continue
			}
			letter := line[i]
			if letter < 'A' || letter > 'Z' {
				break
			}
			i++
			startIdx := i
			if i < len(line) && (line[i] == '+' || line[i] == '-') {
				i++
			}
			for i < len(line) && ((line[i] >= '0' && line[i] <= '9') || line[i] == '.') {
				i++
			}
			v, err := strconv.ParseFloat(line[startIdx:i], 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			switch letter {
			case 'G':
				g := int(math.Round(v))
				switch g {
				case 0, 1, 2, 3:
					motion = g
				case 4:
					hasG4 = true
				case 20:
					scale = 25.4
				case 21:
					scale = 1.0
				case 53:
					machineBlock = true
				case 54, 55, 56, 57, 58, 59:
					wcs = g - 54
				case 90:
					absolute = true
				case 91:
					absolute = false
				}
			case 'M':
				m := int(math.Round(v))
				switch m {
				case 2, 30:
					hasM30 = true
				case 3:
					hasM3 = true
				case 4:
					hasM4 = true
				case 5:
					hasM5 = true
				case 6:
					hasM6 = true
				case 851:
					hasM851 = true
				case 852:
					hasM852 = true
				}
			case 'T':
				if v >= 0 {
					pendingTool = int(math.Round(v))
				}
			case 'F':
				if v > 0 {
					feedMMMin = v * scale
				}
			case 'S':
				sVal = v
				hasS = true
				if !hasM851 && !hasG4 && v >= 0 {
					modalRPM = v
				}
			case 'P':
				pVal = v
				hasP = true
			case 'R':
				rVal = v * scale
				hasR = true
			case 'X':
				setAxis[0], vals[0], hasAxis = true, v*scale, true
			case 'Y':
				setAxis[1], vals[1], hasAxis = true, v*scale, true
			case 'Z':
				setAxis[2], vals[2], hasAxis = true, v*scale, true
			case 'I':
				ijVals[0], hasIJ = v*scale, true
			case 'J':
				ijVals[1], hasIJ = v*scale, true
			}
		}

		if hasM851 {
			blocks = append(blocks, playbackBlock{lineNum: lineNum, kind: blockVacuumOn})
		}
		if hasM852 {
			blocks = append(blocks, playbackBlock{lineNum: lineNum, kind: blockVacuumOff})
		}
		if hasM6 && pendingTool >= 0 {
			blocks = append(blocks, playbackBlock{
				lineNum:    lineNum,
				kind:       blockToolChange,
				tool:       pendingTool,
				flutesHint: flutesHint,
			})
		}
		if hasM3 || hasM4 {
			rpm := modalRPM
			if hasS && sVal > 0 {
				rpm = sVal
			}
			blocks = append(blocks, playbackBlock{
				lineNum:    lineNum,
				kind:       blockSpindleOn,
				spindleRPM: rpm,
				flutesHint: flutesHint,
			})
		}
		if hasM5 {
			blocks = append(blocks, playbackBlock{lineNum: lineNum, kind: blockSpindleOff})
		}
		if hasG4 {
			dwell := 0.0
			if hasP {
				// Smoothieware G4 P<sec> (values >= 100 treated as ms fallback)
				if pVal >= 100 {
					dwell = pVal / 1000.0
				} else {
					dwell = pVal
				}
			} else if hasS {
				dwell = sVal
			}
			if dwell > 0 {
				blocks = append(blocks, playbackBlock{
					lineNum:  lineNum,
					kind:     blockDwell,
					dwellSec: dwell,
				})
			}
		}

		if hasAxis || ((motion == 2 || motion == 3) && (hasIJ || hasR)) {
			next := cur
			off := offsets[wcs]
			rot := rotations[wcs]
			if machineBlock {
				for a := 0; a < 3; a++ {
					if setAxis[a] {
						next[a] = vals[a]
					}
				}
			} else if absolute {
				wx, wy := machineToWorkXY(cur[0], cur[1], off, rot)
				if setAxis[0] {
					wx = vals[0]
				}
				if setAxis[1] {
					wy = vals[1]
				}
				next[0], next[1] = workToMachineXY(wx, wy, off, rot)
				if setAxis[2] {
					next[2] = off[2] + tlo + vals[2]
				}
			} else {
				dx, dy := vals[0], vals[1]
				if rot != 0 {
					rad := rot * math.Pi / 180.0
					c, sn := math.Cos(rad), math.Sin(rad)
					next[0] += c*dx - sn*dy
					next[1] += sn*dx + c*dy
				} else {
					next[0] += dx
					next[1] += dy
				}
				if setAxis[2] {
					next[2] += vals[2]
				}
			}

			if motion == 0 || motion == 1 {
				dx, dy, dz := next[0]-cur[0], next[1]-cur[1], next[2]-cur[2]
				dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
				if dist > 1e-6 {
					tan := [3]float64{dx / dist, dy / dist, dz / dist}
					blkFeed := feedMMMin
					if motion == 0 {
						blkFeed = plannerAlphaMaxRateMMMin
					}
					blocks = append(blocks, playbackBlock{
						lineNum:      lineNum,
						kind:         blockMotionLinear,
						isRapid:      motion == 0,
						startPos:     cur,
						endPos:       next,
						distanceMM:   dist,
						entryTangent: tan,
						exitTangent:  tan,
						feedMMMin:    math.Min(blkFeed, plannerAlphaMaxRateMMMin),
						flutesHint:   flutesHint,
					})
				}
				cur = next
			} else if motion == 2 || motion == 3 {
				cw := motion == 2
				blk, ok := buildArcBlock(lineNum, cur, next, ijVals, hasIJ, rVal, hasR, cw, feedMMMin, flutesHint)
				if ok {
					blocks = append(blocks, blk)
				}
				cur = next
			}
		}

		if hasM30 {
			blocks = append(blocks, playbackBlock{lineNum: lineNum, kind: blockProgramEnd})
			break
		}
	}

	// Compute Smoothieware junction-deviation corner velocities between adjacent motion blocks.
	computeJunctionVelocities(blocks)
	return blocks, totalLines
}

func buildArcBlock(
	lineNum int,
	start, end [3]float64,
	ij [2]float64,
	hasIJ bool,
	rVal float64,
	hasR bool,
	cw bool,
	feedMMMin float64,
	flutesHint int,
) (playbackBlock, bool) {
	var cx, cy, radius float64
	if hasIJ {
		cx = start[0] + ij[0]
		cy = start[1] + ij[1]
		radius = math.Hypot(ij[0], ij[1])
	} else if hasR && math.Abs(rVal) > 1e-6 {
		dx := end[0] - start[0]
		dy := end[1] - start[1]
		chord := math.Hypot(dx, dy)
		radius = math.Abs(rVal)
		if chord < 1e-6 || chord > 2*radius+1e-4 {
			return playbackBlock{}, false
		}
		hSq := radius*radius - (chord*chord)/4.0
		if hSq < 0 {
			hSq = 0
		}
		h := math.Sqrt(hSq)
		mx := (start[0] + end[0]) / 2.0
		my := (start[1] + end[1]) / 2.0
		// Left normal to chord
		nx := -dy / chord
		ny := dx / chord
		// Select center side based on CW/CCW and sign of R
		sign := 1.0
		if (cw && rVal > 0) || (!cw && rVal < 0) {
			sign = -1.0
		}
		cx = mx + sign*h*nx
		cy = my + sign*h*ny
	} else {
		return playbackBlock{}, false
	}
	if radius < 1e-6 {
		return playbackBlock{}, false
	}

	startAngle := math.Atan2(start[1]-cy, start[0]-cx)
	endAngle := math.Atan2(end[1]-cy, end[0]-cx)
	var sweep float64
	if cw {
		sweep = endAngle - startAngle
		for sweep >= 0 {
			sweep -= 2 * math.Pi
		}
		if math.Abs(end[0]-start[0]) < 1e-5 && math.Abs(end[1]-start[1]) < 1e-5 {
			sweep = -2 * math.Pi
		}
	} else {
		sweep = endAngle - startAngle
		for sweep <= 0 {
			sweep += 2 * math.Pi
		}
		if math.Abs(end[0]-start[0]) < 1e-5 && math.Abs(end[1]-start[1]) < 1e-5 {
			sweep = 2 * math.Pi
		}
	}

	xyLen := radius * math.Abs(sweep)
	dz := end[2] - start[2]
	dist := math.Hypot(xyLen, dz)
	if dist < 1e-6 {
		return playbackBlock{}, false
	}

	tangentAt := func(angle float64) [3]float64 {
		dir := 1.0
		if cw {
			dir = -1.0
		}
		tx := -math.Sin(angle) * dir * xyLen
		ty := math.Cos(angle) * dir * xyLen
		tz := dz
		l := math.Sqrt(tx*tx + ty*ty + tz*tz)
		if l < 1e-9 {
			return [3]float64{1, 0, 0}
		}
		return [3]float64{tx / l, ty / l, tz / l}
	}

	kind := blockMotionArcCCW
	if cw {
		kind = blockMotionArcCW
	}
	return playbackBlock{
		lineNum:       lineNum,
		kind:          kind,
		startPos:      start,
		endPos:        end,
		arcCenterXY:   [2]float64{cx, cy},
		arcStartAngle: startAngle,
		arcSweepRad:   sweep,
		arcRadius:     radius,
		distanceMM:    dist,
		entryTangent:  tangentAt(startAngle),
		exitTangent:   tangentAt(startAngle + sweep),
		feedMMMin:     math.Min(feedMMMin, plannerAlphaMaxRateMMMin),
		flutesHint:    flutesHint,
	}, true
}

func isMotionBlock(k playbackBlockKind) bool {
	return k == blockMotionLinear || k == blockMotionArcCW || k == blockMotionArcCCW
}

func computeJunctionVelocities(blocks []playbackBlock) {
	for i := 0; i < len(blocks); i++ {
		if !isMotionBlock(blocks[i].kind) {
			continue
		}
		// Find next immediately following motion block (if no non-motion pause separates them).
		if i+1 >= len(blocks) || !isMotionBlock(blocks[i+1].kind) {
			blocks[i].junctionMMMin = 0
			continue
		}
		u1 := blocks[i].exitTangent
		u2 := blocks[i+1].entryTangent
		cosTheta := clampFloat(u1[0]*u2[0]+u1[1]*u2[1]+u1[2]*u2[2], -1.0, 1.0)
		// Angle between reverse of u1 and u2: sin(theta/2) = sqrt((1 - cosTheta)/2)
		sinHalf := math.Sqrt(math.Max(0.0, (1.0-cosTheta)/2.0))
		vCap := math.Min(blocks[i].feedMMMin, blocks[i+1].feedMMMin) / 60.0
		var vJunc float64
		if sinHalf < 1e-5 {
			vJunc = vCap
		} else if sinHalf >= 0.9999 {
			vJunc = 0
		} else {
			vJunc = math.Sqrt(plannerAccelMMPerSec2 * plannerJunctionDevMM * sinHalf / (1.0 - sinHalf))
			if vJunc > vCap {
				vJunc = vCap
			}
		}
		blocks[i].junctionMMMin = vJunc * 60.0
	}
}

// trapezoidalBlockDuration computes the exact duration (seconds) of a motion
// block of distance distMM (mm) with entry, cruise, and exit velocities in mm/s
// under constant acceleration accel (mm/s^2).
func trapezoidalBlockDuration(distMM, vEntry, vCruise, vExit, accel float64) float64 {
	if distMM <= 1e-9 || vCruise <= 1e-6 || accel <= 1e-6 {
		return 0
	}
	vEntry = clampFloat(vEntry, 0, vCruise)
	vExit = clampFloat(vExit, 0, vCruise)

	dAccel := (vCruise*vCruise - vEntry*vEntry) / (2.0 * accel)
	dDecel := (vCruise*vCruise - vExit*vExit) / (2.0 * accel)

	if dAccel+dDecel <= distMM {
		tAccel := (vCruise - vEntry) / accel
		tDecel := (vCruise - vExit) / accel
		tCruise := (distMM - dAccel - dDecel) / vCruise
		return tAccel + tCruise + tDecel
	}

	// Triangular (peak-limited) velocity profile.
	vPeakSq := accel*distMM + 0.5*(vEntry*vEntry+vExit*vExit)
	vPeak := math.Sqrt(math.Max(0.0, vPeakSq))
	if vPeak < vEntry {
		vPeak = vEntry
	}
	if vPeak < vExit {
		vPeak = vExit
	}
	tAccel := math.Max(0.0, (vPeak-vEntry)/accel)
	tDecel := math.Max(0.0, (vPeak-vExit)/accel)
	t := tAccel + tDecel
	if t <= 1e-9 {
		return distMM / math.Max(vCruise, 1.0)
	}
	return t
}

func interpolateBlockPos(blk playbackBlock, frac float64) [3]float64 {
	frac = clampFloat(frac, 0.0, 1.0)
	if blk.kind == blockMotionLinear {
		return [3]float64{
			blk.startPos[0] + (blk.endPos[0]-blk.startPos[0])*frac,
			blk.startPos[1] + (blk.endPos[1]-blk.startPos[1])*frac,
			blk.startPos[2] + (blk.endPos[2]-blk.startPos[2])*frac,
		}
	}
	ang := blk.arcStartAngle + blk.arcSweepRad*frac
	return [3]float64{
		blk.arcCenterXY[0] + blk.arcRadius*math.Cos(ang),
		blk.arcCenterXY[1] + blk.arcRadius*math.Sin(ang),
		blk.startPos[2] + (blk.endPos[2]-blk.startPos[2])*frac,
	}
}

func (p *peer) playAccurate(name string, data []byte) {
	p.s.mu.Lock()
	startPos := p.s.position
	offsets := p.s.wcsOffsets
	rotations := p.s.wcsRotations
	activeWCS := p.s.activeWCS
	tlo := 0.0
	if p.s.faults.ToolOffset != nil {
		tlo = *p.s.faults.ToolOffset
	}
	cutProvider := p.s.cutPhysicsProvider
	startDelay := p.s.faults.StartDelay
	p.s.mu.Unlock()

	blocks, totalLines := parseAccurateBlocks(data, startPos, offsets, rotations, activeWCS, tlo)
	var cutLoads map[int]LineCutLoad
	if cutProvider != nil {
		cutLoads = cutProvider(data)
	}

	p.text("Playing " + name + "\r\n")
	p.s.mu.Lock()
	p.s.playing = true
	p.s.progress = 0
	p.s.currentLine = 0
	p.s.totalLines = totalLines
	p.s.currentFeed = 0
	p.s.commandedFeed = 0
	p.s.currentPowerW = 0
	p.s.elapsedSimSec = 0
	p.s.jobEpoch++
	epoch := p.s.jobEpoch
	p.s.mu.Unlock()

	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		if startDelay > 0 {
			select {
			case <-time.After(startDelay):
			case <-p.ctx.Done():
				return
			}
		}

		p.s.mu.Lock()
		if epoch != p.s.jobEpoch {
			p.s.mu.Unlock()
			return
		}
		p.s.state = "Run"
		p.s.spindle.lastStepAt = time.Now()
		p.s.mu.Unlock()
		p.status()

		const wallStep = 20 * time.Millisecond
		var chipPackingDrag float64
		var prevExitSpeedMMMin float64

		waitWhilePausedOrTool := func() bool {
			for {
				p.s.mu.Lock()
				if epoch != p.s.jobEpoch || !p.s.playing {
					p.s.mu.Unlock()
					return false
				}
				st := p.s.state
				measuring := p.s.measuringTool
				scale := p.s.effectiveTimeScaleLocked()
				spOv := float64(p.s.spindleOverride)
				if st == "Run" && !measuring {
					p.s.mu.Unlock()
					return true
				}
				p.s.currentFeed = 0
				p.s.currentPowerW = 0
				dtSim := wallStep.Seconds() * scale
				if p.s.useSpindlePhysicsLocked() {
					p.s.spindle.Step(dtSim, 0, 0, spOv)
					p.s.spindleRPM = p.s.spindle.filteredRPM
					p.s.spindle.lastStepAt = time.Now()
				}
				p.s.mu.Unlock()

				select {
				case <-time.After(wallStep):
				case <-p.ctx.Done():
					return false
				}
			}
		}

		for bi, blk := range blocks {
			if !waitWhilePausedOrTool() {
				return
			}

			p.s.mu.Lock()
			if epoch != p.s.jobEpoch || !p.s.playing {
				p.s.mu.Unlock()
				return
			}
			p.s.currentLine = blk.lineNum
			if totalLines > 0 {
				pct := int(math.Round(float64(blk.lineNum) / float64(totalLines) * 100.0))
				if pct > 99 {
					pct = 99
				}
				p.s.progress = pct
			}
			if blk.flutesHint > 0 {
				p.s.currentFlutes = blk.flutesHint
			}
			p.s.mu.Unlock()

			switch blk.kind {
			case blockVacuumOn:
				p.s.mu.Lock()
				p.s.extOn = true
				p.s.mu.Unlock()
			case blockVacuumOff:
				p.s.mu.Lock()
				p.s.extOn = false
				p.s.mu.Unlock()
			case blockSpindleOn:
				p.s.mu.Lock()
				now := time.Now()
				if p.s.useSpindlePhysicsLocked() {
					p.s.spindle.CommandStart(blk.spindleRPM, now)
					p.s.spindleRPM = p.s.spindle.filteredRPM
				} else {
					p.s.spindleRPM = blk.spindleRPM
				}
				p.s.mu.Unlock()
			case blockSpindleOff:
				p.s.mu.Lock()
				now := time.Now()
				if p.s.useSpindlePhysicsLocked() {
					p.s.spindle.CommandStop(now)
					p.s.spindleRPM = p.s.spindle.filteredRPM
				} else {
					p.s.spindleRPM = 0
				}
				p.s.mu.Unlock()
			case blockToolChange:
				prevExitSpeedMMMin = 0
				chipPackingDrag = 0
				p.s.mu.Lock()
				target := blk.tool
				p.s.faults.TargetTool = &target
				p.s.state = "Tool"
				p.s.currentFeed = 0
				p.s.currentPowerW = 0
				if p.s.useSpindlePhysicsLocked() {
					p.s.spindle.CommandStop(time.Now())
					p.s.spindleRPM = p.s.spindle.filteredRPM
				} else {
					p.s.spindleRPM = 0
				}
				p.s.mu.Unlock()
				p.status()
				if !waitWhilePausedOrTool() {
					return
				}
			case blockDwell:
				prevExitSpeedMMMin = 0
				remainingSim := blk.dwellSec
				for remainingSim > 1e-6 {
					if !waitWhilePausedOrTool() {
						return
					}
					p.s.mu.Lock()
					scale := p.s.effectiveTimeScaleLocked()
					spOv := float64(p.s.spindleOverride)
					dtSim := wallStep.Seconds() * scale
					if dtSim > remainingSim {
						dtSim = remainingSim
					}
					remainingSim -= dtSim
					p.s.elapsedSimSec += dtSim
					p.s.currentFeed = 0
					p.s.currentPowerW = 0
					if p.s.useSpindlePhysicsLocked() {
						p.s.spindle.Step(dtSim, 0, 0, spOv)
						p.s.spindleRPM = p.s.spindle.filteredRPM
						p.s.spindle.lastStepAt = time.Now()
					}
					p.s.mu.Unlock()
					sleepWall := time.Duration(dtSim / scale * float64(time.Second))
					if sleepWall > 0 {
						select {
						case <-time.After(sleepWall):
						case <-p.ctx.Done():
							return
						}
					}
				}
			case blockProgramEnd:
				prevExitSpeedMMMin = 0
				p.s.mu.Lock()
				if p.s.useSpindlePhysicsLocked() {
					p.s.spindle.CommandStop(time.Now())
				} else {
					p.s.spindleRPM = 0
				}
				p.s.mu.Unlock()
			case blockMotionLinear, blockMotionArcCW, blockMotionArcCCW:
				var load LineCutLoad
				if cutLoads != nil {
					load = cutLoads[blk.lineNum]
				}
				// Immediate collision or rapid-into-stock trip.
				if load.FixtureCollision || load.RapidIntoStock {
					p.s.mu.Lock()
					p.s.tripHaltLocked(HaltSpindleAlarm)
					p.s.mu.Unlock()
					p.text("ALARM: Collision / rapid into stock (H:41)\r\n")
					p.status()
					return
				}

				// Retract or non-helix clears accumulated chip packing drag.
				isRetract := blk.isRapid || blk.endPos[2] > blk.startPos[2]+0.05 || !load.SteepTightHelix

				p.s.mu.Lock()
				feedOv := float64(p.s.feedOverride) / 100.0
				p.s.commandedFeed = blk.feedMMMin
				p.s.mu.Unlock()

				effFeed := blk.feedMMMin
				if !blk.isRapid {
					effFeed = math.Min(blk.feedMMMin*feedOv, plannerAlphaMaxRateMMMin)
				}
				vEntry := prevExitSpeedMMMin / 60.0
				vCruise := effFeed / 60.0
				vExit := blk.junctionMMMin / 60.0
				if !blk.isRapid {
					vExit = math.Min(vExit*feedOv, vCruise)
				}
				blockSimSec := trapezoidalBlockDuration(blk.distanceMM, vEntry, vCruise, vExit, plannerAccelMMPerSec2)
				if blockSimSec < 0.001 {
					blockSimSec = 0.001
				}
				prevExitSpeedMMMin = vExit * 60.0

				elapsedBlk := 0.0
				for elapsedBlk < blockSimSec {
					if !waitWhilePausedOrTool() {
						return
					}
					p.s.mu.Lock()
					if epoch != p.s.jobEpoch || !p.s.playing {
						p.s.mu.Unlock()
						return
					}
					scale := p.s.effectiveTimeScaleLocked()
					curFeedOv := float64(p.s.feedOverride) / 100.0
					spOv := float64(p.s.spindleOverride)
					extOn := p.s.extOn

					// Live feed override dynamically adjusts remaining block speed.
					liveFeed := blk.feedMMMin
					if !blk.isRapid {
						liveFeed = math.Min(blk.feedMMMin*curFeedOv, plannerAlphaMaxRateMMMin)
					}
					stepSim := wallStep.Seconds() * scale
					// Cap step so we hit block end cleanly.
					remSim := blockSimSec - elapsedBlk
					if stepSim > remSim {
						stepSim = remSim
					}
					// Adjust progress pace if live feed override changed mid-block.
					paceRatio := 1.0
					if effFeed > 1e-6 && !blk.isRapid {
						paceRatio = liveFeed / effFeed
					}
					advSim := stepSim * paceRatio
					if elapsedBlk+advSim > blockSimSec {
						advSim = blockSimSec - elapsedBlk
					}
					elapsedBlk += advSim
					frac := clampFloat(elapsedBlk/blockSimSec, 0.0, 1.0)
					p.s.position = interpolateBlockPos(blk, frac)
					p.s.currentFeed = liveFeed
					p.s.commandedFeed = blk.feedMMMin
					p.s.elapsedSimSec += stepSim

					// Update chip-packing drag model.
					if load.SteepTightHelix {
						rate := 120.0
						if !extOn {
							rate = 320.0 // Amplified chip recutting without vacuum extraction
						}
						chipPackingDrag += rate * stepSim
					} else if isRetract {
						chipPackingDrag *= math.Exp(-stepSim / 0.15)
						if chipPackingDrag < 1.0 {
							chipPackingDrag = 0
						}
					}

					p.s.currentPowerW = load.SpindlePowerW + chipPackingDrag
					trippedH41 := false
					if p.s.useSpindlePhysicsLocked() {
						trippedH41 = p.s.spindle.Step(stepSim, load.SpindlePowerW, chipPackingDrag, spOv)
						p.s.spindleRPM = p.s.spindle.filteredRPM
						p.s.spindle.lastStepAt = time.Now()
					}
					if trippedH41 {
						p.s.tripHaltLocked(HaltSpindleAlarm)
						p.s.mu.Unlock()
						p.text("ALARM: Spindle overload / ESC alarm (H:41)\r\n")
						p.status()
						return
					}
					p.s.mu.Unlock()

					sleepWall := time.Duration(stepSim / scale * float64(time.Second))
					if sleepWall > 0 {
						select {
						case <-time.After(sleepWall):
						case <-p.ctx.Done():
							return
						}
					}
				}
				// Ensure exact endpoint reached for block.
				p.s.mu.Lock()
				if epoch == p.s.jobEpoch && p.s.playing {
					p.s.position = blk.endPos
				}
				p.s.mu.Unlock()
				if bi%4 == 0 {
					p.status()
				}
			}
		}

		// Program finished cleanly.
		p.s.mu.Lock()
		if epoch != p.s.jobEpoch {
			p.s.mu.Unlock()
			return
		}
		p.s.progress = 100
		if totalLines > 0 {
			p.s.currentLine = totalLines
		}
		p.s.currentFeed = 0
		p.s.currentPowerW = 0
		p.s.playing = false
		p.s.state = "Idle"
		if p.s.useSpindlePhysicsLocked() {
			p.s.spindle.CommandStop(time.Now())
		}
		p.s.mu.Unlock()
		p.status()
	}()
}
