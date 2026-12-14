package carvera

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeTestJPEGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 160, 120))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 120; y++ {
		for x := 0; x < 160; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func writeTestSineWAV(t *testing.T, path string, seconds float64, freqHz float64) {
	t.Helper()
	nSamples := int(math.Round(seconds * audioSampleRateHz))
	pcm := make([]byte, nSamples*2)
	for i := 0; i < nSamples; i++ {
		v := 0.35 * math.Sin(2.0*math.Pi*freqHz*float64(i)/audioSampleRateHz)
		s := int16(math.Round(v * 32767.0))
		binary.LittleEndian.PutUint16(pcm[i*2:i*2+2], uint16(s))
	}
	hdr := buildWAVHeader(uint32(len(pcm)), audioSampleRateHz, 1, 16)
	var buf bytes.Buffer
	buf.Write(hdr)
	buf.Write(pcm)
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatalf("write test wav: %v", err)
	}
}

func TestSpindleGatedOpSplitVideoAndWAVRecordingAndDebugBundle(t *testing.T) {
	jpegBytes := makeTestJPEGBytes(t, 42, 120, 200)
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	}))
	defer camSrv.Close()

	tmpDir := t.TempDir()
	micWAV := filepath.Join(tmpDir, "mic_input.wav")
	writeTestSineWAV(t, micWAV, 1.0, 600.0)
	dbPath := filepath.Join(tmpDir, "state.db")
	mediaDir := filepath.Join(tmpDir, "media")

	c, err := Open(context.Background(), Config{
		Target:           "127.0.0.1:1",
		Protocol:         "framed",
		ExpectedModel:    "CA1,Carvera Air",
		ExpectedFirmware: "2.2.0c",
		Capability:       Machining,
		Database:         dbPath,
		MediaDirectory:   mediaDir,
		CameraSource:     camSrv.URL,
		AudioInput:       "file:" + micWAV,
		Timeout:          2 * time.Second,
		PollInterval:     time.Hour,
		AllowOffline:     true,
	})
	if err != nil {
		t.Fatalf("Open controller: %v", err)
	}
	defer c.Close()

	// Verify policy persistence defaults & round-trip.
	pol, err := c.MediaRecordingPolicy()
	if err != nil {
		t.Fatalf("MediaRecordingPolicy: %v", err)
	}
	if !pol.Enabled || !pol.SpindleActiveOnly || !pol.SplitByOperation {
		t.Fatalf("unexpected default policy: %+v", pol)
	}

	gcode := strings.Join([]string{
		"G90 G21",
		"(Op1_Face_Top)",
		"M6 T11",
		"M3 S12000",
		"G0 X-20 Y0 Z5",
		"G1 Z-1.0 F120",
		"G1 X20 Y0 F500",
		"G0 Z10",
		"M5",
		"(Op2_Pocket_Wall)",
		"M6 T1",
		"M3 S12000",
		"G0 X-10 Y5 Z5",
		"G1 Z-1.0 F100",
		"G1 X10 Y5 F400",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n")

	op, err := c.Prepare(context.Background(), "op_split_test.nc", []byte(gcode), "media-test-1")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	job, err := c.Record(op.JobID)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}

	c.BeginFlightRecordingWithContext(job.ID, job.Name, job.SHA256, "aluminum_6061", nil)

	// 1. Spindle off -> must remain paused (zero dead air recorded).
	c.RecordTelemetrySample(TelemetrySample{
		At:         time.Now().UTC(),
		State:      "Idle",
		LineNumber: 1,
		SpindleRPM: 0,
		TargetRPM:  0,
	})
	st := c.MediaRecorderStatus()
	if st.Recording || !st.Paused {
		t.Fatalf("expected recorder paused while spindle off, got %+v", st)
	}

	// 2. Op1_Face_Top active cutting -> starts segment 0.
	c.RecordTelemetrySample(TelemetrySample{
		At:         time.Now().UTC(),
		State:      "Run",
		LineNumber: 7,
		ActiveTool: 11,
		SpindleRPM: 12000,
		TargetRPM:  12000,
		FeedMMMin:  500,
	})
	time.Sleep(450 * time.Millisecond)

	// LiveCameraSnapshot should succeed cleanly while video is recording.
	snap, ct, err := c.LiveCameraSnapshot(context.Background(), camSrv.URL)
	if err != nil || ct != "image/jpeg" || len(snap) < 100 {
		t.Fatalf("LiveCameraSnapshot during recording failed: err=%v ct=%q len=%d", err, ct, len(snap))
	}

	// 3. Tool change pause -> stops segment 0 cleanly (no overnight dead air).
	c.MediaPause(job.ID, "tool_change_wait")
	st = c.MediaRecorderStatus()
	if st.Recording {
		t.Fatalf("expected recorder paused during tool_change_wait, got %+v", st)
	}
	time.Sleep(150 * time.Millisecond)

	// 4. Op2_Pocket_Wall active cutting -> starts segment 1.
	c.RecordTelemetrySample(TelemetrySample{
		At:         time.Now().UTC(),
		State:      "Run",
		LineNumber: 15,
		ActiveTool: 1,
		SpindleRPM: 12000,
		TargetRPM:  12000,
		FeedMMMin:  400,
	})
	time.Sleep(450 * time.Millisecond)

	finishStart := time.Now()
	_, err = c.FinishFlightRecording(job.ID)
	if err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}
	if elapsed := time.Since(finishStart); elapsed > 500*time.Millisecond {
		t.Fatalf("FinishFlightRecording blocked for %v; expected non-blocking background finalize", elapsed)
	}
	c.WaitMediaFinalize()
	rec, err := c.GetFlightRecording(job.ID)
	if err != nil {
		t.Fatalf("GetFlightRecording after media finalize: %v", err)
	}
	if rec.Media == nil {
		t.Fatalf("expected FlightRecording.Media populated after background finalize")
	}
	if !rec.Media.SplitByOperation {
		t.Fatalf("expected SplitByOperation=true for 2-op job, got %+v", rec.Media)
	}
	if len(rec.Media.Segments) != 2 {
		t.Fatalf("expected 2 operation segments, got %d (%+v)", len(rec.Media.Segments), rec.Media.Segments)
	}
	if rec.Media.Segments[0].OperationName != "Op1_Face_Top" || rec.Media.Segments[1].OperationName != "Op2_Pocket_Wall" {
		t.Fatalf("unexpected segment op names: %q, %q", rec.Media.Segments[0].OperationName, rec.Media.Segments[1].OperationName)
	}
	if rec.Media.AudioBytes <= mediaWAVHeaderSize {
		t.Fatalf("expected recorded WAV bytes > 44, got %d (warnings=%v)", rec.Media.AudioBytes, rec.Media.Warnings)
	}

	// Verify both per-op WAV files exist and have valid RIFF/WAVE headers.
	for i := 0; i < 2; i++ {
		ap, act, err := c.FlightMediaSegmentPath(job.ID, i, "audio")
		if err != nil || act != "audio/wav" {
			t.Fatalf("seg %d audio missing: err=%v ct=%q", i, err, act)
		}
		raw, err := os.ReadFile(ap)
		if err != nil || len(raw) <= mediaWAVHeaderSize || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
			t.Fatalf("seg %d invalid WAV header/size: len=%d err=%v", i, len(raw), err)
		}
	}

	// Verify per-op MP4s (with muxed AAC mic audio) when ffmpeg is installed on this machine.
	ffmpegPath, ffmpegErr := findFFmpegBinary()
	if ffmpegErr == nil {
		if rec.Media.VideoBytes <= 0 {
			t.Fatalf("expected non-zero MP4 video bytes when ffmpeg is available, warnings=%v", rec.Media.Warnings)
		}
		if !rec.Media.VideoHasAudio {
			t.Fatalf("expected VideoHasAudio=true after muxing mic WAV into MP4, warnings=%v", rec.Media.Warnings)
		}
		for i := 0; i < 2; i++ {
			vp, vct, err := c.FlightMediaSegmentPath(job.ID, i, "video")
			if err != nil || vct != "video/mp4" {
				t.Fatalf("seg %d video missing: err=%v ct=%q", i, err, vct)
			}
			raw, err := os.ReadFile(vp)
			if err != nil || len(raw) < 256 || !bytes.Contains(raw[:64], []byte("ftyp")) {
				t.Fatalf("seg %d invalid MP4 file: len=%d err=%v", i, len(raw), err)
			}
			probeOut, _ := exec.Command(ffmpegPath, "-hide_banner", "-i", vp).CombinedOutput()
			probeText := string(probeOut)
			if !strings.Contains(probeText, "Video: h264") || !strings.Contains(probeText, "Audio: aac") {
				t.Fatalf("seg %d expected both H.264 video and AAC audio streams in muxed MP4, got:\n%s", i, probeText)
			}
		}
	}

	// Path traversal must be rejected.
	if _, _, err := c.FlightMediaPath("../etc/passwd", "video"); err == nil {
		t.Fatalf("expected path traversal rejection")
	}

	// Export complete debug bundle zip and inspect contents.
	var zipBuf bytes.Buffer
	manifest, err := c.WriteJobDebugBundle(context.Background(), job.ID, &zipBuf)
	if err != nil {
		t.Fatalf("WriteJobDebugBundle: %v", err)
	}
	if !manifest.HasAudio {
		t.Fatalf("expected manifest.HasAudio=true")
	}
	if ffmpegErr == nil && !manifest.HasVideo {
		t.Fatalf("expected manifest.HasVideo=true when ffmpeg is installed")
	}

	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	if err != nil {
		t.Fatalf("open bundle zip: %v", err)
	}
	entries := map[string]bool{}
	for _, f := range zr.File {
		entries[f.Name] = true
	}
	for _, want := range []string{
		"manifest.json",
		"program.nc",
		"flight_recording.json",
		"postrun_analysis.json",
		"workspace.json",
		"ops/01_Op1_Face_Top.wav",
		"ops/02_Op2_Pocket_Wall.wav",
	} {
		if !entries[want] {
			t.Fatalf("bundle zip missing %q (got entries: %v)", want, entries)
		}
	}
	if ffmpegErr == nil {
		for _, want := range []string{"ops/01_Op1_Face_Top.mp4", "ops/02_Op2_Pocket_Wall.mp4"} {
			if !entries[want] {
				t.Fatalf("bundle zip missing video %q (got entries: %v)", want, entries)
			}
		}
	}
}

