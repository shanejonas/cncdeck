package carvera

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"cncdeck/simulator"
)

func testMinimalJPEG(tag byte) []byte {
	return []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x06, 'J', 'F', tag, 0x00, 0xFF, 0xD9}
}

func TestParseMPJPEGFrames(t *testing.T) {
	f1 := testMinimalJPEG('1')
	f2 := testMinimalJPEG('2')
	bad := []byte("not-a-jpeg!!")

	var raw bytes.Buffer
	fmt.Fprintf(&raw, "--ffmpeg\r\nContent-type: image/jpeg\r\nContent-length: %d\r\n\r\n", len(f1))
	raw.Write(f1)
	raw.WriteString("\r\n")
	// Invalid JPEG payload should be skipped without aborting the stream.
	fmt.Fprintf(&raw, "--ffmpeg\r\nContent-type: image/jpeg\r\nContent-length: %d\r\n\r\n", len(bad))
	raw.Write(bad)
	raw.WriteString("\r\n")
	fmt.Fprintf(&raw, "--ffmpeg\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(f2))
	raw.Write(f2)
	raw.WriteString("\r\n--ffmpeg--\r\n")

	var got [][]byte
	err := parseMPJPEGFrames(&raw, func(frame []byte) bool {
		got = append(got, append([]byte(nil), frame...))
		return true
	})
	if err != nil && err.Error() != "EOF" {
		t.Fatalf("unexpected parseMPJPEGFrames error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 valid JPEG frames, got %d", len(got))
	}
	if !bytes.Equal(got[0], f1) || !bytes.Equal(got[1], f2) {
		t.Fatalf("parsed frame bytes mismatch")
	}
}

func TestCameraHubSimFanOutSnapshotAndIdleShutdown(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Capability:   Simulation,
		Database:     filepath.Join(dir, "state.db"),
		CameraSource: "sim://",
		PollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("open sim controller: %v", err)
	}
	defer c.Close()

	// Use short idle grace in test so shutdown is verified quickly.
	c.camera.mu.Lock()
	c.camera.idleGrace = 80 * time.Millisecond
	c.camera.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sub1, err := c.SubscribeCameraStream(ctx, "", 10)
	if err != nil {
		t.Fatalf("subscribe 1: %v", err)
	}
	sub2, err := c.SubscribeCameraStream(ctx, "", 10)
	if err != nil {
		t.Fatalf("subscribe 2: %v", err)
	}

	waitFrame := func(name string, sub *CameraSubscription) CameraFrame {
		t.Helper()
		select {
		case f, ok := <-sub.Frames():
			if !ok {
				t.Fatalf("%s channel closed before frame", name)
			}
			if !isValidJPEG(f.Data) {
				t.Fatalf("%s delivered invalid JPEG (%d bytes)", name, len(f.Data))
			}
			return f
		case <-time.After(3 * time.Second):
			t.Fatalf("%s timed out waiting for frame", name)
			return CameraFrame{}
		}
	}

	f1 := waitFrame("sub1", sub1)
	f2 := waitFrame("sub2", sub2)
	if f1.ContentType != "image/jpeg" || f2.ContentType != "image/jpeg" {
		t.Fatalf("expected image/jpeg frames, got %q / %q", f1.ContentType, f2.ContentType)
	}

	st := c.CameraStreamStatus()
	if !st.Capturing || st.Subscribers != 2 || st.FrameCount == 0 {
		t.Fatalf("unexpected active hub status: %+v", st)
	}

	// LiveCameraSnapshot serves directly from the hub's RAM buffer while active.
	snap, ct, err := c.LiveCameraSnapshot(context.Background(), "sim://")
	if err != nil || ct != "image/jpeg" || !isValidJPEG(snap) {
		t.Fatalf("LiveCameraSnapshot while hub active failed: ct=%q len=%d err=%v", ct, len(snap), err)
	}

	// Closing both subscribers triggers idle auto-shutdown after grace period.
	sub1.Close()
	sub2.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st = c.CameraStreamStatus()
		if !st.Capturing && st.Subscribers == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("camera hub did not shut down after idle grace: %+v", c.CameraStreamStatus())
}

