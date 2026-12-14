package carvera

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	TimelapseModeStepdowns = "stepdowns"
	TimelapseModePasses    = "passes"

	timelapseMaxFrames        = 180
	timelapseStepdownMinMM    = 0.05
	timelapsePassDeadbandMM   = 0.50
	timelapseDedupGapSec      = 0.25
	timelapseExtractTimeout   = 20 * time.Second
	timelapseEncodeTimeout    = 3 * time.Minute
)

type timelapseVideoSeg struct {
	Index         int
	OperationName string
	StartedAt     time.Time
	EndedAt       time.Time
	DurationSec   float64
	AbsPath       string
}

type timelapseKeyframe struct {
	SegIndex  int
	VideoPath string
	OffsetSec float64
	At        time.Time
	Reason    string
}

func normalizeTimelapseMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", TimelapseModeStepdowns:
		return TimelapseModeStepdowns, nil
	case TimelapseModePasses:
		return TimelapseModePasses, nil
	default:
		return "", fmt.Errorf("unsupported timelapse mode %q (expected %q or %q)", raw, TimelapseModeStepdowns, TimelapseModePasses)
	}
}

func validTimelapseFilename(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || filepath.Base(name) != name {
		return false
	}
	low := strings.ToLower(name)
	if !strings.HasPrefix(low, "timelapse_") || !strings.HasSuffix(low, ".mp4") {
		return false
	}
	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// FlightTimelapseFilePath validates flightID and filename with strict basename
// safety and returns the absolute on-disk path of a generated timelapse MP4.
func (c *Controller) FlightTimelapseFilePath(flightID, filename string) (string, error) {
	flightID = strings.TrimSpace(flightID)
	filename = strings.TrimSpace(filename)
	if !validMediaJobID(flightID) || !validTimelapseFilename(filename) {
		return "", ErrMediaNotFound
	}
	base := c.mediaBaseDir()
	if base == "" {
		return "", ErrMediaNotFound
	}
	jobDir := filepath.Join(base, flightID)
	fullPath := filepath.Join(jobDir, filename)
	if filepath.Dir(fullPath) != filepath.Clean(jobDir) {
		return "", ErrMediaNotFound
	}
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return "", ErrMediaNotFound
	}
	return fullPath, nil
}

func collectTimelapseVideoSegments(rec FlightRecording, jobDir string) []timelapseVideoSeg {
	if rec.Media == nil || jobDir == "" {
		return nil
	}
	var segs []timelapseVideoSeg
	for _, s := range rec.Media.Segments {
		if !validRelativeMediaFile(s.VideoFile) {
			continue
		}
		abs := filepath.Join(jobDir, filepath.FromSlash(s.VideoFile))
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() || info.Size() <= 256 {
			continue
		}
		dur := s.DurationSec
		if dur <= 0 && !s.StartedAt.IsZero() && !s.EndedAt.IsZero() && s.EndedAt.After(s.StartedAt) {
			dur = s.EndedAt.Sub(s.StartedAt).Seconds()
		}
		segs = append(segs, timelapseVideoSeg{
			Index:         s.Index,
			OperationName: s.OperationName,
			StartedAt:     s.StartedAt,
			EndedAt:       s.EndedAt,
			DurationSec:   dur,
			AbsPath:       abs,
		})
	}
	if len(segs) > 0 {
		slices.SortStableFunc(segs, func(a, b timelapseVideoSeg) int {
			if !a.StartedAt.IsZero() && !b.StartedAt.IsZero() {
				if a.StartedAt.Before(b.StartedAt) {
					return -1
				}
				if a.StartedAt.After(b.StartedAt) {
					return 1
				}
			}
			if a.Index < b.Index {
				return -1
			}
			if a.Index > b.Index {
				return 1
			}
			return 0
		})
		return segs
	}

	// Fallback to root video file when recording is not split into per-op MP4s.
	rootRel := rec.Media.VideoFile
	if rootRel == "" {
		rootRel = "video.mp4"
	}
	if validRelativeMediaFile(rootRel) {
		abs := filepath.Join(jobDir, filepath.FromSlash(rootRel))
		if info, err := os.Stat(abs); err == nil && !info.IsDir() && info.Size() > 256 {
			startAt := rec.StartedAt
			endAt := rec.EndedAt
			if len(rec.Media.Segments) > 0 {
				if !rec.Media.Segments[0].StartedAt.IsZero() {
					startAt = rec.Media.Segments[0].StartedAt
				}
				last := rec.Media.Segments[len(rec.Media.Segments)-1]
				if !last.EndedAt.IsZero() {
					endAt = last.EndedAt
				}
			}
			dur := rec.Media.VideoDurationSec
			if dur <= 0 && !startAt.IsZero() && !endAt.IsZero() && endAt.After(startAt) {
				dur = endAt.Sub(startAt).Seconds()
			}
			segs = append(segs, timelapseVideoSeg{
				Index:         0,
				OperationName: rec.JobName,
				StartedAt:     startAt,
				EndedAt:       endAt,
				DurationSec:   dur,
				AbsPath:       abs,
			})
		}
	}
	return segs
}

