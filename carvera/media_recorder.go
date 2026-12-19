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
	mediaPolicySettingKey           = "media_recording_policy"
	mediaDefaultVideoFPS            = 12
	mediaMinVideoFPS                = 1
	mediaMaxVideoFPS                = 30
	mediaDefaultVideoCRF            = 26
	mediaMinVideoCRF                = 16
	mediaMaxVideoCRF                = 35
	mediaDefaultVideoMaxBitrateKbps = 2500
	mediaMinVideoMaxBitrateKbps     = 250
	mediaMaxVideoMaxBitrateKbps     = 20000
	mediaDefaultMaxStorageMB        = 10240 // 10 GiB
	mediaMinStorageMB               = 100
	mediaMaxStorageMB               = 512000 // 500 GiB
	mediaSpindleActiveMinRPM        = 300.0
	mediaSpindleOffGrace            = 4 * time.Second
	mediaLiveSnapshotMaxAge         = 5 * time.Second
	mediaLiveSnapshotRotationMaxAge = 15 * time.Second
	mediaSnapshotCacheTTL           = 1500 * time.Millisecond
	mediaUSBReopenSettleDelay       = 200 * time.Millisecond
	mediaUSBStartupVerifyTimeout    = 1500 * time.Millisecond
	mediaFFmpegStopTimeout          = 4 * time.Second
	mediaWAVHeaderSize              = 44
)

// ErrMediaNotFound is returned when no recorded video or audio exists for a job.
var ErrMediaNotFound = errors.New("flight media not found")

// MediaRecordingPolicy configures automatic per-job webcam MP4 and microphone WAV capture.
type MediaRecordingPolicy struct {
	Enabled            bool      `json:"enabled"`
	RecordVideo        bool      `json:"record_video"`
	RecordAudio        bool      `json:"record_audio"`
	SpindleActiveOnly  bool      `json:"spindle_active_only"`
	SplitByOperation   bool      `json:"split_by_operation"`
	VideoFPS           int       `json:"video_fps"`
	VideoCRF           int       `json:"video_crf,omitempty"`
	VideoMaxBitrateKbps int      `json:"video_max_bitrate_kbps,omitempty"`
	MaxStorageMB       int       `json:"max_storage_mb"`
	UpdatedAt          time.Time `json:"updated_at,omitempty"`
}

// DefaultMediaRecordingPolicy returns the default spindle-gated, op-split
// 1080p@12fps (CRF 26, 2500 kbps cap) + 16kHz WAV policy.
func DefaultMediaRecordingPolicy() MediaRecordingPolicy {
	return MediaRecordingPolicy{
		Enabled:             true,
		RecordVideo:         true,
		RecordAudio:         true,
		SpindleActiveOnly:   true,
		SplitByOperation:    true,
		VideoFPS:            mediaDefaultVideoFPS,
		VideoCRF:            mediaDefaultVideoCRF,
		VideoMaxBitrateKbps: mediaDefaultVideoMaxBitrateKbps,
		MaxStorageMB:        mediaDefaultMaxStorageMB,
	}
}

