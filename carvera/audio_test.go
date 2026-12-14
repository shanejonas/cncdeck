package carvera

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func synthSignal(sampleRate, numSamples int, tones []struct{ hz, amp float64 }) []float64 {
	out := make([]float64, numSamples)
	for i := 0; i < numSamples; i++ {
		t := float64(i) / float64(sampleRate)
		var v float64
		for _, tone := range tones {
			v += tone.amp * math.Sin(2.0*math.Pi*tone.hz*t)
		}
		out[i] = v
	}
	return out
}

func writeTestWAV(t *testing.T, path string, sampleRate, channels int, samples []float64) {
	t.Helper()
	numFrames := len(samples)
	dataBytes := numFrames * channels * 2

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataBytes))
	buf.WriteString("WAVE")

	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&buf, binary.LittleEndian, uint16(channels))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*channels*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(channels*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))

	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataBytes))
	for _, s := range samples {
		if s > 0.999 {
			s = 0.999
		} else if s < -0.999 {
			s = -0.999
		}
		v := int16(math.Round(s * 32767.0))
		for ch := 0; ch < channels; ch++ {
			_ = binary.Write(&buf, binary.LittleEndian, v)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatalf("write WAV %s: %v", path, err)
	}
}

func openAudioTestController(t *testing.T, cfg Config) *Controller {
	t.Helper()
	if cfg.Database == "" {
		cfg.Database = filepath.Join(t.TempDir(), "state.db")
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 100 * time.Millisecond
	}
	c, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestAudioFFT2048PeakAccuracy(t *testing.T) {
	binHz := float64(audioSampleRateHz) / float64(audioFFTSize) // 7.8125 Hz

	for _, targetHz := range []float64{400, 800, 1840} {
		sig := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
			{hz: targetHz, amp: 0.6},
		})
		mags := computeFFT2048(sig)

		peakBin := 0
		peakMag := -1.0
		for i := 1; i < len(mags); i++ {
			if mags[i] > peakMag {
				peakMag = mags[i]
				peakBin = i
			}
		}
		gotHz := float64(peakBin) * binHz
		if math.Abs(gotHz-targetHz) > binHz {
			t.Fatalf("tone %.1f Hz: peak bin %d (%.2f Hz) exceeds 1-bin tolerance %.4f Hz", targetHz, peakBin, gotHz, binHz)
		}
	}
}

func TestAudioChatterIndexSeparation(t *testing.T) {
	// 12000 RPM, 2 flutes -> f_t = 400 Hz; harmonics at 400, 800, 1200, 1600 Hz.
	cleanSig := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 400, amp: 0.35},
		{hz: 800, amp: 0.20},
		{hz: 1200, amp: 0.10},
	})
	cleanMags := computeFFT2048(cleanSig)
	cleanIdx, _, cleanFt := analyzeChatterSpectrum(cleanMags[:], 12000, 2)
	if math.Abs(cleanFt-400) > 0.01 {
		t.Fatalf("expected tooth frequency 400 Hz, got %.2f", cleanFt)
	}
	if cleanIdx >= 25 {
		t.Fatalf("expected low chatter index for clean harmonics, got %.2f", cleanIdx)
	}

	chatterSig := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 400, amp: 0.30},
		{hz: 800, amp: 0.15},
		{hz: 1840, amp: 0.40},
	})
	chatterMags := computeFFT2048(chatterSig)
	chatterIdx, peakHz, _ := analyzeChatterSpectrum(chatterMags[:], 12000, 2)
	if chatterIdx <= 62 {
		t.Fatalf("expected chatter index > 62 for 1840 Hz tone, got %.2f", chatterIdx)
	}
	binHz := float64(audioSampleRateHz) / float64(audioFFTSize)
	if math.Abs(peakHz-1840) > binHz {
		t.Fatalf("expected peak chatter near 1840 Hz, got %.2f Hz", peakHz)
	}

	bins := downsampleSpectrumBins(chatterMags[:])
	if len(bins) != audioDisplayBins {
		t.Fatalf("expected %d display bins, got %d", audioDisplayBins, len(bins))
	}
	for i, v := range bins {
		if v < 0 || v > 255 {
			t.Fatalf("bin[%d]=%d out of 0..255 range", i, v)
		}
	}
	expectedBin := int(math.Round(1840.0 / (audioMaxHz / float64(audioDisplayBins))))
	if bins[expectedBin] < 180 && bins[expectedBin-1] < 180 {
		t.Fatalf("expected strong peak around display bin %d, got %d / %d", expectedBin, bins[expectedBin-1], bins[expectedBin])
	}
}

