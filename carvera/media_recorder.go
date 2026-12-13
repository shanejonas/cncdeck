package carvera

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"cncdeck/workspace"
)

const (
	mediaPolicySettingKey    = "media_recording_policy"
	mediaDefaultVideoFPS     = 12
	mediaMinVideoFPS         = 1
	mediaMaxVideoFPS         = 30
	mediaDefaultMaxStorageMB = 10240 // 10 GiB
	mediaMinStorageMB        = 100
	mediaMaxStorageMB        = 512000 // 500 GiB
	mediaSpindleActiveMinRPM = 300.0
	mediaSpindleOffGrace     = 4 * time.Second
	mediaLiveSnapshotMaxAge  = 5 * time.Second
	mediaFFmpegStopTimeout   = 4 * time.Second
	mediaWAVHeaderSize       = 44
)

// ErrMediaNotFound is returned when no recorded video or audio exists for a job.
var ErrMediaNotFound = errors.New("flight media not found")

// MediaRecordingPolicy configures automatic per-job webcam MP4 and microphone WAV capture.
type MediaRecordingPolicy struct {
	Enabled           bool      `json:"enabled"`
	RecordVideo       bool      `json:"record_video"`
	RecordAudio       bool      `json:"record_audio"`
	SpindleActiveOnly bool      `json:"spindle_active_only"`
	SplitByOperation  bool      `json:"split_by_operation"`
	VideoFPS          int       `json:"video_fps"`
	MaxStorageMB      int       `json:"max_storage_mb"`
	UpdatedAt         time.Time `json:"updated_at,omitempty"`
}

// DefaultMediaRecordingPolicy returns the default spindle-gated, op-split
// 720p@12fps + 16kHz WAV policy.
func DefaultMediaRecordingPolicy() MediaRecordingPolicy {
	return MediaRecordingPolicy{
		Enabled:           true,
		RecordVideo:       true,
		RecordAudio:       true,
		SpindleActiveOnly: true,
		SplitByOperation:  true,
		VideoFPS:          mediaDefaultVideoFPS,
		MaxStorageMB:      mediaDefaultMaxStorageMB,
	}
}

func normalizeMediaRecordingPolicy(p MediaRecordingPolicy) MediaRecordingPolicy {
	if p.VideoFPS < mediaMinVideoFPS || p.VideoFPS > mediaMaxVideoFPS {
		p.VideoFPS = mediaDefaultVideoFPS
	}
	if p.MaxStorageMB < mediaMinStorageMB || p.MaxStorageMB > mediaMaxStorageMB {
		p.MaxStorageMB = mediaDefaultMaxStorageMB
	}
	return p
}

// MediaSegment maps one active cutting window (or per-operation clip) in wall-clock
// time and G-code lines to its video and WAV file or offset.
type MediaSegment struct {
	Index          int       `json:"index"`
	OperationName  string    `json:"operation_name,omitempty"`
	StartedAt      time.Time `json:"started_at"`
	EndedAt        time.Time `json:"ended_at"`
	ActiveTool     int       `json:"active_tool,omitempty"`
	StartLine      int       `json:"start_line,omitempty"`
	EndLine        int       `json:"end_line,omitempty"`
	VideoFile      string    `json:"video_file,omitempty"`
	VideoBytes     int64     `json:"video_bytes,omitempty"`
	AudioFile      string    `json:"audio_file,omitempty"`
	AudioBytes     int64     `json:"audio_bytes,omitempty"`
	VideoOffsetSec float64   `json:"video_offset_sec,omitempty"`
	AudioOffsetSec float64   `json:"audio_offset_sec,omitempty"`
	DurationSec    float64   `json:"duration_sec"`
}

// FlightMedia summarizes the recorded webcam video and microphone WAV files
// attached to a job's FlightRecording and Debug Bundle.
type FlightMedia struct {
	VideoFile         string         `json:"video_file,omitempty"`
	VideoBytes        int64          `json:"video_bytes,omitempty"`
	VideoDurationSec  float64        `json:"video_duration_sec,omitempty"`
	VideoFPS          int            `json:"video_fps,omitempty"`
	VideoHasAudio     bool           `json:"video_has_audio,omitempty"`
	AudioFile         string         `json:"audio_file,omitempty"`
	AudioBytes        int64          `json:"audio_bytes,omitempty"`
	AudioDurationSec  float64        `json:"audio_duration_sec,omitempty"`
	AudioSampleRateHz int            `json:"audio_sample_rate_hz,omitempty"`
	SpindleActiveOnly bool           `json:"spindle_active_only,omitempty"`
	SplitByOperation  bool           `json:"split_by_operation,omitempty"`
	Segments          []MediaSegment `json:"segments,omitempty"`
	Warnings          []string       `json:"warnings,omitempty"`
}

// MediaRecorderStatus reports live A/V recording state for UI and MCP inspection.
type MediaRecorderStatus struct {
	Policy           MediaRecordingPolicy `json:"policy"`
	CameraConfigured bool                 `json:"camera_configured"`
	AudioConfigured  bool                 `json:"audio_configured"`
	MediaDir         string               `json:"media_dir,omitempty"`
	ActiveJobID      string               `json:"active_job_id,omitempty"`
	CurrentOperation string               `json:"current_operation,omitempty"`
	Recording        bool                 `json:"recording"`
	Paused           bool                 `json:"paused"`
	VideoActive      bool                 `json:"video_active"`
	AudioActive      bool                 `json:"audio_active"`
	SegmentCount     int                  `json:"segment_count"`
}

// MediaRecordingPolicy returns the persisted MediaRecordingPolicy, defaulting to
// DefaultMediaRecordingPolicy when none is saved.
func (c *Controller) MediaRecordingPolicy() (MediaRecordingPolicy, error) {
	c.mu.Lock()
	var p MediaRecordingPolicy
	var err error
	if c.store == nil || c.store.db == nil {
		p = DefaultMediaRecordingPolicy()
	} else {
		err = c.store.setting(mediaPolicySettingKey, &p)
		if errors.Is(err, sql.ErrNoRows) {
			p = DefaultMediaRecordingPolicy()
			err = nil
		}
	}
	c.mu.Unlock()
	if err != nil {
		return MediaRecordingPolicy{}, err
	}
	p = normalizeMediaRecordingPolicy(p)
	if c.media != nil {
		c.media.setCachedPolicy(p)
	}
	return p, nil
}

// SetMediaRecordingPolicy validates and saves the MediaRecordingPolicy in SQLite.
func (c *Controller) SetMediaRecordingPolicy(p MediaRecordingPolicy) (MediaRecordingPolicy, error) {
	p = normalizeMediaRecordingPolicy(p)
	p.UpdatedAt = time.Now().UTC()
	c.mu.Lock()
	if c.store == nil || c.store.db == nil {
		c.mu.Unlock()
		return MediaRecordingPolicy{}, errors.New("media policy store is unavailable")
	}
	err := c.store.setSetting(mediaPolicySettingKey, p)
	c.mu.Unlock()
	if err != nil {
		return MediaRecordingPolicy{}, err
	}
	if c.media != nil {
		c.media.setCachedPolicy(p)
	}
	if c.Events != nil {
		c.Events.Publish("media_policy", p)
	}
	return p, nil
}

// MediaRecorderStatus returns the live status of the per-job A/V recorder.
func (c *Controller) MediaRecorderStatus() MediaRecorderStatus {
	pol, err := c.MediaRecordingPolicy()
	if err != nil {
		pol = DefaultMediaRecordingPolicy()
	}
	if c.media == nil {
		return MediaRecorderStatus{Policy: pol}
	}
	return c.media.status(pol)
}

