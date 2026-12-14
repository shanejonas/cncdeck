package carvera

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	audioSampleRateHz     = 16000
	audioFFTSize          = 2048
	audioHopSize          = 1024
	audioDisplayBins      = 256
	audioMaxHz            = 4000.0
	audioMinDecibels      = -95.0
	audioMaxDecibels      = -15.0
	audioSmoothingAlpha   = 0.68
	audioChatterMinHz          = 400.0
	audioChatterMaxHz          = 3500.0
	audioHarmonicMinHz         = 120.0
	audioHarmonicWindowHz      = 55.0
	audioHighHarmonicWindowHz  = 20.0
	audioDefaultRPM            = 12000.0
	audioDefaultFlutes         = 2
	audioDefaultThreshold      = 62.0
	audioDefaultSustain        = 1500 * time.Millisecond
	audioDefaultCooldown       = 8 * time.Second
	audioMaxWAVBytes           = 256 * 1024 * 1024
	audioDeviceCacheTTL        = 5 * time.Second
	audioOverloadDroopFrames   = 8
	audioOverloadCorrobFrames  = 3
	audioBaselineIdleReset     = 10 * time.Second
)

// AudioDevice describes a capture input source usable by the daemon chatter monitor.
type AudioDevice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Backend string `json:"backend"`
}

// AudioConfig configures daemon-side acoustic chatter FFT capture and detection.
type AudioConfig struct {
	Input            string  `json:"input,omitempty"`
	RPM              float64 `json:"rpm"`
	Flutes           int     `json:"flutes"`
	AutoNudge        bool    `json:"auto_nudge"`
	ChatterThreshold float64 `json:"chatter_threshold"`
}

// AudioFrame is one real-time FFT spectrum and chatter detection frame emitted over SSE.
type AudioFrame struct {
	Timestamp           time.Time `json:"ts"`
	SampleRateHz        int       `json:"sample_rate_hz"`
	MaxHz               float64   `json:"max_hz"`
	Bins                []int     `json:"bins"`
	RMSdB               float64   `json:"rms_db"`
	RPM                 float64   `json:"rpm"`
	Flutes              int       `json:"flutes"`
	ToothFreqHz         float64   `json:"tooth_freq_hz"`
	ChatterIndex        float64   `json:"chatter_index"`
	PeakChatterHz       float64   `json:"peak_chatter_hz"`
	ChatterActive       bool      `json:"chatter_active"`
	NudgeCount          int       `json:"nudge_count"`
	StatusText          string    `json:"status_text"`
	ClipPct             float64   `json:"clip_pct,omitempty"`
	MicClipping         bool      `json:"mic_clipping,omitempty"`
	AcousticRPM         float64   `json:"acoustic_rpm,omitempty"`
	AcousticRPMDroopPct float64   `json:"acoustic_rpm_droop_pct,omitempty"`
	AcousticOverload    bool      `json:"acoustic_overload,omitempty"`
}

// AudioStatus reports the current state of the daemon acoustic chatter FFT monitor.
type AudioStatus struct {
	Running             bool          `json:"running"`
	ConfiguredInput     string        `json:"configured_input"`
	ActiveInput         string        `json:"active_input"`
	Backend             string        `json:"backend"`
	SampleRateHz        int           `json:"sample_rate_hz"`
	MaxHz               float64       `json:"max_hz"`
	RPM                 float64       `json:"rpm"`
	Flutes              int           `json:"flutes"`
	ToothFreqHz         float64       `json:"tooth_freq_hz"`
	AutoNudge           bool          `json:"auto_nudge"`
	ChatterThreshold    float64       `json:"chatter_threshold"`
	ChatterIndex        float64       `json:"chatter_index"`
	PeakChatterHz       float64       `json:"peak_chatter_hz"`
	ChatterActive       bool          `json:"chatter_active"`
	NudgeCount          int           `json:"nudge_count"`
	LastNudgeAt         string        `json:"last_nudge_at,omitempty"`
	LastError           string        `json:"last_error,omitempty"`
	StatusText          string        `json:"status_text"`
	ClipPct             float64       `json:"clip_pct,omitempty"`
	MicClipping         bool          `json:"mic_clipping,omitempty"`
	AcousticRPM         float64       `json:"acoustic_rpm,omitempty"`
	AcousticRPMDroopPct float64       `json:"acoustic_rpm_droop_pct,omitempty"`
	AcousticOverload    bool          `json:"acoustic_overload,omitempty"`
	Devices             []AudioDevice `json:"devices"`
}

var (
	hannWindow2048 [audioFFTSize]float64
	fftBitRev2048  [audioFFTSize]int
	fftTwiddleRe   [audioFFTSize / 2]float64
	fftTwiddleIm   [audioFFTSize / 2]float64

	avfDevicePattern  = regexp.MustCompile(`\[(\d+)\]\s+(.+)$`)
	alsaDevicePattern = regexp.MustCompile(`^card\s+(\d+):\s+[^[]+\[([^\]]+)\],\s+device\s+(\d+):\s+[^[]+\[([^\]]+)\]`)
)

func init() {
	for i := 0; i < audioFFTSize; i++ {
		hannWindow2048[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(audioFFTSize-1)))
	}
	const bits = 11 // 1 << 11 == 2048
	for i := 0; i < audioFFTSize; i++ {
		rev := 0
		x := i
		for b := 0; b < bits; b++ {
			rev = (rev << 1) | (x & 1)
			x >>= 1
		}
		fftBitRev2048[i] = rev
	}
	for k := 0; k < audioFFTSize/2; k++ {
		angle := -2.0 * math.Pi * float64(k) / float64(audioFFTSize)
		fftTwiddleRe[k] = math.Cos(angle)
		fftTwiddleIm[k] = math.Sin(angle)
	}
}

// computeFFT2048 runs a pure-Go iterative Radix-2 Cooley-Tukey FFT on up to 2048
// real PCM samples after applying a Hann window, returning the single-sided
// normalized magnitude spectrum across bins 0..1024.
func computeFFT2048(samples []float64) [audioFFTSize/2 + 1]float64 {
	var re [audioFFTSize]float64
	var im [audioFFTSize]float64
	limit := len(samples)
	if limit > audioFFTSize {
		limit = audioFFTSize
	}
	for i := 0; i < limit; i++ {
		re[fftBitRev2048[i]] = samples[i] * hannWindow2048[i]
	}

	for size := 2; size <= audioFFTSize; size <<= 1 {
		half := size >> 1
		step := audioFFTSize / size
		for start := 0; start < audioFFTSize; start += size {
			twIdx := 0
			for k := 0; k < half; k++ {
				wr := fftTwiddleRe[twIdx]
				wi := fftTwiddleIm[twIdx]
				twIdx += step

				even := start + k
				odd := even + half
				or := re[odd]*wr - im[odd]*wi
				oi := re[odd]*wi + im[odd]*wr

				re[odd] = re[even] - or
				im[odd] = im[even] - oi
				re[even] += or
				im[even] += oi
			}
		}
	}

	var mags [audioFFTSize/2 + 1]float64
	invN := 1.0 / float64(audioFFTSize)
	for k := 0; k <= audioFFTSize/2; k++ {
		mags[k] = math.Hypot(re[k], im[k]) * invN
	}
	return mags
}

func magnitudeToByte(mag float64) float64 {
	db := 20.0 * math.Log10(math.Max(mag, 1e-12))
	norm := (db - audioMinDecibels) / (audioMaxDecibels - audioMinDecibels)
	if norm < 0 {
		norm = 0
	} else if norm > 1 {
		norm = 1
	}
	return norm * 255.0
}

func computeRMSdB(samples []float64) float64 {
	if len(samples) == 0 {
		return -120.0
	}
	var sumSq float64
	for _, s := range samples {
		sumSq += s * s
	}
	rms := math.Sqrt(sumSq / float64(len(samples)))
	db := 20.0 * math.Log10(math.Max(rms, 1e-6))
	if db < -120.0 {
		db = -120.0
	}
	return math.Round(db*100) / 100
}

// computeClipPct returns the percentage of normalized PCM samples hitting
// full-scale saturation (|sample| >= 0.998, matching 16-bit |s| >= 32760).
func computeClipPct(samples []float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	clipped := 0
	for _, s := range samples {
		if math.Abs(s) >= 0.998 {
			clipped++
		}
	}
	return math.Round((float64(clipped)/float64(len(samples)))*10000) / 100
}

func localBinPeak(mags []float64, center, radius int) float64 {
	if center < 1 || center >= len(mags) {
		return 0
	}
	lo := center - radius
	if lo < 1 {
		lo = 1
	}
	hi := center + radius
	if hi >= len(mags) {
		hi = len(mags) - 1
	}
	best := 0.0
	for i := lo; i <= hi; i++ {
		if mags[i] > best {
			best = mags[i]
		}
	}
	return best
}

