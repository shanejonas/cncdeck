package carvera

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelectTimelapseKeyframesStepdownsAndPasses(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	segs := []timelapseVideoSeg{
		{
			Index:         0,
			OperationName: "Rough_Layer_1",
			StartedAt:     t0,
			EndedAt:       t0.Add(30 * time.Second),
			DurationSec:   30.0,
			AbsPath:       "/tmp/ops/01_Rough_Layer_1.mp4",
		},
		{
			Index:         1,
			OperationName: "Rough_Layer_2",
			StartedAt:     t0.Add(31 * time.Second),
			EndedAt:       t0.Add(61 * time.Second),
			DurationSec:   30.0,
			AbsPath:       "/tmp/ops/02_Rough_Layer_2.mp4",
		},
		{
			Index:         2,
			OperationName: "Rough_Layer_3",
			StartedAt:     t0.Add(62 * time.Second),
			EndedAt:       t0.Add(92 * time.Second),
			DurationSec:   30.0,
			AbsPath:       "/tmp/ops/03_Rough_Layer_3.mp4",
		},
	}

	// Build cutting telemetry with 4 distinct Z stepdowns (-1, -2, -3, -4 mm) and
	// zig-zag X pass turnarounds in seg 0 and seg 1 (and intentionally no telemetry
	// samples in seg 2 to verify segment-boundary coverage fallback).
	var samples []TelemetrySample
	addPass := func(at time.Time, x, y, z float64) {
		samples = append(samples, TelemetrySample{
			At:         at,
			State:      "Run",
			SpindleRPM: 12000,
			TargetRPM:  12000,
			FeedMMMin:  600,
			Work:       [3]float64{x, y, z},
		})
	}
	// Layer Z=-1.0 in seg 0 (t=2..14s) with 3 zig-zag reversals in X
	addPass(t0.Add(2*time.Second), 0, 0, -1.0)
	addPass(t0.Add(4*time.Second), 20, 0, -1.0)
	addPass(t0.Add(6*time.Second), 0, 3, -1.0)
	addPass(t0.Add(8*time.Second), 20, 6, -1.0)
	addPass(t0.Add(10*time.Second), 0, 9, -1.0)
	// Stepdown to Z=-2.0 in seg 0 (t=16..24s)
	addPass(t0.Add(16*time.Second), 0, 0, -2.0)
	addPass(t0.Add(20*time.Second), 20, 0, -2.0)
	addPass(t0.Add(24*time.Second), 0, 3, -2.0)
	// Stepdown to Z=-3.0 and Z=-4.0 in seg 1 (t=35..55s)
	addPass(t0.Add(35*time.Second), 0, 0, -3.0)
	addPass(t0.Add(40*time.Second), 20, 0, -3.0)
	addPass(t0.Add(45*time.Second), 0, 3, -4.0)
	addPass(t0.Add(55*time.Second), 20, 3, -4.0)

	rec := FlightRecording{
		JobID:     "job-tl-select",
		StartedAt: t0,
		EndedAt:   t0.Add(92 * time.Second),
		Samples:   samples,
	}

	stepFrames := selectTimelapseKeyframes(rec, segs, TimelapseModeStepdowns)
	if len(stepFrames) < 5 {
		t.Fatalf("expected >=5 stepdown/segment frames, got %d: %+v", len(stepFrames), stepFrames)
	}
	sawSeg2 := false
	stepdownReasons := 0
	for _, kf := range stepFrames {
		if kf.SegIndex == 2 {
			sawSeg2 = true
		}
		if strings.HasPrefix(kf.Reason, "stepdown_") {
			stepdownReasons++
		}
		if kf.OffsetSec < 0 || kf.OffsetSec > 30.0 {
			t.Fatalf("keyframe offset %.2f out of segment duration: %+v", kf.OffsetSec, kf)
		}
	}
	if stepdownReasons != 3 {
		t.Fatalf("expected 3 Z-stepdown transitions (-2, -3, -4 mm), got %d (%+v)", stepdownReasons, stepFrames)
	}
	if !sawSeg2 {
		t.Fatalf("expected uncovered seg 2 to contribute a segment_boundary frame, got %+v", stepFrames)
	}

	passFrames := selectTimelapseKeyframes(rec, segs, TimelapseModePasses)
	if len(passFrames) <= len(stepFrames) {
		t.Fatalf("expected passes mode (%d frames) to capture additional XY turnaround frames beyond stepdowns (%d frames)", len(passFrames), len(stepFrames))
	}
	sawTurnaround := false
	for _, kf := range passFrames {
		if kf.Reason == "pass_turnaround" {
			sawTurnaround = true
			break
		}
	}
	if !sawTurnaround {
		t.Fatalf("expected pass_turnaround keyframes in passes mode, got %+v", passFrames)
	}
}