// MediaPause immediately pauses active video/WAV recording for jobID (for example
// when entering tool_change_wait during an overnight manual tool change).
func (c *Controller) MediaPause(jobID, reason string) {
	if c.media != nil {
		c.media.pauseJob(jobID, reason)
	}
}

// WaitMediaFinalize waits for all background video/audio segment stop, stitch,
// and mux workers to complete. Intended for deterministic tests and clean shutdown.
func (c *Controller) WaitMediaFinalize() {
	if c != nil && c.media != nil {
		c.media.waitBackground()
	}
}

// LiveCameraSnapshot returns a live camera JPEG, reading directly from the active
// video recorder's snapshot tee when recording is active on a USB camera so
// /camera/snapshot and visual checkpoints never contend with ffmpeg.
func (c *Controller) LiveCameraSnapshot(ctx context.Context, fallbackSource string) ([]byte, string, error) {
	src := strings.TrimSpace(fallbackSource)
	if src == "" && c != nil {
		src = strings.TrimSpace(c.cfg.CameraSource)
	}
	if strings.HasPrefix(src, "sim://") {
		return c.renderSimCameraSnapshot()
	}
	if c != nil && c.media != nil {
		if data, ct, ok := c.media.liveSnapshot(); ok {
			return data, ct, nil
		}
	}
	if src == "" {
		return nil, "", errors.New("camera source is not configured")
	}
	return CaptureCameraSnapshot(ctx, src)
}

func (c *Controller) mediaBaseDir() string {
	if c == nil {
		return ""
	}
	if dir := strings.TrimSpace(c.cfg.MediaDirectory); dir != "" {
		return dir
	}
	db := strings.TrimSpace(c.cfg.Database)
	if db == "" || db == ":memory:" || strings.HasPrefix(db, "file:") {
		return ""
	}
	return filepath.Join(filepath.Dir(db), "media")
}

func validMediaJobID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func sanitizeOpSlug(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "op"
	}
	var b strings.Builder
	lastUnderscore := false
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return "op"
	}
	return out
}

func validRelativeMediaFile(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") || strings.Contains(rel, `\`) {
		return false
	}
	clean := filepath.Clean(rel)
	if clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return false
	}
	return true
}

// FlightMediaPath validates jobID and kind ("video" or "audio") and returns the
// absolute file path and MIME content type if that media file exists on disk.
// When segIndex >= 0, it resolves that specific per-operation segment clip;
// when segIndex < 0, it prefers the root video.mp4/audio.wav and falls back to
// the first available per-operation clip.
func (c *Controller) FlightMediaPath(jobID, kind string) (string, string, error) {
	return c.FlightMediaSegmentPath(jobID, -1, kind)
}

// FlightMediaSegmentPath resolves either the root media file (segIndex < 0) or
// a specific per-operation segment clip (segIndex >= 0) for jobID.
func (c *Controller) FlightMediaSegmentPath(jobID string, segIndex int, kind string) (string, string, error) {
	jobID = strings.TrimSpace(jobID)
	if !validMediaJobID(jobID) {
		return "", "", ErrMediaNotFound
	}
	base := c.mediaBaseDir()
	if base == "" {
		return "", "", ErrMediaNotFound
	}
	var rootName, ct string
	var isVideo bool
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "video", "mp4":
		rootName = "video.mp4"
		ct = "video/mp4"
		isVideo = true
	case "audio", "wav":
		rootName = "audio.wav"
		ct = "audio/wav"
	default:
		return "", "", fmt.Errorf("unsupported media kind %q", kind)
	}

	jobDir := filepath.Join(base, jobID)

	// If a specific operation/segment index was requested, look it up from FlightRecording.Media.
	if segIndex >= 0 {
		rec, err := c.GetFlightRecording(jobID)
		if err != nil || rec.Media == nil {
			return "", "", ErrMediaNotFound
		}
		for _, seg := range rec.Media.Segments {
			if seg.Index != segIndex {
				continue
			}
			rel := seg.AudioFile
			if isVideo {
				rel = seg.VideoFile
			}
			if !validRelativeMediaFile(rel) {
				return "", "", ErrMediaNotFound
			}
			fullPath := filepath.Join(jobDir, filepath.FromSlash(rel))
			if info, err := os.Stat(fullPath); err == nil && !info.IsDir() && info.Size() > 0 {
				return fullPath, ct, nil
			}
			return "", "", ErrMediaNotFound
		}
		return "", "", ErrMediaNotFound
	}

	// Default: check root video.mp4 / audio.wav first.
	rootPath := filepath.Join(jobDir, rootName)
	if info, err := os.Stat(rootPath); err == nil && !info.IsDir() && info.Size() > 0 {
		return rootPath, ct, nil
	}

	// Fallback for op-split recordings: serve the first available op clip.
	if rec, err := c.GetFlightRecording(jobID); err == nil && rec.Media != nil {
		for _, seg := range rec.Media.Segments {
			rel := seg.AudioFile
			if isVideo {
				rel = seg.VideoFile
			}
			if !validRelativeMediaFile(rel) {
				continue
			}
			fullPath := filepath.Join(jobDir, filepath.FromSlash(rel))
			if info, err := os.Stat(fullPath); err == nil && !info.IsDir() && info.Size() > 0 {
				return fullPath, ct, nil
			}
		}
	}
	return "", "", ErrMediaNotFound
}

// FlightMediaFiles lists all recorded media files (relative paths + absolute paths)
// under a job's media directory for debug bundle packaging.
func (c *Controller) FlightMediaFiles(jobID string) []struct {
	RelPath     string
	AbsPath     string
	ContentType string
	IsVideo     bool
} {
	jobID = strings.TrimSpace(jobID)
	if !validMediaJobID(jobID) {
		return nil
	}
	base := c.mediaBaseDir()
	if base == "" {
		return nil
	}
	jobDir := filepath.Join(base, jobID)
	var out []struct {
		RelPath     string
		AbsPath     string
		ContentType string
		IsVideo     bool
	}
	addIfPresent := func(rel, abs, ct string, isVid bool) {
		if info, err := os.Stat(abs); err == nil && !info.IsDir() && info.Size() > 0 {
			out = append(out, struct {
				RelPath     string
				AbsPath     string
				ContentType string
				IsVideo     bool
			}{RelPath: rel, AbsPath: abs, ContentType: ct, IsVideo: isVid})
		}
	}
	addIfPresent("video.mp4", filepath.Join(jobDir, "video.mp4"), "video/mp4", true)
	addIfPresent("audio.wav", filepath.Join(jobDir, "audio.wav"), "audio/wav", false)

	opsDir := filepath.Join(jobDir, "ops")
	if entries, err := os.ReadDir(opsDir); err == nil {
		slices.SortFunc(entries, func(a, b os.DirEntry) int {
			return strings.Compare(a.Name(), b.Name())
		})
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			low := strings.ToLower(e.Name())
			switch {
			case strings.HasSuffix(low, ".mp4"):
				addIfPresent("ops/"+e.Name(), filepath.Join(opsDir, e.Name()), "video/mp4", true)
			case strings.HasSuffix(low, ".wav"):
				addIfPresent("ops/"+e.Name(), filepath.Join(opsDir, e.Name()), "audio/wav", false)
			}
		}
	}
	return out
}

// wavFileWriter streams 16 kHz mono 16-bit signed LE PCM directly to a RIFF/WAVE file.
type wavFileWriter struct {
	mu        sync.Mutex
	path      string
	file      *os.File
	dataBytes uint64
	active    bool
	closed    bool
}

