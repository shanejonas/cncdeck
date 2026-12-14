package carvera

import (
	"encoding/binary"
	"math"
	"math/rand"
	"testing"
	"time"
)

// synthVacuumAndSpindleSignal builds a deterministic 16 kHz mono test clip:
//   - [0, preRollSec): loud stationary broadband + 320 Hz vacuum roar at -10 dBFS RMS
//   - [preRollSec, totalSec): same vacuum roar + 200 Hz spindle and 400/600 Hz cutting harmonics at -20 dBFS RMS
func synthVacuumAndSpindleSignal(sampleRate int, preRollSec, cutSec float64) []float64 {
	totalSamples := int(math.Round((preRollSec + cutSec) * float64(sampleRate)))
	preSamples := int(math.Round(preRollSec * float64(sampleRate)))

	rng := rand.New(rand.NewSource(42))

	// Generate broadband noise + 320 Hz vacuum impeller tone, then scale to -10 dBFS RMS.
	vac := make([]float64, totalSamples)
	var vacSumSq float64
	for i := 0; i < totalSamples; i++ {
		t := float64(i) / float64(sampleRate)
		broadband := rng.NormFloat64() * 0.35
		vacTone := 0.25 * math.Sin(2.0*math.Pi*320.0*t)
		v := broadband + vacTone
		vac[i] = v
		vacSumSq += v * v
	}
	targetVacRMS := math.Pow(10.0, -10.0/20.0) // -10 dBFS (~0.3162)
	vacScale := targetVacRMS / math.Sqrt(vacSumSq/float64(totalSamples))
	for i := range vac {
		vac[i] *= vacScale
	}

	// Generate spindle (200 Hz = 12000 RPM) + cutting harmonics (400 Hz, 600 Hz) at -20 dBFS RMS.
	cut := make([]float64, totalSamples-preSamples)
	var cutSumSq float64
	for i := range cut {
		t := float64(preSamples+i) / float64(sampleRate)
		s := 0.55*math.Sin(2.0*math.Pi*200.0*t) +
			0.45*math.Sin(2.0*math.Pi*400.0*t+0.4) +
			0.35*math.Sin(2.0*math.Pi*600.0*t+1.1)
		cut[i] = s
		cutSumSq += s * s
	}
	targetCutRMS := math.Pow(10.0, -20.0/20.0) // -20 dBFS (0.1000)
	cutScale := targetCutRMS / math.Sqrt(cutSumSq/float64(len(cut)))

	mixed := make([]float64, totalSamples)
	copy(mixed, vac)
	for i := range cut {
		s := mixed[preSamples+i] + cut[i]*cutScale
		if s > 0.99 {
			s = 0.99
		} else if s < -0.99 {
			s = -0.99
		}
		mixed[preSamples+i] = s
	}
	return mixed
}

// measureHarmonicSNRDB computes the ratio (in dB) of average spectral power
// inside ±15 Hz around the target harmonic frequencies vs all other bins
// (30 Hz..Nyquist) across the specified [startSec, endSec] slice.
func measureHarmonicSNRDB(samples []float64, sampleRate int, startSec, endSec float64, harmonicsHz []float64) float64 {
	startIdx := int(math.Round(startSec * float64(sampleRate)))
	endIdx := int(math.Round(endSec * float64(sampleRate)))
	if startIdx < 0 {
		startIdx = 0
	}
	if endIdx > len(samples) {
		endIdx = len(samples)
	}
	const fftSize = 2048
	const hop = 512
	plan := newRadix2FFTPlan(fftSize)
	binHz := float64(sampleRate) / float64(fftSize)
	bins := fftSize/2 + 1

	isHarmonic := make([]bool, bins)
	for _, f := range harmonicsHz {
		lo := int(math.Floor((f - 15.0) / binHz))
		hi := int(math.Ceil((f + 15.0) / binHz))
		if lo < 0 {
			lo = 0
		}
		if hi >= bins {
			hi = bins - 1
		}
		for k := lo; k <= hi; k++ {
			isHarmonic[k] = true
		}
	}

	re := make([]float64, fftSize)
	im := make([]float64, fftSize)
	var harmPow, noisePow float64
	minBin := int(math.Ceil(30.0 / binHz))

	for pos := startIdx; pos+fftSize <= endIdx; pos += hop {
		for i := 0; i < fftSize; i++ {
			re[i] = samples[pos+i] * plan.window[i]
			im[i] = 0
		}
		plan.forward(re, im)
		for k := minBin; k < bins; k++ {
			p := re[k]*re[k] + im[k]*im[k]
			if isHarmonic[k] {
				harmPow += p
			} else {
				noisePow += p
			}
		}
	}
	return 10.0 * math.Log10(math.Max(harmPow, 1e-18)/math.Max(noisePow, 1e-18))
}