func localBandMedian(mags []float64, center, radius int) float64 {
	if center < 1 || center >= len(mags) {
		return 0
	}
	lo := center - radius
	if lo < 1 {
		lo = 1
	}
	hi := center + radius
	if hi >= len(mags) {
		hi = len(mags) - 1
	}
	n := hi - lo + 1
	if n <= 0 {
		return 0
	}
	buf := make([]float64, n)
	copy(buf, mags[lo:hi+1])
	slices.Sort(buf)
	if n%2 == 0 {
		return 0.5 * (buf[n/2-1] + buf[n/2])
	}
	return buf[n/2]
}

// estimateAcousticRPM finds the dominant spindle fundamental peak in
// [0.65 * f_spindle, 1.30 * f_spindle] using median-prominence gating,
// target-frequency lock, harmonic-product scoring (f + 2f), and log-parabolic
// bin interpolation.
func estimateAcousticRPM(mags []float64, targetRPM float64) (acousticRPM float64, bandRMSdB float64, ok bool) {
	rpm, db, _, ok := estimateAcousticRPMDetailed(mags, targetRPM)
	return rpm, db, ok
}

func estimateAcousticRPMDetailed(mags []float64, targetRPM float64) (acousticRPM float64, bandRMSdB float64, highConfidence bool, ok bool) {
	return estimateAcousticRPMForFlutes(mags, targetRPM, 1)
}

func estimateAcousticRPMForFlutes(mags []float64, targetRPM float64, flutes int) (acousticRPM float64, bandRMSdB float64, highConfidence bool, ok bool) {
	if targetRPM < 3000 || len(mags) < 4 {
		return 0, -120.0, false, false
	}
	if flutes < 1 {
		flutes = 1
	}
	binHz := float64(audioSampleRateHz) / float64(audioFFTSize)
	fSpindle := targetRPM / 60.0
	minBin := int(math.Floor(0.65 * fSpindle / binHz))
	if minBin < 1 {
		minBin = 1
	}
	maxBin := int(math.Ceil(1.30 * fSpindle / binHz))
	if maxBin > len(mags)-2 {
		maxBin = len(mags) - 2
	}
	if maxBin <= minBin {
		return 0, -120.0, false, false
	}

	count := maxBin - minBin + 1
	bandMags := make([]float64, count)
	var sumSq float64
	maxBandMag := 0.0
	for i := minBin; i <= maxBin; i++ {
		m := mags[i]
		bandMags[i-minBin] = m
		sumSq += m * m
		if m > maxBandMag {
			maxBandMag = m
		}
	}
	bandRMS := math.Sqrt(sumSq)
	bandRMSdB = math.Round(20.0*math.Log10(math.Max(bandRMS, 1e-9))*100) / 100
	if count == 0 || maxBandMag < 1e-4 {
		return 0, bandRMSdB, false, false
	}

	slices.Sort(bandMags)
	medianMag := bandMags[count/2]
	if count%2 == 0 && count >= 2 {
		medianMag = 0.5 * (bandMags[count/2-1] + bandMags[count/2])
	}
	effMedian := math.Max(medianMag, 1e-9)

	// 1. Check energy near f_target (within ±1.5 bins of fSpindle): if a genuine
	// local peak still sits at target frequency (prominence >= 3x median), stay
	// locked on f_target instead of jumping to low-frequency vacuum or stepper tones.
	tLo := int(math.Ceil((fSpindle - 1.5*binHz) / binHz))
	if tLo < minBin {
		tLo = minBin
	}
	tHi := int(math.Floor((fSpindle + 1.5*binHz) / binHz))
	if tHi > maxBin {
		tHi = maxBin
	}
	peakBin := -1
	peakMag := 0.0
	peakDivisor := 1.0
	lockedTarget := false
	for i := tLo; i <= tHi; i++ {
		m := mags[i]
		if m >= 1e-4 && m >= effMedian*3.0 && m >= mags[i-1] && m >= mags[i+1] {
			if m > peakMag {
				peakMag = m
				peakBin = i
				lockedTarget = true
			}
		}
	}

	// 1b. For multi-flute cutters (2F/3F) where tooth-pass energy (flutes * fSpindle)
	// dominates over 1*fSpindle, also lock on flutes*fSpindle when it sits sharply
	// on target above its own local neighborhood median.
	if !lockedTarget && flutes >= 2 {
		fTooth := fSpindle * float64(flutes)
		ftLo := int(math.Ceil((fTooth - 1.5*binHz) / binHz))
		ftHi := int(math.Floor((fTooth + 1.5*binHz) / binHz))
		if ftLo >= 1 && ftHi <= len(mags)-2 {
			ftMed := math.Max(localBandMedian(mags, (ftLo+ftHi)/2, 8), 1e-9)
			bestFT := 0.0
			bestFTBin := -1
			for i := ftLo; i <= ftHi; i++ {
				m := mags[i]
				if m >= 1e-4 && m >= ftMed*3.0 && m >= mags[i-1] && m >= mags[i+1] && m > bestFT {
					bestFT = m
					bestFTBin = i
				}
			}
			if bestFTBin > 0 {
				peakBin = bestFTBin
				peakMag = bestFT
				peakDivisor = float64(flutes)
				lockedTarget = true
			}
		}
	}

	// 2. Otherwise select the strongest harmonic-product local peak (mag(f) * mag(2f)
	// when 2f is inside Nyquist) so falling skirts of low-frequency vacuum tones at
	// minBin and non-spindle room tones without a second harmonic cannot win.
	if !lockedTarget {
		bestScore := -1.0
		for i := minBin; i <= maxBin; i++ {
			m1 := mags[i]
			if m1 < 1e-4 || m1 < effMedian*3.0 || m1 < mags[i-1] || m1 < mags[i+1] {
				continue
			}
			score := m1 * effMedian
			if 2*i < len(mags) {
				h2 := localBinPeak(mags, 2*i, 1)
				score = m1 * (h2 + effMedian)
			}
			if score > bestScore {
				bestScore = score
				peakBin = i
				peakMag = m1
			}
		}
	}

	if peakBin < 0 || peakMag < 1e-4 || (!lockedTarget && peakMag < effMedian*3.0) {
		return 0, bandRMSdB, false, false
	}

	// Determine harmonic confidence: locked on f_target, backed by a clear 2f/3f
	// harmonic peak above its own local neighborhood median, or strongly prominent (>= 5x median).
	h2Conf := false
	if !lockedTarget && 2*peakBin < len(mags) {
		h2 := localBinPeak(mags, 2*peakBin, 1)
		h2Med := math.Max(localBandMedian(mags, 2*peakBin, 6), 1e-9)
		h2Conf = h2 >= 1e-4 && h2 >= h2Med*2.5
	}
	h3Conf := false
	if !lockedTarget && 3*peakBin < len(mags) {
		h3 := localBinPeak(mags, 3*peakBin, 1)
		h3Med := math.Max(localBandMedian(mags, 3*peakBin, 6), 1e-9)
		h3Conf = h3 >= 1e-4 && h3 >= h3Med*2.5
	}
	highConfidence = lockedTarget || h2Conf || h3Conf || peakMag >= effMedian*5.0

	delta := 0.0
	if peakBin > 0 && peakBin < len(mags)-1 {
		yL := math.Log(math.Max(mags[peakBin-1], 1e-12))
		yC := math.Log(math.Max(mags[peakBin], 1e-12))
		yR := math.Log(math.Max(mags[peakBin+1], 1e-12))
		denom := yL - 2.0*yC + yR
		if denom < -1e-12 {
			delta = 0.5 * (yL - yR) / denom
			if delta < -0.5 {
				delta = -0.5
			} else if delta > 0.5 {
				delta = 0.5
			}
		}
	}
	peakHz := ((float64(peakBin) + delta) * binHz) / peakDivisor
	return math.Round(peakHz * 60.0), bandRMSdB, highConfidence, true
}

