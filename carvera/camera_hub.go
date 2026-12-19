package carvera

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/textproto"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	cameraHubDefaultUSBFPS  = 15
	cameraHubDefaultPollFPS = 10
	cameraHubMinFPS         = 1
	cameraHubMaxFPS         = 30
	cameraHubMaxSubscribers = 16
	cameraHubIdleGrace      = 8 * time.Second
	cameraHubFPSWindow      = 2 * time.Second
)

// CameraFrame is a single complete JPEG frame distributed by the camera hub.
type CameraFrame struct {
	Data        []byte
	ContentType string
	CapturedAt  time.Time
	Seq         uint64
}

// CameraStreamStatus reports live state for the single-owner camera hub.
type CameraStreamStatus struct {
	Capturing   bool       `json:"capturing"`
	Source      string     `json:"source,omitempty"`
	Backend     string     `json:"backend,omitempty"`
	Subscribers int        `json:"subscribers"`
	FrameCount  uint64     `json:"frame_count"`
	FPS         float64    `json:"fps"`
	LastFrameAt *time.Time `json:"last_frame_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
}

// CameraSubscription receives live JPEG frames from Controller's single-owner camera hub.
type CameraSubscription struct {
	id          uint64
	hub         *cameraHub
	ch          chan CameraFrame
	done        chan struct{}
	minInterval time.Duration
	nextDue     time.Time
	closeOnce   sync.Once

	mu  sync.Mutex
	err error
}

// Frames returns a 1-slot channel receiving the newest JPEG frame.
// Older unread frames are replaced so slow consumers never stall capture or MP4 recording.
func (s *CameraSubscription) Frames() <-chan CameraFrame {
	return s.ch
}

// Done is closed when the subscription ends (either closed by caller or hub closed).
func (s *CameraSubscription) Done() <-chan struct{} {
	return s.done
}

// Err returns the terminal error, if any, when the subscription ended due to capture failure.
func (s *CameraSubscription) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close detaches this subscriber from the camera hub and releases resources.
func (s *CameraSubscription) Close() {
	s.closeOnce.Do(func() {
		if s.hub != nil {
			s.hub.unsubscribe(s.id)
		}
		close(s.done)
	})
}

func (s *CameraSubscription) setErr(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
}

type cameraHub struct {
	ctrl      *Controller
	idleGrace time.Duration

	mu           sync.Mutex
	closed       bool
	nextSubID    uint64
	subs         map[uint64]*CameraSubscription
	activeSource string
	activeKind   string
	gen          uint64
	capturing    bool
	runCancel    context.CancelFunc
	runDone      chan struct{}
	idleTimer    *time.Timer
	frameCond    *sync.Cond

	latestFrame CameraFrame
	frameCount  uint64
	frameTimes  []time.Time
	lastErr     string
	lastErrGen  uint64
}

func newCameraHub(c *Controller) *cameraHub {
	h := &cameraHub{
		ctrl:      c,
		idleGrace: cameraHubIdleGrace,
		subs:      make(map[uint64]*CameraSubscription),
	}
	h.frameCond = sync.NewCond(&h.mu)
	return h
}

func normalizeCameraHubSource(raw string) (source, backend, spec string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", "", errors.New("camera source is not configured")
	}
	if strings.HasPrefix(trimmed, "sim://") {
		return trimmed, "sim", trimmed, nil
	}
	backend, spec, err = ParseCameraSource(trimmed)
	if err != nil {
		return "", "", "", err
	}
	return trimmed, backend, spec, nil
}

func clampCameraFPS(fps, fallback int) int {
	if fps <= 0 {
		fps = fallback
	}
	if fps < cameraHubMinFPS {
		return cameraHubMinFPS
	}
	if fps > cameraHubMaxFPS {
		return cameraHubMaxFPS
	}
	return fps
}

// SubscribeCameraStream attaches a live frame subscriber to the controller's
// single-owner camera hub. Multiple browser streams, snapshots, and flight MP4
// recordings share one capture pipeline without competing for the USB device.
func (c *Controller) SubscribeCameraStream(ctx context.Context, fallbackSource string, maxFPS int) (*CameraSubscription, error) {
	if c == nil || c.camera == nil {
		return nil, errors.New("camera hub is not initialized")
	}
	src := strings.TrimSpace(fallbackSource)
	if src == "" {
		src = strings.TrimSpace(c.cfg.CameraSource)
	}
	return c.camera.subscribe(ctx, src, maxFPS)
}

// CameraStreamStatus returns the current status of the single-owner camera hub.
func (c *Controller) CameraStreamStatus() CameraStreamStatus {
	if c == nil || c.camera == nil {
		return CameraStreamStatus{}
	}
	return c.camera.status()
}

func (h *cameraHub) status() CameraStreamStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	st := CameraStreamStatus{
		Capturing:   h.capturing,
		Source:      h.activeSource,
		Backend:     h.activeKind,
		Subscribers: len(h.subs),
		FrameCount:  h.frameCount,
		FPS:         h.computeFPSLocked(now),
		LastError:   h.lastErr,
	}
	if !h.latestFrame.CapturedAt.IsZero() {
		ts := h.latestFrame.CapturedAt.UTC()
		st.LastFrameAt = &ts
	}
	return st
}

func (h *cameraHub) computeFPSLocked(now time.Time) float64 {
	cutoff := now.Add(-cameraHubFPSWindow)
	keep := 0
	for keep < len(h.frameTimes) && h.frameTimes[keep].Before(cutoff) {
		keep++
	}
	if keep > 0 {
		h.frameTimes = h.frameTimes[keep:]
	}
	n := len(h.frameTimes)
	if n < 2 {
		return 0
	}
	span := h.frameTimes[n-1].Sub(h.frameTimes[0]).Seconds()
	if span <= 0.05 {
		return 0
	}
	fps := float64(n-1) / span
	return math.Round(fps*10) / 10
}

func (h *cameraHub) subscribe(ctx context.Context, rawSource string, maxFPS int) (*CameraSubscription, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	source, backend, spec, err := normalizeCameraHubSource(rawSource)
	if err != nil {
		return nil, err
	}
	if backend == "sim" && (h.ctrl == nil || h.ctrl.Simulator() == nil) {
		return nil, errors.New("sim:// camera requires an attached simulator")
	}

	defaultFPS := cameraHubDefaultUSBFPS
	if backend == "sim" || backend == "http" {
		defaultFPS = cameraHubDefaultPollFPS
	}
	fps := clampCameraFPS(maxFPS, defaultFPS)

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, errors.New("camera hub is closed")
	}
	if len(h.subs) >= cameraHubMaxSubscribers {
		h.mu.Unlock()
		return nil, fmt.Errorf("camera stream subscriber limit reached (%d)", cameraHubMaxSubscribers)
	}

	// If another source is running with active subscribers, reject rather than tearing
	// down another viewer/recording. If it is only sitting in idle grace (0 subscribers),
	// stop the old worker cleanly and switch to the requested source.
	if h.capturing && h.activeSource != source {
		if len(h.subs) > 0 {
			other := h.activeKind
			h.mu.Unlock()
			return nil, fmt.Errorf("camera hub is already streaming %s source", other)
		}
		h.stopWorkerLocked()
	}

	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}

	h.nextSubID++
	sub := &CameraSubscription{
		id:          h.nextSubID,
		hub:         h,
		ch:          make(chan CameraFrame, 1),
		done:        make(chan struct{}),
		minInterval: time.Second / time.Duration(fps),
	}
	h.subs[sub.id] = sub

	// Seed immediately if we already have a fresh frame for this source.
	if h.activeSource == source && len(h.latestFrame.Data) > 0 && time.Since(h.latestFrame.CapturedAt) <= 3*time.Second {
		seed := h.latestFrame
		seed.Data = slices.Clone(seed.Data)
		sub.ch <- seed
		sub.nextDue = time.Now().Add(sub.minInterval)
	}

	if !h.capturing {
		h.startWorkerLocked(source, backend, spec, fps)
	}
	h.mu.Unlock()

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				sub.Close()
			case <-sub.done:
			}
		}()
	}

	return sub, nil
}

func (h *cameraHub) unsubscribe(id uint64) {
	h.mu.Lock()
	sub, ok := h.subs[id]
	if !ok {
		h.mu.Unlock()
		return
	}
	delete(h.subs, id)
	close(sub.ch)

	if len(h.subs) == 0 && h.capturing && !h.closed {
		gen := h.gen
		grace := h.idleGrace
		if grace <= 0 {
			h.stopWorkerLocked()
		} else {
			if h.idleTimer != nil {
				h.idleTimer.Stop()
			}
			h.idleTimer = time.AfterFunc(grace, func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				if h.gen == gen && len(h.subs) == 0 && h.capturing {
					h.stopWorkerLocked()
				}
			})
		}
	}
	h.mu.Unlock()
}

// snapshotIfActive serves a JPEG frame directly from RAM whenever the camera hub
// is actively capturing (or warming up for) the requested source. Returning handled=false
// tells LiveCameraSnapshot to use its normal idle / fallback path.
func (h *cameraHub) snapshotIfActive(ctx context.Context, rawSource string, maxAge time.Duration) ([]byte, string, bool, error) {
	source := strings.TrimSpace(rawSource)
	if source == "" && h.ctrl != nil {
		source = strings.TrimSpace(h.ctrl.cfg.CameraSource)
	}
	if source == "" {
		return nil, "", false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if maxAge <= 0 {
		maxAge = 3 * time.Second
	}

	h.mu.Lock()
	if h.activeSource == source && len(h.latestFrame.Data) > 0 && time.Since(h.latestFrame.CapturedAt) <= maxAge {
		data := slices.Clone(h.latestFrame.Data)
		ct := h.latestFrame.ContentType
		h.mu.Unlock()
		return data, ct, true, nil
	}
	if !h.capturing || h.activeSource != source {
		h.mu.Unlock()
		return nil, "", false, nil
	}
	isUSB := h.activeKind == "avfoundation" || h.activeKind == "v4l2"
	if !isUSB {
		h.mu.Unlock()
		return nil, "", false, nil
	}
	gen := h.gen
	h.mu.Unlock()

	// USB capture is actively starting up: wait up to 2.5 s for the first frame
	// instead of launching a competing USB capture process.
	deadline := time.Now().Add(2500 * time.Millisecond)
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		h.mu.Lock()
		if !h.capturing || h.activeSource != source || h.gen != gen {
			lastErr := h.lastErr
			h.mu.Unlock()
			if lastErr != "" {
				return nil, "", true, errors.New(lastErr)
			}
			return nil, "", false, nil
		}
		if len(h.latestFrame.Data) > 0 && time.Since(h.latestFrame.CapturedAt) <= maxAge {
			data := slices.Clone(h.latestFrame.Data)
			ct := h.latestFrame.ContentType
			h.mu.Unlock()
			return data, ct, true, nil
		}
		h.mu.Unlock()

		if time.Now().After(deadline) {
			return nil, "", true, errors.New("camera stream is warming up; no frame available yet")
		}
		select {
		case <-ctx.Done():
			return nil, "", true, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (h *cameraHub) startWorkerLocked(source, backend, spec string, requestedFPS int) {
	if h.runCancel != nil {
		h.runCancel()
	}
	h.gen++
	gen := h.gen
	h.activeSource = source
	h.activeKind = backend
	h.capturing = true
	h.lastErr = ""
	h.frameTimes = nil

	captureFPS := cameraHubDefaultUSBFPS
	if backend == "sim" || backend == "http" {
		captureFPS = clampCameraFPS(requestedFPS, cameraHubDefaultPollFPS)
		if captureFPS > 15 {
			captureFPS = 15
		}
	} else {
		if h.ctrl != nil && h.ctrl.media != nil {
			pol := h.ctrl.media.effectivePolicy()
			if pol.VideoFPS > captureFPS {
				captureFPS = clampCameraFPS(pol.VideoFPS, cameraHubDefaultUSBFPS)
			}
		}
		if requestedFPS > captureFPS {
			captureFPS = clampCameraFPS(requestedFPS, cameraHubDefaultUSBFPS)
		}
	}

	parentCtx := context.Background()
	if h.ctrl != nil && h.ctrl.ctx != nil {
		parentCtx = h.ctrl.ctx
	}
	runCtx, runCancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	h.runCancel = runCancel
	h.runDone = done

	go func() {
		defer close(done)
		defer func() {
			h.mu.Lock()
			if h.gen == gen {
				h.capturing = false
				h.runCancel = nil
				h.runDone = nil
			}
			h.frameCond.Broadcast()
			h.mu.Unlock()
		}()

		switch backend {
		case "sim":
			h.runPollLoop(runCtx, gen, captureFPS, func(context.Context) ([]byte, string, error) {
				return h.ctrl.renderSimCameraSnapshot()
			})
		case "http":
			h.runPollLoop(runCtx, gen, captureFPS, func(fetchCtx context.Context) ([]byte, string, error) {
				return fetchHTTPVisionImage(fetchCtx, spec)
			})
		case "avfoundation", "v4l2":
			h.runUSBCaptureLoop(runCtx, gen, backend, spec, captureFPS)
		default:
			h.recordError(gen, fmt.Errorf("unsupported camera backend %q", backend))
		}
	}()
}

func (h *cameraHub) stopWorkerLocked() {
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
	if h.runCancel != nil {
		h.runCancel()
		h.runCancel = nil
	}
	h.capturing = false
}

func (h *cameraHub) close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
	cancel := h.runCancel
	done := h.runDone
	h.runCancel = nil
	h.capturing = false
	for id, sub := range h.subs {
		delete(h.subs, id)
		close(sub.ch)
	}
	h.frameCond.Broadcast()
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(4 * time.Second):
		}
	}
}

func (h *cameraHub) publishFrame(gen uint64, data []byte, contentType string) {
	if len(data) == 0 || contentType == "" {
		return
	}
	now := time.Now()

	h.mu.Lock()
	if h.closed || h.gen != gen {
		h.mu.Unlock()
		return
	}
	h.frameCount++
	frame := CameraFrame{
		Data:        slices.Clone(data),
		ContentType: contentType,
		CapturedAt:  now,
		Seq:         h.frameCount,
	}
	h.latestFrame = frame
	h.lastErr = ""
	h.frameTimes = append(h.frameTimes, now)
	if len(h.frameTimes) > 120 {
		h.frameTimes = h.frameTimes[len(h.frameTimes)-90:]
	}

	const pacingTolerance = 12 * time.Millisecond
	for _, sub := range h.subs {
		if !sub.nextDue.IsZero() && now.Add(pacingTolerance).Before(sub.nextDue) {
			continue
		}
		delivered := CameraFrame{
			Data:        frame.Data,
			ContentType: frame.ContentType,
			CapturedAt:  frame.CapturedAt,
			Seq:         frame.Seq,
		}
		advanceDue := func() {
			if sub.nextDue.IsZero() {
				sub.nextDue = now.Add(sub.minInterval)
				return
			}
			sub.nextDue = sub.nextDue.Add(sub.minInterval)
			if sub.nextDue.Before(now.Add(-sub.minInterval)) {
				sub.nextDue = now.Add(sub.minInterval)
			}
		}
		// Replace any unread older frame so slow viewers never block capture.
		select {
		case sub.ch <- delivered:
			advanceDue()
		default:
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- delivered:
				advanceDue()
			default:
			}
		}
	}
	h.frameCond.Broadcast()
	h.mu.Unlock()
}

func (h *cameraHub) recordError(gen uint64, err error) {
	if err == nil {
		return
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 256 {
		msg = msg[:256]
	}
	h.mu.Lock()
	if h.gen == gen {
		h.lastErr = msg
		h.lastErrGen = gen
		for _, sub := range h.subs {
			sub.setErr(err)
		}
	}
	h.frameCond.Broadcast()
	h.mu.Unlock()
}

func (h *cameraHub) runPollLoop(ctx context.Context, gen uint64, fps int, fetch func(context.Context) ([]byte, string, error)) {
	interval := time.Second / time.Duration(clampCameraFPS(fps, cameraHubDefaultPollFPS))
	if interval < 33*time.Millisecond {
		interval = 33 * time.Millisecond
	}
	backoff := 250 * time.Millisecond

	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		data, ct, err := fetch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			h.recordError(gen, err)
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if backoff < 2*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 250 * time.Millisecond
		if len(data) > 0 && ct == "image/jpeg" {
			h.publishFrame(gen, data, ct)
		}
		sleep := interval - time.Since(started)
		if sleep > 0 {
			timer := time.NewTimer(sleep)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (h *cameraHub) runUSBCaptureLoop(ctx context.Context, gen uint64, backend, spec string, fps int) {
	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		h.recordError(gen, fmt.Errorf("ffmpeg is required for %s camera streaming: %w", backend, err))
		return
	}

	modes := [][]string{{}}
	if backend == "avfoundation" {
		modes = [][]string{
			{"-framerate", "30", "-video_size", "1920x1080", "-pixel_format", "uyvy422"},
			{"-framerate", "30", "-video_size", "1920x1080", "-pixel_format", "nv12"},
			{"-framerate", "30", "-video_size", "1280x720", "-pixel_format", "uyvy422"},
			{"-framerate", "30", "-video_size", "640x480", "-pixel_format", "uyvy422"},
			{"-framerate", "30"},
		}
	}

	preferredMode := 0
	backoff := 500 * time.Millisecond

	for ctx.Err() == nil {
		gotFrame := false
		var cycleErr error

		for offset := 0; offset < len(modes); offset++ {
			if ctx.Err() != nil {
				return
			}
			idx := (preferredMode + offset) % len(modes)
			delivered, runErr := h.runUSBCaptureOnce(ctx, gen, ffmpegPath, backend, spec, modes[idx], fps)
			if delivered {
				preferredMode = idx
				gotFrame = true
				backoff = 500 * time.Millisecond
				if runErr != nil && ctx.Err() == nil {
					h.recordError(gen, runErr)
				}
				break
			}
			if runErr != nil && cycleErr == nil {
				cycleErr = runErr
			}
		}

		if ctx.Err() != nil {
			return
		}
		if !gotFrame && cycleErr != nil {
			h.recordError(gen, cycleErr)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if backoff < 3*time.Second {
			backoff *= 2
		}
	}
}

func (h *cameraHub) runUSBCaptureOnce(ctx context.Context, gen uint64, ffmpegPath, backend, spec string, inputMode []string, fps int) (delivered bool, err error) {
	usbCameraCaptureMu.Lock()
	if !usbCameraLastStopAt.IsZero() {
		if wait := mediaUSBReopenSettleDelay - time.Since(usbCameraLastStopAt); wait > 0 {
			usbCameraCaptureMu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, ctx.Err()
			case <-timer.C:
			}
			usbCameraCaptureMu.Lock()
		}
	}

	args := []string{"-nostdin", "-loglevel", "error", "-f", backend}
	args = append(args, inputMode...)
	args = append(args,
		"-i", spec,
		"-vf", fmt.Sprintf("fps=%d,scale='min(1920,iw)':-2", fps),
		"-q:v", "4",
		"-f", "mpjpeg",
		"pipe:1",
	)

	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	stdout, pipeErr := cmd.StdoutPipe()
	if pipeErr != nil {
		usbCameraCaptureMu.Unlock()
		return false, fmt.Errorf("ffmpeg camera stdout pipe: %w", pipeErr)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if startErr := cmd.Start(); startErr != nil {
		usbCameraCaptureMu.Unlock()
		return false, fmt.Errorf("start ffmpeg camera stream: %w", startErr)
	}
	// Release usbCameraCaptureMu once ffmpeg has launched so LiveCameraSnapshot
	// sees the active hub without blocking; stop timestamp is recorded on exit.
	usbCameraCaptureMu.Unlock()

	defer func() {
		_ = stdout.Close()
		waitErr := cmd.Wait()
		noteUSBCameraStopped()
		if err == nil && waitErr != nil && ctx.Err() == nil {
			msg := strings.TrimSpace(stderrBuf.String())
			if len(msg) > 256 {
				msg = msg[:256]
			}
			if msg != "" {
				err = fmt.Errorf("camera stream exited: %s", msg)
			} else {
				err = fmt.Errorf("camera stream exited: %w", waitErr)
			}
		}
	}()

	parseErr := parseMPJPEGFrames(stdout, func(frame []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		delivered = true
		h.publishFrame(gen, frame, "image/jpeg")
		return true
	})
	if parseErr != nil && !errors.Is(parseErr, io.EOF) && ctx.Err() == nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			if len(msg) > 256 {
				msg = msg[:256]
			}
			return delivered, fmt.Errorf("camera stream error: %s", msg)
		}
		return delivered, parseErr
	}
	if !delivered && ctx.Err() == nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			if len(msg) > 256 {
				msg = msg[:256]
			}
			return false, fmt.Errorf("camera stream failed: %s", msg)
		}
		return false, errors.New("camera stream ended before delivering a frame")
	}
	return delivered, nil
}

// parseMPJPEGFrames parses an ffmpeg `-f mpjpeg` multipart JPEG stream using
// explicit Content-Length headers, invoking onFrame for every valid JPEG image.
func parseMPJPEGFrames(r io.Reader, onFrame func([]byte) bool) error {
	br := bufio.NewReaderSize(r, 256*1024)
	tp := textproto.NewReader(br)

	for {
		line, err := tp.ReadLine()
		if err != nil {
			return err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || !strings.HasPrefix(trimmed, "--") {
			continue
		}
		if strings.HasSuffix(trimmed, "--") && len(trimmed) > 4 {
			return io.EOF
		}

		hdrs, err := tp.ReadMIMEHeader()
		if err != nil {
			return err
		}
		rawLen := strings.TrimSpace(hdrs.Get("Content-Length"))
		if rawLen == "" {
			return errors.New("mpjpeg part missing Content-Length header")
		}
		n, err := strconv.Atoi(rawLen)
		if err != nil || n <= 0 || n > visionMaxImageBytes {
			return fmt.Errorf("invalid mpjpeg frame length %q", rawLen)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(br, buf); err != nil {
			return err
		}
		if !isValidJPEG(buf) {
			continue
		}
		if !onFrame(buf) {
			return nil
		}
	}
}