func newWAVFileWriter(path string) (*wavFileWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	hdr := buildWAVHeader(0, audioSampleRateHz, 1, 16)
	if _, err := f.Write(hdr); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return &wavFileWriter{path: path, file: f}, nil
}

func buildWAVHeader(dataBytes uint32, sampleRate, channels, bitsPerSample uint32) []byte {
	hdr := make([]byte, mediaWAVHeaderSize)
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], 36+dataBytes)
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(hdr[20:22], 1)  // PCM format
	binary.LittleEndian.PutUint16(hdr[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(hdr[24:28], sampleRate)
	byteRate := sampleRate * channels * (bitsPerSample / 8)
	binary.LittleEndian.PutUint32(hdr[28:32], byteRate)
	blockAlign := channels * (bitsPerSample / 8)
	binary.LittleEndian.PutUint16(hdr[32:34], uint16(blockAlign))
	binary.LittleEndian.PutUint16(hdr[34:36], uint16(bitsPerSample))
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], dataBytes)
	return hdr
}

func (w *wavFileWriter) SetActive(active bool) {
	w.mu.Lock()
	w.active = active
	w.mu.Unlock()
}

func (w *wavFileWriter) DurationSeconds() float64 {
	w.mu.Lock()
	b := w.dataBytes
	w.mu.Unlock()
	return float64(b) / float64(audioSampleRateHz*2)
}

func (w *wavFileWriter) WritePCM(pcm []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.active || w.closed || w.file == nil || len(pcm) == 0 {
		return
	}
	n, err := w.file.Write(pcm)
	if err == nil && n > 0 {
		w.dataBytes += uint64(n)
	}
}

// Finalize patches the RIFF/data headers and closes the WAV file. If no PCM
// samples were recorded, the empty 44-byte file is removed and fileSize is 0.
func (w *wavFileWriter) Finalize() (fileSize int64, durationSec float64, err error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return 0, 0, nil
	}
	w.closed = true
	w.active = false
	f := w.file
	w.file = nil
	dataBytes := w.dataBytes
	path := w.path
	w.mu.Unlock()

	if f == nil {
		return 0, 0, nil
	}
	if dataBytes == 0 {
		_ = f.Close()
		_ = os.Remove(path)
		return 0, 0, nil
	}
	capped := uint32(math.Min(float64(dataBytes), float64(math.MaxUint32-36)))
	hdr := buildWAVHeader(capped, audioSampleRateHz, 1, 16)
	if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
		_, _ = f.Write(hdr)
	}
	closeErr := f.Close()
	info, statErr := os.Stat(path)
	if statErr != nil {
		return 0, 0, closeErr
	}
	return info.Size(), float64(dataBytes) / float64(audioSampleRateHz*2), closeErr
}

// concatWAVFiles stitches one or more 16 kHz mono 16-bit PCM WAV files into outPath
// and removes the source segment files.
func concatWAVFiles(srcPaths []string, outPath string) (fileSize int64, durationSec float64, err error) {
	defer func() {
		for _, sp := range srcPaths {
			if sp != outPath {
				_ = os.Remove(sp)
			}
		}
	}()
	if len(srcPaths) == 0 {
		return 0, 0, nil
	}
	if len(srcPaths) == 1 {
		if err := os.Rename(srcPaths[0], outPath); err != nil {
			return 0, 0, err
		}
		info, err := os.Stat(outPath)
		if err != nil {
			return 0, 0, err
		}
		dataBytes := info.Size() - mediaWAVHeaderSize
		if dataBytes < 0 {
			dataBytes = 0
		}
		return info.Size(), float64(dataBytes) / float64(audioSampleRateHz*2), nil
	}

	w, err := newWAVFileWriter(outPath)
	if err != nil {
		return 0, 0, err
	}
	w.SetActive(true)
	buf := make([]byte, 32*1024)
	for _, sp := range srcPaths {
		f, openErr := os.Open(sp)
		if openErr != nil {
			continue
		}
		if _, seekErr := f.Seek(mediaWAVHeaderSize, io.SeekStart); seekErr == nil {
			for {
				n, readErr := f.Read(buf)
				if n > 0 {
					w.WritePCM(buf[:n])
				}
				if readErr != nil {
					break
				}
			}
		}
		_ = f.Close()
	}
	return w.Finalize()
}

// videoSegmentProc manages one active ffmpeg video recording segment.
type videoSegmentProc struct {
	segPath    string
	latestPath string
	feedCancel context.CancelFunc
	cancel     context.CancelFunc
	done       chan struct{}
	stdin      io.WriteCloser
	cmd        *exec.Cmd
	httpMode   bool
	errMu      sync.Mutex
	errMsg     string
}

func startVideoSegmentProc(parentCtx context.Context, ctrl *Controller, cameraSource string, fps int, segPath, latestPath string) (*videoSegmentProc, error) {
	trimmed := strings.TrimSpace(cameraSource)
	if strings.HasPrefix(trimmed, "sim://") {
		if ctrl == nil || ctrl.Simulator() == nil {
			return nil, errors.New("sim:// camera requires an attached simulator")
		}
		ffmpegPath, err := findFFmpegBinary()
		if err != nil {
			return nil, fmt.Errorf("ffmpeg is required for video recording: %w", err)
		}
		if fps < mediaMinVideoFPS {
			fps = mediaDefaultVideoFPS
		}
		ctx, cancel := context.WithCancel(parentCtx)
		return startFrameFeedVideoSegment(ctx, cancel, ffmpegPath, fps, segPath, latestPath, func(context.Context) ([]byte, string, error) {
			return ctrl.renderSimCameraSnapshot()
		})
	}
	backend, spec, err := ParseCameraSource(cameraSource)
	if err != nil {
		return nil, err
	}
	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg is required for video recording: %w", err)
	}
	if fps < mediaMinVideoFPS {
		fps = mediaDefaultVideoFPS
	}

	ctx, cancel := context.WithCancel(parentCtx)
	if backend == "http" {
		return startHTTPVideoSegment(ctx, cancel, ffmpegPath, spec, fps, segPath, latestPath)
	}
	return startUSBVideoSegment(ctx, cancel, ffmpegPath, backend, spec, fps, segPath, latestPath)
}

func startUSBVideoSegment(ctx context.Context, cancel context.CancelFunc, ffmpegPath, backend, spec string, fps int, segPath, latestPath string) (*videoSegmentProc, error) {
	inputArgs := []string{"-loglevel", "error", "-f", backend}
	if backend == "avfoundation" {
		inputArgs = append(inputArgs, "-framerate", "30", "-video_size", "1920x1080", "-pixel_format", "uyvy422", "-i", spec)
	} else {
		inputArgs = append(inputArgs, "-i", spec)
	}
	outputArgs := []string{
		"-map", "0:v",
		"-r", fmt.Sprintf("%d", fps),
		"-vf", "scale='min(1920,iw)':-2,pad=ceil(iw/2)*2:ceil(ih/2)*2",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", "20",
		"-pix_fmt", "yuv420p",
		"-movflags", "+frag_keyframe+empty_moov+default_base_moof",
		"-y", segPath,
		"-map", "0:v",
		"-vf", "fps=2,scale='min(1920,iw)':-2",
		"-q:v", "2",
		"-update", "1",
		"-y", latestPath,
	}
	args := append(inputArgs, outputArgs...)
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start ffmpeg video segment: %w", err)
	}
	p := &videoSegmentProc{
		segPath:    segPath,
		latestPath: latestPath,
		cancel:     cancel,
		done:       make(chan struct{}),
		stdin:      stdin,
		cmd:        cmd,
	}
	go func() {
		defer close(p.done)
		waitErr := cmd.Wait()
		if waitErr != nil && ctx.Err() == nil {
			msg := strings.TrimSpace(stderrBuf.String())
			if len(msg) > 256 {
				msg = msg[:256]
			}
			p.errMu.Lock()
			if msg != "" {
				p.errMsg = msg
			} else {
				p.errMsg = waitErr.Error()
			}
			p.errMu.Unlock()
		}
	}()
	return p, nil
}