func TestFilterVacuumNoiseWAV_TelemetryAndMinStatsModes(t *testing.T) {
	const sampleRate = 16000
	mixed := synthVacuumAndSpindleSignal(sampleRate, 1.0, 3.0)
	inWAV := encodePCM16WAV([][]float64{mixed}, sampleRate)

	harmonics := []float64{200.0, 400.0, 600.0}
	rawSNR := measureHarmonicSNRDB(mixed, sampleRate, 1.25, 3.75, harmonics)

	spindleTrack := []SpindleAudioHint{
		{OffsetSec: 0.0, RPM: 0, Flutes: 2},
		{OffsetSec: 1.0, RPM: 12000, Flutes: 2},
		{OffsetSec: 4.0, RPM: 12000, Flutes: 2},
	}

	t.Run("telemetry_vacuum_ref", func(t *testing.T) {
		outWAV, stats, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{
			VacuumRefIntervals: [][2]float64{{0.0, 1.0}},
			SpindleTrack:       spindleTrack,
		})
		if err != nil {
			t.Fatalf("FilterVacuumNoiseWAV failed: %v", err)
		}
		if stats.Method != "telemetry_vacuum_ref" {
			t.Fatalf("expected method telemetry_vacuum_ref, got %q", stats.Method)
		}
		if stats.SampleRateHz != sampleRate {
			t.Fatalf("expected sample rate %d, got %d", sampleRate, stats.SampleRateHz)
		}
		if math.Abs(stats.DurationSec-4.0) > 0.01 {
			t.Fatalf("expected duration ~4.0s, got %.4fs", stats.DurationSec)
		}
		if stats.VacuumRefSeconds < 0.7 || stats.VacuumRefSeconds > 1.01 {
			t.Fatalf("expected VacuumRefSeconds in [0.7, 1.0], got %.3f", stats.VacuumRefSeconds)
		}
		if stats.NoiseFloorReductionDB < 10.0 {
			t.Fatalf("expected NoiseFloorReductionDB >= 10.0 dB, got %.2f dB", stats.NoiseFloorReductionDB)
		}

		outCh, outSR, err := parsePCM16WAV(outWAV)
		if err != nil {
			t.Fatalf("parse output WAV failed: %v", err)
		}
		if outSR != sampleRate || len(outCh) != 1 || len(outCh[0]) != len(mixed) {
			t.Fatalf("unexpected output dimensions: sr=%d ch=%d len=%d", outSR, len(outCh), len(outCh[0]))
		}
		cleanSNR := measureHarmonicSNRDB(outCh[0], sampleRate, 1.25, 3.75, harmonics)
		snrGain := cleanSNR - rawSNR
		if snrGain < 8.0 {
			t.Fatalf("expected spindle/cutting harmonic SNR improvement >= 8.0 dB, got %.2f dB (raw=%.2f dB, clean=%.2f dB)", snrGain, rawSNR, cleanSNR)
		}
		t.Logf("telemetry_vacuum_ref: noise_reduction=%.2f dB, harmonic_snr_gain=%.2f dB (%.2f -> %.2f dB), ref=%.2fs, peak_norm=%v",
			stats.NoiseFloorReductionDB, snrGain, rawSNR, cleanSNR, stats.VacuumRefSeconds, stats.PeakNormalized)
	})

	t.Run("minimum_statistics", func(t *testing.T) {
		outWAV, stats, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{
			SpindleTrack: spindleTrack,
		})
		if err != nil {
			t.Fatalf("FilterVacuumNoiseWAV failed: %v", err)
		}
		if stats.Method != "minimum_statistics" {
			t.Fatalf("expected method minimum_statistics, got %q", stats.Method)
		}
		if stats.VacuumRefSeconds != 0 {
			t.Fatalf("expected VacuumRefSeconds == 0 in minimum_statistics mode, got %.3f", stats.VacuumRefSeconds)
		}
		if stats.NoiseFloorReductionDB < 10.0 {
			t.Fatalf("expected NoiseFloorReductionDB >= 10.0 dB, got %.2f dB", stats.NoiseFloorReductionDB)
		}

		outCh, outSR, err := parsePCM16WAV(outWAV)
		if err != nil {
			t.Fatalf("parse output WAV failed: %v", err)
		}
		if outSR != sampleRate || len(outCh) != 1 || len(outCh[0]) != len(mixed) {
			t.Fatalf("unexpected output dimensions: sr=%d ch=%d len=%d", outSR, len(outCh), len(outCh[0]))
		}
		cleanSNR := measureHarmonicSNRDB(outCh[0], sampleRate, 1.25, 3.75, harmonics)
		snrGain := cleanSNR - rawSNR
		if snrGain < 8.0 {
			t.Fatalf("expected spindle/cutting harmonic SNR improvement >= 8.0 dB, got %.2f dB (raw=%.2f dB, clean=%.2f dB)", snrGain, rawSNR, cleanSNR)
		}
		t.Logf("minimum_statistics: noise_reduction=%.2f dB, harmonic_snr_gain=%.2f dB (%.2f -> %.2f dB), peak_norm=%v",
			stats.NoiseFloorReductionDB, snrGain, rawSNR, cleanSNR, stats.PeakNormalized)
	})
}

