package workspace

import (
	"errors"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	shadowEWMAAlpha              = 0.65
	shadowMinSustainedSamples    = 3
	shadowMinSettleDuration      = 2 * time.Second
	shadowMaxSpinupGraceDuration = 9 * time.Second
	shadowMinAirCutDuration      = 2 * time.Second
	shadowElevatedThresholdSigma = 2.0
	shadowDivergentSigma         = 3.0
	shadowLoadBaseSigmaPct       = 7.5
	shadowLoadRelSigma           = 0.06
	shadowAcousticDroopSigmaPct  = 3.5
	shadowTachDroopSigmaPct      = 4.0
)

var nonG54WCSWordRe = regexp.MustCompile(`(?i)(?:^|\s)G5[5-9](?:\.[1-3])?(?:\s|$)`)

func programUsesNonG54WCS(program []byte) bool {
	lines := strings.Split(strings.ReplaceAll(string(program), "\r\n", "\n"), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if semi := strings.IndexByte(line, ';'); semi >= 0 {
			line = line[:semi]
		}
		for {
			l := strings.IndexByte(line, '(')
			if l < 0 {
				break
			}
			r := strings.IndexByte(line[l:], ')')
			if r < 0 {
				line = line[:l]
				break
			}
			line = line[:l] + " " + line[l+r+1:]
		}
		if nonG54WCSWordRe.MatchString(strings.TrimSpace(line)) {
			return true
		}
	}
	return false
}

// ShadowObservation is one live telemetry/acoustic frame fed into LiveShadowTwin.Observe.
type ShadowObservation struct {
	At                 time.Time `json:"at"`
	State              string    `json:"state"`
	LineNumber         int       `json:"line_number"`
	ActiveTool         int       `json:"active_tool,omitempty"`
	SpindleRPM         float64   `json:"spindle_rpm"`
	TargetRPM          float64   `json:"target_rpm"`
	SpindlePWM         *float64  `json:"spindle_pwm,omitempty"`
	SpindleLoadPct     *float64  `json:"spindle_load_pct,omitempty"`
	AcousticRPM        float64   `json:"acoustic_rpm,omitempty"`
	FeedMMMin          float64   `json:"feed_mm_min"`
	FeedOverridePct    float64   `json:"feed_override_pct"`
	SpindleOverridePct float64   `json:"spindle_override_pct"`
}

// ShadowStatus is the JSON-serializable live lockstep state exposed by GET /twin/shadow.
type ShadowStatus struct {
	Active            bool    `json:"active"`
	JobID             string  `json:"job_id"`
	LineNumber        int     `json:"line_number"`
	LastCompletedLine int     `json:"last_completed_line"`
	ExpectedLoadPct   float64 `json:"expected_load_pct"`
	MeasuredLoadPct   float64 `json:"measured_load_pct"`
	DeltaLoadPct      float64 `json:"delta_load_pct"`
	ExpectedPowerW    float64 `json:"expected_power_w"`
	DivergenceSigma   float64 `json:"divergence_sigma"`
	Status            string  `json:"status"` // "idle" | "in_sync" | "elevated" | "divergent"
	AnomalyReason     string  `json:"anomaly_reason,omitempty"`
	SamplesObserved   int     `json:"samples_observed"`
	AnomalyCount      int     `json:"anomaly_count"`
}

// LiveShadowTwin tracks a running CNC job in lockstep against pre-computed CutSim physics
// and the machine's empirical MachineFingerprint, flagging real-time load or acoustic anomalies
// and maintaining a monotonic LastCompletedLine high-water mark for In-Process Stock recovery.
type LiveShadowTwin struct {
	mu sync.Mutex

	jobID           string
	fp              MachineFingerprint
	mat             MaterialLimits
	maxSpindlePWM   float64
	lineStats           map[int]MoveCutStat
	nonG54WCS           bool
	stockUnverified     bool
	continuationProgram bool

	active            bool
	lineNumber        int
	lastCompletedLine int
	expectedLoadPct   float64
	measuredLoadPct   float64
	deltaLoadPct      float64
	expectedPowerW    float64
	ewmaSigma         float64
	hasEWMA           bool
	consecutiveHigh   int
	status            string
	anomalyReason     string
	samplesObserved   int
	anomalyCount      int
	reachedSpeed      bool
	sawSpinupRamp     bool
	settledStreak     int
	inBandSince       time.Time
	spinupStartedAt   time.Time
	airCutSince       time.Time
	prevTargetRPM     float64
	prevTool          int
}

