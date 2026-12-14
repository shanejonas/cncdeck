package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func buildAPITestWAV(sampleRate int, seconds float64) []byte {
	n := int(float64(sampleRate) * seconds)
	samples := make([]int16, n)
	var rng uint64 = 0xfeedfacecafebeef
	nextNoise := func() float64 {
		rng ^= rng << 13
		rng ^= rng >> 7
		rng ^= rng << 17
		return float64(int64(rng>>11))/float64(1<<52) - 1.0
	}
	for i := 0; i < n; i++ {
		sec := float64(i) / float64(sampleRate)
		sig := 0.14*nextNoise() + 0.10*math.Sin(2*math.Pi*310*sec)
		if sec >= 0.6 {
			sig += 0.25*math.Sin(2*math.Pi*200*sec) + 0.18*math.Sin(2*math.Pi*400*sec)
		}
		if sig > 1 {
			sig = 1
		} else if sig < -1 {
			sig = -1
		}
		samples[i] = int16(math.Round(sig * 32767.0))
	}
	dataSize := len(samples) * 2
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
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
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataSize))
	for _, s := range samples {
		_ = binary.Write(&buf, binary.LittleEndian, s)
	}
	return buf.Bytes()
}

func TestSimulatorChaosRoutesAndHardware404(t *testing.T) {
	// 1. Hardware-style controller (Target set to external TCP server, no simulator attached):
	//    All /simulator/* routes must return 404 JSON "simulator not attached",
	//    while /twin/* routes still succeed.
	extSim, err := simulator.Start(simulator.Faults{})
	if err != nil {
		t.Fatalf("start external sim: %v", err)
	}
	defer extSim.Close()

	hwCtrl, err := carvera.Open(context.Background(), carvera.Config{
		Target:       extSim.Address(),
		Capability:   carvera.ReadOnly,
		Database:     filepath.Join(t.TempDir(), "hw.db"),
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("Open hardware controller: %v", err)
	}
	defer hwCtrl.Close()

	hHW := (Server{Machine: hwCtrl}).Handler()
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/simulator/state", nil},
		{http.MethodPost, "/simulator/faults", map[string]any{"cover_open": true}},
		{http.MethodPost, "/simulator/power-cycle", nil},
		{http.MethodPost, "/simulator/inject", map[string]any{"kind": "h41_stall"}},
		{http.MethodPost, "/simulator/replay", map[string]any{"stop": true}},
	} {
		w := doJSON(t, hHW, tc.method, tc.path, tc.body)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s %s without simulator: got %d, want 404 (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "simulator not attached") {
			t.Fatalf("%s %s 404 body = %s, want 'simulator not attached'", tc.method, tc.path, w.Body.String())
		}
	}

	// Verify /twin/* routes work on real hardware too.
	for _, path := range []string{"/twin/fingerprint", "/twin/shadow"} {
		w := doJSON(t, hHW, http.MethodGet, path, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s on hardware: got %d (%s)", path, w.Code, w.Body.String())
		}
	}

	// 2. Controller with attached simulator: exercise all chaos & replay routes.
	simCtrl := openTestSimController(t, simulator.CarveraAir220cFaults(25.0))
	h := (Server{Machine: simCtrl, CameraSnapshotURL: "sim://"}).Handler()

	// GET /camera/snapshot with sim://
	camReq := httptest.NewRequest(http.MethodGet, "/camera/snapshot", nil)
	camRec := httptest.NewRecorder()
	h.ServeHTTP(camRec, camReq)
	if camRec.Code != http.StatusOK || camRec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("GET /camera/snapshot (sim://): code=%d ct=%q", camRec.Code, camRec.Header().Get("Content-Type"))
	}
	if len(camRec.Body.Bytes()) < 100 || camRec.Body.Bytes()[0] != 0xFF || camRec.Body.Bytes()[1] != 0xD8 {
		t.Fatalf("GET /camera/snapshot (sim://): invalid JPEG payload len=%d", len(camRec.Body.Bytes()))
	}

	// GET /simulator/state
	w := doJSON(t, h, http.MethodGet, "/simulator/state", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /simulator/state: %d %s", w.Code, w.Body.String())
	}
	var st simulator.ChaosState
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if st.Profile != simulator.ProfileCarveraAir220c {
		t.Fatalf("profile = %q, want %q", st.Profile, simulator.ProfileCarveraAir220c)
	}

	// POST /simulator/faults
	w = doJSON(t, h, http.MethodPost, "/simulator/faults", map[string]any{
		"time_scale":        30.0,
		"cover_open":        true,
		"tlo_shift_mm":      0.25,
		"saw_cut_slope_x":   0.005,
		"saw_cut_slope_y":   -0.003,
		"saw_cut_ripple_mm": 0.08,
		"skew_deg":          0.4,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /simulator/faults: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode faults response: %v", err)
	}
	if !st.CoverOpen || st.TLOShiftMM != 0.25 || st.TimeScale != 30.0 {
		t.Fatalf("unexpected fault state: %+v", st)
	}
	if st.Workpiece == nil || st.Workpiece.SawCutSlopeX != 0.005 || st.Workpiece.SawCutRippleMM != 0.08 || st.Workpiece.SkewDeg != 0.4 {
		t.Fatalf("unexpected workpiece geometry after /simulator/faults: %+v", st.Workpiece)
	}

	// POST /simulator/inject: bogging, chatter, tlo_shift, h41_stall, wifi_drop
	w = doJSON(t, h, http.MethodPost, "/simulator/inject", map[string]any{"kind": "bogging", "duration_sec": 3.0})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"bogging_active":true`) {
		t.Fatalf("inject bogging: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodPost, "/simulator/inject", map[string]any{"kind": "chatter", "freq_hz": 2450.0, "duration_sec": 3.0})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"chatter_active":true`) {
		t.Fatalf("inject chatter: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodPost, "/simulator/inject", map[string]any{"kind": "tlo_shift", "delta_mm": -0.35})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"tlo_shift_mm":-0.35`) {
		t.Fatalf("inject tlo_shift: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodPost, "/simulator/inject", map[string]any{"kind": "h41_stall"})
	if w.Code != http.StatusOK {
		t.Fatalf("inject h41_stall: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.State != "Alarm" || st.HaltCode != simulator.HaltSpindleAlarm {
		t.Fatalf("after h41_stall: state=%q halt=%d, want Alarm/41", st.State, st.HaltCode)
	}

	// POST /simulator/power-cycle clears H:41 alarm.
	w = doJSON(t, h, http.MethodPost, "/simulator/power-cycle", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /simulator/power-cycle: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.State != "Idle" || st.HaltCode != 0 {
		t.Fatalf("after power-cycle: state=%q halt=%d, want Idle/0", st.State, st.HaltCode)
	}

	// POST /simulator/inject: wifi_drop (short duration so reconnect doesn't stall test).
	w = doJSON(t, h, http.MethodPost, "/simulator/inject", map[string]any{"kind": "wifi_drop", "duration_sec": 0.2})
	if w.Code != http.StatusOK {
		t.Fatalf("inject wifi_drop: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.WiFiDropped {
		t.Fatalf("expected wifi_dropped=true immediately after wifi_drop inject, got %+v", st)
	}

	// POST /simulator/replay using a saved FlightRecording.
	simCtrl.BeginFlightRecording("replay-job-1", "replay.nc")
	t0 := time.Now().UTC().Add(-5 * time.Second)
	pwm := 0.72
	simCtrl.RecordTelemetrySample(carvera.TelemetrySample{At: t0, State: "Run", LineNumber: 10, SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &pwm})
	simCtrl.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(2 * time.Second), State: "Run", LineNumber: 20, SpindleRPM: 12000, TargetRPM: 12000, SpindlePWM: &pwm})
	if _, err := simCtrl.FinishFlightRecording("replay-job-1"); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}

	w = doJSON(t, h, http.MethodPost, "/simulator/replay", map[string]any{"job_id": "replay-job-1", "speed": 1.0})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /simulator/replay start: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.ReplayActive {
		t.Fatalf("expected replay_active=true, got %+v", st)
	}
	w = doJSON(t, h, http.MethodPost, "/simulator/replay", map[string]any{"stop": true})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /simulator/replay stop: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.ReplayActive {
		t.Fatalf("expected replay_active=false after stop, got %+v", st)
	}
}

func TestTwinDynamicsGauntletParetoAndShadowRoutes(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// Seed a tool and a flight recording for calibration + stability-lobes lookup.
	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           1,
		Name:             "3.175mm 2F Flat",
		Kind:             "endmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12.0,
		StickoutMM:       20.0,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   25.0,
		Flutes:           2,
	}); err != nil {
		t.Fatalf("UpsertTool: %v", err)
	}

	c.BeginFlightRecording("twin-cal-job", "cal.nc")
	t0 := time.Now().UTC().Add(-30 * time.Second)
	pwm := 0.685
	temp := 33.5
	for i := 0; i < 5; i++ {
		p := pwm
		tc := temp
		c.RecordTelemetrySample(carvera.TelemetrySample{
			At:           t0.Add(time.Duration(i) * time.Second),
			State:        "Run",
			LineNumber:   i + 1,
			ActiveTool:   1,
			SpindleRPM:   12000,
			TargetRPM:    12000,
			SpindlePWM:   &p,
			SpindleTempC: &tc,
			FeedMMMin:    350,
		})
	}
	if _, err := c.FinishFlightRecording("twin-cal-job"); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}

	// GET /twin/fingerprint
	w := doJSON(t, h, http.MethodGet, "/twin/fingerprint", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /twin/fingerprint: %d %s", w.Code, w.Body.String())
	}
	var fp workspace.MachineFingerprint
	if err := json.Unmarshal(w.Body.Bytes(), &fp); err != nil {
		t.Fatal(err)
	}
	if fp.MaxSpindlePWM <= 0 {
		t.Fatalf("unexpected default fingerprint: %+v", fp)
	}

	// POST /twin/fingerprint/calibrate
	w = doJSON(t, h, http.MethodPost, "/twin/fingerprint/calibrate", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /twin/fingerprint/calibrate: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &fp); err != nil {
		t.Fatal(err)
	}
	if fp.RecordingCount < 1 || fp.SampleCount < 5 {
		t.Fatalf("calibrated fingerprint missing observations: %+v", fp)
	}

	// POST /twin/stability-lobes
	w = doJSON(t, h, http.MethodPost, "/twin/stability-lobes", map[string]any{
		"tool_number": 1,
		"material":    "aluminum_6061",
		"rpm_min":     7000,
		"rpm_max":     14000,
		"step_rpm":    500,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /twin/stability-lobes: %d %s", w.Code, w.Body.String())
	}
	var lobes workspace.StabilityLobeReport
	if err := json.Unmarshal(w.Body.Bytes(), &lobes); err != nil {
		t.Fatal(err)
	}
	if len(lobes.Points) == 0 || lobes.RecommendedRPM < 7000 {
		t.Fatalf("unexpected stability lobes report: %+v", lobes)
	}

	sampleProg := "G21 G90 G54\nT1 M6\nM3 S12000\nG0 Z10\nG0 X20 Y20\nG1 Z-1.0 F120\nG1 X55 Y20 F450\nG1 X55 Y40 F450\nG0 Z10\nM5\n"

	// POST /twin/virtual-fai
	w = doJSON(t, h, http.MethodPost, "/twin/virtual-fai", map[string]any{
		"program":       sampleProg,
		"material":      "aluminum_6061",
		"resolution_mm": 1.5,
		"trials":        80,
		"features": []map[string]any{
			{
				"name":               "Bore A",
				"kind":               "bore",
				"nominal_mm":         10.0,
				"tolerance_plus_mm":  0.08,
				"tolerance_minus_mm": 0.08,
				"position_mm":        []float64{35, 20, -1},
			},
			{
				"name":               "Top Height",
				"kind":               "height",
				"nominal_mm":         19.0,
				"tolerance_plus_mm":  0.10,
				"tolerance_minus_mm": 0.10,
				"position_mm":        []float64{40, 30, -1},
			},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /twin/virtual-fai: %d %s", w.Code, w.Body.String())
	}
	var fai workspace.VirtualFAIReport
	if err := json.Unmarshal(w.Body.Bytes(), &fai); err != nil {
		t.Fatal(err)
	}
	if len(fai.Features) != 2 || fai.Trials != 80 {
		t.Fatalf("unexpected VirtualFAIReport: %+v", fai)
	}

	// POST /twin/gauntlet
	w = doJSON(t, h, http.MethodPost, "/twin/gauntlet", map[string]any{
		"program":         sampleProg,
		"material":        "aluminum_6061",
		"resolution_mm":   1.5,
		"restart_samples": 2,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /twin/gauntlet: %d %s", w.Code, w.Body.String())
	}
	var sc workspace.PreFlightSurvivalScorecard
	if err := json.Unmarshal(w.Body.Bytes(), &sc); err != nil {
		t.Fatal(err)
	}
	if sc.TotalScenarios != 7 || sc.Verdict == "" {
		t.Fatalf("unexpected gauntlet scorecard: %+v", sc)
	}

	// POST /twin/pareto-optimize
	w = doJSON(t, h, http.MethodPost, "/twin/pareto-optimize", map[string]any{
		"program":       sampleProg,
		"material":      "aluminum_6061",
		"resolution_mm": 1.5,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /twin/pareto-optimize: %d %s", w.Code, w.Body.String())
	}
	var pareto workspace.ParetoOptimizationReport
	if err := json.Unmarshal(w.Body.Bytes(), &pareto); err != nil {
		t.Fatal(err)
	}
	if len(pareto.Candidates) < 4 || pareto.RecommendedID == "" {
		t.Fatalf("unexpected pareto report: %+v", pareto)
	}

	// GET /twin/shadow
	w = doJSON(t, h, http.MethodGet, "/twin/shadow", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /twin/shadow: %d %s", w.Code, w.Body.String())
	}
	var shadow workspace.ShadowStatus
	if err := json.Unmarshal(w.Body.Bytes(), &shadow); err != nil {
		t.Fatal(err)
	}
	if shadow.Status != "idle" {
		t.Fatalf("GET /twin/shadow status = %q, want idle", shadow.Status)
	}
}

func TestSpindleFilteredAudioAndVideoEndpoints(t *testing.T) {
	tmp := t.TempDir()
	mediaDir := filepath.Join(tmp, "media")
	c, err := carvera.Open(context.Background(), carvera.Config{
		Database:       filepath.Join(tmp, "state.db"),
		MediaDirectory: mediaDir,
		PollInterval:   time.Hour,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	jobID := "spindle-http-job"
	c.BeginFlightRecording(jobID, "filter_demo.nc")
	t0 := time.Now().UTC().Add(-5 * time.Second)
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0, State: "Run", SpindleRPM: 0, FeedMMMin: 0})
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(500 * time.Millisecond), State: "Run", SpindleRPM: 0, FeedMMMin: 0})
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(700 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 400})
	if _, err := c.FinishFlightRecording(jobID); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}

	jobDir := filepath.Join(mediaDir, jobID)
	if err := os.MkdirAll(jobDir, 0700); err != nil {
		t.Fatal(err)
	}
	wavPath := filepath.Join(jobDir, "audio.wav")
	if err := os.WriteFile(wavPath, buildAPITestWAV(16000, 1.5), 0600); err != nil {
		t.Fatal(err)
	}
	// Create a stub video.mp4 (not a valid MP4 container so ffmpeg remux gracefully falls back to raw-fallback).
	stubMP4 := []byte("stub-mp4-bytes-for-fallback-test")
	if err := os.WriteFile(filepath.Join(jobDir, "video.mp4"), stubMP4, 0600); err != nil {
		t.Fatal(err)
	}

	h := (Server{Machine: c}).Handler()

	// 1. GET /telemetry/recordings/{id}/audio?filter=spindle
	req := httptest.NewRequest(http.MethodGet, "/telemetry/recordings/"+jobID+"/audio?filter=spindle", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET filtered audio: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-CNCdeck-Audio-Filter") != "spindle" {
		t.Fatalf("X-CNCdeck-Audio-Filter = %q, want spindle", rec.Header().Get("X-CNCdeck-Audio-Filter"))
	}
	nrStr := rec.Header().Get("X-CNCdeck-Noise-Reduction-DB")
	nrVal, parseErr := strconv.ParseFloat(nrStr, 64)
	if parseErr != nil || nrVal <= 0 {
		t.Fatalf("X-CNCdeck-Noise-Reduction-DB = %q (err=%v), want positive dB", nrStr, parseErr)
	}
	if rec.Header().Get("X-CNCdeck-Filter-Method") == "" {
		t.Fatal("expected non-empty X-CNCdeck-Filter-Method header")
	}
	body := rec.Body.Bytes()
	if len(body) < 44 || string(body[:4]) != "RIFF" || string(body[8:12]) != "WAVE" {
		t.Fatalf("filtered audio is not a valid WAV (len=%d)", len(body))
	}

	// 2. Range seeking (206 Partial Content) + ?download=1 header check.
	rangeReq := httptest.NewRequest(http.MethodGet, "/telemetry/recordings/"+jobID+"/audio?filter=spindle&download=1", nil)
	rangeReq.Header.Set("Range", "bytes=0-63")
	rangeRec := httptest.NewRecorder()
	h.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range GET filtered audio: got %d, want 206", rangeRec.Code)
	}
	if len(rangeRec.Body.Bytes()) != 64 {
		t.Fatalf("Range GET body len = %d, want 64", len(rangeRec.Body.Bytes()))
	}
	if !strings.Contains(rangeRec.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("Content-Disposition = %q, want attachment", rangeRec.Header().Get("Content-Disposition"))
	}

	// 3. Video ?filter=spindle graceful fallback when video cannot be remuxed.
	vidReq := httptest.NewRequest(http.MethodGet, "/telemetry/recordings/"+jobID+"/video?filter=spindle", nil)
	vidRec := httptest.NewRecorder()
	h.ServeHTTP(vidRec, vidReq)
	if vidRec.Code != http.StatusOK {
		t.Fatalf("GET filtered video fallback: %d %s", vidRec.Code, vidRec.Body.String())
	}
	if vidRec.Header().Get("X-CNCdeck-Audio-Filter") != "raw-fallback" {
		t.Fatalf("X-CNCdeck-Audio-Filter = %q, want raw-fallback", vidRec.Header().Get("X-CNCdeck-Audio-Filter"))
	}
	if !bytes.Equal(vidRec.Body.Bytes(), stubMP4) {
		t.Fatalf("expected raw video bytes on fallback")
	}
}
