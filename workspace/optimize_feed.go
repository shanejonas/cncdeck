package workspace

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	defaultMaxDeflectionMM     = 0.025
	defaultMaxPowerW           = 160.0
	defaultCornerEngagementDeg = 105.0
	defaultMinFeedScale        = 0.25
	minAllowedFeedScale        = 0.10
	defaultMaxFeedScale        = 1.40
	maxAllowedFeedScale        = 2.50
	defaultMaxFeedMMMin        = 2500.0
	defaultMinFeedMMMin        = 40.0
	feedRoundingStepMMMin      = 5.0
	maxFeedChanges             = 500
	lightPassForceRatio        = 0.45
	lightPassMaxEngagementDeg  = 60.0
	lightPassTargetHeadroom    = 0.75
	maxCornerDecelFraction     = 0.35
)

var defaultMaterialMaxForceN = map[string]float64{
	"aluminum_6061": 28.0,
	"aluminum_7075": 26.0,
	"brass":         28.0,
	"delrin":        22.0,
	"acrylic":       20.0,
	"fr4":           24.0,
	"hardwood":      22.0,
}

// FeedOptimizeOptions configures automatic per-line G-code feed-rate optimization.
type FeedOptimizeOptions struct {
	Material            string               `json:"material,omitempty"`
	MaxForceN           float64              `json:"max_force_n,omitempty"`
	MaxDeflectionMM     float64              `json:"max_deflection_mm,omitempty"`
	MaxPowerW           float64              `json:"max_power_w,omitempty"`
	CornerEngagementDeg float64              `json:"corner_engagement_deg,omitempty"`
	MinFeedScale        float64              `json:"min_feed_scale,omitempty"`
	MaxFeedScale        float64              `json:"max_feed_scale,omitempty"`
	MaxFeedMMMin        float64              `json:"max_feed_mm_min,omitempty"`
	MinFeedMMMin        float64              `json:"min_feed_mm_min,omitempty"`
	Calibrations        []CuttingCalibration `json:"calibrations,omitempty"`
}

// FeedChange records one feed-rate adjustment applied to a G-code line.
type FeedChange struct {
	Line          int     `json:"line"`
	OriginalFeed  float64 `json:"original_feed_mm_min"`
	OptimizedFeed float64 `json:"optimized_feed_mm_min"`
	Scale         float64 `json:"scale"`
	Reason        string  `json:"reason"`
	EngagementDeg float64 `json:"engagement_deg"`
	ForceN        float64 `json:"force_n"`
	DeflectionMM  float64 `json:"deflection_mm"`
}

// FeedOptimizeResult summarizes the before/after cutting physics, cycle time delta,
// per-line feed changes, and the rewritten G-code program.
type FeedOptimizeResult struct {
	OriginalSHA256            string       `json:"original_sha256"`
	OptimizedSHA256           string       `json:"optimized_sha256"`
	OriginalSeconds           float64      `json:"original_seconds"`
	OptimizedSeconds          float64      `json:"optimized_seconds"`
	TimeDeltaPercent          float64      `json:"time_delta_percent"`
	OriginalPeakForceN        float64      `json:"original_peak_force_n"`
	OptimizedPeakForceN       float64      `json:"optimized_peak_force_n"`
	OriginalPeakDeflectionMM  float64      `json:"original_peak_deflection_mm"`
	OptimizedPeakDeflectionMM float64      `json:"optimized_peak_deflection_mm"`
	OriginalPeakPowerW        float64      `json:"original_peak_power_w"`
	OptimizedPeakPowerW       float64      `json:"optimized_peak_power_w"`
	ModifiedLines             int          `json:"modified_lines"`
	SlowedLines               int          `json:"slowed_lines"`
	AcceleratedLines          int          `json:"accelerated_lines"`
	Changes                   []FeedChange              `json:"changes"`
	ChangesTruncated          bool                      `json:"changes_truncated,omitempty"`
	OptimizedProgram          string                    `json:"optimized_program"`
	BeforeSim                 CutSimResult              `json:"before_sim"`
	AfterSim                  CutSimResult              `json:"after_sim"`
	AppliedCalibrations       []ResolvedToolCalibration `json:"applied_calibrations,omitempty"`
	ChatterAdvisories         []string                  `json:"chatter_advisories,omitempty"`
}

