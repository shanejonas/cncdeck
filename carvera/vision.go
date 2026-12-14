package carvera

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	visionCheckpointRecordKind = "vision-checkpoint"
	visionFetchTimeout         = 5 * time.Second
	visionUSBCaptureTimeout    = 10 * time.Second
	visionMaxImageBytes        = 10 << 20 // 10 MiB
	visionMaxNotesRunes        = 1000
	visionMaxRefIDRunes        = 128
)

var (
	usbCameraCaptureMu   sync.Mutex
	usbCameraLastStopAt  time.Time
)

func noteUSBCameraStopped() {
	usbCameraCaptureMu.Lock()
	usbCameraLastStopAt = time.Now()
	usbCameraCaptureMu.Unlock()
}

// isUSBCameraSource reports whether raw parses as a local USB camera backend
// (avfoundation or v4l2) that cannot be opened concurrently by two processes.
func isUSBCameraSource(raw string) bool {
	backend, _, err := ParseCameraSource(raw)
	return err == nil && (backend == "avfoundation" || backend == "v4l2")
}

// isValidJPEG verifies both JPEG SOI (0xFF 0xD8) and trailing EOI (0xFF 0xD9)
// markers so truncated mid-write snapshots are rejected cleanly.
func isValidJPEG(data []byte) bool {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return false
	}
	tailStart := len(data) - 16
	if tailStart < 2 {
		tailStart = 2
	}
	return bytes.LastIndex(data[tailStart:], []byte{0xFF, 0xD9}) >= 0
}

// Visual checkpoint lifecycle stages.
const (
	VisionStagePreProbe       = "pre_probe"
	VisionStagePostToolChange = "post_tool_change"
	VisionStagePreStart       = "pre_start"
	VisionStageMidCut         = "mid_cut"
	VisionStageCompleted      = "completed"
	VisionStageManual         = "manual"
)

// ErrCheckpointNotFound is returned when a requested visual checkpoint ID does not exist.
var ErrCheckpointNotFound = errors.New("visual checkpoint not found")

// VisualCheckpoint stores metadata for a camera image captured at a machining milestone.
type VisualCheckpoint struct {
	ID              string    `json:"id"`
	Stage           string    `json:"stage"`
	JobID           string    `json:"job_id,omitempty"`
	SetupSheetID    string    `json:"setup_sheet_id,omitempty"`
	OperationID     string    `json:"operation_id,omitempty"`
	CapturedAt      time.Time `json:"captured_at"`
	ContentType     string    `json:"content_type"`
	Bytes           int       `json:"bytes"`
	SHA256          string    `json:"sha256"`
	MachineState    string    `json:"machine_state,omitempty"`
	MachinePosition []float64 `json:"machine_position,omitempty"`
	ActiveTool      *int      `json:"active_tool,omitempty"`
	Notes           string    `json:"notes,omitempty"`
}

// CaptureCheckpointRequest contains caller-supplied metadata for capturing a visual checkpoint.
type CaptureCheckpointRequest struct {
	Stage        string `json:"stage"`
	JobID        string `json:"job_id,omitempty"`
	SetupSheetID string `json:"setup_sheet_id,omitempty"`
	OperationID  string `json:"operation_id,omitempty"`
	Notes        string `json:"notes,omitempty"`
}

type visionMemoryBlob struct {
	data        []byte
	contentType string
}

type visionMemoryStore struct {
	mu    sync.RWMutex
	blobs map[string]visionMemoryBlob
}

var visionMemoryStores sync.Map // map[*Controller]*visionMemoryStore

func visionMemoryStoreFor(c *Controller) *visionMemoryStore {
	if existing, ok := visionMemoryStores.Load(c); ok {
		return existing.(*visionMemoryStore)
	}
	fresh := &visionMemoryStore{
		blobs: make(map[string]visionMemoryBlob),
	}
	actual, loaded := visionMemoryStores.LoadOrStore(c, fresh)
	store := actual.(*visionMemoryStore)
	if !loaded && c != nil && c.ctx != nil && c.ctx.Err() == nil {
		go func() {
			<-c.ctx.Done()
			visionMemoryStores.Delete(c)
		}()
	}
	return store
}

