package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cncdeck/workspace"
)

const (
	watchdogPolicySettingKey     = "watchdog_policy"
	telemetryRecordKind          = "telemetry"
	telemetryRecordIDPrefix      = "telemetry:"
	telemetryRingCapacity        = 1800
	telemetryMaxAlerts           = 256
	flightRecordingMaxSamples    = 1800
	flightRecordingRawSoftCap    = 36000
	flightRecordingRawCompactLen = 18000
	spindleSpinupGrace           = 8 * time.Second
	spindleRingdownSettling      = 9 * time.Second
	spindleDeadStopGrace         = 4 * time.Second
	spindleSettledInBandMin      = 2 * time.Second
	spindleRollingPWMWindow      = 1 * time.Second
	spindleRollingPWMMaxDelta    = 0.005
)

// maxSpindlePWM returns the firmware PWM ceiling for the machine model.
// Carvera Air (CA1) firmware clamps spindle PWM at 0.900; standard Carvera (C1) uses 1.0.
func maxSpindlePWM(model string) float64 {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" || strings.Contains(m, "air") || strings.Contains(m, "ca1") {
		return 0.90
	}
	return 1.0
}

func (c *Controller) maxSpindlePWM() float64 {
	if c == nil {
		return maxSpindlePWM("")
	}
	model := strings.TrimSpace(c.cfg.ExpectedModel)
	if model == "" {
		c.mu.Lock()
		if c.identity != nil {
			model = strings.TrimSpace(c.identity["model"])
		}
		c.mu.Unlock()
	}
	return maxSpindlePWM(model)
}

// ErrFlightRecordingNotFound is returned when no saved flight recording exists for a job ID.
var ErrFlightRecordingNotFound = errors.New("flight recording not found")

// TelemetrySample captures one machine status observation for live streaming,
// watchdog evaluation, and per-job flight recording.
type TelemetrySample struct {
	At                 time.Time  `json:"at"`
	State              string     `json:"state"`
	Machine            [3]float64 `json:"machine_mm"`
	Work               [3]float64 `json:"work_mm"`
	FeedMMMin          float64    `json:"feed_mm_min"`
	FeedOverridePct    float64    `json:"feed_override_pct"`
	SpindleRPM         float64    `json:"spindle_rpm"`
	TargetRPM          float64    `json:"target_rpm"`
	SpindleOverridePct float64    `json:"spindle_override_pct"`
	SpindleTempC       *float64   `json:"spindle_temp_c,omitempty"`
	SpindlePWM         *float64   `json:"spindle_pwm,omitempty"`
	BaselinePWM        *float64   `json:"baseline_pwm,omitempty"`
	DeltaPWM           *float64   `json:"delta_pwm,omitempty"`
	SpindleLoadPct     *float64   `json:"spindle_load_pct,omitempty"`
	EXTOn              *bool      `json:"ext_on,omitempty"`
	LineNumber         int        `json:"line_number,omitempty"`
	ProgressPct        float64    `json:"progress_pct"`
	ActiveTool         int        `json:"active_tool"`
}

// WatchdogPolicy defines the thresholds and response action for sustained
// spindle RPM droop and spindle overtemperature anomalies.
type WatchdogPolicy struct {
	Enabled            bool      `json:"enabled"`
	RPMDroopPercent    float64   `json:"rpm_droop_percent"`
	MinTargetRPM       float64   `json:"min_target_rpm"`
	ConsecutiveSamples int       `json:"consecutive_samples"`
	MaxSpindleTempC    float64   `json:"max_spindle_temp_c"`
	Action             string    `json:"action"` // "alert", "feed_drop_50", or "hold"
	UpdatedAt          time.Time `json:"updated_at,omitempty"`
}

// WatchdogAlert records a sustained anomaly detected by the telemetry watchdog.
type WatchdogAlert struct {
	ID          string          `json:"id"`
	At          time.Time       `json:"at"`
	Code        string          `json:"code"` // "rpm_droop" or "spindle_overtemp"
	Severity    string          `json:"severity"`
	Message     string          `json:"message"`
	ActionTaken string          `json:"action_taken"`
	Sample      TelemetrySample `json:"sample"`
}

// AcousticSample captures one throttled (~2 Hz) FFT chatter observation recorded
// alongside telemetry while a job is running.
type AcousticSample struct {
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

// FlightRecording stores summary metrics, watchdog alerts, acoustic chatter
// snapshots, and up to 1,800 evenly decimated telemetry samples for a completed job.
type FlightRecording struct {
	JobID             string            `json:"job_id"`
	JobName           string            `json:"job_name"`
	ProgramSHA256     string            `json:"program_sha256,omitempty"`
	Material          string            `json:"material,omitempty"`
	ToolsSnapshot     []ToolDefinition  `json:"tools_snapshot,omitempty"`
	StartedAt         time.Time         `json:"started_at"`
	EndedAt           time.Time         `json:"ended_at"`
	SampleCount       int               `json:"sample_count"`
	PeakRPM           float64           `json:"peak_rpm"`
	PeakTempC         float64           `json:"peak_temp_c"`
	MinRPMUnderLoad   float64           `json:"min_rpm_under_load"`
	PeakPWM           float64           `json:"peak_pwm,omitempty"`
	BaselinePWM       float64           `json:"baseline_pwm,omitempty"`
	PeakDeltaPWM      float64           `json:"peak_delta_pwm,omitempty"`
	PeakLoadPct       float64           `json:"peak_load_pct,omitempty"`
	PeakChatterIndex  float64           `json:"peak_chatter_index,omitempty"`
	DominantChatterHz float64           `json:"dominant_chatter_hz,omitempty"`
	ChatterSeconds    float64           `json:"chatter_seconds,omitempty"`
	AutoNudgeCount    int               `json:"auto_nudge_count,omitempty"`
	Alerts            []WatchdogAlert   `json:"alerts"`
	Samples           []TelemetrySample `json:"samples,omitempty"`
	AcousticSamples   []AcousticSample  `json:"acoustic_samples,omitempty"`
	Media             *FlightMedia      `json:"media,omitempty"`
}

// DefaultWatchdogPolicy returns the default spindle stall and temperature
// watchdog configuration.
func DefaultWatchdogPolicy() WatchdogPolicy {
	return WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    25,
		MinTargetRPM:       3000,
		ConsecutiveSamples: 3,
		MaxSpindleTempC:    65,
		Action:             "alert",
	}
}