func normalizeFeedOptimizeOptions(opt FeedOptimizeOptions, fallbackMaterial string) (FeedOptimizeOptions, MaterialLimits, error) {
	matName := strings.TrimSpace(opt.Material)
	if matName == "" {
		matName = strings.TrimSpace(fallbackMaterial)
	}
	matLimits, err := resolveMaterial(matName)
	if err != nil {
		return FeedOptimizeOptions{}, MaterialLimits{}, err
	}
	opt.Material = matLimits.Name

	if opt.MaxForceN == 0 {
		opt.MaxForceN = defaultMaterialMaxForceN[matLimits.Name]
		if opt.MaxForceN <= 0 {
			opt.MaxForceN = 28.0
		}
	} else if !finite(opt.MaxForceN) || opt.MaxForceN <= 0 {
		return FeedOptimizeOptions{}, MaterialLimits{}, errors.New("max_force_n must be positive and finite")
	}

	if opt.MaxDeflectionMM == 0 {
		opt.MaxDeflectionMM = defaultMaxDeflectionMM
	} else if !finite(opt.MaxDeflectionMM) || opt.MaxDeflectionMM <= 0 {
		return FeedOptimizeOptions{}, MaterialLimits{}, errors.New("max_deflection_mm must be positive and finite")
	}

	if opt.MaxPowerW == 0 {
		opt.MaxPowerW = defaultMaxPowerW
	} else if !finite(opt.MaxPowerW) || opt.MaxPowerW <= 0 {
		return FeedOptimizeOptions{}, MaterialLimits{}, errors.New("max_power_w must be positive and finite")
	}

	if opt.CornerEngagementDeg == 0 {
		opt.CornerEngagementDeg = defaultCornerEngagementDeg
	} else if !finite(opt.CornerEngagementDeg) || opt.CornerEngagementDeg <= 0 || opt.CornerEngagementDeg > 180.0 {
		return FeedOptimizeOptions{}, MaterialLimits{}, errors.New("corner_engagement_deg must be greater than 0 and at most 180")
	}

	if opt.MinFeedScale == 0 {
		opt.MinFeedScale = defaultMinFeedScale
	} else if !finite(opt.MinFeedScale) || opt.MinFeedScale < minAllowedFeedScale || opt.MinFeedScale > 1.0 {
		return FeedOptimizeOptions{}, MaterialLimits{}, fmt.Errorf("min_feed_scale must be between %.2f and 1.00", minAllowedFeedScale)
	}

	if opt.MaxFeedScale == 0 {
		opt.MaxFeedScale = defaultMaxFeedScale
	} else if !finite(opt.MaxFeedScale) || opt.MaxFeedScale < 1.0 || opt.MaxFeedScale > maxAllowedFeedScale {
		return FeedOptimizeOptions{}, MaterialLimits{}, fmt.Errorf("max_feed_scale must be between 1.00 and %.2f", maxAllowedFeedScale)
	}

	if opt.MaxFeedMMMin == 0 {
		opt.MaxFeedMMMin = defaultMaxFeedMMMin
	} else if !finite(opt.MaxFeedMMMin) || opt.MaxFeedMMMin <= 0 {
		return FeedOptimizeOptions{}, MaterialLimits{}, errors.New("max_feed_mm_min must be positive and finite")
	}

	if opt.MinFeedMMMin == 0 {
		opt.MinFeedMMMin = defaultMinFeedMMMin
	} else if !finite(opt.MinFeedMMMin) || opt.MinFeedMMMin <= 0 {
		return FeedOptimizeOptions{}, MaterialLimits{}, errors.New("min_feed_mm_min must be positive and finite")
	}
	if opt.MinFeedMMMin > opt.MaxFeedMMMin {
		return FeedOptimizeOptions{}, MaterialLimits{}, errors.New("min_feed_mm_min must be less than or equal to max_feed_mm_min")
	}

	return opt, matLimits, nil
}

