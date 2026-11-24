package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/firmware"
	"cncdeck/simulator"
)

type firmwareTransport func(*http.Request) (*http.Response, error)

func (f firmwareTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFirmwareHTTPWorkflow(t *testing.T) {
	image := make([]byte, 1024)
	binary.LittleEndian.PutUint32(image, 0x10008000)
	binary.LittleEndian.PutUint32(image[4:], 65)
	sum := fmt.Sprintf("%x", sha256.Sum256(image))
	client := firmware.Client{HTTP: &http.Client{Transport: firmwareTransport(func(r *http.Request) (*http.Response, error) {
		data := image
		if r.URL.Host == "api.github.com" {
			if !strings.Contains(r.URL.Path, "Carvera-Community/Carvera_Community_Firmware") {
				t.Error(r.URL)
			}
			data = []byte(fmt.Sprintf(`{"tag_name":"2.2.0c","assets":[{"id":123,"name":"firmware-2.2.0c.bin","size":1024,"digest":"sha256:%s","browser_download_url":"https://github.com/Carvera-Community/Carvera_Community_Firmware/releases/download/2.2.0c/firmware-2.2.0c.bin"}]}`, sum))
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}}
	c, err := carvera.Open(context.Background(), carvera.Config{FirmwareClient: &client, FirmwareDirectory: t.TempDir(), PollInterval: time.Hour, SimulatorFaults: simulator.Faults{Version: "2.0.0c"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := (Server{Machine: c}).Handler()
	request := func(method, path, body string, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := request("GET", "/firmware/updates", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"update_available"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("POST", "/firmware/downloads", `{}`, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), sum) {
		t.Fatal(w.Code, w.Body.String())
	}
	q := fmt.Sprintf(`{"artifact":"%s","expected_version":"2.0.0c","after_protocol":"framed","allow_startup_motion":true}`, sum)
	w = request("POST", "/firmware/installations", q, "")
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("POST", "/firmware/installations", q, "api-install")
	var op carvera.Record
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &op) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if w.Header().Get("Location") != "/operations/"+op.ID {
		t.Fatal(w.Header())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, err := c.Record(op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r.State == "completed" {
			break
		}
		if r.State == "failed" || r.State == "unknown" || time.Now().After(deadline) {
			t.Fatal(r)
		}
		time.Sleep(10 * time.Millisecond)
	}
	w = request("POST", "/firmware/installations", q, "api-install")
	var again carvera.Record
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &again) != nil || again.ID != op.ID {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("GET", "/firmware/operations", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), op.ID) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("GET", "/firmware/updates", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"current"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}