func analyzeChatterSpectrum(mags []float64, rpm float64, flutes int) (chatterIndex float64, peakHz float64, toothFreqHz float64) {
	if rpm <= 0 {
		rpm = audioDefaultRPM
	}
	if flutes < 1 {
		flutes = audioDefaultFlutes
	}
	binHz := float64(audioSampleRateHz) / float64(audioFFTSize)
	toothFreqHz = (rpm / 60.0) * float64(flutes)

	type harmonicBand struct {
		hz     float64
		window float64
		order  int
	}
	var harmonics []harmonicBand
	if toothFreqHz >= 20.0 {
		for k := 1; ; k++ {
			h := toothFreqHz * float64(k)
			win := audioHarmonicWindowHz
			if k >= 5 {
				win = audioHighHarmonicWindowHz
			}
			if h-win > audioChatterMaxHz {
				break
			}
			harmonics = append(harmonics, harmonicBand{hz: h, window: win, order: k})
		}
	}

	minBin := int(math.Floor(audioChatterMinHz / binHz))
	if minBin < 1 {
		minBin = 1
	}
	maxBin := int(math.Ceil(audioChatterMaxHz / binHz))
	if maxBin >= len(mags) {
		maxBin = len(mags) - 1
	}

	// Compute harmonicPeak starting from k=1 down to 120 Hz so 1-flute tools
	// (whose 1x/2x tooth frequencies sit below 400 Hz) still anchor harmonicPeak.
	harmonicPeak := 1.0
	harmMinBin := int(math.Floor(audioHarmonicMinHz / binHz))
	if harmMinBin < 1 {
		harmMinBin = 1
	}
	for _, hb := range harmonics {
		if hb.order > 4 || hb.hz < audioHarmonicMinHz {
			continue
		}
		lo := int(math.Floor((hb.hz - hb.window) / binHz))
		hi := int(math.Ceil((hb.hz + hb.window) / binHz))
		if lo < harmMinBin {
			lo = harmMinBin
		}
		if hi > maxBin {
			hi = maxBin
		}
		for i := lo; i <= hi; i++ {
			if mag := magnitudeToByte(mags[i]); mag > harmonicPeak {
				harmonicPeak = mag
			}
		}
	}

	var nonHarmonicEnergy float64
	var nonHarmonicCount int
	var maxNonHarmonic float64

	for i := minBin; i <= maxBin; i++ {
		hz := float64(i) * binHz
		mag := magnitudeToByte(mags[i])
		nearHarmonic := false
		for _, hb := range harmonics {
			if math.Abs(hz-hb.hz) <= hb.window {
				nearHarmonic = true
				break
			}
		}
		if nearHarmonic {
			if mag > harmonicPeak {
				harmonicPeak = mag
			}
		} else {
			nonHarmonicEnergy += mag
			nonHarmonicCount++
			if mag > maxNonHarmonic {
				maxNonHarmonic = mag
				peakHz = hz
			}
		}
	}

	avgFloor := 1.0
	if nonHarmonicCount > 0 {
		avgFloor = nonHarmonicEnergy / float64(nonHarmonicCount)
	}
	prominence := math.Max(0, maxNonHarmonic-avgFloor*1.35)
	ratio := prominence / math.Max(harmonicPeak*0.85, 45.0)
	chatterIndex = math.Max(0, math.Min(100.0, ratio*85.0))
	return math.Round(chatterIndex*100) / 100, math.Round(peakHz*100) / 100, math.Round(toothFreqHz*100) / 100
}

func downsampleSpectrumBins(mags []float64) []int {
	bins := make([]int, audioDisplayBins)
	for j := 0; j < audioDisplayBins; j++ {
		idx0 := j * 2
		idx1 := idx0 + 1
		var m float64
		if idx0 < len(mags) {
			m = mags[idx0]
		}
		if idx1 < len(mags) && mags[idx1] > m {
			m = mags[idx1]
		}
		bins[j] = int(math.Round(magnitudeToByte(m)))
	}
	return bins
}

type audioManager struct {
	ctrl *Controller

	runMu     sync.Mutex
	runCancel context.CancelFunc
	runDone   chan struct{}
	closed    bool

	mu               sync.Mutex
	configuredInput  string
	activeInput      string
	backend          string
	running          bool
	rpm              float64
	flutes           int
	autoNudge        bool
	chatterThreshold float64
	chatterIndex     float64
	peakChatterHz    float64
	chatterActive    bool
	nudgeCount          int
	lastNudgeAt         string
	lastError           string
	statusText          string
	clipPct              float64
	micClipping          bool
	acousticRPM          float64
	acousticRPMConfident bool
	acousticRPMDroopPct  float64
	acousticOverload     bool

	resetBaselineSeq atomic.Uint64

	sustainDuration  time.Duration
	cooldownDuration time.Duration

	cachedToolNum    int
	cachedToolFlutes int
	cachedToolAt     time.Time

	cachedDevices   []AudioDevice
	cachedDevicesAt time.Time

	subs map[chan AudioFrame]struct{}

	pcmSinkMu sync.RWMutex
	pcmSink   func([]byte)
}

func (am *audioManager) resetDSPBaseline() {
	if am == nil {
		return
	}
	am.resetBaselineSeq.Add(1)
}

func (am *audioManager) setPCMSink(fn func([]byte)) {
	am.pcmSinkMu.Lock()
	am.pcmSink = fn
	am.pcmSinkMu.Unlock()
}

func (am *audioManager) emitRawPCM(pcm []byte) {
	if len(pcm) == 0 {
		return
	}
	am.pcmSinkMu.RLock()
	fn := am.pcmSink
	am.pcmSinkMu.RUnlock()
	if fn != nil {
		fn(pcm)
	}
}

func (am *audioManager) isRunning() bool {
	am.mu.Lock()
	defer am.mu.Unlock()
	return am.running
}

func (am *audioManager) configuredSource() string {
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.activeInput != "" {
		return am.activeInput
	}
	return am.configuredInput
}

func newAudioManager(c *Controller, configuredInput string) *audioManager {
	return &audioManager{
		ctrl:             c,
		configuredInput:  strings.TrimSpace(configuredInput),
		rpm:              audioDefaultRPM,
		flutes:           audioDefaultFlutes,
		chatterThreshold: audioDefaultThreshold,
		statusText:       "Audio monitor standby.",
		sustainDuration:  audioDefaultSustain,
		cooldownDuration: audioDefaultCooldown,
		subs:             make(map[chan AudioFrame]struct{}),
	}
}

func parseAudioInput(input, configuredInput string, allowAnyFile bool) (backend, spec string, err error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", "", errors.New("audio input source is required")
	}
	if len(input) > 512 {
		return "", "", errors.New("audio input source exceeds 512 characters")
	}
	for _, r := range input {
		if r < 0x20 || r == 0x7f {
			return "", "", errors.New("audio input source contains invalid control characters")
		}
	}

	switch {
	case input == "sim://" || strings.HasPrefix(input, "sim://"):
		return "sim", strings.TrimPrefix(input, "sim://"), nil
	case strings.HasPrefix(input, "file:"):
		if !allowAnyFile && input != configuredInput {
			return "", "", errors.New("file audio input must be configured on the daemon command line")
		}
		spec = strings.TrimPrefix(input, "file:")
		if strings.TrimSpace(spec) == "" {
			return "", "", errors.New("file audio input path is empty")
		}
		return "file", spec, nil
	case strings.HasPrefix(input, "avfoundation:"):
		backend = "avfoundation"
		spec = strings.TrimPrefix(input, "avfoundation:")
	case strings.HasPrefix(input, "alsa:"):
		backend = "alsa"
		spec = strings.TrimPrefix(input, "alsa:")
	case strings.HasPrefix(input, "pulse:"):
		backend = "pulse"
		spec = strings.TrimPrefix(input, "pulse:")
	default:
		return "", "", errors.New("unsupported audio input backend; use sim://, file:, avfoundation:, alsa:, or pulse:")
	}

	if spec == "" {
		return "", "", fmt.Errorf("%s audio device specification is empty", backend)
	}
	if len(spec) > 128 {
		return "", "", fmt.Errorf("%s audio device specification exceeds 128 characters", backend)
	}
	if strings.HasPrefix(spec, "-") || strings.HasPrefix(strings.TrimSpace(spec), "-") {
		return "", "", errors.New("audio device specification must not start with '-'")
	}
	if strings.Contains(spec, "://") {
		return "", "", errors.New("audio device specification must not contain a URI scheme")
	}
	return backend, spec, nil
}

func validateAudioParams(rpm float64, flutes int, threshold float64) error {
	if rpm != 0 && (!finite(rpm) || rpm < 500 || rpm > 60000) {
		return errors.New("rpm must be between 500 and 60000")
	}
	if flutes != 0 && (flutes < 1 || flutes > 12) {
		return errors.New("flutes must be between 1 and 12")
	}
	if threshold != 0 && (!finite(threshold) || threshold < 10 || threshold > 100) {
		return errors.New("chatter_threshold must be between 10 and 100")
	}
	return nil
}

