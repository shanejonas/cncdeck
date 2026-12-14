package carvera

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	denoiseDefaultOversubtraction = 1.8
	denoiseMinOversubtraction     = 1.0
	denoiseMaxOversubtraction     = 3.0

	denoiseDefaultSpectralFloor = 0.06
	denoiseMinSpectralFloor     = 0.01
	denoiseMaxSpectralFloor     = 0.25

	denoiseDefaultTemporalSmooth = 0.85
	denoiseMinTemporalSmooth     = 0.0
	denoiseMaxTemporalSmooth     = 0.96

	denoiseMinVacRefSeconds    = 0.3
	denoiseMinVacRefFrames     = 4
	denoiseVacRefMinRMSdBFS    = -45.0
	denoiseNonSilentMinRMSdBFS = -50.0

	denoiseHarmonicMinRPM     = 2000.0
	denoiseHarmonicBandHz     = 15.0
	denoiseHarmonicMinSNR     = 1.2
	denoiseHarmonicFloorBoost = 0.35

	// Target peak amplitude for post-filter normalization (-1.5 dBFS).
	denoiseTargetPeakLinear = 0.841395141645195 // 10^(-1.5 / 20)
	// Maximum upward makeup gain (+15 dB) so quiet noise-only clips are not amplified aggressively.
	denoiseMaxMakeupGain = 5.623413251903491 // 10^(15 / 20)
	// Minimum peak amplitude (-60 dBFS) required before applying upward makeup gain.
	denoiseMinNormalizePeak = 1e-3

	// Default half-window (frames on each side) for minimum-statistics periodogram smoothing.
	// 11 frames (halfWin=5) at 16 kHz / 512 hop spans ~0.45 s (~5.7 effective independent windows),
	// stabilizing variance while staying short enough to sit cleanly inside a 1 s pre-roll or retract.
	denoiseMinStatsMaxHalfWin = 5
	// Effective overlap inflation factor for 75%-overlapping periodic Hann frames
	// (Var(mean of M frames) / Mean^2 ~= 1.916 / M).
	denoiseHann75OverlapFactor = 1.916

	// Maximum number of smoothed power snapshots retained for minimum-statistics
	// 10th-percentile estimation so 20–60 minute WAV clips stay under ~5 MB RAM.
	denoiseMaxMinStatsSnapshots = 1024

	// Method labels reported in VacuumFilterStats.Method.
	denoiseMethodTelemetryVacRef = "telemetry_vacuum_ref"
	denoiseMethodMinStats        = "minimum_statistics"
	denoiseMethodVacuumOff       = "vacuum_off_passthrough"
)

// VacuumFilterOptions configures STFT Wiener / spectral-subtraction filtering
// for removing stationary vacuum roar while preserving spindle and cutting acoustics.
type VacuumFilterOptions struct {
	// Optional intervals [startSec, endSec] where vacuum is ON and spindle is NOT cutting.
	// When provided and >= 0.3s total, these give an exact vacuum PSD reference.
	// Otherwise falls back automatically to 10th-percentile minimum-statistics across STFT frames.
	VacuumRefIntervals [][2]float64
	// Optional time-indexed spindle RPM + flute count samples for gentle harmonic protection.
	SpindleTrack []SpindleAudioHint
	// VacuumOff is set when telemetry confirms EXT/vacuum was OFF throughout
	// the segment, bypassing aggressive spectral subtraction to preserve clean audio.
	VacuumOff bool
	// Tuning knobs (with sensible defaults when 0):
	Oversubtraction float64 // default 1.8 (1.0..3.0)
	SpectralFloor   float64 // default 0.06 (0.01..0.25) — prevents underwater musical noise
	TemporalSmooth  float64 // default 0.85 (0.0..0.96) — Ephraim-Malah decision-directed smoothing
}

// SpindleAudioHint provides a time-indexed spindle speed and cutter flute count
// so the denoiser can protect spindle and tooth-passing harmonics.
type SpindleAudioHint struct {
	OffsetSec float64
	RPM       float64
	Flutes    int
}

// VacuumFilterStats summarizes the input audio dimensions, noise estimation
// method, and measured noise-floor attenuation for a filtered WAV clip.
type VacuumFilterStats struct {
	SampleRateHz          int     `json:"sample_rate_hz"`
	DurationSec           float64 `json:"duration_sec"`
	NoiseFloorReductionDB float64 `json:"noise_floor_reduction_db"`
	VacuumRefSeconds      float64 `json:"vacuum_ref_seconds"`
	Method                string  `json:"method"` // "telemetry_vacuum_ref", "minimum_statistics", or "vacuum_off_passthrough"
	PeakNormalized        bool    `json:"peak_normalized"`
	Warning               string  `json:"warning,omitempty"`
}