func TestSelectTimelapseKeyframesFallbackAnd180Cap(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC)

	// 1. Telemetry-free multi-segment recording falls back cleanly to segment boundaries.
	segs := []timelapseVideoSeg{
		{Index: 0, StartedAt: t0, EndedAt: t0.Add(10 * time.Second), DurationSec: 10, AbsPath: "/tmp/01.mp4"},
		{Index: 1, StartedAt: t0.Add(11 * time.Second), EndedAt: t0.Add(21 * time.Second), DurationSec: 10, AbsPath: "/tmp/02.mp4"},
	}
	fb := selectTimelapseKeyframes(FlightRecording{JobID: "job-no-tele"}, segs, TimelapseModeStepdowns)
	if len(fb) != 2 {
		t.Fatalf("expected 2 segment_boundary fallback frames, got %d (%+v)", len(fb), fb)
	}

	// 2. High-pass-count recording caps at timelapseMaxFrames (180).
	singleSeg := []timelapseVideoSeg{
		{Index: 0, StartedAt: t0, EndedAt: t0.Add(600 * time.Second), DurationSec: 600, AbsPath: "/tmp/big.mp4"},
	}
	var many []TelemetrySample
	for i := 0; i < 400; i++ {
		x := 0.0
		if i%2 == 1 {
			x = 40.0
		}
		many = append(many, TelemetrySample{
			At:         t0.Add(time.Duration(i) * time.Second),
			State:      "Run",
			SpindleRPM: 12000,
			FeedMMMin:  800,
			Work:       [3]float64{x, float64(i) * 0.5, -1.0},
		})
	}
	capped := selectTimelapseKeyframes(FlightRecording{JobID: "job-many", Samples: many}, singleSeg, TimelapseModePasses)
	if len(capped) != timelapseMaxFrames {
		t.Fatalf("expected passes timelapse capped to %d frames, got %d", timelapseMaxFrames, len(capped))
	}
}

func TestFlightTimelapseFilePathValidationAndTraversalRejection(t *testing.T) {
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

	jobDir := filepath.Join(mediaDir, "job-safe")
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		t.Fatal(err)
	}
	validFile := filepath.Join(jobDir, "timelapse_stepdowns.mp4")
	if err := os.WriteFile(validFile, bytes.Repeat([]byte("a"), 512), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "video.mp4"), bytes.Repeat([]byte("b"), 512), 0600); err != nil {
		t.Fatal(err)
	}

	got, err := c.FlightTimelapseFilePath("job-safe", "timelapse_stepdowns.mp4")
	if err != nil || got != validFile {
		t.Fatalf("FlightTimelapseFilePath valid = (%q, %v), want (%q, nil)", got, err, validFile)
	}

	for _, bad := range []struct {
		jobID string
		name  string
	}{
		{"../etc", "timelapse_stepdowns.mp4"},
		{"job-safe", "../timelapse_stepdowns.mp4"},
		{"job-safe", "ops/timelapse_stepdowns.mp4"},
		{"job-safe", `..\timelapse_stepdowns.mp4`},
		{"job-safe", "video.mp4"},
		{"job-safe", "timelapse_stepdowns.wav"},
		{"job-safe", ""},
		{"job-safe", "timelapse_missing.mp4"},
	} {
		if p, err := c.FlightTimelapseFilePath(bad.jobID, bad.name); !errors.Is(err, ErrMediaNotFound) {
			t.Fatalf("FlightTimelapseFilePath(%q, %q) = (%q, %v), want ErrMediaNotFound", bad.jobID, bad.name, p, err)
		}
	}
}