func TestAudioWAVResampling48kTo16kAndLiveStreaming(t *testing.T) {
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "chatter_48k_stereo.wav")
	// 0.25s of 48 kHz stereo audio containing harmonics + 1840 Hz chatter.
	srcSamples := synthSignal(48000, 12000, []struct{ hz, amp float64 }{
		{hz: 400, amp: 0.25},
		{hz: 800, amp: 0.12},
		{hz: 1840, amp: 0.45},
	})
	writeTestWAV(t, wavPath, 48000, 2, srcSamples)

	resampled, origRate, err := loadWAVMono16k(wavPath)
	if err != nil {
		t.Fatalf("loadWAVMono16k failed: %v", err)
	}
	if origRate != 48000 {
		t.Fatalf("expected original rate 48000, got %d", origRate)
	}
	if len(resampled) != 4000 {
		t.Fatalf("expected 4000 resampled samples (0.25s @ 16kHz), got %d", len(resampled))
	}

	c := openAudioTestController(t, Config{
		AudioInput:     "file:" + wavPath,
		AudioAutoStart: true,
	})

	devices := c.ListAudioDevices(context.Background())
	foundWAV := false
	for _, dev := range devices {
		if dev.ID == "file:"+wavPath && dev.Backend == "file" {
			foundWAV = true
			break
		}
	}
	if !foundWAV {
		t.Fatalf("expected configured WAV device in ListAudioDevices, got %+v", devices)
	}

	ch, unsub := c.SubscribeAudio()
	defer unsub()

	var frame AudioFrame
	for i := 0; i < 3; i++ {
		select {
		case frame = <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for live audio frame %d", i+1)
		}
	}

	if frame.SampleRateHz != 16000 || frame.MaxHz != 4000 {
		t.Fatalf("unexpected frame metadata: sr=%d maxHz=%.1f", frame.SampleRateHz, frame.MaxHz)
	}
	if len(frame.Bins) != 256 {
		t.Fatalf("expected 256 bins, got %d", len(frame.Bins))
	}
	if !frame.ChatterActive || frame.ChatterIndex <= 62 {
		t.Fatalf("expected active chatter > 62 from resampled 48k WAV, got active=%v index=%.2f peak=%.2f",
			frame.ChatterActive, frame.ChatterIndex, frame.PeakChatterHz)
	}
	if math.Abs(frame.PeakChatterHz-1840) > 16 {
		t.Fatalf("expected peak chatter near 1840 Hz after 48k->16k resampling, got %.2f Hz", frame.PeakChatterHz)
	}

	stopped := c.StopAudio()
	if stopped.Running {
		t.Fatal("expected Running=false after StopAudio")
	}
}

