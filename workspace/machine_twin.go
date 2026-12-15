package workspace

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"
)

const (
	defaultMachineMaxSpindlePWM     = 0.90
	defaultTorqueSlopePWMPerW       = 0.001075 // ~0.215 PWM headroom over 200 W Carvera Air spindle at 12k RPM
	defaultThermalDriftUMPerC       = 1.5
	defaultAmbientTempC             = 22.0
	defaultProbeRepeatabilityMM     = 0.007
	defaultCollarTLORepeatabilityMM = 0.007
	defaultSpindleRunoutMM          = 0.010
	defaultFAITrials                = 200
	minFAITrials                    = 50
	maxFAITrials                    = 500
	defaultLobeRPMMin               = 6000.0
	defaultLobeRPMMax               = 15000.0
	defaultLobeStepRPM              = 250.0
	maxLobeGridPoints               = 400
	chatterClusterToleranceHz       = 180.0
	maxStructuralModes              = 8
)

var defaultAxisBacklashMM = [3]float64{0.012, 0.012, 0.008}

// RPMPoint records an empirical no-load spindle PWM operating point for a 500-RPM band.
type RPMPoint struct {
	RPM     int     `json:"rpm"`
	BasePWM float64 `json:"base_pwm"`
	Samples int     `json:"samples"`
}

// StructuralMode models one dominant machine-spindle structural resonance mode.
type StructuralMode struct {
	FreqHz          float64 `json:"freq_hz"`
	DampingRatio    float64 `json:"damping_ratio"`
	StiffnessNPerMM float64 `json:"stiffness_n_per_mm"`
	Confidence      float64 `json:"confidence"`
	Observations    int     `json:"observations"`
}

// ToolWearState tracks cumulative cutting time and load-drift wear state for one physical tool signature.
type ToolWearState struct {
	ToolSignature   string  `json:"tool_signature"`
	CuttingSeconds  float64 `json:"cutting_seconds"`
	WearFactor      float64 `json:"wear_factor"`
	AvgLoadDriftPct float64 `json:"avg_load_drift_pct"`
}

// MachineFingerprint holds the self-calibrating physical dynamics model for a CNC machine
// (persistable as JSON in SQLite settings).
type MachineFingerprint struct {
	UpdatedAt                time.Time                `json:"updated_at"`
	RecordingCount           int                      `json:"recording_count"`
	SampleCount              int                      `json:"sample_count"`
	MaxSpindlePWM            float64                  `json:"max_spindle_pwm"`
	NoLoadPWMCurve           []RPMPoint               `json:"no_load_pwm_curve"`
	TorqueSlopePWMPerW       float64                  `json:"torque_slope_pwm_per_w"`
	ThermalDriftUMPerC       float64                  `json:"thermal_drift_um_per_c"`
	ObservedPeakTempC        float64                  `json:"observed_peak_temp_c"`
	AmbientTempC             float64                  `json:"ambient_temp_c"`
	StructuralModes          []StructuralMode         `json:"structural_modes"`
	AxisBacklashMM           [3]float64               `json:"axis_backlash_mm"`
	ProbeRepeatabilityMM     float64                  `json:"probe_repeatability_mm"`
	CollarTLORepeatabilityMM float64                  `json:"collar_tlo_repeatability_mm"`
	SpindleRunoutMM          float64                  `json:"spindle_runout_mm"`
	ToolWear                 map[string]ToolWearState `json:"tool_wear"`
}

// DefaultMachineFingerprint returns the Carvera Air empirical baseline fingerprint used
// before flight recordings have been ingested.
func DefaultMachineFingerprint() MachineFingerprint {
	return MachineFingerprint{
		MaxSpindlePWM: defaultMachineMaxSpindlePWM,
		NoLoadPWMCurve: []RPMPoint{
			{RPM: 7000, BasePWM: 0.40, Samples: 0},
			{RPM: 10000, BasePWM: 0.56, Samples: 0},
			{RPM: 12000, BasePWM: 0.685, Samples: 0},
		},
		TorqueSlopePWMPerW: defaultTorqueSlopePWMPerW,
		ThermalDriftUMPerC: defaultThermalDriftUMPerC,
		AmbientTempC:       defaultAmbientTempC,
		StructuralModes: []StructuralMode{
			{FreqHz: 2400.0, DampingRatio: 0.042, StiffnessNPerMM: 2200.0, Confidence: 0.35, Observations: 0},
			{FreqHz: 3500.0, DampingRatio: 0.046, StiffnessNPerMM: 3200.0, Confidence: 0.35, Observations: 0},
		},
		AxisBacklashMM:           defaultAxisBacklashMM,
		ProbeRepeatabilityMM:     defaultProbeRepeatabilityMM,
		CollarTLORepeatabilityMM: defaultCollarTLORepeatabilityMM,
		SpindleRunoutMM:          defaultSpindleRunoutMM,
		ToolWear:                 map[string]ToolWearState{},
	}
}

func normalizeMachineFingerprint(fp MachineFingerprint) MachineFingerprint {
	def := DefaultMachineFingerprint()
	if !finite(fp.MaxSpindlePWM) || fp.MaxSpindlePWM < 0.5 || fp.MaxSpindlePWM > 1.0 {
		fp.MaxSpindlePWM = def.MaxSpindlePWM
	}
	if len(fp.NoLoadPWMCurve) == 0 {
		fp.NoLoadPWMCurve = append([]RPMPoint(nil), def.NoLoadPWMCurve...)
	} else {
		cp := make([]RPMPoint, 0, len(fp.NoLoadPWMCurve))
		for _, pt := range fp.NoLoadPWMCurve {
			if pt.RPM > 0 && finite(pt.BasePWM) && pt.BasePWM > 0.02 && pt.BasePWM < fp.MaxSpindlePWM {
				cp = append(cp, pt)
			}
		}
		if len(cp) == 0 {
			cp = append([]RPMPoint(nil), def.NoLoadPWMCurve...)
		}
		sort.Slice(cp, func(i, j int) bool { return cp[i].RPM < cp[j].RPM })
		fp.NoLoadPWMCurve = cp
	}
	if !finite(fp.TorqueSlopePWMPerW) || fp.TorqueSlopePWMPerW <= 0 || fp.TorqueSlopePWMPerW > 0.05 {
		fp.TorqueSlopePWMPerW = def.TorqueSlopePWMPerW
	}
	if !finite(fp.ThermalDriftUMPerC) || fp.ThermalDriftUMPerC < 0 || fp.ThermalDriftUMPerC > 50 {
		fp.ThermalDriftUMPerC = def.ThermalDriftUMPerC
	}
	if !finite(fp.AmbientTempC) || fp.AmbientTempC <= 0 || fp.AmbientTempC > 80 {
		fp.AmbientTempC = def.AmbientTempC
	}
	if !finite(fp.ObservedPeakTempC) || fp.ObservedPeakTempC < 0 {
		fp.ObservedPeakTempC = 0
	}
	if len(fp.StructuralModes) == 0 {
		fp.StructuralModes = append([]StructuralMode(nil), def.StructuralModes...)
	} else {
		modes := make([]StructuralMode, 0, len(fp.StructuralModes))
		for _, m := range fp.StructuralModes {
			if finite(m.FreqHz) && m.FreqHz >= 200 && m.FreqHz <= 12000 {
				if !finite(m.DampingRatio) || m.DampingRatio <= 0.005 || m.DampingRatio > 0.5 {
					m.DampingRatio = 0.04
				}
				if !finite(m.StiffnessNPerMM) || m.StiffnessNPerMM <= 50 || m.StiffnessNPerMM > 100000 {
					m.StiffnessNPerMM = 1800.0
				}
				if !finite(m.Confidence) || m.Confidence < 0 {
					m.Confidence = 0.35
				} else if m.Confidence > 1.0 {
					m.Confidence = 1.0
				}
				modes = append(modes, m)
			}
		}
		if len(modes) == 0 {
			modes = append([]StructuralMode(nil), def.StructuralModes...)
		}
		sort.Slice(modes, func(i, j int) bool { return modes[i].FreqHz < modes[j].FreqHz })
		fp.StructuralModes = modes
	}
	for i := 0; i < 3; i++ {
		if !finite(fp.AxisBacklashMM[i]) || fp.AxisBacklashMM[i] <= 0 || fp.AxisBacklashMM[i] > 1.0 {
			fp.AxisBacklashMM[i] = def.AxisBacklashMM[i]
		}
	}
	if !finite(fp.ProbeRepeatabilityMM) || fp.ProbeRepeatabilityMM <= 0 || fp.ProbeRepeatabilityMM > 0.5 {
		fp.ProbeRepeatabilityMM = def.ProbeRepeatabilityMM
	}
	if !finite(fp.CollarTLORepeatabilityMM) || fp.CollarTLORepeatabilityMM <= 0 || fp.CollarTLORepeatabilityMM > 0.5 {
		fp.CollarTLORepeatabilityMM = def.CollarTLORepeatabilityMM
	}
	if !finite(fp.SpindleRunoutMM) || fp.SpindleRunoutMM <= 0 || fp.SpindleRunoutMM > 0.5 {
		fp.SpindleRunoutMM = def.SpindleRunoutMM
	}
	copiedWear := make(map[string]ToolWearState, len(fp.ToolWear))
	for k, v := range fp.ToolWear {
		if v.ToolSignature == "" {
			v.ToolSignature = k
		}
		if !finite(v.WearFactor) || v.WearFactor < 1.0 {
			v.WearFactor = 1.0
		}
		copiedWear[k] = v
	}
	fp.ToolWear = copiedWear
	return fp
}