func validVisionStage(stage string) bool {
	switch stage {
	case VisionStagePreProbe, VisionStagePostToolChange, VisionStagePreStart,
		VisionStageMidCut, VisionStageCompleted, VisionStageManual:
		return true
	}
	return false
}

func visionExtensionForContentType(contentType string) (string, bool) {
	switch contentType {
	case "image/jpeg":
		return ".jpg", true
	case "image/png":
		return ".png", true
	case "image/webp":
		return ".webp", true
	default:
		return "", false
	}
}

func isHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < 32; i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

func cloneVisualCheckpoint(cp VisualCheckpoint) VisualCheckpoint {
	if cp.MachinePosition != nil {
		cp.MachinePosition = slices.Clone(cp.MachinePosition)
	}
	if cp.ActiveTool != nil {
		v := *cp.ActiveTool
		cp.ActiveTool = &v
	}
	return cp
}

func (c *Controller) usesDiskVisionStorage() bool {
	db := strings.TrimSpace(c.cfg.Database)
	return db != "" && db != ":memory:"
}

func (c *Controller) visionImagePath(id, contentType string) (string, error) {
	if !isHex32(id) {
		return "", errors.New("visual checkpoint id must be 32 lowercase hexadecimal characters")
	}
	ext, ok := visionExtensionForContentType(contentType)
	if !ok {
		return "", fmt.Errorf("unsupported visual checkpoint content type %q", contentType)
	}
	return filepath.Join(filepath.Dir(c.cfg.Database), "vision", id+ext), nil
}

func (c *Controller) saveVisionImage(id, contentType string, data []byte) error {
	if !c.usesDiskVisionStorage() {
		ms := visionMemoryStoreFor(c)
		ms.mu.Lock()
		ms.blobs[id] = visionMemoryBlob{
			data:        slices.Clone(data),
			contentType: contentType,
		}
		ms.mu.Unlock()
		return nil
	}

	dst, err := c.visionImagePath(id, contentType)
	if err != nil {
		return err
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create vision directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".vision-*")
	if err != nil {
		return fmt.Errorf("create temporary vision image: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set vision image permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write vision image: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close vision image: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("store vision image: %w", err)
	}
	cleanup = false
	return nil
}

func (c *Controller) deleteVisionImage(id, contentType string) {
	if !c.usesDiskVisionStorage() {
		ms := visionMemoryStoreFor(c)
		ms.mu.Lock()
		delete(ms.blobs, id)
		ms.mu.Unlock()
		return
	}
	dst, err := c.visionImagePath(id, contentType)
	if err != nil {
		return
	}
	_ = os.Remove(dst)
}

// ParseCameraSource validates a camera source configured on the daemon command line
// and returns its backend ("http", "avfoundation", or "v4l2") and normalized spec.
func ParseCameraSource(raw string) (backend, spec string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("camera source is empty")
	}
	if len(trimmed) > 512 {
		return "", "", errors.New("camera source exceeds 512 characters")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", "", errors.New("camera source contains invalid control characters")
		}
	}

	switch {
	case strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://"):
		u, parseErr := url.Parse(trimmed)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", "", errors.New("camera URL must be a valid http:// or https:// URL")
		}
		return "http", u.String(), nil
	case strings.HasPrefix(trimmed, "avfoundation:"):
		spec = strings.TrimSpace(strings.TrimPrefix(trimmed, "avfoundation:"))
		if err := validateUSBCameraSpec("avfoundation", spec); err != nil {
			return "", "", err
		}
		return "avfoundation", normalizeAVFoundationVideoSpec(spec), nil
	case strings.HasPrefix(trimmed, "v4l2:"):
		spec = strings.TrimSpace(strings.TrimPrefix(trimmed, "v4l2:"))
		if err := validateUSBCameraSpec("v4l2", spec); err != nil {
			return "", "", err
		}
		return "v4l2", spec, nil
	default:
		return "", "", errors.New("camera source must use http://, https://, avfoundation:, or v4l2:")
	}
}

