package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
)

func TestHTTPAcceptanceIdempotencyAndPlanning(t *testing.T) {
	c, e := carvera.Open(context.Background(), carvera.Config{PollInterval: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	srv := httptest.NewServer((Server{Machine: c}).Handler())
	defer srv.Close()
	submit := func(key string, body []byte) (int, carvera.Record) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/jobs?name=test.nc", bytes.NewReader(body))
		req.Header.Set("Idempotency-Key", key)
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		var r carvera.Record
		_ = json.NewDecoder(res.Body).Decode(&r)
		return res.StatusCode, r
	}
	code, r := submit("http-once", []byte("G1 X1\n"))
	if code != http.StatusAccepted || (r.State != "accepted" && r.State != "completed") {
		t.Fatal(code, r)
	}
	code, again := submit("http-once", []byte("G1 X1\n"))
	if code != http.StatusAccepted || again.ID != r.ID {
		t.Fatal(code, again)
	}
	code, _ = submit("http-once", []byte("G1 X2\n"))
	if code != http.StatusBadRequest {
		t.Fatal(code)
	}
	res, e := http.Get(srv.URL + "/operations/" + r.ID)
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.Status)
	}
	plan := `{"axis":"Z","direction":-1,"travel":10,"feed":60,"retract":2,"units":"mm","coordinate_frame":"G54","tool":"wired-touchplate"}`
	res, e = http.Post(srv.URL+"/probes/plan", "application/json", strings.NewReader(plan))
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.Status)
	}
	res, e = http.Post(srv.URL+"/commands", "application/json", strings.NewReader(`{"command":"M3"} {"command":"M5"}`))
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatal(res.Status)
	}
}
func TestHTTPStationaryBoundary(t *testing.T) {
	sim, e := simulator.Start(simulator.Faults{})
	if e != nil {
		t.Fatal(e)
	}
	defer sim.Close()
	c, e := carvera.Open(context.Background(), carvera.Config{Target: sim.Address(), PollInterval: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	handler := (Server{Machine: c}).Handler()
	for _, endpoint := range []string{"/commands", "/control/halt", "/jobs/anything/start", "/probes", "/motion/arm", "/motion/home", "/motion/move"} {
		body := `{}`
		if endpoint == "/commands" {
			body = `{"command":"version\nM3"}`
		}
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
		req.Header.Set("Idempotency-Key", "key")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatal(endpoint, w.Code, w.Body.String())
		}
	}
	if len(sim.Commands()) != 0 {
		t.Fatal("stationary rejection sent commands", sim.Commands())
	}
}
func TestAuthAndEventStream(t *testing.T) {
	c, e := carvera.Open(context.Background(), carvera.Config{PollInterval: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	handler := (Server{Machine: c, Token: "test-token"}).Handler()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/status", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/status", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Origin", "https://example.org")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(res.Header)
	}
	buf := make([]byte, len(": connected\n\n"))
	if _, e = io.ReadFull(res.Body, buf); e != nil {
		t.Fatal(e)
	}
	c.Events.Publish("test", map[string]bool{"delivered": true})
	buf = make([]byte, 200)
	n, e := res.Body.Read(buf)
	if e != nil || !bytes.Contains(buf[:n], []byte("event: test")) {
		t.Fatal(string(buf[:n]), e)
	}
}

func TestSSEFiltersWireEventsByDefaultAndSupportsIncludeWire(t *testing.T) {
	c, err := carvera.Open(context.Background(), carvera.Config{PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	srv := httptest.NewServer((Server{Machine: c}).Handler())
	defer srv.Close()

	// 1. Default /events stream filters wire_rx, wire_tx, transport_rx, transport_tx.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel1()
	req1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, srv.URL+"/events", nil)
	res1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	defer res1.Body.Close()
	banner := make([]byte, len(": connected\n\n"))
	if _, err := io.ReadFull(res1.Body, banner); err != nil {
		t.Fatal(err)
	}

	c.Events.Publish("transport_rx", map[string]any{"bytes": 16})
	c.Events.Publish("transport_tx", map[string]any{"bytes": 16})
	c.Events.Publish("wire_rx", map[string]any{"type": 1})
	c.Events.Publish("wire_tx", map[string]any{"type": 1})
	c.Events.Publish("status_marker", map[string]bool{"ok": true})

	buf := make([]byte, 512)
	n, err := res1.Body.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	chunk := string(buf[:n])
	for _, blocked := range []string{"transport_rx", "transport_tx", "wire_rx", "wire_tx"} {
		if strings.Contains(chunk, "event: "+blocked) {
			t.Fatalf("default /events leaked wire event %q: %s", blocked, chunk)
		}
	}
	if !strings.Contains(chunk, "event: status_marker") {
		t.Fatalf("expected status_marker on default /events, got %q", chunk)
	}

	// 2. /events?include_wire=1 forwards wire events.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, srv.URL+"/events?include_wire=1", nil)
	res2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer res2.Body.Close()
	if _, err := io.ReadFull(res2.Body, banner); err != nil {
		t.Fatal(err)
	}

	c.Events.Publish("wire_rx", map[string]any{"type": 7})
	n, err = res2.Body.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(buf[:n]), "event: wire_rx") {
		t.Fatalf("expected wire_rx when include_wire=1, got %q", string(buf[:n]))
	}
}

func TestHTTPPrepareRestartMetadataAndReviewOverrideBody(t *testing.T) {
	c, err := carvera.Open(context.Background(), carvera.Config{PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := (Server{Machine: c}).Handler()

	// POST /jobs with restart metadata query parameters stores them on the job record.
	req := httptest.NewRequest(http.MethodPost, "/jobs?name=restart.nc&restart_source_job_id=src-123&restart_target_line=42", strings.NewReader("G21 G90 G54\nG0 Z10\nG1 X5 F100\nG0 Z10\nM5\nM30\n"))
	req.Header.Set("Idempotency-Key", "http-restart-meta-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST /jobs with restart metadata: got %d %s", w.Code, w.Body.String())
	}
	var op carvera.Record
	if err := json.Unmarshal(w.Body.Bytes(), &op); err != nil {
		t.Fatal(err)
	}
	job, err := c.Record(op.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.RestartSourceJobID != "src-123" || job.RestartTargetLine != 42 {
		t.Fatalf("expected restart metadata (src-123, 42), got (%q, %d)", job.RestartSourceJobID, job.RestartTargetLine)
	}

	// Invalid restart_target_line returns 400.
	badReq := httptest.NewRequest(http.MethodPost, "/jobs?name=restart.nc&restart_target_line=0", strings.NewReader("G1 X1\n"))
	badReq.Header.Set("Idempotency-Key", "http-restart-meta-bad")
	wBad := httptest.NewRecorder()
	h.ServeHTTP(wBad, badReq)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid restart_target_line, got %d", wBad.Code)
	}

	// POST /machining/jobs/{id}/review rejects unknown JSON fields (strict decode)
	// and accepts valid {"allow_stock_rapid_override": true} as well as empty body.
	wUnknown := httptest.NewRecorder()
	h.ServeHTTP(wUnknown, httptest.NewRequest(http.MethodPost, "/machining/jobs/"+job.ID+"/review", strings.NewReader(`{"unknown":true}`)))
	if wUnknown.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field on review endpoint, got %d", wUnknown.Code)
	}
	wValid := httptest.NewRecorder()
	h.ServeHTTP(wValid, httptest.NewRequest(http.MethodPost, "/machining/jobs/"+job.ID+"/review", strings.NewReader(`{"allow_stock_rapid_override":true}`)))
	// Expect a normal ReviewJob response (400 because stock/probe isn't set up, NOT a JSON decode error).
	if strings.Contains(wValid.Body.String(), "unknown field") || strings.Contains(wValid.Body.String(), "EOF") {
		t.Fatalf("valid override body failed JSON decode: %d %s", wValid.Code, wValid.Body.String())
	}
	wEmpty := httptest.NewRecorder()
	h.ServeHTTP(wEmpty, httptest.NewRequest(http.MethodPost, "/machining/jobs/"+job.ID+"/review", nil))
	if strings.Contains(wEmpty.Body.String(), "EOF") {
		t.Fatalf("empty body failed JSON decode: %d %s", wEmpty.Code, wEmpty.Body.String())
	}
}
