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
