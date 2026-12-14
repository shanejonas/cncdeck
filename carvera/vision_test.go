package carvera

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 200, G: 80, B: 40, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode test JPEG: %v", err)
	}
	return buf.Bytes()
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 30, G: 180, B: 90, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test PNG: %v", err)
	}
	return buf.Bytes()
}

func makeTestWebP() []byte {
	// Minimal RIFF/WEBP payload for content-type and byte round-trip checks.
	return []byte("RIFF\x14\x00\x00\x00WEBPVP8 \x08\x00\x00\x00\x30\x01\x00\x9d\x01\x2a\x01\x00")
}

func openVisionTestController(t *testing.T, dbPath string) *Controller {
	t.Helper()
	ctx := context.Background()
	toolNum := 3
	c, err := Open(ctx, Config{
		Database:        dbPath,
		Timeout:         2 * time.Second,
		PollInterval:    50 * time.Millisecond,
		SimulatorFaults: simulator.Faults{ToolNumber: &toolNum},
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(c.Close)
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	return c
}

func TestVisionCaptureListFilterReadAndEventMemoryStore(t *testing.T) {
	ctx := context.Background()
	c := openVisionTestController(t, ":memory:")

	jpegBytes := makeTestJPEG(t)
	pngBytes := makeTestPNG(t)
	webpBytes := makeTestWebP()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpegBytes)
		case "/png":
			w.Header().Set("Content-Type", "image/png; charset=binary")
			_, _ = w.Write(pngBytes)
		case "/webp":
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write(webpBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	cp1, err := c.CaptureVisualCheckpoint(ctx, srv.URL+"/jpg", CaptureCheckpointRequest{
		Stage:        VisionStagePreProbe,
		JobID:        "job-alpha",
		SetupSheetID: "sheet-1",
		OperationID:  "op-1",
		Notes:        "stock clamped before probing",
	})
	if err != nil {
		t.Fatalf("CaptureVisualCheckpoint (jpg) failed: %v", err)
	}

	if !isHex32(cp1.ID) {
		t.Fatalf("expected 32-hex ID, got %q", cp1.ID)
	}
	if cp1.Stage != VisionStagePreProbe || cp1.JobID != "job-alpha" || cp1.SetupSheetID != "sheet-1" || cp1.OperationID != "op-1" {
		t.Fatalf("unexpected checkpoint metadata: %+v", cp1)
	}
	if cp1.ContentType != "image/jpeg" || cp1.Bytes != len(jpegBytes) {
		t.Fatalf("unexpected content metadata: type=%q bytes=%d want=%d", cp1.ContentType, cp1.Bytes, len(jpegBytes))
	}
	wantSum := sha256.Sum256(jpegBytes)
	if cp1.SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("sha256 mismatch: got %q want %q", cp1.SHA256, hex.EncodeToString(wantSum[:]))
	}
	if cp1.MachineState == "" || len(cp1.MachinePosition) < 3 {
		t.Fatalf("expected machine status snapshot, got state=%q pos=%v", cp1.MachineState, cp1.MachinePosition)
	}
	if cp1.ActiveTool == nil || *cp1.ActiveTool != 3 {
		t.Fatalf("expected active tool 3, got %v", cp1.ActiveTool)
	}

	// Verify "vision_checkpoint" SSE event was published.
	deadline := time.After(2 * time.Second)
	var seenEvent bool
	for !seenEvent {
		select {
		case ev := <-events:
			if ev.Kind == "vision_checkpoint" {
				var decoded VisualCheckpoint
				if err := json.Unmarshal(ev.Data, &decoded); err != nil {
					t.Fatalf("unmarshal vision_checkpoint event: %v", err)
				}
				if decoded.ID == cp1.ID && decoded.SHA256 == cp1.SHA256 {
					seenEvent = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for vision_checkpoint SSE event")
		}
	}

	// Ensure distinct timestamps so newest-first ordering is deterministic.
	time.Sleep(5 * time.Millisecond)
	cp2, err := c.CaptureVisualCheckpoint(ctx, srv.URL+"/png", CaptureCheckpointRequest{
		Stage: VisionStagePostToolChange,
		JobID: "job-beta",
		Notes: "tool 2 loaded",
	})
	if err != nil {
		t.Fatalf("CaptureVisualCheckpoint (png) failed: %v", err)
	}

	time.Sleep(5 * time.Millisecond)
	cp3, err := c.CaptureVisualCheckpoint(ctx, srv.URL+"/webp", CaptureCheckpointRequest{
		Stage: "", // defaults to manual
		JobID: "job-alpha",
	})
	if err != nil {
		t.Fatalf("CaptureVisualCheckpoint (webp) failed: %v", err)
	}
	if cp3.Stage != VisionStageManual {
		t.Fatalf("expected empty stage to default to %q, got %q", VisionStageManual, cp3.Stage)
	}

	// List all checkpoints: newest first.
	all, err := c.ListVisualCheckpoints("")
	if err != nil {
		t.Fatalf("ListVisualCheckpoints failed: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 checkpoints, got %d", len(all))
	}
	if all[0].ID != cp3.ID || all[1].ID != cp2.ID || all[2].ID != cp1.ID {
		t.Fatalf("expected newest-first order [%s, %s, %s], got [%s, %s, %s]",
			cp3.ID, cp2.ID, cp1.ID, all[0].ID, all[1].ID, all[2].ID)
	}

	// Filter by jobID.
	alphaOnly, err := c.ListVisualCheckpoints("job-alpha")
	if err != nil {
		t.Fatalf("ListVisualCheckpoints(job-alpha) failed: %v", err)
	}
	if len(alphaOnly) != 2 || alphaOnly[0].ID != cp3.ID || alphaOnly[1].ID != cp1.ID {
		t.Fatalf("unexpected job-alpha filtered list: %+v", alphaOnly)
	}

	emptyFilter, err := c.ListVisualCheckpoints("job-does-not-exist")
	if err != nil {
		t.Fatalf("ListVisualCheckpoints(nonexistent) failed: %v", err)
	}
	if len(emptyFilter) != 0 {
		t.Fatalf("expected empty list for nonexistent job, got %d", len(emptyFilter))
	}

	// GetVisualCheckpoint + ReadVisualCheckpointImage round-trips.
	got1, err := c.GetVisualCheckpoint(cp1.ID)
	if err != nil {
		t.Fatalf("GetVisualCheckpoint failed: %v", err)
	}
	if got1.ID != cp1.ID || got1.SHA256 != cp1.SHA256 {
		t.Fatalf("GetVisualCheckpoint mismatch: %+v", got1)
	}

	img1, ct1, err := c.ReadVisualCheckpointImage(cp1.ID)
	if err != nil {
		t.Fatalf("ReadVisualCheckpointImage(cp1) failed: %v", err)
	}
	if ct1 != "image/jpeg" || !bytes.Equal(img1, jpegBytes) {
		t.Fatalf("jpeg readback mismatch: ct=%q len=%d", ct1, len(img1))
	}

	img2, ct2, err := c.ReadVisualCheckpointImage(cp2.ID)
	if err != nil {
		t.Fatalf("ReadVisualCheckpointImage(cp2) failed: %v", err)
	}
	if ct2 != "image/png" || !bytes.Equal(img2, pngBytes) {
		t.Fatalf("png readback mismatch: ct=%q len=%d", ct2, len(img2))
	}

	img3, ct3, err := c.ReadVisualCheckpointImage(cp3.ID)
	if err != nil {
		t.Fatalf("ReadVisualCheckpointImage(cp3) failed: %v", err)
	}
	if ct3 != "image/webp" || !bytes.Equal(img3, webpBytes) {
		t.Fatalf("webp readback mismatch: ct=%q len=%d", ct3, len(img3))
	}
}

func TestVisionDiskPersistenceAndPermissions(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "cncdeck.db")
	c := openVisionTestController(t, dbPath)

	pngBytes := makeTestPNG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	cp, err := c.CaptureVisualCheckpoint(ctx, srv.URL, CaptureCheckpointRequest{
		Stage: VisionStagePreStart,
		JobID: "job-disk",
	})
	if err != nil {
		t.Fatalf("CaptureVisualCheckpoint (disk) failed: %v", err)
	}

	visionDir := filepath.Join(tmpDir, "vision")
	dirInfo, err := os.Stat(visionDir)
	if err != nil {
		t.Fatalf("stat vision dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("expected vision dir mode 0700, got %04o", dirInfo.Mode().Perm())
	}

	imgPath := filepath.Join(visionDir, cp.ID+".png")
	fileInfo, err := os.Stat(imgPath)
	if err != nil {
		t.Fatalf("stat vision image file: %v", err)
	}
	if fileInfo.Mode().Perm() != 0600 {
		t.Fatalf("expected vision image file mode 0600, got %04o", fileInfo.Mode().Perm())
	}

	data, ct, err := c.ReadVisualCheckpointImage(cp.ID)
	if err != nil {
		t.Fatalf("ReadVisualCheckpointImage (disk) failed: %v", err)
	}
	if ct != "image/png" || !bytes.Equal(data, pngBytes) {
		t.Fatalf("disk image readback mismatch: ct=%q len=%d", ct, len(data))
	}
}

func TestVisionRejectsInvalidInputsAndContentTypes(t *testing.T) {
	ctx := context.Background()
	c := openVisionTestController(t, ":memory:")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("not an image"))
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/empty":
			w.Header().Set("Content-Type", "image/jpeg")
		case "/status500":
			w.Header().Set("Content-Type", "image/jpeg")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("error"))
		case "/oversize":
			w.Header().Set("Content-Type", "image/jpeg")
			chunk := bytes.Repeat([]byte("a"), 1<<20)
			for range 11 {
				_, _ = w.Write(chunk)
			}
		default:
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(makeTestJPEG(t))
		}
	}))
	defer srv.Close()

	// Reject non-image Content-Type and error responses.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"text_plain", "/text"},
		{"json", "/json"},
		{"empty_body", "/empty"},
		{"http_500", "/status500"},
		{"oversize_11mib", "/oversize"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.CaptureVisualCheckpoint(ctx, srv.URL+tc.path, CaptureCheckpointRequest{Stage: VisionStageManual}); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	// Reject invalid URLs.
	for _, badURL := range []string{
		"",
		"   ",
		"file:///etc/passwd",
		"ftp://camera.local/snapshot.jpg",
		"http://",
		"camera.local/snapshot.jpg",
	} {
		if _, err := c.CaptureVisualCheckpoint(ctx, badURL, CaptureCheckpointRequest{Stage: VisionStageManual}); err == nil {
			t.Fatalf("expected error for invalid URL %q", badURL)
		}
	}

	// Reject invalid stage.
	if _, err := c.CaptureVisualCheckpoint(ctx, srv.URL+"/ok", CaptureCheckpointRequest{Stage: "unknown_stage"}); err == nil {
		t.Fatal("expected error for invalid stage")
	}

	// Reject excessively long notes.
	if _, err := c.CaptureVisualCheckpoint(ctx, srv.URL+"/ok", CaptureCheckpointRequest{
		Stage: VisionStageManual,
		Notes: strings.Repeat("x", visionMaxNotesRunes+1),
	}); err == nil {
		t.Fatal("expected error for oversized notes")
	}

	// Missing checkpoint returns ErrCheckpointNotFound.
	missingID := "0123456789abcdef0123456789abcdef"
	if _, err := c.GetVisualCheckpoint(missingID); !errors.Is(err, ErrCheckpointNotFound) {
		t.Fatalf("expected ErrCheckpointNotFound from GetVisualCheckpoint, got %v", err)
	}
	if _, _, err := c.ReadVisualCheckpointImage(missingID); !errors.Is(err, ErrCheckpointNotFound) {
		t.Fatalf("expected ErrCheckpointNotFound from ReadVisualCheckpointImage, got %v", err)
	}

	// Path traversal and malformed IDs rejected by ReadVisualCheckpointImage.
	for _, badID := range []string{
		"",
		"../etc/passwd",
		"../../vision/0123456789abcdef0123456789abcdef",
		"0123456789ABCDEF0123456789ABCDEF", // uppercase rejected
		"short",
		"0123456789abcdef0123456789abcdef00", // 34 chars
	} {
		if _, _, err := c.ReadVisualCheckpointImage(badID); err == nil {
			t.Fatalf("expected ReadVisualCheckpointImage to reject id %q", badID)
		}
	}
}