func startHTTPVideoSegment(ctx context.Context, cancel context.CancelFunc, ffmpegPath, cameraURL string, fps int, segPath, latestPath string) (*videoSegmentProc, error) {
	return startFrameFeedVideoSegment(ctx, cancel, ffmpegPath, fps, segPath, latestPath, func(feedCtx context.Context) ([]byte, string, error) {
		return fetchHTTPVisionImage(feedCtx, cameraURL)
	})
}

func startFrameFeedVideoSegment(ctx context.Context, cancel context.CancelFunc, ffmpegPath string, fps int, segPath, latestPath string, fetchFrame func(context.Context) ([]byte, string, error)) (*videoSegmentProc, error) {
	args := []string{
		"-loglevel", "error",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-framerate", fmt.Sprintf("%d", fps),
		"-i", "pipe:0",
		"-vf", "scale='min(1920,iw)':-2,pad=ceil(iw/2)*2:ceil(ih/2)*2",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", "20",
		"-pix_fmt", "yuv420p",
		"-movflags", "+frag_keyframe+empty_moov+default_base_moof",
		"-y", segPath,
	}
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start ffmpeg http video segment: %w", err)
	}
	feedCtx, feedCancel := context.WithCancel(ctx)
	p := &videoSegmentProc{
		segPath:    segPath,
		latestPath: latestPath,
		feedCancel: feedCancel,
		cancel:     cancel,
		done:       make(chan struct{}),
		stdin:      stdin,
		cmd:        cmd,
		httpMode:   true,
	}
	interval := time.Second / time.Duration(fps)
	if interval < 33*time.Millisecond {
		interval = 33 * time.Millisecond
	}
	go func() {
		defer close(p.done)
		defer feedCancel()
		tick := time.NewTicker(interval)
		defer tick.Stop()
		tmpSnap := latestPath + ".tmp"
		writeFrame := func() {
			data, ct, fetchErr := fetchFrame(feedCtx)
			if fetchErr != nil || len(data) == 0 || ct != "image/jpeg" {
				return
			}
			if os.WriteFile(tmpSnap, data, 0600) == nil {
				_ = os.Rename(tmpSnap, latestPath)
			}
			_, _ = stdin.Write(data)
		}
		writeFrame()
	loop:
		for {
			select {
			case <-feedCtx.Done():
				break loop
			case <-tick.C:
				writeFrame()
			}
		}
		_ = stdin.Close()
		_ = os.Remove(tmpSnap)
		waitErr := cmd.Wait()
		if waitErr != nil && ctx.Err() == nil {
			msg := strings.TrimSpace(stderrBuf.String())
			if len(msg) > 256 {
				msg = msg[:256]
			}
			p.errMu.Lock()
			if msg != "" {
				p.errMsg = msg
			} else {
				p.errMsg = waitErr.Error()
			}
			p.errMu.Unlock()
		}
	}()
	return p, nil
}

func (p *videoSegmentProc) Stop() {
	if p == nil {
		return
	}
	if p.httpMode {
		if p.feedCancel != nil {
			p.feedCancel()
		}
	} else {
		if p.stdin != nil {
			_, _ = io.WriteString(p.stdin, "q\n")
			_ = p.stdin.Close()
		}
	}
	select {
	case <-p.done:
		return
	case <-time.After(mediaFFmpegStopTimeout):
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(os.Interrupt)
	}
	select {
	case <-p.done:
		return
	case <-time.After(1500 * time.Millisecond):
	}
	p.cancel()
	<-p.done
}

type recordedSegmentRun struct {
	seg        MediaSegment
	opKey      string
	pauseEpoch int
	videoPath  string
	audioPath  string
}

type activeMediaSession struct {
	jobID            string
	jobName          string
	jobDir           string
	latestSnapPath   string
	policy           MediaRecordingPolicy
	cameraSource     string
	audioSource      string
	autoStartedAudio bool
	ops              []workspace.OperationRange

	teleCh     chan TelemetrySample
	finishCh   chan struct{}
	finishOnce sync.Once
	onDone     func(*FlightMedia)
	aborted    bool
	stopWG     sync.WaitGroup

	recording        bool
	paused           bool
	spindleIdleSince time.Time
	videoProc        *videoSegmentProc
	curWAV           *wavFileWriter
	curVideoPath     string
	curAudioPath     string
	curOpKey         string
	seenLineNum      bool
	lastOpKey        string
	lastOpName       string
	pauseEpoch       int

	runs          []recordedSegmentRun
	curSeg        *MediaSegment
	accumVideoSec float64
	accumAudioSec float64
	warnings      []string
}

func (s *activeMediaSession) resolveOperation(lineNum, activeTool int) (opKey, opName string) {
	if lineNum > 0 && len(s.ops) > 0 {
		for i, op := range s.ops {
			if lineNum >= op.StartLine && lineNum <= op.EndLine {
				return fmt.Sprintf("op%02d:%s", i+1, op.Name), op.Name
			}
		}
	}
	if lineNum <= 0 && len(s.ops) > 0 {
		if !s.seenLineNum {
			return fmt.Sprintf("op%02d:%s", 1, s.ops[0].Name), s.ops[0].Name
		}
		if s.lastOpKey != "" && s.lastOpName != "" {
			return s.lastOpKey, s.lastOpName
		}
		return fmt.Sprintf("op%02d:%s", 1, s.ops[0].Name), s.ops[0].Name
	}
	if activeTool > 0 {
		name := fmt.Sprintf("Tool_T%d", activeTool)
		return fmt.Sprintf("tool:%d", activeTool), name
	}
	return "op01:Program", "Program"
}

type mediaRecorder struct {
	ctrl         *Controller
	mu           sync.Mutex
	policyLoaded bool
	policy       MediaRecordingPolicy
	active       *activeMediaSession
	closed       bool
	bgWG         sync.WaitGroup
}

func newMediaRecorder(c *Controller) *mediaRecorder {
	return &mediaRecorder{
		ctrl:   c,
		policy: DefaultMediaRecordingPolicy(),
	}
}

func (mr *mediaRecorder) bgCtx() context.Context {
	if mr.ctrl != nil && mr.ctrl.ctx != nil {
		return mr.ctrl.ctx
	}
	return context.Background()
}

func (mr *mediaRecorder) waitBackground() {
	mr.bgWG.Wait()
}

func (mr *mediaRecorder) setCachedPolicy(p MediaRecordingPolicy) {
	mr.mu.Lock()
	mr.policy = p
	mr.policyLoaded = true
	mr.mu.Unlock()
}

func (mr *mediaRecorder) effectivePolicy() MediaRecordingPolicy {
	mr.mu.Lock()
	loaded := mr.policyLoaded
	p := mr.policy
	mr.mu.Unlock()
	if loaded {
		return p
	}
	if mr.ctrl != nil {
		if loadedPol, err := mr.ctrl.MediaRecordingPolicy(); err == nil {
			return loadedPol
		}
	}
	return DefaultMediaRecordingPolicy()
}