func (am *audioManager) effectiveParams() (rpm float64, flutes int, threshold float64, autoNudge bool) {
	am.mu.Lock()
	cfgRPM := am.rpm
	cfgFlutes := am.flutes
	threshold = am.chatterThreshold
	autoNudge = am.autoNudge
	cachedNum := am.cachedToolNum
	cachedFlutes := am.cachedToolFlutes
	cachedAt := am.cachedToolAt
	am.mu.Unlock()

	rpm = cfgRPM
	flutes = cfgFlutes

	if am.ctrl != nil {
		st := am.ctrl.Status()
		if st.Report != nil {
			if len(st.Report.Spindle) > 0 && finite(st.Report.Spindle[0]) && st.Report.Spindle[0] > 500 {
				rpm = math.Round(st.Report.Spindle[0])
			}
			if len(st.Report.Tool) > 0 && finite(st.Report.Tool[0]) {
				toolNum := int(math.Round(st.Report.Tool[0]))
				if toolNum > 0 {
					if toolNum == cachedNum && time.Since(cachedAt) < time.Second {
						if cachedFlutes > 0 {
							flutes = cachedFlutes
						}
					} else {
						foundFlutes := 0
						if td, err := am.ctrl.GetTool(toolNum); err == nil && td.Flutes > 0 {
							foundFlutes = td.Flutes
						}
						am.mu.Lock()
						am.cachedToolNum = toolNum
						am.cachedToolFlutes = foundFlutes
						am.cachedToolAt = time.Now()
						am.mu.Unlock()
						if foundFlutes > 0 {
							flutes = foundFlutes
						}
					}
				}
			}
		}
	}
	if rpm <= 0 {
		rpm = audioDefaultRPM
	}
	if flutes < 1 {
		flutes = audioDefaultFlutes
	}
	if threshold <= 0 {
		threshold = audioDefaultThreshold
	}
	return rpm, flutes, threshold, autoNudge
}

func (am *audioManager) status(ctx context.Context) AudioStatus {
	rpm, flutes, threshold, autoNudge := am.effectiveParams()
	toothHz := math.Round(((rpm/60.0)*float64(flutes))*100) / 100

	devices := am.devicesCached(ctx)

	am.mu.Lock()
	defer am.mu.Unlock()
	return AudioStatus{
		Running:             am.running,
		ConfiguredInput:     am.configuredInput,
		ActiveInput:         am.activeInput,
		Backend:             am.backend,
		SampleRateHz:        audioSampleRateHz,
		MaxHz:               audioMaxHz,
		RPM:                 rpm,
		Flutes:              flutes,
		ToothFreqHz:         toothHz,
		AutoNudge:           autoNudge,
		ChatterThreshold:    threshold,
		ChatterIndex:        am.chatterIndex,
		PeakChatterHz:       am.peakChatterHz,
		ChatterActive:       am.chatterActive,
		NudgeCount:          am.nudgeCount,
		LastNudgeAt:         am.lastNudgeAt,
		LastError:           am.lastError,
		StatusText:          am.statusText,
		ClipPct:             am.clipPct,
		MicClipping:         am.micClipping,
		AcousticRPM:         am.acousticRPM,
		AcousticRPMDroopPct: am.acousticRPMDroopPct,
		AcousticOverload:    am.acousticOverload,
		Devices:             devices,
	}
}

func (am *audioManager) devicesCached(ctx context.Context) []AudioDevice {
	am.mu.Lock()
	if am.cachedDevices != nil && time.Since(am.cachedDevicesAt) < audioDeviceCacheTTL {
		out := make([]AudioDevice, len(am.cachedDevices))
		copy(out, am.cachedDevices)
		am.mu.Unlock()
		return out
	}
	am.mu.Unlock()

	devices := am.listDevices(ctx)
	am.mu.Lock()
	am.cachedDevices = make([]AudioDevice, len(devices))
	copy(am.cachedDevices, devices)
	am.cachedDevicesAt = time.Now()
	am.mu.Unlock()
	return devices
}

func findFFmpegBinary() (string, error) {
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p, nil
	}
	for _, candidate := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg"} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func (am *audioManager) listDevices(ctx context.Context) []AudioDevice {
	if ctx == nil {
		ctx = context.Background()
	}
	devices := make([]AudioDevice, 0)

	am.mu.Lock()
	cfgInput := am.configuredInput
	am.mu.Unlock()

	if am.ctrl != nil && am.ctrl.Simulator() != nil {
		devices = append(devices, AudioDevice{
			ID:      "sim://",
			Name:    "Carvera Air Digital Twin (virtual mic)",
			Backend: "sim",
		})
	}
	if strings.HasPrefix(cfgInput, "file:") {
		filePath := strings.TrimPrefix(cfgInput, "file:")
		devices = append(devices, AudioDevice{
			ID:      cfgInput,
			Name:    filepath.Base(filePath) + " (configured WAV)",
			Backend: "file",
		})
	}

	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	switch runtime.GOOS {
	case "darwin":
		if ffmpegPath, err := findFFmpegBinary(); err == nil {
			cmd := exec.CommandContext(probeCtx, ffmpegPath, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "")
			out, _ := cmd.CombinedOutput()
			devices = append(devices, parseAVFoundationAudioDevices(string(out))...)
		}
	case "linux":
		if _, err := exec.LookPath("arecord"); err == nil {
			cmd := exec.CommandContext(probeCtx, "arecord", "-l")
			out, err := cmd.CombinedOutput()
			if err == nil {
				devices = append(devices, parseALSACaptureDevices(string(out))...)
			}
		}
	}
	return devices
}

func parseAVFoundationAudioDevices(output string) []AudioDevice {
	devices := make([]AudioDevice, 0)
	inAudio := false
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.Contains(line, "AVFoundation audio devices:") {
			inAudio = true
			continue
		}
		if strings.Contains(line, "AVFoundation video devices:") {
			inAudio = false
			continue
		}
		if !inAudio {
			continue
		}
		// Strip the leading "[AVFoundation indev @ 0x...]" tag before matching "[idx] Name".
		if idx := strings.Index(line, "] "); idx >= 0 && strings.HasPrefix(line, "[AVFoundation") {
			line = strings.TrimSpace(line[idx+2:])
		}
		m := avfDevicePattern.FindStringSubmatch(line)
		if len(m) == 3 {
			name := strings.TrimSpace(m[2])
			// FFmpeg 9+ appends "[uid:...]" to AVFoundation device lines.
			if uidIdx := strings.Index(name, "[uid:"); uidIdx >= 0 {
				name = strings.TrimSpace(name[:uidIdx])
			}
			devices = append(devices, AudioDevice{
				ID:      "avfoundation::" + m[1],
				Name:    name,
				Backend: "avfoundation",
			})
		}
	}
	return devices
}

func parseALSACaptureDevices(output string) []AudioDevice {
	devices := make([]AudioDevice, 0)
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		m := alsaDevicePattern.FindStringSubmatch(line)
		if len(m) == 5 {
			cardIdx := m[1]
			cardName := strings.TrimSpace(m[2])
			devIdx := m[3]
			devName := strings.TrimSpace(m[4])
			name := cardName
			if devName != "" && devName != cardName {
				name = cardName + " - " + devName
			}
			devices = append(devices, AudioDevice{
				ID:      fmt.Sprintf("alsa:plughw:%s,%s", cardIdx, devIdx),
				Name:    name,
				Backend: "alsa",
			})
		}
	}
	return devices
}

func (am *audioManager) subscribe() (<-chan AudioFrame, func()) {
	ch := make(chan AudioFrame, 4)
	am.mu.Lock()
	if am.closed {
		am.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	am.subs[ch] = struct{}{}
	am.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			am.mu.Lock()
			if _, ok := am.subs[ch]; ok {
				delete(am.subs, ch)
				close(ch)
			}
			am.mu.Unlock()
		})
	}
	return ch, unsub
}

func (am *audioManager) publishFrame(frame AudioFrame) {
	am.mu.Lock()
	for ch := range am.subs {
		select {
		case ch <- frame:
		default:
			// Drop frame for slow subscribers so the DSP loop never stalls.
		}
	}
	am.mu.Unlock()
}

func (am *audioManager) updateConfig(cfg AudioConfig) (AudioStatus, error) {
	if err := validateAudioParams(cfg.RPM, cfg.Flutes, cfg.ChatterThreshold); err != nil {
		return AudioStatus{}, err
	}

	am.mu.Lock()
	configured := am.configuredInput
	am.mu.Unlock()

	if strings.TrimSpace(cfg.Input) != "" {
		if _, _, err := parseAudioInput(cfg.Input, configured, false); err != nil {
			return AudioStatus{}, err
		}
	}

	am.mu.Lock()
	if cfg.RPM > 0 {
		am.rpm = cfg.RPM
	}
	if cfg.Flutes > 0 {
		am.flutes = cfg.Flutes
	}
	if cfg.ChatterThreshold > 0 {
		am.chatterThreshold = cfg.ChatterThreshold
	}
	am.autoNudge = cfg.AutoNudge
	if strings.TrimSpace(cfg.Input) != "" && !am.running {
		am.activeInput = strings.TrimSpace(cfg.Input)
	}
	am.mu.Unlock()

	return am.status(context.Background()), nil
}