func TestCameraHubHTTPFanOutAndSourceConflict(t *testing.T) {
	var hits atomic.Int32
	jpegBytes := testMinimalJPEG('H')
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	}))
	defer camSrv.Close()

	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Capability:      Simulation,
		Database:        filepath.Join(dir, "state.db"),
		SimulatorFaults: simulator.Faults{},
		PollInterval:    50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("open controller: %v", err)
	}
	defer c.Close()

	c.camera.mu.Lock()
	c.camera.idleGrace = 50 * time.Millisecond
	c.camera.mu.Unlock()

	sub1, err := c.SubscribeCameraStream(context.Background(), camSrv.URL, 10)
	if err != nil {
		t.Fatalf("sub1: %v", err)
	}
	defer sub1.Close()

	sub2, err := c.SubscribeCameraStream(context.Background(), camSrv.URL, 10)
	if err != nil {
		t.Fatalf("sub2: %v", err)
	}
	defer sub2.Close()

	for i, sub := range []*CameraSubscription{sub1, sub2} {
		select {
		case f := <-sub.Frames():
			if !bytes.Equal(f.Data, jpegBytes) {
				t.Fatalf("sub %d bytes mismatch", i+1)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("sub %d timed out", i+1)
		}
	}

	// Snapshot hits hub RAM directly without triggering an extra HTTP request.
	beforeHits := hits.Load()
	snap, ct, err := c.LiveCameraSnapshot(context.Background(), camSrv.URL)
	if err != nil || ct != "image/jpeg" || !bytes.Equal(snap, jpegBytes) {
		t.Fatalf("LiveCameraSnapshot during HTTP hub failed: ct=%q err=%v", ct, err)
	}
	if afterHits := hits.Load(); afterHits > beforeHits+1 {
		t.Fatalf("expected snapshot to use hub RAM without extra HTTP hits (before=%d after=%d)", beforeHits, afterHits)
	}

	// Subscribing to a conflicting source while active fails cleanly.
	if _, err := c.SubscribeCameraStream(context.Background(), "sim://", 10); err == nil {
		t.Fatalf("expected conflict error when subscribing to a different source while active")
	}
}

func TestCameraHubServesRecentFrameAfterStopAndHubFedRecorderNotUSBOwned(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Capability:   Simulation,
		Database:     filepath.Join(dir, "state.db"),
		CameraSource: "avfoundation://0",
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("open controller: %v", err)
	}
	defer c.Close()

	// Seed a fresh frame on cameraHub right after capturing stopped (post-recording MP4 close window).
	jpegBytes := testMinimalJPEG('R')
	c.camera.mu.Lock()
	c.camera.capturing = false
	c.camera.activeSource = "avfoundation://0"
	c.camera.latestFrame = CameraFrame{
		Data:        jpegBytes,
		ContentType: "image/jpeg",
		CapturedAt:  time.Now(),
	}
	c.camera.mu.Unlock()

	data, ct, handled, err := c.camera.snapshotIfActive(context.Background(), "avfoundation://0", 3*time.Second)
	if err != nil || !handled || ct != "image/jpeg" || !bytes.Equal(data, jpegBytes) {
		t.Fatalf("expected recent cached frame after hub stop, got handled=%v ct=%q len=%d err=%v", handled, ct, len(data), err)
	}

	// Simulate an active mediaRecorder session finalizing on a controller that uses cameraHub.
	c.media.mu.Lock()
	c.media.active = &activeMediaSession{
		cameraSource:   "avfoundation://0",
		hubFed:         true,
		latestSnapPath: filepath.Join(dir, "missing-latest.jpg"),
	}
	c.media.mu.Unlock()
	defer func() {
		c.media.mu.Lock()
		c.media.active = nil
		c.media.mu.Unlock()
	}()

	_, _, ok, usbOwned := c.media.liveSnapshot(context.Background())
	if ok || usbOwned {
		t.Fatalf("expected hub-fed mediaRecorder not to claim direct USB ownership (ok=%v usbOwned=%v)", ok, usbOwned)
	}
}