// NewLiveShadowTwin pre-computes per-line CutSim cutting metrics and prepares a thread-safe
// live lockstep shadow twin for the specified job.
func NewLiveShadowTwin(jobID string, setup Setup, program []byte, opts CutSimOptions, fp MachineFingerprint) (*LiveShadowTwin, error) {
	if len(program) == 0 {
		return nil, errors.New("program is required to initialize live shadow twin")
	}
	matLimits, err := resolveMaterial(opts.Material)
	if err != nil {
		return nil, err
	}
	normFP := normalizeMachineFingerprint(fp)
	maxPWM := effectiveMaxSpindlePWM(normFP.MaxSpindlePWM)

	simOpts := opts
	simOpts.Material = matLimits.Name
	simOpts.MaxSnapshots = 0
	simOpts.AllMoveStats = true
	sim, err := SimulateCut(setup, program, simOpts)
	if err != nil {
		return nil, err
	}

	lineStats := make(map[int]MoveCutStat, len(sim.MoveStats))
	maxSimPowerW := 0.0
	for _, st := range sim.MoveStats {
		if st.Line <= 0 {
			continue
		}
		if st.SpindlePowerW > maxSimPowerW {
			maxSimPowerW = st.SpindlePowerW
		}
		prev, exists := lineStats[st.Line]
		if !exists || st.SpindlePowerW > prev.SpindlePowerW || st.CuttingForceN > prev.CuttingForceN {
			lineStats[st.Line] = st
		}
	}

	stockUnverified := setup.Stock.Example ||
		setup.Stock.Uncertainty > 0.25 ||
		setup.Stock.Holding.SeatState == "needs-review" ||
		setup.Stock.Holding.Basis == "nominal-assumption" ||
		setup.MachineFromPlate == nil

	return &LiveShadowTwin{
		jobID:               jobID,
		fp:                  normFP,
		mat:                 matLimits,
		maxSpindlePWM:       maxPWM,
		lineStats:           lineStats,
		nonG54WCS:           programUsesNonG54WCS(program),
		stockUnverified:     stockUnverified,
		continuationProgram: maxSimPowerW > 250.0,
		active:              true,
		status:              "idle",
	}, nil
}

// expectedPowerAndLoad computes expected cutting power (W) and expected spindle load (%)
// for a given 1-based NC line, live spindle RPM, and feed override percentage.
func (t *LiveShadowTwin) expectedPowerAndLoad(line int, rpm float64, feedOverridePct float64) (powerW float64, loadPct float64) {
	st, ok := t.lineStats[line]
	if !ok || st.SpindlePowerW <= 0 || st.Motion == "G0" {
		return 0, 0
	}

	if !finite(feedOverridePct) || feedOverridePct <= 0 {
		feedOverridePct = 100.0
	}
	feedScale := clampFloat(feedOverridePct/100.0, 0.05, 3.0)
	// Under Kienzle cutting physics: P ~ fz^(1 - mc) * rpm = feed^(1 - mc) * rpm^mc.
	powerW = st.SpindlePowerW * math.Pow(feedScale, 1.0-t.mat.Mc)
	if rpm > 0 && st.SpindleRPM > 0 {
		rpmScale := clampFloat(rpm/st.SpindleRPM, 0.25, 2.5)
		powerW *= math.Pow(rpmScale, t.mat.Mc)
	}
	if powerW < 0 {
		powerW = 0
	}

	effRPM := rpm
	if effRPM <= 0 {
		effRPM = st.SpindleRPM
	}
	if effRPM <= 0 {
		effRPM = 12000.0
	}

	basePWM := t.fp.ExpectedBasePWM(effRPM)
	headroom := math.Max(0.05, t.maxSpindlePWM-basePWM)
	slope := t.fp.TorqueSlopePWMPerW
	if !finite(slope) || slope <= 0 {
		// Calibrated Carvera Air 200 W spindle fallback.
		slope = headroom / 200.0
	}
	expectedDeltaPWM := powerW * slope
	loadPct = clampFloat((expectedDeltaPWM/headroom)*100.0, 0.0, 100.0)
	return powerW, loadPct
}

