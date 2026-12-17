package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
)

func openTestSimController(t *testing.T, faults simulator.Faults) *carvera.Controller {
	t.Helper()
	dir := t.TempDir()
	c, err := carvera.Open(context.Background(), carvera.Config{
		PollInterval:           time.Hour,
		Database:               filepath.Join(dir, "state.db"),
		ConfigurationDirectory: filepath.Join(dir, "cfg"),
		FirmwareDirectory:      filepath.Join(dir, "fw"),
		ModelDirectory:         filepath.Join(dir, "models"),
		SimulatorFaults:        faults,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func doJSON(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestAgenticToolLibraryCRUD(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// Default seed includes 0 and 999990.
	w := doJSON(t, h, http.MethodGet, "/tool-library", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /tool-library: %d %s", w.Code, w.Body.String())
	}
	var list []carvera.ToolDefinition
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 default tools, got %d", len(list))
	}

	// PUT with omitted number adopts URL number.
	w = doJSON(t, h, http.MethodPut, "/tool-library/1", map[string]any{
		"name":               "3.175mm 2F Flat Endmill",
		"kind":               "endmill",
		"diameter_mm":        3.175,
		"flute_length_mm":    12,
		"stickout_mm":        22,
		"flutes":             2,
		"holder_diameter_mm": 16,
		"holder_length_mm":   30,
		"material":           "carbide",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /tool-library/1: %d %s", w.Code, w.Body.String())
	}
	var saved carvera.ToolDefinition
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Number != 1 || saved.Name != "3.175mm 2F Flat Endmill" {
		t.Fatalf("unexpected saved tool: %+v", saved)
	}

	// PUT with mismatched body number fails with 400.
	w = doJSON(t, h, http.MethodPut, "/tool-library/1", map[string]any{
		"number":             2,
		"name":               "Mismatch",
		"kind":               "endmill",
		"diameter_mm":        3,
		"stickout_mm":        20,
		"holder_diameter_mm": 16,
		"holder_length_mm":   30,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for number mismatch, got %d %s", w.Code, w.Body.String())
	}

	// GET existing tool and missing tool.
	w = doJSON(t, h, http.MethodGet, "/tool-library/1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /tool-library/1: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodGet, "/tool-library/77", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing tool, got %d %s", w.Code, w.Body.String())
	}

	// DELETE custom tool succeeds; DELETE built-in probe fails.
	w = doJSON(t, h, http.MethodDelete, "/tool-library/1", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("DELETE /tool-library/1: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodGet, "/tool-library/1", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", w.Code)
	}
	w = doJSON(t, h, http.MethodDelete, "/tool-library/0", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting probe tool 0, got %d", w.Code)
	}
}

func TestAgenticAutonomyAndHardwareRejection(t *testing.T) {
	// Simulator permits autonomous_sim.
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	w := doJSON(t, h, http.MethodGet, "/autonomy", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /autonomy: %d %s", w.Code, w.Body.String())
	}
	var policy carvera.AutonomyPolicy
	_ = json.Unmarshal(w.Body.Bytes(), &policy)
	if policy.Level != carvera.AutonomyPropose {
		t.Fatalf("expected default propose level, got %q", policy.Level)
	}

	w = doJSON(t, h, http.MethodPut, "/autonomy", carvera.AutonomyPolicy{
		Level:             carvera.AutonomyFullSim,
		MaxAgentJogMM:     5,
		AllowFeedOverride: true,
		AllowMDI:          true,
		UpdatedBy:         "test-suite",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /autonomy autonomous_sim on simulator: %d %s", w.Code, w.Body.String())
	}

	w = doJSON(t, h, http.MethodPost, "/autonomy/evaluate", map[string]any{
		"action": carvera.ActionJobStart,
		"actor":  "mcp",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /autonomy/evaluate: %d %s", w.Code, w.Body.String())
	}
	var decision carvera.PolicyDecision
	_ = json.Unmarshal(w.Body.Bytes(), &decision)
	if !decision.Allowed || decision.RequiresApproval {
		t.Fatalf("expected direct allow in autonomous_sim, got %+v", decision)
	}

	// Physical hardware target (ReadOnly) MUST reject autonomous_sim.
	sim, err := simulator.Start(simulator.Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	dir := t.TempDir()
	hw, err := carvera.Open(context.Background(), carvera.Config{
		Target:                 sim.Address(),
		Capability:             carvera.ReadOnly,
		PollInterval:           time.Hour,
		Database:               filepath.Join(dir, "hw.db"),
		ConfigurationDirectory: filepath.Join(dir, "cfg"),
		FirmwareDirectory:      filepath.Join(dir, "fw"),
		ModelDirectory:         filepath.Join(dir, "models"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer hw.Close()

	hwHandler := (Server{Machine: hw}).Handler()
	w = doJSON(t, hwHandler, http.MethodPut, "/autonomy", carvera.AutonomyPolicy{
		Level:         carvera.AutonomyFullSim,
		MaxAgentJogMM: 5,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting autonomous_sim on hardware, got %d %s", w.Code, w.Body.String())
	}
}

func TestAgenticApprovalsLifecycle(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// Create proposal for feed override.
	w := doJSON(t, h, http.MethodPost, "/approvals", carvera.ProposalRequest{
		Actor:   "mcp",
		Action:  carvera.ActionOverride,
		Kind:    "set_override",
		Title:   "Set feed override to 120%",
		Summary: "Increase feed rate override to 120% via M220",
		Payload: json.RawMessage(`{"kind":"feed","percent":120}`),
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /approvals: %d %s", w.Code, w.Body.String())
	}
	var prop carvera.Proposal
	if err := json.Unmarshal(w.Body.Bytes(), &prop); err != nil {
		t.Fatal(err)
	}
	if prop.ID == "" || prop.State != carvera.ProposalPending {
		t.Fatalf("unexpected created proposal: %+v", prop)
	}

	// List pending proposals.
	w = doJSON(t, h, http.MethodGet, "/approvals?state=pending", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /approvals?state=pending: %d %s", w.Code, w.Body.String())
	}
	var pending []carvera.Proposal
	_ = json.Unmarshal(w.Body.Bytes(), &pending)
	if len(pending) != 1 || pending[0].ID != prop.ID {
		t.Fatalf("expected 1 pending proposal, got %+v", pending)
	}

	// Approve proposal -> executes set_override on simulator and marks completed.
	w = doJSON(t, h, http.MethodPost, "/approvals/"+prop.ID+"/approve", map[string]any{
		"decided_by": "operator",
		"note":       "looks safe",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /approvals/{id}/approve: %d %s", w.Code, w.Body.String())
	}
	var approved carvera.Proposal
	_ = json.Unmarshal(w.Body.Bytes(), &approved)
	if approved.State != carvera.ProposalCompleted || approved.DecidedBy != "operator" {
		t.Fatalf("expected completed proposal, got %+v", approved)
	}

	// Re-approving a decided proposal returns 409 Conflict.
	w = doJSON(t, h, http.MethodPost, "/approvals/"+prop.ID+"/approve", map[string]any{})
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on already-decided proposal, got %d %s", w.Code, w.Body.String())
	}

	// Create second proposal and reject it.
	w = doJSON(t, h, http.MethodPost, "/approvals", carvera.ProposalRequest{
		Actor:   "mcp",
		Action:  carvera.ActionManualMove,
		Kind:    "manual_home",
		Title:   "Home XYZ",
		Summary: "Run $H",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /approvals (2): %d %s", w.Code, w.Body.String())
	}
	var prop2 carvera.Proposal
	_ = json.Unmarshal(w.Body.Bytes(), &prop2)

	w = doJSON(t, h, http.MethodPost, "/approvals/"+prop2.ID+"/reject", map[string]any{
		"decided_by": "operator",
		"note":       "fixture still open",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /approvals/{id}/reject: %d %s", w.Code, w.Body.String())
	}
	var rejected carvera.Proposal
	_ = json.Unmarshal(w.Body.Bytes(), &rejected)
	if rejected.State != carvera.ProposalRejected {
		t.Fatalf("expected rejected state, got %+v", rejected)
	}

	// Missing proposal returns 404.
	w = doJSON(t, h, http.MethodGet, "/approvals/does-not-exist", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing proposal, got %d", w.Code)
	}
}

func TestAgenticGeneralProbingOverridesAndMDI(t *testing.T) {
	tool3D := 999990
	surfZ := -24.5
	start := [3]float64{-100, -100, -20}
	c := openTestSimController(t, simulator.Faults{
		ToolNumber: &tool3D,
		JawStart:   &start,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
		},
	})
	h := (Server{Machine: c}).Handler()

	// Review general z_surface probe.
	w := doJSON(t, h, http.MethodPost, "/machining/probe-routines/review", carvera.GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		SearchDistanceMM: 10,
		ClearanceMM:      5,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /machining/probe-routines/review: %d %s", w.Code, w.Body.String())
	}
	var review carvera.GeneralProbeReview
	_ = json.Unmarshal(w.Body.Bytes(), &review)
	if review.ID == "" {
		t.Fatalf("expected non-empty review id: %+v", review)
	}

	// Run reviewed probe routine.
	w = doJSON(t, h, http.MethodPost, "/machining/probe-routines/run", map[string]any{
		"review_id": review.ID,
		"confirmed": true,
	})
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST /machining/probe-routines/run: %d %s", w.Code, w.Body.String())
	}
	var probeRec carvera.Record
	_ = json.Unmarshal(w.Body.Bytes(), &probeRec)
	if probeRec.State != "completed" {
		t.Fatalf("expected completed general probe record, got %+v", probeRec)
	}

	// Feed override.
	w = doJSON(t, h, http.MethodPost, "/machining/overrides/feed", map[string]any{"percent": 115})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /machining/overrides/feed: %d %s", w.Code, w.Body.String())
	}
	var feedRes carvera.OverrideResult
	_ = json.Unmarshal(w.Body.Bytes(), &feedRes)
	if feedRes.Observed != 115 {
		t.Fatalf("expected observed feed override 115, got %+v", feedRes)
	}

	// Spindle override.
	w = doJSON(t, h, http.MethodPost, "/machining/overrides/spindle", map[string]any{"percent": 90})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /machining/overrides/spindle: %d %s", w.Code, w.Body.String())
	}
	var spindleRes carvera.OverrideResult
	_ = json.Unmarshal(w.Body.Bytes(), &spindleRes)
	if spindleRes.Observed != 90 {
		t.Fatalf("expected observed spindle override 90, got %+v", spindleRes)
	}

	// Safe MDI command.
	w = doJSON(t, h, http.MethodPost, "/machining/mdi", carvera.MDIRequest{
		Command:   "G90",
		Confirmed: true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /machining/mdi: %d %s", w.Code, w.Body.String())
	}
	var mdiRec carvera.Record
	_ = json.Unmarshal(w.Body.Bytes(), &mdiRec)
	if mdiRec.State != "completed" {
		t.Fatalf("expected completed MDI record, got %+v", mdiRec)
	}

	// Spindle MDI without allow_spindle fails.
	w = doJSON(t, h, http.MethodPost, "/machining/mdi", carvera.MDIRequest{
		Command:   "M3 S10000",
		Confirmed: true,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for spindle MDI without allow_spindle, got %d %s", w.Code, w.Body.String())
	}
}

func TestAgenticSetupSheetsCRUD(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// Create setup sheet.
	w := doJSON(t, h, http.MethodPost, "/setup-sheets", carvera.SetupSheet{
		Name:       "Bracket Rev A",
		PartNumber: "BRK-001",
		Material:   "6061-T6 Aluminum",
		Operations: []carvera.SetupOperation{
			{
				ID:            "op1",
				Order:         1,
				Name:          "Op1 Top Profile",
				WCS:           "G54",
				StockSize:     [3]float64{80, 50, 12.7},
				RequiredTools: []int{1},
			},
			{
				ID:            "op2",
				Order:         2,
				Name:          "Op2 Back Face",
				WCS:           "G55",
				StockSize:     [3]float64{80, 50, 12.7},
				RequiredTools: []int{1},
			},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /setup-sheets: %d %s", w.Code, w.Body.String())
	}
	var created carvera.SetupSheet
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.ID == "" || len(created.Operations) != 2 {
		t.Fatalf("unexpected setup sheet: %+v", created)
	}

	// List and Get.
	w = doJSON(t, h, http.MethodGet, "/setup-sheets", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /setup-sheets: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodGet, "/setup-sheets/"+created.ID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /setup-sheets/{id}: %d %s", w.Code, w.Body.String())
	}

	// PUT updates sheet; mismatched ID returns 400.
	created.Notes = "Updated notes"
	w = doJSON(t, h, http.MethodPut, "/setup-sheets/"+created.ID, created)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /setup-sheets/{id}: %d %s", w.Code, w.Body.String())
	}
	bad := created
	bad.ID = "wrong-id"
	w = doJSON(t, h, http.MethodPut, "/setup-sheets/"+created.ID, bad)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for mismatched setup sheet id, got %d", w.Code)
	}

	// Update operation status.
	w = doJSON(t, h, http.MethodPost, "/setup-sheets/"+created.ID+"/operations/op1", map[string]any{
		"status": carvera.SetupOpCompleted,
		"job_id": "job-123",
		"notes":  "Finished clean",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /setup-sheets/{id}/operations/{opId}: %d %s", w.Code, w.Body.String())
	}
	var updated carvera.SetupSheet
	_ = json.Unmarshal(w.Body.Bytes(), &updated)
	if updated.Operations[0].Status != carvera.SetupOpCompleted || updated.Operations[0].JobID != "job-123" {
		t.Fatalf("operation not updated: %+v", updated.Operations[0])
	}

	// Delete sheet.
	w = doJSON(t, h, http.MethodDelete, "/setup-sheets/"+created.ID, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("DELETE /setup-sheets/{id}: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodGet, "/setup-sheets/"+created.ID, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", w.Code)
	}
}

func TestAgenticCameraSnapshotProxy(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})

	// Unconfigured camera.
	hUnconfigured := (Server{Machine: c}).Handler()
	w := doJSON(t, hUnconfigured, http.MethodGet, "/camera/status", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"configured":false`) {
		t.Fatalf("GET /camera/status (unconfigured): %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, hUnconfigured, http.MethodGet, "/camera/snapshot", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when camera unconfigured, got %d %s", w.Code, w.Body.String())
	}

	// Configured camera returning valid PNG.
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	camMode := "png"
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch camMode {
		case "png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "text":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("not an image"))
		case "fail":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer camSrv.Close()

	hConfigured := (Server{Machine: c, CameraSnapshotURL: camSrv.URL}).Handler()
	w = doJSON(t, hConfigured, http.MethodGet, "/camera/status", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"configured":true`) {
		t.Fatalf("GET /camera/status (configured): %d %s", w.Code, w.Body.String())
	}

	w = doJSON(t, hConfigured, http.MethodGet, "/camera/snapshot", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /camera/snapshot: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected content-type: %q", w.Header().Get("Content-Type"))
	}
	if !bytes.Equal(w.Body.Bytes(), pngBytes) {
		t.Fatalf("snapshot bytes mismatch")
	}

	// Non-image Content-Type is rejected.
	camMode = "text"
	w = doJSON(t, hConfigured, http.MethodGet, "/camera/snapshot", nil)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for non-image content-type, got %d %s", w.Code, w.Body.String())
	}

	// Non-200 upstream status is rejected.
	camMode = "fail"
	w = doJSON(t, hConfigured, http.MethodGet, "/camera/snapshot", nil)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for upstream 500, got %d %s", w.Code, w.Body.String())
	}
}

func TestAgenticCameraStreamEndpoint(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})

	// Unconfigured camera returns 404.
	hUnconfigured := (Server{Machine: c}).Handler()
	w := doJSON(t, hUnconfigured, http.MethodGet, "/camera/stream", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET /camera/stream (unconfigured): got %d, want 404", w.Code)
	}

	// Token authentication is enforced on GET /camera/stream.
	const token = "stream-secret-token"
	hAuth := (Server{Machine: c, Token: token, CameraSnapshotURL: "sim://"}).Handler()
	w = doJSON(t, hAuth, http.MethodGet, "/camera/stream", nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("GET /camera/stream without token: got %d, want 401", w.Code)
	}

	// Invalid fps parameter returns 400.
	reqBadFPS := httptest.NewRequest(http.MethodGet, "/camera/stream?fps=99", nil)
	reqBadFPS.Header.Set("Authorization", "Bearer "+token)
	recBadFPS := httptest.NewRecorder()
	hAuth.ServeHTTP(recBadFPS, reqBadFPS)
	if recBadFPS.Code != http.StatusBadRequest {
		t.Fatalf("GET /camera/stream?fps=99: got %d, want 400", recBadFPS.Code)
	}

	// Live MJPEG multipart streaming with sim:// over a real HTTP test server.
	ts := httptest.NewServer(hAuth)
	defer ts.Close()

	streamCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/camera/stream?fps=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /camera/stream: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /camera/stream status: %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "multipart/x-mixed-replace") || !strings.Contains(ct, "cncdeckframe") {
		t.Fatalf("unexpected stream Content-Type: %q", ct)
	}

	// Read at least 2 complete multipart JPEG chunks, then cancel cleanly.
	buf := make([]byte, 0, 64*1024)
	tmp := make([]byte, 4096)
	for bytes.Count(buf, []byte("--cncdeckframe\r\n")) < 2 {
		n, readErr := resp.Body.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if readErr != nil {
			t.Fatalf("reading stream before 2 frames: %v", readErr)
		}
	}
	if !bytes.Contains(buf, []byte("Content-Type: image/jpeg\r\n")) || !bytes.Contains(buf, []byte{0xFF, 0xD8}) {
		t.Fatalf("stream payload missing JPEG headers/SOI markers")
	}

	// Status reports streaming_supported and active stream metrics while connected.
	statusReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/camera/status", nil)
	statusReq.Header.Set("Authorization", "Bearer "+token)
	statusResp, err := http.DefaultClient.Do(statusReq)
	if err != nil {
		t.Fatalf("GET /camera/status while streaming: %v", err)
	}
	defer statusResp.Body.Close()
	var st map[string]any
	if err := json.NewDecoder(statusResp.Body).Decode(&st); err != nil {
		t.Fatalf("decode /camera/status: %v", err)
	}
	if st["streaming_supported"] != true || st["stream_capturing"] != true {
		t.Fatalf("expected active streaming status, got %+v", st)
	}
}

func TestAgenticHTTPMCPEndpoint(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// Initialize.
	w := doJSON(t, h, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /mcp initialize: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("unexpected initialize response: %s", w.Body.String())
	}

	// Notification returns 202 Accepted with empty body.
	w = doJSON(t, h, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	if w.Code != http.StatusAccepted || w.Body.Len() != 0 {
		t.Fatalf("expected 202 empty body for notification, got %d %q", w.Code, w.Body.String())
	}

	// Call get_status tool over HTTP /mcp.
	w = doJSON(t, h, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "get_status",
			"arguments": map[string]any{},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /mcp tools/call get_status: %d %s", w.Code, w.Body.String())
	}
	var rpcOut struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rpcOut); err != nil || len(rpcOut.Result.Content) == 0 {
		t.Fatalf("unexpected get_status response: %s", w.Body.String())
	}
	if !strings.Contains(rpcOut.Result.Content[0].Text, `"simulator"`) {
		t.Fatalf("expected simulator status, got: %s", rpcOut.Result.Content[0].Text)
	}

	// Call import_tool_library via MCP (dry_run and apply).
	csvPayload := "number,name,kind,diameter_mm,stickout_mm\n15,MCP 4mm Endmill,endmill,4,22\n"
	w = doJSON(t, h, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "import_tool_library",
			"arguments": map[string]any{
				"content":  csvPayload,
				"filename": "mcp.csv",
				"dry_run":  false,
			},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /mcp tools/call import_tool_library: %d %s", w.Code, w.Body.String())
	}
	var rpcImportOut struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rpcImportOut); err != nil || len(rpcImportOut.Result.Content) == 0 {
		t.Fatalf("unexpected import_tool_library MCP response: %s", w.Body.String())
	}
	if !strings.Contains(rpcImportOut.Result.Content[0].Text, `"MCP 4mm Endmill"`) {
		t.Fatalf("expected imported tool in MCP response: %s", rpcImportOut.Result.Content[0].Text)
	}
	if got, err := c.GetTool(15); err != nil || got.Name != "MCP 4mm Endmill" {
		t.Fatalf("expected T15 persisted via MCP, got %+v err=%v", got, err)
	}
}

func TestAgenticToolLibraryImportExportHTTP(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// 1. Raw CSV upload via X-CNCdeck-Raw-Import header + query params (dry_run=true).
	csvData := "number,name,kind,diameter_mm,flute_length_mm,stickout_mm,flutes,material\n" +
		"1,3.175mm 2F Flat,endmill,3.175,12,22,2,carbide\n" +
		"2,4mm Ballnose,ballnose,4,10,20,2,carbide\n"
	req := httptest.NewRequest(http.MethodPost, "/tool-library/import?filename=shop.csv&mode=merge&dry_run=true", strings.NewReader(csvData))
	req.Header.Set("Content-Type", "text/csv")
	req.Header.Set("X-CNCdeck-Raw-Import", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /tool-library/import dry-run: %d %s", w.Code, w.Body.String())
	}
	var res carvera.ToolImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Format != "csv" || res.Imported != 2 || res.Created != 2 {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
	if _, err := c.GetTool(1); err == nil {
		t.Fatal("dry-run import should not persist T1")
	}

	// 2. Apply CSV import via JSON ToolImportRequest body.
	w = doJSON(t, h, http.MethodPost, "/tool-library/import", map[string]any{
		"content":   csvData,
		"filename":  "shop.csv",
		"mode":      "merge",
		"numbering": "preserve",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /tool-library/import JSON request: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.DryRun || res.Imported != 2 || res.Created != 2 {
		t.Fatalf("unexpected import result: %+v", res)
	}

	// 3. Export in json, camtools, and csv formats and check headers.
	for _, tc := range []struct {
		query string
		ct    string
		fname string
	}{
		{"", "application/json", "cncdeck-tools.json"},
		{"?format=json", "application/json", "cncdeck-tools.json"},
		{"?format=camtools", "application/json", "cncdeck-tools.camtools"},
		{"?format=csv", "text/csv; charset=utf-8", "cncdeck-tools.csv"},
	} {
		w = doJSON(t, h, http.MethodGet, "/tool-library/export"+tc.query, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /tool-library/export%s: %d %s", tc.query, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != tc.ct {
			t.Fatalf("export%s Content-Type = %q, want %q", tc.query, got, tc.ct)
		}
		if got := w.Header().Get("Content-Disposition"); !strings.Contains(got, tc.fname) {
			t.Fatalf("export%s Content-Disposition = %q, want filename %q", tc.query, got, tc.fname)
		}
	}

	// 4. Direct raw Fusion 360 JSON posted with Content-Type: application/json and ?numbering=by_kind.
	fusionBody := `{"data":[{"description":"M6 Single Form Thread Mill","type":"thread mill","unit":"mm","BMC":"carbide","geometry":{"DC":4.0,"LCF":12,"LB":24,"NOF":3,"TPN":0.5,"TPX":1.0,"NT":1,"thread-profile-angle":60}}]}`
	req = httptest.NewRequest(http.MethodPost, "/tool-library/import?numbering=by_kind&mode=merge", strings.NewReader(fusionBody))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /tool-library/import direct fusion json: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Format != "fusion360-json" || res.Imported != 1 || len(res.Tools) != 1 || res.Tools[0].Number != 50 || !res.Tools[0].SingleForm {
		t.Fatalf("unexpected fusion direct import result: %+v", res)
	}

	// 5. Invalid query param returns 400.
	w = doJSON(t, h, http.MethodGet, "/tool-library/export?format=invalid", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid export format, got %d", w.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/tool-library/import?dry_run=notabool", strings.NewReader(csvData))
	req.Header.Set("X-CNCdeck-Raw-Import", "1")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid dry_run param, got %d", w.Code)
	}
}