func (mr *mediaRecorder) status(pol MediaRecordingPolicy) MediaRecorderStatus {
	mr.mu.Lock()
	defer mr.mu.Unlock()
	camConfigured := mr.ctrl != nil && strings.TrimSpace(mr.ctrl.cfg.CameraSource) != ""
	audConfigured := mr.ctrl != nil && mr.ctrl.audio != nil && (mr.ctrl.audio.configuredSource() != "" || mr.ctrl.audio.isRunning())
	st := MediaRecorderStatus{
		Policy:           pol,
		CameraConfigured: camConfigured,
		AudioConfigured:  audConfigured,
		MediaDir:         mr.ctrl.mediaBaseDir(),
	}
	if mr.active != nil {
		st.ActiveJobID = mr.active.jobID
		st.Recording = mr.active.recording
		st.Paused = mr.active.paused
		st.VideoActive = mr.active.videoProc != nil
		st.AudioActive = mr.active.curWAV != nil && mr.active.recording
		st.SegmentCount = len(mr.active.runs)
		if mr.active.curSeg != nil {
			st.SegmentCount++
			st.CurrentOperation = mr.active.curSeg.OperationName
		}
	}
	return st
}

func (mr *mediaRecorder) liveSnapshot() ([]byte, string, bool) {
	mr.mu.Lock()
	var snapPath string
	if mr.active != nil && mr.active.videoProc != nil {
		snapPath = mr.active.latestSnapPath
	}
	mr.mu.Unlock()
	if snapPath == "" {
		return nil, "", false
	}
	info, err := os.Stat(snapPath)
	if err != nil || info.IsDir() || info.Size() < 100 || time.Since(info.ModTime()) > mediaLiveSnapshotMaxAge {
		return nil, "", false
	}
	data, err := os.ReadFile(snapPath)
	if err != nil || len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, "", false
	}
	return data, "image/jpeg", true
}

func (mr *mediaRecorder) onJobBegin(jobID, jobName, programSHA256 string) {
	if !validMediaJobID(jobID) {
		return
	}
	baseDir := mr.ctrl.mediaBaseDir()
	if baseDir == "" {
		return
	}
	pol := mr.effectivePolicy()
	if !pol.Enabled || (!pol.RecordVideo && !pol.RecordAudio) {
		return
	}

	camSrc := strings.TrimSpace(mr.ctrl.cfg.CameraSource)
	if !pol.RecordVideo {
		camSrc = ""
	}
	var audSrc string
	if pol.RecordAudio && mr.ctrl.audio != nil {
		audSrc = strings.TrimSpace(mr.ctrl.audio.configuredSource())
	}
	if camSrc == "" && audSrc == "" {
		return
	}

	jobDir := filepath.Join(baseDir, jobID)
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		return
	}

	var ops []workspace.OperationRange
	if programSHA256 != "" {
		if progBytes, err := mr.ctrl.ProgramBlobBySHA256(programSHA256); err == nil && len(progBytes) > 0 {
			ops = workspace.ParseGCodeOperations(progBytes)
		}
	}

	sess := &activeMediaSession{
		jobID:          jobID,
		jobName:        jobName,
		jobDir:         jobDir,
		latestSnapPath: filepath.Join(jobDir, "latest.jpg"),
		policy:         pol,
		cameraSource:   camSrc,
		audioSource:    audSrc,
		ops:            ops,
		teleCh:         make(chan TelemetrySample, 64),
		finishCh:       make(chan struct{}),
		paused:         pol.SpindleActiveOnly,
	}

	if audSrc != "" && mr.ctrl.audio != nil {
		if !mr.ctrl.audio.isRunning() {
			parentCtx := mr.ctrl.ctx
			if parentCtx == nil {
				parentCtx = context.Background()
			}
			if _, err := mr.ctrl.StartAudio(parentCtx, AudioConfig{Input: audSrc}, true); err == nil {
				sess.autoStartedAudio = true
			} else {
				sess.warnings = append(sess.warnings, "audio auto-start failed: "+err.Error())
			}
		}
	}

	mr.mu.Lock()
	if mr.closed {
		mr.mu.Unlock()
		return
	}
	prev := mr.active
	if prev != nil {
		prev.aborted = true
		prev.finishOnce.Do(func() { close(prev.finishCh) })
	}
	mr.active = sess
	mr.bgWG.Add(1)
	mr.mu.Unlock()

	go mr.runSessionWorker(sess)
}

func spindleActiveForMedia(s TelemetrySample) bool {
	if s.State != "Run" {
		return false
	}
	if s.SpindlePWM != nil && finite(*s.SpindlePWM) && *s.SpindlePWM <= 0.02 {
		return false
	}
	return s.SpindleRPM >= mediaSpindleActiveMinRPM
}

// onTelemetry enqueues a telemetry snapshot onto the active session's buffered
// channel without ever blocking RecordTelemetrySample or runJob. When the
// buffer is full, the oldest queued snapshot is dropped so live control loops
// never stall behind ffmpeg I/O.
func (mr *mediaRecorder) onTelemetry(sample TelemetrySample) {
	mr.mu.Lock()
	if mr.closed || mr.active == nil {
		mr.mu.Unlock()
		return
	}
	sess := mr.active
	mr.mu.Unlock()

	cp := cloneTelemetrySample(sample)
	for {
		select {
		case sess.teleCh <- cp:
			return
		default:
			select {
			case <-sess.teleCh:
			default:
			}
		}
	}
}

func (mr *mediaRecorder) stopDetachedAsync(sess *activeMediaSession, proc *videoSegmentProc, wav *wavFileWriter) {
	if proc == nil && wav == nil {
		return
	}
	sess.stopWG.Add(1)
	mr.bgWG.Add(1)
	go func() {
		defer mr.bgWG.Done()
		defer sess.stopWG.Done()
		stopDetachedMedia(proc, wav)
	}()
}

func (mr *mediaRecorder) runSessionWorker(sess *activeMediaSession) {
	defer mr.bgWG.Done()

	if !sess.policy.SpindleActiveOnly {
		mr.mu.Lock()
		if !mr.closed && !sess.aborted && !sess.recording {
			opKey, opName := sess.resolveOperation(0, 0)
			mr.startSegmentLocked(sess, time.Now().UTC(), 0, 0, opKey, opName)
		}
		mr.mu.Unlock()
	}

	for {
		select {
		case sample := <-sess.teleCh:
			mr.processTelemetrySample(sess, sample)
		case <-sess.finishCh:
			mr.mu.Lock()
			aborted := sess.aborted
			mr.mu.Unlock()
			if !aborted {
			drain:
				for {
					select {
					case sample := <-sess.teleCh:
						mr.processTelemetrySample(sess, sample)
					default:
						break drain
					}
				}
			}
			mr.finalizeSession(sess)
			return
		}
	}
}