// ExtractVacuumRefHints inspects a FlightRecording over [segStartedAt, segEndedAt]
// and returns VacuumFilterOptions populated with:
//   - VacuumRefIntervals where the spindle is off or not feeding (SpindleRPM < 500 || FeedMMMin == 0)
//   - SpindleTrack entries pairing segment-relative timestamps with spindle RPM and tool flute count.
//
// Near-silence frames (below -45 dBFS) are ignored inside FilterVacuumNoiseWAV so
// vacuum-off silence cannot corrupt the estimated vacuum noise spectrum.
func ExtractVacuumRefHints(rec FlightRecording, segStartedAt, segEndedAt time.Time) VacuumFilterOptions {
	if len(rec.Samples) == 0 {
		return VacuumFilterOptions{}
	}

	samples := make([]TelemetrySample, len(rec.Samples))
	copy(samples, rec.Samples)
	slices.SortStableFunc(samples, func(a, b TelemetrySample) int {
		if a.At.Before(b.At) {
			return -1
		}
		if a.At.After(b.At) {
			return 1
		}
		return 0
	})

	startAt := segStartedAt
	if startAt.IsZero() {
		startAt = rec.StartedAt
	}
	if startAt.IsZero() {
		startAt = samples[0].At
	}
	endAt := segEndedAt
	if endAt.IsZero() {
		endAt = rec.EndedAt
	}
	if endAt.IsZero() {
		endAt = samples[len(samples)-1].At
	}
	if endAt.Before(startAt) {
		return VacuumFilterOptions{}
	}
	segDuration := endAt.Sub(startAt).Seconds()

	flutesByTool := make(map[int]int, len(rec.ToolsSnapshot))
	for _, tool := range rec.ToolsSnapshot {
		if tool.Flutes > 0 {
			flutesByTool[tool.Number] = tool.Flutes
		}
	}
	lookupFlutes := func(toolNum int) int {
		if f, ok := flutesByTool[toolNum]; ok && f > 0 {
			return f
		}
		return audioDefaultFlutes
	}

	isNonCutting := func(s TelemetrySample) bool {
		if s.EXTOn != nil && !*s.EXTOn {
			return false
		}
		return s.SpindleRPM < 500.0 || s.FeedMMMin <= 0.0
	}

	var (
		prevBeforeSeg *TelemetrySample
		nextAfterSeg  *TelemetrySample
		inSeg         []TelemetrySample
		extKnownCount int
		extOnCount    int
	)
	for i := range samples {
		s := samples[i]
		if s.At.Before(startAt) {
			cp := s
			prevBeforeSeg = &cp
			continue
		}
		if s.At.After(endAt) {
			if nextAfterSeg == nil {
				cp := s
				nextAfterSeg = &cp
			}
			continue
		}
		inSeg = append(inSeg, s)
		if s.EXTOn != nil {
			extKnownCount++
			if *s.EXTOn {
				extOnCount++
			}
		}
	}
	if extKnownCount == 0 && prevBeforeSeg != nil && prevBeforeSeg.EXTOn != nil && startAt.Sub(prevBeforeSeg.At) <= 3*time.Second {
		extKnownCount++
		if *prevBeforeSeg.EXTOn {
			extOnCount++
		}
	}

	opts := VacuumFilterOptions{
		SpindleTrack: make([]SpindleAudioHint, 0, len(inSeg)+1),
		VacuumOff:    extKnownCount > 0 && extOnCount == 0,
	}

	if prevBeforeSeg != nil && startAt.Sub(prevBeforeSeg.At) <= 3*time.Second {
		opts.SpindleTrack = append(opts.SpindleTrack, SpindleAudioHint{
			OffsetSec: 0,
			RPM:       prevBeforeSeg.SpindleRPM,
			Flutes:    lookupFlutes(prevBeforeSeg.ActiveTool),
		})
	}

	inRun := false
	runStart := 0.0
	runEnd := 0.0
	const edgeCarryWindow = 3 * time.Second

	for idx, s := range inSeg {
		off := s.At.Sub(startAt).Seconds()
		if off < 0 {
			off = 0
		}
		if segDuration > 0 && off > segDuration {
			off = segDuration
		}
		opts.SpindleTrack = append(opts.SpindleTrack, SpindleAudioHint{
			OffsetSec: off,
			RPM:       s.SpindleRPM,
			Flutes:    lookupFlutes(s.ActiveTool),
		})

		if isNonCutting(s) {
			if !inRun {
				inRun = true
				runStart = off
				if idx == 0 && prevBeforeSeg != nil && isNonCutting(*prevBeforeSeg) && startAt.Sub(prevBeforeSeg.At) <= edgeCarryWindow {
					runStart = 0
				}
			}
			runEnd = off
		} else if inRun {
			if runEnd > runStart+0.01 {
				opts.VacuumRefIntervals = append(opts.VacuumRefIntervals, [2]float64{runStart, runEnd})
			}
			inRun = false
		}
	}

	if inRun {
		if nextAfterSeg != nil && isNonCutting(*nextAfterSeg) && nextAfterSeg.At.Sub(endAt) <= edgeCarryWindow && segDuration > runEnd {
			runEnd = segDuration
		}
		if runEnd > runStart+0.01 {
			opts.VacuumRefIntervals = append(opts.VacuumRefIntervals, [2]float64{runStart, runEnd})
		}
	}

	return opts
}