// SampleFromStatus converts a controller Status snapshot and optional EXT
// output reading into a TelemetrySample. It extracts SpindleTempC when
// Report.Spindle contains at least 5 values (Carvera 2.2.0c format
// S:rpm,target,override,_,temp1,temp2,...).
func SampleFromStatus(s Status, extOn *bool) (TelemetrySample, bool) {
	if s.Report == nil {
		return TelemetrySample{}, false
	}
	r := s.Report
	at := time.Now().UTC()
	if s.LastObservedAt != nil && !s.LastObservedAt.IsZero() {
		at = s.LastObservedAt.UTC()
	}
	sample := TelemetrySample{
		At:    at,
		State: r.State,
		EXTOn: cloneBoolPtr(extOn),
	}
	if len(r.Machine) >= 3 {
		sample.Machine = [3]float64{r.Machine[0], r.Machine[1], r.Machine[2]}
	}
	if len(r.Work) >= 3 {
		sample.Work = [3]float64{r.Work[0], r.Work[1], r.Work[2]}
	}
	if len(r.Feed) >= 1 && finite(r.Feed[0]) {
		sample.FeedMMMin = r.Feed[0]
	}
	if len(r.Feed) >= 3 && finite(r.Feed[2]) {
		sample.FeedOverridePct = r.Feed[2]
	}
	if len(r.Spindle) >= 1 && finite(r.Spindle[0]) {
		sample.SpindleRPM = r.Spindle[0]
	}
	if len(r.Spindle) >= 2 && finite(r.Spindle[1]) {
		sample.TargetRPM = r.Spindle[1]
	}
	if len(r.Spindle) >= 3 && finite(r.Spindle[2]) {
		sample.SpindleOverridePct = r.Spindle[2]
	}
	if len(r.Spindle) >= 5 && finite(r.Spindle[4]) {
		temp := r.Spindle[4]
		sample.SpindleTempC = &temp
	}
	if rawPWM := strings.TrimSpace(r.Fields["PWM"]); rawPWM != "" {
		if parsed, err := strconv.ParseFloat(rawPWM, 64); err == nil && finite(parsed) && parsed >= 0 {
			sample.SpindlePWM = &parsed
		}
	}
	if len(r.Progress) >= 1 && finite(r.Progress[0]) && r.Progress[0] >= 0 {
		sample.LineNumber = int(math.Round(r.Progress[0]))
	}
	if len(r.Progress) >= 2 && finite(r.Progress[1]) {
		sample.ProgressPct = r.Progress[1]
	}
	if len(r.Tool) >= 1 && finite(r.Tool[0]) {
		sample.ActiveTool = int(math.Round(r.Tool[0]))
	}
	return sample, true
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func cloneTelemetrySample(s TelemetrySample) TelemetrySample {
	s.SpindleTempC = cloneFloatPtr(s.SpindleTempC)
	s.SpindlePWM = cloneFloatPtr(s.SpindlePWM)
	s.BaselinePWM = cloneFloatPtr(s.BaselinePWM)
	s.DeltaPWM = cloneFloatPtr(s.DeltaPWM)
	s.SpindleLoadPct = cloneFloatPtr(s.SpindleLoadPct)
	s.EXTOn = cloneBoolPtr(s.EXTOn)
	return s
}

func cloneWatchdogAlert(a WatchdogAlert) WatchdogAlert {
	a.Sample = cloneTelemetrySample(a.Sample)
	return a
}

type activeFlightRecording struct {
	seq                  uint64
	jobID                string
	jobName              string
	programSHA256        string
	material             string
	toolsSnapshot        []ToolDefinition
	startedAt            time.Time
	sampleCount          int
	peakRPM              float64
	peakTempC            float64
	minRPMUnderLoad      float64
	hasLoadSample        bool
	peakPWM              float64
	baselinePWM          float64
	hasBaselinePWM       bool
	peakDeltaPWM         float64
	peakLoadPct          float64
	peakChatterIndex     float64
	dominantChatterHz    float64
	chatterSeconds       float64
	autoNudgeCount       int
	lastAcousticAt       time.Time
	lastAcousticOverload bool
	lastSampleState      string
	lastParkedAt         time.Time
	alerts               []WatchdogAlert
	samples              []TelemetrySample
	sampleKeepEvery      int
	sampleStridePos      int
	lastSample           TelemetrySample
	hasLastSample        bool
	acoustics            []AcousticSample
	acousticKeepEvery    int
	acousticStridePos    int
	lastAcoustic         AcousticSample
	hasLastAcoustic      bool
}

type pwmHistoryPoint struct {
	at  time.Time
	pwm float64
}

// TelemetryHub holds the in-memory 1,800-sample ring buffer, active job flight
// recording, and watchdog streak state for one Controller.
type TelemetryHub struct {
	mu                sync.Mutex
	ring              [telemetryRingCapacity]TelemetrySample
	ringStart         int
	ringCount         int
	recordingSeq      uint64
	latestRingSeq     uint64
	alerts            []WatchdogAlert
	policyLoaded      bool
	policy            WatchdogPolicy
	droopStreak       int
	droopLatched      bool
	tempStreak        int
	tempLatched       bool
	lastState         string
	lastTargetRPM     float64
	lastSpindleRPM    float64
	lastSpindleDriven bool
	lastSpindlePWM    float64
	hasLastSpindlePWM bool
	reachedTarget     bool
	spinupGraceUntil  time.Time
	spinupStartedAt   time.Time
	inBandSince       time.Time
	pwmHistory        []pwmHistoryPoint
	spinupSettled      bool
	pwmBaselineByRPM   map[int]float64
	pwmBelowBaseStreak map[int]int
	fpCached           bool
	fpLoadedAt         time.Time
	fpSnapshot         workspace.MachineFingerprint
	active             *activeFlightRecording
	shadow            *workspace.LiveShadowTwin
	shadowLastStatus  string
	shadowLastAlertAt time.Time
}

var telemetryHubs sync.Map // map[*Controller]*TelemetryHub

func telemetryHubFor(c *Controller) *TelemetryHub {
	if existing, ok := telemetryHubs.Load(c); ok {
		return existing.(*TelemetryHub)
	}
	fresh := &TelemetryHub{
		alerts: []WatchdogAlert{},
		policy: DefaultWatchdogPolicy(),
	}
	actual, loaded := telemetryHubs.LoadOrStore(c, fresh)
	hub := actual.(*TelemetryHub)
	if !loaded && c != nil && c.ctx != nil && c.ctx.Err() == nil {
		go func() {
			<-c.ctx.Done()
			telemetryHubs.Delete(c)
		}()
	}
	return hub
}

func normalizeWatchdogPolicy(p WatchdogPolicy) WatchdogPolicy {
	if !finite(p.RPMDroopPercent) || p.RPMDroopPercent < 10 || p.RPMDroopPercent > 80 {
		p.RPMDroopPercent = 25
	}
	if !finite(p.MinTargetRPM) || p.MinTargetRPM < 1000 || p.MinTargetRPM > 24000 {
		p.MinTargetRPM = 3000
	}
	if p.ConsecutiveSamples < 2 || p.ConsecutiveSamples > 20 {
		p.ConsecutiveSamples = 3
	}
	if !finite(p.MaxSpindleTempC) || p.MaxSpindleTempC < 40 || p.MaxSpindleTempC > 100 {
		p.MaxSpindleTempC = 65
	}
	switch p.Action {
	case "alert", "feed_drop_50", "hold":
	default:
		p.Action = "alert"
	}
	return p
}

// WatchdogPolicy returns the persisted WatchdogPolicy, falling back to
// DefaultWatchdogPolicy when none has been saved for this target.
func (c *Controller) WatchdogPolicy() (WatchdogPolicy, error) {
	c.mu.Lock()
	var p WatchdogPolicy
	var err error
	if c.store == nil || c.store.db == nil {
		p = DefaultWatchdogPolicy()
	} else {
		err = c.store.setting(watchdogPolicySettingKey, &p)
		if errors.Is(err, sql.ErrNoRows) {
			p = DefaultWatchdogPolicy()
			err = nil
		}
	}
	c.mu.Unlock()
	if err != nil {
		return WatchdogPolicy{}, err
	}
	p = normalizeWatchdogPolicy(p)

	hub := telemetryHubFor(c)
	hub.mu.Lock()
	hub.policy = p
	hub.policyLoaded = true
	hub.mu.Unlock()
	return p, nil
}

// SetWatchdogPolicy validates and persists the watchdog policy for this target
// and publishes a "watchdog_policy" event.
func (c *Controller) SetWatchdogPolicy(p WatchdogPolicy) (WatchdogPolicy, error) {
	if p.RPMDroopPercent == 0 {
		p.RPMDroopPercent = 25
	}
	if !finite(p.RPMDroopPercent) || p.RPMDroopPercent < 10 || p.RPMDroopPercent > 80 {
		return WatchdogPolicy{}, errors.New("rpm_droop_percent must be 10–80")
	}
	if p.MinTargetRPM == 0 {
		p.MinTargetRPM = 3000
	}
	if !finite(p.MinTargetRPM) || p.MinTargetRPM < 1000 || p.MinTargetRPM > 24000 {
		return WatchdogPolicy{}, errors.New("min_target_rpm must be 1000–24000")
	}
	if p.ConsecutiveSamples == 0 {
		p.ConsecutiveSamples = 3
	}
	if p.ConsecutiveSamples < 2 || p.ConsecutiveSamples > 20 {
		return WatchdogPolicy{}, errors.New("consecutive_samples must be 2–20")
	}
	if p.MaxSpindleTempC == 0 {
		p.MaxSpindleTempC = 65
	}
	if !finite(p.MaxSpindleTempC) || p.MaxSpindleTempC < 40 || p.MaxSpindleTempC > 100 {
		return WatchdogPolicy{}, errors.New("max_spindle_temp_c must be 40–100")
	}
	if p.Action == "" {
		p.Action = "alert"
	}
	switch p.Action {
	case "alert", "feed_drop_50", "hold":
	default:
		return WatchdogPolicy{}, errors.New("action must be alert, feed_drop_50, or hold")
	}
	p.UpdatedAt = time.Now().UTC()

	c.mu.Lock()
	err := c.store.setSetting(watchdogPolicySettingKey, p)
	c.mu.Unlock()
	if err != nil {
		return WatchdogPolicy{}, err
	}

	hub := telemetryHubFor(c)
	hub.mu.Lock()
	hub.policy = p
	hub.policyLoaded = true
	if !p.Enabled {
		hub.droopStreak = 0
		hub.droopLatched = false
		hub.tempStreak = 0
		hub.tempLatched = false
	}
	hub.mu.Unlock()

	if c.Events != nil {
		c.Events.Publish("watchdog_policy", p)
	}
	return p, nil
}

func (c *Controller) effectiveWatchdogPolicy(hub *TelemetryHub) WatchdogPolicy {
	hub.mu.Lock()
	loaded := hub.policyLoaded
	policy := hub.policy
	hub.mu.Unlock()
	if loaded {
		return policy
	}
	if p, err := c.WatchdogPolicy(); err == nil {
		return p
	}
	return DefaultWatchdogPolicy()
}

type pendingFault struct {
	code     string
	severity string
	message  string
}

// RecordTelemetrySample stores sample in the 1,800-sample ring buffer, appends
// it to any active job flight recording, publishes a "telemetry" event, and
// evaluates the WatchdogPolicy. Sustained RPM droop or spindle overtemperature
// publishes a "watchdog_alert" event and runs the configured action
// ("alert", "feed_drop_50", or "hold").
func (c *Controller) RecordTelemetrySample(sample TelemetrySample) {
	if sample.At.IsZero() {
		sample.At = time.Now().UTC()
	}
	sample = cloneTelemetrySample(sample)
	hub := telemetryHubFor(c)
	policy := c.effectiveWatchdogPolicy(hub)
	maxPWM := c.maxSpindlePWM()
	effectiveTargetPre := sample.TargetRPM
	if sample.SpindleOverridePct > 0 {
		effectiveTargetPre = sample.TargetRPM * (sample.SpindleOverridePct / 100.0)
	}
	var fpBase float64
	var hasFPBase bool
	if sample.State == "Run" && sample.SpindlePWM != nil && finite(*sample.SpindlePWM) && *sample.SpindlePWM > 0.02 && effectiveTargetPre >= 1000 {
		hub.mu.Lock()
		needReload := !hub.fpCached || (!hub.fpLoadedAt.IsZero() && time.Since(hub.fpLoadedAt) > 30*time.Second)
		cachedFP := hub.fpSnapshot
		hub.mu.Unlock()
		if needReload {
			cachedFP = c.MachineFingerprint()
			hub.mu.Lock()
			hub.fpSnapshot = cachedFP
			hub.fpLoadedAt = time.Now()
			hub.fpCached = true
			hub.mu.Unlock()
		}
		fpBase, hasFPBase = fingerprintBasePWMFrom(cachedFP, effectiveTargetPre)
	}

	var faults []pendingFault

	hub.mu.Lock()
	effectiveTarget := sample.TargetRPM
	if sample.SpindleOverridePct > 0 {
		effectiveTarget = sample.TargetRPM * (sample.SpindleOverridePct / 100.0)
	}
	// Carvera firmware retains the last S target RPM even after M5 turns the
	// spindle off (PWM == 0.000). Treat the spindle as commanded ON only when
	// PWM is unavailable (simulator/legacy) or strictly above 0.02.
	spindleDriven := sample.SpindlePWM == nil || !finite(*sample.SpindlePWM) || *sample.SpindlePWM > 0.02
	curPWM, hasPWM := 0.0, false
	if sample.SpindlePWM != nil && finite(*sample.SpindlePWM) && *sample.SpindlePWM > 0 {
		curPWM = *sample.SpindlePWM
		hasPWM = true
	}

	// Track spindle spin-up windows (job start, M5->M3 op transitions, RPM step-up,
	// and Carvera Air BLDC PID ring-down overshoot) so normal motor ramp-up does
	// not trigger false RPM droop alerts or pollute steady-state peak load metrics.
	withinTargetBand := effectiveTarget >= 1000 && math.Abs(sample.SpindleRPM-effectiveTarget)/effectiveTarget <= 0.03
	if sample.State != "Run" || effectiveTarget < policy.MinTargetRPM || !spindleDriven {
		hub.reachedTarget = false
		hub.spinupGraceUntil = time.Time{}
		hub.spinupStartedAt = time.Time{}
		hub.inBandSince = time.Time{}
		hub.pwmHistory = nil
		hub.spinupSettled = false
		hub.hasLastSpindlePWM = false
	} else {
		enteredRun := hub.lastState != "Run"
		spindleJustDriven := !hub.lastSpindleDriven && spindleDriven
		targetRaised := effectiveTarget > hub.lastTargetRPM+100
		restartedFromStop := hub.lastSpindleRPM < 500 && sample.SpindleRPM <= 500 && hub.reachedTarget
		if enteredRun || spindleJustDriven || targetRaised || restartedFromStop {
			hub.reachedTarget = false
			hub.spinupGraceUntil = sample.At.Add(spindleSpinupGrace)
			hub.inBandSince = time.Time{}
			hub.pwmHistory = nil
			hub.droopStreak = 0
			hub.droopLatched = false
			if withinTargetBand && !(hasPWM && curPWM >= maxPWM-0.02 && hub.lastState != "") && !spindleJustDriven {
				// Synthetic unit tests or mid-cut attaches already at target RPM settle immediately.
				hub.spinupStartedAt = time.Time{}
				hub.spinupSettled = true
			} else if withinTargetBand && hub.lastState == "" && !(hasPWM && curPWM >= maxPWM-0.02) {
				// First-ever sample already at target RPM (unit test / mid-cut attach).
				hub.spinupStartedAt = time.Time{}
				hub.spinupSettled = true
			} else {
				hub.spinupStartedAt = sample.At
				hub.spinupSettled = false
			}
		}
		if withinTargetBand {
			if hub.inBandSince.IsZero() {
				hub.inBandSince = sample.At
			}
			if hasPWM {
				hub.pwmHistory = append(hub.pwmHistory, pwmHistoryPoint{at: sample.At, pwm: curPWM})
				cutoff := sample.At.Add(-1500 * time.Millisecond)
				trim := 0
				for trim < len(hub.pwmHistory)-1 && hub.pwmHistory[trim].at.Before(cutoff) {
					trim++
				}
				if trim > 0 {
					hub.pwmHistory = append(hub.pwmHistory[:0], hub.pwmHistory[trim:]...)
				}
			}
		} else {
			hub.inBandSince = time.Time{}
			hub.pwmHistory = nil
		}
		if !hub.spinupSettled {
			if hub.spinupStartedAt.IsZero() && !withinTargetBand {
				hub.spinupStartedAt = sample.At
			}
			elapsedSettled := hub.spinupStartedAt.IsZero() || sample.At.IsZero() || sample.At.Sub(hub.spinupStartedAt) >= spindleRingdownSettling
			inBandSustained := !hub.inBandSince.IsZero() && sample.At.Sub(hub.inBandSince) >= spindleSettledInBandMin
			pwmStable := true
			if hasPWM {
				pwmStable = false
				if len(hub.pwmHistory) >= 2 {
					// Compare current PWM against the sample ~1 s earlier in the rolling history
					// so quantized 50 ms plateaus during BLDC ring-down do not prematurely settle.
					refIdx := -1
					refCutoff := sample.At.Add(-spindleRollingPWMWindow)
					for idx := len(hub.pwmHistory) - 2; idx >= 0; idx-- {
						if !hub.pwmHistory[idx].at.After(refCutoff) {
							refIdx = idx
							break
						}
					}
					if refIdx >= 0 {
						rollingDelta := math.Abs(curPWM - hub.pwmHistory[refIdx].pwm)
						pwmStable = rollingDelta < spindleRollingPWMMaxDelta
					}
				}
			}
			if withinTargetBand && ((inBandSustained && pwmStable) || elapsedSettled) {
				hub.spinupSettled = true
			}
		}
		if sample.SpindleRPM >= effectiveTarget*(1.0-policy.RPMDroopPercent/100.0) {
			hub.reachedTarget = true
		}
	}
	accelerating := sample.SpindleRPM > hub.lastSpindleRPM+50
	nearTarget := effectiveTarget >= 1000 && sample.SpindleRPM >= effectiveTarget*0.92
	overshoot := effectiveTarget >= 1000 && sample.SpindleRPM > effectiveTarget*1.03
	deadStopWindow := !hub.spinupGraceUntil.IsZero() && sample.At.Before(hub.spinupGraceUntil.Add(-(spindleSpinupGrace - spindleDeadStopGrace)))
	deadStopEnergizing := sample.SpindleRPM < 500 && (deadStopWindow || (hasPWM && curPWM > 0.20))
	inSpinupGrace := !hub.reachedTarget && !hub.spinupGraceUntil.IsZero() && sample.At.Before(hub.spinupGraceUntil) && (deadStopEnergizing || accelerating)
	spinupSurge := !nearTarget && (inSpinupGrace || accelerating)
	steadyCuttingSpindle := sample.State == "Run" && spindleDriven && effectiveTarget >= 1000 && sample.SpindleRPM >= 500 && !spinupSurge && !overshoot && hub.spinupSettled && (hub.reachedTarget || nearTarget)

	// Track per-RPM-band no-load PWM baseline (gated on steadyCuttingSpindle) and derive
	// DeltaPWM + SpindleLoadPct from remaining ESC PWM headroom:
	// Load% = clamp((PWM - BasePWM) / (maxPWM - BasePWM) * 100, 0, 100).
	//
	// Guard against BLDC PID spin-up braking undershoots (typically -0.017 to -0.023 PWM
	// for 1-2 s while RPM coasts down from overshoot): seed from calibrated true-air
	// fingerprint when available, and require tight RPM settling (<= 1.5%), flat step-to-step
	// PWM (<= 0.004), and 4 consecutive steady readings before drifting baseline downward.
	if hasPWM && steadyCuttingSpindle {
		band := int(math.Round(effectiveTarget/500.0)) * 500
		if hub.pwmBaselineByRPM == nil {
			hub.pwmBaselineByRPM = map[int]float64{}
		}
		if hub.pwmBelowBaseStreak == nil {
			hub.pwmBelowBaseStreak = map[int]int{}
		}
		tightRPMBand := effectiveTarget >= 1000 && math.Abs(sample.SpindleRPM-effectiveTarget)/effectiveTarget <= 0.015
		pwmFlat := !hub.hasLastSpindlePWM || math.Abs(curPWM-hub.lastSpindlePWM) <= 0.004
		rollingFlat := true
		if len(hub.pwmHistory) >= 2 {
			refIdx := -1
			refCutoff := sample.At.Add(-spindleRollingPWMWindow)
			for idx := len(hub.pwmHistory) - 2; idx >= 0; idx-- {
				if !hub.pwmHistory[idx].at.After(refCutoff) {
					refIdx = idx
					break
				}
			}
			if refIdx >= 0 && math.Abs(curPWM-hub.pwmHistory[refIdx].pwm) > 0.008 {
				rollingFlat = false
			}
		}
		steadyAirCandidate := tightRPMBand && pwmFlat && rollingFlat

		base, exists := hub.pwmBaselineByRPM[band]
		if !exists {
			if hasFPBase {
				base = fpBase
				hub.pwmBaselineByRPM[band] = base
				exists = true
			} else if steadyAirCandidate || (withinTargetBand && len(hub.pwmHistory) < 2 && pwmFlat) {
				base = curPWM
				hub.pwmBaselineByRPM[band] = base
				exists = true
			}
		} else if steadyAirCandidate && curPWM < base {
			hub.pwmBelowBaseStreak[band]++
			if hub.pwmBelowBaseStreak[band] >= 4 {
				nextBase := curPWM
				if hasFPBase && nextBase < fpBase-0.012 {
					nextBase = fpBase - 0.012
				}
				base = nextBase
				hub.pwmBaselineByRPM[band] = base
				hub.pwmBelowBaseStreak[band] = 0
			}
		} else if curPWM >= base {
			hub.pwmBelowBaseStreak[band] = 0
		}
		if exists {
			delta := math.Max(0, curPWM-base)
			headroom := math.Max(0.05, maxPWM-base)
			loadPct := math.Max(0, math.Min(100, (delta/headroom)*100.0))
			sample.BaselinePWM = &base
			sample.DeltaPWM = &delta
			sample.SpindleLoadPct = &loadPct
		}
	}

	// Append to 1,800-sample ring buffer.
	if hub.ringCount < telemetryRingCapacity {
		idx := (hub.ringStart + hub.ringCount) % telemetryRingCapacity
		hub.ring[idx] = cloneTelemetrySample(sample)
		hub.ringCount++
	} else {
		hub.ring[hub.ringStart] = cloneTelemetrySample(sample)
		hub.ringStart = (hub.ringStart + 1) % telemetryRingCapacity
	}
	if hub.active != nil {
		hub.latestRingSeq = hub.active.seq
	} else {
		hub.latestRingSeq = 0
	}

	// Append to active job flight recording if running.
	if hub.active != nil {
		rec := hub.active
		parkedState := sample.State == "Tool" || sample.State == "Idle" || sample.State == "Pause" || sample.State == "Hold"
		skipParkedDuplicate := parkedState && rec.lastSampleState == sample.State && !rec.lastParkedAt.IsZero() && sample.At.Sub(rec.lastParkedAt) < 30*time.Second
		if !skipParkedDuplicate {
			rec.sampleCount++
			rec.lastSampleState = sample.State
			if parkedState {
				rec.lastParkedAt = sample.At
			} else {
				rec.lastParkedAt = time.Time{}
			}
			if sample.SpindleRPM > rec.peakRPM {
				rec.peakRPM = sample.SpindleRPM
			}
			if sample.SpindleTempC != nil && finite(*sample.SpindleTempC) && *sample.SpindleTempC > rec.peakTempC {
				rec.peakTempC = *sample.SpindleTempC
			}
			if steadyCuttingSpindle && sample.SpindlePWM != nil && finite(*sample.SpindlePWM) && *sample.SpindlePWM > rec.peakPWM {
				rec.peakPWM = *sample.SpindlePWM
			}
			if sample.BaselinePWM != nil && finite(*sample.BaselinePWM) && (!rec.hasBaselinePWM || *sample.BaselinePWM < rec.baselinePWM) {
				rec.baselinePWM = *sample.BaselinePWM
				rec.hasBaselinePWM = true
			}
			if steadyCuttingSpindle && sample.DeltaPWM != nil && finite(*sample.DeltaPWM) && *sample.DeltaPWM > rec.peakDeltaPWM {
				rec.peakDeltaPWM = *sample.DeltaPWM
			}
			if steadyCuttingSpindle && sample.SpindleLoadPct != nil && finite(*sample.SpindleLoadPct) && *sample.SpindleLoadPct > rec.peakLoadPct {
				rec.peakLoadPct = *sample.SpindleLoadPct
			}
			if steadyCuttingSpindle {
				if !rec.hasLoadSample || sample.SpindleRPM < rec.minRPMUnderLoad {
					rec.minRPMUnderLoad = sample.SpindleRPM
					rec.hasLoadSample = true
				}
			}
			cpSample := cloneTelemetrySample(sample)
			rec.lastSample = cpSample
			rec.hasLastSample = true
			if rec.sampleKeepEvery <= 1 || rec.sampleStridePos%rec.sampleKeepEvery == 0 {
				rec.samples = append(rec.samples, cpSample)
				if len(rec.samples) >= flightRecordingRawSoftCap {
					rec.samples = compactSamplesHalve(rec.samples)
					if rec.sampleKeepEvery < 1 {
						rec.sampleKeepEvery = 1
					}
					rec.sampleKeepEvery *= 2
				}
			}
			rec.sampleStridePos++
		}
	}

	// Evaluate watchdog policy.
	if policy.Enabled {
		severity := "warning"
		if policy.Action == "feed_drop_50" || policy.Action == "hold" {
			severity = "critical"
		}

		// 1. Spindle RPM droop check (active only while State == "Run", spindle is driven, and outside spin-up).
		if sample.State == "Run" && spindleDriven && effectiveTarget >= policy.MinTargetRPM && !inSpinupGrace {
			droopPct := ((effectiveTarget - sample.SpindleRPM) / effectiveTarget) * 100.0
			if droopPct >= policy.RPMDroopPercent && !accelerating {
				hub.droopStreak++
				if hub.droopStreak >= policy.ConsecutiveSamples && !hub.droopLatched {
					hub.droopLatched = true
					faults = append(faults, pendingFault{
						code:     "rpm_droop",
						severity: severity,
						message: fmt.Sprintf(
							"Spindle RPM dropped %.1f%% below target (actual %.0f RPM vs target %.0f RPM for %d consecutive samples)",
							droopPct, sample.SpindleRPM, effectiveTarget, hub.droopStreak,
						),
					})
				}
			} else {
				hub.droopStreak = 0
				hub.droopLatched = false
			}
		} else {
			hub.droopStreak = 0
			hub.droopLatched = false
		}

		// 2. Spindle overtemperature check (applies in any state when temp is reported).
		if sample.SpindleTempC != nil && finite(*sample.SpindleTempC) && *sample.SpindleTempC >= policy.MaxSpindleTempC {
			hub.tempStreak++
			if hub.tempStreak >= policy.ConsecutiveSamples && !hub.tempLatched {
				hub.tempLatched = true
				faults = append(faults, pendingFault{
					code:     "spindle_overtemp",
					severity: "critical",
					message: fmt.Sprintf(
						"Spindle temperature %.1f °C reached limit %.1f °C for %d consecutive samples",
						*sample.SpindleTempC, policy.MaxSpindleTempC, hub.tempStreak,
					),
				})
			}
		} else {
			hub.tempStreak = 0
			hub.tempLatched = false
		}
	} else {
		hub.droopStreak = 0
		hub.droopLatched = false
		hub.tempStreak = 0
		hub.tempLatched = false
	}
	enteredAlarm := sample.State == "Alarm" && hub.lastState != "Alarm"
	hub.lastState = sample.State
	hub.lastTargetRPM = effectiveTarget
	hub.lastSpindleRPM = sample.SpindleRPM
	hub.lastSpindleDriven = spindleDriven
	if hasPWM {
		hub.lastSpindlePWM = curPWM
		hub.hasLastSpindlePWM = true
	}
	hub.mu.Unlock()

	if c.Events != nil {
		c.Events.Publish("telemetry", sample)
	}
	if c.media != nil {
		c.media.onTelemetry(sample)
	}
	c.observeShadowTelemetry(hub, sample)

	if enteredAlarm {
		c.downgradeAutonomousOnFault("machine entered Alarm state")
	}

	if len(faults) == 0 {
		return
	}

	actionTaken := c.executeWatchdogAction(policy.Action)
	if policy.Action == "hold" || actionTaken == "hold" || strings.HasPrefix(actionTaken, "hold_failed") || actionTaken == "halt" || actionTaken == "feed_hold" {
		c.downgradeAutonomousOnFault("watchdog triggered safety " + actionTaken)
	}
	now := time.Now().UTC()
	alerts := make([]WatchdogAlert, 0, len(faults))
	for _, f := range faults {
		alerts = append(alerts, WatchdogAlert{
			ID:          newID(),
			At:          now,
			Code:        f.code,
			Severity:    f.severity,
			Message:     f.message,
			ActionTaken: actionTaken,
			Sample:      cloneTelemetrySample(sample),
		})
	}

	hub.mu.Lock()
	for _, a := range alerts {
		hub.alerts = append(hub.alerts, cloneWatchdogAlert(a))
		if len(hub.alerts) > telemetryMaxAlerts {
			hub.alerts = hub.alerts[len(hub.alerts)-telemetryMaxAlerts:]
		}
		if hub.active != nil {
			hub.active.alerts = append(hub.active.alerts, cloneWatchdogAlert(a))
		}
	}
	hub.mu.Unlock()

	if c.Events != nil {
		for _, a := range alerts {
			c.Events.Publish("watchdog_alert", a)
		}
	}
}

func (c *Controller) executeWatchdogAction(action string) string {
	switch action {
	case "", "alert":
		return "alert"
	case "feed_drop_50":
		if c.session == nil {
			return "feed_drop_50_failed: no active session"
		}
		parent := c.ctx
		if parent == nil {
			parent = context.Background()
		}
		timeout := c.cfg.Timeout
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		actCtx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		if _, err := c.SetFeedOverride(actCtx, 50); err != nil {
			return "feed_drop_50_failed: " + err.Error()
		}
		return "feed_drop_50"
	case "hold":
		if c.session == nil {
			return "hold_failed: no active session"
		}
		parent := c.ctx
		if parent == nil {
			parent = context.Background()
		}
		timeout := c.cfg.Timeout
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		actCtx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		if _, err := c.Control(actCtx, "hold"); err != nil {
			return "hold_failed: " + err.Error()
		}
		return "hold"
	default:
		return "alert"
	}
}

// RecentTelemetry returns up to limit most recent telemetry samples in
// chronological order (oldest to newest). When limit <= 0 or exceeds the number
// of stored samples, all stored samples (up to 1,800) are returned.
func (c *Controller) RecentTelemetry(limit int) []TelemetrySample {
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.ringCount == 0 {
		return []TelemetrySample{}
	}
	n := hub.ringCount
	if limit > 0 && limit < n {
		n = limit
	}
	skip := hub.ringCount - n
	out := make([]TelemetrySample, n)
	for i := 0; i < n; i++ {
		idx := (hub.ringStart + skip + i) % telemetryRingCapacity
		out[i] = cloneTelemetrySample(hub.ring[idx])
	}
	return out
}

// RecentWatchdogAlerts returns up to 256 recent watchdog alerts in
// chronological order.
func (c *Controller) RecentWatchdogAlerts() []WatchdogAlert {
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	out := make([]WatchdogAlert, len(hub.alerts))
	for i, a := range hub.alerts {
		out[i] = cloneWatchdogAlert(a)
	}
	return out
}

// BeginFlightRecording starts accumulating telemetry samples and watchdog
// alerts for jobID.
func (c *Controller) BeginFlightRecording(jobID, jobName string) {
	c.BeginFlightRecordingWithContext(jobID, jobName, "", "", nil)
}

// RecordExternalWatchdogAlert appends a non-telemetry watchdog alert (such as
// "acoustic_overload") to the alert history, active flight recording, and SSE
// bus when a job recording is active.
func (c *Controller) RecordExternalWatchdogAlert(code, severity, message string) {
	if c == nil {
		return
	}
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	if hub.active == nil {
		hub.mu.Unlock()
		return
	}
	var latest TelemetrySample
	if hub.ringCount > 0 {
		latestIdx := (hub.ringStart + hub.ringCount - 1) % telemetryRingCapacity
		latest = cloneTelemetrySample(hub.ring[latestIdx])
	}
	alert := WatchdogAlert{
		ID:          newID(),
		At:          time.Now().UTC(),
		Code:        code,
		Severity:    severity,
		Message:     message,
		ActionTaken: "alert",
		Sample:      latest,
	}
	hub.alerts = append(hub.alerts, cloneWatchdogAlert(alert))
	if len(hub.alerts) > telemetryMaxAlerts {
		hub.alerts = hub.alerts[len(hub.alerts)-telemetryMaxAlerts:]
	}
	hub.active.alerts = append(hub.active.alerts, cloneWatchdogAlert(alert))
	hub.mu.Unlock()

	if c.Events != nil {
		c.Events.Publish("watchdog_alert", alert)
	}
}

// BeginFlightRecordingWithContext starts accumulating telemetry, acoustic FFT
// chatter snapshots, and job provenance context (program hash, material, and
// tool library snapshot) for jobID.
func (c *Controller) BeginFlightRecordingWithContext(jobID, jobName, programSHA256, material string, tools []ToolDefinition) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return
	}
	var toolsCopy []ToolDefinition
	if len(tools) > 0 {
		toolsCopy = make([]ToolDefinition, len(tools))
		copy(toolsCopy, tools)
	}
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	hub.recordingSeq++
	seq := hub.recordingSeq
	hub.active = &activeFlightRecording{
		seq:               seq,
		jobID:             jobID,
		jobName:           jobName,
		programSHA256:     strings.TrimSpace(programSHA256),
		material:          strings.TrimSpace(material),
		toolsSnapshot:     toolsCopy,
		startedAt:         time.Now().UTC(),
		alerts:            []WatchdogAlert{},
		samples:           []TelemetrySample{},
		sampleKeepEvery:   1,
		acoustics:         []AcousticSample{},
		acousticKeepEvery: 1,
	}
	hub.pwmBaselineByRPM = map[int]float64{}
	hub.pwmBelowBaseStreak = map[int]int{}
	hub.hasLastSpindlePWM = false
	hub.pwmHistory = nil
	hub.shadow = nil
	hub.shadowLastStatus = ""
	hub.shadowLastAlertAt = time.Time{}
	hub.mu.Unlock()
	if c.audio != nil {
		c.audio.resetDSPBaseline()
	}
	if c.media != nil {
		c.media.onJobBegin(jobID, jobName, strings.TrimSpace(programSHA256))
	}
	c.startLiveShadowTwinAsync(seq, jobID, strings.TrimSpace(programSHA256), strings.TrimSpace(material), toolsCopy)
}