func TestPruneOldMediaDirsEnforcesRetentionCap(t *testing.T) {
	base := t.TempDir()
	oldDir := filepath.Join(base, "job-old")
	keepDir := filepath.Join(base, "job-new")
	_ = os.MkdirAll(oldDir, 0700)
	_ = os.MkdirAll(keepDir, 0700)
	// Write 2 MiB in oldDir and 2 MiB in keepDir; cap at 2 MiB -> oldDir pruned, keepDir kept.
	chunk := make([]byte, 2*1024*1024)
	oldFile := filepath.Join(oldDir, "video.mp4")
	newFile := filepath.Join(keepDir, "video.mp4")
	_ = os.WriteFile(oldFile, chunk, 0600)
	_ = os.WriteFile(newFile, chunk, 0600)
	past := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(oldFile, past, past)
	_ = os.Chtimes(oldDir, past, past)

	pruneOldMediaDirs(base, 2, "job-new")

	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("expected old media dir to be pruned, stat err=%v", err)
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("expected active media dir to be preserved, stat err=%v", err)
	}
}

func TestMediaRecorderNonBlockingNoSpuriousLine0SplitAndToolWaitDrift(t *testing.T) {
	tmpDir := t.TempDir()
	micWAV := filepath.Join(tmpDir, "mic_input.wav")
	writeTestSineWAV(t, micWAV, 1.0, 500.0)
	dbPath := filepath.Join(tmpDir, "state.db")
	mediaDir := filepath.Join(tmpDir, "media")

	c, err := Open(context.Background(), Config{
		Target:           "127.0.0.1:1",
		Protocol:         "framed",
		ExpectedModel:    "CA1,Carvera Air",
		ExpectedFirmware: "2.2.0c",
		Capability:       Machining,
		Database:         dbPath,
		MediaDirectory:   mediaDir,
		AudioInput:       "file:" + micWAV,
		Timeout:          2 * time.Second,
		PollInterval:     time.Hour,
		AllowOffline:     true,
	})
	if err != nil {
		t.Fatalf("Open controller: %v", err)
	}
	defer c.Close()

	gcode := strings.Join([]string{
		"G90 G21",
		"(OPERATION: Op1_Bore_Precision - BORE - G54)",
		"M6 T11",
		"M3 S12000",
		"G1 X10 Y0 Z-1 F400",
		"G1 X20 Y0 Z-1 F400",
		"M5",
		"M30",
	}, "\n")
	op, err := c.Prepare(context.Background(), "bore_drift_test.nc", []byte(gcode), "media-drift-1")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	job, err := c.Record(op.JobID)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}

	c.BeginFlightRecordingWithContext(job.ID, job.Name, job.SHA256, "aluminum_6061", nil)

	// 1. Burst 150 telemetry samples at lineNum=0 (job-start spin-up): must never block
	//    and must hold ops[0] ("Op1_Bore_Precision") instead of creating a spurious Tool_T11 clip.
	t0 := time.Now().UTC()
	burstStart := time.Now()
	for i := 0; i < 150; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At:         t0.Add(time.Duration(i) * time.Millisecond),
			State:      "Run",
			LineNumber: 0,
			ActiveTool: 11,
			SpindleRPM: 12000,
			TargetRPM:  12000,
			FeedMMMin:  400,
		})
	}
	if elapsed := time.Since(burstStart); elapsed > 500*time.Millisecond {
		t.Fatalf("150 RecordTelemetrySample calls took %v; onTelemetry must never block", elapsed)
	}

	// Transition from line 0 -> line 5 inside ops[0]: must NOT split into a second segment.
	c.RecordTelemetrySample(TelemetrySample{
		At:         t0.Add(250 * time.Millisecond),
		State:      "Run",
		LineNumber: 5,
		ActiveTool: 11,
		SpindleRPM: 12000,
		TargetRPM:  12000,
		FeedMMMin:  400,
	})
	time.Sleep(250 * time.Millisecond)

	// 2. Simulate a 90-second State=="Tool" wait in the middle of the same op:
	//    segment 0 must close cleanly at pause time, and resume must start fresh segment 1
	//    so neither segment accumulates 90 s of wall-clock drift.
	pauseAt := t0.Add(500 * time.Millisecond)
	c.RecordTelemetrySample(TelemetrySample{
		At:         pauseAt,
		State:      "Tool",
		LineNumber: 5,
		ActiveTool: 11,
		SpindleRPM: 0,
		TargetRPM:  12000,
	})
	time.Sleep(100 * time.Millisecond)

	resumeAt := pauseAt.Add(90 * time.Second)
	c.RecordTelemetrySample(TelemetrySample{
		At:         resumeAt,
		State:      "Run",
		LineNumber: 6,
		ActiveTool: 11,
		SpindleRPM: 12000,
		TargetRPM:  12000,
		FeedMMMin:  400,
	})
	time.Sleep(250 * time.Millisecond)

	// Finish with a Run sample at resumeAt + 0.5s so segment 1 has a deterministic end.
	c.RecordTelemetrySample(TelemetrySample{
		At:         resumeAt.Add(500 * time.Millisecond),
		State:      "Idle",
		LineNumber: 6,
		ActiveTool: 11,
		SpindleRPM: 0,
		TargetRPM:  0,
	})

	if _, err := c.FinishFlightRecording(job.ID); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}
	c.WaitMediaFinalize()

	rec, err := c.GetFlightRecording(job.ID)
	if err != nil {
		t.Fatalf("GetFlightRecording: %v", err)
	}
	if rec.Media == nil {
		t.Fatalf("expected Media metadata populated")
	}
	if len(rec.Media.Segments) != 2 {
		t.Fatalf("expected exactly 2 segments (before & after Tool wait, no spurious Tool_T11 split), got %d: %+v", len(rec.Media.Segments), rec.Media.Segments)
	}
	for i, seg := range rec.Media.Segments {
		if seg.OperationName != "Op1_Bore_Precision" {
			t.Fatalf("seg %d got spurious op name %q, want Op1_Bore_Precision", i, seg.OperationName)
		}
		wallDur := seg.EndedAt.Sub(seg.StartedAt).Seconds()
		if wallDur > 5.0 {
			t.Fatalf("seg %d wall-clock span %.2fs includes Tool wait drift (StartedAt=%v EndedAt=%v)", i, wallDur, seg.StartedAt, seg.EndedAt)
		}
		if math.Abs(wallDur-seg.DurationSec) > 0.1 {
			t.Fatalf("seg %d wall-clock span %.2fs disagrees with DurationSec %.2fs", i, wallDur, seg.DurationSec)
		}
	}
}

