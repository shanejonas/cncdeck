package carvera

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cncdeck/simulator"
	"cncdeck/workspace"
)

func buildTestPCM16WAV(samples []int16, sampleRate int) []byte {
	dataSize := len(samples) * 2
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataSize))
	for _, s := range samples {
		_ = binary.Write(&buf, binary.LittleEndian, s)
	}
	return buf.Bytes()
}

func TestTwinBridgeAttachSimulatorAndWorkspaceSync(t *testing.T) {
	c, err := Open(context.Background(), Config{
		Database:        filepath.Join(t.TempDir(), "state.db"),
		PollInterval:    time.Hour,
		SimulatorFaults: simulator.CarveraAir220cFaults(25.0),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	sim := c.Simulator()
	if sim == nil {
		t.Fatal("expected attached simulator on embedded sim controller")
	}

	// Verify initial VirtualWorkpiece Box was synced from default workspace stock.
	snap := sim.ChaosSnapshot()
	if snap.Workpiece == nil || snap.Workpiece.Box == nil {
		t.Fatalf("expected synced VirtualWorkpiece.Box, got %+v", snap.Workpiece)
	}
	origWidth := snap.Workpiece.Box.Max[0] - snap.Workpiece.Box.Min[0]
	if math.Abs(origWidth-120.0) > 1.0 {
		t.Fatalf("initial stock box X width = %.2f, want ~120.0", origWidth)
	}

	// Configure saw-cut slope, ripple, and a bore on the workpiece; SaveWorkspace must preserve them while updating Box.
	wp := *snap.Workpiece
	wp.SawCutSlopeX = 0.004
	wp.SawCutRippleMM = 0.06
	wp.SkewDeg = 0.35
	stepZ := -45.0
	wp.ViseStepZ = &stepZ
	wp.Bores = []simulator.ProbeBore{{Center: [2]float64{-150, -106}, Radius: 6.0, TopZ: snap.Workpiece.Box.Top}}
	sim.SetVirtualWorkpiece(&wp)

	setup, err := c.Workspace()
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	setup.Stock.Size = workspace.Vec3{90, 60, 15}
	setup.WorkOrigin.Position = workspace.Vec3{
		setup.Stock.Pose.Position[0] - 45,
		setup.Stock.Pose.Position[1] - 30,
		setup.Stock.Pose.Position[2] + 15,
	}
	if _, err := c.SaveWorkspace(setup); err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}

	updated := sim.ChaosSnapshot()
	if updated.Workpiece == nil || updated.Workpiece.Box == nil {
		t.Fatalf("expected synced VirtualWorkpiece.Box after SaveWorkspace")
	}
	newWidth := updated.Workpiece.Box.Max[0] - updated.Workpiece.Box.Min[0]
	if math.Abs(newWidth-90.0) > 1.0 {
		t.Fatalf("updated stock box X width = %.2f, want ~90.0", newWidth)
	}
	if updated.Workpiece.SawCutSlopeX != 0.004 || updated.Workpiece.SawCutRippleMM != 0.06 || updated.Workpiece.SkewDeg != 0.35 {
		t.Fatalf("SaveWorkspace clobbered saw-cut/skew fields: %+v", updated.Workpiece)
	}
	if updated.Workpiece.ViseStepZ == nil || *updated.Workpiece.ViseStepZ != -45.0 {
		t.Fatalf("SaveWorkspace clobbered ViseStepZ: %+v", updated.Workpiece.ViseStepZ)
	}
	if len(updated.Workpiece.Bores) != 1 {
		t.Fatalf("SaveWorkspace clobbered Bores: %+v", updated.Workpiece.Bores)
	}

	// Verify CutPhysicsProvider converts CutSim moves into simulator.LineCutLoad.
	provider := c.buildCutPhysicsProvider()
	prog := []byte("G21 G90 G54\nM3 S12000\nG0 Z10\nG0 X20 Y20\nG1 Z-2 F120\nG1 X60 Y20 F500\nG0 Z10\nM5\n")
	loads := provider(prog)
	if len(loads) == 0 {
		t.Fatal("expected non-empty LineCutLoad map from CutPhysicsProvider")
	}
	var maxPower float64
	for _, ld := range loads {
		if ld.SpindlePowerW > maxPower {
			maxPower = ld.SpindlePowerW
		}
	}
	if maxPower <= 0 {
		t.Fatalf("expected positive cutting SpindlePowerW from CutPhysicsProvider, got loads=%+v", loads)
	}
}

func TestSimVirtualAudioAndCameraStreaming(t *testing.T) {
	c, err := Open(context.Background(), Config{
		Database:        filepath.Join(t.TempDir(), "state.db"),
		PollInterval:    time.Hour,
		AudioInput:      "sim://",
		CameraSource:    "sim://",
		SimulatorFaults: simulator.CarveraAir220cFaults(25.0),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	sim := c.Simulator()
	if sim == nil {
		t.Fatal("expected attached simulator")
	}

	// Verify sim:// appears in ListAudioDevices.
	devices := c.ListAudioDevices(context.Background())
	foundSimDev := false
	for _, d := range devices {
		if d.ID == "sim://" && d.Backend == "sim" {
			foundSimDev = true
			break
		}
	}
	if !foundSimDev {
		t.Fatalf("expected sim:// audio device in ListAudioDevices, got %+v", devices)
	}

	// Inject chatter so the synthesized audio stream has strong signal, then subscribe and start capture.
	sim.InjectChatter(2400.0, 5*time.Second)
	frames, unsub := c.SubscribeAudio()
	defer unsub()

	st, err := c.StartAudio(context.Background(), AudioConfig{
		Input:  "sim://",
		RPM:    12000,
		Flutes: 2,
	}, false)
	if err != nil {
		t.Fatalf("StartAudio(sim://): %v", err)
	}
	if !st.Running || st.Backend != "sim" || st.ActiveInput != "sim://" {
		t.Fatalf("unexpected audio status: %+v", st)
	}

	select {
	case frame := <-frames:
		if len(frame.Bins) != audioDisplayBins {
			t.Fatalf("audio frame bins = %d, want %d", len(frame.Bins), audioDisplayBins)
		}
		if frame.RMSdB <= -100 {
			t.Fatalf("expected audible RMSdB from sim:// stream with injected chatter, got %.2f dB", frame.RMSdB)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sim:// audio FFT frame")
	}

	stopped := c.StopAudio()
	if stopped.Running {
		t.Fatal("expected audio to stop cleanly")
	}

	// Verify sim:// virtual camera returns a valid 640x360 JPEG.
	jpegBytes, ct, err := c.LiveCameraSnapshot(context.Background(), "sim://")
	if err != nil {
		t.Fatalf("LiveCameraSnapshot(sim://): %v", err)
	}
	if ct != "image/jpeg" {
		t.Fatalf("content type = %q, want image/jpeg", ct)
	}
	img, err := jpeg.Decode(bytes.NewReader(jpegBytes))
	if err != nil {
		t.Fatalf("decode sim:// JPEG: %v", err)
	}
	if img.Bounds().Dx() != 640 || img.Bounds().Dy() != 360 {
		t.Fatalf("JPEG dimensions = %dx%d, want 640x360", img.Bounds().Dx(), img.Bounds().Dy())
	}

	// Detach simulator and verify sim:// audio and camera fail cleanly.
	c.AttachSimulator(nil)
	if _, _, err := c.LiveCameraSnapshot(context.Background(), "sim://"); err == nil {
		t.Fatal("expected error from sim:// camera when no simulator is attached")
	}
	if _, err := c.StartAudio(context.Background(), AudioConfig{Input: "sim://"}, false); err == nil {
		t.Fatal("expected error from sim:// audio when no simulator is attached")
	}
}

func TestLiveShadowTwinAndFingerprintCalibration(t *testing.T) {
	c, err := Open(context.Background(), Config{
		Database:     filepath.Join(t.TempDir(), "state.db"),
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	// Idle status when no job is running.
	if idle := c.ShadowStatus(); idle.Active || idle.Status != "idle" {
		t.Fatalf("initial ShadowStatus = %+v, want idle", idle)
	}

	// Prepare a job so its G-code blob is stored in SQLite.
	prog := []byte("G21 G90 G54\nM3 S12000\nG0 Z10\nG0 X20 Y20\nG1 Z-1.0 F120\nG1 X50 Y20 F400\nG0 Z10\nM5\n")
	op, err := c.Prepare(context.Background(), "shadow_test.nc", prog, "shadow-key-1")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	var jobID, jobSHA string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, rErr := c.Record(op.ID)
		if rErr == nil && rec.State == "completed" {
			jobID = rec.JobID
			if jobRec, jErr := c.Record(jobID); jErr == nil {
				jobSHA = jobRec.SHA256
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if jobID == "" || jobSHA == "" {
		t.Fatalf("prepared job did not complete cleanly (jobID=%q sha=%q)", jobID, jobSHA)
	}

	// Start flight recording -> background goroutine attaches LiveShadowTwin.
	c.BeginFlightRecordingWithContext(jobID, "shadow_test.nc", jobSHA, "aluminum_6061", nil)
	attached := false
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := c.ShadowStatus()
		if st.Active && st.JobID == jobID {
			attached = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !attached {
		t.Fatalf("LiveShadowTwin did not attach in background; status=%+v", c.ShadowStatus())
	}

	// Feed 4 normal baseline samples, then 4 high-load divergent samples on line 6.
	t0 := time.Now().UTC().Add(-60 * time.Second)
	lowPWM := 0.69
	highPWM := 0.89
	tempC := 36.5
	for i := 0; i < 4; i++ {
		p := lowPWM
		tc := tempC
		c.RecordTelemetrySample(TelemetrySample{
			At:              t0.Add(time.Duration(i) * time.Second),
			State:           "Run",
			LineNumber:      5,
			ActiveTool:      1,
			SpindleRPM:      12000,
			TargetRPM:       12000,
			SpindlePWM:      &p,
			SpindleTempC:    &tc,
			FeedMMMin:       120,
			FeedOverridePct: 100,
		})
	}
	for i := 0; i < 4; i++ {
		p := highPWM
		tc := tempC + float64(i)
		c.RecordTelemetrySample(TelemetrySample{
			At:              t0.Add(time.Duration(10+i) * time.Second),
			State:           "Run",
			LineNumber:      6,
			ActiveTool:      1,
			SpindleRPM:      12000,
			TargetRPM:       12000,
			SpindlePWM:      &p,
			SpindleTempC:    &tc,
			FeedMMMin:       400,
			FeedOverridePct: 100,
		})
	}

	divStatus := c.ShadowStatus()
	if divStatus.Status != "divergent" {
		t.Fatalf("expected divergent shadow status under extreme PWM load, got %+v", divStatus)
	}
	if divStatus.LastCompletedLine < 6 {
		t.Fatalf("LastCompletedLine = %d, want >= 6", divStatus.LastCompletedLine)
	}
	if divStatus.AnomalyCount == 0 {
		t.Fatalf("expected AnomalyCount > 0, got %+v", divStatus)
	}

	// Verify exactly one shadow_divergence watchdog alert was recorded (throttled within 15 s).
	alerts := c.RecentWatchdogAlerts()
	shadowAlerts := 0
	for _, a := range alerts {
		if a.Code == "shadow_divergence" {
			shadowAlerts++
		}
	}
	if shadowAlerts != 1 {
		t.Fatalf("shadow_divergence alert count = %d, want 1 (alerts=%+v)", shadowAlerts, alerts)
	}

	// Finish flight recording -> shadow twin deactivates cleanly while preserving LastCompletedLine.
	if _, err := c.FinishFlightRecording(jobID); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}
	afterFinish := c.ShadowStatus()
	if afterFinish.Active || afterFinish.Status != "idle" {
		t.Fatalf("expected inactive idle shadow after FinishFlightRecording, got %+v", afterFinish)
	}
	if afterFinish.LastCompletedLine < 6 {
		t.Fatalf("expected preserved LastCompletedLine >= 6 after FinishFlightRecording, got %+v", afterFinish)
	}

	// Calibrate MachineFingerprint from the persisted flight recording and verify SQLite persistence.
	fp, err := c.CalibrateMachineFingerprint()
	if err != nil {
		t.Fatalf("CalibrateMachineFingerprint: %v", err)
	}
	if fp.RecordingCount < 1 || fp.SampleCount < 8 {
		t.Fatalf("expected RecordingCount >= 1 and SampleCount >= 8, got %+v", fp)
	}
	loaded := c.MachineFingerprint()
	if loaded.RecordingCount != fp.RecordingCount || loaded.SampleCount != fp.SampleCount {
		t.Fatalf("persisted MachineFingerprint mismatch: got %+v, want %+v", loaded, fp)
	}
}

func TestEnsureSpindleFilteredAudioCachingAndInvalidation(t *testing.T) {
	tmp := t.TempDir()
	mediaDir := filepath.Join(tmp, "media")
	c, err := Open(context.Background(), Config{
		Database:       filepath.Join(tmp, "state.db"),
		MediaDirectory: mediaDir,
		PollInterval:   time.Hour,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	// Build a 2-second 16 kHz mono WAV:
	//   [0.0..0.8s]: vacuum roar only (broadband noise + 310/620 Hz motor whine)
	//   [0.8..2.0s]: vacuum roar + 12,000 RPM spindle fundamental (200 Hz) & tooth passing (400 Hz)
	const sr = 16000
	n := sr * 2
	pcm := make([]int16, n)
	var rng uint64 = 0x123456789abcdef
	nextNoise := func() float64 {
		rng ^= rng << 13
		rng ^= rng >> 7
		rng ^= rng << 17
		return float64(int64(rng>>11))/float64(1<<52) - 1.0
	}
	for i := 0; i < n; i++ {
		sec := float64(i) / float64(sr)
		vac := 0.12*nextNoise() + 0.10*math.Sin(2*math.Pi*310*sec) + 0.05*math.Sin(2*math.Pi*620*sec)
		sig := vac
		if sec >= 0.8 {
			sig += 0.25*math.Sin(2*math.Pi*200*sec) + 0.18*math.Sin(2*math.Pi*400*sec)
		}
		if sig > 1 {
			sig = 1
		} else if sig < -1 {
			sig = -1
		}
		pcm[i] = int16(math.Round(sig * 32767.0))
	}

	jobID := "job-spindle-cache"
	jobDir := filepath.Join(mediaDir, jobID)
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	rawWAVPath := filepath.Join(jobDir, "seg_000.wav")
	if err := os.WriteFile(rawWAVPath, buildTestPCM16WAV(pcm, sr), 0600); err != nil {
		t.Fatalf("write raw wav: %v", err)
	}

	// Persist matching FlightRecording with non-cutting pre-roll + cutting telemetry and segment metadata.
	t0 := time.Now().UTC().Add(-10 * time.Second)
	rec := FlightRecording{
		JobID:     jobID,
		JobName:   "spindle_filter_test.nc",
		StartedAt: t0,
		EndedAt:   t0.Add(2 * time.Second),
		Samples: []TelemetrySample{
			{At: t0, State: "Run", SpindleRPM: 0, FeedMMMin: 0},
			{At: t0.Add(700 * time.Millisecond), State: "Run", SpindleRPM: 0, FeedMMMin: 0},
			{At: t0.Add(900 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 400, ActiveTool: 1},
			{At: t0.Add(1900 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 400, ActiveTool: 1},
		},
		Media: &FlightMedia{
			Segments: []MediaSegment{
				{
					Index:     0,
					StartedAt: t0,
					EndedAt:   t0.Add(2 * time.Second),
					AudioFile: "seg_000.wav",
				},
			},
		},
	}
	payload, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	r := Record{ID: telemetryRecordIDPrefix + jobID, Kind: telemetryRecordKind, State: "completed", JobID: jobID, Name: rec.JobName, Result: payload}
	c.mu.Lock()
	err = c.store.save(&r)
	c.mu.Unlock()
	if err != nil {
		t.Fatalf("save recording: %v", err)
	}

	outPath, stats, err := c.EnsureSpindleFilteredAudio(jobID, 0)
	if err != nil {
		t.Fatalf("EnsureSpindleFilteredAudio: %v", err)
	}
	if filepath.Base(outPath) != "spindle_0.wav" {
		t.Fatalf("cache path = %q, want spindle_0.wav", outPath)
	}
	if stats.SampleRateHz != sr || stats.NoiseFloorReductionDB <= 1.0 {
		t.Fatalf("unexpected filter stats: %+v", stats)
	}
	if stats.Method != "telemetry_vacuum_ref" {
		t.Fatalf("expected telemetry_vacuum_ref method, got %q", stats.Method)
	}

	firstInfo, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("stat cached wav: %v", err)
	}
	if _, err := os.Stat(filepath.Join(jobDir, "spindle_0.stats.json")); err != nil {
		t.Fatalf("expected sidecar stats JSON: %v", err)
	}

	// Second call hits cache without rewriting file.
	outPath2, stats2, err := c.EnsureSpindleFilteredAudio(jobID, 0)
	if err != nil {
		t.Fatalf("EnsureSpindleFilteredAudio (cached): %v", err)
	}
	secondInfo, _ := os.Stat(outPath2)
	if !secondInfo.ModTime().Equal(firstInfo.ModTime()) || stats2.Method != stats.Method {
		t.Fatalf("expected cache hit with identical ModTime and stats")
	}

	// Touch raw WAV newer -> invalidates cache and regenerates.
	future := firstInfo.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(rawWAVPath, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if _, _, err := c.EnsureSpindleFilteredAudio(jobID, 0); err != nil {
		t.Fatalf("EnsureSpindleFilteredAudio (invalidated): %v", err)
	}
	thirdInfo, _ := os.Stat(outPath)
	if !thirdInfo.ModTime().After(firstInfo.ModTime()) {
		t.Fatalf("expected cache regeneration after raw WAV ModTime increased")
	}
}

func TestShadowDivergenceCooldownAcrossFlappingAndAcousticConfidenceGate(t *testing.T) {
	c, err := Open(context.Background(), Config{
		Database:     filepath.Join(t.TempDir(), "state.db"),
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	prog := []byte("G21 G90 G54\nM3 S12000\nG0 Z10\nG0 X20 Y20\nG1 Z-1.0 F120\nG1 X50 Y20 F400\nG0 Z10\nM5\n")
	op, err := c.Prepare(context.Background(), "flap_test.nc", prog, "flap-key-1")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	var jobID, jobSHA string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, rErr := c.Record(op.ID)
		if rErr == nil && rec.State == "completed" {
			jobID = rec.JobID
			if jobRec, jErr := c.Record(jobID); jErr == nil {
				jobSHA = jobRec.SHA256
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.BeginFlightRecordingWithContext(jobID, "flap_test.nc", jobSHA, "aluminum_6061", nil)
	defer func() { _, _ = c.FinishFlightRecording(jobID) }()

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := c.ShadowStatus(); st.Active && st.JobID == jobID {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Verify latestAcousticRPM rejects low-confidence RPM and non-cutting rapid/retract samples.
	c.audio.mu.Lock()
	c.audio.running = true
	c.audio.acousticRPM = 8200
	c.audio.acousticRPMConfident = false
	c.audio.mu.Unlock()
	if got := c.latestAcousticRPM(TelemetrySample{State: "Run", SpindleRPM: 12000, FeedMMMin: 400}); got != 0 {
		t.Fatalf("expected low-confidence acoustic RPM gated to 0, got %.0f", got)
	}
	c.audio.mu.Lock()
	c.audio.acousticRPMConfident = true
	c.audio.mu.Unlock()
	if got := c.latestAcousticRPM(TelemetrySample{State: "Run", SpindleRPM: 12000, FeedMMMin: 0}); got != 0 {
		t.Fatalf("expected rapid/retract (FeedMMMin=0) acoustic RPM gated to 0, got %.0f", got)
	}
	if got := c.latestAcousticRPM(TelemetrySample{State: "Run", SpindleRPM: 12000, FeedMMMin: 400}); got != 8200 {
		t.Fatalf("expected high-confidence cutting acoustic RPM=8200, got %.0f", got)
	}
	c.audio.mu.Lock()
	c.audio.running = false
	c.audio.mu.Unlock()

	// Warm up baseline, then flap divergent -> in_sync -> divergent within 5 s (< 15 s cooldown).
	t0 := time.Now().UTC().Add(-60 * time.Second)
	lowPWM := 0.69
	highPWM := 0.895
	for i := 0; i < 4; i++ {
		p := lowPWM
		c.RecordTelemetrySample(TelemetrySample{
			At: t0.Add(time.Duration(i) * time.Second), State: "Run", LineNumber: 5,
			SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &p, FeedMMMin: 120, FeedOverridePct: 100,
		})
	}
	// First divergent burst at t=5..7s -> fires alert #1.
	for i := 0; i < 3; i++ {
		p := highPWM
		c.RecordTelemetrySample(TelemetrySample{
			At: t0.Add(time.Duration(5+i) * time.Second), State: "Run", LineNumber: 6,
			SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &p, FeedMMMin: 400, FeedOverridePct: 100,
		})
	}
	// Dip back to calm at t=8..9s (flaps status off "divergent"), then divergent again at t=10..12s (< 15 s cooldown!).
	for i := 0; i < 2; i++ {
		p := lowPWM
		c.RecordTelemetrySample(TelemetrySample{
			At: t0.Add(time.Duration(8+i) * time.Second), State: "Run", LineNumber: 6,
			SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &p, FeedMMMin: 400, FeedOverridePct: 100,
		})
	}
	for i := 0; i < 3; i++ {
		p := highPWM
		c.RecordTelemetrySample(TelemetrySample{
			At: t0.Add(time.Duration(10+i) * time.Second), State: "Run", LineNumber: 6,
			SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &p, FeedMMMin: 400, FeedOverridePct: 100,
		})
	}

	shadowAlerts := 0
	for _, a := range c.RecentWatchdogAlerts() {
		if a.Code == "shadow_divergence" {
			shadowAlerts++
		}
	}
	if shadowAlerts != 1 {
		t.Fatalf("expected 15s cooldown to suppress flapped shadow_divergence alert, got %d", shadowAlerts)
	}
}