// RecordAcousticSample attaches a throttled (~2 Hz) acoustic FFT observation to
// the active flight recording, tagging it with the latest observed G-code line
// only when live telemetry is actively running in this job within 2 seconds.
func (c *Controller) RecordAcousticSample(sample AcousticSample) {
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	rec := hub.active
	if rec == nil {
		return
	}
	if sample.At.IsZero() {
		sample.At = time.Now().UTC()
	} else {
		sample.At = sample.At.UTC()
	}
	overloadOnset := sample.AcousticOverload && !rec.lastAcousticOverload
	// Record at most once every 450 ms unless chatter just became active, crossed a new peak, or overload started.
	if !rec.lastAcousticAt.IsZero() {
		dt := sample.At.Sub(rec.lastAcousticAt)
		if dt < 450*time.Millisecond && !overloadOnset && !(sample.ChatterActive && sample.ChatterIndex > rec.peakChatterIndex) {
			return
		}
		if sample.ChatterActive && dt > 0 && dt < 5*time.Second {
			rec.chatterSeconds += dt.Seconds()
		}
	}
	rec.lastAcousticAt = sample.At
	rec.lastAcousticOverload = sample.AcousticOverload
	if sample.LineNumber <= 0 && hub.ringCount > 0 {
		latestIdx := (hub.ringStart + hub.ringCount - 1) % telemetryRingCapacity
		latest := hub.ring[latestIdx]
		dt := sample.At.Sub(latest.At)
		if dt < 0 {
			dt = -dt
		}
		if hub.latestRingSeq == rec.seq && latest.State == "Run" && dt <= 2*time.Second {
			sample.LineNumber = latest.LineNumber
		}
	}
	if sample.ChatterIndex > rec.peakChatterIndex {
		rec.peakChatterIndex = sample.ChatterIndex
		if sample.PeakChatterHz > 0 {
			rec.dominantChatterHz = sample.PeakChatterHz
		}
	}
	if sample.NudgeCount > rec.autoNudgeCount {
		rec.autoNudgeCount = sample.NudgeCount
	}
	rec.lastAcoustic = sample
	rec.hasLastAcoustic = true
	if rec.acousticKeepEvery <= 1 || rec.acousticStridePos%rec.acousticKeepEvery == 0 {
		rec.acoustics = append(rec.acoustics, sample)
		if len(rec.acoustics) >= flightRecordingRawSoftCap {
			rec.acoustics = compactAcousticSamplesHalve(rec.acoustics)
			if rec.acousticKeepEvery < 1 {
				rec.acousticKeepEvery = 1
			}
			rec.acousticKeepEvery *= 2
		}
	}
	rec.acousticStridePos++
}

