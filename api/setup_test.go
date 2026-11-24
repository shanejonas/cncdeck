package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
)

func TestSetupEndpointsOnReadOnlyConnection(t *testing.T) {
	s, e := simulator.Start(simulator.Faults{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	c, e := carvera.Open(context.Background(), carvera.Config{Target: s.Address(), ConfigurationDirectory: t.TempDir(), PollInterval: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	h := (Server{Machine: c}).Handler()
	request := func(method, path, body string, status int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var config carvera.Configuration
	if e := json.Unmarshal(request("POST", "/configuration", "", 200), &config); e != nil {
		t.Fatal(e)
	}
	request("POST", "/profile", `{"configuration_id":"`+config.ID+`"}`, 200)
	request("GET", "/tools", "", 200)
	request("POST", "/tools/check", `{"expected_tool":1}`, 200)
	request("POST", "/probes/check", `{"expected_tool":1}`, 400)
	request("POST", "/tools/check", `{"expected_tool":1,"command":"M493.3 Z1"}`, 400)
	request("POST", "/input-checks", `{"input":"probe"}`, 200)
	request("POST", "/gcode/inspect", "G21 G90 G54 G1 X-2 F100\nM3 S10000", 200)
	request("POST", "/gcode/preflight", "G21 G90 G54 G1 X-2 F100\nM3 S10000", 200)
	for _, path := range []string{"/commands", "/motion/home", "/motion/move", "/probes", "/control/halt", "/jobs/abc/start"} {
		body := `{}`
		if path == "/commands" {
			body = `{"command":"M3"}`
		}
		request(http.MethodPost, path, body, http.StatusForbidden)
	}
	for _, command := range s.Commands() {
		switch {
		case command == "?", command == "realtime:3f", command == "model", command == "version", command == "diagnose", command == "$G", command == "$#", command == "M493.4", command == "G28.6", strings.HasPrefix(command, "ls -s "), strings.HasPrefix(command, "download /sd/config."):
		default:
			t.Fatal("unexpected wire command", command)
		}
	}
}