// ExpectedBasePWM interpolates the machine's no-load spindle PWM curve at the given RPM.
func (fp MachineFingerprint) ExpectedBasePWM(rpm float64) float64 {
	norm := normalizeMachineFingerprint(fp)
	curve := norm.NoLoadPWMCurve
	maxPWM := norm.MaxSpindlePWM
	if rpm <= 0 || len(curve) == 0 {
		return 0.50
	}
	if len(curve) == 1 {
		return clampFloat(curve[0].BasePWM, 0.05, maxPWM-0.05)
	}
	if rpm <= float64(curve[0].RPM) {
		// Linear extrapolate gently below lowest band, keeping a realistic floor.
		slope := (curve[1].BasePWM - curve[0].BasePWM) / math.Max(1.0, float64(curve[1].RPM-curve[0].RPM))
		val := curve[0].BasePWM + slope*(rpm-float64(curve[0].RPM))
		return clampFloat(val, 0.05, maxPWM-0.05)
	}
	last := len(curve) - 1
	if rpm >= float64(curve[last].RPM) {
		slope := (curve[last].BasePWM - curve[last-1].BasePWM) / math.Max(1.0, float64(curve[last].RPM-curve[last-1].RPM))
		val := curve[last].BasePWM + slope*(rpm-float64(curve[last].RPM))
		return clampFloat(val, 0.05, maxPWM-0.05)
	}
	for i := 0; i < last; i++ {
		r0, r1 := float64(curve[i].RPM), float64(curve[i+1].RPM)
		if rpm >= r0 && rpm <= r1 {
			t := (rpm - r0) / math.Max(1.0, r1-r0)
			val := curve[i].BasePWM*(1-t) + curve[i+1].BasePWM*t
			return clampFloat(val, 0.05, maxPWM-0.05)
		}
	}
	return clampFloat(curve[last].BasePWM, 0.05, maxPWM-0.05)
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

// settledTelemetryMask identifies settled Run samples after spin-up transients,
// matching AnalyzePostRun's filtering logic.
func settledTelemetryMask(samples []PostRunTelemetrySample, maxPWM float64) []bool {
	mask := make([]bool, len(samples))
	var reachedSpeed bool
	var prevTargetRPM float64
	var prevState string
	var prevPWM float64
	var spinupStartedAt time.Time
	for i, s := range samples {
		spindleDriven := s.SpindlePWM == nil || !finite(*s.SpindlePWM) || *s.SpindlePWM > 0.02
		curPWM := 0.0
		if s.SpindlePWM != nil && finite(*s.SpindlePWM) && *s.SpindlePWM > 0 {
			curPWM = *s.SpindlePWM
		}
		if s.State != "Run" || s.SpindleRPM < 500 || !spindleDriven {
			reachedSpeed = false
			spinupStartedAt = time.Time{}
			prevPWM = 0
		} else {
			withinBand := s.TargetRPM <= 0 || math.Abs(s.SpindleRPM-s.TargetRPM)/s.TargetRPM <= 0.015
			if prevTargetRPM > 0 && s.TargetRPM > prevTargetRPM+100 {
				reachedSpeed = false
				spinupStartedAt = s.At
			}
			if !reachedSpeed && spinupStartedAt.IsZero() {
				if !withinBand || (prevState != "" && prevState != "Run" && curPWM >= maxPWM-0.02) {
					spinupStartedAt = s.At
				}
			}
			// Require either >= 9 s after spin-up OR >= 5 s with RPM within 1.5% and flat PWM
			// so BLDC PID braking undershoots (typically 3-7 s after M3) are never marked settled.
			settled := spinupStartedAt.IsZero() || s.At.IsZero() ||
				s.At.Sub(spinupStartedAt) >= 9*time.Second ||
				(prevPWM > 0 && math.Abs(curPWM-prevPWM) <= 0.003 && curPWM >= prevPWM-0.002 && s.At.Sub(spinupStartedAt) >= 5*time.Second)
			if withinBand && settled {
				reachedSpeed = true
				spinupStartedAt = time.Time{}
			}
		}
		notOvershoot := s.TargetRPM <= 0 || s.SpindleRPM <= s.TargetRPM*1.02
		mask[i] = reachedSpeed && notOvershoot
		if s.TargetRPM > 0 {
			prevTargetRPM = s.TargetRPM
		}
		prevState = s.State
		if curPWM > 0 {
			prevPWM = curPWM
		}
	}
	return mask
}

// isToothOrSpindleHarmonic returns true when peakHz sits within the harmonic
// notch band of a tooth-pass harmonic (k * toothFreqHz) or a low-order spindle
// fundamental harmonic (1..4 * rpm/60), preventing historical pre-fix acoustic
// samples from polluting structural resonance modes or chatter proposals.
func isToothOrSpindleHarmonic(peakHz, toothFreqHz, rpm float64) bool {
	if !finite(peakHz) || peakHz <= 0 {
		return false
	}
	if finite(toothFreqHz) && toothFreqHz >= 20.0 {
		k := math.Round(peakHz / toothFreqHz)
		if k >= 1 && math.Abs(peakHz-k*toothFreqHz) <= 16.0 {
			return true
		}
	}
	if finite(rpm) && rpm >= 1000.0 {
		f0 := rpm / 60.0
		for k := 1; k <= 4; k++ {
			if math.Abs(peakHz-float64(k)*f0) <= 16.0 {
				return true
			}
		}
	}
	return false
}

// IdentifyMachineFingerprint updates a MachineFingerprint from one or more flight
// recordings and their PostRunReports, blending newly observed spindle PWM curves,
// torque slope, thermal rise, acoustic chatter modes, and tool wear smoothly with existing data.
func IdentifyMachineFingerprint(recordings []PostRunInput, reports []PostRunReport, existing *MachineFingerprint) MachineFingerprint {
	var fp MachineFingerprint
	hadExisting := existing != nil
	if existing != nil {
		fp = normalizeMachineFingerprint(*existing)
	} else {
		fp = DefaultMachineFingerprint()
	}
	fp.UpdatedAt = time.Now().UTC()

	// Map reports by JobID for cross-referencing.
	reportByJob := make(map[string]PostRunReport, len(reports))
	for _, r := range reports {
		if r.JobID != "" {
			reportByJob[r.JobID] = r
		}
	}

	// Collect per-500-RPM band PWM samples, chatter observations, thermal temps, and tool wear.
	// Prefer settled steady free-spin air PWM directly from SpindlePWM, and reject legacy
	// BaselinePWM values that latched onto transient BLDC spin-up braking troughs.
	type pwmBandObs struct {
		airPWMs           []float64
		explicitBaselines []float64
		allSettledPWMs    []float64
		unsettledMinPWM   float64
		hasUnsettledMin   bool
	}
	pwmBands := map[int]*pwmBandObs{}

	type chatterObs struct {
		hz    float64
		index float64
	}
	var chatterSamples []chatterObs
	var torqueSlopes []float64
	var ambientTemps []float64
	peakTemp := fp.ObservedPeakTempC
	newSamples := 0

	toolSeconds := map[string]float64{}
	toolDrifts := map[string][]float64{}

	for _, rec := range recordings {
		recMaxPWM := effectiveMaxSpindlePWM(rec.MaxSpindlePWM)
		if rec.MaxSpindlePWM >= 0.5 && rec.MaxSpindlePWM <= 1.0 {
			fp.MaxSpindlePWM = recMaxPWM
		}
		settled := settledTelemetryMask(rec.Telemetry, recMaxPWM)

		var prevAt time.Time
		var recStartTempSet bool
		for i, s := range rec.Telemetry {
			newSamples++
			if s.SpindleTempC != nil && finite(*s.SpindleTempC) && *s.SpindleTempC > 0 {
				if !recStartTempSet {
					ambientTemps = append(ambientTemps, *s.SpindleTempC)
					recStartTempSet = true
				}
				if *s.SpindleTempC > peakTemp {
					peakTemp = *s.SpindleTempC
				}
			}

			// Accumulate cutting seconds per physical tool signature.
			if s.State == "Run" && s.SpindleRPM >= 500 && s.FeedMMMin > 0 && s.ActiveTool > 0 {
				dt := 0.5
				if !prevAt.IsZero() && !s.At.IsZero() && s.At.After(prevAt) {
					d := s.At.Sub(prevAt).Seconds()
					if d > 0 && d <= 5.0 {
						dt = d
					}
				}
				if ct, ok := rec.Tools[s.ActiveTool]; ok {
					sig := ToolSignature(ct)
					toolSeconds[sig] += dt
				}
			}
			if !s.At.IsZero() {
				prevAt = s.At
			}

			if s.State != "Run" || s.SpindleRPM < 1000 {
				continue
			}
			if s.SpindlePWM == nil || !finite(*s.SpindlePWM) || *s.SpindlePWM <= 0.02 {
				continue
			}
			refRPM := s.TargetRPM
			if refRPM < 1000 {
				refRPM = s.SpindleRPM
			}
			band := int(math.Round(refRPM/500.0)) * 500
			if band < 1000 {
				continue
			}
			obs := pwmBands[band]
			if obs == nil {
				obs = &pwmBandObs{}
				pwmBands[band] = obs
			}
			// Record minimum PWM seen during unsettled spin-up ring-down so we can
			// detect legacy recordings whose stored BaselinePWM latched onto a PID trough.
			if !settled[i] {
				if s.SpindleRPM >= refRPM*0.92 && (!obs.hasUnsettledMin || *s.SpindlePWM < obs.unsettledMinPWM) {
					obs.unsettledMinPWM = *s.SpindlePWM
					obs.hasUnsettledMin = true
				}
				continue
			}
			// Require RPM within 1.5% of target (when target is recorded) and flat PWM
			// step-to-step (|dPWM| <= 0.004) to reject PID braking/recovery transients.
			if s.TargetRPM >= 1000 && math.Abs(s.SpindleRPM-s.TargetRPM)/s.TargetRPM > 0.015 {
				continue
			}
			if i > 0 && rec.Telemetry[i-1].SpindlePWM != nil && finite(*rec.Telemetry[i-1].SpindlePWM) {
				if math.Abs(*s.SpindlePWM-*rec.Telemetry[i-1].SpindlePWM) > 0.004 {
					continue
				}
			}
			obs.allSettledPWMs = append(obs.allSettledPWMs, *s.SpindlePWM)
			isFreeSpinAir := (s.WorkZ != nil && finite(*s.WorkZ) && *s.WorkZ > 0.5) || s.FeedMMMin <= 0
			if isFreeSpinAir {
				obs.airPWMs = append(obs.airPWMs, *s.SpindlePWM)
			}
			if s.BaselinePWM != nil && finite(*s.BaselinePWM) && *s.BaselinePWM > 0.02 && *s.BaselinePWM < recMaxPWM {
				obs.explicitBaselines = append(obs.explicitBaselines, *s.BaselinePWM)
			}
		}

		// Extract real cutting acoustic chatter peaks (ChatterIndex >= 20, RPM >= 3000),
		// rejecting low-frequency motor tones (< 800 Hz) and tooth-pass/spindle harmonics.
		for _, ac := range rec.Acoustics {
			if ac.ChatterIndex < 20.0 || !finite(ac.PeakChatterHz) || ac.PeakChatterHz < 800 || ac.PeakChatterHz > 10000 {
				continue
			}
			validCutting := len(rec.Telemetry) == 0
			sampleRPM := 0.0
			if len(rec.Telemetry) > 0 {
				bestIdx := -1
				var bestDist time.Duration
				for ti, t := range rec.Telemetry {
					if !ac.At.IsZero() && !t.At.IsZero() {
						d := t.At.Sub(ac.At)
						if d < 0 {
							d = -d
						}
						if bestIdx < 0 || d < bestDist {
							bestDist = d
							bestIdx = ti
						}
					} else if ac.LineNumber > 0 && t.LineNumber == ac.LineNumber {
						bestIdx = ti
						bestDist = 0
						break
					}
				}
				if bestIdx >= 0 && bestDist <= 2*time.Second {
					nt := rec.Telemetry[bestIdx]
					if nt.State == "Run" && nt.SpindleRPM >= 3000 {
						validCutting = true
						sampleRPM = nt.SpindleRPM
					}
				}
			}
			if validCutting && !isToothOrSpindleHarmonic(ac.PeakChatterHz, ac.ToothFreqHz, sampleRPM) {
				chatterSamples = append(chatterSamples, chatterObs{hz: ac.PeakChatterHz, index: ac.ChatterIndex})
			}
		}
	}

	// Extract torque slopes, temperatures, chatter fallback, and wear drift from PostRunReports.
	for _, rep := range reports {
		if rep.Summary.StartTempC > 0 {
			ambientTemps = append(ambientTemps, rep.Summary.StartTempC)
		}
		if rep.Summary.PeakTempC > peakTemp {
			peakTemp = rep.Summary.PeakTempC
		}
		basePWM := rep.Summary.BaselinePWM
		if basePWM <= 0.02 || basePWM >= fp.MaxSpindlePWM {
			basePWM = fp.ExpectedBasePWM(12000)
		}
		headroom := math.Max(0.05, fp.MaxSpindlePWM-basePWM)
		for _, op := range rep.Operations {
			isContinuationOp := op.PredictedPeakPowerW > 250.0 && op.MeasuredP95LoadPct < 25.0
			if !isContinuationOp {
				if op.EmpiricalLoadPctPerWatt > 0 && op.CutSimMatchedSamples >= 3 {
					slope := (op.EmpiricalLoadPctPerWatt / 100.0) * headroom
					if finite(slope) && slope >= 0.0002 && slope <= 0.006 {
						torqueSlopes = append(torqueSlopes, slope)
					}
				} else if op.MeasuredPeakDeltaPWM > 0.005 && op.PredictedPeakPowerW >= 15.0 {
					slope := op.MeasuredPeakDeltaPWM / op.PredictedPeakPowerW
					if finite(slope) && slope >= 0.0002 && slope <= 0.006 {
						torqueSlopes = append(torqueSlopes, slope)
					}
				}
			}
			if op.ToolSignature != "" {
				if !isContinuationOp && op.ImpliedKc11Scale > 0 {
					driftPct := (op.ImpliedKc11Scale - 1.0) * 100.0
					toolDrifts[op.ToolSignature] = append(toolDrifts[op.ToolSignature], driftPct)
				}
				if _, hasRecSec := toolSeconds[op.ToolSignature]; !hasRecSec && op.MatchedSamples > 0 {
					toolSeconds[op.ToolSignature] += float64(op.MatchedSamples) * 0.5
				}
			}
			if len(chatterSamples) == 0 && op.MeasuredPeakChatterIndex >= 20.0 && op.DominantChatterHz >= 800 && op.DominantChatterHz <= 10000 {
				chatterSamples = append(chatterSamples, chatterObs{hz: op.DominantChatterHz, index: op.MeasuredPeakChatterIndex})
			}
		}
		_ = reportByJob
	}

	// Update counts.
	addedRecordings := len(recordings)
	if addedRecordings == 0 && len(reports) > 0 {
		addedRecordings = len(reports)
	}
	fp.RecordingCount += addedRecordings
	fp.SampleCount += newSamples

	// Merge no-load PWM bands smoothly with existing curve.
	if len(pwmBands) > 0 {
		bandMap := make(map[int]RPMPoint, len(fp.NoLoadPWMCurve)+len(pwmBands))
		for _, pt := range fp.NoLoadPWMCurve {
			// Retain existing real-sample points; default seeded points (Samples == 0)
			// remain only for bands not yet observed so interpolation stays continuous.
			bandMap[pt.RPM] = pt
		}
		for rpm, obs := range pwmBands {
			var estPWM float64
			var n int
			if len(obs.airPWMs) >= 5 {
				sort.Float64s(obs.airPWMs)
				estPWM = percentile(obs.airPWMs, 0.50)
				n = len(obs.airPWMs)
			} else if len(obs.allSettledPWMs) > 0 {
				sort.Float64s(obs.allSettledPWMs)
				p15 := percentile(obs.allSettledPWMs, 0.15)
				useExplicit := false
				if len(obs.explicitBaselines) > 0 {
					sort.Float64s(obs.explicitBaselines)
					medBase := percentile(obs.explicitBaselines, 0.50)
					// Reject legacy explicit baselines poisoned by a spin-up PID braking trough.
					poisonedByRingdown := obs.hasUnsettledMin && obs.unsettledMinPWM <= medBase+0.003 && p15 > medBase+0.008
					if !poisonedByRingdown {
						estPWM = medBase
						n = len(obs.explicitBaselines)
						useExplicit = true
					}
				}
				if !useExplicit {
					estPWM = p15
					n = len(obs.allSettledPWMs)
				}
			} else {
				continue
			}
			estPWM = clampFloat(estPWM, 0.05, fp.MaxSpindlePWM-0.05)
			if prev, exists := bandMap[rpm]; exists && prev.Samples > 0 {
				total := prev.Samples + n
				blended := (prev.BasePWM*float64(prev.Samples) + estPWM*float64(n)) / float64(total)
				bandMap[rpm] = RPMPoint{
					RPM:     rpm,
					BasePWM: math.Round(blended*10000) / 10000,
					Samples: total,
				}
			} else {
				bandMap[rpm] = RPMPoint{
					RPM:     rpm,
					BasePWM: math.Round(estPWM*10000) / 10000,
					Samples: n,
				}
			}
		}
		merged := make([]RPMPoint, 0, len(bandMap))
		for _, pt := range bandMap {
			merged = append(merged, pt)
		}
		sort.Slice(merged, func(i, j int) bool { return merged[i].RPM < merged[j].RPM })
		fp.NoLoadPWMCurve = merged
	}

	// Update empirical torque slope.
	if len(torqueSlopes) > 0 {
		sort.Float64s(torqueSlopes)
		medSlope := clampFloat(percentile(torqueSlopes, 0.50), 0.00015, 0.0040)
		if hadExisting && existing.RecordingCount > 0 {
			fp.TorqueSlopePWMPerW = math.Round((fp.TorqueSlopePWMPerW*0.65+medSlope*0.35)*1000000) / 1000000
		} else {
			fp.TorqueSlopePWMPerW = math.Round(medSlope*1000000) / 1000000
		}
	}

	// Update thermal telemetry stats.
	if peakTemp > fp.ObservedPeakTempC {
		fp.ObservedPeakTempC = math.Round(peakTemp*10) / 10
	}
	if len(ambientTemps) > 0 {
		sort.Float64s(ambientTemps)
		medAmbient := percentile(ambientTemps, 0.25)
		if hadExisting && existing.RecordingCount > 0 {
			fp.AmbientTempC = math.Round((fp.AmbientTempC*0.7+medAmbient*0.3)*10) / 10
		} else {
			fp.AmbientTempC = math.Round(medAmbient*10) / 10
		}
	}

	// Cluster observed acoustic chatter peaks into StructuralModes and blend with existing modes.
	if len(chatterSamples) > 0 {
		sort.Slice(chatterSamples, func(i, j int) bool { return chatterSamples[i].hz < chatterSamples[j].hz })
		type cluster struct {
			sumWeightedHz float64
			sumWeight     float64
			sumIndex      float64
			count         int
		}
		var clusters []cluster
		for _, obs := range chatterSamples {
			placed := false
			for i := range clusters {
				center := clusters[i].sumWeightedHz / clusters[i].sumWeight
				if math.Abs(obs.hz-center) <= chatterClusterToleranceHz {
					w := math.Max(1.0, obs.index/25.0)
					clusters[i].sumWeightedHz += obs.hz * w
					clusters[i].sumWeight += w
					clusters[i].sumIndex += obs.index
					clusters[i].count++
					placed = true
					break
				}
			}
			if !placed {
				w := math.Max(1.0, obs.index/25.0)
				clusters = append(clusters, cluster{
					sumWeightedHz: obs.hz * w,
					sumWeight:     w,
					sumIndex:      obs.index,
					count:         1,
				})
			}
		}

		// Check whether existing modes were only unconfirmed defaults (all Observations == 0).
		hasRealExistingModes := false
		for _, m := range fp.StructuralModes {
			if m.Observations > 0 {
				hasRealExistingModes = true
				break
			}
		}
		var modes []StructuralMode
		if hasRealExistingModes {
			modes = append(modes, fp.StructuralModes...)
		}
		for _, cl := range clusters {
			freq := cl.sumWeightedHz / cl.sumWeight
			avgIdx := cl.sumIndex / float64(cl.count)
			// Stronger chatter index indicates a more lightly damped, flexible resonance.
			estDamping := clampFloat(0.052-0.00025*avgIdx, 0.022, 0.055)
			estStiffness := clampFloat(1200.0+0.35*freq-4.5*avgIdx, 900.0, 4500.0)
			merged := false
			for i := range modes {
				if math.Abs(modes[i].FreqHz-freq) <= chatterClusterToleranceHz {
					prevObs := modes[i].Observations
					tot := prevObs + cl.count
					modes[i].FreqHz = math.Round(((modes[i].FreqHz*float64(prevObs)+freq*float64(cl.count))/float64(tot))*10) / 10
					modes[i].DampingRatio = math.Round(((modes[i].DampingRatio*float64(prevObs)+estDamping*float64(cl.count))/float64(tot))*10000) / 10000
					modes[i].StiffnessNPerMM = math.Round(((modes[i].StiffnessNPerMM*float64(prevObs)+estStiffness*float64(cl.count))/float64(tot))*10) / 10
					modes[i].Observations = tot
					modes[i].Confidence = math.Round(math.Min(0.95, 0.30+0.65*(1.0-math.Exp(-float64(tot)/12.0)))*100) / 100
					merged = true
					break
				}
			}
			if !merged {
				conf := math.Round(math.Min(0.95, 0.30+0.65*(1.0-math.Exp(-float64(cl.count)/12.0)))*100) / 100
				modes = append(modes, StructuralMode{
					FreqHz:          math.Round(freq*10) / 10,
					DampingRatio:    math.Round(estDamping*10000) / 10000,
					StiffnessNPerMM: math.Round(estStiffness*10) / 10,
					Confidence:      conf,
					Observations:    cl.count,
				})
			}
		}
		if len(modes) > maxStructuralModes {
			sort.Slice(modes, func(i, j int) bool { return modes[i].Observations > modes[j].Observations })
			modes = modes[:maxStructuralModes]
		}
		sort.Slice(modes, func(i, j int) bool { return modes[i].FreqHz < modes[j].FreqHz })
		fp.StructuralModes = modes
	}

	// Update per-tool wear tracking.
	allSigs := map[string]struct{}{}
	for sig := range toolSeconds {
		allSigs[sig] = struct{}{}
	}
	for sig := range toolDrifts {
		allSigs[sig] = struct{}{}
	}
	for sig := range allSigs {
		st := fp.ToolWear[sig]
		st.ToolSignature = sig
		st.CuttingSeconds = math.Round((st.CuttingSeconds+toolSeconds[sig])*10) / 10
		if drifts := toolDrifts[sig]; len(drifts) > 0 {
			sort.Float64s(drifts)
			medDrift := percentile(drifts, 0.50)
			if st.WearFactor > 1.0 || st.AvgLoadDriftPct != 0 {
				st.AvgLoadDriftPct = math.Round((st.AvgLoadDriftPct*0.65+medDrift*0.35)*10) / 10
			} else {
				st.AvgLoadDriftPct = math.Round(medDrift*10) / 10
			}
		}
		driftTerm := math.Max(0, st.AvgLoadDriftPct/100.0) * 0.5
		timeTerm := (st.CuttingSeconds / 36000.0) * 0.15 // +15% wear factor over 10 cutting hours
		st.WearFactor = math.Round(clampFloat(1.0+driftTerm+timeTerm, 1.0, 2.0)*1000) / 1000
		fp.ToolWear[sig] = st
	}

	return fp
}

// StabilityLobePoint describes the chatter stability boundary at one candidate spindle RPM.
type StabilityLobePoint struct {
	RPM            float64 `json:"rpm"`
	MaxStableDOCMM float64 `json:"max_stable_doc_mm"`
	Stable         bool    `json:"stable"`
	DominantModeHz float64 `json:"dominant_mode_hz"`
	LobeNumber     int     `json:"lobe_number"`
}

// StabilityLobeReport summarizes analytical regenerative chatter lobes across an RPM range.
type StabilityLobeReport struct {
	ToolSignature    string               `json:"tool_signature"`
	Material         string               `json:"material"`
	StickoutMM       float64              `json:"stickout_mm"`
	RPMMin           float64              `json:"rpm_min"`
	RPMMax           float64              `json:"rpm_max"`
	StepRPM          float64              `json:"step_rpm"`
	TargetDOCMM      float64              `json:"target_doc_mm"`
	RecommendedRPM   float64              `json:"recommended_rpm"`
	RecommendedDOCMM float64              `json:"recommended_doc_mm"`
	Advice           string               `json:"advice"`
	Points           []StabilityLobePoint `json:"points"`
}

// ComputeStabilityLobes evaluates analytical regenerative chatter stability lobes
// (Altintas / Tlusty boundary b_lim = -1 / (2 * K_t * N_t * Re[G(w)])) across
// fp.StructuralModes coupled with the cutter's cantilever stiffness (D^4 / L^3).
func ComputeStabilityLobes(fp MachineFingerprint, tool CutTool, material string, rpmMin, rpmMax, stepRPM float64) StabilityLobeReport {
	return ComputeStabilityLobesWithCalibrations(fp, tool, material, rpmMin, rpmMax, stepRPM, nil)
}

// ComputeStabilityLobesWithCalibrations evaluates stability lobes while folding in
// the matched tool CuttingCalibration: scaling K_t by learned Kc11Scale, merging
// exact-tool AvoidChatterHz resonances into the modal set (when not already covered
// within ±45 Hz by a machine structural mode), and steering RecommendedRPM clear of
// ±8% tooth-passing harmonic bands around AvoidChatterHz so Pareto RPM tuning stays
// consistent with OptimizeGCodeFeeds advisories.
func ComputeStabilityLobesWithCalibrations(fp MachineFingerprint, tool CutTool, material string, rpmMin, rpmMax, stepRPM float64, cals []CuttingCalibration) StabilityLobeReport {
	normFP := normalizeMachineFingerprint(fp)
	normTool, err := normalizeCutTool(tool, true)
	if err != nil {
		normTool = defaultFallbackTool()
	}
	mat, err := resolveMaterial(material)
	if err != nil {
		mat = carveraAirMaterialLimits["aluminum_6061"]
	}

	if !finite(rpmMin) || rpmMin <= 0 {
		rpmMin = defaultLobeRPMMin
	}
	if !finite(rpmMax) || rpmMax <= 0 {
		rpmMax = defaultLobeRPMMax
	}
	if rpmMax < rpmMin {
		rpmMin, rpmMax = rpmMax, rpmMin
	}
	if !finite(stepRPM) || stepRPM <= 0 {
		stepRPM = defaultLobeStepRPM
	}
	if stepRPM < 25 {
		stepRPM = 25
	}
	if (rpmMax-rpmMin)/stepRPM > float64(maxLobeGridPoints-1) {
		stepRPM = (rpmMax - rpmMin) / float64(maxLobeGridPoints-1)
	}

	stickout := effectiveToolStickoutMM(normTool)
	flutes := maxInt(normTool.Flutes, 1)
	sig := ToolSignature(normTool)

	cal, hasCal := ResolveToolCalibration(mat.Name, normTool, cals)
	kc11Scale := 1.0
	if hasCal && finite(cal.Kc11Scale) && cal.Kc11Scale > 0 {
		kc11Scale = clampFloat(cal.Kc11Scale, minCalibrationKc11Scale, maxCalibrationKc11Scale)
	}

	// Merge exact-tool AvoidChatterHz into the evaluated modal set if not already
	// covered by a machine structural mode within ±45 Hz.
	modes := append([]StructuralMode(nil), normFP.StructuralModes...)
	var avoidHz []float64
	if hasCal && len(cal.AvoidChatterHz) > 0 {
		for _, hz := range cal.AvoidChatterHz {
			if !finite(hz) || hz < 300 || hz > 10000 {
				continue
			}
			avoidHz = append(avoidHz, hz)
			covered := false
			for _, m := range modes {
				if math.Abs(m.FreqHz-hz) <= 45.0 {
					covered = true
					break
				}
			}
			if !covered {
				modes = append(modes, StructuralMode{
					FreqHz:          math.Round(hz*10) / 10,
					DampingRatio:    0.042,
					StiffnessNPerMM: clampFloat(1100.0+(hz-800.0)*0.45, 1100.0, 2600.0),
					Confidence:      0.90,
					Observations:    10,
				})
			}
		}
	}

	// Tool cantilever stiffness k_tool = 3 * E * I / L^3 [N/mm], scaling with D^4 / L^3.
	coreDia := fluteCoreDiameterRatio * normTool.DiameterMM
	inertia := math.Pi * coreDia * coreDia * coreDia * coreDia / 64.0
	modulus := toolYoungsModulusMPa(normTool)
	kTool := (3.0 * modulus * inertia) / (stickout * stickout * stickout)
	if kTool < 10.0 {
		kTool = 10.0
	}

	// Radial cutting stiffness coefficient K_r (~0.30 * Kc1.1 * kc11Scale for 30-50% radial immersion milling)
	// scaled by empirical tool wear factor if known.
	wearFactor := 1.0
	if ws, ok := normFP.ToolWear[sig]; ok && ws.WearFactor > 1.0 {
		wearFactor = ws.WearFactor
	}
	// Effective oriented radial cutting stiffness [N/mm^2].
	directionalFactor := 0.25
	ktEffective := mat.Kc11MPa * kc11Scale * 0.30 * wearFactor

	// Build RPM grid.
	var rpms []float64
	for r := rpmMin; r <= rpmMax+1e-6; r += stepRPM {
		rpms = append(rpms, math.Round(r))
		if len(rpms) >= maxLobeGridPoints {
			break
		}
	}
	if len(rpms) == 0 {
		rpms = []float64{rpmMin}
	}

	maxCapDOC := math.Max(normTool.FluteLengthMM, 12.0)
	if maxCapDOC <= 0 {
		maxCapDOC = 12.0
	}

	// Initialize stability boundary at upper cap; each (mode, lobe k) takes the minimum.
	points := make([]StabilityLobePoint, len(rpms))
	for i, r := range rpms {
		points[i] = StabilityLobePoint{
			RPM:            r,
			MaxStableDOCMM: maxCapDOC,
			DominantModeHz: modes[0].FreqHz,
			LobeNumber:     0,
		}
	}

	// Precompute dense chatter frequency ratios r = w_c / w_eff > 1.0 where Re[G] < 0.
	const freqSamples = 220
	freqRatios := make([]float64, freqSamples)
	for i := 0; i < freqSamples; i++ {
		// Log-clustered near 1.0 where phase swings fastest across lobes.
		t := float64(i) / float64(freqSamples-1)
		freqRatios[i] = 1.001 + 0.55*(t*t)
	}

	type lobeSample struct {
		rpm  float64
		blim float64
	}

	for _, mode := range modes {
		// Series combination of machine structural stiffness and cutter cantilever stiffness.
		kEff := (mode.StiffnessNPerMM * kTool) / (mode.StiffnessNPerMM + kTool)
		// Tool compliance shifts effective modal frequency slightly downward.
		freqScale := clampFloat(math.Sqrt(kEff/mode.StiffnessNPerMM), 0.72, 1.0)
		fEff := mode.FreqHz * freqScale
		// Add process damping (~0.035) typical of small-diameter aluminum endmills.
		zeta := clampFloat(mode.DampingRatio+0.035, 0.03, 0.25)

		// Precompute b_lim(r) and phase fraction eps/(2*pi) for each chatter frequency ratio.
		blims := make([]float64, freqSamples)
		phaseCycles := make([]float64, freqSamples)
		chatterFreqs := make([]float64, freqSamples)
		for idx, r := range freqRatios {
			oneMinusR2 := 1.0 - r*r // negative for r > 1
			twoZetaR := 2.0 * zeta * r
			denom := kEff * (oneMinusR2*oneMinusR2 + twoZetaR*twoZetaR)
			reG := oneMinusR2 / denom
			imG := -twoZetaR / denom
			if reG >= -1e-12 {
				blims[idx] = maxCapDOC
				phaseCycles[idx] = 1.0
			} else {
				b := -1.0 / (2.0 * ktEffective * float64(flutes) * directionalFactor * reG)
				blims[idx] = clampFloat(b, 0.02, maxCapDOC)
				// Phase shift between consecutive teeth: eps = pi + 2*atan(Im[G]/Re[G]) in (pi, 2*pi).
				eps := math.Pi + 2.0*math.Atan(imG/reG)
				phaseCycles[idx] = eps / (2.0 * math.Pi)
			}
			chatterFreqs[idx] = r * fEff
		}

		// Determine required lobe numbers k to span [rpmMin, rpmMax].
		maxK := int(math.Ceil((60.0*1.55*fEff)/(float64(flutes)*math.Max(rpmMin, 500.0)))) + 2
		if maxK > 80 {
			maxK = 80
		}
		branch := make([]lobeSample, freqSamples)
		for k := 0; k <= maxK; k++ {
			for idx := 0; idx < freqSamples; idx++ {
				rpmVal := (60.0 * chatterFreqs[idx]) / (float64(flutes) * (float64(k) + phaseCycles[idx]))
				branch[idx] = lobeSample{rpm: rpmVal, blim: blims[idx]}
			}
			// Interpolate this lobe branch at every target RPM grid point.
			for j := 0; j < freqSamples-1; j++ {
				a, b := branch[j], branch[j+1]
				loRPM, hiRPM := a.rpm, b.rpm
				loB, hiB := a.blim, b.blim
				if loRPM > hiRPM {
					loRPM, hiRPM = hiRPM, loRPM
					loB, hiB = hiB, loB
				}
				if hiRPM < rpmMin || loRPM > rpmMax || hiRPM-loRPM < 1e-6 {
					continue
				}
				for pi, targetRPM := range rpms {
					if targetRPM < loRPM || targetRPM > hiRPM {
						continue
					}
					frac := (targetRPM - loRPM) / (hiRPM - loRPM)
					interpB := loB*(1-frac) + hiB*frac
					if interpB < points[pi].MaxStableDOCMM {
						points[pi].MaxStableDOCMM = interpB
						points[pi].DominantModeHz = math.Round(mode.FreqHz*10) / 10
						points[pi].LobeNumber = k
					}
				}
			}
		}
	}

	targetDOC := math.Min(mat.MaxDepthMM, math.Max(0.4, 0.35*normTool.DiameterMM))
	bestIdx := 0
	bestScore := -1.0
	var refDOC float64
	var refRPM float64
	bestRefDist := math.Inf(1)

	rpmExcitesAvoidHz := func(rpm float64) bool {
		if len(avoidHz) == 0 || rpm <= 0 {
			return false
		}
		toothHz := rpm * float64(flutes) / 60.0
		if toothHz <= 0 {
			return false
		}
		for _, hz := range avoidHz {
			harm := math.Round(hz / toothHz)
			if harm < 1 {
				harm = 1
			}
			if math.Abs(hz-harm*toothHz)/hz <= 0.08 {
				return true
			}
		}
		return false
	}

	for i := range points {
		points[i].MaxStableDOCMM = math.Round(points[i].MaxStableDOCMM*1000) / 1000
		points[i].Stable = points[i].MaxStableDOCMM >= targetDOC

		// Prefer highest stable DOC, giving a tiny tie-breaker preference for >= 7000 RPM,
		// and penalizing RPMs whose tooth-passing harmonics fall inside any learned
		// AvoidChatterHz ±8% band so RecommendedRPM stays consistent with OptimizeGCodeFeeds.
		score := points[i].MaxStableDOCMM
		if points[i].RPM >= 7000 {
			score *= 1.02
		}
		if rpmExcitesAvoidHz(points[i].RPM) {
			score *= 0.45
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
		// Track a reference operating speed near 12,000 RPM for human-readable comparison.
		if d := math.Abs(points[i].RPM - 12000.0); d < bestRefDist {
			bestRefDist = d
			refDOC = points[i].MaxStableDOCMM
			refRPM = points[i].RPM
		}
	}

	best := points[bestIdx]
	recDOC := math.Round(math.Min(mat.MaxDepthMM*1.5, best.MaxStableDOCMM*0.80)*100) / 100
	toolTag := "Tool"
	if normTool.Number > 0 {
		toolTag = fmt.Sprintf("T%d", normTool.Number)
	}

	var advice string
	if refDOC > 0 && math.Abs(best.RPM-refRPM) >= stepRPM && best.MaxStableDOCMM > refDOC*1.12 {
		ratio := best.MaxStableDOCMM / refDOC
		advice = fmt.Sprintf("%s @ %.0fmm stickout: %.0f RPM sits in a stability sweet spot (%.1fx higher stable DOC than %.0f RPM; up to %.2f mm stable DOC)",
			toolTag, stickout, best.RPM, ratio, refRPM, best.MaxStableDOCMM)
	} else {
		advice = fmt.Sprintf("%s @ %.0fmm stickout: %.0f RPM offers the strongest chatter margin (up to %.2f mm stable DOC, recommended %.2f mm)",
			toolTag, stickout, best.RPM, best.MaxStableDOCMM, recDOC)
	}

	return StabilityLobeReport{
		ToolSignature:    sig,
		Material:         mat.Name,
		StickoutMM:       math.Round(stickout*10) / 10,
		RPMMin:           rpmMin,
		RPMMax:           rpmMax,
		StepRPM:          stepRPM,
		TargetDOCMM:      math.Round(targetDOC*100) / 100,
		RecommendedRPM:   best.RPM,
		RecommendedDOCMM: recDOC,
		Advice:           advice,
		Points:           points,
	}
}

// VirtualFAIFeature specifies one blueprint dimension to evaluate via Virtual CMM / Monte Carlo FAI.
type VirtualFAIFeature struct {
	Name             string  `json:"name"`
	Kind             string  `json:"kind"` // "bore", "boss", "slot", "height", "wall"
	NominalMM        float64 `json:"nominal_mm"`
	TolerancePlusMM  float64 `json:"tolerance_plus_mm"`
	ToleranceMinusMM float64 `json:"tolerance_minus_mm"`
	Position         Vec3    `json:"position_mm"` // G54 work coordinates
	Op2Flip          bool    `json:"op2_flip,omitempty"`
}

// VirtualFAIFeatureResult reports the Monte Carlo tolerance distribution and dominant error contributor for one feature.
type VirtualFAIFeatureResult struct {
	Name                string  `json:"name"`
	Kind                string  `json:"kind"`
	NominalMM           float64 `json:"nominal_mm"`
	TolerancePlusMM     float64 `json:"tolerance_plus_mm"`
	ToleranceMinusMM    float64 `json:"tolerance_minus_mm"`
	PredictedMeanMM     float64 `json:"predicted_mean_mm"`
	PredictedStdMM      float64 `json:"predicted_std_mm"`
	CI95LowMM           float64 `json:"ci95_low_mm"`
	CI95HighMM          float64 `json:"ci95_high_mm"`
	PassProbabilityPct  float64 `json:"pass_probability_pct"`
	Cpk                 float64 `json:"cpk"`
	DominantErrorSource string  `json:"dominant_error_source"` // "deflection" | "runout" | "backlash" | "probe_datum" | "thermal"
	LocalDeflectionMM   float64 `json:"local_deflection_mm"`
	LocalForceN         float64 `json:"local_force_n"`
	LocalEngagementDeg  float64 `json:"local_engagement_deg"`
}

// VirtualFAIReport holds the predicted First-Article Inspection (FAI) capability report.
type VirtualFAIReport struct {
	Trials                    int                       `json:"trials"`
	Material                  string                    `json:"material"`
	OverallPassProbabilityPct float64                   `json:"overall_pass_probability_pct"`
	Features                  []VirtualFAIFeatureResult `json:"features"`
	Summary                   string                    `json:"summary"`
}

func pointToSegmentDist3D(p, a, b Vec3) float64 {
	abx, aby, abz := b[0]-a[0], b[1]-a[1], b[2]-a[2]
	apx, apy, apz := p[0]-a[0], p[1]-a[1], p[2]-a[2]
	abLenSq := abx*abx + aby*aby + abz*abz
	t := 0.0
	if abLenSq > 1e-12 {
		t = clampFloat((apx*abx+apy*aby+apz*abz)/abLenSq, 0.0, 1.0)
	}
	cx := a[0] + t*abx
	cy := a[1] + t*aby
	cz := a[2] + t*abz
	dx, dy, dz := p[0]-cx, p[1]-cy, p[2]-cz
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// PredictVirtualFAI runs CutSim once to gather local cutting deflection, force, and engagement
// around each blueprint feature, then runs deterministic-seed Monte Carlo error propagation
// combining deflection, spindle runout, axis backlash, thermal Z drift, and probing/flip datum error.
func PredictVirtualFAI(setup Setup, program []byte, opts CutSimOptions, fp MachineFingerprint, features []VirtualFAIFeature, trials int) (VirtualFAIReport, error) {
	if len(features) == 0 {
		return VirtualFAIReport{}, errors.New("at least one virtual FAI feature is required")
	}
	if trials <= 0 {
		trials = defaultFAITrials
	}
	if trials < minFAITrials {
		trials = minFAITrials
	} else if trials > maxFAITrials {
		trials = maxFAITrials
	}

	normFP := normalizeMachineFingerprint(fp)

	simOpts := opts
	simOpts.MaxSnapshots = 0
	simOpts.AllMoveStats = true
	sim, err := SimulateCut(setup, program, simOpts)
	if err != nil {
		return VirtualFAIReport{}, err
	}

	// Collect cutting moves for spatial matching.
	cuttingMoves := make([]MoveCutStat, 0, len(sim.MoveStats))
	for _, st := range sim.MoveStats {
		if st.Motion != "G0" && (st.RemovedVolumeMM3 > 0 || st.CuttingForceN > 0 || st.DeflectionMM > 0) {
			cuttingMoves = append(cuttingMoves, st)
		}
	}

	// Estimate thermal growth over the cut from fingerprint peak/ambient temperature.
	tempRiseC := 8.0
	if normFP.ObservedPeakTempC > normFP.AmbientTempC+0.5 {
		tempRiseC = normFP.ObservedPeakTempC - normFP.AmbientTempC
	}
	thermalDriftMM := (normFP.ThermalDriftUMPerC * tempRiseC) / 1000.0

	rng := rand.New(rand.NewSource(42))
	allPassed := make([]bool, trials)
	for i := range allPassed {
		allPassed[i] = true
	}

	results := make([]VirtualFAIFeatureResult, 0, len(features))
	for _, feat := range features {
		kind := strings.ToLower(strings.TrimSpace(feat.Kind))
		switch kind {
		case "bore", "boss", "slot", "height", "wall":
		default:
			return VirtualFAIReport{}, fmt.Errorf("feature %q: unsupported kind %q (supported: bore, boss, slot, height, wall)", feat.Name, feat.Kind)
		}
		tolPlus := math.Abs(feat.TolerancePlusMM)
		tolMinus := math.Abs(feat.ToleranceMinusMM)
		if tolPlus <= 0 && tolMinus <= 0 {
			return VirtualFAIReport{}, fmt.Errorf("feature %q: tolerance must be positive", feat.Name)
		}
		if tolPlus <= 0 {
			tolPlus = tolMinus
		}
		if tolMinus <= 0 {
			tolMinus = tolPlus
		}

		// Locate local cutting moves near the feature (converting G54 work position to plate frame).
		featPlate := setup.WorkOrigin.Apply(feat.Position)
		searchRadius := math.Max(feat.NominalMM*0.65+4.0, 10.0)
		type scoredMove struct {
			dist float64
			st   MoveCutStat
		}
		var nearby []scoredMove
		var allScored []scoredMove
		for _, st := range cuttingMoves {
			d := pointToSegmentDist3D(featPlate, st.StartPlate, st.EndPlate)
			sm := scoredMove{dist: d, st: st}
			allScored = append(allScored, sm)
			if d <= searchRadius {
				nearby = append(nearby, sm)
			}
		}
		if len(nearby) == 0 && len(allScored) > 0 {
			sort.Slice(allScored, func(i, j int) bool { return allScored[i].dist < allScored[j].dist })
			limit := 5
			if len(allScored) < limit {
				limit = len(allScored)
			}
			nearby = allScored[:limit]
		}

		var localDefl, localForce, localEng float64
		if len(nearby) > 0 {
			// Use 75th percentile of local cutting moves so local engagement determines bias realistically.
			defls := make([]float64, len(nearby))
			forces := make([]float64, len(nearby))
			engs := make([]float64, len(nearby))
			for i, sm := range nearby {
				defls[i] = sm.st.DeflectionMM
				forces[i] = sm.st.CuttingForceN
				engs[i] = sm.st.EngagementAngleDeg
			}
			sort.Float64s(defls)
			sort.Float64s(forces)
			sort.Float64s(engs)
			localDefl = percentile(defls, 0.75)
			localForce = percentile(forces, 0.75)
			localEng = percentile(engs, 0.75)
		}

		// Configure mean bias and 1-sigma random scatter per physical error source.
		var (
			deflMean, deflStd       float64
			runoutMean, runoutStd   float64
			backlashStd             float64
			probeDatumStd           float64
			thermalMean, thermalStd float64
		)
		xyBacklash := 0.5 * math.Hypot(normFP.AxisBacklashMM[0], normFP.AxisBacklashMM[1])
		zBacklash := 0.5 * normFP.AxisBacklashMM[2]
		op2BoreCenterFlipStd := 0.018 // typical Op 2 bore-center flip registration uncertainty (mm)

		switch kind {
		case "bore":
			deflMean = -2.0 * localDefl
			deflStd = 0.25 * math.Abs(deflMean)
			runoutMean = 0.70 * normFP.SpindleRunoutMM
			runoutStd = 0.30 * normFP.SpindleRunoutMM
			backlashStd = xyBacklash
			probeDatumStd = 0.20 * normFP.ProbeRepeatabilityMM
			if feat.Op2Flip {
				probeDatumStd = math.Hypot(normFP.ProbeRepeatabilityMM, op2BoreCenterFlipStd)
			}
			thermalMean = 0.0
			thermalStd = 0.15 * thermalDriftMM
		case "boss":
			deflMean = 2.0 * localDefl
			deflStd = 0.25 * math.Abs(deflMean)
			runoutMean = -0.70 * normFP.SpindleRunoutMM
			runoutStd = 0.30 * normFP.SpindleRunoutMM
			backlashStd = xyBacklash
			probeDatumStd = 0.20 * normFP.ProbeRepeatabilityMM
			if feat.Op2Flip {
				probeDatumStd = math.Hypot(normFP.ProbeRepeatabilityMM, op2BoreCenterFlipStd)
			}
			thermalMean = 0.0
			thermalStd = 0.15 * thermalDriftMM
		case "slot":
			deflMean = -1.0 * localDefl
			deflStd = 0.30 * math.Abs(deflMean)
			runoutMean = 0.70 * normFP.SpindleRunoutMM
			runoutStd = 0.30 * normFP.SpindleRunoutMM
			backlashStd = xyBacklash
			probeDatumStd = 0.25 * normFP.ProbeRepeatabilityMM
			if feat.Op2Flip {
				probeDatumStd = math.Hypot(normFP.ProbeRepeatabilityMM, op2BoreCenterFlipStd)
			}
			thermalMean = 0.0
			thermalStd = 0.15 * thermalDriftMM
		case "wall":
			deflMean = 1.0 * localDefl
			deflStd = 0.25 * math.Abs(deflMean)
			runoutMean = -0.50 * normFP.SpindleRunoutMM
			runoutStd = 0.25 * normFP.SpindleRunoutMM
			backlashStd = xyBacklash
			probeDatumStd = 0.30 * normFP.ProbeRepeatabilityMM
			if feat.Op2Flip {
				probeDatumStd = math.Hypot(normFP.ProbeRepeatabilityMM, op2BoreCenterFlipStd)
			}
			thermalMean = 0.0
			thermalStd = 0.15 * thermalDriftMM
		case "height":
			// Axial (Z) shank stiffness EA/L is orders of magnitude higher than cantilever bending.
			deflMean = 0.03 * localDefl
			deflStd = 0.02 * localDefl
			runoutMean = 0.0
			runoutStd = 0.05 * normFP.SpindleRunoutMM
			backlashStd = zBacklash
			probeDatumStd = math.Hypot(normFP.ProbeRepeatabilityMM, normFP.CollarTLORepeatabilityMM)
			if feat.Op2Flip {
				probeDatumStd = math.Hypot(probeDatumStd, 0.015)
			}
			thermalMean = -0.60 * thermalDriftMM
			thermalStd = 0.40 * thermalDriftMM
		}

		// Run deterministic Monte Carlo trials.
		usl := feat.NominalMM + tolPlus
		lsl := feat.NominalMM - tolMinus
		samples := make([]float64, trials)
		var sumVal float64
		var sumSqDefl, sumSqRunout, sumSqBacklash, sumSqProbe, sumSqThermal float64
		passCount := 0

		for ti := 0; ti < trials; ti++ {
			eDefl := deflMean + rng.NormFloat64()*deflStd
			eRunout := runoutMean + rng.NormFloat64()*runoutStd
			eBacklash := rng.NormFloat64() * backlashStd
			eProbe := rng.NormFloat64() * probeDatumStd
			eThermal := thermalMean + rng.NormFloat64()*thermalStd

			sumSqDefl += eDefl * eDefl
			sumSqRunout += eRunout * eRunout
			sumSqBacklash += eBacklash * eBacklash
			sumSqProbe += eProbe * eProbe
			sumSqThermal += eThermal * eThermal

			val := feat.NominalMM + eDefl + eRunout + eBacklash + eProbe + eThermal
			samples[ti] = val
			sumVal += val
			if val >= lsl && val <= usl {
				passCount++
			} else {
				allPassed[ti] = false
			}
		}

		mean := sumVal / float64(trials)
		var varSum float64
		for _, v := range samples {
			d := v - mean
			varSum += d * d
		}
		std := math.Sqrt(varSum / float64(maxInt(trials-1, 1)))
		sort.Float64s(samples)
		ciLow := percentile(samples, 0.025)
		ciHigh := percentile(samples, 0.975)

		var cpk float64
		if std > 1e-9 {
			cpk = math.Min((usl-mean)/(3.0*std), (mean-lsl)/(3.0*std))
		} else if mean >= lsl && mean <= usl {
			cpk = 9.99
		} else {
			cpk = -9.99
		}

		// Identify dominant error source by largest mean-square contribution.
		sources := []struct {
			name string
			ms   float64
		}{
			{"deflection", sumSqDefl},
			{"runout", sumSqRunout},
			{"backlash", sumSqBacklash},
			{"probe_datum", sumSqProbe},
			{"thermal", sumSqThermal},
		}
		domSource := sources[0].name
		domMS := sources[0].ms
		for _, src := range sources[1:] {
			if src.ms > domMS {
				domMS = src.ms
				domSource = src.name
			}
		}

		passPct := (float64(passCount) / float64(trials)) * 100.0
		results = append(results, VirtualFAIFeatureResult{
			Name:                feat.Name,
			Kind:                kind,
			NominalMM:           feat.NominalMM,
			TolerancePlusMM:     tolPlus,
			ToleranceMinusMM:    tolMinus,
			PredictedMeanMM:     math.Round(mean*10000) / 10000,
			PredictedStdMM:      math.Round(std*10000) / 10000,
			CI95LowMM:           math.Round(ciLow*10000) / 10000,
			CI95HighMM:          math.Round(ciHigh*10000) / 10000,
			PassProbabilityPct:  math.Round(passPct*10) / 10,
			Cpk:                 math.Round(cpk*100) / 100,
			DominantErrorSource: domSource,
			LocalDeflectionMM:   math.Round(localDefl*10000) / 10000,
			LocalForceN:         math.Round(localForce*10) / 10,
			LocalEngagementDeg:  math.Round(localEng*10) / 10,
		})
	}

	jointPass := 0
	for _, ok := range allPassed {
		if ok {
			jointPass++
		}
	}
	overallPct := math.Round((float64(jointPass)/float64(trials))*1000) / 10

	weakest := results[0]
	for _, r := range results[1:] {
		if r.PassProbabilityPct < weakest.PassProbabilityPct {
			weakest = r
		}
	}
	summary := fmt.Sprintf("Virtual FAI (%d Monte Carlo trials): %.1f%% overall pass rate across %d feature(s); tightest feature is %q (%.1f%% pass, Cpk %.2f, dominant error: %s).",
		trials, overallPct, len(results), weakest.Name, weakest.PassProbabilityPct, weakest.Cpk, weakest.DominantErrorSource)

	return VirtualFAIReport{
		Trials:                    trials,
		Material:                  sim.Material,
		OverallPassProbabilityPct: overallPct,
		Features:                  results,
		Summary:                   summary,
	}, nil
}