// ValidateCameraSource validates an optional camera source string. An empty
// string is allowed and indicates no camera is configured.
func ValidateCameraSource(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if _, _, err := ParseCameraSource(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

func validateUSBCameraSpec(backend, spec string) error {
	if spec == "" {
		return fmt.Errorf("%s camera device specification is empty", backend)
	}
	if len(spec) > 128 {
		return fmt.Errorf("%s camera device specification exceeds 128 characters", backend)
	}
	if strings.HasPrefix(spec, "-") {
		return errors.New("camera device specification must not start with '-'")
	}
	if strings.Contains(spec, "://") {
		return errors.New("camera device specification must not contain a URI scheme")
	}
	return nil
}

func normalizeAVFoundationVideoSpec(spec string) string {
	// If only a video device index/name is supplied (e.g. "0" or "GENERAL Webcam"),
	// append ":none" so ffmpeg opens only video and does not grab the microphone.
	if !strings.Contains(spec, ":") {
		return spec + ":none"
	}
	return spec
}

// CaptureCameraSnapshot fetches or captures a single image frame from an HTTP/HTTPS
// snapshot URL or a local USB camera (avfoundation: on macOS, v4l2: on Linux).
func CaptureCameraSnapshot(ctx context.Context, cameraSource string) ([]byte, string, error) {
	backend, spec, err := ParseCameraSource(cameraSource)
	if err != nil {
		return nil, "", err
	}
	switch backend {
	case "http":
		return fetchHTTPVisionImage(ctx, spec)
	case "avfoundation", "v4l2":
		return captureUSBCameraJPEG(ctx, backend, spec)
	default:
		return nil, "", fmt.Errorf("unsupported camera backend %q", backend)
	}
}

func captureUSBCameraJPEG(ctx context.Context, backend, spec string) ([]byte, string, error) {
	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		return nil, "", fmt.Errorf("ffmpeg is required for %s camera capture: %w", backend, err)
	}

	usbCameraCaptureMu.Lock()
	defer usbCameraCaptureMu.Unlock()

	if backend == "avfoundation" {
		// Try full HD first, then HD/VGA and ffmpeg defaults so high-res UVC
		// cameras (such as Logitech C920) capture sharp 1080p snapshots while
		// older/simpler webcams still fall back cleanly.
		attempts := [][]string{
			{"-framerate", "30", "-video_size", "1920x1080", "-pixel_format", "uyvy422"},
			{"-framerate", "30", "-video_size", "1920x1080", "-pixel_format", "nv12"},
			{"-framerate", "30", "-video_size", "1280x720", "-pixel_format", "uyvy422"},
			{"-framerate", "30", "-video_size", "640x480", "-pixel_format", "uyvy422"},
			{"-framerate", "30"},
		}
		var firstErr error
		for _, mode := range attempts {
			if ctx.Err() != nil {
				break
			}
			args := []string{"-nostdin", "-loglevel", "error", "-f", "avfoundation"}
			args = append(args, mode...)
			args = append(args,
				"-i", spec,
				"-frames:v", "1",
				"-q:v", "2",
				"-f", "image2pipe",
				"-vcodec", "mjpeg",
				"pipe:1",
			)
			data, err := runFFmpegCameraFrame(ctx, ffmpegPath, args)
			if err == nil {
				return data, "image/jpeg", nil
			}
			if firstErr == nil {
				firstErr = err
			}
		}
		return nil, "", firstErr
	}

	data, err := runFFmpegCameraFrame(ctx, ffmpegPath, []string{
		"-nostdin",
		"-loglevel", "error",
		"-f", "v4l2",
		"-i", spec,
		"-frames:v", "1",
		"-q:v", "2",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"pipe:1",
	})
	if err != nil {
		return nil, "", err
	}
	return data, "image/jpeg", nil
}

func runFFmpegCameraFrame(ctx context.Context, ffmpegPath string, args []string) ([]byte, error) {
	capCtx, cancel := context.WithTimeout(ctx, visionUSBCaptureTimeout)
	defer cancel()

	cmd := exec.CommandContext(capCtx, ffmpegPath, args...)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg camera stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ffmpeg camera capture: %w", err)
	}

	data, readErr := io.ReadAll(io.LimitReader(stdout, visionMaxImageBytes+1))
	waitErr := cmd.Wait()
	if errors.Is(capCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("camera capture timed out after %s: %w", visionUSBCaptureTimeout, context.DeadlineExceeded)
	}
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if len(msg) > 512 {
			msg = msg[:512]
		}
		if msg != "" {
			return nil, fmt.Errorf("camera capture failed: %s", msg)
		}
		return nil, fmt.Errorf("camera capture failed: %w", waitErr)
	}
	if len(data) == 0 {
		return nil, errors.New("camera capture returned an empty image")
	}
	if len(data) > visionMaxImageBytes {
		return nil, errors.New("camera image exceeds 10 MiB limit")
	}
	if !isValidJPEG(data) {
		return nil, errors.New("camera capture did not produce a valid JPEG image")
	}
	return data, nil
}

