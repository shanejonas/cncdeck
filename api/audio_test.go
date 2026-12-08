package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
)

func writeAudioTestWAV(t *testing.T, path string, sampleRate int, tones []struct{ hz, amp float64 }) {
	t.Helper()
	numFrames := sampleRate / 2 // 0.5s
	dataBytes := numFrames * 2

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataBytes))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataBytes))

	for i := 0; i < numFrames; i++ {
		sec := float64(i) / float64(sampleRate)
		var v float64
		for _, tone := range tones {
			v += tone.amp * math.Sin(2.0*math.Pi*tone.hz*sec)
		}
		if v > 0.999 {
			v = 0.999
		} else if v < -0.999 {
			v = -0.999
		}
		_ = binary.Write(&buf, binary.LittleEndian, int16(math.Round(v*32767.0)))
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatalf("write audio test WAV: %v", err)
	}
}

func openAudioAPITestController(t *testing.T, audioInput string, autoStart bool) *carvera.Controller {
	t.Helper()
	c, err := carvera.Open(context.Background(), carvera.Config{
		Database:       filepath.Join(t.TempDir(), "state.db"),
		PollInterval:   100 * time.Millisecond,
		AudioInput:     audioInput,
		AudioAutoStart: autoStart,
	})
	if err != nil {
		t.Fatalf("open controller: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestAudioHTTPEndpointsAndSSEStream(t *testing.T) {
	wavPath := filepath.Join(t.TempDir(), "chatter_48k.wav")
	writeAudioTestWAV(t, wavPath, 48000, []struct{ hz, amp float64 }{
		{hz: 400, amp: 0.25},
		{hz: 800, amp: 0.12},
		{hz: 1840, amp: 0.45},
	})

	c := openAudioAPITestController(t, "file:"+wavPath, false)
	h := (Server{Machine: c}).Handler()
	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. GET /machining/audio/status
	resp, err := http.Get(ts.URL + "/machining/audio/status")
	if err != nil {
		t.Fatalf("GET status: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status code = %d", resp.StatusCode)
	}
	var status carvera.AudioStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	_ = resp.Body.Close()
	if status.Running || status.ConfiguredInput != "file:"+wavPath {
		t.Fatalf("unexpected initial status: %+v", status)
	}

	// 2. GET /machining/audio/devices
	resp, err = http.Get(ts.URL + "/machining/audio/devices")
	if err != nil {
		t.Fatalf("GET devices: %v", err)
	}
	var devices []carvera.AudioDevice
	if err := json.NewDecoder(resp.Body).Decode(&devices); err != nil {
		t.Fatalf("decode devices: %v", err)
	}
	_ = resp.Body.Close()
	foundWAV := false
	for _, d := range devices {
		if d.ID == "file:"+wavPath {
			foundWAV = true
			break
		}
	}
	if !foundWAV {
		t.Fatalf("expected configured WAV in /machining/audio/devices, got %+v", devices)
	}

	// 3. PUT /machining/audio/config
	cfgBody := `{"rpm":12000,"flutes":2,"auto_nudge":false,"chatter_threshold":60}`
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/machining/audio/config", strings.NewReader(cfgBody))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT config: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT config status = %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode config status: %v", err)
	}
	_ = resp.Body.Close()
	if status.ChatterThreshold != 60 || status.RPM != 12000 || status.Flutes != 2 {
		t.Fatalf("unexpected updated config status: %+v", status)
	}

	// 4. POST /machining/audio/start (empty body uses configured WAV)
	resp, err = http.Post(ts.URL+"/machining/audio/start", "application/json", nil)
	if err != nil {
		t.Fatalf("POST start: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST start status = %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode start status: %v", err)
	}
	_ = resp.Body.Close()
	if !status.Running || status.Backend != "file" {
		t.Fatalf("expected running file capture, got %+v", status)
	}

	// 5. GET /machining/audio/stream (SSE)
	streamCtx, streamCancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer streamCancel()
	streamReq, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/machining/audio/stream", nil)
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer streamResp.Body.Close()

	if ct := streamResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	scanner := bufio.NewScanner(streamResp.Body)
	var curEvent string
	gotStatusEvent := false
	fftFrames := 0
	var lastFrame carvera.AudioFrame

	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			curEvent = strings.TrimPrefix(line, "event: ")
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			payload := strings.TrimPrefix(line, "data: ")
			switch curEvent {
			case "audio_status":
				var st carvera.AudioStatus
				if err := json.Unmarshal([]byte(payload), &st); err != nil {
					t.Fatalf("unmarshal audio_status SSE: %v", err)
				}
				if !st.Running {
					t.Fatalf("expected Running=true in initial audio_status event, got %+v", st)
				}
				gotStatusEvent = true
			case "audio_fft":
				var fr carvera.AudioFrame
				if err := json.Unmarshal([]byte(payload), &fr); err != nil {
					t.Fatalf("unmarshal audio_fft SSE: %v", err)
				}
				lastFrame = fr
				fftFrames++
				if fftFrames >= 2 {
					streamCancel()
				}
			}
		}
	}
	if !gotStatusEvent {
		t.Fatal("missing initial audio_status SSE event")
	}
	if fftFrames < 2 {
		t.Fatalf("expected at least 2 audio_fft SSE events, got %d", fftFrames)
	}
	if len(lastFrame.Bins) != 256 || !lastFrame.ChatterActive || lastFrame.ChatterIndex <= 60 {
		t.Fatalf("unexpected SSE audio_fft frame: bins=%d active=%v idx=%.2f peak=%.2f",
			len(lastFrame.Bins), lastFrame.ChatterActive, lastFrame.ChatterIndex, lastFrame.PeakChatterHz)
	}

	// 6. POST /machining/audio/stop
	resp, err = http.Post(ts.URL+"/machining/audio/stop", "application/json", nil)
	if err != nil {
		t.Fatalf("POST stop: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST stop status = %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode stop status: %v", err)
	}
	_ = resp.Body.Close()
	if status.Running {
		t.Fatalf("expected Running=false after stop, got %+v", status)
	}
}