func TestParseCameraSourceAndUSBCameraValidation(t *testing.T) {
	validCases := []struct {
		raw         string
		wantBackend string
		wantSpec    string
	}{
		{"http://cam.local:8081/snap.jpg", "http", "http://cam.local:8081/snap.jpg"},
		{"https://cam.local/latest.png", "http", "https://cam.local/latest.png"},
		{"avfoundation:0", "avfoundation", "0:none"},
		{"avfoundation:0:none", "avfoundation", "0:none"},
		{"avfoundation:GENERAL Webcam", "avfoundation", "GENERAL Webcam:none"},
		{"v4l2:/dev/video0", "v4l2", "/dev/video0"},
	}
	for _, tc := range validCases {
		backend, spec, err := ParseCameraSource(tc.raw)
		if err != nil {
			t.Fatalf("ParseCameraSource(%q) unexpected error: %v", tc.raw, err)
		}
		if backend != tc.wantBackend || spec != tc.wantSpec {
			t.Fatalf("ParseCameraSource(%q) = (%q, %q), want (%q, %q)", tc.raw, backend, spec, tc.wantBackend, tc.wantSpec)
		}
		if got, err := ValidateCameraSource(tc.raw); err != nil || got != tc.raw {
			t.Fatalf("ValidateCameraSource(%q) = (%q, %v)", tc.raw, got, err)
		}
	}

	if got, err := ValidateCameraSource("   "); err != nil || got != "" {
		t.Fatalf("ValidateCameraSource(empty) = (%q, %v), want empty nil", got, err)
	}

	invalidCases := []string{
		"",
		"ftp://cam.local/snap.jpg",
		"file:///etc/passwd",
		"http://",
		"avfoundation:",
		"avfoundation:-loglevel",
		"avfoundation:http://127.0.0.1:8080/a",
		"v4l2:",
		"v4l2:-i",
		"v4l2:/dev/video0\n-f",
	}
	for _, bad := range invalidCases {
		if _, _, err := ParseCameraSource(bad); err == nil {
			t.Fatalf("ParseCameraSource(%q) expected error, got nil", bad)
		}
	}
}

func TestIsValidJPEGAndUSBCameraSourceHelpers(t *testing.T) {
	full := makeTestJPEG(t)
	if !isValidJPEG(full) {
		t.Fatal("expected valid JPEG to pass isValidJPEG")
	}
	padded := append(append([]byte(nil), full...), 0x00, 0x00)
	if !isValidJPEG(padded) {
		t.Fatal("expected zero-padded JPEG to pass isValidJPEG")
	}
	truncated := full[:len(full)-4]
	if isValidJPEG(truncated) {
		t.Fatal("expected truncated JPEG missing EOI to fail isValidJPEG")
	}
	if isValidJPEG([]byte{0x00, 0x01, 0xFF, 0xD9}) {
		t.Fatal("expected payload missing SOI to fail isValidJPEG")
	}

	if !isUSBCameraSource("avfoundation:0") || !isUSBCameraSource("v4l2:/dev/video0") {
		t.Fatal("expected avfoundation and v4l2 sources to be recognized as USB cameras")
	}
	if isUSBCameraSource("http://cam.local/snap.jpg") || isUSBCameraSource("sim://") {
		t.Fatal("expected http and sim:// sources not to be classified as USB cameras")
	}
}