// OptimizeGCodeFeeds simulates cutting physics on program, scales per-line F words to keep
// cutting force, cantilever deflection, spindle power, and corner engagement within target
// limits while gently accelerating very light passes, and re-simulates the rewritten program.
func OptimizeGCodeFeeds(setup Setup, program []byte, simOpts CutSimOptions, optOpts FeedOptimizeOptions) (FeedOptimizeResult, error) {
	opt, matLimits, err := normalizeFeedOptimizeOptions(optOpts, simOpts.Material)
	if err != nil {
		return FeedOptimizeResult{}, err
	}

	effectiveSimOpts := simOpts
	effectiveSimOpts.Material = matLimits.Name
	if len(optOpts.Calibrations) > 0 {
		effectiveSimOpts.Calibrations = optOpts.Calibrations
	}

	// Omit snapshots in the before pass so BeforeSim stays lean, but retain all
	// cutting moves so large multi-tool 3D programs are optimized end-to-end.
	beforeOpts := effectiveSimOpts
	beforeOpts.MaxSnapshots = 0
	beforeOpts.AllMoveStats = true

	beforeSim, err := SimulateCut(setup, program, beforeOpts)
	if err != nil {
		return FeedOptimizeResult{}, err
	}

	// Build normalized per-tool map and resolved empirical calibrations.
	optDefaultTool, _ := normalizeCutTool(effectiveSimOpts.DefaultTool, true)
	optTools := make(map[int]CutTool, len(effectiveSimOpts.Tools))
	for num, t := range effectiveSimOpts.Tools {
		if norm, normErr := normalizeCutTool(t, false); normErr == nil {
			optTools[num] = norm
		}
	}
	resolveOptTool := func(toolNum int) CutTool {
		if t, ok := optTools[toolNum]; ok {
			return t
		}
		return optDefaultTool
	}
	toolCalByNum := make(map[int]ResolvedToolCalibration)
	if len(effectiveSimOpts.Calibrations) > 0 {
		for num, t := range optTools {
			if cal, ok := ResolveToolCalibration(matLimits.Name, t, effectiveSimOpts.Calibrations); ok {
				toolCalByNum[num] = cal
			}
		}
		if cal, ok := ResolveToolCalibration(matLimits.Name, optDefaultTool, effectiveSimOpts.Calibrations); ok {
			if _, exists := toolCalByNum[optDefaultTool.Number]; !exists {
				toolCalByNum[optDefaultTool.Number] = cal
			}
		}
	}

	invKienzleExp := 1.0 / (1.0 - matLimits.Mc)

	// Aggregate worst-case cutting metrics per line in case a line appears more than once.
	lineStats := make(map[int]MoveCutStat, len(beforeSim.MoveStats))
	lineOrder := make([]int, 0, len(beforeSim.MoveStats))
	for _, st := range beforeSim.MoveStats {
		if st.Line <= 0 || (st.CuttingForceN <= 0 && st.RemovedVolumeMM3 <= 0) || st.FeedMMMin <= 0 {
			continue
		}
		existing, ok := lineStats[st.Line]
		if !ok {
			lineStats[st.Line] = st
			lineOrder = append(lineOrder, st.Line)
			continue
		}
		if st.CuttingForceN > existing.CuttingForceN {
			existing.CuttingForceN = st.CuttingForceN
		}
		if st.DeflectionMM > existing.DeflectionMM {
			existing.DeflectionMM = st.DeflectionMM
		}
		if st.SpindlePowerW > existing.SpindlePowerW {
			existing.SpindlePowerW = st.SpindlePowerW
		}
		if st.EngagementAngleDeg > existing.EngagementAngleDeg {
			existing.EngagementAngleDeg = st.EngagementAngleDeg
		}
		if st.ChipLoadMM > existing.ChipLoadMM {
			existing.ChipLoadMM = st.ChipLoadMM
		}
		if st.MRRMM3PerSec > existing.MRRMM3PerSec {
			existing.MRRMM3PerSec = st.MRRMM3PerSec
		}
		if movePlungeRateMMMin(st) > movePlungeRateMMMin(existing) {
			existing.StartPlate = st.StartPlate
			existing.EndPlate = st.EndPlate
			existing.PathLengthMM = st.PathLengthMM
		}
		lineStats[st.Line] = existing
	}

	targetFeeds := make(map[int]float64)
	changes := make([]FeedChange, 0)
	changesTruncated := false
	modifiedLines := 0
	slowedLines := 0
	acceleratedLines := 0

	chatterAdvisorySeen := make(map[string]bool)
	var chatterAdvisories []string

	for _, lineNum := range lineOrder {
		st := lineStats[lineNum]
		lineOpt := opt
		if cal, ok := toolCalByNum[st.Tool]; ok {
			if optOpts.MaxForceN == 0 && cal.MaxForceN > 0 {
				lineOpt.MaxForceN = cal.MaxForceN
			}
			if optOpts.MaxDeflectionMM == 0 && cal.MaxDeflection > 0 {
				lineOpt.MaxDeflectionMM = cal.MaxDeflection
			}
			if optOpts.MaxPowerW == 0 && cal.MaxPowerW > 0 {
				lineOpt.MaxPowerW = cal.MaxPowerW
			}
			if len(cal.AvoidChatterHz) > 0 && st.SpindleRPM > 0 {
				tool := resolveOptTool(st.Tool)
				flutes := maxInt(tool.Flutes, 1)
				toothHz := st.SpindleRPM * float64(flutes) / 60.0
				for _, hz := range cal.AvoidChatterHz {
					if hz <= 0 || toothHz <= 0 {
						continue
					}
					harm := math.Round(hz / toothHz)
					if harm < 1 {
						harm = 1
					}
					relDiff := math.Abs(hz-harm*toothHz) / hz
					if relDiff <= 0.08 {
						advKey := fmt.Sprintf("T%d|%.0f|%.0f", st.Tool, st.SpindleRPM, hz)
						if !chatterAdvisorySeen[advKey] {
							chatterAdvisorySeen[advKey] = true
							altRPMs := suggestChatterAvoidanceRPMs(hz, flutes, st.SpindleRPM)
							altText := ""
							if len(altRPMs) > 0 {
								parts := make([]string, len(altRPMs))
								for i, r := range altRPMs {
									parts[i] = fmt.Sprintf("%d", r)
								}
								altText = fmt.Sprintf(" Try RPM %s.", strings.Join(parts, " or "))
							}
							chatterAdvisories = append(chatterAdvisories, fmt.Sprintf("T%d (%s) at %.0f RPM excites learned %.0f Hz chatter band (harmonic %.0f× tooth-passing %.0f Hz).%s", st.Tool, cal.ToolSignature, st.SpindleRPM, hz, harm, toothHz, altText))
						}
					}
				}
			}
		}
		scale, reason := computeOptimizedFeedScale(st, lineOpt, matLimits, invKienzleExp)
		if reason == "" {
			continue
		}

		if scale < opt.MinFeedScale {
			scale = opt.MinFeedScale
		}
		if scale > opt.MaxFeedScale {
			scale = opt.MaxFeedScale
		}

		targetFeed := st.FeedMMMin * scale
		if targetFeed < opt.MinFeedMMMin {
			targetFeed = opt.MinFeedMMMin
		}
		if targetFeed > opt.MaxFeedMMMin {
			targetFeed = opt.MaxFeedMMMin
		}
		if scale < 1.0 {
			targetFeed = math.Floor(targetFeed/feedRoundingStepMMMin) * feedRoundingStepMMMin
		} else {
			targetFeed = math.Round(targetFeed/feedRoundingStepMMMin) * feedRoundingStepMMMin
		}
		if targetFeed < opt.MinFeedMMMin {
			targetFeed = math.Ceil(opt.MinFeedMMMin/feedRoundingStepMMMin) * feedRoundingStepMMMin
			if targetFeed > opt.MaxFeedMMMin {
				targetFeed = opt.MinFeedMMMin
			}
		}
		if targetFeed > opt.MaxFeedMMMin {
			targetFeed = math.Floor(opt.MaxFeedMMMin/feedRoundingStepMMMin) * feedRoundingStepMMMin
			if targetFeed < opt.MinFeedMMMin {
				targetFeed = opt.MaxFeedMMMin
			}
		}

		if math.Abs(targetFeed-st.FeedMMMin) < 1.0 {
			continue
		}

		appliedScale := targetFeed / st.FeedMMMin
		targetFeeds[lineNum] = targetFeed
		modifiedLines++
		if targetFeed < st.FeedMMMin {
			slowedLines++
		} else {
			acceleratedLines++
		}
		if len(changes) < maxFeedChanges {
			changes = append(changes, FeedChange{
				Line:          lineNum,
				OriginalFeed:  st.FeedMMMin,
				OptimizedFeed: targetFeed,
				Scale:         appliedScale,
				Reason:        reason,
				EngagementDeg: st.EngagementAngleDeg,
				ForceN:        st.CuttingForceN,
				DeflectionMM:  st.DeflectionMM,
			})
		} else {
			changesTruncated = true
		}
	}

	optimizedProgram := string(program)
	if len(targetFeeds) > 0 {
		optimizedProgram = rewriteGCodeFeeds(optimizedProgram, targetFeeds)
	}

	afterSim, err := SimulateCut(setup, []byte(optimizedProgram), effectiveSimOpts)
	if err != nil {
		return FeedOptimizeResult{}, fmt.Errorf("re-simulate optimized program: %w", err)
	}

	var timeDeltaPct float64
	if beforeSim.EstimatedSeconds > 0 {
		timeDeltaPct = ((afterSim.EstimatedSeconds - beforeSim.EstimatedSeconds) / beforeSim.EstimatedSeconds) * 100.0
	}

	if len(beforeSim.MoveStats) > maxMoveCutStats {
		beforeSim.MoveStats = beforeSim.MoveStats[:maxMoveCutStats]
		beforeSim.MoveStatsTruncated = true
	}

	return FeedOptimizeResult{
		OriginalSHA256:            beforeSim.SHA256,
		OptimizedSHA256:           afterSim.SHA256,
		OriginalSeconds:           beforeSim.EstimatedSeconds,
		OptimizedSeconds:          afterSim.EstimatedSeconds,
		TimeDeltaPercent:          timeDeltaPct,
		OriginalPeakForceN:        beforeSim.PeakForceN,
		OptimizedPeakForceN:       afterSim.PeakForceN,
		OriginalPeakDeflectionMM:  beforeSim.PeakDeflectionMM,
		OptimizedPeakDeflectionMM: afterSim.PeakDeflectionMM,
		OriginalPeakPowerW:        beforeSim.PeakPowerW,
		OptimizedPeakPowerW:       afterSim.PeakPowerW,
		ModifiedLines:             modifiedLines,
		SlowedLines:               slowedLines,
		AcceleratedLines:          acceleratedLines,
		Changes:                   changes,
		ChangesTruncated:          changesTruncated,
		OptimizedProgram:          optimizedProgram,
		BeforeSim:                 beforeSim,
		AfterSim:                  afterSim,
		AppliedCalibrations:       afterSim.AppliedCalibrations,
		ChatterAdvisories:         chatterAdvisories,
	}, nil
}