func TestAudioAutoNudgeM220AndCooldown(t *testing.T) {
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "chatter_16k.wav")
	srcSamples := synthSignal(16000, 16000, []struct{ hz, amp float64 }{
		{hz: 400, amp: 0.25},
		{hz: 1840, amp: 0.50},
	})
	writeTestWAV(t, wavPath, 16000, 1, srcSamples)

	c := openAudioTestController(t, Config{
		AudioInput: "file:" + wavPath,
	})

	evCh, evUnsub, _ := c.Events.Subscribe(0)
	defer evUnsub()

	_, err := c.StartAudio(context.Background(), AudioConfig{
		Input:            "file:" + wavPath,
		RPM:              12000,
		Flutes:           2,
		AutoNudge:        true,
		ChatterThreshold: 62,
	}, false)
	if err != nil {
		t.Fatalf("StartAudio with configured file failed: %v", err)
	}

	// Wait for sustained chatter (>= 1.5s) to trigger the first M220 feed nudge.
	deadline := time.After(4 * time.Second)
	var alertPayload map[string]any
	for alertPayload == nil {
		select {
		case ev := <-evCh:
			if ev.Kind == "chatter_alert" {
				if err := json.Unmarshal(ev.Data, &alertPayload); err != nil {
					t.Fatalf("unmarshal chatter_alert: %v", err)
				}
			}
		case <-deadline:
			st := c.AudioStatus(context.Background())
			t.Fatalf("timed out waiting for chatter_alert; audio status: %+v", st)
		}
	}

	if got, _ := alertPayload["observed_percent"].(float64); got != 90 {
		t.Fatalf("expected observed_percent=90 in chatter_alert, got %v", alertPayload)
	}
	if got, _ := alertPayload["nudge_count"].(float64); got != 1 {
		t.Fatalf("expected nudge_count=1 in chatter_alert, got %v", alertPayload)
	}

	audioSt := c.AudioStatus(context.Background())
	if audioSt.NudgeCount != 1 || audioSt.LastNudgeAt == "" {
		t.Fatalf("expected NudgeCount=1 and LastNudgeAt populated, got %+v", audioSt)
	}

	// Verify live machine feed override actually stepped down to 90%.
	machineSt, err := c.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if machineSt.Report == nil || len(machineSt.Report.Feed) < 3 || math.Round(machineSt.Report.Feed[2]) != 90 {
		t.Fatalf("expected simulator feed override 90%%, got %+v", machineSt.Report)
	}

	// Wait past a second 1.5s sustain period (while still inside the 8s cooldown)
	// and verify no second nudge fires during cooldown.
	time.Sleep(1800 * time.Millisecond)
	afterCooldownWait := c.AudioStatus(context.Background())
	if afterCooldownWait.NudgeCount != 1 {
		t.Fatalf("expected cooldown to prevent second nudge within 8s, got NudgeCount=%d", afterCooldownWait.NudgeCount)
	}
}

func TestAudioSecurityInputValidation(t *testing.T) {
	dir := t.TempDir()
	allowedWAV := filepath.Join(dir, "allowed.wav")
	otherWAV := filepath.Join(dir, "other.wav")
	samples := synthSignal(16000, 4096, []struct{ hz, amp float64 }{{hz: 400, amp: 0.3}})
	writeTestWAV(t, allowedWAV, 16000, 1, samples)
	writeTestWAV(t, otherWAV, 16000, 1, samples)

	c := openAudioTestController(t, Config{
		AudioInput: "file:" + allowedWAV,
	})

	// Untrusted file path must be rejected when allowAnyFile=false.
	if _, err := c.StartAudio(context.Background(), AudioConfig{Input: "file:" + otherWAV}, false); err == nil {
		t.Fatal("expected untrusted file: input to be rejected")
	} else if !strings.Contains(err.Error(), "daemon command line") {
		t.Fatalf("unexpected error message for untrusted file: %v", err)
	}

	// Flag injection and control characters must be rejected.
	badInputs := []string{
		"avfoundation:-loglevel",
		"alsa: -f",
		"pulse:-i",
		"avfoundation::0\n-i",
		"alsa:default\x00evil",
		"pulse:http://127.0.0.1:8080/x",
		"file:",
		"avfoundation:",
		"unknown:foo",
	}
	for _, bad := range badInputs {
		if _, err := c.StartAudio(context.Background(), AudioConfig{Input: bad}, false); err == nil {
			t.Fatalf("expected StartAudio to reject %q", bad)
		}
		if _, err := c.UpdateAudioConfig(AudioConfig{Input: bad}); err == nil {
			t.Fatalf("expected UpdateAudioConfig to reject %q", bad)
		}
	}

	// Configured file path is permitted even with allowAnyFile=false.
	st, err := c.StartAudio(context.Background(), AudioConfig{Input: "file:" + allowedWAV}, false)
	if err != nil {
		t.Fatalf("expected configured file input to succeed, got %v", err)
	}
	if !st.Running || st.Backend != "file" {
		t.Fatalf("unexpected status after starting configured WAV: %+v", st)
	}
}