func (am *audioManager) stopLocked() {
	if am.runCancel != nil {
		am.runCancel()
		am.runCancel = nil
	}
	done := am.runDone
	am.runDone = nil
	if done != nil {
		<-done
	}
}

func (am *audioManager) stop() AudioStatus {
	am.runMu.Lock()
	am.stopLocked()
	am.mu.Lock()
	am.running = false
	am.chatterIndex = 0
	am.peakChatterHz = 0
	am.chatterActive = false
	am.clipPct = 0
	am.micClipping = false
	am.acousticRPM = 0
	am.acousticRPMConfident = false
	am.acousticRPMDroopPct = 0
	am.acousticOverload = false
	am.statusText = "Audio monitor stopped."
	am.mu.Unlock()
	am.runMu.Unlock()
	return am.status(context.Background())
}

func (am *audioManager) close() {
	am.runMu.Lock()
	am.mu.Lock()
	am.closed = true
	am.mu.Unlock()

	am.stopLocked()

	am.mu.Lock()
	am.running = false
	for ch := range am.subs {
		delete(am.subs, ch)
		close(ch)
	}
	am.mu.Unlock()
	am.runMu.Unlock()
}

func (am *audioManager) start(ctx context.Context, req AudioConfig, allowAnyFile bool) (AudioStatus, error) {
	if err := validateAudioParams(req.RPM, req.Flutes, req.ChatterThreshold); err != nil {
		return AudioStatus{}, err
	}

	am.runMu.Lock()
	defer am.runMu.Unlock()

	am.mu.Lock()
	if am.closed {
		am.mu.Unlock()
		return AudioStatus{}, errors.New("audio manager is closed")
	}
	configured := am.configuredInput
	input := strings.TrimSpace(req.Input)
	if input == "" {
		if am.activeInput != "" {
			input = am.activeInput
		} else {
			input = am.configuredInput
		}
	}
	am.mu.Unlock()

	if input == "" {
		if devices := am.devicesCached(ctx); len(devices) > 0 {
			input = devices[0].ID
		}
	}

	backend, spec, err := parseAudioInput(input, configured, allowAnyFile)
	if err != nil {
		return AudioStatus{}, err
	}

	var wavSamples []float64
	if backend == "file" {
		wavSamples, _, err = loadWAVMono16k(spec)
		if err != nil {
			return AudioStatus{}, err
		}
	} else if backend == "sim" {
		if am.ctrl == nil || am.ctrl.Simulator() == nil {
			return AudioStatus{}, errors.New("sim:// audio requires an attached simulator")
		}
	} else {
		if _, err := findFFmpegBinary(); err != nil {
			return AudioStatus{}, fmt.Errorf("ffmpeg is required for %s audio capture: %w", backend, err)
		}
	}

	am.stopLocked()

	parentCtx := context.Background()
	if am.ctrl != nil && am.ctrl.ctx != nil {
		parentCtx = am.ctrl.ctx
	} else if ctx != nil {
		parentCtx = ctx
	}
	runCtx, runCancel := context.WithCancel(parentCtx)
	runDone := make(chan struct{})
	am.runCancel = runCancel
	am.runDone = runDone

	am.mu.Lock()
	if req.RPM > 0 {
		am.rpm = req.RPM
	}
	if req.Flutes > 0 {
		am.flutes = req.Flutes
	}
	if req.ChatterThreshold > 0 {
		am.chatterThreshold = req.ChatterThreshold
	}
	if req.AutoNudge {
		am.autoNudge = true
	}
	am.activeInput = input
	am.backend = backend
	am.running = true
	am.lastError = ""
	am.chatterIndex = 0
	am.peakChatterHz = 0
	am.chatterActive = false
	am.clipPct = 0
	am.micClipping = false
	am.acousticRPM = 0
	am.acousticRPMConfident = false
	am.acousticRPMDroopPct = 0
	am.acousticOverload = false
	am.statusText = fmt.Sprintf("Daemon capture active (%s) · live FFT 0–4000 Hz.", input)
	am.mu.Unlock()

	go func() {
		defer close(runDone)
		defer runCancel()
		am.captureLoop(runCtx, backend, spec, wavSamples)
	}()

	return am.status(ctx), nil
}

func (am *audioManager) captureLoop(ctx context.Context, backend, spec string, wavSamples []float64) {
	var nudgeWG sync.WaitGroup
	defer nudgeWG.Wait()

	state := &dspState{
		am:      am,
		nudgeWG: &nudgeWG,
	}

	var err error
	if backend == "file" {
		err = am.runWAVLoop(ctx, wavSamples, state)
	} else if backend == "sim" {
		err = am.runSimLoop(ctx, state)
	} else {
		err = am.runFFmpegLoop(ctx, backend, spec, state)
	}

	am.mu.Lock()
	am.running = false
	if err != nil && ctx.Err() == nil {
		am.lastError = err.Error()
		am.statusText = fmt.Sprintf("Audio capture error: %s", err.Error())
	}
	am.mu.Unlock()
}

func (am *audioManager) runWAVLoop(ctx context.Context, samples []float64, state *dspState) error {
	if len(samples) == 0 {
		return errors.New("WAV file contains no audio samples")
	}
	window := make([]float64, audioFFTSize)
	pos := 0
	fill := func(dst []float64) {
		for i := range dst {
			dst[i] = samples[pos]
			pos++
			if pos >= len(samples) {
				pos = 0
			}
		}
	}

	// Fill the initial 2048-sample window and emit the first frame immediately.
	fill(window)
	state.processWindow(ctx, window, time.Now().UTC())

	hop := make([]float64, audioHopSize)
	pcmBuf := make([]byte, audioHopSize*2)
	tick := time.NewTicker(64 * time.Millisecond) // 1024 samples / 16000 Hz = 64ms
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			fill(hop)
			for i, v := range hop {
				clamped := math.Max(-1.0, math.Min(1.0, v))
				s16 := int16(math.Round(clamped * 32767.0))
				binary.LittleEndian.PutUint16(pcmBuf[i*2:i*2+2], uint16(s16))
			}
			am.emitRawPCM(pcmBuf)
			copy(window, window[audioHopSize:])
			copy(window[audioFFTSize-audioHopSize:], hop)
			state.processWindow(ctx, window, now.UTC())
		}
	}
}

func (am *audioManager) runSimLoop(ctx context.Context, state *dspState) error {
	if am.ctrl == nil {
		return errors.New("sim:// audio requires a controller")
	}
	sim := am.ctrl.Simulator()
	if sim == nil {
		return errors.New("sim:// audio requires an attached simulator")
	}
	stream := sim.NewAudioStream(ctx)
	defer stream.Close()

	rawHop := make([]byte, audioHopSize*2)
	window := make([]float64, audioFFTSize)
	filled := 0

	for {
		_, readErr := io.ReadFull(stream, rawHop)
		if readErr != nil {
			if ctx.Err() != nil || errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
				return nil
			}
			return readErr
		}
		am.emitRawPCM(rawHop)
		if filled < audioFFTSize {
			offset := filled
			for i := 0; i < audioHopSize && offset+i < audioFFTSize; i++ {
				s := int16(binary.LittleEndian.Uint16(rawHop[i*2 : i*2+2]))
				window[offset+i] = float64(s) / 32768.0
			}
			filled += audioHopSize
			if filled >= audioFFTSize {
				state.processWindow(ctx, window, time.Now().UTC())
			}
			continue
		}

		copy(window, window[audioHopSize:])
		base := audioFFTSize - audioHopSize
		for i := 0; i < audioHopSize; i++ {
			s := int16(binary.LittleEndian.Uint16(rawHop[i*2 : i*2+2]))
			window[base+i] = float64(s) / 32768.0
		}
		state.processWindow(ctx, window, time.Now().UTC())
	}
}

