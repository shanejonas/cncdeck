package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/workspace"
)

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }

func TestVacuumCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	now := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)

	var lastMethod, lastPath, lastKey string
	var lastBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.RequestURI()
		lastKey = r.Header.Get("Idempotency-Key")
		var raw json.RawMessage
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&raw)
		}
		lastBody = raw

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/vacuum":
			_ = json.NewEncoder(w).Encode(carvera.VacuumStatus{
				EXTOn:           boolPtr(true),
				FirmwareAutoEXT: boolPtr(false),
				FirmwareEXTPin:  "2.5",
				Policy:          carvera.VacuumPolicy{AutoEXT: true, CooldownSeconds: 15, PauseDuringToolChange: true, PowerPercent: 100},
				CooldownActive:  false,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/vacuum/ext":
			var req struct {
				Enabled bool `json:"enabled"`
			}
			_ = json.Unmarshal(lastBody, &req)
			_ = json.NewEncoder(w).Encode(carvera.VacuumStatus{
				EXTOn:  boolPtr(req.Enabled),
				Policy: carvera.DefaultVacuumPolicy(),
			})
		case r.Method == http.MethodPut && r.URL.Path == "/vacuum/policy":
			var p carvera.VacuumPolicy
			_ = json.Unmarshal(lastBody, &p)
			p.UpdatedAt = now
			_ = json.NewEncoder(w).Encode(p)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// status (human)
	out, _, err := runCLI(t, false, "vacuum", "status", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if lastMethod != http.MethodGet || lastPath != "/vacuum" {
		t.Fatalf("unexpected request: %s %s", lastMethod, lastPath)
	}
	if !strings.Contains(out, "Vacuum / EXT output") || !strings.Contains(out, "2.5") || !strings.Contains(out, "15") {
		t.Fatalf("unexpected vacuum status output: %s", out)
	}

	// on (--json + --key)
	out, _, err = runCLI(t, true, "vacuum", "on", "--url", srv.URL, "--key", "vac-on-1")
	if err != nil {
		t.Fatal(err)
	}
	if lastMethod != http.MethodPost || lastPath != "/vacuum/ext" || lastKey != "vac-on-1" {
		t.Fatalf("unexpected vacuum on request: %s %s key=%q", lastMethod, lastPath, lastKey)
	}
	var extReq map[string]bool
	if err := json.Unmarshal(lastBody, &extReq); err != nil || !extReq["enabled"] {
		t.Fatalf("unexpected vacuum on payload: %s", string(lastBody))
	}
	var statusResp carvera.VacuumStatus
	if err := json.Unmarshal([]byte(out), &statusResp); err != nil || statusResp.EXTOn == nil || !*statusResp.EXTOn {
		t.Fatalf("unexpected vacuum on response: %s", out)
	}

	// off (human)
	out, _, err = runCLI(t, false, "vacuum", "off", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(lastBody, &extReq); err != nil || extReq["enabled"] {
		t.Fatalf("unexpected vacuum off payload: %s", string(lastBody))
	}
	if !strings.Contains(out, "EXT on") || !strings.Contains(out, "no") {
		t.Fatalf("unexpected vacuum off output: %s", out)
	}

	// policy
	out, _, err = runCLI(t, false, "vacuum", "policy",
		"--url", srv.URL,
		"--auto-ext=true",
		"--cooldown", "25",
		"--pause-on-tool-change=false",
	)
	if err != nil {
		t.Fatal(err)
	}
	if lastMethod != http.MethodPut || lastPath != "/vacuum/policy" {
		t.Fatalf("unexpected vacuum policy request: %s %s", lastMethod, lastPath)
	}
	var sentPolicy carvera.VacuumPolicy
	if err := json.Unmarshal(lastBody, &sentPolicy); err != nil {
		t.Fatal(err)
	}
	if !sentPolicy.AutoEXT || sentPolicy.CooldownSeconds != 25 || sentPolicy.PauseDuringToolChange || sentPolicy.PowerPercent != 100 {
		t.Fatalf("unexpected sent policy: %+v", sentPolicy)
	}
	if !strings.Contains(out, "Vacuum policy") || !strings.Contains(out, "25") {
		t.Fatalf("unexpected vacuum policy output: %s", out)
	}

	// Validation & help
	if _, _, err := runCLI(t, false, "vacuum", "policy", "--url", srv.URL); err == nil {
		t.Fatal("expected error when vacuum policy has no flags")
	}
	if _, _, err := runCLI(t, false, "vacuum", "bogus", "--url", srv.URL); err == nil {
		t.Fatal("expected error for unknown vacuum subcommand")
	}
	if out, _, err := runCLI(t, false, "vacuum", "--help"); err != nil || !strings.Contains(out, "policy") {
		t.Fatalf("unexpected vacuum help: err=%v out=%s", err, out)
	}
}

func TestTelemetryCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	now := time.Date(2026, 12, 8, 4, 15, 0, 0, time.UTC)

	var lastMethod, lastPath string
	var lastBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.RequestURI()
		var raw json.RawMessage
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&raw)
		}
		lastBody = raw

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/telemetry":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"watchdog": carvera.DefaultWatchdogPolicy(),
				"samples": []carvera.TelemetrySample{
					{
						At:           now,
						State:        "Run",
						SpindleRPM:   11800,
						TargetRPM:    12000,
						FeedMMMin:    600,
						SpindleTempC: floatPtr(42.5),
						ProgressPct:  35.5,
						ActiveTool:   3,
					},
				},
				"alerts": []carvera.WatchdogAlert{
					{
						ID:          "al-1",
						At:          now,
						Code:        "rpm_droop",
						Severity:    "warning",
						Message:     "spindle RPM dropped 28%",
						ActionTaken: "alert",
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/telemetry/watchdog":
			var p carvera.WatchdogPolicy
			_ = json.Unmarshal(lastBody, &p)
			p.UpdatedAt = now
			_ = json.NewEncoder(w).Encode(p)
		case r.Method == http.MethodGet && r.URL.Path == "/telemetry/recordings":
			_ = json.NewEncoder(w).Encode([]carvera.FlightRecording{
				{
					JobID:       "job-10",
					JobName:     "bracket.nc",
					StartedAt:   now,
					EndedAt:     now.Add(2 * time.Minute),
					SampleCount: 240,
					PeakRPM:     14000,
					PeakTempC:   48.0,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/telemetry/recordings/job-10":
			_ = json.NewEncoder(w).Encode(carvera.FlightRecording{
				JobID:           "job-10",
				JobName:         "bracket.nc",
				StartedAt:       now,
				EndedAt:         now.Add(2 * time.Minute),
				SampleCount:     240,
				PeakRPM:         14000,
				MinRPMUnderLoad: 13200,
				PeakTempC:       48.0,
				Alerts: []carvera.WatchdogAlert{
					{ID: "al-2", At: now, Code: "spindle_overtemp", Severity: "critical", ActionTaken: "hold", Message: "temp 68C"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// recent with --limit
	out, _, err := runCLI(t, false, "telemetry", "recent", "--limit", "50", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if lastMethod != http.MethodGet || lastPath != "/telemetry?limit=50" {
		t.Fatalf("unexpected telemetry recent request: %s %s", lastMethod, lastPath)
	}
	if !strings.Contains(out, "Telemetry") || !strings.Contains(out, "11800") || !strings.Contains(out, "rpm_droop") {
		t.Fatalf("unexpected telemetry recent output: %s", out)
	}

	// recent without --limit
	if _, _, err := runCLI(t, true, "telemetry", "recent", "--url", srv.URL); err != nil {
		t.Fatal(err)
	}
	if lastPath != "/telemetry" {
		t.Fatalf("expected /telemetry without query, got %s", lastPath)
	}

	// watchdog
	out, _, err = runCLI(t, false, "telemetry", "watchdog",
		"--url", srv.URL,
		"--enabled=true",
		"--droop", "30",
		"--max-temp", "70",
		"--action", "feed_drop_50",
	)
	if err != nil {
		t.Fatal(err)
	}
	if lastMethod != http.MethodPut || lastPath != "/telemetry/watchdog" {
		t.Fatalf("unexpected watchdog request: %s %s", lastMethod, lastPath)
	}
	var wp carvera.WatchdogPolicy
	if err := json.Unmarshal(lastBody, &wp); err != nil {
		t.Fatal(err)
	}
	if !wp.Enabled || wp.RPMDroopPercent != 30 || wp.MaxSpindleTempC != 70 || wp.Action != "feed_drop_50" {
		t.Fatalf("unexpected watchdog payload: %+v", wp)
	}
	if !strings.Contains(out, "Telemetry watchdog policy") || !strings.Contains(out, "feed_drop_50") {
		t.Fatalf("unexpected watchdog output: %s", out)
	}

	// recordings list
	out, _, err = runCLI(t, false, "telemetry", "recordings", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if lastPath != "/telemetry/recordings" || !strings.Contains(out, "job-10") || !strings.Contains(out, "bracket.nc") {
		t.Fatalf("unexpected recordings output: path=%s out=%s", lastPath, out)
	}

	// recording detail
	out, _, err = runCLI(t, false, "telemetry", "recording", "job-10", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if lastPath != "/telemetry/recordings/job-10" || !strings.Contains(out, "Flight recording · job-10") || !strings.Contains(out, "spindle_overtemp") {
		t.Fatalf("unexpected recording detail output: path=%s out=%s", lastPath, out)
	}

	// Validation & help
	if _, _, err := runCLI(t, false, "telemetry", "recent", "--limit", "0", "--url", srv.URL); err == nil {
		t.Fatal("expected error for --limit 0")
	}
	if _, _, err := runCLI(t, false, "telemetry", "watchdog", "--url", srv.URL); err == nil {
		t.Fatal("expected error for watchdog with no flags")
	}
	if _, _, err := runCLI(t, false, "telemetry", "watchdog", "--action", "explode", "--url", srv.URL); err == nil {
		t.Fatal("expected error for invalid --action")
	}
	if _, _, err := runCLI(t, false, "telemetry", "recording", "--url", srv.URL); err == nil {
		t.Fatal("expected error when JOB_ID is missing")
	}
	if out, _, err := runCLI(t, false, "telemetry", "--help"); err != nil || !strings.Contains(out, "watchdog") {
		t.Fatalf("unexpected telemetry help: err=%v out=%s", err, out)
	}
}

func TestSimulateCutCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	tmp := t.TempDir()
	ncFile := filepath.Join(tmp, "part.nc")
	if err := os.WriteFile(ncFile, []byte("G21\nG90\nG0 Z5\nG1 Z-1 F100\nG1 X20 F400\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var gotReq simulateCutRequest
	var gotPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode simulate-cut body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(workspace.CutSimResult{
			SHA256:           "abc123",
			Material:         gotReq.Material,
			ResolutionMM:     gotReq.ResolutionMM,
			InitialVolumeMM3: 10000,
			RemovedVolumeMM3: 1250,
			RemovedPercent:   12.5,
			PeakMRRMM3PerSec: 18.4,
			PeakDepthMM:      1.0,
			PeakChipLoadMM:   0.025,
			EstimatedSeconds: 42.0,
			Grid:             workspace.DexelGrid{NX: 100, NY: 80},
			Warnings: []workspace.PhysicsWarning{
				{Line: 4, Code: "high_mrr", Severity: "warning", Message: "MRR exceeded preset limit"},
			},
			CADDiff: &workspace.CADDiffResult{
				ToleranceMM:        gotReq.ToleranceMM,
				EvaluatedCells:     8000,
				InToleranceCells:   7920,
				InTolerancePercent: 99.0,
				GougeCells:         5,
				MaxGougeMM:         0.08,
				UncutCells:         75,
				MaxUncutMM:         0.20,
			},
		})
	}))
	defer srv.Close()

	out, _, err := runCLI(t, false, "simulate-cut", ncFile,
		"--url", srv.URL,
		"--material", "delrin",
		"--resolution", "0.25",
		"--target-model", "cad-42",
		"--tolerance", "0.03",
		"--snapshots", "5",
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/workspace/simulate-cut" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotReq.Material != "delrin" || gotReq.ResolutionMM != 0.25 || !gotReq.UseToolLibrary || gotReq.TargetModelID != "cad-42" || gotReq.ToleranceMM != 0.03 || gotReq.MaxSnapshots != 5 || !strings.Contains(gotReq.Program, "G1 X20 F400") {
		t.Fatalf("unexpected simulate-cut payload: %+v", gotReq)
	}
	if !strings.Contains(out, "Cut simulation · delrin") || !strings.Contains(out, "CAD comparison") || !strings.Contains(out, "high_mrr") {
		t.Fatalf("unexpected simulate-cut human output: %s", out)
	}

	// --json mode
	out, _, err = runCLI(t, true, "simulate-cut", ncFile, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var parsed workspace.CutSimResult
	if err := json.Unmarshal([]byte(out), &parsed); err != nil || parsed.SHA256 != "abc123" {
		t.Fatalf("unexpected JSON output: err=%v out=%s", err, out)
	}

	// Missing arg & --help
	if _, _, err := runCLI(t, false, "simulate-cut", "--url", srv.URL); err == nil {
		t.Fatal("expected error when FILE.nc is missing")
	}
	if _, errOut, err := runCLI(t, false, "simulate-cut", "--help"); err != nil || !strings.Contains(errOut, "simulate-cut") {
		t.Fatalf("unexpected simulate-cut help: err=%v stderr=%s", err, errOut)
	}
}

func TestMetrologyCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	tmp := t.TempDir()
	now := time.Date(2026, 12, 8, 4, 30, 0, 0, time.UTC)

	calFile := filepath.Join(tmp, "cal.json")
	if err := os.WriteFile(calFile, []byte(`{"reference_kind":"ring","known_x_mm":25.0,"known_y_mm":25.0}`), 0600); err != nil {
		t.Fatal(err)
	}
	angleFile := filepath.Join(tmp, "angle.json")
	if err := os.WriteFile(angleFile, []byte(`{"wcs":"G54","edge":"front_y","span_mm":40.0,"apply_rotation":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	faiFile := filepath.Join(tmp, "fai.json")
	if err := os.WriteFile(faiFile, []byte(`{"name":"Bracket FAI","part_number":"BRK-1","features":[{"id":"f1","name":"Main Bore","kind":"bore_diameter","nominal_mm":10.0,"tolerance_plus_mm":0.05,"tolerance_minus_mm":0.05,"probe_spec":{"routine":"bore_center","expected_diameter_mm":10.0}}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	smFile := filepath.Join(tmp, "surface.json")
	if err := os.WriteFile(smFile, []byte(`{"wcs":"G54","origin_x_mm":0,"origin_y_mm":0,"width_x_mm":50,"height_y_mm":40,"nx":3,"ny":3}`), 0600); err != nil {
		t.Fatal(err)
	}
	progFile := filepath.Join(tmp, "engrave.nc")
	if err := os.WriteFile(progFile, []byte("G21\nG90\nG1 X10 Y10 Z-0.1 F200\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var calls []string
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		lastBody = nil
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/metrology/probe-calibration":
			_ = json.NewEncoder(w).Encode(carvera.ProbeCalibration{
				CalibratedBallDiameterMM: 1.985,
				EffectiveBallXMM:         1.984,
				EffectiveBallYMM:         1.986,
				XRunoutOffsetMM:          0.008,
				YRunoutOffsetMM:          0.007,
				MeasuredSpanXMM:          23.016,
				MeasuredSpanYMM:          23.014,
				ReferenceKind:            "ring",
				CalibratedAt:             now,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/metrology/probe-calibration/run":
			_ = json.NewEncoder(w).Encode(carvera.ProbeCalibration{
				CalibratedBallDiameterMM: 1.990,
				ReferenceKind:            "ring",
				CalibratedAt:             now,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/metrology/stock-angle":
			_ = json.NewEncoder(w).Encode(carvera.StockAngleResult{
				WCS:          "G54",
				Edge:         "front_y",
				Point1:       [3]float64{-100, -50, -20},
				Point2:       [3]float64{-60, -49.5, -20},
				AngleDegrees: 0.716,
				Applied:      false,
				MeasuredAt:   now,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/metrology/fai":
			_ = json.NewEncoder(w).Encode([]carvera.FAIReport{
				{ID: "fai-1", Name: "Bracket FAI", PartNumber: "BRK-1", Passed: true, PassCount: 1, FailCount: 0, CompletedAt: now},
			})
		case (r.Method == http.MethodGet && r.URL.Path == "/metrology/fai/fai-1") ||
			(r.Method == http.MethodPost && r.URL.Path == "/metrology/fai/run"):
			_ = json.NewEncoder(w).Encode(carvera.FAIReport{
				ID:          "fai-1",
				Name:        "Bracket FAI",
				PartNumber:  "BRK-1",
				Passed:      true,
				PassCount:   1,
				FailCount:   0,
				CompletedAt: now,
				Features: []carvera.FAIFeatureResult{
					{ID: "f1", Name: "Main Bore", Kind: "bore_diameter", NominalMM: 10.0, MeasuredMM: 10.01, DeviationMM: 0.01, Pass: true},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/metrology/surface-maps":
			_ = json.NewEncoder(w).Encode([]gcode.SurfaceGrid{
				{ID: "map-1", WCS: "G54", WidthX: 50, HeightY: 40, NX: 3, NY: 3, MinZ: -0.05, MaxZ: 0.04, RangeZ: 0.09, CreatedAt: now},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/metrology/surface-maps/map-1":
			_ = json.NewEncoder(w).Encode(gcode.SurfaceGrid{
				ID: "map-1", WCS: "G54", OriginX: 0, OriginY: 0, WidthX: 50, HeightY: 40, NX: 3, NY: 3,
				ReferenceZ: 0, MinZ: -0.05, MaxZ: 0.04, RangeZ: 0.09, CreatedAt: now,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/metrology/surface-maps/review":
			_ = json.NewEncoder(w).Encode(carvera.SurfaceMapReview{
				ID:                   "rev-99",
				Expires:              now.Add(2 * time.Minute),
				Spec:                 carvera.SurfaceMapSpec{WCS: "G54", NX: 3, NY: 3},
				ActiveTool:           999990,
				TLO:                  -18.5,
				TotalPoints:          9,
				EstimatedDurationSec: 45,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/metrology/surface-maps/run":
			gridBytes, _ := json.Marshal(gcode.SurfaceGrid{ID: "map-2", WCS: "G54", NX: 3, NY: 3, MinZ: -0.02, MaxZ: 0.03, RangeZ: 0.05})
			_ = json.NewEncoder(w).Encode(carvera.Record{
				ID:     "rec-sm-2",
				Kind:   "surface-map",
				State:  "completed",
				Result: gridBytes,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/metrology/surface-maps/map-1/warp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"program": "G21\nG90\nG1 X5 Y5 Z-0.11 F200\nG1 X10 Y10 Z-0.12 F200\n",
				"report": gcode.WarpReport{
					OriginalLines:   3,
					OutputLines:     4,
					SubdividedMoves: 1,
					WarpedPoints:    2,
					MinOffsetMM:     -0.02,
					MaxOffsetMM:     -0.01,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// calibration
	out, _, err := runCLI(t, false, "metrology", "calibration", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "Probe calibration") || !strings.Contains(out, "1.985") {
		t.Fatalf("metrology calibration failed: err=%v out=%s", err, out)
	}

	// calibrate --confirm
	out, _, err = runCLI(t, false, "metrology", "calibrate", calFile, "--confirm", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "1.99") {
		t.Fatalf("metrology calibrate failed: err=%v out=%s", err, out)
	}
	if lastBody["confirmed"] != true {
		t.Fatalf("expected confirmed=true in calibrate payload: %+v", lastBody)
	}

	// stock-angle --confirm
	out, _, err = runCLI(t, false, "metrology", "stock-angle", angleFile, "--confirm", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "Stock angle measurement") || !strings.Contains(out, "0.716") {
		t.Fatalf("metrology stock-angle failed: err=%v out=%s", err, out)
	}
	if lastBody["confirmed"] != true {
		t.Fatalf("expected confirmed=true in stock-angle payload: %+v", lastBody)
	}

	// fai list / show / run
	out, _, err = runCLI(t, false, "metrology", "fai", "list", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "fai-1") {
		t.Fatalf("fai list failed: err=%v out=%s", err, out)
	}
	out, _, err = runCLI(t, false, "metrology", "fai", "show", "fai-1", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "PASSED") || !strings.Contains(out, "Main Bore") {
		t.Fatalf("fai show failed: err=%v out=%s", err, out)
	}
	out, _, err = runCLI(t, false, "metrology", "fai", "run", faiFile, "--confirm", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "Bracket FAI") {
		t.Fatalf("fai run failed: err=%v out=%s", err, out)
	}
	if lastBody["confirmed"] != true || lastBody["plan"] == nil {
		t.Fatalf("unexpected fai run payload: %+v", lastBody)
	}

	// surface-map list / show / review / run / warp
	out, _, err = runCLI(t, false, "metrology", "surface-map", "list", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "map-1") {
		t.Fatalf("surface-map list failed: err=%v out=%s", err, out)
	}
	out, _, err = runCLI(t, false, "metrology", "surface-map", "show", "map-1", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "Surface map map-1") || !strings.Contains(out, "0.09") {
		t.Fatalf("surface-map show failed: err=%v out=%s", err, out)
	}
	out, _, err = runCLI(t, false, "metrology", "surface-map", "review", smFile, "--url", srv.URL)
	if err != nil || !strings.Contains(out, "rev-99") {
		t.Fatalf("surface-map review failed: err=%v out=%s", err, out)
	}
	out, _, err = runCLI(t, false, "metrology", "surface-map", "run", "rev-99", "--confirm", "--url", srv.URL)
	if err != nil || !strings.Contains(out, "rec-sm-2") || !strings.Contains(out, "map-2") {
		t.Fatalf("surface-map run failed: err=%v out=%s", err, out)
	}
	if lastBody["review_id"] != "rev-99" || lastBody["confirmed"] != true {
		t.Fatalf("unexpected surface-map run payload: %+v", lastBody)
	}

	warpedOut := filepath.Join(tmp, "warped.nc")
	out, _, err = runCLI(t, false, "metrology", "surface-map", "warp", "map-1", progFile, "--max-segment", "1.5", "--out", warpedOut, "--url", srv.URL)
	if err != nil || !strings.Contains(out, "Surface map G-code warp") || !strings.Contains(out, "Saved warped G-code to") {
		t.Fatalf("surface-map warp failed: err=%v out=%s", err, out)
	}
	if lastBody["max_segment_mm"] != 1.5 {
		t.Fatalf("unexpected warp payload: %+v", lastBody)
	}
	written, err := os.ReadFile(warpedOut)
	if err != nil || !strings.Contains(string(written), "Z-0.12") {
		t.Fatalf("unexpected warped output file: err=%v content=%q", err, string(written))
	}

	// --json with --out keeps stdout pure JSON
	warpedJSONOut := filepath.Join(tmp, "warped-json.nc")
	out, _, err = runCLI(t, true, "metrology", "surface-map", "warp", "map-1", progFile, "--out", warpedJSONOut, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var warpResp map[string]any
	if err := json.Unmarshal([]byte(out), &warpResp); err != nil || warpResp["program"] == nil {
		t.Fatalf("expected valid JSON stdout, got: %s", out)
	}

	// Help & error checks
	if out, _, err := runCLI(t, false, "metrology", "--help"); err != nil || !strings.Contains(out, "surface-map") {
		t.Fatalf("unexpected metrology help: err=%v out=%s", err, out)
	}
	if _, _, err := runCLI(t, false, "metrology", "unknown", "--url", srv.URL); err == nil {
		t.Fatal("expected error for unknown metrology subcommand")
	}
	if _, _, err := runCLI(t, false, "metrology", "fai", "unknown", "--url", srv.URL); err == nil {
		t.Fatal("expected error for unknown fai subcommand")
	}
	if _, _, err := runCLI(t, false, "metrology", "surface-map", "unknown", "--url", srv.URL); err == nil {
		t.Fatal("expected error for unknown surface-map subcommand")
	}
}

func TestRestartPlanCLI(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	tmp := t.TempDir()
	progFile := filepath.Join(tmp, "job.nc")
	if err := os.WriteFile(progFile, []byte("G21\nG90\nG54\nM3 S10000\nG1 X10 Y10 Z-1 F300\nG1 X20\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var lastPath string
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.RequestURI()
		lastBody = nil
		_ = json.NewDecoder(r.Body).Decode(&lastBody)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(gcode.RestartPlan{
			SourceSHA256:   "src-sha",
			TargetLine:     int(lastBody["target_line"].(float64)),
			TotalLines:     6,
			ClearanceZMM:   lastBody["clearance_z_mm"].(float64),
			SafePlungeFeed: lastBody["plunge_feed_mm_min"].(float64),
			Modal: gcode.ReconstructedModal{
				Units:            "G21",
				DistanceMode:     "G90",
				Plane:            "G17",
				CoordinateSystem: "G54",
				Motion:           "G1",
				Tool:             1,
				SpindleState:     "M3",
				SpindleRPM:       10000,
				FeedMMMin:        300,
				EXTOn:            true,
			},
			LeadInCommands: []string{"G21", "G90", "G54", "G0 Z10.000"},
			ResumeXYZ:      [3]float64{10, 10, -1},
			RemainingLines: 2,
			Program:        "G21\nG90\nG54\nG0 Z10.000\nG1 X20\n",
			ProgramSHA256:  "out-sha",
			Warnings:       []string{"confirm cutter is clear before resuming"},
		})
	}))
	defer srv.Close()

	// By --job ID with --out
	jobOut := filepath.Join(tmp, "restart-job.nc")
	out, _, err := runCLI(t, false, "restart-plan",
		"--url", srv.URL,
		"--line", "5",
		"--clearance-z", "12.5",
		"--plunge-feed", "90",
		"--job", "job-7",
		"--out", jobOut,
	)
	if err != nil {
		t.Fatal(err)
	}
	if lastPath != "/machining/jobs/job-7/restart-plan" {
		t.Fatalf("unexpected restart-plan job path: %s", lastPath)
	}
	if lastBody["target_line"] != float64(5) || lastBody["clearance_z_mm"] != 12.5 || lastBody["plunge_feed_mm_min"] != 90.0 {
		t.Fatalf("unexpected job restart payload: %+v", lastBody)
	}
	if !strings.Contains(out, "Restart plan · line 5 of 6") || !strings.Contains(out, "Saved restart G-code to") || !strings.Contains(out, "confirm cutter is clear") {
		t.Fatalf("unexpected restart-plan human output: %s", out)
	}
	written, err := os.ReadFile(jobOut)
	if err != nil || !strings.Contains(string(written), "G0 Z10.000") {
		t.Fatalf("unexpected restart output file: err=%v content=%q", err, string(written))
	}

	// By local FILE.nc with --json and --out
	fileOut := filepath.Join(tmp, "restart-file.nc")
	out, _, err = runCLI(t, true, "restart-plan",
		"--url", srv.URL,
		"--line", "6",
		"--out", fileOut,
		progFile,
	)
	if err != nil {
		t.Fatal(err)
	}
	if lastPath != "/machining/restart/plan" {
		t.Fatalf("unexpected restart-plan file path: %s", lastPath)
	}
	if lastBody["program"] == nil || !strings.Contains(lastBody["program"].(string), "M3 S10000") {
		t.Fatalf("expected program in file restart payload: %+v", lastBody)
	}
	var parsed gcode.RestartPlan
	if err := json.Unmarshal([]byte(out), &parsed); err != nil || parsed.TargetLine != 6 {
		t.Fatalf("unexpected JSON restart-plan output: err=%v out=%s", err, out)
	}

	// Validation errors & --help
	if _, _, err := runCLI(t, false, "restart-plan", "--job", "j1", "--url", srv.URL); err == nil {
		t.Fatal("expected error when --line is missing")
	}
	if _, _, err := runCLI(t, false, "restart-plan", "--line", "3", "--url", srv.URL); err == nil {
		t.Fatal("expected error when neither --job nor FILE.nc is provided")
	}
	if _, _, err := runCLI(t, false, "restart-plan", "--line", "3", "--job", "j1", progFile, "--url", srv.URL); err == nil {
		t.Fatal("expected error when both --job and FILE.nc are provided")
	}
	if _, _, err := runCLI(t, false, "restart-plan", "--line", "3", "--plunge-feed", "0", "--job", "j1", "--url", srv.URL); err == nil {
		t.Fatal("expected error when --plunge-feed <= 0")
	}
	if _, errOut, err := runCLI(t, false, "restart-plan", "--help"); err != nil || !strings.Contains(errOut, "restart-plan") {
		t.Fatalf("unexpected restart-plan help: err=%v stderr=%s", err, errOut)
	}
}

func TestPillarsTopLevelHelp(t *testing.T) {
	out, _, err := runCLI(t, false, "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"vacuum", "telemetry", "simulate-cut", "metrology", "restart-plan"} {
		if !strings.Contains(out, cmd) {
			t.Fatalf("top-level help missing %q:\n%s", cmd, out)
		}
	}
}
