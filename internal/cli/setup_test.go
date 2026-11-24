package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cncdeck/carvera"
)

func TestInputWizardRequiresOperatorInput(t *testing.T) {
	var samples []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/input-checks" {
			var q struct {
				State string `json:"state"`
			}
			if e := json.NewDecoder(r.Body).Decode(&q); e != nil {
				t.Error(e)
			}
			samples = append(samples, q.State)
		}
		v, _ := json.Marshal(carvera.InputVerification{Input: "cover", Steps: []string{"closed", "open", "closed"}})
		_ = json.NewEncoder(w).Encode(carvera.Record{ID: "input-id", Kind: "input-check", State: "sampling", Result: v})
	}))
	defer srv.Close()
	var prompts bytes.Buffer
	e := inputWizard([]string{"--url", srv.URL, "cover"}, strings.NewReader(""), &prompts)
	if e == nil || len(samples) != 0 || !strings.Contains(prompts.String(), "closed") {
		t.Fatal(samples, e)
	}
	e = inputWizard([]string{"--url", srv.URL, "cover"}, strings.NewReader("\n\n\n"), io.Discard)
	if e != nil || strings.Join(samples, ",") != "closed,open,closed" {
		t.Fatal(samples, e)
	}
}

func TestSetupCLIRequests(t *testing.T) {
	var method, path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = w.Write([]byte("{}\n"))
	}))
	defer srv.Close()
	if e := run([]string{"probe-check", "--url", srv.URL, "--tool", "3", "--tlo", "-20.734", "--probe-type", "wired-touchplate"}); e != nil {
		t.Fatal(e)
	}
	if method != "POST" || path != "/probes/check" || !strings.Contains(body, `"expected_tlo_mm":-20.734`) {
		t.Fatal(method, path, body)
	}
	if e := run([]string{"config", "diff", "--url", srv.URL, "before", "after"}); e != nil {
		t.Fatal(e)
	}
	if path != "/configuration/diff?before=before&after=after" {
		t.Fatal(path)
	}
	profile := filepath.Join(t.TempDir(), "profile.json")
	if e := run([]string{"profile", "save", "--url", srv.URL, "--out", profile, "backup-id"}); e != nil {
		t.Fatal(e)
	}
	if path != "/profile" || !strings.Contains(body, `"configuration_id":"backup-id"`) {
		t.Fatal(path, body)
	}
	info, e := os.Stat(profile)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, e)
	}
	if e := run([]string{"profile", "show", "--url", srv.URL, "--out", profile}); e == nil {
		t.Fatal("overwrote existing profile")
	}
}

func TestOfflineInspectionNeedsNoDaemon(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "part.nc")
	if e := os.WriteFile(program, []byte("G21 G90 G54 G1 X5 F100\nM30"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := run([]string{"inspect", program}); e != nil {
		t.Fatal(e)
	}
	s := filepath.Join(dir, "setup.json")
	if e := os.WriteFile(s, []byte(`{} {}`), 0600); e != nil {
		t.Fatal(e)
	}
	if e := run([]string{"inspect", "--setup", s, program}); e == nil {
		t.Fatal("accepted trailing setup JSON")
	}
}