func TestFilterVacuumExtractVacuumRefHints(t *testing.T) {
	base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	rec := FlightRecording{
		JobID:     "job-1",
		StartedAt: base,
		EndedAt:   base.Add(10 * time.Second),
		ToolsSnapshot: []ToolDefinition{
			{Number: 1, Name: "3mm 2F Endmill", Flutes: 2},
			{Number: 2, Name: "4mm 3F Endmill", Flutes: 3},
		},
		Samples: []TelemetrySample{
			{At: base.Add(0 * time.Second), State: "Run", SpindleRPM: 0, FeedMMMin: 0, ActiveTool: 1},
			{At: base.Add(1 * time.Second), State: "Run", SpindleRPM: 200, FeedMMMin: 0, ActiveTool: 1},
			{At: base.Add(2 * time.Second), State: "Run", SpindleRPM: 12000, FeedMMMin: 400, ActiveTool: 1},
			{At: base.Add(3 * time.Second), State: "Run", SpindleRPM: 12000, FeedMMMin: 400, ActiveTool: 1},
			{At: base.Add(4 * time.Second), State: "Run", SpindleRPM: 12000, FeedMMMin: 0, ActiveTool: 2},
			{At: base.Add(5 * time.Second), State: "Run", SpindleRPM: 12000, FeedMMMin: 0, ActiveTool: 2},
			{At: base.Add(6 * time.Second), State: "Run", SpindleRPM: 15000, FeedMMMin: 500, ActiveTool: 2},
		},
	}

	opts := ExtractVacuumRefHints(rec, base, base.Add(6*time.Second))
	if len(opts.VacuumRefIntervals) != 2 {
		t.Fatalf("expected 2 vacuum reference intervals, got %d: %+v", len(opts.VacuumRefIntervals), opts.VacuumRefIntervals)
	}
	if opts.VacuumRefIntervals[0] != [2]float64{0, 1} {
		t.Fatalf("unexpected first interval: %+v", opts.VacuumRefIntervals[0])
	}
	if opts.VacuumRefIntervals[1] != [2]float64{4, 5} {
		t.Fatalf("unexpected second interval: %+v", opts.VacuumRefIntervals[1])
	}
	if len(opts.SpindleTrack) != 7 {
		t.Fatalf("expected 7 SpindleTrack hints, got %d", len(opts.SpindleTrack))
	}
	if opts.SpindleTrack[2].RPM != 12000 || opts.SpindleTrack[2].Flutes != 2 {
		t.Fatalf("expected T1 (12000 RPM, 2 flutes) at index 2, got %+v", opts.SpindleTrack[2])
	}
	if opts.SpindleTrack[6].RPM != 15000 || opts.SpindleTrack[6].Flutes != 3 {
		t.Fatalf("expected T2 (15000 RPM, 3 flutes) at index 6, got %+v", opts.SpindleTrack[6])
	}
}