// FilterVacuumNoiseWAV takes a 16-bit PCM WAV (mono or stereo), removes stationary
// vacuum noise while preserving harmonic spindle/cutting acoustics, and returns
// a clean 16-bit PCM WAV plus measured noise-reduction statistics.
func FilterVacuumNoiseWAV(wavBytes []byte, opts VacuumFilterOptions) ([]byte, VacuumFilterStats, error) {
	channels, sampleRate, err := parsePCM16WAV(wavBytes)
	if err != nil {
		return nil, VacuumFilterStats{}, err
	}
	numSamples := len(channels[0])
	durationSec := float64(numSamples) / float64(sampleRate)

	// When telemetry confirms EXT/vacuum was off for the entire recording
	// (e.g. wet/coolant finishing pass), skip aggressive spectral subtraction
	// so clean spindle acoustics are preserved intact.
	if opts.VacuumOff {
		outWAV := encodePCM16WAV(channels, sampleRate)
		stats := VacuumFilterStats{
			SampleRateHz:          sampleRate,
			DurationSec:           durationSec,
			NoiseFloorReductionDB: 0,
			VacuumRefSeconds:      0,
			Method:                denoiseMethodVacuumOff,
			PeakNormalized:        false,
			Warning:               "Vacuum (EXT) was off throughout this recording; skipped spectral subtraction to preserve clean spindle audio.",
		}
		return outWAV, stats, nil
	}

	cfg := normalizeVacuumFilterOptions(opts, durationSec)

	fftSize := 2048
	if sampleRate > 24000 {
		fftSize = 4096
	}
	hopSize := fftSize / 4
	plan := newRadix2FFTPlan(fftSize)

	filtered := make([][]float64, len(channels))
	var (
		sumPrePower    float64
		sumPostPower   float64
		usedMethod     string
		vacRefSecAccum float64
		anyActive      bool
	)

	for chIdx, samples := range channels {
		out, chRes := denoiseChannelSTFT(samples, sampleRate, plan, hopSize, cfg)
		filtered[chIdx] = out
		sumPrePower += chRes.preNoisePower
		sumPostPower += chRes.postNoisePower
		if chRes.method == denoiseMethodTelemetryVacRef {
			usedMethod = denoiseMethodTelemetryVacRef
		} else if usedMethod == "" {
			usedMethod = chRes.method
		}
		vacRefSecAccum += chRes.vacRefSec
		if chRes.hasSignal {
			anyActive = true
		}
	}

	if usedMethod == "" {
		usedMethod = denoiseMethodMinStats
	}
	vacRefSec := vacRefSecAccum / float64(len(channels))

	noiseReductionDB := 0.0
	if anyActive && sumPrePower > 1e-18 {
		ratio := math.Sqrt(sumPrePower / math.Max(sumPostPower, 1e-24))
		noiseReductionDB = 20.0 * math.Log10(ratio)
		if !finite(noiseReductionDB) || noiseReductionDB < 0 {
			noiseReductionDB = 0
		}
	}

	peakNormalized := normalizeOutputChannels(filtered)

	outWAV := encodePCM16WAV(filtered, sampleRate)
	stats := VacuumFilterStats{
		SampleRateHz:          sampleRate,
		DurationSec:           durationSec,
		NoiseFloorReductionDB: noiseReductionDB,
		VacuumRefSeconds:      vacRefSec,
		Method:                usedMethod,
		PeakNormalized:        peakNormalized,
	}
	return outWAV, stats, nil
}

type normalizedFilterConfig struct {
	oversubtraction float64
	spectralFloor   float64
	temporalSmooth  float64
	vacIntervals    [][2]float64
	vacTotalSec     float64
	spindleTrack    []SpindleAudioHint
}

func normalizeVacuumFilterOptions(opts VacuumFilterOptions, durationSec float64) normalizedFilterConfig {
	over := opts.Oversubtraction
	if !finite(over) || over <= 0 {
		over = denoiseDefaultOversubtraction
	}
	over = clampFloat(over, denoiseMinOversubtraction, denoiseMaxOversubtraction)

	floorVal := opts.SpectralFloor
	if !finite(floorVal) || floorVal <= 0 {
		floorVal = denoiseDefaultSpectralFloor
	}
	floorVal = clampFloat(floorVal, denoiseMinSpectralFloor, denoiseMaxSpectralFloor)

	smooth := opts.TemporalSmooth
	if !finite(smooth) || smooth <= 0 {
		smooth = denoiseDefaultTemporalSmooth
	}
	smooth = clampFloat(smooth, denoiseMinTemporalSmooth, denoiseMaxTemporalSmooth)

	merged, totalSec := mergeIntervals(opts.VacuumRefIntervals, durationSec)

	var track []SpindleAudioHint
	if len(opts.SpindleTrack) > 0 {
		track = make([]SpindleAudioHint, 0, len(opts.SpindleTrack))
		for _, h := range opts.SpindleTrack {
			if finite(h.OffsetSec) && finite(h.RPM) {
				track = append(track, h)
			}
		}
		slices.SortStableFunc(track, func(a, b SpindleAudioHint) int {
			if a.OffsetSec < b.OffsetSec {
				return -1
			}
			if a.OffsetSec > b.OffsetSec {
				return 1
			}
			return 0
		})
	}

	return normalizedFilterConfig{
		oversubtraction: over,
		spectralFloor:   floorVal,
		temporalSmooth:  smooth,
		vacIntervals:    merged,
		vacTotalSec:     totalSec,
		spindleTrack:    track,
	}
}