func (mr *mediaRecorder) processTelemetrySample(sess *activeMediaSession, sample TelemetrySample) {
	at := sample.At
	if at.IsZero() {
		at = time.Now().UTC()
	}

	mr.mu.Lock()
	if sess.aborted {
		mr.mu.Unlock()
		return
	}
	opKey, opName := sess.resolveOperation(sample.LineNumber, sample.ActiveTool)
	if sample.LineNumber > 0 {
		sess.seenLineNum = true
		sess.lastOpKey = opKey
		sess.lastOpName = opName
	}

	// Always finalize/close the active segment cleanly on State == "Tool" waits
	// (even when SpindleActiveOnly is false) so segment wall-clock timestamps
	// never accumulate multi-minute manual tool-change drift.
	if sample.State == "Tool" {
		if !sess.recording {
			mr.mu.Unlock()
			return
		}
		oldProc, oldWAV := mr.detachSegmentLocked(sess, at, true)
		mr.mu.Unlock()
		mr.stopDetachedAsync(sess, oldProc, oldWAV)
		return
	}

	if !sess.policy.SpindleActiveOnly {
		if !sess.recording {
			if sample.State == "Run" {
				mr.mu.Unlock()
				sess.stopWG.Wait()
				mr.mu.Lock()
				if !sess.aborted && !sess.recording {
					mr.startSegmentLocked(sess, at, sample.ActiveTool, sample.LineNumber, opKey, opName)
				}
				mr.mu.Unlock()
				return
			}
			mr.mu.Unlock()
			return
		}
		if sess.policy.SplitByOperation && sample.LineNumber > 0 && opKey != sess.curOpKey {
			oldProc, oldWAV := mr.detachSegmentLocked(sess, at, false)
			mr.mu.Unlock()
			stopDetachedMedia(oldProc, oldWAV)
			sess.stopWG.Wait()
			mr.mu.Lock()
			if !sess.aborted && !sess.recording {
				mr.startSegmentLocked(sess, at, sample.ActiveTool, sample.LineNumber, opKey, opName)
			}
			mr.mu.Unlock()
			return
		}
		if sess.curSeg != nil {
			if sample.LineNumber > 0 {
				sess.curSeg.EndLine = sample.LineNumber
			}
			if sample.ActiveTool > 0 && sess.curSeg.ActiveTool == 0 {
				sess.curSeg.ActiveTool = sample.ActiveTool
			}
		}
		mr.mu.Unlock()
		return
	}

	activeNow := spindleActiveForMedia(sample)
	if activeNow {
		sess.spindleIdleSince = time.Time{}
		if !sess.recording {
			mr.mu.Unlock()
			sess.stopWG.Wait()
			mr.mu.Lock()
			if !sess.aborted && !sess.recording {
				mr.startSegmentLocked(sess, at, sample.ActiveTool, sample.LineNumber, opKey, opName)
			}
			mr.mu.Unlock()
			return
		}
		if sess.policy.SplitByOperation && sample.LineNumber > 0 && opKey != sess.curOpKey {
			oldProc, oldWAV := mr.detachSegmentLocked(sess, at, false)
			mr.mu.Unlock()
			stopDetachedMedia(oldProc, oldWAV)
			sess.stopWG.Wait()
			mr.mu.Lock()
			if !sess.aborted && !sess.recording {
				mr.startSegmentLocked(sess, at, sample.ActiveTool, sample.LineNumber, opKey, opName)
			}
			mr.mu.Unlock()
			return
		}
		if sess.curSeg != nil {
			if sample.LineNumber > 0 {
				sess.curSeg.EndLine = sample.LineNumber
			}
			if sample.ActiveTool > 0 && sess.curSeg.ActiveTool == 0 {
				sess.curSeg.ActiveTool = sample.ActiveTool
			}
		}
		mr.mu.Unlock()
		return
	}

	// Spindle is inactive or machine is paused/holding/changing tools.
	if !sess.recording {
		mr.mu.Unlock()
		return
	}
	immediatePause := sample.State != "Run"
	if !immediatePause {
		if sess.spindleIdleSince.IsZero() {
			sess.spindleIdleSince = at
			mr.mu.Unlock()
			return
		}
		if at.Sub(sess.spindleIdleSince) < mediaSpindleOffGrace {
			mr.mu.Unlock()
			return
		}
	}
	oldProc, oldWAV := mr.detachSegmentLocked(sess, at, true)
	mr.mu.Unlock()
	mr.stopDetachedAsync(sess, oldProc, oldWAV)
}

func stopDetachedMedia(proc *videoSegmentProc, wav *wavFileWriter) {
	if proc != nil {
		proc.Stop()
	}
	if wav != nil {
		_, _, _ = wav.Finalize()
	}
}

func (mr *mediaRecorder) pauseJob(jobID, _ string) {
	mr.mu.Lock()
	sess := mr.active
	if sess == nil || (jobID != "" && sess.jobID != jobID) || !sess.recording {
		mr.mu.Unlock()
		return
	}
	oldProc, oldWAV := mr.detachSegmentLocked(sess, time.Now().UTC(), true)
	mr.mu.Unlock()
	mr.stopDetachedAsync(sess, oldProc, oldWAV)
}

func (mr *mediaRecorder) startSegmentLocked(sess *activeMediaSession, at time.Time, toolNum, lineNum int, opKey, opName string) {
	if sess.recording {
		return
	}
	segIdx := len(sess.runs)
	seg := &MediaSegment{
		Index:          segIdx,
		OperationName:  opName,
		StartedAt:      at,
		ActiveTool:     toolNum,
		StartLine:      lineNum,
		EndLine:        lineNum,
		VideoOffsetSec: math.Round(sess.accumVideoSec*100) / 100,
		AudioOffsetSec: math.Round(sess.accumAudioSec*100) / 100,
	}

	sess.curVideoPath = ""
	sess.curAudioPath = ""
	sess.curOpKey = opKey

	if sess.audioSource != "" && mr.ctrl.audio != nil {
		wavPath := filepath.Join(sess.jobDir, fmt.Sprintf("seg_%03d.wav", segIdx))
		if w, err := newWAVFileWriter(wavPath); err == nil {
			w.SetActive(true)
			sess.curWAV = w
			sess.curAudioPath = wavPath
			mr.ctrl.audio.setPCMSink(w.WritePCM)
		} else {
			sess.warnings = append(sess.warnings, "wav segment init failed: "+err.Error())
		}
	}

	if sess.cameraSource != "" {
		segPath := filepath.Join(sess.jobDir, fmt.Sprintf("seg_%03d.mp4", segIdx))
		parentCtx := mr.bgCtx()
		proc, err := startVideoSegmentProc(parentCtx, mr.ctrl, sess.cameraSource, sess.policy.VideoFPS, segPath, sess.latestSnapPath)
		if err != nil {
			sess.warnings = append(sess.warnings, "video segment start failed: "+err.Error())
		} else {
			sess.videoProc = proc
			sess.curVideoPath = segPath
		}
	}

	sess.curSeg = seg
	sess.recording = true
	sess.paused = false
}

func (mr *mediaRecorder) detachSegmentLocked(sess *activeMediaSession, at time.Time, bumpPauseEpoch bool) (*videoSegmentProc, *wavFileWriter) {
	if !sess.recording {
		return nil, nil
	}
	sess.recording = false
	sess.paused = true
	if mr.ctrl.audio != nil {
		mr.ctrl.audio.setPCMSink(nil)
	}
	wav := sess.curWAV
	sess.curWAV = nil
	if wav != nil {
		wav.SetActive(false)
		sess.accumAudioSec += wav.DurationSeconds()
	}
	proc := sess.videoProc
	sess.videoProc = nil

	if sess.curSeg != nil {
		seg := *sess.curSeg
		if at.Before(seg.StartedAt) {
			at = seg.StartedAt
		}
		seg.EndedAt = at
		dur := at.Sub(seg.StartedAt).Seconds()
		if dur < 0 {
			dur = 0
		}
		seg.DurationSec = math.Round(dur*100) / 100
		if proc != nil {
			sess.accumVideoSec += dur
		}
		sess.runs = append(sess.runs, recordedSegmentRun{
			seg:        seg,
			opKey:      sess.curOpKey,
			pauseEpoch: sess.pauseEpoch,
			videoPath:  sess.curVideoPath,
			audioPath:  sess.curAudioPath,
		})
		sess.curSeg = nil
	}
	if bumpPauseEpoch {
		sess.pauseEpoch++
	}
	sess.curVideoPath = ""
	sess.curAudioPath = ""
	return proc, wav
}