func TestFilterVacuumSilentRefFallsBackToMinimumStatistics(t *testing.T) {
	// First 1s is vacuum-OFF silence (below -50 dBFS), followed by 3s of vacuum + cutting.
	// Providing [0, 1.0] as VacuumRefIntervals must NOT poison the noise PSD with silence;
	// it must automatically fall back to minimum_statistics.
	const sampleRate = 16000
	tail := synthVacuumAndSpindleSignal(sampleRate, 0.8, 2.2)
	samples := make([]float64, sampleRate+len(tail))
	copy(samples[sampleRate:], tail)

	inWAV := encodePCM16WAV([][]float64{samples}, sampleRate)
	_, stats, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{
		VacuumRefIntervals: [][2]float64{{0.0, 1.0}},
	})
	if err != nil {
		t.Fatalf("FilterVacuumNoiseWAV failed: %v", err)
	}
	if stats.Method != "minimum_statistics" {
		t.Fatalf("expected fallback to minimum_statistics when ref interval is silent, got %q", stats.Method)
	}
	if stats.NoiseFloorReductionDB < 10.0 {
		t.Fatalf("expected NoiseFloorReductionDB >= 10.0 dB after fallback, got %.2f dB", stats.NoiseFloorReductionDB)
	}
}

func TestFilterVacuumEdgeCases(t *testing.T) {
	const sampleRate = 16000

	t.Run("non_power_of_two_length", func(t *testing.T) {
		mixed := synthVacuumAndSpindleSignal(sampleRate, 0.6, 1.1)[:12345]
		inWAV := encodePCM16WAV([][]float64{mixed}, sampleRate)
		outWAV, stats, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		outCh, outSR, err := parsePCM16WAV(outWAV)
		if err != nil {
			t.Fatalf("parse output failed: %v", err)
		}
		if outSR != sampleRate || len(outCh[0]) != 12345 {
			t.Fatalf("expected exact sample count 12345 at 16kHz, got %d at %dHz", len(outCh[0]), outSR)
		}
		if math.Abs(stats.DurationSec-float64(12345)/float64(sampleRate)) > 1e-4 {
			t.Fatalf("unexpected duration %.6f", stats.DurationSec)
		}
	})

	t.Run("very_short_clip", func(t *testing.T) {
		short := make([]float64, 300)
		for i := range short {
			short[i] = 0.2 * math.Sin(2.0*math.Pi*440.0*float64(i)/float64(sampleRate))
		}
		inWAV := encodePCM16WAV([][]float64{short}, sampleRate)
		outWAV, stats, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{})
		if err != nil {
			t.Fatalf("short clip failed: %v", err)
		}
		outCh, _, err := parsePCM16WAV(outWAV)
		if err != nil {
			t.Fatalf("parse short output failed: %v", err)
		}
		if len(outCh[0]) != len(short) {
			t.Fatalf("expected %d samples, got %d", len(short), len(outCh[0]))
		}
		if !finite(stats.NoiseFloorReductionDB) {
			t.Fatalf("expected finite NoiseFloorReductionDB, got %v", stats.NoiseFloorReductionDB)
		}
	})

	t.Run("pure_silence", func(t *testing.T) {
		zeros := make([]float64, sampleRate)
		inWAV := encodePCM16WAV([][]float64{zeros}, sampleRate)
		outWAV, stats, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{
			VacuumRefIntervals: [][2]float64{{0, 0.5}},
		})
		if err != nil {
			t.Fatalf("silence failed: %v", err)
		}
		if stats.NoiseFloorReductionDB != 0 {
			t.Fatalf("expected 0 dB reduction on silence, got %.3f", stats.NoiseFloorReductionDB)
		}
		if stats.PeakNormalized {
			t.Fatalf("expected PeakNormalized=false on silence")
		}
		outCh, _, err := parsePCM16WAV(outWAV)
		if err != nil {
			t.Fatalf("parse silence output failed: %v", err)
		}
		for i, v := range outCh[0] {
			if v != 0 {
				t.Fatalf("expected zero output at sample %d, got %f", i, v)
			}
		}
	})

	t.Run("stereo_wav", func(t *testing.T) {
		left := synthVacuumAndSpindleSignal(sampleRate, 1.0, 2.0)
		right := make([]float64, len(left))
		for i := range left {
			right[i] = 0.85 * left[i]
		}
		inWAV := encodePCM16WAV([][]float64{left, right}, sampleRate)
		outWAV, stats, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{
			VacuumRefIntervals: [][2]float64{{0, 1.0}},
		})
		if err != nil {
			t.Fatalf("stereo failed: %v", err)
		}
		if stats.Method != "telemetry_vacuum_ref" {
			t.Fatalf("expected telemetry_vacuum_ref, got %q", stats.Method)
		}
		if stats.NoiseFloorReductionDB < 10.0 {
			t.Fatalf("expected >= 10 dB noise reduction on stereo WAV, got %.2f dB", stats.NoiseFloorReductionDB)
		}
		outCh, outSR, err := parsePCM16WAV(outWAV)
		if err != nil {
			t.Fatalf("parse stereo output failed: %v", err)
		}
		if outSR != sampleRate || len(outCh) != 2 || len(outCh[0]) != len(left) || len(outCh[1]) != len(right) {
			t.Fatalf("unexpected stereo output: sr=%d ch=%d lenL=%d", outSR, len(outCh), len(outCh[0]))
		}
	})

	t.Run("extra_chunks_before_data", func(t *testing.T) {
		mixed := synthVacuumAndSpindleSignal(sampleRate, 0.8, 1.2)
		baseWAV := encodePCM16WAV([][]float64{mixed}, sampleRate)
		// Splice an odd-length JUNK chunk + LIST/INFO chunk between fmt and data.
		junkPayload := []byte("hello-junk!") // 11 bytes -> requires 1 pad byte
		listPayload := []byte("INFOISFT\x08\x00\x00\x00CNCdeck\x00")
		var custom []byte
		custom = append(custom, baseWAV[:36]...) // RIFF header + fmt chunk
		custom = append(custom, "JUNK"...)
		custom = binary.LittleEndian.AppendUint32(custom, uint32(len(junkPayload)))
		custom = append(custom, junkPayload...)
		custom = append(custom, 0) // odd-size pad byte
		custom = append(custom, "LIST"...)
		custom = binary.LittleEndian.AppendUint32(custom, uint32(len(listPayload)))
		custom = append(custom, listPayload...)
		custom = append(custom, baseWAV[36:]...) // data chunk
		binary.LittleEndian.PutUint32(custom[4:8], uint32(len(custom)-8))

		outWAV, stats, err := FilterVacuumNoiseWAV(custom, VacuumFilterOptions{})
		if err != nil {
			t.Fatalf("WAV with extra chunks failed: %v", err)
		}
		outCh, _, err := parsePCM16WAV(outWAV)
		if err != nil {
			t.Fatalf("parse output failed: %v", err)
		}
		if len(outCh[0]) != len(mixed) || stats.NoiseFloorReductionDB < 8.0 {
			t.Fatalf("unexpected result for extra-chunk WAV: len=%d red=%.2f dB", len(outCh[0]), stats.NoiseFloorReductionDB)
		}
	})

	t.Run("corrupt_headers", func(t *testing.T) {
		cases := []struct {
			name string
			data []byte
		}{
			{"empty", nil},
			{"too_short", []byte("RIFF1234")},
			{"bad_magic", []byte("NOPE\x00\x00\x00\x00WAVE")},
			{"truncated_chunk", append([]byte("RIFF\x20\x00\x00\x00WAVEfmt "), []byte{0xff, 0x00, 0x00, 0x00, 1, 2}...)},
			{"missing_data", func() []byte {
				b := encodePCM16WAV([][]float64{{0.1, 0.2}}, sampleRate)
				return b[:36]
			}()},
			{"zero_frames", encodePCM16WAV([][]float64{{}}, sampleRate)},
			{"unsupported_float32", func() []byte {
				b := encodePCM16WAV([][]float64{{0.1, 0.2, 0.3, 0.4}}, sampleRate)
				binary.LittleEndian.PutUint16(b[20:22], 3)  // IEEE float
				binary.LittleEndian.PutUint16(b[34:36], 32) // 32-bit
				return b
			}()},
			{"unsupported_3ch", func() []byte {
				b := encodePCM16WAV([][]float64{{0.1, 0.2, 0.3, 0.4, 0.5, 0.6}}, sampleRate)
				binary.LittleEndian.PutUint16(b[22:24], 3)
				return b
			}()},
		}
		for _, tc := range cases {
			if _, _, err := FilterVacuumNoiseWAV(tc.data, VacuumFilterOptions{}); err == nil {
				t.Errorf("case %s: expected error, got nil", tc.name)
			}
		}
	})
}