func mergeIntervals(raw [][2]float64, durationSec float64) ([][2]float64, float64) {
	if len(raw) == 0 || durationSec <= 0 {
		return nil, 0
	}
	cleaned := make([][2]float64, 0, len(raw))
	for _, iv := range raw {
		a, b := iv[0], iv[1]
		if !finite(a) || !finite(b) {
			continue
		}
		if a < 0 {
			a = 0
		}
		if b > durationSec {
			b = durationSec
		}
		if b > a {
			cleaned = append(cleaned, [2]float64{a, b})
		}
	}
	if len(cleaned) == 0 {
		return nil, 0
	}
	slices.SortStableFunc(cleaned, func(a, b [2]float64) int {
		if a[0] < b[0] {
			return -1
		}
		if a[0] > b[0] {
			return 1
		}
		if a[1] < b[1] {
			return -1
		}
		if a[1] > b[1] {
			return 1
		}
		return 0
	})
	merged := make([][2]float64, 0, len(cleaned))
	cur := cleaned[0]
	for _, next := range cleaned[1:] {
		if next[0] <= cur[1]+1e-6 {
			if next[1] > cur[1] {
				cur[1] = next[1]
			}
		} else {
			merged = append(merged, cur)
			cur = next
		}
	}
	merged = append(merged, cur)

	total := 0.0
	for _, iv := range merged {
		total += iv[1] - iv[0]
	}
	return merged, total
}

func intervalContainsSpan(intervals [][2]float64, startSec, endSec float64) bool {
	const eps = 1e-6
	for _, iv := range intervals {
		if startSec >= iv[0]-eps && endSec <= iv[1]+eps {
			return true
		}
	}
	return false
}

func lookupSpindleHint(track []SpindleAudioHint, offsetSec float64) (SpindleAudioHint, bool) {
	if len(track) == 0 {
		return SpindleAudioHint{}, false
	}
	// Find first element with OffsetSec > offsetSec.
	lo, hi := 0, len(track)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if track[mid].OffsetSec <= offsetSec {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		if track[0].OffsetSec-offsetSec <= 1.0 {
			return track[0], true
		}
		return SpindleAudioHint{}, false
	}
	prev := track[lo-1]
	if lo < len(track) {
		next := track[lo]
		dt := next.OffsetSec - prev.OffsetSec
		if dt > 1e-6 && dt <= 5.0 && prev.RPM >= 500 && next.RPM >= 500 {
			frac := (offsetSec - prev.OffsetSec) / dt
			rpm := prev.RPM + frac*(next.RPM-prev.RPM)
			flutes := prev.Flutes
			if frac >= 0.5 && next.Flutes > 0 {
				flutes = next.Flutes
			}
			return SpindleAudioHint{OffsetSec: offsetSec, RPM: rpm, Flutes: flutes}, true
		}
	}
	return prev, true
}

type channelDenoiseResult struct {
	method         string
	vacRefSec      float64
	preNoisePower  float64
	postNoisePower float64
	hasSignal      bool
}

type stftFrameMeta struct {
	origStart int
	rmsPower  float64
}

func fillWindowedSTFTFrame(samples []float64, origStart int, window, reBuf, imBuf []float64) {
	nSamples := len(samples)
	N := len(window)
	for i := 0; i < N; i++ {
		idx := origStart + i
		if idx >= 0 && idx < nSamples {
			reBuf[i] = samples[idx] * window[i]
		} else {
			reBuf[i] = 0
		}
		imBuf[i] = 0
	}
}

