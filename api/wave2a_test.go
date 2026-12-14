package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"

	_ "modernc.org/sqlite"
)

func seedFlightRecordingMedia(t *testing.T, dbPath string, jobID string, media *carvera.FlightMedia) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	var raw string
	err = db.QueryRow(`SELECT data FROM records WHERE kind = 'telemetry' AND id = ?`, "telemetry:"+jobID).Scan(&raw)
	if err != nil {
		t.Fatalf("select flight-recording %s: %v", jobID, err)
	}
	var dbRec carvera.Record
	if err := json.Unmarshal([]byte(raw), &dbRec); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	var rec carvera.FlightRecording
	if err := json.Unmarshal(dbRec.Result, &rec); err != nil {
		t.Fatalf("unmarshal flight-recording: %v", err)
	}
	rec.Media = media
	updatedRes, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal flight-recording: %v", err)
	}
	dbRec.Result = updatedRes
	updatedRec, err := json.Marshal(dbRec)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	if _, err := db.Exec(`UPDATE records SET data = ? WHERE kind = 'telemetry' AND id = ?`, string(updatedRec), "telemetry:"+jobID); err != nil {
		t.Fatalf("update flight-recording: %v", err)
	}
}

func TestFlightTimelapseRoutesAndTraversalRejection(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "state.db")
	mediaDir := filepath.Join(tmp, "media")
	c, err := carvera.Open(context.Background(), carvera.Config{
		Database:       dbPath,
		MediaDirectory: mediaDir,
		PollInterval:   time.Hour,
		AllowOffline:   true,
	})
	if err != nil {
		t.Fatalf("carvera.Open: %v", err)
	}
	defer c.Close()

	h := Server{Machine: c}.Handler()

	// Seed a valid timelapse MP4 file on disk for media serving tests.
	jobID := "job-tl-http"
	jobDir := filepath.Join(mediaDir, jobID)
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		t.Fatal(err)
	}
	fakeMP4 := []byte("00000018ftypmp4200000000mp42isomFAKE_TIMELAPSE_PAYLOAD")
	if err := os.WriteFile(filepath.Join(jobDir, "timelapse_stepdowns.mp4"), fakeMP4, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "timelapse_secret.mp4"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Valid GET /flights/{id}/media/timelapse/{filename} serves MP4 cleanly.
	rec := doJSON(t, h, http.MethodGet, "/flights/"+jobID+"/media/timelapse/timelapse_stepdowns.mp4", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET valid timelapse status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("GET valid timelapse Content-Type=%q, want video/mp4", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), fakeMP4) {
		t.Fatalf("GET valid timelapse body mismatch: got %d bytes, want %d", rec.Body.Len(), len(fakeMP4))
	}

	// Also verify telemetry alias route and ?download=1 header.
	rec = doJSON(t, h, http.MethodGet, "/telemetry/recordings/"+jobID+"/timelapse/timelapse_stepdowns.mp4?download=1", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("GET alias timelapse status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="timelapse_stepdowns.mp4"`) {
		t.Fatalf("expected attachment Content-Disposition, got %q", cd)
	}

	// 2. Traversal and invalid filenames must return 400 Bad Request.
	invalidPaths := []string{
		"/flights/" + jobID + "/media/timelapse/..%2Ftimelapse_secret.mp4",
		"/flights/" + jobID + "/media/timelapse/timelapse_..mp4",
		"/flights/" + jobID + "/media/timelapse/video.mp4",
		"/flights/" + jobID + "/media/timelapse/timelapse_stepdowns.txt",
		"/flights/" + jobID + "/media/timelapse/sub%2Ftimelapse_stepdowns.mp4",
		"/flights/" + jobID + "/media/timelapse/timelapse_bad$name.mp4",
	}
	for _, p := range invalidPaths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d, want 400 (body=%s)", p, w.Code, w.Body.String())
		}
	}

	// 3. Valid filename that is missing on disk returns 404 Not Found.
	rec = doJSON(t, h, http.MethodGet, "/flights/"+jobID+"/media/timelapse/timelapse_passes.mp4", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET missing timelapse status=%d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}

	// 4. POST /flights/{id}/timelapse routing checks.
	// Missing flight returns 404.
	rec = doJSON(t, h, http.MethodPost, "/flights/missing-flight/timelapse", map[string]any{"mode": "stepdowns"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST missing flight timelapse status=%d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
	// Invalid mode returns 400.
	rec = doJSON(t, h, http.MethodPost, "/flights/"+jobID+"/timelapse", map[string]any{"mode": "invalid_mode"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid mode timelapse status=%d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// Seed a real flight recording.
	t0 := time.Now().UTC().Add(-4 * time.Second)
	c.BeginFlightRecording(jobID, "timelapse_demo.nc")
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(200 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{0, 0, -0.5}})
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(1000 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{20, 0, -1.0}})
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(1800 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{0, 4, -1.5}})
	if _, err := c.FinishFlightRecording(jobID); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}

	// Without recorded media segments, POST returns 404 ErrMediaNotFound.
	rec = doJSON(t, h, http.MethodPost, "/flights/"+jobID+"/timelapse", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST timelapse without media status=%d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}

	// If ffmpeg is available, verify full end-to-end POST generation + GET playback.
	if ffmpegPath, err := exec.LookPath("ffmpeg"); err == nil {
		opsDir := filepath.Join(jobDir, "ops")
		if err := os.MkdirAll(opsDir, 0700); err != nil {
			t.Fatal(err)
		}
		segMP4 := filepath.Join(opsDir, "01_Face.mp4")
		cmd := exec.Command(ffmpegPath,
			"-nostdin", "-loglevel", "error",
			"-f", "lavfi", "-i", "testsrc=duration=2:size=160x90:rate=8",
			"-c:v", "libx264", "-pix_fmt", "yuv420p", "-movflags", "+faststart",
			"-y", segMP4,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg seed mp4 failed: %v (%s)", err, string(out))
		}
		seedFlightRecordingMedia(t, dbPath, jobID, &carvera.FlightMedia{
			SplitByOperation: true,
			Segments: []carvera.MediaSegment{
				{
					Index:         1,
					OperationName: "Face",
					StartedAt:     t0,
					EndedAt:       t0.Add(2 * time.Second),
					DurationSec:   2.0,
					VideoFile:     "ops/01_Face.mp4",
				},
			},
		})
		// Empty body defaults to "stepdowns".
		req := httptest.NewRequest(http.MethodPost, "/flights/"+jobID+"/timelapse", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /flights/{id}/timelapse status=%d body=%s", w.Code, w.Body.String())
		}
		var tl carvera.FlightTimelapse
		if err := json.Unmarshal(w.Body.Bytes(), &tl); err != nil {
			t.Fatalf("decode FlightTimelapse: %v", err)
		}
		if tl.Mode != carvera.TimelapseModeStepdowns || tl.File != "timelapse_stepdowns.mp4" || tl.FrameCount == 0 || tl.SizeBytes == 0 {
			t.Fatalf("unexpected FlightTimelapse: %+v", tl)
		}

		// Verify generated MP4 can be fetched via GET route.
		rec = doJSON(t, h, http.MethodGet, "/flights/"+jobID+"/media/timelapse/"+tl.File, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "video/mp4" || rec.Body.Len() == 0 {
			t.Fatalf("GET generated timelapse failed: status=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
	}
}

func TestWorkspaceStockUpdateEndpoint(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := Server{Machine: c}.Handler()

	// Mount fixed jaw and place initial stock.
	s := workspace.Default()
	s.Stock.Removed = false
	s.Stock.Size = workspace.Vec3{100, 60, 20}
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if err != nil {
		t.Fatal(err)
	}
	j, err = workspace.PreviewJaws(workspace.JawRequest{Setup: j.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReportWorkspaceClamp(saved.Revision, "vise-1", "report-clamped", true); err != nil {
		t.Fatal(err)
	}

	// 1. Height-only Z update with measured_step_height_mm preserves clamp state when reseat=false.
	rec := doJSON(t, h, http.MethodPost, "/workspace/stock/update", map[string]any{
		"size_mm":                 []float64{100, 60, 17.5},
		"measured_step_height_mm": 3.18,
		"reseat":                  false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /workspace/stock/update Z-only status=%d body=%s", rec.Code, rec.Body.String())
	}
	var updated workspace.Setup
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal updated setup: %v", err)
	}
	if updated.Stock.Size[2] != 17.5 {
		t.Fatalf("expected Z=17.5, got %v", updated.Stock.Size)
	}
	if updated.Stock.Holding.ClampState != "operator-reported" {
		t.Fatalf("expected clamp state preserved, got %q", updated.Stock.Holding.ClampState)
	}
	if updated.Vises[0].Jaws.MeasuredStepHeightMM == nil || *updated.Vises[0].Jaws.MeasuredStepHeightMM != 3.18 {
		t.Fatalf("expected measured_step_height_mm=3.18, got %v", updated.Vises[0].Jaws.MeasuredStepHeightMM)
	}

	// 2. XY change while clamped is blocked; after reporting release, reseat=true + support_height_mm succeeds.
	rec = doJSON(t, h, http.MethodPost, "/workspace/stock/update", map[string]any{
		"size_mm": []float64{110, 65, 19.0},
		"reseat":  false,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for XY change while clamped, got %d", rec.Code)
	}
	if _, err := c.ReportWorkspaceClamp(updated.Revision, "vise-1", "report-released", true); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodPost, "/workspace/stock/update", map[string]any{
		"size_mm":           []float64{110, 65, 19.0},
		"support_height_mm": 6.0,
		"reseat":            true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /workspace/stock/update reseat status=%d body=%s", rec.Code, rec.Body.String())
	}
	var reseated workspace.Setup
	if err := json.Unmarshal(rec.Body.Bytes(), &reseated); err != nil {
		t.Fatalf("unmarshal reseated setup: %v", err)
	}
	if reseated.Stock.Size != (workspace.Vec3{110, 65, 19.0}) || reseated.Stock.Holding.SupportHeight != 6.0 {
		t.Fatalf("unexpected reseated stock: size=%v support=%v", reseated.Stock.Size, reseated.Stock.Holding.SupportHeight)
	}

	// 3. Invalid size_mm length or out-of-range dimensions return 400.
	rec = doJSON(t, h, http.MethodPost, "/workspace/stock/update", map[string]any{
		"size_mm": []float64{100, 60},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 2-element size_mm, got %d", rec.Code)
	}
}

func TestMediaPolicyCRFBitrateAndJobReviewOptionsEndpoints(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := Server{Machine: c}.Handler()

	// 1. Media policy accepts video_crf & video_max_bitrate_kbps on both /telemetry/media-policy and /media/policy.
	for _, endpoint := range []string{"/telemetry/media-policy", "/media/policy"} {
		rec := doJSON(t, h, http.MethodPut, endpoint, map[string]any{
			"enabled":                true,
			"record_video":           true,
			"record_audio":           true,
			"spindle_active_only":    true,
			"split_by_operation":     true,
			"video_fps":              15,
			"video_crf":              22,
			"video_max_bitrate_kbps": 4000,
			"max_storage_mb":         8192,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %s status=%d body=%s", endpoint, rec.Code, rec.Body.String())
		}
		var pol carvera.MediaRecordingPolicy
		if err := json.Unmarshal(rec.Body.Bytes(), &pol); err != nil {
			t.Fatalf("decode policy: %v", err)
		}
		if pol.VideoCRF != 22 || pol.VideoMaxBitrateKbps != 4000 {
			t.Fatalf("expected VideoCRF=22 VideoMaxBitrateKbps=4000, got %+v", pol)
		}
	}

	// Out-of-range video_crf or video_max_bitrate_kbps rejected with 400.
	rec := doJSON(t, h, http.MethodPut, "/telemetry/media-policy", map[string]any{
		"video_crf": 50,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range video_crf, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPut, "/media/policy", map[string]any{
		"video_max_bitrate_kbps": 100,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range video_max_bitrate_kbps, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. POST /machining/jobs/{id}/review accepts prior_job_ids alongside allow_stock_rapid_override.
	op, err := c.Prepare(context.Background(), "stage2.nc", []byte("G21\nG90\nG0 Z5\nG1 X10 F300\n"), "api-rev-opts-1")
	if err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodPost, "/machining/jobs/"+op.JobID+"/review", map[string]any{
		"allow_stock_rapid_override": true,
		"prior_job_ids":              []string{"prior-op-1"},
	})
	// Unknown fields would fail JSON decoding with "unknown field"; here decoding must succeed
	// and pass into ReviewJob (even if review reports missing machine profile / setup state).
	if strings.Contains(rec.Body.String(), "unknown field") {
		t.Fatalf("POST /machining/jobs/{id}/review rejected prior_job_ids: %s", rec.Body.String())
	}
}

func TestRunGeneralProbeSupersedesPendingProposal(t *testing.T) {
	tool3D := 999990
	surfZ := -24.0
	start := [3]float64{-100, -100, -20}
	c := openTestSimController(t, simulator.Faults{
		ToolNumber: &tool3D,
		JawStart:   &start,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
		},
	})
	h := Server{Machine: c}.Handler()

	rev, err := c.ReviewGeneralProbe(context.Background(), carvera.GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		SearchDistanceMM: 30,
		ClearanceMM:      5,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe: %v", err)
	}

	payload, _ := json.Marshal(map[string]any{"review_id": rev.ID})
	prop, err := c.CreateProposal(carvera.ProposalRequest{
		Actor:   "mcp-agent",
		Action:  carvera.ActionProbe,
		Kind:    "general_probe",
		Title:   "Run general probe",
		Summary: "Execute z_surface",
		Payload: payload,
	})
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}

	rec := doJSON(t, h, http.MethodPost, "/machining/probe-routines/run", map[string]any{
		"review_id": rev.ID,
		"confirmed": true,
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /machining/probe-routines/run status=%d body=%s", rec.Code, rec.Body.String())
	}
	var runRec carvera.Record
	if err := json.Unmarshal(rec.Body.Bytes(), &runRec); err != nil {
		t.Fatalf("decode run record: %v", err)
	}

	gotProp, err := c.GetProposal(prop.ID)
	if err != nil {
		t.Fatalf("GetProposal: %v", err)
	}
	if gotProp.State != carvera.ProposalSuperseded {
		t.Fatalf("expected proposal state %q, got %q", carvera.ProposalSuperseded, gotProp.State)
	}
	if gotProp.ExecutionRecordID != runRec.ID {
		t.Fatalf("expected ExecutionRecordID=%q, got %q", runRec.ID, gotProp.ExecutionRecordID)
	}
}

func TestLens3ColdStartProfileJobNotFoundAndMDIActiveWCS(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := Server{Machine: c}.Handler()

	// 1. Optional profile query returns 200 null on cold start, while strict GET /profile returns readable 404.
	rec := doJSON(t, h, http.MethodGet, "/profile?optional=1", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "null" {
		t.Fatalf("GET /profile?optional=1: status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/profile", nil)
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "sql: no rows") {
		t.Fatalf("GET /profile: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// 2. Approving a start_job proposal for a missing job never leaks raw sql.ErrNoRows text.
	prop, err := c.CreateProposal(carvera.ProposalRequest{
		Actor:   "mcp-agent",
		Action:  carvera.ActionJobStart,
		Kind:    "start_job",
		Title:   "Start missing job",
		Payload: json.RawMessage(`{"job_id":"missing-job-999"}`),
	})
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}
	rec = doJSON(t, h, http.MethodPost, "/approvals/"+prop.ID+"/approve", map[string]any{"decided_by": "operator"})
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "sql: no rows") || !strings.Contains(rec.Body.String(), "job not found") {
		t.Fatalf("approve missing job: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// 3. RunMDI with G55 updates ActiveWCS() and GET /machining/setup immediately.
	rec = doJSON(t, h, http.MethodPost, "/machining/mdi", map[string]any{"command": "G55", "confirmed": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /machining/mdi G55: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := c.ActiveWCS(); got != "G55" {
		t.Fatalf("ActiveWCS() after MDI G55 = %q, want G55", got)
	}
	rec = doJSON(t, h, http.MethodGet, "/machining/setup", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /machining/setup: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var setup map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &setup); err != nil {
		t.Fatalf("decode setup: %v", err)
	}
	if setup["active_wcs"] != "G55" {
		t.Fatalf("setup.active_wcs = %v, want G55", setup["active_wcs"])
	}
}