func TestAudioDeviceParsers(t *testing.T) {
	avfOut := `
[AVFoundation indev @ 0x7f8] AVFoundation video devices:
[AVFoundation indev @ 0x7f8] [0] FaceTime HD Camera
[AVFoundation indev @ 0x7f8] [1] Capture screen 0
[AVFoundation indev @ 0x7f8] AVFoundation audio devices:
[AVFoundation indev @ 0x7f8] [0] MacBook Pro Microphone
[AVFoundation indev @ 0x7f8] [1] REDRAGON Live Webcam Audio  [uid:AppleUSBAudioEngine:Jieli Technology:USB PHY 2.0:1124000:3]
`
	avfDevs := parseAVFoundationAudioDevices(avfOut)
	if len(avfDevs) != 2 {
		t.Fatalf("expected 2 AVFoundation audio devices, got %+v", avfDevs)
	}
	if avfDevs[0].ID != "avfoundation::0" || avfDevs[0].Name != "MacBook Pro Microphone" || avfDevs[0].Backend != "avfoundation" {
		t.Fatalf("unexpected AVFoundation device 0: %+v", avfDevs[0])
	}
	if avfDevs[1].ID != "avfoundation::1" || avfDevs[1].Name != "REDRAGON Live Webcam Audio" {
		t.Fatalf("unexpected AVFoundation device 1: %+v", avfDevs[1])
	}

	// Verify quiet-room RMS floor suppresses USB mic self-noise without dulling loud cuts.
	if got := applyChatterRMSFloor(90.0, -55.0); got != 0 {
		t.Fatalf("expected 0 at -55 dB, got %.2f", got)
	}
	if got := applyChatterRMSFloor(90.0, -47.0); math.Abs(got-45.0) > 0.01 {
		t.Fatalf("expected 45.0 at -47 dB midpoint, got %.2f", got)
	}
	if got := applyChatterRMSFloor(90.0, -28.0); got != 90.0 {
		t.Fatalf("expected unattenuated 90.0 at -28 dB, got %.2f", got)
	}

	alsaOut := `
**** List of CAPTURE Hardware Devices ****
card 1: Webcam [USB Webcam], device 0: USB Audio [USB Audio]
  Subdevices: 1/1
card 2: Mic [UMC22], device 0: UMC22 [UMC22]
`
	alsaDevs := parseALSACaptureDevices(alsaOut)
	if len(alsaDevs) != 2 {
		t.Fatalf("expected 2 ALSA capture devices, got %+v", alsaDevs)
	}
	if alsaDevs[0].ID != "alsa:plughw:1,0" || alsaDevs[0].Name != "USB Webcam - USB Audio" || alsaDevs[0].Backend != "alsa" {
		t.Fatalf("unexpected ALSA device 0: %+v", alsaDevs[0])
	}
	if alsaDevs[1].ID != "alsa:plughw:2,0" || alsaDevs[1].Name != "UMC22" {
		t.Fatalf("unexpected ALSA device 1: %+v", alsaDevs[1])
	}
}