func mapTimestampToVideoSegment(at time.Time, segs []timelapseVideoSeg) (timelapseVideoSeg, float64, bool) {
	if len(segs) == 0 || at.IsZero() {
		return timelapseVideoSeg{}, 0, false
	}
	const edgeTolerance = 2 * time.Second
	var bestSeg timelapseVideoSeg
	var bestOffset float64
	bestDist := time.Duration(math.MaxInt64)
	found := false

	for _, seg := range segs {
		if seg.StartedAt.IsZero() {
			continue
		}
		segEnd := seg.EndedAt
		if segEnd.IsZero() && seg.DurationSec > 0 {
			segEnd = seg.StartedAt.Add(time.Duration(seg.DurationSec * float64(time.Second)))
		}
		if segEnd.IsZero() {
			segEnd = seg.StartedAt
		}
		if !at.Before(seg.StartedAt) && !at.After(segEnd) {
			off := clampSegmentOffset(at.Sub(seg.StartedAt).Seconds(), seg)
			return seg, off, true
		}
		var dist time.Duration
		if at.Before(seg.StartedAt) {
			dist = seg.StartedAt.Sub(at)
		} else {
			dist = at.Sub(segEnd)
		}
		if dist <= edgeTolerance && dist < bestDist {
			bestDist = dist
			bestSeg = seg
			bestOffset = clampSegmentOffset(at.Sub(seg.StartedAt).Seconds(), seg)
			found = true
		}
	}
	return bestSeg, bestOffset, found
}

func clampSegmentOffset(off float64, seg timelapseVideoSeg) float64 {
	if off < 0 {
		off = 0
	}
	maxOff := seg.DurationSec
	if maxOff <= 0 && !seg.StartedAt.IsZero() && !seg.EndedAt.IsZero() && seg.EndedAt.After(seg.StartedAt) {
		maxOff = seg.EndedAt.Sub(seg.StartedAt).Seconds()
	}
	if maxOff > 0.15 {
		if off > maxOff-0.1 {
			off = maxOff - 0.1
		}
	}
	return math.Round(off*1000) / 1000
}

func isCuttingTelemetrySample(s TelemetrySample) bool {
	if s.State != "Run" {
		return false
	}
	if s.SpindleRPM < mediaSpindleActiveMinRPM || s.FeedMMMin <= 0 {
		return false
	}
	if s.SpindlePWM != nil && finite(*s.SpindlePWM) && *s.SpindlePWM <= 0.02 {
		return false
	}
	return finite(s.Work[0]) && finite(s.Work[1]) && finite(s.Work[2])
}