func TestLiveCameraSnapshotUSBRotationNoFallthroughEOIAndIdleCache(t *testing.T) {
	tmp := t.TempDir()
	mediaDir := filepath.Join(tmp, "media")
	hits := 0
	jpegBytes := makeTestJPEGBytes(t, 12, 180, 90)
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	}))
	defer camSrv.Close()

	c, err := Open(context.Background(), Config{
		Database:       filepath.Join(tmp, "state.db"),
		MediaDirectory: mediaDir,
		CameraSource:   camSrv.URL,
		PollInterval:   time.Hour,
		AllowOffline:   true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	// 1a. HTTP camera sources proxy fresh without USB idle caching.
	if _, _, err := c.LiveCameraSnapshot(context.Background(), camSrv.URL); err != nil {
		t.Fatalf("first idle LiveCameraSnapshot: %v", err)
	}
	if _, _, err := c.LiveCameraSnapshot(context.Background(), camSrv.URL); err != nil {
		t.Fatalf("second idle LiveCameraSnapshot: %v", err)
	}
	if hits != 2 {
		t.Fatalf("expected HTTP proxy source to fetch fresh each call, got %d hits", hits)
	}
	// 1b. Idle 1.5 s snapshot cache applies to USB camera sources so concurrent tabs share one open.
	c.media.storeCachedSnapshot("avfoundation:0", jpegBytes, "image/jpeg")
	if got, ct, err := c.LiveCameraSnapshot(context.Background(), "avfoundation:0"); err != nil || ct != "image/jpeg" || !bytes.Equal(got, jpegBytes) {
		t.Fatalf("expected cached USB snapshot hit, got ct=%q len=%d err=%v", ct, len(got), err)
	}

	// 2. Active USB recording during segment rotation (videoProc == nil):
	//    serves latest.jpg up to 15 s stale and never falls through to CaptureCameraSnapshot.
	jobDir := filepath.Join(mediaDir, "job-usb-rot")
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		t.Fatal(err)
	}
	latestPath := filepath.Join(jobDir, "latest.jpg")
	if err := os.WriteFile(latestPath, jpegBytes, 0600); err != nil {
		t.Fatal(err)
	}
	staleAt := time.Now().Add(-10 * time.Second)
	_ = os.Chtimes(latestPath, staleAt, staleAt)

	c.media.mu.Lock()
	c.media.active = &activeMediaSession{
		jobID:          "job-usb-rot",
		jobDir:         jobDir,
		latestSnapPath: latestPath,
		cameraSource:   "avfoundation:99",
		videoProc:      nil, // simulates brief segment rotation gap
	}
	c.media.mu.Unlock()

	got, ct, err := c.LiveCameraSnapshot(context.Background(), "avfoundation:99")
	if err != nil || ct != "image/jpeg" || !bytes.Equal(got, jpegBytes) {
		t.Fatalf("expected 10s-stale latest.jpg served during USB rotation, got err=%v ct=%q len=%d", err, ct, len(got))
	}

	// 3. Torn mid-write latest.jpg (missing EOI 0xFF 0xD9) falls back to lastValidSnap
	//    instead of returning corrupted bytes or opening the USB camera.
	torn := append([]byte(nil), jpegBytes[:len(jpegBytes)/2]...)
	if err := os.WriteFile(latestPath, torn, 0600); err != nil {
		t.Fatal(err)
	}
	got2, ct2, err := c.LiveCameraSnapshot(context.Background(), "avfoundation:99")
	if err != nil || ct2 != "image/jpeg" || !bytes.Equal(got2, jpegBytes) {
		t.Fatalf("expected torn latest.jpg to fall back to lastValidSnap, got err=%v ct=%q len=%d", err, ct2, len(got2))
	}

	// 4. Even with no latest.jpg and no fallback, an active USB session never
	//    falls through to raw CaptureCameraSnapshot.
	_ = os.Remove(latestPath)
	c.media.mu.Lock()
	c.media.active.lastValidSnap = nil
	c.media.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, _, err := c.LiveCameraSnapshot(ctx, "avfoundation:99"); err == nil || !strings.Contains(err.Error(), "active USB recording") {
		t.Fatalf("expected active USB recording busy error (no raw fallthrough), got %v", err)
	}

	c.media.mu.Lock()
	c.media.active = nil
	c.media.mu.Unlock()
}