func denoiseChannelSTFT(samples []float64, sampleRate int, plan *radix2FFTPlan, hopSize int, cfg normalizedFilterConfig) ([]float64, channelDenoiseResult) {
	nSamples := len(samples)
	if nSamples == 0 {
		return nil, channelDenoiseResult{method: denoiseMethodMinStats}
	}

	// Check if input is complete silence.
	maxAbs := 0.0
	for _, s := range samples {
		if a := math.Abs(s); a > maxAbs {
			maxAbs = a
		}
	}
	if maxAbs < 1e-9 {
		return make([]float64, nSamples), channelDenoiseResult{
			method:    denoiseMethodMinStats,
			hasSignal: false,
		}
	}

	N := plan.size
	bins := N/2 + 1
	invN2 := 1.0 / float64(N*N)
	pad := N - hopSize
	paddedLen := nSamples + 2*pad

	numFrames := 1
	if paddedLen > N {
		numFrames = (paddedLen-N)/hopSize + 1
		if (numFrames-1)*hopSize+N < paddedLen {
			numFrames++
		}
	}

	// Pass 1: estimate noise PSD without retaining full STFT re/im spectra across frames.
	meta := make([]stftFrameMeta, numFrames)
	reBuf := make([]float64, N)
	imBuf := make([]float64, N)
	var vacSumPSD []float64
	if cfg.vacTotalSec >= denoiseMinVacRefSeconds {
		vacSumPSD = make([]float64, bins)
	}

	var (
		interiorIndices []int
		activeInterior  []int
		vacRefIndices   []int
	)
	allowShortAsInterior := nSamples < N

	for m := 0; m < numFrames; m++ {
		origStart := m*hopSize - pad

		// Compute unwindowed RMS over the overlap with the real signal.
		segStart := origStart
		if segStart < 0 {
			segStart = 0
		}
		segEnd := origStart + N
		if segEnd > nSamples {
			segEnd = nSamples
		}
		rmsPow := 0.0
		if segEnd > segStart {
			var sumSq float64
			for i := segStart; i < segEnd; i++ {
				v := samples[i]
				sumSq += v * v
			}
			rmsPow = sumSq / float64(segEnd-segStart)
		}
		rmsDB := 10.0 * math.Log10(math.Max(rmsPow, 1e-18))

		meta[m] = stftFrameMeta{
			origStart: origStart,
			rmsPower:  rmsPow,
		}

		isInterior := (origStart >= 0 && origStart+N <= nSamples) ||
			(allowShortAsInterior && origStart <= 0 && origStart+N >= nSamples)
		if isInterior {
			interiorIndices = append(interiorIndices, m)
			if rmsDB >= denoiseNonSilentMinRMSdBFS {
				activeInterior = append(activeInterior, m)
			}
			if vacSumPSD != nil && rmsDB >= denoiseVacRefMinRMSdBFS {
				fStartSec := float64(origStart) / float64(sampleRate)
				fEndSec := float64(origStart+N) / float64(sampleRate)
				if intervalContainsSpan(cfg.vacIntervals, fStartSec, fEndSec) {
					vacRefIndices = append(vacRefIndices, m)
					fillWindowedSTFTFrame(samples, origStart, plan.window, reBuf, imBuf)
					plan.forward(reBuf, imBuf)
					for k := 0; k < bins; k++ {
						r := reBuf[k]
						im := imBuf[k]
						vacSumPSD[k] += (r*r + im*im) * invN2
					}
				}
			}
		}
	}

	// Estimate per-bin noise PSD N(k).
	noisePSD := make([]float64, bins)
	method := denoiseMethodMinStats
	vacRefSec := 0.0
	var evalNoiseFrames []int

	if cfg.vacTotalSec >= denoiseMinVacRefSeconds && len(vacRefIndices) >= denoiseMinVacRefFrames {
		method = denoiseMethodTelemetryVacRef
		invCount := 1.0 / float64(len(vacRefIndices))
		for k := 0; k < bins; k++ {
			noisePSD[k] = vacSumPSD[k] * invCount
		}
		vacRefSec = float64(len(vacRefIndices)*hopSize+N-hopSize) / float64(sampleRate)
		if vacRefSec > cfg.vacTotalSec {
			vacRefSec = cfg.vacTotalSec
		}
		evalNoiseFrames = vacRefIndices
	} else {
		method = denoiseMethodMinStats
		sourceFrames := activeInterior
		if len(sourceFrames) == 0 {
			sourceFrames = interiorIndices
		}
		if len(sourceFrames) == 0 {
			sourceFrames = make([]int, numFrames)
			for i := range sourceFrames {
				sourceFrames[i] = i
			}
		}

		// Stream a centered moving average using a small sliding ring of power
		// rows and retain at most denoiseMaxMinStatsSnapshots float32 snapshots
		// for 10th-percentile minimum-statistics estimation.
		nSrc := len(sourceFrames)
		halfWin := denoiseMinStatsMaxHalfWin
		if maxAllowed := nSrc / 6; halfWin > maxAllowed {
			halfWin = maxAllowed
		}
		if halfWin < 1 && nSrc >= 3 {
			halfWin = 1
		}
		winCap := 2*halfWin + 1
		ringPow := make([][]float64, winCap)
		for i := range ringPow {
			ringPow[i] = make([]float64, bins)
		}
		runningSum := make([]float64, bins)

		stride := 1
		if nSrc > denoiseMaxMinStatsSnapshots {
			stride = (nSrc + denoiseMaxMinStatsSnapshots - 1) / denoiseMaxMinStatsSnapshots
		}
		snapshots := make([][]float32, 0, (nSrc+stride-1)/stride)

		curLo := 0
		curHi := -1
		avgWinLen := 0.0
		for idx := 0; idx < nSrc; idx++ {
			lo := idx - halfWin
			if lo < 0 {
				lo = 0
			}
			hi := idx + halfWin
			if hi >= nSrc {
				hi = nSrc - 1
			}
			for curHi < hi {
				curHi++
				origStart := meta[sourceFrames[curHi]].origStart
				fillWindowedSTFTFrame(samples, origStart, plan.window, reBuf, imBuf)
				plan.forward(reBuf, imBuf)
				slot := ringPow[curHi%winCap]
				for k := 0; k < bins; k++ {
					r := reBuf[k]
					im := imBuf[k]
					p := (r*r + im*im) * invN2
					slot[k] = p
					runningSum[k] += p
				}
			}
			for curLo < lo {
				slot := ringPow[curLo%winCap]
				for k := 0; k < bins; k++ {
					runningSum[k] -= slot[k]
				}
				curLo++
			}
			wLen := hi - lo + 1
			avgWinLen += float64(wLen)
			if idx%stride == 0 {
				invW := 1.0 / float64(wLen)
				snap := make([]float32, bins)
				for k := 0; k < bins; k++ {
					v := runningSum[k] * invW
					if v < 0 {
						v = 0
					}
					snap[k] = float32(v)
				}
				snapshots = append(snapshots, snap)
			}
		}

		avgWinLen /= float64(nSrc)
		biasFactor := minStatsP10BiasFactor(avgWinLen, nSrc)

		nSnap := len(snapshots)
		col := make([]float64, nSnap)
		rawPSD := make([]float64, bins)
		for k := 0; k < bins; k++ {
			for i := 0; i < nSnap; i++ {
				col[i] = float64(snapshots[i][k])
			}
			slices.Sort(col)
			p10 := percentileSorted(col, 0.10)
			rawPSD[k] = p10 * biasFactor
		}

		// Smooth across 3 adjacent frequency bins while preserving sharp motor tones.
		for k := 0; k < bins; k++ {
			if k == 0 {
				if bins > 1 {
					noisePSD[k] = 0.75*rawPSD[0] + 0.25*rawPSD[1]
				} else {
					noisePSD[k] = rawPSD[0]
				}
			} else if k == bins-1 {
				noisePSD[k] = 0.25*rawPSD[k-1] + 0.75*rawPSD[k]
			} else {
				noisePSD[k] = 0.20*rawPSD[k-1] + 0.60*rawPSD[k] + 0.20*rawPSD[k+1]
			}
		}

		// Select quietest 10% of source frames (at least 1) to measure noise-floor attenuation.
		sortedByRMS := make([]int, len(sourceFrames))
		copy(sortedByRMS, sourceFrames)
		slices.SortStableFunc(sortedByRMS, func(a, b int) int {
			if meta[a].rmsPower < meta[b].rmsPower {
				return -1
			}
			if meta[a].rmsPower > meta[b].rmsPower {
				return 1
			}
			return 0
		})
		evalCount := len(sortedByRMS) / 10
		if evalCount < 1 {
			evalCount = 1
		}
		evalNoiseFrames = sortedByRMS[:evalCount]
	}

	// Pass 2: stream frame-by-frame FFT -> decision-directed Ephraim-Malah Wiener gain
	// -> IFFT -> overlap-add directly into the output slice.
	out := make([]float64, nSamples)
	norm := make([]float32, nSamples)
	prevCleanPow := make([]float64, bins)
	hasPrev := false
	binHz := float64(sampleRate) / float64(N)
	nyquist := 0.5 * float64(sampleRate)
	protectedBins := make([]bool, bins)

	for m := 0; m < numFrames; m++ {
		origStart := meta[m].origStart
		centerSec := float64(origStart+N/2) / float64(sampleRate)

		hasProtection := false
		if hint, ok := lookupSpindleHint(cfg.spindleTrack, centerSec); ok && hint.RPM >= denoiseHarmonicMinRPM {
			hasProtection = markHarmonicBins(protectedBins, hint.RPM, hint.Flutes, binHz, nyquist)
		}

		fillWindowedSTFTFrame(samples, origStart, plan.window, reBuf, imBuf)
		plan.forward(reBuf, imBuf)

		for k := 0; k < bins; k++ {
			r := reBuf[k]
			im := imBuf[k]
			noisyPow := (r*r + im*im) * invN2
			nPow := noisePSD[k]
			if nPow < 1e-12 {
				nPow = 1e-12
			}
			gamma := noisyPow / nPow
			instXi := gamma - 1.0
			if instXi < 0 {
				instXi = 0
			}

			var xi float64
			if hasPrev {
				xi = cfg.temporalSmooth*(prevCleanPow[k]/nPow) + (1.0-cfg.temporalSmooth)*instXi
			} else {
				xi = instXi
			}

			gain := xi / (xi + cfg.oversubtraction)
			if gain < cfg.spectralFloor {
				gain = cfg.spectralFloor
			}
			if hasProtection && protectedBins[k] && gamma > denoiseHarmonicMinSNR && gain < denoiseHarmonicFloorBoost {
				gain = denoiseHarmonicFloorBoost
			}
			if gain > 1.0 {
				gain = 1.0
			}

			prevCleanPow[k] = gain * gain * noisyPow

			gr := r * gain
			gi := im * gain
			reBuf[k] = gr
			imBuf[k] = gi
			if k > 0 && k < N/2 {
				reBuf[N-k] = gr
				imBuf[N-k] = -gi
			}
		}
		hasPrev = true

		plan.inverse(reBuf, imBuf)

		for i := 0; i < N; i++ {
			origIdx := origStart + i
			if origIdx >= 0 && origIdx < nSamples {
				w := plan.window[i]
				out[origIdx] += reBuf[i] * w
				norm[origIdx] += float32(w * w)
			}
		}
	}

	for i := 0; i < nSamples; i++ {
		if wSum := float64(norm[i]); wSum > 1e-12 {
			out[i] /= wSum
		}
	}

	// Measure true unnormalized noise-floor RMS drop on reference / quietest frames.
	var preSumSq, postSumSq float64
	var evalSamples int
	for _, m := range evalNoiseFrames {
		segStart := meta[m].origStart
		if segStart < 0 {
			segStart = 0
		}
		segEnd := meta[m].origStart + N
		if segEnd > nSamples {
			segEnd = nSamples
		}
		for i := segStart; i < segEnd; i++ {
			a := samples[i]
			b := out[i]
			preSumSq += a * a
			postSumSq += b * b
		}
		evalSamples += segEnd - segStart
	}

	var prePow, postPow float64
	if evalSamples > 0 {
		prePow = preSumSq / float64(evalSamples)
		postPow = postSumSq / float64(evalSamples)
	}

	return out, channelDenoiseResult{
		method:         method,
		vacRefSec:      vacRefSec,
		preNoisePower:  prePow,
		postNoisePower: postPow,
		hasSignal:      true,
	}
}