func movePlungeRateMMMin(st MoveCutStat) float64 {
	dz := st.EndPlate[2] - st.StartPlate[2]
	if dz >= -1e-6 || st.FeedMMMin <= 0 || st.PathLengthMM <= 1e-9 {
		return 0
	}
	return st.FeedMMMin * (-dz / st.PathLengthMM)
}

func computeOptimizedFeedScale(st MoveCutStat, opt FeedOptimizeOptions, mat MaterialLimits, invKienzleExp float64) (float64, string) {
	scale := 1.0
	reason := ""

	if st.CuttingForceN > opt.MaxForceN {
		s := math.Pow(opt.MaxForceN/st.CuttingForceN, invKienzleExp)
		if s < scale {
			scale = s
			reason = "force_limit"
		}
	}
	if st.DeflectionMM > opt.MaxDeflectionMM {
		s := math.Pow(opt.MaxDeflectionMM/st.DeflectionMM, invKienzleExp)
		if s < scale {
			scale = s
			reason = "deflection_limit"
		}
	}
	if st.SpindlePowerW > opt.MaxPowerW {
		s := math.Pow(opt.MaxPowerW/st.SpindlePowerW, invKienzleExp)
		if s < scale {
			scale = s
			reason = "spindle_power_limit"
		}
	}
	if mat.MaxPlungeMMMin > 0 {
		if plungeRate := movePlungeRateMMMin(st); plungeRate > mat.MaxPlungeMMMin {
			s := mat.MaxPlungeMMMin / plungeRate
			if s < scale {
				scale = s
				reason = "plunge_rate_limit"
			}
		}
	}
	if mat.MaxMRRMM3PerSec > 0 && st.MRRMM3PerSec > mat.MaxMRRMM3PerSec {
		s := mat.MaxMRRMM3PerSec / st.MRRMM3PerSec
		if s < scale {
			scale = s
			reason = "mrr_limit"
		}
	}

	if st.EngagementAngleDeg > opt.CornerEngagementDeg {
		denom := math.Max(180.0-opt.CornerEngagementDeg, 1.0)
		excess := (st.EngagementAngleDeg - opt.CornerEngagementDeg) / denom
		if excess > 1.0 {
			excess = 1.0
		}
		cornerFactor := 1.0 - maxCornerDecelFraction*excess
		if scale < 1.0 {
			scale *= cornerFactor
			if reason != "" {
				reason += "+corner_engagement"
			} else {
				reason = "corner_engagement"
			}
		} else if cornerFactor < 1.0 {
			scale = cornerFactor
			reason = "corner_engagement"
		}
	}

	if scale < 1.0 {
		return scale, reason
	}

	// Gently accelerate light lateral passes while staying under force, deflection, power, and chip-load ceilings.
	isDownward := st.EndPlate[2] < st.StartPlate[2]-1e-6
	if !isDownward &&
		st.CuttingForceN > 0 &&
		st.CuttingForceN < lightPassForceRatio*opt.MaxForceN &&
		st.EngagementAngleDeg > 0 &&
		st.EngagementAngleDeg < lightPassMaxEngagementDeg &&
		opt.MaxFeedScale > 1.0 {
		sUp := math.Pow((lightPassTargetHeadroom*opt.MaxForceN)/st.CuttingForceN, invKienzleExp)
		if st.DeflectionMM > 0 {
			sDefl := math.Pow((lightPassTargetHeadroom*opt.MaxDeflectionMM)/st.DeflectionMM, invKienzleExp)
			if sDefl < sUp {
				sUp = sDefl
			}
		}
		if st.SpindlePowerW > 0 {
			sPow := math.Pow((lightPassTargetHeadroom*opt.MaxPowerW)/st.SpindlePowerW, invKienzleExp)
			if sPow < sUp {
				sUp = sPow
			}
		}
		if st.ChipLoadMM > 0 && mat.MaxChipLoadMM > 0 {
			sChip := mat.MaxChipLoadMM / st.ChipLoadMM
			if sChip < sUp {
				sUp = sChip
			}
		}
		if st.MRRMM3PerSec > 0 && mat.MaxMRRMM3PerSec > 0 {
			sMRR := (lightPassTargetHeadroom * mat.MaxMRRMM3PerSec) / st.MRRMM3PerSec
			if sMRR < sUp {
				sUp = sMRR
			}
		}
		if sUp > opt.MaxFeedScale {
			sUp = opt.MaxFeedScale
		}
		if sUp > 1.02 {
			return sUp, "light_pass_acceleration"
		}
	}

	return 1.0, ""
}