// FinishFlightRecording finalizes the active recording for jobID, decimates
// samples evenly to at most 1,800 entries, and persists it to SQLite as a
// Record with Kind "telemetry". Any video/audio stitching and muxing finishes
// on a background worker goroutine so runJob keepalives are never stalled.
func (c *Controller) FinishFlightRecording(jobID string) (FlightRecording, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return FlightRecording{}, errors.New("job_id is required")
	}
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	active := hub.active
	if active == nil || active.jobID != jobID {
		hub.mu.Unlock()
		return FlightRecording{}, fmt.Errorf("no active flight recording for job %q", jobID)
	}
	hub.active = nil
	shadow := hub.shadow
	hub.shadowLastStatus = ""
	hub.mu.Unlock()
	if shadow != nil {
		shadow.Deactivate()
	}

	alerts := make([]WatchdogAlert, len(active.alerts))
	for i, a := range active.alerts {
		alerts[i] = cloneWatchdogAlert(a)
	}
	rawSamples := active.samples
	if active.hasLastSample && (len(rawSamples) == 0 || !rawSamples[len(rawSamples)-1].At.Equal(active.lastSample.At)) {
		rawSamples = append(rawSamples, active.lastSample)
	}
	rawAcoustics := active.acoustics
	if active.hasLastAcoustic && (len(rawAcoustics) == 0 || !rawAcoustics[len(rawAcoustics)-1].At.Equal(active.lastAcoustic.At)) {
		rawAcoustics = append(rawAcoustics, active.lastAcoustic)
	}
	rec := FlightRecording{
		JobID:             active.jobID,
		JobName:           active.jobName,
		ProgramSHA256:     active.programSHA256,
		Material:          active.material,
		ToolsSnapshot:     active.toolsSnapshot,
		StartedAt:         active.startedAt,
		EndedAt:           time.Now().UTC(),
		SampleCount:       active.sampleCount,
		PeakRPM:           active.peakRPM,
		PeakTempC:         active.peakTempC,
		MinRPMUnderLoad:   active.minRPMUnderLoad,
		PeakPWM:           active.peakPWM,
		BaselinePWM:       active.baselinePWM,
		PeakDeltaPWM:      active.peakDeltaPWM,
		PeakLoadPct:       active.peakLoadPct,
		PeakChatterIndex:  math.Round(active.peakChatterIndex*10) / 10,
		DominantChatterHz: math.Round(active.dominantChatterHz*10) / 10,
		ChatterSeconds:    math.Round(active.chatterSeconds*10) / 10,
		AutoNudgeCount:    active.autoNudgeCount,
		Alerts:            alerts,
		Samples:           decimateSamples(rawSamples, flightRecordingMaxSamples),
		AcousticSamples:   decimateAcousticSamples(rawAcoustics, flightRecordingMaxSamples),
	}

	payload, err := json.Marshal(rec)
	if err != nil {
		return FlightRecording{}, err
	}
	record := Record{
		ID:     telemetryRecordIDPrefix + rec.JobID,
		Kind:   telemetryRecordKind,
		State:  "completed",
		JobID:  rec.JobID,
		Name:   rec.JobName,
		Result: payload,
	}

	c.mu.Lock()
	if c.store == nil || c.store.db == nil {
		c.mu.Unlock()
		return FlightRecording{}, errors.New("telemetry store is unavailable")
	}
	err = c.store.save(&record)
	c.mu.Unlock()
	if err != nil {
		return FlightRecording{}, err
	}

	if c.media != nil {
		c.media.onJobFinishAsync(jobID, func(media *FlightMedia) {
			c.attachFinalizedFlightMedia(jobID, media)
		})
	}
	return rec, nil
}