func deduplicateKeyframes(frames []timelapseKeyframe) []timelapseKeyframe {
	if len(frames) <= 1 {
		return frames
	}
	slices.SortStableFunc(frames, func(a, b timelapseKeyframe) int {
		if !a.At.IsZero() && !b.At.IsZero() {
			if a.At.Before(b.At) {
				return -1
			}
			if a.At.After(b.At) {
				return 1
			}
		}
		if a.SegIndex != b.SegIndex {
			if a.SegIndex < b.SegIndex {
				return -1
			}
			return 1
		}
		if a.OffsetSec < b.OffsetSec {
			return -1
		}
		if a.OffsetSec > b.OffsetSec {
			return 1
		}
		return 0
	})
	out := make([]timelapseKeyframe, 0, len(frames))
	for _, kf := range frames {
		if len(out) > 0 {
			prev := out[len(out)-1]
			if prev.VideoPath == kf.VideoPath && math.Abs(kf.OffsetSec-prev.OffsetSec) < timelapseDedupGapSec {
				continue
			}
		}
		out = append(out, kf)
	}
	return out
}

func capKeyframesUniform(frames []timelapseKeyframe, maxFrames int) []timelapseKeyframe {
	if maxFrames <= 0 || len(frames) <= maxFrames {
		return frames
	}
	if maxFrames == 1 {
		return []timelapseKeyframe{frames[len(frames)-1]}
	}
	out := make([]timelapseKeyframe, maxFrames)
	n := len(frames)
	for i := 0; i < maxFrames; i++ {
		idx := int(math.Round(float64(i) * float64(n-1) / float64(maxFrames-1)))
		if idx >= n {
			idx = n - 1
		}
		out[i] = frames[idx]
	}
	return out
}