func (am *audioManager) runFFmpegLoop(ctx context.Context, backend, spec string, state *dspState) error {
	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		return fmt.Errorf("ffmpeg is required for %s audio capture: %w", backend, err)
	}
	const (
		minBackoff = 1 * time.Second
		maxBackoff = 15 * time.Second
	)
	backoff := minBackoff

	for {
		startedAt := time.Now()
		runErr := am.runFFmpegCaptureOnce(ctx, ffmpegPath, backend, spec, state)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(startedAt) >= 10*time.Second {
			backoff = minBackoff
		}

		am.mu.Lock()
		activeInput := am.activeInput
		if runErr != nil {
			am.lastError = runErr.Error()
		}
		am.statusText = fmt.Sprintf("Audio capture interrupted (%s); restarting in %s...", activeInput, backoff)
		am.mu.Unlock()

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}

		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (am *audioManager) runFFmpegCaptureOnce(ctx context.Context, ffmpegPath, backend, spec string, state *dspState) error {
	args := []string{
		"-nostdin",
		"-loglevel", "error",
		"-f", backend,
		"-i", spec,
		"-ac", "1",
		"-ar", fmt.Sprintf("%d", audioSampleRateHz),
		"-f", "s16le",
		"pipe:1",
	}
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	rawHop := make([]byte, audioHopSize*2)
	window := make([]float64, audioFFTSize)
	filled := 0
	restoredStatus := false

	var readErr error
	for {
		_, readErr = io.ReadFull(stdout, rawHop)
		if readErr != nil {
			break
		}
		if !restoredStatus {
			restoredStatus = true
			am.mu.Lock()
			if am.lastError != "" {
				am.lastError = ""
				am.statusText = fmt.Sprintf("Daemon capture active (%s) · live FFT 0–4000 Hz.", am.activeInput)
			}
			am.mu.Unlock()
		}
		am.emitRawPCM(rawHop)
		if filled < audioFFTSize {
			offset := filled
			for i := 0; i < audioHopSize && offset+i < audioFFTSize; i++ {
				s := int16(binary.LittleEndian.Uint16(rawHop[i*2 : i*2+2]))
				window[offset+i] = float64(s) / 32768.0
			}
			filled += audioHopSize
			if filled >= audioFFTSize {
				state.processWindow(ctx, window, time.Now().UTC())
			}
			continue
		}

		copy(window, window[audioHopSize:])
		base := audioFFTSize - audioHopSize
		for i := 0; i < audioHopSize; i++ {
			s := int16(binary.LittleEndian.Uint16(rawHop[i*2 : i*2+2]))
			window[base+i] = float64(s) / 32768.0
		}
		state.processWindow(ctx, window, time.Now().UTC())
	}

	_ = stdout.Close()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	errMsg := strings.TrimSpace(stderrBuf.String())
	if len(errMsg) > 512 {
		errMsg = errMsg[:512]
	}
	if errMsg != "" {
		return fmt.Errorf("ffmpeg (%s): %s", backend, errMsg)
	}
	if waitErr != nil {
		return fmt.Errorf("ffmpeg (%s) exited: %w", backend, waitErr)
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return readErr
	}
	return errors.New("ffmpeg audio stream ended unexpectedly")
}

type dspState struct {
	am                  *audioManager
	nudgeWG             *sync.WaitGroup
	nudging             atomic.Bool
	smoothed            [audioFFTSize/2 + 1]float64
	hasSmoothed         bool
	highSince           time.Time
	lastNudgeTime       time.Time
	silentFrames        int
	warnedSilent        bool
	droopFrames         int
	clipSurgeFrames     int
	fundBandBaselineDB  float64
	hasFundBandBaseline bool
	lastBaselineSeq     uint64
	lastTargetRPM       float64
	idleSince           time.Time
	spindleSettled      bool
	overloadLatched     bool
	lastOverloadAlertAt time.Time
}

const (
	audioNoiseGateMinDB = -52.0
	audioNoiseGateMaxDB = -42.0
)

func applyChatterRMSFloor(chatterIndex, rmsDB float64) float64 {
	if rmsDB <= audioNoiseGateMinDB {
		return 0
	}
	if rmsDB >= audioNoiseGateMaxDB {
		return chatterIndex
	}
	scale := (rmsDB - audioNoiseGateMinDB) / (audioNoiseGateMaxDB - audioNoiseGateMinDB)
	return math.Round(chatterIndex*scale*100) / 100
}

func (d *dspState) resetFundamentalBaseline() {
	d.hasFundBandBaseline = false
	d.fundBandBaselineDB = 0
	d.clipSurgeFrames = 0
}