// ExpectedPowerW returns the pre-computed expected spindle cutting power (W) for line, rpm, and feedOverridePct.
func (t *LiveShadowTwin) ExpectedPowerW(line int, rpm float64, feedOverridePct float64) float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, _ := t.expectedPowerAndLoad(line, rpm, feedOverridePct)
	return math.Round(p*10) / 10
}

// ExpectedLoadPct returns the expected spindle PWM load percentage for line, rpm, and feedOverridePct.
func (t *LiveShadowTwin) ExpectedLoadPct(line int, rpm float64, feedOverridePct float64) float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, l := t.expectedPowerAndLoad(line, rpm, feedOverridePct)
	return math.Round(l*10) / 10
}

// Status returns a thread-safe snapshot of the current shadow twin status.
func (t *LiveShadowTwin) Status() ShadowStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snapshotLocked()
}

// Deactivate marks the shadow twin inactive when a job finishes or is stopped, preserving
// LastCompletedLine, SamplesObserved, and AnomalyCount for inspection or restart planning.
func (t *LiveShadowTwin) Deactivate() ShadowStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active = false
	t.status = "idle"
	return t.snapshotLocked()
}

func (t *LiveShadowTwin) snapshotLocked() ShadowStatus {
	return ShadowStatus{
		Active:            t.active,
		JobID:             t.jobID,
		LineNumber:        t.lineNumber,
		LastCompletedLine: t.lastCompletedLine,
		ExpectedLoadPct:   math.Round(t.expectedLoadPct*10) / 10,
		MeasuredLoadPct:   math.Round(t.measuredLoadPct*10) / 10,
		DeltaLoadPct:      math.Round(t.deltaLoadPct*10) / 10,
		ExpectedPowerW:    math.Round(t.expectedPowerW*10) / 10,
		DivergenceSigma:   math.Round(t.ewmaSigma*100) / 100,
		Status:            t.status,
		AnomalyReason:     t.anomalyReason,
		SamplesObserved:   t.samplesObserved,
		AnomalyCount:      t.anomalyCount,
	}
}