func TestFilterVacuumHarmonicProtection(t *testing.T) {
	const sampleRate = 16000
	const totalSec = 3.0
	const preSec = 1.0
	totalSamples := int(totalSec * sampleRate)
	preSamples := int(preSec * sampleRate)

	rng := rand.New(rand.NewSource(99))
	samples := make([]float64, totalSamples)
	// Loud stationary broadband noise at ~ -12 dBFS
	for i := 0; i < totalSamples; i++ {
		samples[i] = rng.NormFloat64() * 0.25
	}
	// Add subtle 12000 RPM (200 Hz) + 2F tooth-passing (400 Hz, 800 Hz) tones during [1s, 3s)
	// just barely above the per-bin noise floor so harmonic floor boost visibly preserves them.
	for i := preSamples; i < totalSamples; i++ {
		tSec := float64(i) / float64(sampleRate)
		samples[i] += 0.015*math.Sin(2.0*math.Pi*200.0*tSec) +
			0.015*math.Sin(2.0*math.Pi*400.0*tSec) +
			0.015*math.Sin(2.0*math.Pi*800.0*tSec)
	}
	inWAV := encodePCM16WAV([][]float64{samples}, sampleRate)

	outNoHint, _, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{
		VacuumRefIntervals: [][2]float64{{0, 1.0}},
		Oversubtraction:    2.6,
	})
	if err != nil {
		t.Fatalf("without hint failed: %v", err)
	}
	outWithHint, _, err := FilterVacuumNoiseWAV(inWAV, VacuumFilterOptions{
		VacuumRefIntervals: [][2]float64{{0, 1.0}},
		Oversubtraction:    2.6,
		SpindleTrack: []SpindleAudioHint{
			{OffsetSec: 0.0, RPM: 0, Flutes: 2},
			{OffsetSec: 1.0, RPM: 12000, Flutes: 2},
		},
	})
	if err != nil {
		t.Fatalf("with hint failed: %v", err)
	}

	chNo, _, _ := parsePCM16WAV(outNoHint)
	chWith, _, _ := parsePCM16WAV(outWithHint)
	harmonics := []float64{200.0, 400.0, 800.0}
	snrNo := measureHarmonicSNRDB(chNo[0], sampleRate, 1.25, 2.75, harmonics)
	snrWith := measureHarmonicSNRDB(chWith[0], sampleRate, 1.25, 2.75, harmonics)
	if snrWith < snrNo {
		t.Fatalf("expected harmonic protection to preserve or improve harmonic SNR: with=%.2f dB, without=%.2f dB", snrWith, snrNo)
	}
	t.Logf("harmonic protection SNR: without=%.2f dB, with=%.2f dB (delta=%+.2f dB)", snrNo, snrWith, snrWith-snrNo)
}

