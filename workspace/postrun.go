package workspace

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// PostRunTelemetrySample is the telemetry observation shape consumed by AnalyzePostRun.
type PostRunTelemetrySample struct {
	At              time.Time `json:"at"`
	State           string    `json:"state"`
	LineNumber      int       `json:"line_number,omitempty"`
	ActiveTool      int       `json:"active_tool,omitempty"`
	SpindleRPM      float64   `json:"spindle_rpm"`
	TargetRPM       float64   `json:"target_rpm"`
	SpindleTempC    *float64  `json:"spindle_temp_c,omitempty"`
	SpindlePWM      *float64  `json:"spindle_pwm,omitempty"`
	BaselinePWM     *float64  `json:"baseline_pwm,omitempty"`
	DeltaPWM        *float64  `json:"delta_pwm,omitempty"`
	SpindleLoadPct  *float64  `json:"spindle_load_pct,omitempty"`
	FeedMMMin       float64   `json:"feed_mm_min"`
	FeedOverridePct float64   `json:"feed_override_pct"`
	WorkZ           *float64  `json:"work_z,omitempty"`
}

// PostRunAcousticSample is one acoustic chatter FFT observation attached to a flight recording.
type PostRunAcousticSample struct {
	At                  time.Time `json:"at"`
	LineNumber          int       `json:"line_number,omitempty"`
	RMSdB               float64   `json:"rms_db"`
	ChatterIndex        float64   `json:"chatter_index"`
	PeakChatterHz       float64   `json:"peak_chatter_hz,omitempty"`
	ChatterActive       bool      `json:"chatter_active,omitempty"`
	ToothFreqHz         float64   `json:"tooth_freq_hz,omitempty"`
	NudgeCount          int       `json:"nudge_count,omitempty"`
	ClipPct             float64   `json:"clip_pct,omitempty"`
	MicClipping         bool      `json:"mic_clipping,omitempty"`
	AcousticRPM         float64   `json:"acoustic_rpm,omitempty"`
	AcousticRPMDroopPct float64   `json:"acoustic_rpm_droop_pct,omitempty"`
	AcousticOverload    bool      `json:"acoustic_overload,omitempty"`
}

// PostRunAlert is a watchdog alert associated with a flight recording.
type PostRunAlert struct {
	At          time.Time `json:"at"`
	Code        string    `json:"code"`
	Severity    string    `json:"severity"`
	Message     string    `json:"message"`
	ActionTaken string    `json:"action_taken,omitempty"`
	LineNumber  int       `json:"line_number,omitempty"`
}

// PostRunInput bundles a flight recording's measured streams with the exact
// program, setup, tools, and existing calibrations needed to correlate reality
// against CutSim predictions.
type PostRunInput struct {
	JobID                string                   `json:"job_id"`
	JobName              string                   `json:"job_name"`
	Material             string                   `json:"material"`
	MaxSpindlePWM        float64                  `json:"max_spindle_pwm,omitempty"`
	Setup                Setup                    `json:"setup"`
	Program              []byte                   `json:"-"`
	Tools                map[int]CutTool          `json:"tools"`
	ToolNames            map[int]string           `json:"tool_names,omitempty"`
	StartedAt            time.Time                `json:"started_at"`
	EndedAt              time.Time                `json:"ended_at"`
	Telemetry            []PostRunTelemetrySample `json:"telemetry"`
	Acoustics            []PostRunAcousticSample  `json:"acoustics,omitempty"`
	Alerts               []PostRunAlert           `json:"alerts,omitempty"`
	ExistingCalibrations []CuttingCalibration     `json:"existing_calibrations,omitempty"`
}

// PostRunSummary captures top-level empirical run metrics.
type PostRunSummary struct {
	RuntimeSeconds     float64 `json:"runtime_seconds"`
	TelemetrySamples   int     `json:"telemetry_samples"`
	AcousticSamples    int     `json:"acoustic_samples"`
	MatchedCutSamples  int     `json:"matched_cut_samples"`
	PeakLoadPct        float64 `json:"peak_load_pct"`
	P95LoadPct         float64 `json:"p95_load_pct"`
	MedianLoadPct      float64 `json:"median_load_pct"`
	PeakDeltaPWM       float64 `json:"peak_delta_pwm"`
	BaselinePWM        float64 `json:"baseline_pwm"`
	MaxRPMDroopPct     float64 `json:"max_rpm_droop_pct"`
	StartTempC         float64 `json:"start_temp_c,omitempty"`
	PeakTempC          float64 `json:"peak_temp_c,omitempty"`
	TempRiseC          float64 `json:"temp_rise_c,omitempty"`
	PeakChatterIndex   float64 `json:"peak_chatter_index,omitempty"`
	DominantChatterHz  float64 `json:"dominant_chatter_hz,omitempty"`
	WatchdogAlertCount int     `json:"watchdog_alert_count"`
	AutoNudgeCount     int     `json:"auto_nudge_count"`
}

// OpPostRunScorecard summarizes predicted vs. measured cutting performance for
// one G-code operation segment.
type OpPostRunScorecard struct {
	Name                       string  `json:"name"`
	Tool                       int     `json:"tool"`
	ToolSignature              string  `json:"tool_signature"`
	ToolLabel                  string  `json:"tool_label,omitempty"`
	StickoutMM                 float64 `json:"stickout_mm,omitempty"`
	StartLine                  int      `json:"start_line"`
	EndLine                    int      `json:"end_line"`
	MatchedSamples             int      `json:"matched_samples"`
	CutSimMatchedSamples       int      `json:"cutsim_matched_samples,omitempty"`
	CuttingMoveCount           int      `json:"cutting_move_count,omitempty"`
	RemovedVolumeMM3           float64  `json:"removed_volume_mm3,omitempty"`
	PredictedPeakPowerW        float64  `json:"predicted_peak_power_w"`
	PredictedP95PowerW         float64  `json:"predicted_p95_power_w"`
	PredictedPeakForceN        float64  `json:"predicted_peak_force_n"`
	PredictedPeakDeflectionMM  float64  `json:"predicted_peak_deflection_mm"`
	PredictedPeakMRR           float64  `json:"predicted_peak_mrr_mm3_per_sec"`
	PredictedPeakEngagementDeg float64  `json:"predicted_peak_engagement_deg"`
	MeasuredPeakLoadPct        float64  `json:"measured_peak_load_pct"`
	MeasuredP95LoadPct         float64  `json:"measured_p95_load_pct"`
	MeasuredMedianLoadPct      float64  `json:"measured_median_load_pct"`
	MeasuredPeakDeltaPWM       float64  `json:"measured_peak_delta_pwm"`
	MeasuredMaxRPMDroopPct     float64  `json:"measured_max_rpm_droop_pct"`
	MeasuredPeakChatterIndex   float64  `json:"measured_peak_chatter_index"`
	DominantChatterHz          float64  `json:"dominant_chatter_hz,omitempty"`
	EmpiricalLoadPctPerWatt    float64  `json:"empirical_load_pct_per_watt,omitempty"`
	ImpliedKc11Scale           float64  `json:"implied_kc11_scale,omitempty"`
	Bottleneck                 string   `json:"bottleneck"`
	Recommendation             string   `json:"recommendation"`
	Warnings                   []string `json:"warnings,omitempty"`
}