func normalizeMediaRecordingPolicy(p MediaRecordingPolicy) MediaRecordingPolicy {
	if p.VideoFPS < mediaMinVideoFPS || p.VideoFPS > mediaMaxVideoFPS {
		p.VideoFPS = mediaDefaultVideoFPS
	}
	if p.VideoCRF < mediaMinVideoCRF || p.VideoCRF > mediaMaxVideoCRF {
		p.VideoCRF = mediaDefaultVideoCRF
	}
	if p.VideoMaxBitrateKbps < mediaMinVideoMaxBitrateKbps || p.VideoMaxBitrateKbps > mediaMaxVideoMaxBitrateKbps {
		p.VideoMaxBitrateKbps = mediaDefaultVideoMaxBitrateKbps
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

// FlightTimelapse describes one telemetry-synced timelapse MP4 generated from
// a flight recording's recorded video segments.
type FlightTimelapse struct {
	Name        string    `json:"name"`
	Mode        string    `json:"mode"` // "stepdowns" or "passes"
	File        string    `json:"file"`
	SizeBytes   int64     `json:"size_bytes"`
	DurationSec float64   `json:"duration_sec"`
	FrameCount  int       `json:"frame_count"`
	Width       int       `json:"width,omitempty"`
	Height      int       `json:"height,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// FlightMedia summarizes the recorded webcam video and microphone WAV files
// attached to a job's FlightRecording and Debug Bundle.
type FlightMedia struct {
	VideoFile         string            `json:"video_file,omitempty"`
	VideoBytes        int64             `json:"video_bytes,omitempty"`
	VideoDurationSec  float64           `json:"video_duration_sec,omitempty"`
	VideoFPS          int               `json:"video_fps,omitempty"`
	VideoHasAudio     bool              `json:"video_has_audio,omitempty"`
	AudioFile         string            `json:"audio_file,omitempty"`
	AudioBytes        int64             `json:"audio_bytes,omitempty"`
	AudioDurationSec  float64           `json:"audio_duration_sec,omitempty"`
	AudioSampleRateHz int               `json:"audio_sample_rate_hz,omitempty"`
	SpindleActiveOnly bool              `json:"spindle_active_only,omitempty"`
	SplitByOperation  bool              `json:"split_by_operation,omitempty"`
	Segments          []MediaSegment    `json:"segments,omitempty"`
	Timelapses        []FlightTimelapse `json:"timelapses,omitempty"`
	Warnings          []string          `json:"warnings,omitempty"`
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
// /camera/snapshot and visual checkpoints never contend with ffmpeg. Idle
// snapshot calls share a 1.5 s in-memory cache per source so concurrent browser
// tabs do not open the USB device repeatedly.
func (c *Controller) LiveCameraSnapshot(ctx context.Context, fallbackSource string) ([]byte, string, error) {
	src := strings.TrimSpace(fallbackSource)
	if src == "" && c != nil {
		src = strings.TrimSpace(c.cfg.CameraSource)
	}
	if strings.HasPrefix(src, "sim://") {
		if c != nil && c.camera != nil {
			if data, ct, handled, err := c.camera.snapshotIfActive(ctx, src, 2*time.Second); handled {
				return data, ct, err
			}
		}
		return c.renderSimCameraSnapshot()
	}
	if c != nil && c.camera != nil {
		if data, ct, handled, err := c.camera.snapshotIfActive(ctx, src, 3*time.Second); handled {
			return data, ct, err
		}
	}
	if c != nil && c.media != nil {
		if data, ct, ok, usbOwned := c.media.liveSnapshot(ctx); ok {
			return data, ct, nil
		} else if usbOwned {
			return nil, "", errors.New("camera is busy with an active USB recording session")
		}
		if isUSBCameraSource(src) {
			if data, ct, ok := c.media.cachedSnapshot(src); ok {
				return data, ct, nil
			}
		}
	}
	if src == "" {
		return nil, "", errors.New("camera source is not configured")
	}
	data, ct, err := CaptureCameraSnapshot(ctx, src)
	if err != nil {
		return nil, "", err
	}
	if c != nil && c.media != nil && isUSBCameraSource(src) {
		c.media.storeCachedSnapshot(src, data, ct)
	}
	return data, ct, nil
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

	if rootEntries, err := os.ReadDir(jobDir); err == nil {
		slices.SortFunc(rootEntries, func(a, b os.DirEntry) int {
			return strings.Compare(a.Name(), b.Name())
		})
		for _, e := range rootEntries {
			if e.IsDir() {
				continue
			}
			low := strings.ToLower(e.Name())
			if strings.HasPrefix(low, "timelapse_") && strings.HasSuffix(low, ".mp4") {
				addIfPresent(e.Name(), filepath.Join(jobDir, e.Name()), "video/mp4", true)
			}
		}
	}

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
	usbMode    bool
	errMu      sync.Mutex
	errMsg     string
}

func (p *videoSegmentProc) ErrMsg() string {
	if p == nil {
		return ""
	}
	p.errMu.Lock()
	defer p.errMu.Unlock()
	return p.errMsg
}

func mediaVideoEncodeArgs(crf, maxBitrateKbps int) []string {
	if crf < mediaMinVideoCRF || crf > mediaMaxVideoCRF {
		crf = mediaDefaultVideoCRF
	}
	if maxBitrateKbps < mediaMinVideoMaxBitrateKbps || maxBitrateKbps > mediaMaxVideoMaxBitrateKbps {
		maxBitrateKbps = mediaDefaultVideoMaxBitrateKbps
	}
	bufsizeKbps := maxBitrateKbps * 2
	return []string{
		"-c:v", "libx264",
		"-preset", "fast",
		"-crf", fmt.Sprintf("%d", crf),
		"-maxrate", fmt.Sprintf("%dk", maxBitrateKbps),
		"-bufsize", fmt.Sprintf("%dk", bufsizeKbps),
		"-g", "60",
		"-pix_fmt", "yuv420p",
		"-movflags", "+frag_keyframe+empty_moov+default_base_moof",
	}
}

func startVideoSegmentProc(parentCtx context.Context, ctrl *Controller, cameraSource string, fps, crf, maxBitrateKbps int, segPath, latestPath string) (*videoSegmentProc, error) {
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
		if ctrl.camera != nil {
			return startHubFeedVideoSegment(ctx, cancel, ctrl.camera, trimmed, ffmpegPath, fps, crf, maxBitrateKbps, segPath, latestPath)
		}
		return startFrameFeedVideoSegment(ctx, cancel, ffmpegPath, fps, crf, maxBitrateKbps, segPath, latestPath, func(context.Context) ([]byte, string, error) {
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

	if ctrl != nil && ctrl.camera != nil {
		ctx, cancel := context.WithCancel(parentCtx)
		return startHubFeedVideoSegment(ctx, cancel, ctrl.camera, trimmed, ffmpegPath, fps, crf, maxBitrateKbps, segPath, latestPath)
	}
	if backend == "http" {
		ctx, cancel := context.WithCancel(parentCtx)
		return startHTTPVideoSegment(ctx, cancel, ffmpegPath, spec, fps, crf, maxBitrateKbps, segPath, latestPath)
	}
	return startUSBVideoSegment(parentCtx, ffmpegPath, backend, spec, fps, crf, maxBitrateKbps, segPath, latestPath)
}

func startUSBVideoSegmentAttempt(parentCtx context.Context, ffmpegPath, backend, spec string, fps, crf, maxBitrateKbps int, segPath, latestPath string) (*videoSegmentProc, error) {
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
	}
	outputArgs = append(outputArgs, mediaVideoEncodeArgs(crf, maxBitrateKbps)...)
	outputArgs = append(outputArgs,
		"-y", segPath,
		"-map", "0:v",
		"-vf", "fps=2,scale='min(1920,iw)':-2",
		"-q:v", "2",
		"-update", "1",
		"-y", latestPath,
	)
	args := append(inputArgs, outputArgs...)

	usbCameraCaptureMu.Lock()
	defer usbCameraCaptureMu.Unlock()

	if !usbCameraLastStopAt.IsZero() {
		if wait := mediaUSBReopenSettleDelay - time.Since(usbCameraLastStopAt); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-parentCtx.Done():
				timer.Stop()
				return nil, parentCtx.Err()
			case <-timer.C:
			}
		}
	}

	ctx, cancel := context.WithCancel(parentCtx)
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
		usbMode:    true,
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

	// Verify startup while holding usbCameraCaptureMu so no snapshot request
	// races AVFoundation open. Exit early once segPath receives >256 bytes,
	// or return an error if ffmpeg exits immediately during open.
	deadline := time.Now().Add(mediaUSBStartupVerifyTimeout)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-p.done:
			cancel()
			usbCameraLastStopAt = time.Now()
			msg := p.ErrMsg()
			if msg == "" {
				msg = "ffmpeg exited immediately on startup"
			}
			return nil, errors.New(msg)
		case <-parentCtx.Done():
			cancel()
			<-p.done
			usbCameraLastStopAt = time.Now()
			return nil, parentCtx.Err()
		case <-ticker.C:
			if info, statErr := os.Stat(segPath); statErr == nil && info.Size() > 256 {
				return p, nil
			}
			if time.Now().After(deadline) {
				// ffmpeg is still running after 1.5 s (device open succeeded).
				return p, nil
			}
		}
	}
}

func startUSBVideoSegment(parentCtx context.Context, ffmpegPath, backend, spec string, fps, crf, maxBitrateKbps int, segPath, latestPath string) (*videoSegmentProc, error) {
	p, err := startUSBVideoSegmentAttempt(parentCtx, ffmpegPath, backend, spec, fps, crf, maxBitrateKbps, segPath, latestPath)
	if err == nil {
		return p, nil
	}
	if parentCtx.Err() != nil {
		return nil, err
	}
	// Retry once on immediate startup failure (for example AVFoundation transient busy).
	_ = os.Remove(segPath)
	p2, err2 := startUSBVideoSegmentAttempt(parentCtx, ffmpegPath, backend, spec, fps, crf, maxBitrateKbps, segPath, latestPath)
	if err2 != nil {
		return nil, fmt.Errorf("%w (retry failed: %v)", err, err2)
	}
	return p2, nil
}

func startHTTPVideoSegment(ctx context.Context, cancel context.CancelFunc, ffmpegPath, cameraURL string, fps, crf, maxBitrateKbps int, segPath, latestPath string) (*videoSegmentProc, error) {
	return startFrameFeedVideoSegment(ctx, cancel, ffmpegPath, fps, crf, maxBitrateKbps, segPath, latestPath, func(feedCtx context.Context) ([]byte, string, error) {
		return fetchHTTPVisionImage(feedCtx, cameraURL)
	})
}

// startHubFeedVideoSegment subscribes to the controller's single-owner cameraHub
// and pipes live JPEG frames into an ffmpeg libx264 MP4 segment writer. This
// allows simultaneous browser MJPEG PiP streaming, instant /camera/snapshot
// reads, and flight MP4 recording from one camera capture owner.
func startHubFeedVideoSegment(ctx context.Context, cancel context.CancelFunc, hub *cameraHub, cameraSource, ffmpegPath string, fps, crf, maxBitrateKbps int, segPath, latestPath string) (*videoSegmentProc, error) {
	feedCtx, feedCancel := context.WithCancel(ctx)
	sub, err := hub.subscribe(feedCtx, cameraSource, fps)
	if err != nil {
		feedCancel()
		cancel()
		return nil, err
	}

	// Wait up to 4 s for the first frame so invalid camera devices fail fast
	// before spawning an empty MP4 encoder.
	var firstFrame CameraFrame
	hasFirst := false
	waitTimer := time.NewTimer(4 * time.Second)
	select {
	case frame, ok := <-sub.Frames():
		waitTimer.Stop()
		if ok && len(frame.Data) > 0 {
			firstFrame = frame
			hasFirst = true
		}
	case <-feedCtx.Done():
		waitTimer.Stop()
		sub.Close()
		feedCancel()
		cancel()
		return nil, feedCtx.Err()
	case <-waitTimer.C:
	}

	if !hasFirst {
		if subErr := sub.Err(); subErr != nil {
			sub.Close()
			feedCancel()
			cancel()
			return nil, subErr
		}
		if st := hub.status(); st.LastError != "" {
			sub.Close()
			feedCancel()
			cancel()
			return nil, errors.New(st.LastError)
		}
	}

	args := []string{
		"-loglevel", "error",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-framerate", fmt.Sprintf("%d", fps),
		"-i", "pipe:0",
		"-vf", "scale='min(1920,iw)':-2,pad=ceil(iw/2)*2:ceil(ih/2)*2",
	}
	args = append(args, mediaVideoEncodeArgs(crf, maxBitrateKbps)...)
	args = append(args, "-y", segPath)
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		sub.Close()
		feedCancel()
		cancel()
		return nil, err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		sub.Close()
		feedCancel()
		cancel()
		return nil, fmt.Errorf("start ffmpeg hub video segment: %w", err)
	}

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

	go func() {
		defer close(p.done)
		defer sub.Close()
		defer feedCancel()

		tmpSnap := latestPath + ".tmp"
		var lastSnapWrite time.Time
		writeFrame := func(frame CameraFrame) bool {
			if len(frame.Data) == 0 || frame.ContentType != "image/jpeg" {
				return true
			}
			if latestPath != "" && (lastSnapWrite.IsZero() || time.Since(lastSnapWrite) >= 500*time.Millisecond) {
				if os.WriteFile(tmpSnap, frame.Data, 0600) == nil {
					_ = os.Rename(tmpSnap, latestPath)
					lastSnapWrite = time.Now()
				}
			}
			if _, wErr := stdin.Write(frame.Data); wErr != nil {
				return false
			}
			return true
		}

		ok := true
		if hasFirst {
			ok = writeFrame(firstFrame)
		}
	loop:
		for ok {
			select {
			case <-feedCtx.Done():
				break loop
			case frame, open := <-sub.Frames():
				if !open {
					break loop
				}
				if !writeFrame(frame) {
					break loop
				}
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

func startFrameFeedVideoSegment(ctx context.Context, cancel context.CancelFunc, ffmpegPath string, fps, crf, maxBitrateKbps int, segPath, latestPath string, fetchFrame func(context.Context) ([]byte, string, error)) (*videoSegmentProc, error) {
	args := []string{
		"-loglevel", "error",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-framerate", fmt.Sprintf("%d", fps),
		"-i", "pipe:0",
		"-vf", "scale='min(1920,iw)':-2,pad=ceil(iw/2)*2:ceil(ih/2)*2",
	}
	args = append(args, mediaVideoEncodeArgs(crf, maxBitrateKbps)...)
	args = append(args, "-y", segPath)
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
	if p.usbMode {
		defer noteUSBCameraStopped()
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
	seg         MediaSegment
	opKey       string
	pauseEpoch  int
	videoPath   string
	audioPath   string
	videoProc   *videoSegmentProc
	expectVideo bool
}

type activeMediaSession struct {
	jobID            string
	jobName          string
	jobDir           string
	latestSnapPath   string
	policy           MediaRecordingPolicy
	cameraSource     string
	hubFed           bool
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

	lastValidSnap   []byte
	lastValidSnapAt time.Time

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
		// Clamp preamble lines before the first operation to ops[0] and trailing
		// footer lines after the last operation to ops[last] so header/footer
		// spin-up ticks never split into a bogus Tool_T# clip.
		if lineNum < s.ops[0].StartLine {
			return fmt.Sprintf("op%02d:%s", 1, s.ops[0].Name), s.ops[0].Name
		}
		lastIdx := len(s.ops) - 1
		if lineNum > s.ops[lastIdx].EndLine {
			return fmt.Sprintf("op%02d:%s", lastIdx+1, s.ops[lastIdx].Name), s.ops[lastIdx].Name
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

	snapCacheMu   sync.Mutex
	snapCacheSrc  string
	snapCacheData []byte
	snapCacheCT   string
	snapCacheAt   time.Time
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

func readValidSnapshotFile(path string, maxAge time.Duration) ([]byte, bool) {
	if path == "" {
		return nil, false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() < 100 || time.Since(info.ModTime()) > maxAge {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil || !isValidJPEG(data) {
		return nil, false
	}
	return data, true
}

func (mr *mediaRecorder) cachedSnapshot(src string) ([]byte, string, bool) {
	if src == "" {
		return nil, "", false
	}
	mr.snapCacheMu.Lock()
	defer mr.snapCacheMu.Unlock()
	if mr.snapCacheSrc == src && len(mr.snapCacheData) > 0 && time.Since(mr.snapCacheAt) < mediaSnapshotCacheTTL {
		return slices.Clone(mr.snapCacheData), mr.snapCacheCT, true
	}
	return nil, "", false
}

func (mr *mediaRecorder) storeCachedSnapshot(src string, data []byte, ct string) {
	if src == "" || len(data) == 0 || ct == "" {
		return
	}
	mr.snapCacheMu.Lock()
	mr.snapCacheSrc = src
	mr.snapCacheData = slices.Clone(data)
	mr.snapCacheCT = ct
	mr.snapCacheAt = time.Now()
	mr.snapCacheMu.Unlock()
}

// liveSnapshot reads a complete JPEG frame from the active recording session's
// snapshot tee. When an active USB camera recording session owns the device
// (including brief segment rotations where videoProc is temporarily nil),
// usbOwned is returned true so LiveCameraSnapshot never falls through to raw
// CaptureCameraSnapshot and contends on AVFoundation/V4L2.
func (mr *mediaRecorder) liveSnapshot(ctx context.Context) (data []byte, ct string, ok bool, usbOwned bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	mr.mu.Lock()
	sess := mr.active
	if sess == nil || sess.cameraSource == "" {
		mr.mu.Unlock()
		return nil, "", false, false
	}
	snapPath := sess.latestSnapPath
	videoActive := sess.videoProc != nil
	// When recording consumes frames from the shared cameraHub, mediaRecorder does
	// not own the USB device directly and must not block snapshots after the hub stops.
	isUSB := isUSBCameraSource(sess.cameraSource) && !sess.hubFed
	fallback := slices.Clone(sess.lastValidSnap)
	fallbackAt := sess.lastValidSnapAt
	mr.mu.Unlock()

	maxAge := mediaLiveSnapshotMaxAge
	if !videoActive {
		maxAge = mediaLiveSnapshotRotationMaxAge
	}

	// Retry briefly on torn mid-write reads before falling back.
	for attempt := 0; attempt < 3; attempt++ {
		if frame, valid := readValidSnapshotFile(snapPath, maxAge); valid {
			mr.mu.Lock()
			if mr.active == sess {
				sess.lastValidSnap = slices.Clone(frame)
				sess.lastValidSnapAt = time.Now()
			}
			mr.mu.Unlock()
			return frame, "image/jpeg", true, isUSB
		}
		if attempt < 2 {
			timer := time.NewTimer(40 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				if len(fallback) > 0 && time.Since(fallbackAt) <= mediaLiveSnapshotRotationMaxAge {
					return fallback, "image/jpeg", true, isUSB
				}
				return nil, "", false, isUSB
			case <-timer.C:
			}
		}
	}

	if len(fallback) > 0 && time.Since(fallbackAt) <= mediaLiveSnapshotRotationMaxAge {
		return fallback, "image/jpeg", true, isUSB
	}

	if !isUSB {
		return nil, "", false, false
	}

	// Active USB recording session with no frame yet (for example right as the
	// first segment starts or rotates): wait briefly for latest.jpg rather than
	// opening a competing USB capture process.
	waitDeadline := time.Now().Add(1200 * time.Millisecond)
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(waitDeadline) {
		select {
		case <-ctx.Done():
			return nil, "", false, true
		case <-ticker.C:
			if frame, valid := readValidSnapshotFile(snapPath, mediaLiveSnapshotRotationMaxAge); valid {
				mr.mu.Lock()
				if mr.active == sess {
					sess.lastValidSnap = slices.Clone(frame)
					sess.lastValidSnapAt = time.Now()
				}
				mr.mu.Unlock()
				return frame, "image/jpeg", true, true
			}
			mr.mu.Lock()
			stillActive := mr.active == sess
			mr.mu.Unlock()
			if !stillActive {
				return nil, "", false, false
			}
		}
	}
	return nil, "", false, true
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
		hubFed:         mr.ctrl != nil && mr.ctrl.camera != nil,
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

func effectiveSegmentStartTime(sampleAt, waitBegin time.Time) time.Time {
	now := time.Now().UTC()
	if sampleAt.IsZero() {
		return now
	}
	skew := now.Sub(sampleAt)
	if skew < 0 {
		skew = -skew
	}
	if skew <= 5*time.Second {
		return now
	}
	if !waitBegin.IsZero() {
		return sampleAt.Add(time.Since(waitBegin))
	}
	return sampleAt
}

func (mr *mediaRecorder) runSessionWorker(sess *activeMediaSession) {
	defer mr.bgWG.Done()

	if !sess.policy.SpindleActiveOnly {
		mr.mu.Lock()
		shouldStart := !mr.closed && !sess.aborted && !sess.recording
		opKey, opName := sess.resolveOperation(0, 0)
		mr.mu.Unlock()
		if shouldStart {
			mr.startSegment(sess, time.Now().UTC(), time.Time{}, 0, 0, opKey, opName)
		}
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
				waitBegin := time.Now()
				sess.stopWG.Wait()
				mr.startSegment(sess, at, waitBegin, sample.ActiveTool, sample.LineNumber, opKey, opName)
				return
			}
			mr.mu.Unlock()
			return
		}
		if sess.policy.SplitByOperation && sample.LineNumber > 0 && opKey != sess.curOpKey {
			oldProc, oldWAV := mr.detachSegmentLocked(sess, at, false)
			mr.mu.Unlock()
			waitBegin := time.Now()
			stopDetachedMedia(oldProc, oldWAV)
			sess.stopWG.Wait()
			mr.startSegment(sess, at, waitBegin, sample.ActiveTool, sample.LineNumber, opKey, opName)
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
			waitBegin := time.Now()
			sess.stopWG.Wait()
			mr.startSegment(sess, at, waitBegin, sample.ActiveTool, sample.LineNumber, opKey, opName)
			return
		}
		if sess.policy.SplitByOperation && sample.LineNumber > 0 && opKey != sess.curOpKey {
			oldProc, oldWAV := mr.detachSegmentLocked(sess, at, false)
			mr.mu.Unlock()
			waitBegin := time.Now()
			stopDetachedMedia(oldProc, oldWAV)
			sess.stopWG.Wait()
			mr.startSegment(sess, at, waitBegin, sample.ActiveTool, sample.LineNumber, opKey, opName)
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

func (mr *mediaRecorder) startSegment(sess *activeMediaSession, sampleAt, waitBegin time.Time, toolNum, lineNum int, opKey, opName string) {
	mr.mu.Lock()
	if mr.closed || sess.aborted || sess.recording {
		mr.mu.Unlock()
		return
	}
	segIdx := len(sess.runs)
	camSrc := sess.cameraSource
	pol := sess.policy
	jobDir := sess.jobDir
	latestSnap := sess.latestSnapPath
	mr.mu.Unlock()

	var (
		proc    *videoSegmentProc
		segPath string
		vidErr  error
	)
	if camSrc != "" {
		segPath = filepath.Join(jobDir, fmt.Sprintf("seg_%03d.mp4", segIdx))
		proc, vidErr = startVideoSegmentProc(mr.bgCtx(), mr.ctrl, camSrc, pol.VideoFPS, pol.VideoCRF, pol.VideoMaxBitrateKbps, segPath, latestSnap)
	}

	mr.mu.Lock()
	if mr.closed || sess.aborted || sess.recording {
		mr.mu.Unlock()
		if proc != nil {
			proc.Stop()
		}
		return
	}

	startedAt := effectiveSegmentStartTime(sampleAt, waitBegin)
	seg := &MediaSegment{
		Index:          segIdx,
		OperationName:  opName,
		StartedAt:      startedAt,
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

	if camSrc != "" {
		if vidErr != nil {
			sess.warnings = append(sess.warnings, fmt.Sprintf("segment %d (%s) video start failed: %v", segIdx, opName, vidErr))
		} else if proc != nil {
			sess.videoProc = proc
			sess.curVideoPath = segPath
		}
	}

	sess.curSeg = seg
	sess.recording = true
	sess.paused = false
	mr.mu.Unlock()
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
			seg:         seg,
			opKey:       sess.curOpKey,
			pauseEpoch:  sess.pauseEpoch,
			videoPath:   sess.curVideoPath,
			audioPath:   sess.curAudioPath,
			videoProc:   proc,
			expectVideo: proc != nil,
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
				if r.expectVideo {
					detail := ""
					if r.videoProc != nil {
						detail = r.videoProc.ErrMsg()
					}
					if detail != "" {
						media.Warnings = append(media.Warnings, fmt.Sprintf("segment %d (%s) video dropped: %s", r.seg.Index, r.seg.OperationName, detail))
					} else {
						media.Warnings = append(media.Warnings, fmt.Sprintf("segment %d (%s) video missing or empty", r.seg.Index, r.seg.OperationName))
					}
				}
			}
		} else if r.expectVideo {
			detail := ""
			if r.videoProc != nil {
				detail = r.videoProc.ErrMsg()
			}
			if detail != "" {
				media.Warnings = append(media.Warnings, fmt.Sprintf("segment %d (%s) video failed: %s", r.seg.Index, r.seg.OperationName, detail))
			} else {
				media.Warnings = append(media.Warnings, fmt.Sprintf("segment %d (%s) video missing", r.seg.Index, r.seg.OperationName))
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

// mediaRemuxTimeout scales ffmpeg stitch/mux timeouts proportionally to total
// input size (minimum 60 s, +1 s per 10 MiB, maximum 10 min) so multi-gigabyte
// 1080p cuts never abort mid-remux.
func mediaRemuxTimeout(paths ...string) time.Duration {
	const (
		minTimeout        = 60 * time.Second
		maxTimeout        = 10 * time.Minute
		bytesPerSecondRef = 10 * 1024 * 1024 // 10 MiB/s
	)
	var totalBytes int64
	for _, p := range paths {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			totalBytes += info.Size()
		}
	}
	scaled := time.Duration(totalBytes/bytesPerSecondRef) * time.Second
	if scaled < minTimeout {
		return minTimeout
	}
	if scaled > maxTimeout {
		return maxTimeout
	}
	return scaled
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
	ctx, cancel := context.WithTimeout(parentCtx, mediaRemuxTimeout(segPaths...))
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
	ctx, cancel := context.WithTimeout(parentCtx, mediaRemuxTimeout(videoPath, wavPath))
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

func isTier1PrunableMP4(relPath string) bool {
	base := strings.ToLower(filepath.Base(relPath))
	if !strings.HasSuffix(base, ".mp4") {
		return false
	}
	// Always preserve compact generated timelapses in Tier 1.
	if strings.HasPrefix(base, "timelapse_") {
		return false
	}
	return true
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
		removed bool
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

	// Tier 1: drop bulky raw MP4 files (segment, stitched, and cached spindle
	// remuxes) from oldest jobs first while preserving lossless WAVs and
	// compact timelapse_*.mp4 artifacts. Remove empty job directories afterward.
	for i := range dirs {
		if totalBytes <= limitBytes {
			return
		}
		d := &dirs[i]
		if d.name == keepJobID {
			continue
		}
		var prunable []struct {
			path string
			size int64
		}
		remainingFiles := 0
		_ = filepath.WalkDir(d.path, func(p string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() {
				return nil
			}
			rel, relErr := filepath.Rel(d.path, p)
			if relErr != nil {
				rel = entry.Name()
			}
			if isTier1PrunableMP4(rel) {
				var sz int64
				if fi, fiErr := entry.Info(); fiErr == nil {
					sz = fi.Size()
				}
				prunable = append(prunable, struct {
					path string
					size int64
				}{path: p, size: sz})
			} else {
				remainingFiles++
			}
			return nil
		})
		for _, f := range prunable {
			if os.Remove(f.path) == nil {
				totalBytes -= f.size
				d.size -= f.size
			} else {
				remainingFiles++
			}
		}
		// Clean up empty ops/ directory and remove the job directory if nothing remains.
		opsDir := filepath.Join(d.path, "ops")
		if opsEntries, err := os.ReadDir(opsDir); err == nil && len(opsEntries) == 0 {
			_ = os.Remove(opsDir)
		}
		if remainingFiles == 0 {
			if os.RemoveAll(d.path) == nil {
				d.removed = true
				d.size = 0
			}
		}
	}

	// Tier 2: if still over the storage cap after raw MP4 pruning, remove whole
	// oldest job directories (WAVs + timelapses included).
	for i := range dirs {
		if totalBytes <= limitBytes {
			break
		}
		d := &dirs[i]
		if d.removed || d.name == keepJobID {
			continue
		}
		if os.RemoveAll(d.path) == nil {
			totalBytes -= d.size
			d.removed = true
			d.size = 0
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
	if sess != nil && sess.finishCh != nil {
		sess.finishOnce.Do(func() { close(sess.finishCh) })
	}
	mr.bgWG.Wait()
}