func (d *dspState) processWindow(ctx context.Context, window []float64, now time.Time) {
	mags := computeFFT2048(window)
	if !d.hasSmoothed {
		d.smoothed = mags
		d.hasSmoothed = true
	} else {
		for i := range mags {
			d.smoothed[i] = audioSmoothingAlpha*d.smoothed[i] + (1.0-audioSmoothingAlpha)*mags[i]
		}
	}

	rpm, flutes, threshold, autoNudge := d.am.effectiveParams()
	rmsDB := computeRMSdB(window)
	clipPct := computeClipPct(window)
	micClipping := clipPct > 1.0
	chatterIndex, peakHz, toothHz := analyzeChatterSpectrum(d.smoothed[:], rpm, flutes)
	chatterIndex = applyChatterRMSFloor(chatterIndex, rmsDB)

	d.am.mu.Lock()
	backend := d.am.backend
	d.am.mu.Unlock()

	if seq := d.am.resetBaselineSeq.Load(); seq != d.lastBaselineSeq {
		d.lastBaselineSeq = seq
		d.resetFundamentalBaseline()
		d.spindleSettled = false
		d.droopFrames = 0
		d.overloadLatched = false
	}

	// On live microphone capture connected to a machine, suppress chatter
	// alerts and auto-nudge whenever the spindle is not actively cutting
	// (e.g. Idle, Tool change wait, or M490.2 tool-setter probing with RPM=0).
	cuttingActive := true
	targetRPM := rpm
	liveRPM := rpm
	hasLiveTach := false
	livePWM := 0.0
	hasLivePWM := false
	if backend != "file" && d.am.ctrl != nil {
		st := d.am.ctrl.Status()
		if st.Connected && st.Report != nil {
			liveRPM = 0.0
			if len(st.Report.Spindle) > 0 && finite(st.Report.Spindle[0]) {
				liveRPM = st.Report.Spindle[0]
				hasLiveTach = true
			}
			if len(st.Report.Spindle) >= 2 && finite(st.Report.Spindle[1]) && st.Report.Spindle[1] >= 3000 {
				tRPM := st.Report.Spindle[1]
				if len(st.Report.Spindle) >= 3 && finite(st.Report.Spindle[2]) && st.Report.Spindle[2] > 0 {
					tRPM = tRPM * (st.Report.Spindle[2] / 100.0)
				}
				targetRPM = tRPM
			}
			if rawPWM := strings.TrimSpace(st.Report.Fields["PWM"]); rawPWM != "" {
				if parsed, err := strconv.ParseFloat(rawPWM, 64); err == nil && finite(parsed) && parsed >= 0 {
					livePWM = parsed
					hasLivePWM = true
				}
			}
			liveFeed := 0.0
			if len(st.Report.Feed) > 0 && finite(st.Report.Feed[0]) {
				liveFeed = st.Report.Feed[0]
			}
			cuttingActive = st.Report.State == "Run" && liveRPM >= 1000 && liveFeed > 0
		}
		if backend == "sim" {
			if sim := d.am.ctrl.Simulator(); sim != nil {
				cs := sim.ChaosSnapshot()
				if cs.SpindleTrueRPM >= 1000 || cs.ChatterActive || cs.BoggingActive {
					cuttingActive = true
					liveRPM = cs.SpindleTrueRPM
					hasLiveTach = true
				}
				if targetRPM < 3000 && cs.SpindleTarget >= 3000 {
					targetRPM = cs.SpindleTarget
				}
			}
		}
	}

	// Reset fundamental-band baseline on target RPM step changes or prolonged idle (>10 s).
	if targetRPM >= 3000 {
		if d.lastTargetRPM > 0 && math.Abs(targetRPM-d.lastTargetRPM) > 250 {
			d.resetFundamentalBaseline()
			if targetRPM > d.lastTargetRPM+250 {
				d.spindleSettled = false
			}
		}
		d.lastTargetRPM = targetRPM
	}
	if !cuttingActive {
		if d.idleSince.IsZero() {
			d.idleSince = now
		} else if now.Sub(d.idleSince) > audioBaselineIdleReset {
			d.resetFundamentalBaseline()
		}
		d.spindleSettled = false
		chatterIndex = 0
		peakHz = 0
	} else {
		d.idleSince = time.Time{}
		if backend == "file" || !hasLiveTach {
			d.spindleSettled = true
		} else if targetRPM >= 3000 && liveRPM >= targetRPM*0.90 {
			d.spindleSettled = true
		}
	}
	chatterActive := cuttingActive && chatterIndex >= threshold

	// Track acoustic spindle fundamental RPM and overload precursors
	// (fast 64 ms response without the Carvera Air firmware's 2.5 s LPF lag).
	var acousticRPM, acousticRPMDroopPct float64
	var acousticRPMConfident bool
	var acousticOverload bool
	var overloadMsg string
	if cuttingActive && targetRPM >= 3000 {
		estRPM, bandRMSdB, highConf, hasEst := estimateAcousticRPMForFlutes(mags[:], targetRPM, flutes)
		if hasEst {
			acousticRPM = estRPM
			acousticRPMConfident = highConf
			if acousticRPM < targetRPM {
				acousticRPMDroopPct = math.Round(((targetRPM-acousticRPM)/targetRPM)*1000) / 10
			}
		}

		// Gate acoustic_overload on settled spindle speed (liveRPM >= 90% of target
		// after spin-up) and require >= 8 consecutive high-confidence frames (~0.5 s),
		// or >= 3 frames when corroborated by live tach droop or high ESC PWM.
		// When live Hall-effect tach confirms the spindle is steady within 2% of target
		// and ESC PWM is below 0.78, suppress uncorroborated acoustic droop alerts caused
		// by off-target vacuum or stepper tones.
		if d.spindleSettled {
			if hasEst && highConf && acousticRPMDroopPct >= 12.0 {
				d.droopFrames++
			} else {
				d.droopFrames = 0
			}

			// Track rolling cutting baseline in the spindle fundamental band during non-clipping frames.
			if bandRMSdB > -80.0 && clipPct < 5.0 {
				if !d.hasFundBandBaseline {
					d.fundBandBaselineDB = bandRMSdB
					d.hasFundBandBaseline = true
				} else {
					d.fundBandBaselineDB = 0.95*d.fundBandBaselineDB + 0.05*bandRMSdB
				}
			}

			bandSurgeDB := 0.0
			if d.hasFundBandBaseline {
				bandSurgeDB = bandRMSdB - d.fundBandBaselineDB
			}
			if clipPct >= 25.0 && d.hasFundBandBaseline && bandSurgeDB >= 9.0 {
				d.clipSurgeFrames++
			} else {
				d.clipSurgeFrames = 0
			}

			tachCorroborated := hasLiveTach && liveRPM < targetRPM*0.95
			pwmCorroborated := hasLivePWM && livePWM >= 0.80
			tachHealthy := hasLiveTach && liveRPM >= targetRPM*0.98 && (!hasLivePWM || livePWM < 0.78)
			droopOverload := (!tachHealthy && d.droopFrames >= audioOverloadDroopFrames) ||
				(d.droopFrames >= audioOverloadCorrobFrames && (tachCorroborated || pwmCorroborated))
			clipSurgeOverload := d.clipSurgeFrames >= 4
			acousticOverload = droopOverload || clipSurgeOverload
			if acousticOverload {
				switch {
				case droopOverload && clipSurgeOverload:
					overloadMsg = fmt.Sprintf(
						"Acoustic overload: spindle fundamental bogged to %.0f RPM (%.1f%% below %.0f RPM target) with %.1f%% mic clipping and +%.1f dB surge",
						acousticRPM, acousticRPMDroopPct, targetRPM, clipPct, bandSurgeDB,
					)
				case droopOverload:
					overloadMsg = fmt.Sprintf(
						"Acoustic overload: spindle fundamental bogged to %.0f RPM (%.1f%% below %.0f RPM target for %d consecutive frames)",
						acousticRPM, acousticRPMDroopPct, targetRPM, d.droopFrames,
					)
				default:
					overloadMsg = fmt.Sprintf(
						"Acoustic overload: sustained microphone clipping (%.1f%%) with +%.1f dB spindle-band RMS surge above cutting baseline",
						clipPct, bandSurgeDB,
					)
				}
			}
		} else {
			d.droopFrames = 0
			d.clipSurgeFrames = 0
			d.overloadLatched = false
		}
	} else {
		d.droopFrames = 0
		d.clipSurgeFrames = 0
		d.overloadLatched = false
	}

	if acousticOverload && !d.overloadLatched {
		d.overloadLatched = true
		if d.am.ctrl != nil && (d.lastOverloadAlertAt.IsZero() || now.Sub(d.lastOverloadAlertAt) >= 20*time.Second) {
			d.lastOverloadAlertAt = now
			d.am.ctrl.RecordExternalWatchdogAlert("acoustic_overload", "critical", overloadMsg)
		}
	} else if !acousticOverload {
		d.overloadLatched = false
	}

	bins := downsampleSpectrumBins(d.smoothed[:])

	d.am.mu.Lock()
	d.am.chatterIndex = chatterIndex
	d.am.peakChatterHz = peakHz
	d.am.chatterActive = chatterActive
	d.am.clipPct = clipPct
	d.am.micClipping = micClipping
	d.am.acousticRPM = acousticRPM
	d.am.acousticRPMConfident = acousticRPMConfident
	d.am.acousticRPMDroopPct = acousticRPMDroopPct
	d.am.acousticOverload = acousticOverload
	if backend == "avfoundation" {
		if rmsDB <= -119.0 {
			d.silentFrames++
			if d.silentFrames >= 32 && !d.warnedSilent {
				d.warnedSilent = true
				d.am.statusText = "Daemon capture active (-120 dB digital silence) · check macOS Privacy & Security → Microphone permission."
			}
		} else {
			d.silentFrames = 0
			if d.warnedSilent {
				d.warnedSilent = false
				d.am.statusText = fmt.Sprintf("Daemon capture active (%s) · live FFT 0–4000 Hz.", d.am.activeInput)
			}
		}
	}
	nudgeCount := d.am.nudgeCount
	statusText := d.am.statusText
	sustain := d.am.sustainDuration
	cooldown := d.am.cooldownDuration
	d.am.mu.Unlock()

	if autoNudge && chatterActive {
		if d.highSince.IsZero() {
			d.highSince = now
		}
		if now.Sub(d.highSince) >= sustain && (d.lastNudgeTime.IsZero() || now.Sub(d.lastNudgeTime) >= cooldown) {
			if d.nudging.CompareAndSwap(false, true) {
				d.lastNudgeTime = now
				d.highSince = time.Time{}
				d.nudgeWG.Add(1)
				go func(ci, phz, thresh, ft, r float64, fl int) {
					defer d.nudgeWG.Done()
					defer d.nudging.Store(false)
					d.am.executeAutoNudge(ctx, ci, phz, thresh, ft, r, fl)
				}(chatterIndex, peakHz, threshold, toothHz, rpm, flutes)
			}
		}
	} else {
		d.highSince = time.Time{}
	}

	frame := AudioFrame{
		Timestamp:           now,
		SampleRateHz:        audioSampleRateHz,
		MaxHz:               audioMaxHz,
		Bins:                bins,
		RMSdB:               rmsDB,
		RPM:                 rpm,
		Flutes:              flutes,
		ToothFreqHz:         toothHz,
		ChatterIndex:        chatterIndex,
		PeakChatterHz:       peakHz,
		ChatterActive:       chatterActive,
		NudgeCount:          nudgeCount,
		StatusText:          statusText,
		ClipPct:             clipPct,
		MicClipping:         micClipping,
		AcousticRPM:         acousticRPM,
		AcousticRPMDroopPct: acousticRPMDroopPct,
		AcousticOverload:    acousticOverload,
	}
	d.am.publishFrame(frame)
	if d.am.ctrl != nil {
		d.am.ctrl.RecordAcousticSample(AcousticSample{
			At:                  now,
			RMSdB:               rmsDB,
			ChatterIndex:        chatterIndex,
			PeakChatterHz:       peakHz,
			ChatterActive:       chatterActive,
			ToothFreqHz:         toothHz,
			NudgeCount:          nudgeCount,
			ClipPct:             clipPct,
			MicClipping:         micClipping,
			AcousticRPM:         acousticRPM,
			AcousticRPMDroopPct: acousticRPMDroopPct,
			AcousticOverload:    acousticOverload,
		})
	}
}