// onJobFinishAsync detaches the active recording session immediately and
// signals its background worker to finish stopping, stitching, and muxing
// without blocking FinishFlightRecording or runJob.
func (mr *mediaRecorder) onJobFinishAsync(jobID string, onDone func(*FlightMedia)) {
	mr.mu.Lock()
	sess := mr.active
	if sess == nil || (jobID != "" && sess.jobID != jobID) {
		mr.mu.Unlock()
		return
	}
	mr.active = nil
	sess.onDone = onDone
	mr.mu.Unlock()
	sess.finishOnce.Do(func() { close(sess.finishCh) })
}

func (mr *mediaRecorder) finalizeSession(sess *activeMediaSession) {
	mr.mu.Lock()
	aborted := sess.aborted
	onDone := sess.onDone
	proc, wav := mr.detachSegmentLocked(sess, time.Now().UTC(), false)
	otherActive := mr.active != nil
	runs := append([]recordedSegmentRun(nil), sess.runs...)
	warnings := append([]string(nil), sess.warnings...)
	accumVideoSec := sess.accumVideoSec
	mr.mu.Unlock()

	stopDetachedMedia(proc, wav)
	sess.stopWG.Wait()

	if mr.ctrl.audio != nil && !otherActive {
		mr.ctrl.audio.setPCMSink(nil)
		if sess.autoStartedAudio {
			_ = mr.ctrl.StopAudio()
		}
	}
	_ = os.Remove(sess.latestSnapPath)

	if aborted {
		return
	}

	media := &FlightMedia{
		SpindleActiveOnly: sess.policy.SpindleActiveOnly,
		Warnings:          warnings,
	}

	// Group contiguous runs sharing the same operation and pause epoch.
	// Runs separated by a Tool wait / pause (or >2 s wall-clock gap) stay
	// separate segments so every segment's StartedAt..EndedAt matches its
	// actual recorded audio/video duration with zero drift.
	type opGroup struct {
		groupKey   string
		opKey      string
		opName     string
		startedAt  time.Time
		endedAt    time.Time
		activeTool int
		startLine  int
		endLine    int
		durSec     float64
		videoPaths []string
		audioPaths []string
	}
	var groups []*opGroup
	groupIdxByKey := map[string]int{}
	for _, r := range runs {
		var validVid, validAud string
		if r.videoPath != "" {
			if info, err := os.Stat(r.videoPath); err == nil && info.Size() > 256 {
				validVid = r.videoPath
			} else {
				_ = os.Remove(r.videoPath)
			}
		}
		if r.audioPath != "" {
			if info, err := os.Stat(r.audioPath); err == nil && info.Size() > mediaWAVHeaderSize {
				validAud = r.audioPath
			} else {
				_ = os.Remove(r.audioPath)
			}
		}

		gKey := fmt.Sprintf("%s#%d", r.opKey, r.pauseEpoch)
		idx, ok := groupIdxByKey[gKey]
		if ok && r.seg.StartedAt.Sub(groups[idx].endedAt) > 2*time.Second {
			ok = false
		}
		if !ok {
			idx = len(groups)
			groupIdxByKey[gKey] = idx
			groups = append(groups, &opGroup{
				groupKey:   gKey,
				opKey:      r.opKey,
				opName:     r.seg.OperationName,
				startedAt:  r.seg.StartedAt,
				endedAt:    r.seg.EndedAt,
				activeTool: r.seg.ActiveTool,
				startLine:  r.seg.StartLine,
				endLine:    r.seg.EndLine,
			})
		}
		g := groups[idx]
		if r.seg.EndedAt.After(g.endedAt) {
			g.endedAt = r.seg.EndedAt
		}
		if g.startLine == 0 || (r.seg.StartLine > 0 && r.seg.StartLine < g.startLine) {
			g.startLine = r.seg.StartLine
		}
		if r.seg.EndLine > g.endLine {
			g.endLine = r.seg.EndLine
		}
		if g.activeTool == 0 && r.seg.ActiveTool > 0 {
			g.activeTool = r.seg.ActiveTool
		}
		g.durSec += r.seg.DurationSec
		if validVid != "" {
			g.videoPaths = append(g.videoPaths, validVid)
		}
		if validAud != "" {
			g.audioPaths = append(g.audioPaths, validAud)
		}
	}

	splitMultiOp := sess.policy.SplitByOperation && len(groups) > 1
	media.SplitByOperation = splitMultiOp
	workCtx := mr.bgCtx()

	if splitMultiOp {
		opsDir := filepath.Join(sess.jobDir, "ops")
		_ = os.MkdirAll(opsDir, 0700)
		var totalVidBytes, totalAudBytes int64
		var totalVidDur, totalAudDur float64
		for i, g := range groups {
			slug := sanitizeOpSlug(g.opName)
			seg := MediaSegment{
				Index:         i,
				OperationName: g.opName,
				StartedAt:     g.startedAt,
				EndedAt:       g.endedAt,
				ActiveTool:    g.activeTool,
				StartLine:     g.startLine,
				EndLine:       g.endLine,
				DurationSec:   math.Round(g.durSec*100) / 100,
			}
			var absVid, absAud string
			if len(g.videoPaths) > 0 {
				relVid := fmt.Sprintf("ops/%02d_%s.mp4", i+1, slug)
				absVid = filepath.Join(sess.jobDir, filepath.FromSlash(relVid))
				if err := stitchVideoSegmentsCtx(workCtx, g.videoPaths, absVid); err != nil {
					media.Warnings = append(media.Warnings, fmt.Sprintf("op %s video stitch: %v", g.opName, err))
					absVid = ""
				} else if info, err := os.Stat(absVid); err == nil && info.Size() > 0 {
					seg.VideoFile = relVid
					seg.VideoBytes = info.Size()
					if media.VideoFile == "" {
						media.VideoFile = relVid
					}
				}
			}
			if len(g.audioPaths) > 0 {
				relAud := fmt.Sprintf("ops/%02d_%s.wav", i+1, slug)
				absAud = filepath.Join(sess.jobDir, filepath.FromSlash(relAud))
				if sz, dur, err := concatWAVFiles(g.audioPaths, absAud); err != nil {
					media.Warnings = append(media.Warnings, fmt.Sprintf("op %s wav concat: %v", g.opName, err))
					absAud = ""
				} else if sz > mediaWAVHeaderSize {
					seg.AudioFile = relAud
					seg.AudioBytes = sz
					totalAudBytes += sz
					totalAudDur += dur
					if media.AudioFile == "" {
						media.AudioFile = relAud
					}
				} else {
					absAud = ""
				}
			}
			// Mux microphone audio directly into the MP4 while preserving lossless WAV for raw FFT analysis.
			if absVid != "" && absAud != "" {
				if err := muxAudioIntoMP4Ctx(workCtx, absVid, absAud); err != nil {
					media.Warnings = append(media.Warnings, fmt.Sprintf("op %s audio mux: %v", g.opName, err))
				} else if info, err := os.Stat(absVid); err == nil && info.Size() > 0 {
					seg.VideoBytes = info.Size()
					media.VideoHasAudio = true
				}
			}
			if seg.VideoBytes > 0 {
				totalVidBytes += seg.VideoBytes
				totalVidDur += g.durSec
			}
			media.Segments = append(media.Segments, seg)
		}
		if totalVidBytes > 0 {
			media.VideoBytes = totalVidBytes
			media.VideoDurationSec = math.Round(totalVidDur*100) / 100
			media.VideoFPS = sess.policy.VideoFPS
		}
		if totalAudBytes > 0 {
			media.AudioBytes = totalAudBytes
			media.AudioDurationSec = math.Round(totalAudDur*100) / 100
			media.AudioSampleRateHz = audioSampleRateHz
		}
	} else {
		// Single-op or unified recording: stitch all active-spindle segments into video.mp4 & audio.wav.
		var allVidPaths, allAudPaths []string
		for _, g := range groups {
			allVidPaths = append(allVidPaths, g.videoPaths...)
			allAudPaths = append(allAudPaths, g.audioPaths...)
		}
		for _, r := range runs {
			media.Segments = append(media.Segments, r.seg)
		}
		var outVid, outAud string
		if len(allVidPaths) > 0 {
			outVid = filepath.Join(sess.jobDir, "video.mp4")
			if err := stitchVideoSegmentsCtx(workCtx, allVidPaths, outVid); err != nil {
				media.Warnings = append(media.Warnings, "video stitch: "+err.Error())
				outVid = ""
			} else if info, err := os.Stat(outVid); err == nil && info.Size() > 0 {
				media.VideoFile = "video.mp4"
				media.VideoBytes = info.Size()
				media.VideoDurationSec = math.Round(accumVideoSec*100) / 100
				media.VideoFPS = sess.policy.VideoFPS
			}
		}
		if len(allAudPaths) > 0 {
			outAud = filepath.Join(sess.jobDir, "audio.wav")
			if sz, dur, err := concatWAVFiles(allAudPaths, outAud); err != nil {
				media.Warnings = append(media.Warnings, "wav concat: "+err.Error())
				outAud = ""
			} else if sz > mediaWAVHeaderSize {
				media.AudioFile = "audio.wav"
				media.AudioBytes = sz
				media.AudioDurationSec = math.Round(dur*100) / 100
				media.AudioSampleRateHz = audioSampleRateHz
			} else {
				outAud = ""
			}
		}
		if outVid != "" && outAud != "" {
			if err := muxAudioIntoMP4Ctx(workCtx, outVid, outAud); err != nil {
				media.Warnings = append(media.Warnings, "audio mux: "+err.Error())
			} else if info, err := os.Stat(outVid); err == nil && info.Size() > 0 {
				media.VideoBytes = info.Size()
				media.VideoHasAudio = true
			}
		}
	}

	if media.VideoBytes == 0 && media.AudioBytes == 0 {
		_ = os.RemoveAll(sess.jobDir)
		if len(media.Warnings) == 0 && len(media.Segments) == 0 {
			if onDone != nil {
				onDone(nil)
			}
			return
		}
		if onDone != nil {
			onDone(media)
		}
		return
	}

	pruneOldMediaDirs(mr.ctrl.mediaBaseDir(), sess.policy.MaxStorageMB, sess.jobID)
	if onDone != nil {
		onDone(media)
	}
}