type scannedLine struct {
	hasFeed      bool
	feedVal      float64
	feedStart    int
	feedEnd      int
	codeEnd      int
	motionCode   string // explicit G0/G1/G2/G3/G8x/G80 on this line, if any
	hasMotionCmd bool
	hasAxisWord  bool
	nonMotionG   bool
}

func scanGCodeLine(body string) scannedLine {
	var out scannedLine
	out.codeEnd = len(body)
	depth := 0
	for i := 0; i < len(body); {
		ch := body[i]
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
		if ch == ';' {
			out.codeEnd = i
			break
		}
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') {
			wordStart := i
			letter := ch
			if letter >= 'a' && letter <= 'z' {
				letter -= 'a' - 'A'
			}
			i++
			numStart := i
			if i < len(body) && (body[i] == '+' || body[i] == '-') {
				i++
			}
			digits := 0
			dots := 0
			for i < len(body) && ((body[i] >= '0' && body[i] <= '9') || body[i] == '.') {
				if body[i] == '.' {
					dots++
				} else {
					digits++
				}
				i++
			}
			if digits > 0 && dots <= 1 {
				val, err := strconv.ParseFloat(body[numStart:i], 64)
				if err == nil && finite(val) {
					switch letter {
					case 'F':
						out.hasFeed = true
						out.feedVal = val
						out.feedStart = wordStart
						out.feedEnd = i
					case 'G':
						codeTenths := int(math.Round(val * 10.0))
						switch {
						case codeTenths == 0:
							out.motionCode = "G0"
							out.hasMotionCmd = true
						case codeTenths == 10:
							out.motionCode = "G1"
							out.hasMotionCmd = true
						case codeTenths == 20:
							out.motionCode = "G2"
							out.hasMotionCmd = true
						case codeTenths == 30:
							out.motionCode = "G3"
							out.hasMotionCmd = true
						case codeTenths >= 810 && codeTenths <= 890:
							out.motionCode = "G8x"
							out.hasMotionCmd = true
						case codeTenths == 800:
							out.motionCode = "G80"
							out.hasMotionCmd = true
						case codeTenths == 40 || codeTenths == 100 || codeTenths == 920:
							out.nonMotionG = true
						}
					case 'X', 'Y', 'Z', 'A', 'B', 'C', 'I', 'J', 'K', 'R':
						out.hasAxisWord = true
					}
				}
			}
			continue
		}
		i++
	}
	return out
}