func markHarmonicBins(mask []bool, rpm float64, flutes int, binHz, nyquist float64) bool {
	clear(mask)
	if rpm < denoiseHarmonicMinRPM || binHz <= 0 {
		return false
	}
	if flutes <= 0 {
		flutes = audioDefaultFlutes
	}
	fSpindle := rpm / 60.0
	fTooth := fSpindle * float64(flutes)

	targets := [5]float64{
		fSpindle,
		fTooth,
		2.0 * fTooth,
		3.0 * fTooth,
		4.0 * fTooth,
	}
	anyMarked := false
	maxBin := len(mask) - 1
	for _, fc := range targets {
		if fc <= 0 || fc >= nyquist {
			continue
		}
		lo := int(math.Floor((fc - denoiseHarmonicBandHz) / binHz))
		hi := int(math.Ceil((fc + denoiseHarmonicBandHz) / binHz))
		if lo < 0 {
			lo = 0
		}
		if hi > maxBin {
			hi = maxBin
		}
		for k := lo; k <= hi; k++ {
			mask[k] = true
			anyMarked = true
		}
	}
	return anyMarked
}

func percentileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := p * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1.0-frac) + sorted[hi]*frac
}

// minStatsP10BiasFactor compensates for the downward statistical bias of taking
// the 10th percentile across smoothed STFT periodograms of stationary noise
// using the Wilson-Hilferty Gamma quantile approximation.
func minStatsP10BiasFactor(avgWinLen float64, nFrames int) float64 {
	if nFrames <= 2 {
		return 1.0
	}
	kEff := avgWinLen / denoiseHann75OverlapFactor
	if kEff < 1.2 {
		kEff = 1.2
	}
	const z10 = -1.2815515655446004 // standard normal 10th percentile
	inv9k := 1.0 / (9.0 * kEff)
	t := 1.0 - inv9k + z10*math.Sqrt(inv9k)
	if t < 0.5 {
		t = 0.5
	}
	q10 := t * t * t
	return clampFloat(1.0/q10, 1.0, 3.5)
}