func (c *Controller) attachFinalizedFlightMedia(jobID string, media *FlightMedia) {
	if c == nil || media == nil {
		return
	}
	c.mu.Lock()
	if c.store == nil || c.store.db == nil {
		c.mu.Unlock()
		return
	}
	r, err := c.store.get(telemetryRecordIDPrefix + jobID)
	if err != nil {
		c.mu.Unlock()
		return
	}
	var rec FlightRecording
	if err := json.Unmarshal(r.Result, &rec); err != nil {
		c.mu.Unlock()
		return
	}
	rec.Media = media
	payload, err := json.Marshal(rec)
	if err != nil {
		c.mu.Unlock()
		return
	}
	r.Result = payload
	_ = c.store.save(&r)
	c.mu.Unlock()

	if c.Events != nil {
		c.Events.Publish("media_finalized", map[string]any{
			"job_id": jobID,
			"media":  media,
		})
	}
}

// ListFlightRecordingSummaries returns all persisted job flight recordings
// ordered newest first with Samples and AcousticSamples cleared so list
// endpoints stay small while preserving summary metrics and media metadata.
func (c *Controller) ListFlightRecordingSummaries() ([]FlightRecording, error) {
	list, err := c.ListFlightRecordings()
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Samples = nil
		list[i].AcousticSamples = nil
	}
	return list, nil
}