func TestFilterVacuumFFTRoundTripAccuracy(t *testing.T) {
	const N = 2048
	plan := newRadix2FFTPlan(N)
	orig := make([]float64, N)
	re := make([]float64, N)
	im := make([]float64, N)
	for i := 0; i < N; i++ {
		v := 0.5*math.Sin(2.0*math.Pi*13.0*float64(i)/float64(N)) + 0.3*math.Cos(2.0*math.Pi*77.0*float64(i)/float64(N))
		orig[i] = v
		re[i] = v
	}
	plan.forward(re, im)
	plan.inverse(re, im)
	for i := 0; i < N; i++ {
		if math.Abs(re[i]-orig[i]) > 1e-12 || math.Abs(im[i]-0) > 1e-12 {
			t.Fatalf("FFT/IFFT mismatch at %d: got (%g, %g), want (%g, 0)", i, re[i], im[i], orig[i])
		}
	}
}

func TestFilterVacuumOffTelemetryBypassesAggressiveSubtraction(t *testing.T) {
	const sampleRate = 16000
	base := time.Date(2026, 12, 13, 23, 0, 0, 0, time.UTC)
	extOff := false
	rec := FlightRecording{
		JobID:     "job-vac-off",
		StartedAt: base,
		EndedAt:   base.Add(4 * time.Second),
		Samples: []TelemetrySample{
			{At: base.Add(0 * time.Second), State: "Run", SpindleRPM: 0, FeedMMMin: 0, EXTOn: &extOff},
			{At: base.Add(1 * time.Second), State: "Run", SpindleRPM: 11000, FeedMMMin: 500, EXTOn: &extOff},
			{At: base.Add(3 * time.Second), State: "Run", SpindleRPM: 11000, FeedMMMin: 500, EXTOn: &extOff},
		},
	}

	opts := ExtractVacuumRefHints(rec, base, base.Add(4*time.Second))
	if !opts.VacuumOff {
		t.Fatalf("expected VacuumOff=true when EXTOn telemetry is consistently false, got %+v", opts)
	}
	if len(opts.VacuumRefIntervals) != 0 {
		t.Fatalf("expected no vacuum reference intervals when EXTOn=false, got %+v", opts.VacuumRefIntervals)
	}

	// Clean spindle audio without vacuum noise must pass through intact with a clear warning.
	clean := make([]float64, sampleRate*2)
	for i := range clean {
		sec := float64(i) / float64(sampleRate)
		clean[i] = 0.25 * math.Sin(2.0*math.Pi*183.33*sec)
	}
	inWAV := encodePCM16WAV([][]float64{clean}, sampleRate)
	outWAV, stats, err := FilterVacuumNoiseWAV(inWAV, opts)
	if err != nil {
		t.Fatalf("FilterVacuumNoiseWAV(VacuumOff): %v", err)
	}
	if stats.Method != denoiseMethodVacuumOff {
		t.Fatalf("expected method %q, got %q", denoiseMethodVacuumOff, stats.Method)
	}
	if stats.Warning == "" {
		t.Fatal("expected clear warning when vacuum was off throughout recording")
	}
	if stats.NoiseFloorReductionDB != 0 || stats.PeakNormalized {
		t.Fatalf("expected passthrough stats (0 dB, PeakNormalized=false), got %+v", stats)
	}
	outCh, _, err := parsePCM16WAV(outWAV)
	if err != nil || len(outCh[0]) != len(clean) {
		t.Fatalf("parse passthrough WAV failed: err=%v len=%d", err, len(outCh))
	}
	for i := 0; i < len(clean); i += 97 {
		if math.Abs(outCh[0][i]-clean[i]) > 1e-3 {
			t.Fatalf("expected clean spindle audio preserved untouched at sample %d: got %.5f want %.5f", i, outCh[0][i], clean[i])
		}
	}
}