// normalizeOutputChannels applies linked peak normalization to -1.5 dBFS
// (limiting upward makeup gain to +15 dB and skipping near-silent clips) with
// gentle soft limiting if any sample still approaches full scale.
func normalizeOutputChannels(channels [][]float64) bool {
	peak := 0.0
	for _, ch := range channels {
		for _, v := range ch {
			if a := math.Abs(v); a > peak {
				peak = a
			}
		}
	}
	if peak < denoiseMinNormalizePeak {
		return false
	}

	gain := denoiseTargetPeakLinear / peak
	if gain > denoiseMaxMakeupGain {
		gain = denoiseMaxMakeupGain
	}

	// Skip trivial adjustments within ~0.3 dB of target when not exceeding -1.5 dBFS.
	if peak <= denoiseTargetPeakLinear && math.Abs(gain-1.0) < 0.035 {
		return false
	}

	for _, ch := range channels {
		for i, v := range ch {
			scaled := v * gain
			if scaled > denoiseTargetPeakLinear {
				scaled = denoiseTargetPeakLinear + (1.0-denoiseTargetPeakLinear)*math.Tanh((scaled-denoiseTargetPeakLinear)/(1.0-denoiseTargetPeakLinear))
			} else if scaled < -denoiseTargetPeakLinear {
				scaled = -denoiseTargetPeakLinear - (1.0-denoiseTargetPeakLinear)*math.Tanh((-scaled-denoiseTargetPeakLinear)/(1.0-denoiseTargetPeakLinear))
			}
			ch[i] = scaled
		}
	}
	return true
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

// radix2FFTPlan holds precomputed bit-reversal indices, twiddle factors, and
// a periodic Hann window for a power-of-two FFT/IFFT length.
type radix2FFTPlan struct {
	size   int
	bitRev []int
	twRe   []float64
	twIm   []float64
	window []float64
}

func newRadix2FFTPlan(size int) *radix2FFTPlan {
	bits := 0
	for s := size; s > 1; s >>= 1 {
		bits++
	}
	bitRev := make([]int, size)
	for i := 0; i < size; i++ {
		rev := 0
		x := i
		for b := 0; b < bits; b++ {
			rev = (rev << 1) | (x & 1)
			x >>= 1
		}
		bitRev[i] = rev
	}
	twRe := make([]float64, size/2)
	twIm := make([]float64, size/2)
	for k := 0; k < size/2; k++ {
		angle := -2.0 * math.Pi * float64(k) / float64(size)
		twRe[k] = math.Cos(angle)
		twIm[k] = math.Sin(angle)
	}
	win := make([]float64, size)
	for i := 0; i < size; i++ {
		win[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(size)))
	}
	return &radix2FFTPlan{
		size:   size,
		bitRev: bitRev,
		twRe:   twRe,
		twIm:   twIm,
		window: win,
	}
}