func TestTwoTierMediaPruningAndEncodePolicyAndRemuxTimeout(t *testing.T) {
	// 1. Default policy and encode flags use CRF 26 + 2500k maxrate + GOP 60.
	def := DefaultMediaRecordingPolicy()
	if def.VideoCRF != 26 || def.VideoMaxBitrateKbps != 2500 {
		t.Fatalf("unexpected default video encode settings: %+v", def)
	}
	args := strings.Join(mediaVideoEncodeArgs(def.VideoCRF, def.VideoMaxBitrateKbps), " ")
	for _, want := range []string{"-preset fast", "-crf 26", "-maxrate 2500k", "-bufsize 5000k", "-g 60"} {
		if !strings.Contains(args, want) {
			t.Fatalf("encode args missing %q: %s", want, args)
		}
	}
	if to := mediaRemuxTimeout(); to != 60*time.Second {
		t.Fatalf("expected minimum remux timeout 60s, got %v", to)
	}

	// 2. Two-tier pruning: Tier 1 removes bulky raw MP4s while preserving WAVs & timelapses;
	//    Tier 2 removes whole job dirs only if still over cap.
	base := t.TempDir()
	oldDir := filepath.Join(base, "job-old")
	oldOps := filepath.Join(oldDir, "ops")
	keepDir := filepath.Join(base, "job-keep")
	_ = os.MkdirAll(oldOps, 0700)
	_ = os.MkdirAll(keepDir, 0700)

	rawMP4 := filepath.Join(oldOps, "01_Rough.mp4")
	spindleMP4 := filepath.Join(oldDir, "spindle_0.mp4")
	oldWAV := filepath.Join(oldOps, "01_Rough.wav")
	oldTL := filepath.Join(oldDir, "timelapse_stepdowns.mp4")
	keepMP4 := filepath.Join(keepDir, "video.mp4")

	// Old job: 2 MiB raw MP4 + 1 MiB spindle MP4 + 256 KiB WAV + 256 KiB timelapse = 3.5 MiB.
	// Keep job: 1 MiB MP4. Total = 4.5 MiB. Cap = 2 MiB -> Tier 1 deletes 3 MiB raw MP4s -> 1.5 MiB <= 2 MiB!
	_ = os.WriteFile(rawMP4, make([]byte, 2*1024*1024), 0600)
	_ = os.WriteFile(spindleMP4, make([]byte, 1*1024*1024), 0600)
	_ = os.WriteFile(oldWAV, make([]byte, 256*1024), 0600)
	_ = os.WriteFile(oldTL, make([]byte, 256*1024), 0600)
	_ = os.WriteFile(keepMP4, make([]byte, 1*1024*1024), 0600)
	past := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{rawMP4, spindleMP4, oldWAV, oldTL, oldOps, oldDir} {
		_ = os.Chtimes(p, past, past)
	}

	pruneOldMediaDirs(base, 2, "job-keep")

	if _, err := os.Stat(rawMP4); !os.IsNotExist(err) {
		t.Fatalf("expected Tier 1 to delete raw op MP4, stat err=%v", err)
	}
	if _, err := os.Stat(spindleMP4); !os.IsNotExist(err) {
		t.Fatalf("expected Tier 1 to delete cached spindle MP4, stat err=%v", err)
	}
	if _, err := os.Stat(oldWAV); err != nil {
		t.Fatalf("expected Tier 1 to preserve lossless WAV, stat err=%v", err)
	}
	if _, err := os.Stat(oldTL); err != nil {
		t.Fatalf("expected Tier 1 to preserve timelapse_stepdowns.mp4, stat err=%v", err)
	}

	// Now tighten cap to 1 MiB (keepMP4 is already 1 MiB) -> Tier 2 removes remaining oldDir.
	pruneOldMediaDirs(base, 1, "job-keep")
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("expected Tier 2 to remove oldDir when still over cap, stat err=%v", err)
	}
	if _, err := os.Stat(keepMP4); err != nil {
		t.Fatalf("expected keepJobID preserved, stat err=%v", err)
	}
}