func (am *audioManager) executeAutoNudge(ctx context.Context, chatterIndex, peakHz, threshold, toothHz, rpm float64, flutes int) {
	if am.ctrl == nil {
		return
	}
	am.mu.Lock()
	backend := am.backend
	am.mu.Unlock()

	currentFeedPct := 100
	st := am.ctrl.Status()
	if backend != "file" {
		if st.Report == nil || st.Report.State != "Run" {
			am.mu.Lock()
			am.statusText = fmt.Sprintf("Chatter %.0f at %.0f Hz; auto-nudge skipped: machine is not cutting.", chatterIndex, peakHz)
			am.mu.Unlock()
			return
		}
		liveRPM := 0.0
		if len(st.Report.Spindle) > 0 && finite(st.Report.Spindle[0]) {
			liveRPM = st.Report.Spindle[0]
		}
		liveFeed := 0.0
		if len(st.Report.Feed) > 0 && finite(st.Report.Feed[0]) {
			liveFeed = st.Report.Feed[0]
		}
		if liveRPM < 1000 || liveFeed <= 0 {
			am.mu.Lock()
			am.statusText = fmt.Sprintf("Chatter %.0f at %.0f Hz; auto-nudge skipped: spindle is not cutting.", chatterIndex, peakHz)
			am.mu.Unlock()
			return
		}
	}
	if st.Report != nil && len(st.Report.Feed) >= 3 && finite(st.Report.Feed[2]) && st.Report.Feed[2] > 0 {
		currentFeedPct = int(math.Round(st.Report.Feed[2]))
	}
	targetPct := currentFeedPct - 10
	if targetPct < 50 {
		targetPct = 50
	}

	nudgeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	res, err := am.ctrl.SetFeedOverride(nudgeCtx, targetPct)
	if err != nil {
		am.mu.Lock()
		am.statusText = fmt.Sprintf("Chatter %.0f at %.0f Hz; auto-nudge skipped: %s", chatterIndex, peakHz, err.Error())
		am.mu.Unlock()
		return
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	am.mu.Lock()
	am.nudgeCount++
	count := am.nudgeCount
	am.lastNudgeAt = nowStr
	am.statusText = fmt.Sprintf("Auto-nudge sent: feed override stepped down to %d%% (M220).", res.Observed)
	am.mu.Unlock()

	if am.ctrl.Events != nil {
		am.ctrl.Events.Publish("chatter_alert", map[string]any{
			"chatter_index":     chatterIndex,
			"peak_chatter_hz":   peakHz,
			"threshold":         threshold,
			"tooth_freq_hz":     toothHz,
			"rpm":               rpm,
			"flutes":            flutes,
			"requested_percent": targetPct,
			"observed_percent":  res.Observed,
			"nudge_count":       count,
			"command":           res.Command,
		})
	}
}

func loadWAVMono16k(path string) ([]float64, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("open WAV file: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, audioMaxWAVBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("read WAV file: %w", err)
	}
	if len(data) > audioMaxWAVBytes {
		return nil, 0, fmt.Errorf("WAV file exceeds %d byte limit", audioMaxWAVBytes)
	}
	return decodeWAVMono16k(data)
}

func decodeWAVMono16k(data []byte) ([]float64, int, error) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, 0, errors.New("invalid WAV file: missing RIFF/WAVE header")
	}

	var (
		hasFmt        bool
		hasData       bool
		audioFormat   uint16
		numChannels   uint16
		sampleRate    uint32
		bitsPerSample uint16
		pcmBytes      []byte
	)

	offset := 12
	for offset+8 <= len(data) {
		chunkID := string(data[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if chunkSize < 0 || offset+chunkSize > len(data) {
			return nil, 0, errors.New("invalid WAV file: truncated chunk")
		}
		payload := data[offset : offset+chunkSize]
		switch chunkID {
		case "fmt ":
			if len(payload) < 16 {
				return nil, 0, errors.New("invalid WAV file: short fmt chunk")
			}
			audioFormat = binary.LittleEndian.Uint16(payload[0:2])
			numChannels = binary.LittleEndian.Uint16(payload[2:4])
			sampleRate = binary.LittleEndian.Uint32(payload[4:8])
			bitsPerSample = binary.LittleEndian.Uint16(payload[14:16])
			hasFmt = true
		case "data":
			pcmBytes = payload
			hasData = true
		}
		offset += chunkSize
		if chunkSize&1 == 1 && offset < len(data) {
			offset++
		}
	}

	if !hasFmt || !hasData {
		return nil, 0, errors.New("invalid WAV file: missing fmt or data chunk")
	}
	if numChannels < 1 || numChannels > 8 {
		return nil, 0, fmt.Errorf("unsupported WAV channel count: %d", numChannels)
	}
	if sampleRate < 1000 || sampleRate > 384000 {
		return nil, 0, fmt.Errorf("unsupported WAV sample rate: %d Hz", sampleRate)
	}

	bytesPerSample := int(bitsPerSample) / 8
	if bytesPerSample <= 0 {
		return nil, 0, fmt.Errorf("unsupported WAV bit depth: %d", bitsPerSample)
	}
	frameBytes := bytesPerSample * int(numChannels)
	numFrames := len(pcmBytes) / frameBytes
	if numFrames == 0 {
		return nil, 0, errors.New("WAV file contains no sample frames")
	}

	mono := make([]float64, numFrames)
	invCh := 1.0 / float64(numChannels)

	switch {
	case audioFormat == 1 && bitsPerSample == 16:
		for i := 0; i < numFrames; i++ {
			var acc float64
			base := i * frameBytes
			for ch := 0; ch < int(numChannels); ch++ {
				off := base + ch*2
				s := int16(binary.LittleEndian.Uint16(pcmBytes[off : off+2]))
				acc += float64(s) / 32768.0
			}
			mono[i] = acc * invCh
		}
	case audioFormat == 1 && bitsPerSample == 8:
		for i := 0; i < numFrames; i++ {
			var acc float64
			base := i * frameBytes
			for ch := 0; ch < int(numChannels); ch++ {
				acc += (float64(pcmBytes[base+ch]) - 128.0) / 128.0
			}
			mono[i] = acc * invCh
		}
	case audioFormat == 3 && bitsPerSample == 32:
		for i := 0; i < numFrames; i++ {
			var acc float64
			base := i * frameBytes
			for ch := 0; ch < int(numChannels); ch++ {
				off := base + ch*4
				bits := binary.LittleEndian.Uint32(pcmBytes[off : off+4])
				acc += float64(math.Float32frombits(bits))
			}
			mono[i] = acc * invCh
		}
	default:
		return nil, 0, fmt.Errorf("unsupported WAV encoding: format=%d bits=%d", audioFormat, bitsPerSample)
	}

	resampled := resampleLinear(mono, int(sampleRate), audioSampleRateHz)
	return resampled, int(sampleRate), nil
}

func resampleLinear(samples []float64, fromRate, toRate int) []float64 {
	if fromRate == toRate || len(samples) == 0 {
		out := make([]float64, len(samples))
		copy(out, samples)
		return out
	}
	outLen := int(math.Round(float64(len(samples)) * float64(toRate) / float64(fromRate)))
	if outLen < 1 {
		outLen = 1
	}
	out := make([]float64, outLen)
	ratio := float64(fromRate) / float64(toRate)
	lastIdx := len(samples) - 1
	for i := 0; i < outLen; i++ {
		srcPos := float64(i) * ratio
		idx := int(srcPos)
		if idx >= lastIdx {
			out[i] = samples[lastIdx]
			continue
		}
		frac := srcPos - float64(idx)
		out[i] = samples[idx] + frac*(samples[idx+1]-samples[idx])
	}
	return out
}

// AudioStatus returns the current status of the daemon acoustic chatter FFT monitor.
func (c *Controller) AudioStatus(ctx context.Context) AudioStatus {
	return c.audio.status(ctx)
}

// ListAudioDevices enumerates available local audio capture inputs plus any configured WAV input.
func (c *Controller) ListAudioDevices(ctx context.Context) []AudioDevice {
	return c.audio.listDevices(ctx)
}

// StartAudio starts daemon-side audio capture and real-time FFT chatter analysis.
// When allowAnyFile is false, file: inputs are permitted only if they match the
// daemon's startup AudioInput configuration.
func (c *Controller) StartAudio(ctx context.Context, req AudioConfig, allowAnyFile bool) (AudioStatus, error) {
	return c.audio.start(ctx, req, allowAnyFile)
}

// StopAudio stops daemon-side audio capture cleanly.
func (c *Controller) StopAudio() AudioStatus {
	return c.audio.stop()
}

// UpdateAudioConfig updates RPM fallback, flute count, auto-nudge, and threshold settings.
func (c *Controller) UpdateAudioConfig(cfg AudioConfig) (AudioStatus, error) {
	return c.audio.updateConfig(cfg)
}

// SubscribeAudio registers a real-time audio FFT frame listener with a 4-frame buffer.
// Slow subscribers drop frames so the DSP loop never stalls.
func (c *Controller) SubscribeAudio() (<-chan AudioFrame, func()) {
	return c.audio.subscribe()
}