func (p *radix2FFTPlan) forward(re, im []float64) {
	p.transform(re, im, false)
}

func (p *radix2FFTPlan) inverse(re, im []float64) {
	p.transform(re, im, true)
	invN := 1.0 / float64(p.size)
	for i := 0; i < p.size; i++ {
		re[i] *= invN
		im[i] *= invN
	}
}

func (p *radix2FFTPlan) transform(re, im []float64, inverse bool) {
	n := p.size
	for i := 0; i < n; i++ {
		j := p.bitRev[i]
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}

	sign := 1.0
	if inverse {
		sign = -1.0
	}

	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		step := n / size
		for start := 0; start < n; start += size {
			twIdx := 0
			for k := 0; k < half; k++ {
				wr := p.twRe[twIdx]
				wi := p.twIm[twIdx] * sign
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
}

// parsePCM16WAV decodes a standard RIFF/WAVE 16-bit PCM file (mono or stereo),
// cleanly skipping metadata chunks (such as LIST, INFO, JUNK, or fact).
func parsePCM16WAV(data []byte) ([][]float64, int, error) {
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
			// Support WAVE_FORMAT_EXTENSIBLE when its SubFormat is KSDATAFORMAT_SUBTYPE_PCM (1).
			if audioFormat == 0xFFFE && len(payload) >= 40 {
				subFormat := binary.LittleEndian.Uint16(payload[24:26])
				if subFormat == 1 {
					audioFormat = 1
				}
			}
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
	if audioFormat != 1 || bitsPerSample != 16 {
		return nil, 0, fmt.Errorf("unsupported WAV encoding: format=%d bits=%d (expected 16-bit PCM)", audioFormat, bitsPerSample)
	}
	if numChannels < 1 || numChannels > 2 {
		return nil, 0, fmt.Errorf("unsupported WAV channel count: %d (expected mono or stereo)", numChannels)
	}
	if sampleRate < 1000 || sampleRate > 384000 {
		return nil, 0, fmt.Errorf("unsupported WAV sample rate: %d Hz", sampleRate)
	}

	frameBytes := int(numChannels) * 2
	numFrames := len(pcmBytes) / frameBytes
	if numFrames == 0 {
		return nil, 0, errors.New("WAV file contains no sample frames")
	}

	channels := make([][]float64, numChannels)
	for ch := 0; ch < int(numChannels); ch++ {
		channels[ch] = make([]float64, numFrames)
	}
	for i := 0; i < numFrames; i++ {
		base := i * frameBytes
		for ch := 0; ch < int(numChannels); ch++ {
			off := base + ch*2
			s := int16(binary.LittleEndian.Uint16(pcmBytes[off : off+2]))
			channels[ch][i] = float64(s) / 32768.0
		}
	}
	return channels, int(sampleRate), nil
}

// encodePCM16WAV encodes mono or stereo float64 channels ([-1, 1]) into a
// standard 44-byte-header 16-bit PCM RIFF/WAVE byte slice.
func encodePCM16WAV(channels [][]float64, sampleRate int) []byte {
	numChannels := len(channels)
	numFrames := 0
	if numChannels > 0 {
		numFrames = len(channels[0])
	}
	dataBytes := uint32(numFrames * numChannels * 2)
	out := make([]byte, 44+int(dataBytes))

	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], 36+dataBytes)
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(out[22:24], uint16(numChannels))
	binary.LittleEndian.PutUint32(out[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[28:32], uint32(sampleRate*numChannels*2))
	binary.LittleEndian.PutUint16(out[32:34], uint16(numChannels*2))
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], dataBytes)

	pos := 44
	for i := 0; i < numFrames; i++ {
		for ch := 0; ch < numChannels; ch++ {
			v := channels[ch][i]
			if !finite(v) {
				v = 0
			}
			scaled := math.Round(v * 32767.0)
			if scaled > 32767.0 {
				scaled = 32767.0
			} else if scaled < -32768.0 {
				scaled = -32768.0
			}
			binary.LittleEndian.PutUint16(out[pos:pos+2], uint16(int16(scaled)))
			pos += 2
		}
	}
	return out
}