func fetchHTTPVisionImage(ctx context.Context, cameraURL string) ([]byte, string, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, visionFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, cameraURL, nil)
	if err != nil {
		return nil, "", err
	}
	client := &http.Client{Timeout: visionFetchTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("camera returned HTTP %d", resp.StatusCode)
	}

	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, "", errors.New("camera returned an invalid Content-Type header")
	}
	if _, ok := visionExtensionForContentType(mediaType); !ok {
		return nil, "", fmt.Errorf("camera returned unsupported Content-Type %q", mediaType)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, visionMaxImageBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", errors.New("camera returned an empty image body")
	}
	if len(data) > visionMaxImageBytes {
		return nil, "", errors.New("camera image exceeds 10 MiB limit")
	}
	return data, mediaType, nil
}

func fetchVisionImage(ctx context.Context, cameraURL string) ([]byte, string, error) {
	return CaptureCameraSnapshot(ctx, cameraURL)
}

// CaptureVisualCheckpoint fetches a camera snapshot from cameraURL (5-second timeout,
// 10 MiB maximum size), stores the image bytes on disk beside the SQLite database
// (or in memory for :memory: databases), records metadata in SQLite, and publishes
// a "vision_checkpoint" event.
func (c *Controller) CaptureVisualCheckpoint(ctx context.Context, cameraURL string, req CaptureCheckpointRequest) (VisualCheckpoint, error) {
	stage := strings.TrimSpace(req.Stage)
	if stage == "" {
		stage = VisionStageManual
	}
	if !validVisionStage(stage) {
		return VisualCheckpoint{}, fmt.Errorf("unsupported visual checkpoint stage %q", stage)
	}

	jobID := strings.TrimSpace(req.JobID)
	setupSheetID := strings.TrimSpace(req.SetupSheetID)
	operationID := strings.TrimSpace(req.OperationID)
	notes := strings.TrimSpace(req.Notes)

	if utf8.RuneCountInString(jobID) > visionMaxRefIDRunes {
		return VisualCheckpoint{}, errors.New("job_id must be at most 128 characters")
	}
	if utf8.RuneCountInString(setupSheetID) > visionMaxRefIDRunes {
		return VisualCheckpoint{}, errors.New("setup_sheet_id must be at most 128 characters")
	}
	if utf8.RuneCountInString(operationID) > visionMaxRefIDRunes {
		return VisualCheckpoint{}, errors.New("operation_id must be at most 128 characters")
	}
	if utf8.RuneCountInString(notes) > visionMaxNotesRunes {
		return VisualCheckpoint{}, errors.New("notes must be at most 1000 characters")
	}

	data, contentType, err := c.LiveCameraSnapshot(ctx, cameraURL)
	if err != nil {
		return VisualCheckpoint{}, err
	}

	sum := sha256.Sum256(data)
	status := c.Status()

	cp := VisualCheckpoint{
		ID:           newID(),
		Stage:        stage,
		JobID:        jobID,
		SetupSheetID: setupSheetID,
		OperationID:  operationID,
		CapturedAt:   time.Now().UTC(),
		ContentType:  contentType,
		Bytes:        len(data),
		SHA256:       hex.EncodeToString(sum[:]),
		Notes:        notes,
	}
	if status.Report != nil {
		cp.MachineState = status.Report.State
		if len(status.Report.Machine) > 0 {
			cp.MachinePosition = slices.Clone(status.Report.Machine)
		}
		if len(status.Report.Tool) >= 1 && finite(status.Report.Tool[0]) {
			tool := int(math.Round(status.Report.Tool[0]))
			cp.ActiveTool = &tool
		}
	}

	if err := c.saveVisionImage(cp.ID, cp.ContentType, data); err != nil {
		return VisualCheckpoint{}, err
	}

	raw, err := json.Marshal(cp)
	if err != nil {
		c.deleteVisionImage(cp.ID, cp.ContentType)
		return VisualCheckpoint{}, err
	}

	rec := Record{
		ID:              cp.ID,
		Kind:            visionCheckpointRecordKind,
		State:           "completed",
		RequestedAction: "capture visual checkpoint " + cp.Stage,
		JobID:           cp.JobID,
		Name:            cp.Stage,
		SHA256:          cp.SHA256,
		Result:          raw,
		CreatedAt:       cp.CapturedAt,
		Observations: []Observation{
			{
				At:     cp.CapturedAt,
				State:  "completed",
				Detail: fmt.Sprintf("captured %s (%d bytes)", cp.ContentType, cp.Bytes),
			},
		},
	}

	c.mu.Lock()
	saveErr := c.store.save(&rec)
	if saveErr != nil {
		c.fatal = saveErr
		c.mu.Unlock()
		c.Events.Publish("storage_error", saveErr.Error())
		c.deleteVisionImage(cp.ID, cp.ContentType)
		return VisualCheckpoint{}, saveErr
	}
	c.mu.Unlock()

	c.Events.Publish("vision_checkpoint", cp)
	return cloneVisualCheckpoint(cp), nil
}