// selectTimelapseKeyframes chooses telemetry-synced frame timestamps mapped to
// their owning recorded video segment and relative seek offset.
//
// In "stepdowns" mode it captures every distinct Z-stepdown transition (cutting
// work_mm.z dropping by >= 0.05 mm to a lower depth) plus one clean frame per
// recorded operation/layer segment that had no stepdown hit.
// In "passes" mode it also captures XY pass turnaround extrema (sign reversals
// in work_mm.x or work_mm.y), capped to at most 180 frames at uniform cadence.
func selectTimelapseKeyframes(rec FlightRecording, segs []timelapseVideoSeg, mode string) []timelapseKeyframe {
	if len(segs) == 0 {
		return nil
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

	var frames []timelapseKeyframe
	coveredSegs := map[int]bool{}

	addSampleFrame := func(s TelemetrySample, reason string) {
		seg, off, ok := mapTimestampToVideoSegment(s.At, segs)
		if !ok {
			return
		}
		coveredSegs[seg.Index] = true
		frames = append(frames, timelapseKeyframe{
			SegIndex:  seg.Index,
			VideoPath: seg.AbsPath,
			OffsetSec: off,
			At:        s.At,
			Reason:    reason,
		})
	}

	var (
		hasCut          bool
		currentLevelZ   float64
		deepestZ        float64
		lastCutSample   TelemetrySample
		prevCutX        float64
		prevCutY        float64
		dirX            int
		dirY            int
		lastExtremaAt   time.Time
		stepdownCount   int
	)

	for _, s := range samples {
		if !isCuttingTelemetrySample(s) {
			continue
		}
		z := s.Work[2]
		if !hasCut {
			hasCut = true
			currentLevelZ = z
			deepestZ = z
			prevCutX = s.Work[0]
			prevCutY = s.Work[1]
			lastCutSample = s
			addSampleFrame(s, "cut_start")
			continue
		}

		// Detect Z-stepdown transitions (cutting Z drops by >= 0.05 mm to a new distinct depth).
		if z <= deepestZ-timelapseStepdownMinMM {
			// Capture the completed state of the previous level right before stepping down,
			// or the new depth transition itself.
			addSampleFrame(s, fmt.Sprintf("stepdown_z%.2f", z))
			deepestZ = z
			currentLevelZ = z
			stepdownCount++
		} else if z <= currentLevelZ-timelapseStepdownMinMM {
			// New stepdown in a subsequent pocket/operation after retracting to a shallower Z.
			addSampleFrame(s, fmt.Sprintf("stepdown_z%.2f", z))
			currentLevelZ = z
			stepdownCount++
		} else if z > currentLevelZ+0.50 {
			// Retracted or moved to a higher-Z feature; reset local level tracker.
			currentLevelZ = z
		}

		if mode == TimelapseModePasses {
			dx := s.Work[0] - prevCutX
			dy := s.Work[1] - prevCutY
			turned := false
			if math.Abs(dx) >= timelapsePassDeadbandMM {
				newDir := 1
				if dx < 0 {
					newDir = -1
				}
				if dirX != 0 && newDir != dirX {
					turned = true
				}
				dirX = newDir
				prevCutX = s.Work[0]
			}
			if math.Abs(dy) >= timelapsePassDeadbandMM {
				newDir := 1
				if dy < 0 {
					newDir = -1
				}
				if dirY != 0 && newDir != dirY {
					turned = true
				}
				dirY = newDir
				prevCutY = s.Work[1]
			}
			if turned && (lastExtremaAt.IsZero() || s.At.Sub(lastExtremaAt) >= 350*time.Millisecond) {
				addSampleFrame(lastCutSample, "pass_turnaround")
				lastExtremaAt = lastCutSample.At
			}
		}

		lastCutSample = s
	}

	if hasCut {
		addSampleFrame(lastCutSample, "cut_end")
	}

	// Ensure every operation/layer video segment contributes at least one clean
	// frame (especially important for layer-split jobs or segments with sparse telemetry).
	if len(segs) > 1 || len(frames) == 0 {
		for _, seg := range segs {
			if coveredSegs[seg.Index] && stepdownCount > 0 {
				continue
			}
			off := 0.0
			if seg.DurationSec > 0.4 {
				off = clampSegmentOffset(seg.DurationSec*0.8, seg)
			} else if seg.DurationSec > 0 {
				off = clampSegmentOffset(seg.DurationSec*0.5, seg)
			}
			at := seg.StartedAt
			if !at.IsZero() {
				at = at.Add(time.Duration(off * float64(time.Second)))
			}
			frames = append(frames, timelapseKeyframe{
				SegIndex:  seg.Index,
				VideoPath: seg.AbsPath,
				OffsetSec: off,
				At:        at,
				Reason:    "segment_boundary",
			})
		}
	}

	frames = deduplicateKeyframes(frames)

	// If only 1 video segment exists and telemetry yielded < 2 frames (e.g., flat
	// single-pass skim or telemetry-free clip), sample evenly across the clip.
	if len(frames) < 2 && len(segs) == 1 && segs[0].DurationSec >= 1.0 {
		seg := segs[0]
		targetCount := 16
		if mode == TimelapseModePasses {
			targetCount = 48
		}
		if maxByDur := int(math.Floor(seg.DurationSec / 0.5)); maxByDur < targetCount {
			targetCount = maxByDur
		}
		if targetCount < 2 {
			targetCount = 2
		}
		frames = make([]timelapseKeyframe, 0, targetCount)
		for i := 0; i < targetCount; i++ {
			frac := float64(i) / float64(targetCount-1)
			off := clampSegmentOffset(frac*seg.DurationSec, seg)
			at := seg.StartedAt
			if !at.IsZero() {
				at = at.Add(time.Duration(off * float64(time.Second)))
			}
			frames = append(frames, timelapseKeyframe{
				SegIndex:  seg.Index,
				VideoPath: seg.AbsPath,
				OffsetSec: off,
				At:        at,
				Reason:    "uniform_fallback",
			})
		}
	}

	return capKeyframesUniform(frames, timelapseMaxFrames)
}

func extractTimelapseFrame(ctx context.Context, ffmpegPath, videoPath string, offsetSec float64, outJPEG string) error {
	tryExtract := func(seekSec float64) error {
		if seekSec < 0 {
			seekSec = 0
		}
		fCtx, cancel := context.WithTimeout(ctx, timelapseExtractTimeout)
		defer cancel()
		args := []string{
			"-nostdin",
			"-loglevel", "error",
			"-ss", fmt.Sprintf("%.3f", seekSec),
			"-i", videoPath,
			"-frames:v", "1",
			"-q:v", "2",
			"-y", outJPEG,
		}
		cmd := exec.CommandContext(fCtx, ffmpegPath, args...)
		var stderrBuf bytes.Buffer
		cmd.Stderr = &stderrBuf
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderrBuf.String())
			if msg != "" {
				return fmt.Errorf("%w: %s", err, msg)
			}
			return err
		}
		info, statErr := os.Stat(outJPEG)
		if statErr != nil || info.Size() < 100 {
			return errors.New("extracted frame was empty")
		}
		return nil
	}

	err := tryExtract(offsetSec)
	if err == nil {
		return nil
	}
	if offsetSec > 0.5 {
		if err2 := tryExtract(math.Max(0, offsetSec-1.0)); err2 == nil {
			return nil
		}
	}
	if offsetSec > 0 {
		return tryExtract(0)
	}
	return err
}