// Observe ingests one live telemetry/acoustic observation, updates monotonic IPS progress
// and exponentially weighted divergence sigma, and returns the updated ShadowStatus.
func (t *LiveShadowTwin) Observe(sample ShadowObservation) ShadowStatus {
	t.mu.Lock()
	defer t.mu.Unlock()

	if sample.LineNumber > 0 {
		t.lineNumber = sample.LineNumber
	}

	// Track monotonic high-water mark of executed lines during Run state so
	// Restart-from-Line knows exact In-Process Stock progress.
	if sample.State == "Run" && sample.LineNumber > t.lastCompletedLine {
		t.lastCompletedLine = sample.LineNumber
	}

	if sample.State != "Run" {
		t.reachedSpeed = false
		t.sawSpinupRamp = false
		t.settledStreak = 0
		t.inBandSince = time.Time{}
		t.spinupStartedAt = time.Time{}
		t.airCutSince = time.Time{}
		if sample.State == "Hold" {
			t.active = true
		} else {
			t.active = false
			t.status = "idle"
		}
		return t.snapshotLocked()
	}

	t.active = true

	// Gate anomaly scoring to active, driven spindle cutting samples past BLDC spin-up.
	// Once a spin-up ramp (RPM below target, high ramp PWM, target step-up, or tool change)
	// is observed, require RPM to remain continuously within ±3% of target for >= 2.0 s
	// (so 10 Hz telemetry flying through target RPM during BLDC overshoot cannot latch
	// reachedSpeed prematurely), or >= 9.0 s since spin-up began.
	spindleDriven := sample.SpindlePWM == nil || (finite(*sample.SpindlePWM) && *sample.SpindlePWM > 0.02)
	toolChanged := sample.ActiveTool > 0 && t.prevTool > 0 && sample.ActiveTool != t.prevTool
	if sample.ActiveTool > 0 {
		t.prevTool = sample.ActiveTool
	}
	if sample.SpindleRPM < 500 || !spindleDriven {
		t.reachedSpeed = false
		t.sawSpinupRamp = false
		t.settledStreak = 0
		t.inBandSince = time.Time{}
		t.spinupStartedAt = time.Time{}
		t.airCutSince = time.Time{}
	} else {
		if (t.prevTargetRPM > 0 && sample.TargetRPM > t.prevTargetRPM+100) || toolChanged {
			t.reachedSpeed = false
			t.sawSpinupRamp = true
			t.settledStreak = 0
			t.inBandSince = time.Time{}
			t.spinupStartedAt = sample.At
			t.airCutSince = time.Time{}
		}
		if sample.TargetRPM > 0 {
			t.prevTargetRPM = sample.TargetRPM
		}
		nearTarget := sample.TargetRPM <= 0 || math.Abs(sample.SpindleRPM-sample.TargetRPM)/sample.TargetRPM <= 0.03
		highRampPWM := sample.SpindlePWM != nil && finite(*sample.SpindlePWM) && *sample.SpindlePWM >= t.maxSpindlePWM-0.05
		if !t.reachedSpeed && (!nearTarget || highRampPWM) {
			t.sawSpinupRamp = true
			if t.spinupStartedAt.IsZero() && !sample.At.IsZero() {
				t.spinupStartedAt = sample.At
			}
		}
		// When raw SpindlePWM is pegged near max_pwm during ramp-up, wait for it to settle.
		spinupPegged := sample.SpindleLoadPct == nil && sample.SpindlePWM != nil && *sample.SpindlePWM >= t.maxSpindlePWM-0.01
		if nearTarget && !spinupPegged {
			t.settledStreak++
			if t.inBandSince.IsZero() && !sample.At.IsZero() {
				t.inBandSince = sample.At
			}
			timeSettled := !t.sawSpinupRamp || sample.At.IsZero() ||
				(!t.inBandSince.IsZero() && sample.At.Sub(t.inBandSince) >= shadowMinSettleDuration) ||
				(!t.spinupStartedAt.IsZero() && sample.At.Sub(t.spinupStartedAt) >= shadowMaxSpinupGraceDuration)
			if t.settledStreak >= shadowMinSustainedSamples && timeSettled {
				t.reachedSpeed = true
				t.sawSpinupRamp = false
			}
		} else {
			t.settledStreak = 0
			t.inBandSince = time.Time{}
		}
	}
	if sample.LineNumber <= 0 || sample.SpindleRPM < 1000 || !spindleDriven || !t.reachedSpeed {
		if t.samplesObserved == 0 {
			t.status = "idle"
		}
		return t.snapshotLocked()
	}

	t.samplesObserved++

	feedOverride := sample.FeedOverridePct
	if !finite(feedOverride) || feedOverride <= 0 {
		feedOverride = 100.0
	}
	expectedPowerW, expectedLoadPct := t.expectedPowerAndLoad(sample.LineNumber, sample.SpindleRPM, feedOverride)

	// Measure actual spindle load from SpindleLoadPct or raw SpindlePWM against fingerprint baseline.
	measuredLoadPct := 0.0
	hasLoad := false
	if sample.SpindleLoadPct != nil && finite(*sample.SpindleLoadPct) {
		measuredLoadPct = clampFloat(*sample.SpindleLoadPct, 0.0, 100.0)
		hasLoad = true
	} else if sample.SpindlePWM != nil && finite(*sample.SpindlePWM) {
		basePWM := t.fp.ExpectedBasePWM(sample.SpindleRPM)
		headroom := math.Max(0.05, t.maxSpindlePWM-basePWM)
		measuredLoadPct = clampFloat(((*sample.SpindlePWM-basePWM)/headroom)*100.0, 0.0, 100.0)
		hasLoad = true
	}

	t.expectedPowerW = expectedPowerW
	t.expectedLoadPct = expectedLoadPct
	if hasLoad {
		t.measuredLoadPct = measuredLoadPct
		t.deltaLoadPct = measuredLoadPct - expectedLoadPct
	} else {
		t.measuredLoadPct = 0
		t.deltaLoadPct = 0
	}

	// Compute instantaneous z-scores across spindle load, acoustic RPM bogging, and tach RPM droop.
	// Positive load excess (chip packing / dull cutter) scores at full sensitivity unless the
	// spindle is actively overshooting target RPM (BLDC PID spin-up integral windup decaying down).
	// Negative load deficit (broken tool / air cut) is suppressed on non-G54 WCS, unverified stock,
	// or continuation cuts where solid-stock CutSim predicts >250 W, and requires sustained duration
	// (>= 2 s) to outlast Carvera's 2.5 s PWM LPF and planner lookahead.
	allowAirCutAlert := !t.nonG54WCS && !t.continuationProgram && !(expectedLoadPct >= 99.0 && t.stockUnverified)
	rpmOvershooting := sample.TargetRPM >= 3000 && sample.SpindleRPM > sample.TargetRPM*1.01
	isAirCutSample := allowAirCutAlert && hasLoad && t.deltaLoadPct < 0 && measuredLoadPct <= 3.5 && expectedLoadPct >= 20.0
	if isAirCutSample {
		if t.airCutSince.IsZero() && !sample.At.IsZero() {
			t.airCutSince = sample.At
		}
	} else {
		t.airCutSince = time.Time{}
	}
	airCutSustained := isAirCutSample && (sample.At.IsZero() || (!t.airCutSince.IsZero() && sample.At.Sub(t.airCutSince) >= shadowMinAirCutDuration))

	zLoad := 0.0
	if hasLoad {
		loadSigma := shadowLoadBaseSigmaPct + shadowLoadRelSigma*expectedLoadPct
		if t.deltaLoadPct >= 0 {
			if !rpmOvershooting {
				zLoad = t.deltaLoadPct / loadSigma
			}
		} else if isAirCutSample {
			zLoad = math.Abs(t.deltaLoadPct) / loadSigma
		}
	}

	zAcoustic := 0.0
	if finite(sample.AcousticRPM) && sample.AcousticRPM >= 500 {
		refRPM := sample.TargetRPM
		if refRPM < 1000 {
			refRPM = sample.SpindleRPM
		}
		if refRPM >= 1000 && sample.AcousticRPM < refRPM {
			droopPct := ((refRPM - sample.AcousticRPM) / refRPM) * 100.0
			zAcoustic = droopPct / shadowAcousticDroopSigmaPct
		}
	}

	zTach := 0.0
	if sample.TargetRPM >= 3000 && sample.SpindleRPM < sample.TargetRPM {
		droopPct := ((sample.TargetRPM - sample.SpindleRPM) / sample.TargetRPM) * 100.0
		zTach = droopPct / shadowTachDroopSigmaPct
	}

	instSigma := math.Max(zLoad, math.Max(zAcoustic, zTach))
	if !t.hasEWMA {
		t.ewmaSigma = instSigma
		t.hasEWMA = true
	} else {
		t.ewmaSigma = shadowEWMAAlpha*instSigma + (1.0-shadowEWMAAlpha)*t.ewmaSigma
	}

	if instSigma >= shadowDivergentSigma {
		t.consecutiveHigh++
	} else {
		t.consecutiveHigh = 0
	}

	// Only allow air-cut divergence once low-load air-cutting has lasted >= 2 s
	// (outlasting Carvera's 2.5 s PWM LPF and motion planner lookahead).
	onlyAirCut := isAirCutSample && zAcoustic < shadowDivergentSigma && zTach < shadowDivergentSigma
	canDiverge := !onlyAirCut || airCutSustained

	switch {
	case canDiverge && t.ewmaSigma >= shadowDivergentSigma && t.consecutiveHigh >= shadowMinSustainedSamples:
		t.status = "divergent"
		t.anomalyCount++
		switch {
		case zAcoustic >= shadowDivergentSigma && zAcoustic >= zLoad*0.85:
			t.anomalyReason = "acoustic_rpm_bogging"
		case hasLoad && t.deltaLoadPct > 0 && zLoad >= shadowDivergentSigma:
			t.anomalyReason = "unexpected_high_load_chip_pack_or_dull_tool"
		case allowAirCutAlert && hasLoad && t.deltaLoadPct < 0 && measuredLoadPct <= 3.5 && expectedLoadPct >= 20.0 && zLoad >= shadowDivergentSigma:
			t.anomalyReason = "unexpected_air_cut_broken_or_short_tool"
		case zAcoustic >= 2.5 || zTach >= shadowDivergentSigma:
			t.anomalyReason = "acoustic_rpm_bogging"
		default:
			t.anomalyReason = "unexpected_high_load_chip_pack_or_dull_tool"
		}
	case t.ewmaSigma >= shadowElevatedThresholdSigma:
		t.status = "elevated"
		t.anomalyReason = ""
	default:
		t.status = "in_sync"
		t.anomalyReason = ""
	}

	return t.snapshotLocked()
}