// ListFlightRecordings returns all persisted job flight recordings ordered with
// the most recently started job first.
func (c *Controller) ListFlightRecordings() ([]FlightRecording, error) {
	c.mu.Lock()
	if c.store == nil || c.store.db == nil {
		c.mu.Unlock()
		return []FlightRecording{}, nil
	}
	rows, err := c.store.list(telemetryRecordKind)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := make([]FlightRecording, 0, len(rows))
	for _, r := range rows {
		var rec FlightRecording
		if err := json.Unmarshal(r.Result, &rec); err != nil {
			return nil, err
		}
		if rec.Alerts == nil {
			rec.Alerts = []WatchdogAlert{}
		}
		if rec.Samples == nil {
			rec.Samples = []TelemetrySample{}
		}
		out = append(out, rec)
	}
	slices.SortFunc(out, func(a, b FlightRecording) int {
		if a.StartedAt.After(b.StartedAt) {
			return -1
		}
		if a.StartedAt.Before(b.StartedAt) {
			return 1
		}
		return strings.Compare(b.JobID, a.JobID)
	})
	return out, nil
}

// GetFlightRecording loads the persisted FlightRecording for jobID from SQLite.
func (c *Controller) GetFlightRecording(jobID string) (FlightRecording, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return FlightRecording{}, ErrFlightRecordingNotFound
	}
	c.mu.Lock()
	if c.store == nil || c.store.db == nil {
		c.mu.Unlock()
		return FlightRecording{}, ErrFlightRecordingNotFound
	}
	r, err := c.store.get(telemetryRecordIDPrefix + jobID)
	if errors.Is(err, sql.ErrNoRows) {
		rows, listErr := c.store.list(telemetryRecordKind)
		c.mu.Unlock()
		if listErr != nil {
			return FlightRecording{}, listErr
		}
		for _, row := range rows {
			if row.JobID == jobID {
				return decodeFlightRecording(row)
			}
		}
		return FlightRecording{}, ErrFlightRecordingNotFound
	}
	c.mu.Unlock()
	if err != nil {
		return FlightRecording{}, err
	}
	if r.Kind != telemetryRecordKind {
		return FlightRecording{}, ErrFlightRecordingNotFound
	}
	return decodeFlightRecording(r)
}