func TestAudioHTTPBearerTokenAuth(t *testing.T) {
	const secret = "audio-bearer-secret"
	c := openAudioAPITestController(t, "", false)
	h := (Server{Machine: c, Token: secret}).Handler()

	routes := []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodGet, "/machining/audio/status", nil},
		{http.MethodGet, "/machining/audio/devices", nil},
		{http.MethodPost, "/machining/audio/start", []byte(`{}`)},
		{http.MethodPost, "/machining/audio/stop", nil},
		{http.MethodPut, "/machining/audio/config", []byte(`{"rpm":12000,"flutes":2}`)},
		{http.MethodGet, "/machining/audio/stream", nil},
	}

	for _, rt := range routes {
		w := doRawRequest(t, h, rt.method, rt.path, rt.body, nil, "")
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without token: expected 401, got %d", rt.method, rt.path, w.Code)
		}
		wBad := doRawRequest(t, h, rt.method, rt.path, rt.body, map[string]string{
			"Authorization": "Bearer wrong-token",
		}, "")
		if wBad.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with bad token: expected 401, got %d", rt.method, rt.path, wBad.Code)
		}
	}

	// Authorized requests succeed on non-streaming endpoints.
	authHdr := map[string]string{"Authorization": "Bearer " + secret}
	for _, rt := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodGet, "/machining/audio/status", nil},
		{http.MethodGet, "/machining/audio/devices", nil},
		{http.MethodPut, "/machining/audio/config", []byte(`{"rpm":14000,"flutes":3,"auto_nudge":true}`)},
		{http.MethodPost, "/machining/audio/stop", nil},
	} {
		w := doRawRequest(t, h, rt.method, rt.path, rt.body, authHdr, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s with valid token: expected 200, got %d (%s)", rt.method, rt.path, w.Code, w.Body.String())
		}
	}
}

func TestAudioHTTPSecurityRejectionsAndMCPTools(t *testing.T) {
	c := openAudioAPITestController(t, "", false)
	h := (Server{Machine: c}).Handler()

	// Reject untrusted file: input via POST /machining/audio/start
	w := doRawRequest(t, h, http.MethodPost, "/machining/audio/start", []byte(`{"input":"file:/etc/passwd"}`), nil, "")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "daemon command line") {
		t.Fatalf("expected 400 rejecting untrusted file input, got %d: %s", w.Code, w.Body.String())
	}

	// Reject flag-injection string via POST /machining/audio/start
	w = doRawRequest(t, h, http.MethodPost, "/machining/audio/start", []byte(`{"input":"avfoundation:-loglevel"}`), nil, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting flag-injection input, got %d: %s", w.Code, w.Body.String())
	}

	// Reject untrusted file: input via PUT /machining/audio/config
	w = doRawRequest(t, h, http.MethodPut, "/machining/audio/config", []byte(`{"input":"file:/etc/passwd"}`), nil, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting untrusted file in config, got %d: %s", w.Code, w.Body.String())
	}

	// Reject unknown JSON fields
	w = doRawRequest(t, h, http.MethodPost, "/machining/audio/start", []byte(`{"unknown_field":true}`), nil, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting unknown field, got %d: %s", w.Code, w.Body.String())
	}

	// Verify MCP tools get_audio_chatter_status and configure_audio_chatter over /mcp.
	callMCP := func(id int, tool string, args map[string]any) map[string]any {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      tool,
				"arguments": args,
			},
		})
		res := doRawRequest(t, h, http.MethodPost, "/mcp", payload, nil, "")
		if res.Code != http.StatusOK {
			t.Fatalf("MCP %s HTTP %d: %s", tool, res.Code, res.Body.String())
		}
		var rpc map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &rpc); err != nil {
			t.Fatalf("unmarshal MCP %s: %v", tool, err)
		}
		return rpc["result"].(map[string]any)
	}

	res := callMCP(1, "configure_audio_chatter", map[string]any{
		"action":            "configure",
		"rpm":               15000,
		"flutes":            3,
		"auto_nudge":        true,
		"chatter_threshold": 58,
	})
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("configure_audio_chatter failed: %+v", res)
	}

	res = callMCP(2, "get_audio_chatter_status", map[string]any{})
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("get_audio_chatter_status failed: %+v", res)
	}
	content := res["content"].([]any)[0].(map[string]any)["text"].(string)
	var mcpStatus carvera.AudioStatus
	if err := json.Unmarshal([]byte(content), &mcpStatus); err != nil {
		t.Fatalf("unmarshal MCP AudioStatus: %v", err)
	}
	if mcpStatus.RPM != 15000 || mcpStatus.Flutes != 3 || !mcpStatus.AutoNudge || mcpStatus.ChatterThreshold != 58 {
		t.Fatalf("unexpected MCP audio status after configure: %+v", mcpStatus)
	}

	// MCP configure_audio_chatter must also reject untrusted file: inputs.
	res = callMCP(3, "configure_audio_chatter", map[string]any{
		"action": "start",
		"input":  "file:/etc/passwd",
	})
	if isErr, _ := res["isError"].(bool); !isErr {
		t.Fatalf("expected MCP configure_audio_chatter to reject untrusted file input, got %+v", res)
	}
}