func TestGenerateFlightTimelapseEndToEnd(t *testing.T) {
	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		t.Skip("ffmpeg not installed; skipping end-to-end timelapse encode test")
	}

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

	jobID := "job-tl-e2e"
	jobDir := filepath.Join(mediaDir, jobID)
	opsDir := filepath.Join(jobDir, "ops")
	if err := os.MkdirAll(opsDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Generate a real 3-second test MP4 via ffmpeg lavfi color testsrc.
	segMP4 := filepath.Join(opsDir, "01_Rough_Layer_1.mp4")
	cmd := exec.Command(ffmpegPath,
		"-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=3:size=320x180:rate=10",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-movflags", "+faststart",
		"-y", segMP4,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate test mp4 failed: %v (%s)", err, string(out))
	}

	t0 := time.Date(2026, 12, 13, 22, 0, 0, 0, time.UTC)
	rec := FlightRecording{
		JobID:     jobID,
		JobName:   "hat_face.nc",
		StartedAt: t0,
		EndedAt:   t0.Add(3 * time.Second),
		Samples: []TelemetrySample{
			{At: t0.Add(200 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{0, 0, -0.5}},
			{At: t0.Add(1000 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{20, 0, -1.0}},
			{At: t0.Add(1800 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{0, 4, -1.5}},
			{At: t0.Add(2500 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{20, 8, -2.0}},
		},
		Media: &FlightMedia{
			SplitByOperation: true,
			VideoFile:        "ops/01_Rough_Layer_1.mp4",
			Segments: []MediaSegment{
				{
					Index:         0,
					OperationName: "Rough_Layer_1",
					StartedAt:     t0,
					EndedAt:       t0.Add(3 * time.Second),
					DurationSec:   3.0,
					VideoFile:     "ops/01_Rough_Layer_1.mp4",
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
		t.Fatal(err)
	}

	tl, err := c.GenerateFlightTimelapse(context.Background(), jobID, "")
	if err != nil {
		t.Fatalf("GenerateFlightTimelapse(default): %v", err)
	}
	if tl.Mode != TimelapseModeStepdowns || tl.File != "timelapse_stepdowns.mp4" {
		t.Fatalf("unexpected timelapse metadata: %+v", tl)
	}
	if tl.FrameCount < 4 || tl.SizeBytes < 256 || tl.Width != 320 || tl.Height != 180 || tl.DurationSec <= 0 {
		t.Fatalf("unexpected timelapse dimensions/frames: %+v", tl)
	}

	servedPath, err := c.FlightTimelapseFilePath(jobID, tl.File)
	if err != nil {
		t.Fatalf("FlightTimelapseFilePath: %v", err)
	}
	if filepath.Base(servedPath) != "timelapse_stepdowns.mp4" {
		t.Fatalf("unexpected served path %q", servedPath)
	}

	// Verify persisted onto FlightRecording.Media.Timelapses.
	loaded, err := c.GetFlightRecording(jobID)
	if err != nil {
		t.Fatalf("GetFlightRecording: %v", err)
	}
	if loaded.Media == nil || len(loaded.Media.Timelapses) != 1 || loaded.Media.Timelapses[0].File != "timelapse_stepdowns.mp4" {
		t.Fatalf("expected persisted timelapse on FlightRecording.Media, got %+v", loaded.Media)
	}

	// Verify invalid mode is rejected.
	if _, err := c.GenerateFlightTimelapse(context.Background(), jobID, "bogus"); err == nil {
		t.Fatal("expected error for invalid timelapse mode")
	}
}