func TestAudioAbruptCloseCleanup(t *testing.T) {
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "loop.wav")
	samples := synthSignal(16000, 4096, []struct{ hz, amp float64 }{
		{hz: 400, amp: 0.3},
		{hz: 1840, amp: 0.4},
	})
	writeTestWAV(t, wavPath, 16000, 1, samples)

	c, err := Open(context.Background(), Config{
		Database:       filepath.Join(t.TempDir(), "state.db"),
		PollInterval:   100 * time.Millisecond,
		AudioInput:     "file:" + wavPath,
		AudioAutoStart: true,
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// One active subscriber and one deliberately unread slow subscriber.
	fastCh, fastUnsub := c.SubscribeAudio()
	defer fastUnsub()
	slowCh, slowUnsub := c.SubscribeAudio()
	defer slowUnsub()

	// Wait for at least 1 frame to flow while slowCh fills up.
	select {
	case <-fastCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for audio frame before abrupt Close")
	}
	time.Sleep(150 * time.Millisecond)

	// Abruptly close controller while audio capture is actively publishing.
	c.Close()

	// Drain any buffered frames and verify subscriber channel closes promptly.
	closed := false
	timeout := time.After(2 * time.Second)
	for !closed {
		select {
		case _, ok := <-slowCh:
			if !ok {
				closed = true
			}
		case <-timeout:
			t.Fatal("subscriber channel did not close on Controller.Close")
		}
	}
}

func TestAudioAcousticRPMClippingAndOverload(t *testing.T) {
	// 1. Sub-bin parabolic acoustic RPM accuracy on a 175 Hz bogging tone (10,500 RPM vs 12,000 RPM target).
	bogSig := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 175.0, amp: 1.35}, // intentionally exceeds +/-1.0 so PCM saturates/clips
	})
	for i := range bogSig {
		if bogSig[i] > 1.0 {
			bogSig[i] = 1.0
		} else if bogSig[i] < -1.0 {
			bogSig[i] = -1.0
		}
	}
	clipPct := computeClipPct(bogSig)
	if clipPct <= 20.0 {
		t.Fatalf("expected high PCM clipping >20%% on saturated bogging tone, got %.2f%%", clipPct)
	}
	mags := computeFFT2048(bogSig)
	estRPM, _, ok := estimateAcousticRPM(mags[:], 12000)
	if !ok {
		t.Fatal("expected estimateAcousticRPM to lock onto 175 Hz fundamental")
	}
	if math.Abs(estRPM-10500) > 120 {
		t.Fatalf("expected AcousticRPM ~10500 RPM for 175 Hz tone, got %.0f RPM", estRPM)
	}

	// 2. End-to-end WAV stream with active flight recording triggers AcousticRPM, MicClipping,
	//    AcousticOverload, and publishes an acoustic_overload watchdog_alert event.
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "bogging_clip.wav")
	writeTestWAV(t, wavPath, 16000, 1, bogSig)

	c := openAudioTestController(t, Config{
		AudioInput: "file:" + wavPath,
	})
	c.BeginFlightRecording("job-acoustic-overload", "bore.nc")
	defer func() { _, _ = c.FinishFlightRecording("job-acoustic-overload") }()

	evCh, evUnsub, _ := c.Events.Subscribe(0)
	defer evUnsub()

	frameCh, frameUnsub := c.SubscribeAudio()
	defer frameUnsub()

	if _, err := c.StartAudio(context.Background(), AudioConfig{
		Input:  "file:" + wavPath,
		RPM:    12000,
		Flutes: 2,
	}, false); err != nil {
		t.Fatalf("StartAudio: %v", err)
	}

	var sawOverloadFrame bool
	deadline := time.After(3 * time.Second)
	for !sawOverloadFrame {
		select {
		case f := <-frameCh:
			if f.MicClipping && f.AcousticOverload && f.AcousticRPMDroopPct >= 10.0 && math.Abs(f.AcousticRPM-10500) <= 200 {
				sawOverloadFrame = true
			}
		case <-deadline:
			st := c.AudioStatus(context.Background())
			t.Fatalf("timed out waiting for AcousticOverload frame; status=%+v", st)
		}
	}

	var sawWatchdogAlert bool
	alertDeadline := time.After(2 * time.Second)
	for !sawWatchdogAlert {
		select {
		case ev := <-evCh:
			if ev.Kind == "watchdog_alert" {
				var alert WatchdogAlert
				if err := json.Unmarshal(ev.Data, &alert); err == nil && alert.Code == "acoustic_overload" {
					sawWatchdogAlert = true
				}
			}
		case <-alertDeadline:
			t.Fatalf("timed out waiting for acoustic_overload watchdog_alert; alerts=%+v", c.RecentWatchdogAlerts())
		}
	}

	// 3. Condition (b): rolling fundamental-band baseline + sustained >= +9 dB surge + >= 25% clipping
	//    triggers overload after 4 frames even when fundamental stays at 200 Hz, while a single transient
	//    frame or moderate +5 dB entry does not spam false alerts.
	c2 := openAudioTestController(t, Config{})
	c2.audio.mu.Lock()
	c2.audio.backend = "file"
	c2.audio.rpm = 12000
	c2.audio.mu.Unlock()

	var wg sync.WaitGroup
	dsp := &dspState{am: c2.audio, nudgeWG: &wg}
	t0 := time.Now().UTC()

	normal200 := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 200.0, amp: 0.25},
	})
	for i := 0; i < 4; i++ {
		dsp.processWindow(context.Background(), normal200, t0.Add(time.Duration(i)*64*time.Millisecond))
	}
	if c2.AudioStatus(context.Background()).AcousticOverload {
		t.Fatal("expected no overload during normal 200 Hz cutting baseline")
	}

	// +12 dB clipped surge at 200 Hz (> +9 dB above baseline and > 25% clipping).
	surge200 := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 200.0, amp: 1.40},
	})
	for i := range surge200 {
		if surge200[i] > 1.0 {
			surge200[i] = 1.0
		} else if surge200[i] < -1.0 {
			surge200[i] = -1.0
		}
	}
	// Single transient frame must NOT trip acoustic overload.
	dsp.processWindow(context.Background(), surge200, t0.Add(5*64*time.Millisecond))
	if c2.AudioStatus(context.Background()).AcousticOverload {
		t.Fatal("expected single clipped surge frame not to trip AcousticOverload")
	}
	// 3 more consecutive frames (4 total = ~256 ms) must trip AcousticOverload.
	for i := 6; i <= 8; i++ {
		dsp.processWindow(context.Background(), surge200, t0.Add(time.Duration(i)*64*time.Millisecond))
	}
	st2 := c2.AudioStatus(context.Background())
	if !st2.MicClipping || !st2.AcousticOverload || st2.ClipPct < 25.0 {
		t.Fatalf("expected MicClipping + AcousticOverload after 4 sustained surge frames, got %+v", st2)
	}
	wg.Wait()
}