func decodeFlightRecording(r Record) (FlightRecording, error) {
	var rec FlightRecording
	if err := json.Unmarshal(r.Result, &rec); err != nil {
		return FlightRecording{}, err
	}
	if rec.Alerts == nil {
		rec.Alerts = []WatchdogAlert{}
	}
	if rec.Samples == nil {
		rec.Samples = []TelemetrySample{}
	}
	return rec, nil
}

// compactSamplesHalve keeps every even-indexed sample (0, 2, 4, ...) so
// power-of-2 stride admission keeps uniform temporal density across long jobs.
func compactSamplesHalve(samples []TelemetrySample) []TelemetrySample {
	if len(samples) <= 1 {
		return samples
	}
	out := make([]TelemetrySample, 0, (len(samples)+1)/2)
	for i := 0; i < len(samples); i += 2 {
		out = append(out, samples[i])
	}
	return out
}

func compactAcousticSamplesHalve(samples []AcousticSample) []AcousticSample {
	if len(samples) <= 1 {
		return samples
	}
	out := make([]AcousticSample, 0, (len(samples)+1)/2)
	for i := 0; i < len(samples); i += 2 {
		out = append(out, samples[i])
	}
	return out
}

func decimateSamples(samples []TelemetrySample, maxSamples int) []TelemetrySample {
	if len(samples) == 0 {
		return []TelemetrySample{}
	}
	if maxSamples <= 0 || len(samples) <= maxSamples {
		out := make([]TelemetrySample, len(samples))
		for i, s := range samples {
			out[i] = cloneTelemetrySample(s)
		}
		return out
	}
	if maxSamples == 1 {
		return []TelemetrySample{cloneTelemetrySample(samples[len(samples)-1])}
	}
	out := make([]TelemetrySample, maxSamples)
	n := len(samples)
	for i := 0; i < maxSamples; i++ {
		idx := int(math.Round(float64(i) * float64(n-1) / float64(maxSamples-1)))
		if idx >= n {
			idx = n - 1
		}
		out[i] = cloneTelemetrySample(samples[idx])
	}
	return out
}

func decimateAcousticSamples(samples []AcousticSample, maxSamples int) []AcousticSample {
	if len(samples) == 0 {
		return nil
	}
	if maxSamples <= 0 || len(samples) <= maxSamples {
		out := make([]AcousticSample, len(samples))
		copy(out, samples)
		return out
	}
	if maxSamples == 1 {
		return []AcousticSample{samples[len(samples)-1]}
	}
	out := make([]AcousticSample, maxSamples)
	n := len(samples)
	for i := 0; i < maxSamples; i++ {
		idx := int(math.Round(float64(i) * float64(n-1) / float64(maxSamples-1)))
		if idx >= n {
			idx = n - 1
		}
		out[i] = samples[idx]
	}
	return out
}