// ListVisualCheckpoints returns persisted visual checkpoints ordered newest first.
// When jobID is non-empty, only checkpoints associated with that job are returned.
func (c *Controller) ListVisualCheckpoints(jobID string) ([]VisualCheckpoint, error) {
	c.mu.Lock()
	rows, err := c.store.list(visionCheckpointRecordKind)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}

	filterJobID := strings.TrimSpace(jobID)
	out := make([]VisualCheckpoint, 0, len(rows))
	for _, rec := range rows {
		var cp VisualCheckpoint
		if err := json.Unmarshal(rec.Result, &cp); err != nil {
			return nil, err
		}
		if cp.ID == "" {
			cp.ID = rec.ID
		}
		if cp.CapturedAt.IsZero() {
			cp.CapturedAt = rec.CreatedAt
		}
		if filterJobID != "" && cp.JobID != filterJobID {
			continue
		}
		out = append(out, cloneVisualCheckpoint(cp))
	}

	slices.SortFunc(out, func(a, b VisualCheckpoint) int {
		if a.CapturedAt.After(b.CapturedAt) {
			return -1
		}
		if a.CapturedAt.Before(b.CapturedAt) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// GetVisualCheckpoint returns metadata for a single visual checkpoint by ID.
func (c *Controller) GetVisualCheckpoint(id string) (VisualCheckpoint, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	c.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return VisualCheckpoint{}, ErrCheckpointNotFound
	}
	if err != nil {
		return VisualCheckpoint{}, err
	}
	if rec.Kind != visionCheckpointRecordKind {
		return VisualCheckpoint{}, ErrCheckpointNotFound
	}

	var cp VisualCheckpoint
	if err := json.Unmarshal(rec.Result, &cp); err != nil {
		return VisualCheckpoint{}, err
	}
	if cp.ID == "" {
		cp.ID = rec.ID
	}
	if cp.CapturedAt.IsZero() {
		cp.CapturedAt = rec.CreatedAt
	}
	return cloneVisualCheckpoint(cp), nil
}

// ReadVisualCheckpointImage returns the stored image bytes and MIME content type
// for a visual checkpoint. The ID must be 32 lowercase hexadecimal characters.
func (c *Controller) ReadVisualCheckpointImage(id string) ([]byte, string, error) {
	if !isHex32(id) {
		return nil, "", errors.New("visual checkpoint id must be 32 lowercase hexadecimal characters")
	}
	cp, err := c.GetVisualCheckpoint(id)
	if err != nil {
		return nil, "", err
	}
	if !isHex32(cp.ID) {
		return nil, "", errors.New("visual checkpoint id must be 32 lowercase hexadecimal characters")
	}

	if !c.usesDiskVisionStorage() {
		ms := visionMemoryStoreFor(c)
		ms.mu.RLock()
		blob, ok := ms.blobs[cp.ID]
		ms.mu.RUnlock()
		if !ok {
			return nil, "", ErrCheckpointNotFound
		}
		return slices.Clone(blob.data), blob.contentType, nil
	}

	src, err := c.visionImagePath(cp.ID, cp.ContentType)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", ErrCheckpointNotFound
		}
		return nil, "", err
	}
	return data, cp.ContentType, nil
}