func TestAudioAutoNudgeSkippedWhenMachineNotCutting(t *testing.T) {
	c := openAudioTestController(t, Config{})
	c.audio.mu.Lock()
	c.audio.backend = "avfoundation"
	c.audio.mu.Unlock()

	// Simulator is in Idle state (not Run, RPM=0) -> executeAutoNudge must skip without sending M220.
	c.audio.executeAutoNudge(context.Background(), 80, 1840, 62, 400, 12000, 2)
	st := c.AudioStatus(context.Background())
	if st.NudgeCount != 0 {
		t.Fatalf("expected auto-nudge skipped while machine is Idle, got NudgeCount=%d", st.NudgeCount)
	}
	if !strings.Contains(st.StatusText, "skipped") {
		t.Fatalf("expected skipped status text, got %q", st.StatusText)
	}
}

func TestAudioOneFluteHigherHarmonicsAndAcousticRPMLock(t *testing.T) {
	// 1. 1-flute tool at 11,000 RPM (f_tooth = 183.33 Hz):
	//    1x (183.3 Hz) sits below 400 Hz, and higher tooth harmonics (6x=1100, 7x=1283,
	//    9x=1650, 14x=2567 Hz) must be notched so clean 1F cuts do not score as chatter.
	clean1F := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 183.33, amp: 0.25},
		{hz: 366.67, amp: 0.14},
		{hz: 1100.0, amp: 0.06},
		{hz: 1283.33, amp: 0.05},
		{hz: 1650.0, amp: 0.04},
		{hz: 2566.67, amp: 0.03},
	})
	mags1F := computeFFT2048(clean1F)
	idxClean, _, ft := analyzeChatterSpectrum(mags1F[:], 11000, 1)
	if math.Abs(ft-183.33) > 0.05 {
		t.Fatalf("expected 1F tooth frequency ~183.33 Hz, got %.2f Hz", ft)
	}
	if idxClean >= 35.0 {
		t.Fatalf("expected clean 1F higher harmonics to score low chatter (<35, well below 62 threshold), got %.2f", idxClean)
	}

	// Non-harmonic chatter tone at 1740 Hz (well clear of 9x=1650 and 10x=1833 Hz) must still trip high chatter.
	chatter1F := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 183.33, amp: 0.20},
		{hz: 1283.33, amp: 0.12},
		{hz: 1740.0, amp: 0.40},
	})
	magsChatter1F := computeFFT2048(chatter1F)
	idxChatter, peakHz, _ := analyzeChatterSpectrum(magsChatter1F[:], 11000, 1)
	if idxChatter <= 62.0 {
		t.Fatalf("expected real 1740 Hz non-harmonic chatter on 1F tool > 62, got %.2f", idxChatter)
	}
	if math.Abs(peakHz-1740.0) > 16.0 {
		t.Fatalf("expected peak chatter near 1740 Hz, got %.2f Hz", peakHz)
	}

	// 2. Target-frequency lock: quiet 11,000 RPM spindle (183.3 Hz) with a louder
	//    135 Hz room/stepper tone (no 2f harmonic) must stay locked on 11,000 RPM.
	withRoomTone := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 135.0, amp: 0.18},  // room/stepper tone
		{hz: 183.33, amp: 0.12}, // actual 11,000 RPM spindle fundamental
		{hz: 366.67, amp: 0.08}, // 2f spindle harmonic
	})
	magsRoom := computeFFT2048(withRoomTone)
	estRPM, _, highConf, ok := estimateAcousticRPMDetailed(magsRoom[:], 11000)
	if !ok || !highConf {
		t.Fatalf("expected high-confidence target lock, got ok=%v highConf=%v rpm=%.0f", ok, highConf, estRPM)
	}
	if math.Abs(estRPM-11000) > 150 {
		t.Fatalf("expected target lock near 11,000 RPM despite 135 Hz room tone, got %.0f RPM", estRPM)
	}

	// 3. Harmonic product scoring: when spindle genuinely bogs to 160 Hz (9,600 RPM)
	//    with a 2f=320 Hz harmonic while a non-harmonic 135 Hz tone is slightly louder,
	//    harmonic product mag(f)*mag(2f) picks 160 Hz (9,600 RPM), not 135 Hz.
	bogHarmonic := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 135.0, amp: 0.14}, // non-harmonic room tone (no 270 Hz 2f)
		{hz: 160.0, amp: 0.12}, // bogging spindle fundamental
		{hz: 320.0, amp: 0.10}, // 2f bogging spindle harmonic
	})
	magsBog := computeFFT2048(bogHarmonic)
	bogRPM, _, bogConf, bogOK := estimateAcousticRPMDetailed(magsBog[:], 12000)
	if !bogOK || !bogConf || math.Abs(bogRPM-9600) > 150 {
		t.Fatalf("expected harmonic product to pick ~9600 RPM bogging spindle, got rpm=%.0f ok=%v conf=%v", bogRPM, bogOK, bogConf)
	}

	// 4. Baseline resets on job start / target RPM change / prolonged idle (>10 s).
	c := openAudioTestController(t, Config{})
	c.audio.mu.Lock()
	c.audio.backend = "file"
	c.audio.rpm = 12000
	c.audio.mu.Unlock()
	var wg sync.WaitGroup
	dsp := &dspState{am: c.audio, nudgeWG: &wg}
	t0 := time.Now().UTC()
	tone200 := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{{hz: 200.0, amp: 0.25}})
	dsp.processWindow(context.Background(), tone200, t0)
	if !dsp.hasFundBandBaseline {
		t.Fatal("expected fundamental baseline initialized")
	}
	// Reset triggered by BeginFlightRecordingWithContext / resetDSPBaseline.
	c.audio.resetDSPBaseline()
	dsp.fundBandBaselineDB = -10.0 // sentinel value
	dsp.processWindow(context.Background(), tone200, t0.Add(64*time.Millisecond))
	if math.Abs(dsp.fundBandBaselineDB-(-10.0)) < 1.0 {
		t.Fatalf("expected resetDSPBaseline to clear prior job baseline, still %.2f dB", dsp.fundBandBaselineDB)
	}
	wg.Wait()

	// 5. Two-flute tool (e.g. T32 @ 12,500 RPM): when a 125 Hz shop-vac skirt sits
	//    at minBin (132.8 Hz) while 2*f0 = 416.7 Hz tooth-pass is strong on target,
	//    estimateAcousticRPMForFlutes stays locked near 12,500 RPM instead of jumping to ~7,969 RPM.
	twoFluteVac := synthSignal(audioSampleRateHz, audioFFTSize, []struct{ hz, amp float64 }{
		{hz: 125.0, amp: 0.25}, // loud shop-vac tone whose right skirt hits minBin (132.8 Hz)
		{hz: 208.3, amp: 0.03}, // weak 1*f0 spindle fundamental
		{hz: 416.7, amp: 0.18}, // strong 2*f0 tooth-pass harmonic (2-flute @ 12,500 RPM)
		{hz: 833.3, amp: 0.14}, // 4*f0 harmonic
	})
	mags2F := computeFFT2048(twoFluteVac)
	rpm2F, _, conf2F, ok2F := estimateAcousticRPMForFlutes(mags2F[:], 12500, 2)
	if !ok2F || !conf2F || math.Abs(rpm2F-12500) > 250 {
		t.Fatalf("expected 2-flute target lock near 12,500 RPM despite 125 Hz vacuum skirt, got rpm=%.0f ok=%v conf=%v", rpm2F, ok2F, conf2F)
	}
}