// PostRunHotspot pinpoints a specific NC line with high load, RPM droop, or chatter.
type PostRunHotspot struct {
	Line                   int     `json:"line"`
	Operation              string  `json:"operation"`
	Tool                   int     `json:"tool"`
	GCode                  string  `json:"gcode"`
	Reason                 string  `json:"reason"` // "high_load", "rpm_droop", "chatter"
	PredictedPowerW        float64 `json:"predicted_power_w"`
	PredictedForceN        float64 `json:"predicted_force_n"`
	PredictedEngagementDeg float64 `json:"predicted_engagement_deg"`
	PredictedDepthMM       float64 `json:"predicted_depth_mm"`
	MeasuredLoadPct        float64 `json:"measured_load_pct"`
	MeasuredRPM            float64 `json:"measured_rpm"`
	MeasuredTargetRPM      float64 `json:"measured_target_rpm"`
	MeasuredChatterIndex   float64 `json:"measured_chatter_index,omitempty"`
	MeasuredChatterHz      float64 `json:"measured_chatter_hz,omitempty"`
}

// CalibrationProposal recommends a conservatively damped update to a physical
// tool calibration profile based on empirical observations from this run.
type CalibrationProposal struct {
	Material                string             `json:"material"`
	ToolSignature           string             `json:"tool_signature"`
	ToolFamily              string             `json:"tool_family"`
	ToolLabel               string             `json:"tool_label,omitempty"`
	ReferenceStickoutMM     float64            `json:"reference_stickout_mm,omitempty"`
	ObservedSamples         int                `json:"observed_samples"`
	Confidence              string             `json:"confidence"`
	Bottleneck              string             `json:"bottleneck"`
	PreviousKc11Scale       float64            `json:"previous_kc11_scale"`
	Proposed                CuttingCalibration `json:"proposed"`
	SuggestedRPMs           []int              `json:"suggested_rpms,omitempty"`
	EstimatedFeedMultiplier float64            `json:"estimated_feed_multiplier,omitempty"`
	Rationale               string             `json:"rationale"`
}

// PostRunReport is the full structured output consumed by the agent skill and UI.
type PostRunReport struct {
	JobID                string                `json:"job_id"`
	JobName              string                `json:"job_name"`
	Material             string                `json:"material"`
	AnalyzedAt           time.Time             `json:"analyzed_at"`
	SimulationAvailable  bool                  `json:"simulation_available"`
	SimulationError      string                `json:"simulation_error,omitempty"`
	StockOriginMismatch  bool                  `json:"stock_origin_mismatch,omitempty"`
	OutOfStockMovePct    float64               `json:"out_of_stock_move_pct,omitempty"`
	Warnings             []string              `json:"warnings,omitempty"`
	Summary              PostRunSummary        `json:"summary"`
	Operations           []OpPostRunScorecard  `json:"operations"`
	Hotspots             []PostRunHotspot      `json:"hotspots"`
	ProposedCalibrations []CalibrationProposal `json:"proposed_calibrations"`
}