func formatFeedWord(feed float64) string {
	return "F" + strconv.FormatFloat(feed, 'f', -1, 64)
}

func applyFeedToLine(body string, sc scannedLine, feed float64) string {
	word := formatFeedWord(feed)
	if sc.hasFeed {
		return body[:sc.feedStart] + word + body[sc.feedEnd:]
	}
	insertPos := sc.codeEnd
	for insertPos > 0 && (body[insertPos-1] == ' ' || body[insertPos-1] == '\t') {
		insertPos--
	}
	if insertPos == 0 {
		return word + body
	}
	return body[:insertPos] + " " + word + body[insertPos:]
}

// rewriteGCodeFeeds rewrites F words on targeted cutting lines while restoring the original
// modal feed rate on subsequent unmodified feed-rate motion lines.
func rewriteGCodeFeeds(program string, targetFeeds map[int]float64) string {
	lines := strings.Split(program, "\n")
	modalMotion := ""
	origModalFeed := 0.0
	outModalFeed := 0.0

	for idx, rawLine := range lines {
		hasCR := strings.HasSuffix(rawLine, "\r")
		body := rawLine
		if hasCR {
			body = rawLine[:len(rawLine)-1]
		}

		sc := scanGCodeLine(body)
		if sc.hasMotionCmd {
			if sc.motionCode == "G80" {
				modalMotion = ""
			} else {
				modalMotion = sc.motionCode
			}
		}
		if sc.hasFeed {
			origModalFeed = sc.feedVal
		}

		lineNum := idx + 1
		if newFeed, ok := targetFeeds[lineNum]; ok {
			body = applyFeedToLine(body, sc, newFeed)
			outModalFeed = newFeed
		} else if sc.hasFeed {
			outModalFeed = sc.feedVal
		} else {
			isFeedMove := !sc.nonMotionG && sc.hasAxisWord && (modalMotion == "G1" || modalMotion == "G2" || modalMotion == "G3" || modalMotion == "G8x")
			if isFeedMove && origModalFeed > 0 && math.Abs(outModalFeed-origModalFeed) > 1e-6 {
				body = applyFeedToLine(body, sc, origModalFeed)
				outModalFeed = origModalFeed
			}
		}

		if hasCR {
			lines[idx] = body + "\r"
		} else {
			lines[idx] = body
		}
	}
	return strings.Join(lines, "\n")
}
