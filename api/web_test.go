package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
)

func TestBrowserAccessAndStationaryBoundary(t *testing.T) {
	sim, err := simulator.Start(simulator.Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	c, err := carvera.Open(context.Background(), carvera.Config{Target: sim.Address(), ConfigurationDirectory: t.TempDir(), PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := (Server{Machine: c, Token: "test-token", AllowedHosts: []string{"127.0.0.1:8080", "localhost:8080"}}).Handler()
	request := func(method, path, host, origin, site, client, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		r.Host = host
		for key, value := range map[string]string{"Origin": origin, "Sec-Fetch-Site": site, "X-CNCdeck-Client": client, "Authorization": token} {
			if value != "" {
				r.Header.Set(key, value)
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s with origin %q: %d %s", method, path, origin, w.Code, w.Body.String())
		}
		return w
	}
	for _, path := range []string{"/", "/assets/app.js", "/assets/style.css", "/ui/config"} {
		w := request("GET", path, "127.0.0.1:8080", "", "none", "", "", "", 200)
		if w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("missing web response protection")
		}
		if strings.Contains(w.Body.String(), "test-token") {
			t.Fatal("public assets exposed token")
		}
	}
	page := request("GET", "/", "127.0.0.1:8080", "", "none", "", "", "", 200)
	worker := request("GET", "/assets/model-worker.js", "127.0.0.1:8080", "", "same-origin", "", "", "", 200)
	if strings.Contains(page.Header().Get("Content-Security-Policy"), "'unsafe-eval'") || !strings.Contains(worker.Header().Get("Content-Security-Policy"), "'unsafe-eval'") {
		t.Fatal("CAD worker policy leaked into main page")
	}
	request("GET", "/status", "127.0.0.1:8080", "", "same-origin", "web", "", "", 401)
	request("GET", "/status", "127.0.0.1:8080", "", "same-origin", "web", "Bearer test-token", "", 200)
	request("POST", "/gcode/inspect", "127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", "web", "Bearer test-token", "G21 G90 G54 G1 X1 F100", 200)
	for _, origin := range []string{"https://evil.example", "null", "http://localhost:8080", "https://127.0.0.1:8080", "http://127.0.0.1:8080/"} {
		request("POST", "/configuration", "127.0.0.1:8080", origin, "same-origin", "web", "Bearer test-token", "", 403)
	}
	request("POST", "/configuration", "127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", "", "Bearer test-token", "", 403)
	request("GET", "/status", "127.0.0.1:8080", "", "cross-site", "web", "Bearer test-token", "", 403)
	request("GET", "/status", "127.0.0.1:8080", "", "same-site", "web", "Bearer test-token", "", 403)
	request("GET", "/status", "rebound.example:8080", "http://rebound.example:8080", "same-origin", "web", "Bearer test-token", "", 403)
	request("GET", "/status", "127.0.0.1:8080", "", "", "", "Bearer test-token", "", 200)
	for _, path := range []string{"/motion/arm", "/motion/home", "/motion/move", "/probes", "/control/halt", "/jobs/test/start"} {
		request("POST", path, "127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", "web", "Bearer test-token", "{}", 403)
	}
	if len(sim.Commands()) != 0 {
		t.Fatal("web/API checks unexpectedly sent hardware commands", sim.Commands())
	}
}

func TestWebCanBeDisabled(t *testing.T) {
	c, err := carvera.Open(context.Background(), carvera.Config{PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := (Server{Machine: c, DisableWeb: true}).Handler()
	for _, path := range []string{"/", "/assets/app.js", "/ui/config"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 {
			t.Fatal(path, w.Code)
		}
	}
	r := httptest.NewRequest("GET", "http://localhost:8080/status", nil)
	r.Header.Set("Origin", "http://localhost:8080")
	r.Header.Set("X-CNCdeck-Client", "web")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestLegacyAndCurrentBrowserHeadersKeepAccessChecks(t *testing.T) {
	for _, header := range []string{"X-CNCdeck-Client", "X-Carvera-Client"} {
		for _, test := range []struct {
			origin, token string
			allowed       bool
		}{
			{"http://localhost:8080", "Bearer rename-test", true},
			{"https://elsewhere.example", "Bearer rename-test", false},
			{"http://localhost:8080", "", false},
		} {
			r := httptest.NewRequest("GET", "http://localhost:8080/status", nil)
			r.Header.Set(header, "web")
			r.Header.Set("Origin", test.origin)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			r.Header.Set("Authorization", test.token)
			w := httptest.NewRecorder()
			if got := (Server{Token: "rename-test", AllowedHosts: []string{"localhost:8080"}}).authorizeHTTP(w, r); got != test.allowed {
				t.Fatalf("%s origin %s: allowed %v", header, test.origin, got)
			}
		}
	}
}
