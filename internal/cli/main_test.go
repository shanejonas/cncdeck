package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cncdeck/simulator"
)

func TestStationaryCaptureAgainstProtocolSimulator(t *testing.T) {
	s, e := simulator.Start(simulator.Faults{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	out := filepath.Join(t.TempDir(), "capture")
	if e = stationary([]string{"--target", s.Address(), "--storage", "--out", out}); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(out, "summary.json"))
	if e != nil {
		t.Fatal(e)
	}
	var report map[string]any
	if e = json.Unmarshal(b, &report); e != nil {
		t.Fatal(e)
	}
	if report["hardware_motion_enabled"] != false || report["test_file_deleted"] != true {
		t.Fatal(report)
	}
	events, e := os.ReadFile(filepath.Join(out, "events.jsonl"))
	if e != nil || len(events) == 0 {
		t.Fatal("missing capture", e)
	}
}

func TestTextStationaryCaptureWithMultipleSizes(t *testing.T) {
	s, err := simulator.StartProtocol("legacy", simulator.Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := filepath.Join(t.TempDir(), "capture")
	if err = stationary([]string{"--target", s.Address(), "--protocol", "legacy", "--storage", "--storage-sizes", "128,129,8192,8193", "--out", out}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(out, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Completed    bool
		StorageTests []struct {
			Deleted bool
			File    struct {
				Bytes    int
				Verified bool
			}
		} `json:"storage_tests"`
	}
	if err = json.Unmarshal(b, &report); err != nil {
		t.Fatal(err)
	}
	if !report.Completed || len(report.StorageTests) != 4 {
		t.Fatal(string(b))
	}
	for _, test := range report.StorageTests {
		if !test.Deleted || !test.File.Verified {
			t.Fatal(test)
		}
	}
}

func TestStorageSizeValidation(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "33554433", "128,nope"} {
		if _, err := parseStorageSizes(value); err == nil {
			t.Fatal(value)
		}
	}
}

func TestFirmwareCLIRequests(t *testing.T) {
	var method, path, body, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, key = r.Method, r.URL.RequestURI(), r.Header.Get("Idempotency-Key")
		var b any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&b)
		}
		data, _ := json.Marshal(b)
		body = string(data)
		w.Write([]byte("{}\n"))
	}))
	defer srv.Close()
	if err := run([]string{"firmware", "check", "--url", srv.URL}); err != nil {
		t.Fatal(err)
	}
	if method != "GET" || path != "/firmware/updates?source=community" {
		t.Fatal(method, path)
	}
	if err := run([]string{"firmware", "download", "--url", srv.URL, "--source", "official", "--version", "1.0.8"}); err != nil {
		t.Fatal(err)
	}
	if method != "POST" || path != "/firmware/downloads" || !strings.Contains(body, `"source":"official"`) {
		t.Fatal(method, path, body)
	}
	if err := run([]string{"firmware", "install", "--url", srv.URL, "--key", "cli-key", "--from-version", "2.0.0c", "--after-protocol", "legacy", "--allow-startup-motion", "abc"}); err != nil {
		t.Fatal(err)
	}
	if method != "POST" || path != "/firmware/installations" || key != "cli-key" || !strings.Contains(body, `"allow_startup_motion":true`) || !strings.Contains(body, `"artifact":"abc"`) {
		t.Fatal(method, path, key, body)
	}
	if err := run([]string{"firmware", "verify", "--url", srv.URL, "op-id"}); err != nil {
		t.Fatal(err)
	}
	if path != "/firmware/installations/op-id/verify" {
		t.Fatal(path)
	}
}