func TestFinalizeSessionSurfacesDroppedVideoErrorWarning(t *testing.T) {
	tmp := t.TempDir()
	mediaDir := filepath.Join(tmp, "media")
	c, err := Open(context.Background(), Config{
		Database:       filepath.Join(tmp, "state.db"),
		MediaDirectory: mediaDir,
		PollInterval:   time.Hour,
		AllowOffline:   true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	jobDir := filepath.Join(mediaDir, "job-drop-warn")
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		t.Fatal(err)
	}
	wavPath := filepath.Join(jobDir, "seg_000.wav")
	writeTestSineWAV(t, wavPath, 0.3, 400.0)
	emptyMP4 := filepath.Join(jobDir, "seg_000.mp4")
	_ = os.WriteFile(emptyMP4, []byte{}, 0600)

	failedProc := &videoSegmentProc{errMsg: "AVFoundation device busy"}
	t0 := time.Now().UTC()
	var finalized *FlightMedia
	sess := &activeMediaSession{
		jobID:          "job-drop-warn",
		jobDir:         jobDir,
		latestSnapPath: filepath.Join(jobDir, "latest.jpg"),
		policy:         DefaultMediaRecordingPolicy(),
		onDone:         func(m *FlightMedia) { finalized = m },
		runs: []recordedSegmentRun{
			{
				seg:         MediaSegment{Index: 0, OperationName: "Rough_Layer_12_15", StartedAt: t0, EndedAt: t0.Add(time.Second), DurationSec: 1.0},
				opKey:       "op12:Rough_Layer_12_15",
				videoPath:   emptyMP4,
				audioPath:   wavPath,
				videoProc:   failedProc,
				expectVideo: true,
			},
		},
	}
	c.media.finalizeSession(sess)

	if finalized == nil || len(finalized.Warnings) == 0 {
		t.Fatalf("expected warning surfaced for dropped video segment, got %+v", finalized)
	}
	if !strings.Contains(finalized.Warnings[0], "AVFoundation device busy") {
		t.Fatalf("expected ffmpeg errMsg in warning, got %v", finalized.Warnings)
	}
}