func encodeTimelapseMP4(ctx context.Context, ffmpegPath, framePattern string, fps int, outPath string) error {
	eCtx, cancel := context.WithTimeout(ctx, timelapseEncodeTimeout)
	defer cancel()
	args := []string{
		"-nostdin",
		"-loglevel", "error",
		"-framerate", fmt.Sprintf("%d", fps),
		"-i", framePattern,
		"-vf", "scale='min(1920,iw)':-2,pad=ceil(iw/2)*2:ceil(ih/2)*2",
		"-c:v", "libx264",
		"-preset", "fast",
		"-crf", "23",
		"-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		"-y", outPath,
	}
	cmd := exec.CommandContext(eCtx, ffmpegPath, args...)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			return fmt.Errorf("encode timelapse mp4: %w: %s", err, msg)
		}
		return fmt.Errorf("encode timelapse mp4: %w", err)
	}
	info, err := os.Stat(outPath)
	if err != nil || info.Size() < 256 {
		return errors.New("timelapse mp4 output was empty")
	}
	return nil
}

// GenerateFlightTimelapse creates a telemetry-synced H.264 MP4 timelapse from a
// completed flight recording's recorded video segments and persists its metadata
// on FlightRecording.Media.Timelapses. Supported modes are "stepdowns" (default)
// and "passes".
func (c *Controller) GenerateFlightTimelapse(ctx context.Context, flightID string, mode string) (FlightTimelapse, error) {
	if c == nil {
		return FlightTimelapse{}, errors.New("controller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	flightID = strings.TrimSpace(flightID)
	if !validMediaJobID(flightID) {
		return FlightTimelapse{}, ErrMediaNotFound
	}
	normMode, err := normalizeTimelapseMode(mode)
	if err != nil {
		return FlightTimelapse{}, err
	}

	rec, err := c.GetFlightRecording(flightID)
	if err != nil {
		return FlightTimelapse{}, err
	}
	baseDir := c.mediaBaseDir()
	if baseDir == "" || rec.Media == nil {
		return FlightTimelapse{}, ErrMediaNotFound
	}
	jobDir := filepath.Join(baseDir, flightID)
	segs := collectTimelapseVideoSegments(rec, jobDir)
	if len(segs) == 0 {
		return FlightTimelapse{}, ErrMediaNotFound
	}

	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		return FlightTimelapse{}, fmt.Errorf("ffmpeg is required for timelapse generation: %w", err)
	}

	keyframes := selectTimelapseKeyframes(rec, segs, normMode)
	if len(keyframes) == 0 {
		return FlightTimelapse{}, errors.New("no timelapse keyframes could be selected")
	}

	tmpDir, err := os.MkdirTemp(jobDir, ".timelapse-*")
	if err != nil {
		return FlightTimelapse{}, fmt.Errorf("create timelapse scratch dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	extracted := 0
	var width, height int
	for _, kf := range keyframes {
		if ctx.Err() != nil {
			return FlightTimelapse{}, ctx.Err()
		}
		framePath := filepath.Join(tmpDir, fmt.Sprintf("frame_%04d.jpg", extracted+1))
		if err := extractTimelapseFrame(ctx, ffmpegPath, kf.VideoPath, kf.OffsetSec, framePath); err != nil {
			continue
		}
		if extracted == 0 {
			if f, openErr := os.Open(framePath); openErr == nil {
				if cfg, decErr := jpeg.DecodeConfig(f); decErr == nil {
					width = cfg.Width
					height = cfg.Height
				}
				_ = f.Close()
			}
		}
		extracted++
	}
	if extracted == 0 {
		return FlightTimelapse{}, errors.New("failed to extract any video frames for timelapse")
	}

	fps := 4
	name := "Stepdowns timelapse"
	fileName := "timelapse_stepdowns.mp4"
	if normMode == TimelapseModeStepdowns {
		if extracted <= 12 {
			fps = 2
		}
	} else {
		name = "Passes timelapse"
		fileName = "timelapse_passes.mp4"
		fps = 12
		if extracted <= 24 {
			fps = 6
		}
	}

	tmpOut := filepath.Join(tmpDir, fileName)
	pattern := filepath.Join(tmpDir, "frame_%04d.jpg")
	if err := encodeTimelapseMP4(ctx, ffmpegPath, pattern, fps, tmpOut); err != nil {
		return FlightTimelapse{}, err
	}

	finalPath := filepath.Join(jobDir, fileName)
	if err := os.Rename(tmpOut, finalPath); err != nil {
		return FlightTimelapse{}, fmt.Errorf("save timelapse file: %w", err)
	}
	info, err := os.Stat(finalPath)
	if err != nil {
		return FlightTimelapse{}, err
	}

	tl := FlightTimelapse{
		Name:        name,
		Mode:        normMode,
		File:        fileName,
		SizeBytes:   info.Size(),
		DurationSec: math.Round((float64(extracted)/float64(fps))*100) / 100,
		FrameCount:  extracted,
		Width:       width,
		Height:      height,
		CreatedAt:   time.Now().UTC(),
	}

	if err := c.persistFlightTimelapse(flightID, tl); err != nil {
		return FlightTimelapse{}, err
	}
	if c.Events != nil {
		c.Events.Publish("media_timelapse", map[string]any{
			"job_id":    flightID,
			"timelapse": tl,
		})
	}
	return tl, nil
}

func (c *Controller) persistFlightTimelapse(jobID string, tl FlightTimelapse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store == nil || c.store.db == nil {
		return errors.New("telemetry store is unavailable")
	}
	r, err := c.store.get(telemetryRecordIDPrefix + jobID)
	if err != nil {
		return err
	}
	var rec FlightRecording
	if err := json.Unmarshal(r.Result, &rec); err != nil {
		return err
	}
	if rec.Media == nil {
		rec.Media = &FlightMedia{}
	}
	replaced := false
	for i := range rec.Media.Timelapses {
		if rec.Media.Timelapses[i].File == tl.File || rec.Media.Timelapses[i].Mode == tl.Mode {
			rec.Media.Timelapses[i] = tl
			replaced = true
			break
		}
	}
	if !replaced {
		rec.Media.Timelapses = append(rec.Media.Timelapses, tl)
	}
	payload, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	r.Result = payload
	return c.store.save(&r)
}