// OperationRange identifies one G-code operation's name, tool, and 1-based line range.
type OperationRange struct {
	Name      string `json:"name"`
	Tool      int    `json:"tool"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

// ParseGCodeOperations splits a G-code program into logical operations using
// CamCraft/Fusion operation header comments and tool calls (M6 T# or T#).
func ParseGCodeOperations(program []byte) []OperationRange {
	if len(program) == 0 {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(string(program), "\r\n", "\n"), "\n")
	raw := parseGCodeOperations(lines)
	out := make([]OperationRange, len(raw))
	for i, op := range raw {
		out[i] = OperationRange{
			Name:      op.Name,
			Tool:      op.Tool,
			StartLine: op.StartLine,
			EndLine:   op.EndLine,
		}
	}
	return out
}

type parsedOperation struct {
	Name      string
	Tool      int
	StartLine int
	EndLine   int
}

var (
	opCommentRe         = regexp.MustCompile(`^\s*\(\s*([^()]{2,120})\s*\)\s*$`)
	toolCommentRe       = regexp.MustCompile(`(?i)^T\d+\b`)
	m6ToolRe            = regexp.MustCompile(`(?i)\bT(\d+)\b`)
	motionWordRe        = regexp.MustCompile(`(?i)(?:^|\s)G0?[0-3](?:\s|$)`)
	cuttingMotionWordRe = regexp.MustCompile(`(?i)(?:^|\s)G0?[1-3](?:\s|$)`)
)

func extractOperationCommentLabel(raw string) (label string, explicit bool, ok bool) {
	label = strings.TrimSpace(raw)
	if label == "" || toolCommentRe.MatchString(label) {
		return "", false, false
	}
	low := strings.ToLower(label)
	// Canonical CamCraft / CNCdeck header: "(OPERATION: Op1_Chamfer_Outer - 2D CHAMFER - G54)"
	if strings.HasPrefix(low, "operation:") {
		rest := strings.TrimSpace(label[len("operation:"):])
		if dash := strings.Index(rest, " - "); dash > 0 {
			rest = strings.TrimSpace(rest[:dash])
		}
		if rest != "" {
			return rest, true, true
		}
	}
	if strings.HasPrefix(low, "op") || strings.Contains(low, "rough") || strings.Contains(low, "finish") ||
		strings.Contains(low, "face") || strings.Contains(low, "pocket") || strings.Contains(low, "contour") ||
		strings.Contains(low, "drill") || strings.Contains(low, "chamfer") || strings.Contains(low, "bore") ||
		strings.Contains(low, "slot") || strings.Contains(low, "engrav") || strings.Contains(low, "thread") ||
		strings.Contains(low, "vcarve") || strings.Contains(low, "v-carve") || strings.Contains(low, "hemi") ||
		strings.Contains(low, "skim") {
		return label, false, true
	}
	return "", false, false
}

func parseGCodeOperations(lines []string) []parsedOperation {
	if len(lines) == 0 {
		return nil
	}
	var ops []parsedOperation
	curTool := 0
	curOpName := ""
	curStart := 1

	flush := func(endLine int) {
		if endLine < curStart {
			return
		}
		name := curOpName
		if name == "" {
			if curTool > 0 {
				name = fmt.Sprintf("Tool T%d", curTool)
			} else {
				name = "Program"
			}
		}
		ops = append(ops, parsedOperation{
			Name:      name,
			Tool:      curTool,
			StartLine: curStart,
			EndLine:   endLine,
		})
	}

	seenCode := false
	hasMotionInCurrent := false
	hasCuttingMotionInCurrent := false
	for i, raw := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		upper := strings.ToUpper(trimmed)
		if m := opCommentRe.FindStringSubmatch(trimmed); len(m) == 2 {
			if label, explicit, ok := extractOperationCommentLabel(m[1]); ok {
				// Ignore top-of-file program title/header comments before any
				// G-code/M-code setup line unless explicitly prefixed "(OPERATION: ...)".
				if !seenCode && !explicit {
					continue
				}
				// Do not split a bogus seg[0] on rapid-only preamble moves (e.g. G0 Z15)
				// before the first cutting motion begins.
				shouldFlush := hasCuttingMotionInCurrent || (hasMotionInCurrent && len(ops) > 0)
				if shouldFlush {
					flush(lineNum - 1)
					curStart = lineNum
					hasMotionInCurrent = false
					hasCuttingMotionInCurrent = false
				}
				curOpName = label
				continue
			}
		}
		codePart := upper
		if semi := strings.IndexByte(codePart, ';'); semi >= 0 {
			codePart = codePart[:semi]
		}
		for {
			l := strings.IndexByte(codePart, '(')
			if l < 0 {
				break
			}
			r := strings.IndexByte(codePart[l:], ')')
			if r < 0 {
				codePart = codePart[:l]
				break
			}
			codePart = codePart[:l] + " " + codePart[l+r+1:]
		}
		codePart = strings.TrimSpace(codePart)
		if codePart != "" {
			seenCode = true
		}
		if codePart != "" && !strings.HasPrefix(codePart, "M117") {
			if m := m6ToolRe.FindStringSubmatch(codePart); len(m) == 2 {
				var t int
				if _, err := fmt.Sscanf(m[1], "%d", &t); err == nil && t > 0 {
					if hasCuttingMotionInCurrent && t != curTool {
						flush(lineNum - 1)
						curStart = lineNum
						hasMotionInCurrent = false
						hasCuttingMotionInCurrent = false
						if curOpName != "" && !strings.Contains(strings.ToLower(curOpName), fmt.Sprintf("t%d", t)) {
							curOpName = ""
						}
					}
					curTool = t
				}
			}
		}
		if motionWordRe.MatchString(codePart) {
			hasMotionInCurrent = true
		}
		if cuttingMotionWordRe.MatchString(codePart) {
			hasCuttingMotionInCurrent = true
		}
	}
	flush(len(lines))
	return ops
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	idx := p * float64(len(sorted)-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	frac := idx - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func effectiveMaxSpindlePWM(maxPWM float64) float64 {
	if finite(maxPWM) && maxPWM >= 0.5 && maxPWM <= 1.0 {
		return maxPWM
	}
	return 0.90
}

func sampleLoadValue(s PostRunTelemetrySample, maxPWM float64) (float64, bool) {
	if s.SpindlePWM != nil && finite(*s.SpindlePWM) && s.BaselinePWM != nil && finite(*s.BaselinePWM) {
		delta := math.Max(0, *s.SpindlePWM-*s.BaselinePWM)
		headroom := math.Max(0.05, maxPWM-*s.BaselinePWM)
		return math.Max(0, math.Min(100, (delta/headroom)*100.0)), true
	}
	if s.SpindleLoadPct != nil && finite(*s.SpindleLoadPct) {
		return math.Max(0, math.Min(100, *s.SpindleLoadPct)), true
	}
	if s.DeltaPWM != nil && finite(*s.DeltaPWM) && s.BaselinePWM != nil && finite(*s.BaselinePWM) {
		headroom := math.Max(0.05, maxPWM-*s.BaselinePWM)
		return math.Max(0, math.Min(100, (*s.DeltaPWM/headroom)*100.0)), true
	}
	return 0, false
}

// suggestChatterAvoidanceRPMs returns candidate spindle RPMs (between 7,000 and
// 13,000 RPM, matching Carvera Air's firmware spindle ceiling) whose 1x..6x
// tooth-passing harmonics stay well clear of chatterHz.
func suggestChatterAvoidanceRPMs(chatterHz float64, flutes int, currentRPM float64) []int {
	if chatterHz < 300 || flutes <= 0 {
		return nil
	}
	type cand struct {
		rpm  int
		dist float64
		diff float64
	}
	var list []cand
	for rpm := 7000; rpm <= 13000; rpm += 500 {
		if currentRPM > 0 && math.Abs(float64(rpm)-currentRPM) < 400 {
			continue
		}
		ft := (float64(rpm) / 60.0) * float64(flutes)
		minDist := math.Inf(1)
		for k := 1; k <= 6; k++ {
			d := math.Abs(chatterHz - ft*float64(k))
			if d < minDist {
				minDist = d
			}
		}
		if minDist >= 75 {
			list = append(list, cand{rpm: rpm, dist: minDist, diff: math.Abs(float64(rpm) - currentRPM)})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		// Prefer strong harmonic clearance, breaking ties by staying close to current RPM.
		if math.Abs(list[i].dist-list[j].dist) > 25 {
			return list[i].dist > list[j].dist
		}
		return list[i].diff < list[j].diff
	})
	out := make([]int, 0, 3)
	for i := 0; i < len(list) && len(out) < 3; i++ {
		out = append(out, list[i].rpm)
	}
	return out
}

// AnalyzePostRun correlates recorded spindle telemetry and acoustic chatter FFT
// samples against CutSim dexel predictions by NC line number and timestamp,
// producing per-operation scorecards, hotspot lines, and conservatively damped
// tool-fingerprint calibration proposals.
func AnalyzePostRun(input PostRunInput) (PostRunReport, error) {
	matLimits, err := resolveMaterial(input.Material)
	if err != nil {
		matLimits = carveraAirMaterialLimits["aluminum_6061"]
	}
	report := PostRunReport{
		JobID:                input.JobID,
		JobName:              input.JobName,
		Material:             matLimits.Name,
		AnalyzedAt:           time.Now().UTC(),
		Operations:           []OpPostRunScorecard{},
		Hotspots:             []PostRunHotspot{},
		ProposedCalibrations: []CalibrationProposal{},
	}

	// Build summary from raw telemetry & acoustics first.
	var runtimeSec float64
	if !input.StartedAt.IsZero() && !input.EndedAt.IsZero() && input.EndedAt.After(input.StartedAt) {
		runtimeSec = input.EndedAt.Sub(input.StartedAt).Seconds()
	} else if len(input.Telemetry) >= 2 {
		runtimeSec = input.Telemetry[len(input.Telemetry)-1].At.Sub(input.Telemetry[0].At).Seconds()
	}
	report.Summary.RuntimeSeconds = math.Round(runtimeSec*10) / 10
	report.Summary.TelemetrySamples = len(input.Telemetry)
	report.Summary.AcousticSamples = len(input.Acoustics)
	report.Summary.WatchdogAlertCount = len(input.Alerts)

	maxPWM := effectiveMaxSpindlePWM(input.MaxSpindlePWM)
	hasLineNumbers := false
	for _, s := range input.Telemetry {
		if s.LineNumber > 0 {
			hasLineNumbers = true
			break
		}
	}

	settledMask := make([]bool, len(input.Telemetry))
	var allLoads []float64
	var startTempSet bool
	var startTemp, peakTemp float64
	var peakDeltaPWM, minBaselinePWM float64
	var hasBaseline bool
	var maxDroop float64
	var reachedSpeed bool
	var prevTargetRPM float64
	var prevState string
	var prevTool int
	var spinupStartedAt time.Time
	var withinBandSince time.Time
	for i, s := range input.Telemetry {
		spindleDriven := s.SpindlePWM == nil || !finite(*s.SpindlePWM) || *s.SpindlePWM > 0.02
		curPWM := 0.0
		if s.SpindlePWM != nil && finite(*s.SpindlePWM) && *s.SpindlePWM > 0 {
			curPWM = *s.SpindlePWM
		}
		toolChanged := s.ActiveTool > 0 && prevTool > 0 && s.ActiveTool != prevTool
		if s.ActiveTool > 0 {
			prevTool = s.ActiveTool
		}
		if s.State != "Run" || s.SpindleRPM < 500 || !spindleDriven {
			reachedSpeed = false
			spinupStartedAt = time.Time{}
			withinBandSince = time.Time{}
		} else {
			withinBand := s.TargetRPM <= 0 || math.Abs(s.SpindleRPM-s.TargetRPM)/s.TargetRPM <= 0.03
			if (prevTargetRPM > 0 && s.TargetRPM > prevTargetRPM+100) || toolChanged {
				reachedSpeed = false
				spinupStartedAt = s.At
				withinBandSince = time.Time{}
			}
			if !reachedSpeed && spinupStartedAt.IsZero() {
				if !withinBand || (prevState != "" && prevState != "Run" && curPWM >= maxPWM-0.02) {
					spinupStartedAt = s.At
				}
			}
			if withinBand {
				if withinBandSince.IsZero() && !s.At.IsZero() {
					withinBandSince = s.At
				}
			} else {
				withinBandSince = time.Time{}
			}
			settled := spinupStartedAt.IsZero() || s.At.IsZero() ||
				s.At.Sub(spinupStartedAt) >= 9*time.Second ||
				(!withinBandSince.IsZero() && s.At.Sub(withinBandSince) >= 2500*time.Millisecond)
			if withinBand && settled {
				reachedSpeed = true
				spinupStartedAt = time.Time{}
			}
		}
		notOvershoot := s.TargetRPM <= 0 || s.SpindleRPM <= s.TargetRPM*1.03
		settledMask[i] = reachedSpeed && notOvershoot
		if s.TargetRPM > 0 {
			prevTargetRPM = s.TargetRPM
		}
		prevState = s.State
		if settledMask[i] && (s.LineNumber > 0 || !hasLineNumbers) {
			if load, ok := sampleLoadValue(s, maxPWM); ok && s.State == "Run" && s.SpindleRPM >= 500 {
				allLoads = append(allLoads, load)
				if load > report.Summary.PeakLoadPct {
					report.Summary.PeakLoadPct = load
				}
			}
			if s.DeltaPWM != nil && finite(*s.DeltaPWM) && *s.DeltaPWM > peakDeltaPWM {
				peakDeltaPWM = *s.DeltaPWM
			}
		}
		if s.BaselinePWM != nil && finite(*s.BaselinePWM) && *s.BaselinePWM > 0 && (!hasBaseline || *s.BaselinePWM < minBaselinePWM) {
			minBaselinePWM = *s.BaselinePWM
			hasBaseline = true
		}
		if s.SpindleTempC != nil && finite(*s.SpindleTempC) {
			if !startTempSet {
				startTemp = *s.SpindleTempC
				startTempSet = true
			}
			if *s.SpindleTempC > peakTemp {
				peakTemp = *s.SpindleTempC
			}
		}
		if settledMask[i] && s.State == "Run" && spindleDriven && s.TargetRPM >= 3000 && s.SpindleRPM >= 500 && s.SpindleRPM < s.TargetRPM {
			droop := (s.TargetRPM - s.SpindleRPM) / s.TargetRPM * 100.0
			if droop > maxDroop {
				maxDroop = droop
			}
		}
	}
	sort.Float64s(allLoads)
	report.Summary.P95LoadPct = math.Round(percentile(allLoads, 0.95)*10) / 10
	report.Summary.MedianLoadPct = math.Round(percentile(allLoads, 0.50)*10) / 10
	report.Summary.PeakLoadPct = math.Round(report.Summary.PeakLoadPct*10) / 10
	report.Summary.PeakDeltaPWM = math.Round(peakDeltaPWM*1000) / 1000
	if hasBaseline {
		report.Summary.BaselinePWM = math.Round(minBaselinePWM*1000) / 1000
	}
	report.Summary.MaxRPMDroopPct = math.Round(maxDroop*10) / 10
	if startTempSet {
		report.Summary.StartTempC = math.Round(startTemp*10) / 10
		report.Summary.PeakTempC = math.Round(peakTemp*10) / 10
		report.Summary.TempRiseC = math.Round(math.Max(0, peakTemp-startTemp)*10) / 10
	}

	// Filter historical acoustic samples: ignore Idle/Tool/spindle-off spikes
	// whose nearest telemetry sample is not Run with RPM >= 500, and strip
	// tooth-pass/spindle harmonics saved by older pre-fix recordings.
	validAcoustics := make([]PostRunAcousticSample, 0, len(input.Acoustics))
	var maxNudge int
	for _, a := range input.Acoustics {
		if a.NudgeCount > maxNudge {
			maxNudge = a.NudgeCount
		}
		sampleRPM := 0.0
		if len(input.Telemetry) > 0 && !a.At.IsZero() {
			bestIdx := -1
			var bestDist time.Duration
			for ti, t := range input.Telemetry {
				if t.At.IsZero() {
					continue
				}
				d := t.At.Sub(a.At)
				if d < 0 {
					d = -d
				}
				if bestIdx < 0 || d < bestDist {
					bestDist = d
					bestIdx = ti
				}
			}
			if bestIdx >= 0 {
				nt := input.Telemetry[bestIdx]
				if nt.State != "Run" || nt.SpindleRPM < 500 {
					continue
				}
				sampleRPM = nt.SpindleRPM
			}
		}
		if a.PeakChatterHz > 0 && isToothOrSpindleHarmonic(a.PeakChatterHz, a.ToothFreqHz, sampleRPM) {
			a.ChatterIndex = 0
			a.PeakChatterHz = 0
			a.ChatterActive = false
		}
		validAcoustics = append(validAcoustics, a)
	}

	var peakChatter, dominantHz float64
	for _, a := range validAcoustics {
		if a.ChatterIndex > peakChatter {
			peakChatter = a.ChatterIndex
			if a.PeakChatterHz > 0 {
				dominantHz = a.PeakChatterHz
			}
		}
	}
	report.Summary.PeakChatterIndex = math.Round(peakChatter*10) / 10
	report.Summary.DominantChatterHz = math.Round(dominantHz*10) / 10
	report.Summary.AutoNudgeCount = maxNudge

	// Re-simulate the exact program with baseline uncalibrated physics (Kc11Scale = 1.0)
	// so predicted vs. measured comparison always measures true ratio against nominal Kienzle.
	var lines []string
	lineMoveMap := map[int]MoveCutStat{}
	lineCuttingMoves := map[int]int{}
	lineRemovedVol := map[int]float64{}
	if len(input.Program) > 0 {
		lines = strings.Split(strings.ReplaceAll(string(input.Program), "\r\n", "\n"), "\n")
		simOpts := CutSimOptions{
			Material:     matLimits.Name,
			Tools:        input.Tools,
			MaxSnapshots: 0,
			AllMoveStats: true,
		}
		if sim, simErr := SimulateCut(input.Setup, input.Program, simOpts); simErr != nil {
			report.SimulationError = simErr.Error()
		} else {
			report.SimulationAvailable = true
			halfX := input.Setup.Stock.Size[0] * 0.5
			halfY := input.Setup.Stock.Size[1] * 0.5
			totalCuttingMoves := 0
			outOfStockMoves := 0
			for _, st := range sim.MoveStats {
				if st.Line > 0 {
					if st.Motion != "G0" && st.PathLengthMM > 1e-6 {
						lineCuttingMoves[st.Line]++
					}
					lineRemovedVol[st.Line] += st.RemovedVolumeMM3
					prev, ok := lineMoveMap[st.Line]
					if !ok || st.SpindlePowerW > prev.SpindlePowerW || st.CuttingForceN > prev.CuttingForceN {
						lineMoveMap[st.Line] = st
					}
				}
				if st.Motion == "G0" || st.PathLengthMM <= 1e-6 {
					continue
				}
				totalCuttingMoves++
				margin := 2.0
				if ct, ok := input.Tools[st.Tool]; ok && ct.DiameterMM > 0 {
					if r := ct.DiameterMM*0.5 + 1.0; r > margin {
						margin = r
					}
				}
				a := input.Setup.Stock.Pose.Inverse(st.StartPlate)
				b := input.Setup.Stock.Pose.Inverse(st.EndPlate)
				midX := 0.5 * (a[0] + b[0])
				midY := 0.5 * (a[1] + b[1])
				inX := math.Abs(a[0]) <= halfX+margin || math.Abs(b[0]) <= halfX+margin || math.Abs(midX) <= halfX+margin
				inY := math.Abs(a[1]) <= halfY+margin || math.Abs(b[1]) <= halfY+margin || math.Abs(midY) <= halfY+margin
				if !inX || !inY {
					outOfStockMoves++
				}
			}
			if totalCuttingMoves > 0 {
				outPct := (float64(outOfStockMoves) / float64(totalCuttingMoves)) * 100.0
				report.OutOfStockMovePct = math.Round(outPct*10) / 10
				if outPct > 25.0 {
					report.StockOriginMismatch = true
					report.Warnings = append(report.Warnings, fmt.Sprintf(
						"stock_origin_mismatch: %.1f%% of cutting moves (%d/%d) fall outside the workspace stock XY box — skipping Kc11 calibration proposals while still reporting empirical load metrics.",
						report.OutOfStockMovePct, outOfStockMoves, totalCuttingMoves,
					))
				}
			}
		}
	}

	ops := parseGCodeOperations(lines)
	if len(ops) == 0 {
		ops = []parsedOperation{{Name: "Program", Tool: 0, StartLine: 1, EndLine: maxInt(len(lines), 1)}}
	}

	// Helper to find the nearest valid acoustic sample within +-1.5 seconds of a timestamp.
	nearestAcoustic := func(at time.Time, line int) (PostRunAcousticSample, bool) {
		if len(validAcoustics) == 0 {
			return PostRunAcousticSample{}, false
		}
		var best PostRunAcousticSample
		bestDist := 1500 * time.Millisecond
		bestLineMatch := false
		found := false
		for _, a := range validAcoustics {
			if !at.IsZero() && !a.At.IsZero() {
				d := at.Sub(a.At)
				if d < 0 {
					d = -d
				}
				if d > 1500*time.Millisecond {
					continue
				}
				if line > 0 && a.LineNumber == line {
					if !found || !bestLineMatch || a.ChatterIndex > best.ChatterIndex {
						best = a
						found = true
						bestLineMatch = true
						bestDist = d
					}
					continue
				}
				if !bestLineMatch && d <= bestDist {
					bestDist = d
					best = a
					found = true
				}
			} else if line > 0 && a.LineNumber == line {
				if !found || a.ChatterIndex > best.ChatterIndex {
					best = a
					found = true
					bestLineMatch = true
				}
			}
		}
		return best, found
	}

	// Per-tool aggregator across all operations for physical fingerprint calibration proposals.
	type toolAgg struct {
		tool           CutTool
		sig            string
		fam            string
		label          string
		ratios         []float64 // load_pct / predicted_power_w
		predPowers     []float64
		loads          []float64
		forces         []float64
		deflections    []float64
		chatterIndexes []float64
		chatterHzs     []float64
		chatterForces  []float64
		chatterDefls   []float64
		maxDroop       float64
		avgRPM         float64
		rpmCount       int
	}
	toolAggs := map[string]*toolAgg{}
	getTool := func(num int) CutTool {
		if t, ok := input.Tools[num]; ok {
			return t
		}
		return CutTool{Number: num, Kind: "endmill", DiameterMM: 3.175, Flutes: 2, StickoutMM: defaultToolStickoutMM, ToolMaterial: "carbide"}
	}
	getToolLabel := func(num int, t CutTool) string {
		if name := strings.TrimSpace(input.ToolNames[num]); name != "" {
			return name
		}
		return fmt.Sprintf("T%d %.2fmm %dF %s", num, t.DiameterMM, maxInt(t.Flutes, 1), normalizeToolKindForSignature(t.Kind))
	}

	hotspotByLine := map[int]PostRunHotspot{}
	matchedTotal := 0

	for _, op := range ops {
		if op.Tool <= 0 {
			// Fall back to CutSim move tool or telemetry ActiveTool in this line range.
			for line := op.StartLine; line <= op.EndLine; line++ {
				if st, ok := lineMoveMap[line]; ok && st.Tool > 0 {
					op.Tool = st.Tool
					break
				}
			}
			if op.Tool <= 0 {
				for _, s := range input.Telemetry {
					if s.LineNumber >= op.StartLine && s.LineNumber <= op.EndLine && s.ActiveTool > 0 {
						op.Tool = s.ActiveTool
						break
					}
				}
			}
		}
		t := getTool(op.Tool)
		sig := ToolSignature(t)
		fam := ToolFamilySignature(t)
		label := getToolLabel(op.Tool, t)

		sc := OpPostRunScorecard{
			Name:          op.Name,
			Tool:          op.Tool,
			ToolSignature: sig,
			ToolLabel:     label,
			StickoutMM:    t.StickoutMM,
			StartLine:     op.StartLine,
			EndLine:       op.EndLine,
		}

		// Collect simulated predictions across this operation's NC line range.
		var predPowers []float64
		var opRemovedVol float64
		for line := op.StartLine; line <= op.EndLine; line++ {
			sc.CuttingMoveCount += lineCuttingMoves[line]
			opRemovedVol += lineRemovedVol[line]
			st, ok := lineMoveMap[line]
			if !ok || st.RemovedVolumeMM3 <= 0 {
				continue
			}
			predPowers = append(predPowers, st.SpindlePowerW)
			if st.SpindlePowerW > sc.PredictedPeakPowerW {
				sc.PredictedPeakPowerW = st.SpindlePowerW
			}
			if st.CuttingForceN > sc.PredictedPeakForceN {
				sc.PredictedPeakForceN = st.CuttingForceN
			}
			if st.DeflectionMM > sc.PredictedPeakDeflectionMM {
				sc.PredictedPeakDeflectionMM = st.DeflectionMM
			}
			if st.MRRMM3PerSec > sc.PredictedPeakMRR {
				sc.PredictedPeakMRR = st.MRRMM3PerSec
			}
			if st.EngagementAngleDeg > sc.PredictedPeakEngagementDeg {
				sc.PredictedPeakEngagementDeg = st.EngagementAngleDeg
			}
		}
		sc.RemovedVolumeMM3 = math.Round(opRemovedVol*100) / 100
		sort.Float64s(predPowers)
		sc.PredictedP95PowerW = math.Round(percentile(predPowers, 0.95)*10) / 10
		sc.PredictedPeakPowerW = math.Round(sc.PredictedPeakPowerW*10) / 10
		sc.PredictedPeakForceN = math.Round(sc.PredictedPeakForceN*10) / 10
		sc.PredictedPeakDeflectionMM = math.Round(sc.PredictedPeakDeflectionMM*10000) / 10000
		sc.PredictedPeakMRR = math.Round(sc.PredictedPeakMRR*10) / 10
		sc.PredictedPeakEngagementDeg = math.Round(sc.PredictedPeakEngagementDeg*10) / 10

		if report.SimulationAvailable && !report.StockOriginMismatch {
			if sc.CuttingMoveCount == 0 {
				msg := fmt.Sprintf("empty_operation: CutSim found 0 cutting moves in %q — verify CAM toolpath export did not drop this feature.", op.Name)
				sc.Warnings = append(sc.Warnings, msg)
				report.Warnings = append(report.Warnings, msg)
			} else if sc.RemovedVolumeMM3 <= 0 {
				msg := fmt.Sprintf("zero_material_removed: CutSim found 0.0 mm³ removed volume across %d cutting moves in %q — verify stock/Z alignment or prior roughing.", sc.CuttingMoveCount, op.Name)
				sc.Warnings = append(sc.Warnings, msg)
				report.Warnings = append(report.Warnings, msg)
			}
		}

		// Collect measured telemetry + acoustic samples falling in this operation's line range.
		// Never discard real cutting telemetry when CutSim removes 0 mm³; track
		// CutSimMatchedSamples separately for predicted-vs-measured Kc11 ratios.
		var opLoads, opRatios []float64
		agg := toolAggs[sig]
		if agg == nil && op.Tool > 0 {
			agg = &toolAgg{tool: t, sig: sig, fam: fam, label: label}
			toolAggs[sig] = agg
		}

		for idx, s := range input.Telemetry {
			if s.State != "Run" || s.LineNumber < op.StartLine || s.LineNumber > op.EndLine {
				continue
			}
			if s.SpindleRPM < 500 || s.FeedMMMin <= 0 || !settledMask[idx] {
				continue
			}
			st, hasSim := lineMoveMap[s.LineNumber]
			hasCutSimRemoval := report.SimulationAvailable && hasSim && st.RemovedVolumeMM3 > 0

			sc.MatchedSamples++
			matchedTotal++
			if hasCutSimRemoval {
				sc.CutSimMatchedSamples++
			}

			load, hasLoad := sampleLoadValue(s, maxPWM)
			if hasLoad {
				opLoads = append(opLoads, load)
				if load > sc.MeasuredPeakLoadPct {
					sc.MeasuredPeakLoadPct = load
				}
			}
			if s.DeltaPWM != nil && finite(*s.DeltaPWM) && *s.DeltaPWM > sc.MeasuredPeakDeltaPWM {
				sc.MeasuredPeakDeltaPWM = *s.DeltaPWM
			}
			droop := 0.0
			if s.TargetRPM >= 3000 && s.SpindleRPM < s.TargetRPM {
				droop = (s.TargetRPM - s.SpindleRPM) / s.TargetRPM * 100.0
				if droop > sc.MeasuredMaxRPMDroopPct {
					sc.MeasuredMaxRPMDroopPct = droop
				}
			}
			ac, hasAc := nearestAcoustic(s.At, s.LineNumber)
			if hasAc && ac.ChatterIndex > sc.MeasuredPeakChatterIndex {
				sc.MeasuredPeakChatterIndex = ac.ChatterIndex
				if ac.PeakChatterHz > 0 {
					sc.DominantChatterHz = ac.PeakChatterHz
				}
			}

			// Empirical ratio: real PWM load % per predicted CutSim Watt (for meaningful cuts >= 15 W with CutSim removal).
			if hasLoad && hasCutSimRemoval && st.SpindlePowerW >= 15.0 {
				ratio := load / st.SpindlePowerW
				opRatios = append(opRatios, ratio)
				if agg != nil {
					agg.ratios = append(agg.ratios, ratio)
					agg.predPowers = append(agg.predPowers, st.SpindlePowerW)
				}
			}
			if agg != nil {
				if hasLoad {
					agg.loads = append(agg.loads, load)
				}
				if hasCutSimRemoval {
					agg.forces = append(agg.forces, st.CuttingForceN)
					agg.deflections = append(agg.deflections, st.DeflectionMM)
				}
				if droop > agg.maxDroop {
					agg.maxDroop = droop
				}
				if s.TargetRPM >= 1000 {
					agg.avgRPM += s.TargetRPM
					agg.rpmCount++
				}
				if hasAc {
					agg.chatterIndexes = append(agg.chatterIndexes, ac.ChatterIndex)
					if ac.ChatterIndex >= 55 {
						if ac.PeakChatterHz > 0 {
							agg.chatterHzs = append(agg.chatterHzs, ac.PeakChatterHz)
						}
						if hasCutSimRemoval {
							agg.chatterForces = append(agg.chatterForces, st.CuttingForceN)
							agg.chatterDefls = append(agg.chatterDefls, st.DeflectionMM)
						}
					}
				}
			}

			// Track hotspots for severe load, RPM droop, or chatter.
			reason := ""
			if hasAc && ac.ChatterIndex >= 55 {
				reason = "chatter"
			} else if droop >= 12 {
				reason = "rpm_droop"
			} else if hasLoad && load >= 70 {
				reason = "high_load"
			}
			if reason != "" {
				gcodeLine := ""
				if s.LineNumber >= 1 && s.LineNumber <= len(lines) {
					gcodeLine = strings.TrimSpace(lines[s.LineNumber-1])
				}
				cand := PostRunHotspot{
					Line:                   s.LineNumber,
					Operation:              op.Name,
					Tool:                   op.Tool,
					GCode:                  gcodeLine,
					Reason:                 reason,
					PredictedPowerW:        math.Round(st.SpindlePowerW*10) / 10,
					PredictedForceN:        math.Round(st.CuttingForceN*10) / 10,
					PredictedEngagementDeg: math.Round(st.EngagementAngleDeg*10) / 10,
					PredictedDepthMM:       math.Round(st.MaxDepthMM*100) / 100,
					MeasuredLoadPct:        math.Round(load*10) / 10,
					MeasuredRPM:            math.Round(s.SpindleRPM),
					MeasuredTargetRPM:      math.Round(s.TargetRPM),
				}
				if hasAc {
					cand.MeasuredChatterIndex = math.Round(ac.ChatterIndex*10) / 10
					cand.MeasuredChatterHz = math.Round(ac.PeakChatterHz*10) / 10
				}
				prev, exists := hotspotByLine[s.LineNumber]
				if !exists || cand.MeasuredChatterIndex > prev.MeasuredChatterIndex || cand.MeasuredLoadPct > prev.MeasuredLoadPct {
					hotspotByLine[s.LineNumber] = cand
				}
			}
		}

		sort.Float64s(opLoads)
		sort.Float64s(opRatios)
		sc.MeasuredPeakLoadPct = math.Round(sc.MeasuredPeakLoadPct*10) / 10
		sc.MeasuredP95LoadPct = math.Round(percentile(opLoads, 0.95)*10) / 10
		sc.MeasuredMedianLoadPct = math.Round(percentile(opLoads, 0.50)*10) / 10
		sc.MeasuredPeakDeltaPWM = math.Round(sc.MeasuredPeakDeltaPWM*1000) / 1000
		sc.MeasuredMaxRPMDroopPct = math.Round(sc.MeasuredMaxRPMDroopPct*10) / 10
		sc.MeasuredPeakChatterIndex = math.Round(sc.MeasuredPeakChatterIndex*10) / 10
		sc.DominantChatterHz = math.Round(sc.DominantChatterHz*10) / 10

		if len(opRatios) >= 3 {
			medRatio := percentile(opRatios, 0.50)
			sc.EmpiricalLoadPctPerWatt = math.Round(medRatio*1000) / 1000
			// Nominal Carvera Air 200 W spindle: 100% PWM headroom ~ 200 W => nominal ratio = 0.50 %/W.
			implied := medRatio / 0.50
			sc.ImpliedKc11Scale = math.Round(math.Max(minCalibrationKc11Scale, math.Min(maxCalibrationKc11Scale, implied))*100) / 100
		}

		// Classify true operational bottleneck.
		switch {
		case sc.MatchedSamples < 3:
			sc.Bottleneck = "insufficient_telemetry"
			sc.Recommendation = "Too few matched cutting samples to classify load; enable telemetry/FFT on the next cut."
		case sc.MeasuredPeakChatterIndex >= 55:
			sc.Bottleneck = "chatter_limited"
			sc.Recommendation = fmt.Sprintf("Acoustic chatter peaked at %.0f (%.0f Hz) despite %.0f%% spindle load — tighten force/deflection limits, shorten stickout, or shift RPM away from %.0f Hz.", sc.MeasuredPeakChatterIndex, sc.DominantChatterHz, sc.MeasuredPeakLoadPct, sc.DominantChatterHz)
		case sc.MeasuredMaxRPMDroopPct >= 15 || sc.MeasuredPeakLoadPct >= 80:
			sc.Bottleneck = "spindle_load_limited"
			sc.Recommendation = fmt.Sprintf("Spindle approached limit (peak %.0f%% PWM load, %.1f%% RPM droop) — raise effective Kc11 scale or reduce WOC/feed.", sc.MeasuredPeakLoadPct, sc.MeasuredMaxRPMDroopPct)
		case sc.PredictedPeakEngagementDeg >= 120 && sc.MeasuredPeakLoadPct >= 60:
			sc.Bottleneck = "engagement_spike"
			sc.Recommendation = fmt.Sprintf("Corner engagement reached %.0f° with %.0f%% peak load — keep OptiPath corner deceleration active or use wider corner fillets in CAM.", sc.PredictedPeakEngagementDeg, sc.MeasuredPeakLoadPct)
		case len(opLoads) >= 3 && sc.MeasuredP95LoadPct <= 45 && sc.MeasuredMaxRPMDroopPct < 5 && sc.MeasuredPeakChatterIndex < 35:
			sc.Bottleneck = "headroom_abundant"
			sc.Recommendation = fmt.Sprintf("Abundant headroom (P95 load %.0f%%, peak %.0f%%, max droop %.1f%%) — safe to step up feed/MRR on subsequent runs.", sc.MeasuredP95LoadPct, sc.MeasuredPeakLoadPct, sc.MeasuredMaxRPMDroopPct)
		default:
			sc.Bottleneck = "balanced"
			sc.Recommendation = fmt.Sprintf("Well-balanced cut (P95 load %.0f%%, peak %.0f%%, max droop %.1f%%).", sc.MeasuredP95LoadPct, sc.MeasuredPeakLoadPct, sc.MeasuredMaxRPMDroopPct)
		}

		report.Operations = append(report.Operations, sc)
	}
	report.Summary.MatchedCutSamples = matchedTotal

	// Rank top 12 hotspots by severity.
	hotspots := make([]PostRunHotspot, 0, len(hotspotByLine))
	for _, h := range hotspotByLine {
		hotspots = append(hotspots, h)
	}
	sort.Slice(hotspots, func(i, j int) bool {
		score := func(h PostRunHotspot) float64 {
			s := h.MeasuredLoadPct
			if h.MeasuredChatterIndex >= 55 {
				s += h.MeasuredChatterIndex
			}
			if h.MeasuredTargetRPM > 0 && h.MeasuredRPM < h.MeasuredTargetRPM {
				s += ((h.MeasuredTargetRPM - h.MeasuredRPM) / h.MeasuredTargetRPM) * 100.0
			}
			return s
		}
		return score(hotspots[i]) > score(hotspots[j])
	})
	if len(hotspots) > 12 {
		hotspots = hotspots[:12]
	}
	report.Hotspots = hotspots

	// Generate conservatively damped calibration proposals per physical tool fingerprint.
	// Skip Kc11 calibration proposals when stock origin mismatch invalidated CutSim geometry.
	sigs := make([]string, 0, len(toolAggs))
	for sig := range toolAggs {
		sigs = append(sigs, sig)
	}
	sort.Strings(sigs)

	for _, sig := range sigs {
		if report.StockOriginMismatch {
			break
		}
		agg := toolAggs[sig]
		obsCount := len(agg.loads)
		if obsCount < 3 && len(agg.chatterIndexes) < 3 {
			continue
		}
		sort.Float64s(agg.ratios)
		sort.Float64s(agg.predPowers)
		sort.Float64s(agg.loads)
		sort.Float64s(agg.chatterForces)
		sort.Float64s(agg.chatterDefls)

		prevScale := 1.0
		var existing *CuttingCalibration
		for i := range input.ExistingCalibrations {
			c := &input.ExistingCalibrations[i]
			if strings.EqualFold(c.Material, matLimits.Name) && strings.EqualFold(c.ToolSignature, sig) {
				existing = c
				if c.Kc11Scale > 0 {
					prevScale = c.Kc11Scale
				}
				break
			}
		}

		prop := CuttingCalibration{
			ID:                  CalibrationKey(matLimits.Name, sig),
			Material:            matLimits.Name,
			ToolSignature:       sig,
			ToolFamily:          agg.fam,
			ToolLabel:           agg.label,
			ReferenceStickoutMM: agg.tool.StickoutMM,
			Kc11Scale:           prevScale,
			SampleCount:         obsCount,
			SourceJobIDs:        []string{input.JobID},
		}
		if existing != nil {
			prop.MaxPowerW = existing.MaxPowerW
			prop.MaxForceN = existing.MaxForceN
			prop.MaxDeflectionMM = existing.MaxDeflectionMM
			prop.AvoidChatterHz = append([]float64(nil), existing.AvoidChatterHz...)
			prop.SampleCount += existing.SampleCount
			seen := false
			for _, jid := range existing.SourceJobIDs {
				if jid == input.JobID {
					seen = true
				}
				prop.SourceJobIDs = append(prop.SourceJobIDs, jid)
			}
			if seen {
				prop.SourceJobIDs = append([]string(nil), existing.SourceJobIDs...)
			}
		}

		bottleneck := "balanced"
		var rationaleParts []string
		var suggestedRPMs []int
		var estFeedMult float64 = 1.0
		skipDownwardKc11 := false
		isContinuationCut := false
		if len(agg.predPowers) >= 3 && len(agg.loads) >= 3 {
			predP95W := percentile(agg.predPowers, 0.95)
			measP95Load := percentile(agg.loads, 0.95)
			if predP95W > 250.0 && measP95Load < 25.0 {
				isContinuationCut = true
			}
		}

		// 1. Empirical Kc11Scale update (asymmetric damping: tighten immediately, speed up <= ~35% per run).
		if len(agg.ratios) >= 3 {
			medRatio := percentile(agg.ratios, 0.50)
			implied := math.Max(minCalibrationKc11Scale, math.Min(maxCalibrationKc11Scale, medRatio/0.50))
			if implied < prevScale {
				// Step downward smoothly (EMA 0.5, clamped to >= 0.72 * prevScale per run so feed rises safely <= ~1.4x).
				blended := prevScale*0.5 + implied*0.5
				minStep := prevScale * 0.72
				if blended < minStep {
					blended = minStep
				}
				candidateScale := math.Round(math.Max(minCalibrationKc11Scale, blended)*100) / 100
				predP95W := percentile(agg.predPowers, 0.95)
				measP95Load := percentile(agg.loads, 0.95)
				if (candidateScale < 0.85 && predP95W > 200.0 && measP95Load < 10.0) || isContinuationCut {
					skipDownwardKc11 = true
					report.Warnings = append(report.Warnings, fmt.Sprintf(
						"continuation_skim_detected: CutSim predicted %.0f W (P95) on solid stock for %s while measured load was only %.1f%% (P95) — skipped downward Kc11 shift to %.2f×.",
						predP95W, agg.label, measP95Load, candidateScale,
					))
				} else {
					prop.Kc11Scale = candidateScale
					estFeedMult = math.Round(math.Min(1.45, math.Pow(prevScale/prop.Kc11Scale, 1.0/(1.0-matLimits.Mc)))*100) / 100
					bottleneck = "headroom_abundant"
					rationaleParts = append(rationaleParts, fmt.Sprintf("Measured median load %.0f%% (P95 %.0f%%) implies Kc11 %.2f×; stepping conservatively from %.2f× to %.2f× (~%.2f× feed headroom).", percentile(agg.loads, 0.50), percentile(agg.loads, 0.95), implied, prevScale, prop.Kc11Scale, estFeedMult))
				}
			} else if implied > prevScale*1.12 || agg.maxDroop >= 15 {
				// Tighten immediately when heavier than modeled or RPM drooped.
				prop.Kc11Scale = math.Round(math.Min(maxCalibrationKc11Scale, implied)*100) / 100
				bottleneck = "spindle_load_limited"
				rationaleParts = append(rationaleParts, fmt.Sprintf("Measured peak load %.0f%% / max droop %.1f%% exceeded nominal model; raising Kc11 scale to %.2f×.", percentile(agg.loads, 1.0), agg.maxDroop, prop.Kc11Scale))
			} else {
				rationaleParts = append(rationaleParts, fmt.Sprintf("Measured load aligns with current Kc11 scale %.2f× (P95 %.0f%%).", prevScale, percentile(agg.loads, 0.95)))
			}
		}

		// 2. Chatter-limited tightening + RPM avoidance.
		if len(agg.chatterHzs) > 0 {
			bottleneck = "chatter_limited"
			sort.Float64s(agg.chatterHzs)
			domHz := math.Round(percentile(agg.chatterHzs, 0.50)*10) / 10
			prop.AvoidChatterHz = appendUniqueFreq(prop.AvoidChatterHz, domHz, 45.0)
			if !isContinuationCut && len(agg.chatterForces) > 0 {
				safeForce := math.Round(percentile(agg.chatterForces, 0.25)*0.85*10) / 10
				if safeForce >= 6 && (prop.MaxForceN == 0 || safeForce < prop.MaxForceN) {
					prop.MaxForceN = safeForce
				}
			}
			if !isContinuationCut && len(agg.chatterDefls) > 0 {
				safeDefl := math.Round(percentile(agg.chatterDefls, 0.25)*0.85*10000) / 10000
				if safeDefl >= 0.005 && (prop.MaxDeflectionMM == 0 || safeDefl < prop.MaxDeflectionMM) {
					prop.MaxDeflectionMM = safeDefl
				}
			}
			avgRPM := 12000.0
			if agg.rpmCount > 0 {
				avgRPM = agg.avgRPM / float64(agg.rpmCount)
			}
			suggestedRPMs = suggestChatterAvoidanceRPMs(domHz, maxInt(agg.tool.Flutes, 1), avgRPM)
			if isContinuationCut {
				rationaleParts = append(rationaleParts, fmt.Sprintf("Chatter observed around %.0f Hz; recording avoided resonance (skipped solid-stock force/deflection bounds on continuation cut).", domHz))
			} else {
				rationaleParts = append(rationaleParts, fmt.Sprintf("Chatter observed around %.0f Hz; recording avoided resonance and tightening force/deflection limits.", domHz))
			}
		}

		if skipDownwardKc11 && len(agg.chatterHzs) == 0 {
			continue
		}

		if obsCount >= 60 {
			prop.Confidence = "high"
		} else if obsCount >= 15 {
			prop.Confidence = "medium"
		} else {
			prop.Confidence = "low"
		}
		prop.Notes = strings.Join(rationaleParts, " ")

		report.ProposedCalibrations = append(report.ProposedCalibrations, CalibrationProposal{
			Material:                matLimits.Name,
			ToolSignature:           sig,
			ToolFamily:              agg.fam,
			ToolLabel:               agg.label,
			ReferenceStickoutMM:     agg.tool.StickoutMM,
			ObservedSamples:         obsCount,
			Confidence:              prop.Confidence,
			Bottleneck:              bottleneck,
			PreviousKc11Scale:       prevScale,
			Proposed:                prop,
			SuggestedRPMs:           suggestedRPMs,
			EstimatedFeedMultiplier: estFeedMult,
			Rationale:               prop.Notes,
		})
	}

	return report, nil
}

func appendUniqueFreq(list []float64, hz, tol float64) []float64 {
	for _, existing := range list {
		if math.Abs(existing-hz) <= tol {
			return list
		}
	}
	return append(list, hz)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