func stitchVideoSegments(segPaths []string, outPath string) error {
	return stitchVideoSegmentsCtx(context.Background(), segPaths, outPath)
}

func stitchVideoSegmentsCtx(parentCtx context.Context, segPaths []string, outPath string) error {
	defer func() {
		for _, sp := range segPaths {
			if sp != outPath {
				_ = os.Remove(sp)
			}
		}
	}()

	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		if len(segPaths) == 1 {
			return os.Rename(segPaths[0], outPath)
		}
		return err
	}

	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	defer cancel()

	if len(segPaths) == 1 {
		cmd := exec.CommandContext(ctx, ffmpegPath,
			"-nostdin", "-loglevel", "error",
			"-i", segPaths[0],
			"-c", "copy",
			"-movflags", "+faststart",
			"-y", outPath,
		)
		if err := cmd.Run(); err != nil {
			return os.Rename(segPaths[0], outPath)
		}
		return nil
	}

	concatList := filepath.Join(filepath.Dir(segPaths[0]), "concat.txt")
	var b strings.Builder
	for _, sp := range segPaths {
		fmt.Fprintf(&b, "file '%s'\n", filepath.Base(sp))
	}
	if err := os.WriteFile(concatList, []byte(b.String()), 0600); err != nil {
		return err
	}
	defer os.Remove(concatList)

	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-nostdin", "-loglevel", "error",
		"-f", "concat", "-safe", "0",
		"-i", concatList,
		"-c", "copy",
		"-movflags", "+faststart",
		"-y", outPath,
	)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// muxAudioIntoMP4 copies the H.264 video stream without re-encoding and muxes
// the recorded microphone WAV as an AAC audio track with +faststart.
func muxAudioIntoMP4(videoPath, wavPath string) error {
	return muxAudioIntoMP4Ctx(context.Background(), videoPath, wavPath)
}

func muxAudioIntoMP4Ctx(parentCtx context.Context, videoPath, wavPath string) error {
	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		return err
	}
	tmpPath := videoPath + ".mux.mp4"
	defer os.Remove(tmpPath)

	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-nostdin", "-loglevel", "error",
		"-i", videoPath,
		"-i", wavPath,
		"-map", "0:v:0",
		"-map", "1:a:0",
		"-c:v", "copy",
		"-c:a", "aac",
		"-b:a", "128k",
		"-movflags", "+faststart",
		"-y", tmpPath,
	)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	info, err := os.Stat(tmpPath)
	if err != nil || info.Size() < 256 {
		return errors.New("muxed mp4 output was empty")
	}
	return os.Rename(tmpPath, videoPath)
}

func pruneOldMediaDirs(baseDir string, maxStorageMB int, keepJobID string) {
	if baseDir == "" || maxStorageMB <= 0 {
		return
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	type dirInfo struct {
		name    string
		path    string
		size    int64
		modTime time.Time
	}
	var dirs []dirInfo
	var totalBytes int64
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(baseDir, e.Name())
		var sz int64
		var latest time.Time
		_ = filepath.WalkDir(p, func(_ string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			if fi, fiErr := d.Info(); fiErr == nil {
				sz += fi.Size()
				if fi.ModTime().After(latest) {
					latest = fi.ModTime()
				}
			}
			return nil
		})
		if latest.IsZero() {
			if fi, fiErr := e.Info(); fiErr == nil {
				latest = fi.ModTime()
			}
		}
		dirs = append(dirs, dirInfo{name: e.Name(), path: p, size: sz, modTime: latest})
		totalBytes += sz
	}

	limitBytes := int64(maxStorageMB) * 1024 * 1024
	if totalBytes <= limitBytes {
		return
	}
	slices.SortFunc(dirs, func(a, b dirInfo) int {
		if a.modTime.Before(b.modTime) {
			return -1
		}
		if a.modTime.After(b.modTime) {
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	for _, d := range dirs {
		if totalBytes <= limitBytes {
			break
		}
		if d.name == keepJobID {
			continue
		}
		if os.RemoveAll(d.path) == nil {
			totalBytes -= d.size
		}
	}
}

func (mr *mediaRecorder) close() {
	mr.mu.Lock()
	mr.closed = true
	sess := mr.active
	if sess != nil {
		sess.aborted = true
		mr.active = nil
	}
	mr.mu.Unlock()
	if sess != nil {
		sess.finishOnce.Do(func() { close(sess.finishCh) })
	}
	mr.bgWG.Wait()
}
