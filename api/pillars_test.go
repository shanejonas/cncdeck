package api

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func testBoxMesh(name string, minX, minY, minZ, maxX, maxY, maxZ float64) workspace.Mesh {
	return workspace.Mesh{
		Name: name,
		Positions: []float64{
			minX, minY, minZ, // 0
			maxX, minY, minZ, // 1
			maxX, maxY, minZ, // 2
			minX, maxY, minZ, // 3
			minX, minY, maxZ, // 4
			maxX, minY, maxZ, // 5
			maxX, maxY, maxZ, // 6
			minX, maxY, maxZ, // 7
		},
		Indices: []uint32{
			// top
			4, 5, 6, 4, 6, 7,
			// bottom
			0, 2, 1, 0, 3, 2,
			// front
			0, 1, 5, 0, 5, 4,
			// back
			3, 7, 6, 3, 6, 2,
			// left
			0, 4, 7, 0, 7, 3,
			// right
			1, 2, 6, 1, 6, 5,
		},
	}
}

func importTestModelMesh(t *testing.T, c *carvera.Controller, name string, mesh workspace.Mesh) string {
	t.Helper()
	stl := "solid " + name + "\n" +
		"facet normal 0 0 1\n" +
		"  outer loop\n" +
		"    vertex 0 0 0\n" +
		"    vertex 1 0 0\n" +
		"    vertex 0 1 0\n" +
		"  endloop\n" +
		"endfacet\n" +
		"endsolid " + name + "\n"
	cache := c.WorkspaceModels()
	model, err := cache.Import(name+".stl", []byte(stl), "", "")
	if err != nil {
		t.Fatalf("Import test model: %v", err)
	}
	_, err = cache.SaveMesh(model.ID, workspace.MeshData{
		Units:     "mm",
		Converter: "test",
		Meshes:    []workspace.Mesh{mesh},
	})
	if err != nil {
		t.Fatalf("SaveMesh test model: %v", err)
	}
	return model.ID
}

func waitRecordCompleted(t *testing.T, c *carvera.Controller, id string) carvera.Record {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := c.Record(id)
		if err == nil && rec.State == "completed" {
			return rec
		}
		time.Sleep(15 * time.Millisecond)
	}
	rec, _ := c.Record(id)
	t.Fatalf("record %s did not complete (state=%q err=%q)", id, rec.State, rec.Error)
	return rec
}

func TestPillarsVacuumAndTelemetryEndpoints(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// GET /vacuum
	w := doJSON(t, h, http.MethodGet, "/vacuum", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /vacuum: %d %s", w.Code, w.Body.String())
	}
	var vacStatus carvera.VacuumStatus
	if err := json.Unmarshal(w.Body.Bytes(), &vacStatus); err != nil {
		t.Fatal(err)
	}
	if vacStatus.EXTOn == nil || *vacStatus.EXTOn {
		t.Fatalf("expected initial EXTOn=false, got %+v", vacStatus)
	}

	// PUT /vacuum/policy
	w = doJSON(t, h, http.MethodPut, "/vacuum/policy", carvera.VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       15,
		PauseDuringToolChange: false,
		PowerPercent:          100,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /vacuum/policy: %d %s", w.Code, w.Body.String())
	}
	var vacPol carvera.VacuumPolicy
	_ = json.Unmarshal(w.Body.Bytes(), &vacPol)
	if !vacPol.AutoEXT || vacPol.CooldownSeconds != 15 {
		t.Fatalf("unexpected vacuum policy: %+v", vacPol)
	}

	// Invalid vacuum policy fails with 400.
	w = doJSON(t, h, http.MethodPut, "/vacuum/policy", map[string]any{"cooldown_seconds": 999})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid cooldown, got %d", w.Code)
	}

	// POST /vacuum/ext missing enabled -> 400.
	w = doJSON(t, h, http.MethodPost, "/vacuum/ext", map[string]any{})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when enabled omitted, got %d", w.Code)
	}

	// POST /vacuum/ext on then off.
	w = doJSON(t, h, http.MethodPost, "/vacuum/ext", map[string]any{"enabled": true})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /vacuum/ext true: %d %s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &vacStatus)
	if vacStatus.EXTOn == nil || !*vacStatus.EXTOn {
		t.Fatalf("expected EXTOn=true after toggle, got %+v", vacStatus)
	}

	w = doJSON(t, h, http.MethodPost, "/vacuum/ext", map[string]any{"enabled": false})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /vacuum/ext false: %d %s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &vacStatus)
	if vacStatus.EXTOn == nil || *vacStatus.EXTOn {
		t.Fatalf("expected EXTOn=false after toggle off, got %+v", vacStatus)
	}

	// PUT /telemetry/watchdog
	w = doJSON(t, h, http.MethodPut, "/telemetry/watchdog", carvera.WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    20,
		MinTargetRPM:       3000,
		ConsecutiveSamples: 2,
		MaxSpindleTempC:    60,
		Action:             "alert",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /telemetry/watchdog: %d %s", w.Code, w.Body.String())
	}

	// Record telemetry samples & a flight recording with a triggered alert.
	c.BeginFlightRecording("job-flight-1", "test-part.nc")
	for i := 0; i < 4; i++ {
		temp := 45.0 + float64(i)
		c.RecordTelemetrySample(carvera.TelemetrySample{
			At:           time.Now().UTC().Add(time.Duration(i) * time.Second),
			State:        "Run",
			TargetRPM:    10000,
			SpindleRPM:   6000, // 40% droop -> triggers alert after 2 consecutive samples
			SpindleTempC: &temp,
		})
	}
	if _, err := c.FinishFlightRecording("job-flight-1"); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}

	// GET /telemetry?limit=2
	w = doJSON(t, h, http.MethodGet, "/telemetry?limit=2", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /telemetry?limit=2: %d %s", w.Code, w.Body.String())
	}
	var telResp struct {
		Samples  []carvera.TelemetrySample `json:"samples"`
		Alerts   []carvera.WatchdogAlert   `json:"alerts"`
		Watchdog carvera.WatchdogPolicy    `json:"watchdog"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &telResp); err != nil {
		t.Fatal(err)
	}
	if len(telResp.Samples) != 2 {
		t.Fatalf("expected 2 samples with limit=2, got %d", len(telResp.Samples))
	}
	if len(telResp.Alerts) < 1 || telResp.Alerts[0].Code != "rpm_droop" {
		t.Fatalf("expected rpm_droop alert, got %+v", telResp.Alerts)
	}
	if telResp.Watchdog.RPMDroopPercent != 20 {
		t.Fatalf("expected watchdog droop=20, got %+v", telResp.Watchdog)
	}

	// Invalid limit returns 400.
	w = doJSON(t, h, http.MethodGet, "/telemetry?limit=0", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for limit=0, got %d", w.Code)
	}

	// GET /telemetry/recordings returns lightweight summaries without sample arrays,
	// while GET /telemetry/recordings/{jobId} returns the full recording with samples.
	w = doJSON(t, h, http.MethodGet, "/telemetry/recordings", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /telemetry/recordings: %d %s", w.Code, w.Body.String())
	}
	var recs []carvera.FlightRecording
	_ = json.Unmarshal(w.Body.Bytes(), &recs)
	if len(recs) != 1 || recs[0].JobID != "job-flight-1" || recs[0].SampleCount != 4 || len(recs[0].Samples) != 0 || len(recs[0].AcousticSamples) != 0 {
		t.Fatalf("unexpected recordings summary list: %+v", recs)
	}

	w = doJSON(t, h, http.MethodGet, "/telemetry/recordings/job-flight-1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /telemetry/recordings/job-flight-1: %d %s", w.Code, w.Body.String())
	}
	var rec carvera.FlightRecording
	_ = json.Unmarshal(w.Body.Bytes(), &rec)
	if rec.JobID != "job-flight-1" || rec.SampleCount != 4 || len(rec.Samples) != 4 || len(rec.Alerts) < 1 {
		t.Fatalf("unexpected flight recording: %+v", rec)
	}

	w = doJSON(t, h, http.MethodGet, "/telemetry/recordings/missing-job", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing recording, got %d %s", w.Code, w.Body.String())
	}
}

func TestPillarsSimulateCutAndCADDiff(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// Seed tool T1 in tool library (built-in probes 0 and 999990 are also present and must be skipped cleanly).
	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           1,
		Name:             "6mm 2F Endmill",
		Kind:             "endmill",
		DiameterMM:       6.0,
		FluteLengthMM:    18.0,
		StickoutMM:       25.0,
		Flutes:           2,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   30.0,
	}); err != nil {
		t.Fatal(err)
	}

	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}

	prog := strings.Join([]string{
		"G21 G90 G54",
		"T1 M6",
		"M3 S12000",
		"G0 Z10",
		"G0 X20 Y20",
		"G1 Z-1.0 F120",
		"G1 X60 Y20 F400",
		"G1 X60 Y40 F400",
		"G0 Z10",
		"M5",
	}, "\n") + "\n"

	// 1. Simulate using tool library + inline target_mesh.
	targetMesh := testBoxMesh("target-block", -60, -40, 0, 60, 40, 19.0)
	w := doJSON(t, h, http.MethodPost, "/workspace/simulate-cut", map[string]any{
		"program":       prog,
		"material":      "aluminum_6061",
		"resolution_mm": 1.0,
		"max_snapshots": 2,
		"target_mesh":   targetMesh,
		"target_pose":   setup.Stock.Pose,
		"tolerance_mm":  0.1,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /workspace/simulate-cut (inline mesh): %d %s", w.Code, w.Body.String())
	}
	var simRes workspace.CutSimResult
	if err := json.Unmarshal(w.Body.Bytes(), &simRes); err != nil {
		t.Fatal(err)
	}
	if simRes.RemovedVolumeMM3 <= 0 || len(simRes.Grid.Heights) == 0 {
		t.Fatalf("expected positive removed volume and non-empty grid, got %+v", simRes)
	}
	if len(simRes.Snapshots) == 0 {
		t.Fatalf("expected snapshots to be populated")
	}
	if simRes.CADDiff == nil || simRes.CADDiff.EvaluatedCells == 0 {
		t.Fatalf("expected CADDiff to be populated, got %+v", simRes.CADDiff)
	}

	// 2. Simulate using cached target_model_id.
	modelID := importTestModelMesh(t, c, "target-cad", targetMesh)
	w = doJSON(t, h, http.MethodPost, "/workspace/simulate-cut", map[string]any{
		"program":         prog,
		"material":        "delrin",
		"resolution_mm":   1.5,
		"target_model_id": modelID,
		"target_pose":     setup.Stock.Pose,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /workspace/simulate-cut (target_model_id): %d %s", w.Code, w.Body.String())
	}
	var simRes2 workspace.CutSimResult
	if err := json.Unmarshal(w.Body.Bytes(), &simRes2); err != nil {
		t.Fatal(err)
	}
	if simRes2.CADDiff == nil || simRes2.CADDiff.EvaluatedCells == 0 {
		t.Fatalf("expected CADDiff from target_model_id, got %+v", simRes2.CADDiff)
	}

	// 3. Invalid material returns 400.
	w = doJSON(t, h, http.MethodPost, "/workspace/simulate-cut", map[string]any{
		"program":  prog,
		"material": "unobtainium",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid material, got %d", w.Code)
	}
}

func TestPillarsMetrologyEndpoints(t *testing.T) {
	tool3D := 999990
	zero := 0.0
	start := [3]float64{-78.5, -58.5, -26.0}
	surfZ := -25.0

	// 1. Probe calibration & FAI against a simulated ring bore.
	c := openTestSimController(t, simulator.Faults{
		ToolNumber:  &tool3D,
		ToolOffset:  &zero,
		JawStart:    &start,
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 0.95, // effective ball diameter = 1.90 mm
			SurfaceZ:   &surfZ,
			Bore: &simulator.ProbeBore{
				Center: [2]float64{-80.0, -60.0},
				Radius: 10.0, // 20.0 mm bore
				TopZ:   -20.0,
			},
		},
	})
	h := (Server{Machine: c}).Handler()

	// GET /metrology/probe-calibration before calibrating -> 200 with {"calibrated": false}.
	w := doJSON(t, h, http.MethodGet, "/metrology/probe-calibration", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 before probe calibration, got %d %s", w.Code, w.Body.String())
	}
	var uncal map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &uncal); err != nil {
		t.Fatalf("unmarshal uncalibrated response: %v", err)
	}
	if calFlag, ok := uncal["calibrated"].(bool); !ok || calFlag {
		t.Fatalf("expected {\"calibrated\": false}, got %s", w.Body.String())
	}

	// Unconfirmed run -> 400.
	w = doJSON(t, h, http.MethodPost, "/metrology/probe-calibration/run", map[string]any{
		"spec": map[string]any{
			"reference_kind": "ring",
			"known_x_mm":     20.0,
			"known_y_mm":     20.0,
			"search_mm":      15.0,
		},
		"confirmed": false,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unconfirmed calibration, got %d", w.Code)
	}

	// Confirmed calibration run -> 200.
	w = doJSON(t, h, http.MethodPost, "/metrology/probe-calibration/run", map[string]any{
		"spec": map[string]any{
			"reference_kind":           "ring",
			"known_x_mm":               20.0,
			"known_y_mm":               20.0,
			"nominal_ball_diameter_mm": 2.0,
			"search_mm":                15.0,
			"clearance_mm":             5.0,
			"feed_mm_min":              30.0,
		},
		"confirmed": true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /metrology/probe-calibration/run: %d %s", w.Code, w.Body.String())
	}
	var cal carvera.ProbeCalibration
	_ = json.Unmarshal(w.Body.Bytes(), &cal)
	if math.Abs(cal.CalibratedBallDiameterMM-1.90) > 0.02 {
		t.Fatalf("unexpected calibrated ball diameter: %+v", cal)
	}

	// GET /metrology/probe-calibration now returns 200.
	w = doJSON(t, h, http.MethodGet, "/metrology/probe-calibration", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrology/probe-calibration: %d %s", w.Code, w.Body.String())
	}

	// POST /metrology/fai/run
	w = doJSON(t, h, http.MethodPost, "/metrology/fai/run", map[string]any{
		"plan": carvera.FAIPlan{
			Name:       "Bore FAI",
			PartNumber: "PART-01",
			Features: []carvera.FAIFeatureSpec{
				{
					ID:               "f1",
					Name:             "20mm Bore",
					Kind:             "bore_diameter",
					NominalMM:        20.0,
					TolerancePlusMM:  0.05,
					ToleranceMinusMM: 0.05,
					ProbeSpec: carvera.GeneralProbeSpec{
						SearchDistanceMM: 15.0,
						ClearanceMM:      5.0,
					},
				},
			},
		},
		"confirmed": true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /metrology/fai/run: %d %s", w.Code, w.Body.String())
	}
	var faiRep carvera.FAIReport
	_ = json.Unmarshal(w.Body.Bytes(), &faiRep)
	if !faiRep.Passed || faiRep.PassCount != 1 || faiRep.ID == "" {
		t.Fatalf("expected passing FAI report, got %+v", faiRep)
	}

	// GET /metrology/fai and GET /metrology/fai/{id}
	w = doJSON(t, h, http.MethodGet, "/metrology/fai", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrology/fai: %d %s", w.Code, w.Body.String())
	}
	var faiList []carvera.FAIReport
	_ = json.Unmarshal(w.Body.Bytes(), &faiList)
	if len(faiList) != 1 || faiList[0].ID != faiRep.ID {
		t.Fatalf("unexpected FAI list: %+v", faiList)
	}

	w = doJSON(t, h, http.MethodGet, "/metrology/fai/"+faiRep.ID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrology/fai/{id}: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h, http.MethodGet, "/metrology/fai/does-not-exist", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing FAI report, got %d", w.Code)
	}

	// 2. Stock angle probing + Surface map review, run, list, get, warp on a fresh simulator.
	boxStart := [3]float64{-110.0, -96.0, -34.0}
	c2 := openTestSimController(t, simulator.Faults{
		ToolNumber:  &tool3D,
		ToolOffset:  &zero,
		JawStart:    &boxStart,
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
			Box: &simulator.ProbeBox{
				Min: [2]float64{-115.0, -90.0},
				Max: [2]float64{-65.0, -60.0},
				Top: -30.0,
			},
		},
	})
	h2 := (Server{Machine: c2}).Handler()

	// GET /metrology/stock-angle before any measurement must return 200 with null (never 404).
	w = doJSON(t, h2, http.MethodGet, "/metrology/stock-angle", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrology/stock-angle before measurement: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if strings.TrimSpace(w.Body.String()) != "null" {
		t.Fatalf("GET /metrology/stock-angle before measurement: got %q, want null", strings.TrimSpace(w.Body.String()))
	}

	// POST /metrology/stock-angle
	w = doJSON(t, h2, http.MethodPost, "/metrology/stock-angle", map[string]any{
		"spec": carvera.StockAngleSpec{
			WCS:           "G54",
			Edge:          "front_y",
			SpanMM:        20.0,
			SearchMM:      12.0,
			FeedMMMin:     30.0,
			ApplyRotation: false,
		},
		"confirmed": true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /metrology/stock-angle: %d %s", w.Code, w.Body.String())
	}
	var angleRes carvera.StockAngleResult
	_ = json.Unmarshal(w.Body.Bytes(), &angleRes)
	if math.Abs(angleRes.AngleDegrees) > 0.05 || angleRes.RotationCommand == "" {
		t.Fatalf("unexpected stock angle result: %+v", angleRes)
	}

	// GET /metrology/stock-angle now returns 200 with the saved StockAngleResult.
	w = doJSON(t, h2, http.MethodGet, "/metrology/stock-angle", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrology/stock-angle after measurement: got %d (%s)", w.Code, w.Body.String())
	}
	var loadedAngle carvera.StockAngleResult
	if err := json.Unmarshal(w.Body.Bytes(), &loadedAngle); err != nil {
		t.Fatalf("decode GET /metrology/stock-angle: %v", err)
	}
	if loadedAngle.WCS != "G54" || loadedAngle.Edge != "front_y" || math.Abs(loadedAngle.AngleDegrees-angleRes.AngleDegrees) > 1e-6 {
		t.Fatalf("GET /metrology/stock-angle mismatch: got %+v, want %+v", loadedAngle, angleRes)
	}

	// Surface map review -> run -> list -> get -> warp.
	mapStart := [3]float64{-100.0, -80.0, -22.0}
	c3 := openTestSimController(t, simulator.Faults{
		ToolNumber:  &tool3D,
		ToolOffset:  &zero,
		JawStart:    &mapStart,
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			SurfaceZ: &surfZ,
		},
	})
	h3 := (Server{Machine: c3}).Handler()

	w = doJSON(t, h3, http.MethodPost, "/metrology/surface-maps/review", carvera.SurfaceMapSpec{
		WCS:            "G54",
		OriginX:        -100,
		OriginY:        -80,
		WidthX:         10,
		HeightY:        10,
		NX:             2,
		NY:             2,
		ClearanceZMM:   3.0,
		SearchDepthMM:  25.0,
		FeedMMMin:      60.0,
		ReferenceZMode: "zero",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /metrology/surface-maps/review: %d %s", w.Code, w.Body.String())
	}
	var smRev carvera.SurfaceMapReview
	_ = json.Unmarshal(w.Body.Bytes(), &smRev)
	if smRev.ID == "" || smRev.TotalPoints != 4 {
		t.Fatalf("unexpected surface map review: %+v", smRev)
	}

	w = doJSON(t, h3, http.MethodPost, "/metrology/surface-maps/run", map[string]any{
		"review_id": smRev.ID,
		"confirmed": true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /metrology/surface-maps/run: %d %s", w.Code, w.Body.String())
	}
	var smRec carvera.Record
	_ = json.Unmarshal(w.Body.Bytes(), &smRec)
	if smRec.State != "completed" || smRec.ID != smRev.ID {
		t.Fatalf("unexpected surface map run record: %+v", smRec)
	}

	w = doJSON(t, h3, http.MethodGet, "/metrology/surface-maps", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrology/surface-maps: %d %s", w.Code, w.Body.String())
	}
	var smList []gcode.SurfaceGrid
	_ = json.Unmarshal(w.Body.Bytes(), &smList)
	if len(smList) != 1 || smList[0].ID != smRev.ID {
		t.Fatalf("unexpected surface map list: %+v", smList)
	}

	w = doJSON(t, h3, http.MethodGet, "/metrology/surface-maps/"+smRev.ID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrology/surface-maps/{id}: %d %s", w.Code, w.Body.String())
	}
	w = doJSON(t, h3, http.MethodGet, "/metrology/surface-maps/missing-map", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing surface map, got %d", w.Code)
	}

	w = doJSON(t, h3, http.MethodPost, "/metrology/surface-maps/"+smRev.ID+"/warp", map[string]any{
		"program":        "G21 G90 G54\nG0 X-100 Y-80 Z5\nG1 Z-25.5 F100\nG1 X-90 Y-70 F300\n",
		"max_segment_mm": 2.0,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /metrology/surface-maps/{id}/warp: %d %s", w.Code, w.Body.String())
	}
	var warpResp struct {
		Program string           `json:"program"`
		Report  gcode.WarpReport `json:"report"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &warpResp); err != nil {
		t.Fatal(err)
	}
	if warpResp.Program == "" || warpResp.Report.WarpedPoints == 0 || warpResp.Report.SubdividedMoves == 0 {
		t.Fatalf("expected warped points and subdivided moves, got %+v", warpResp.Report)
	}

	// Apply Max Z from surface map to WCS Z=0 and verify idempotency on repeat call.
	w = doJSON(t, h3, http.MethodPost, "/metrology/surface-maps/"+smRev.ID+"/apply-max-z", map[string]any{"wcs": "G54"})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /metrology/surface-maps/{id}/apply-max-z: %d %s", w.Code, w.Body.String())
	}
	var apply1 carvera.SurfaceMapApplyZResult
	if err := json.Unmarshal(w.Body.Bytes(), &apply1); err != nil {
		t.Fatal(err)
	}
	if apply1.WCS != "G54" || apply1.MapID != smRev.ID {
		t.Fatalf("unexpected apply-max-z result: %+v", apply1)
	}
	w = doJSON(t, h3, http.MethodPost, "/metrology/surface-maps/"+smRev.ID+"/apply-max-z", map[string]any{"wcs": "G54"})
	if w.Code != http.StatusOK {
		t.Fatalf("second POST /metrology/surface-maps/{id}/apply-max-z: %d %s", w.Code, w.Body.String())
	}
	var apply2 carvera.SurfaceMapApplyZResult
	if err := json.Unmarshal(w.Body.Bytes(), &apply2); err != nil {
		t.Fatal(err)
	}
	if math.Abs(apply2.NewOriginZMM-apply1.NewOriginZMM) > 0.001 || math.Abs(apply2.DeltaZMM) > 0.001 {
		t.Fatalf("expected idempotent repeat apply-max-z, got first=%+v second=%+v", apply1, apply2)
	}
}

func TestPillarsWorkholdingPresetsAndMeshClearance(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	// GET /workspace/workholding/presets
	w := doJSON(t, h, http.MethodGet, "/workspace/workholding/presets", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /workspace/workholding/presets: %d %s", w.Code, w.Body.String())
	}
	var presets []workspace.FixturePreset
	_ = json.Unmarshal(w.Body.Bytes(), &presets)
	if len(presets) < 6 {
		t.Fatalf("expected at least 6 presets, got %d", len(presets))
	}

	// Save a fixture with a cached mesh positioned right at work origin + (20, 20, 0..10).
	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	clampMesh := testBoxMesh("clamp-mesh", -10, -10, 0, 10, 10, 15)
	modelID := importTestModelMesh(t, c, "toe-clamp", clampMesh)

	clampPos := setup.WorkOrigin.Apply(workspace.Vec3{20, 20, -5})
	setup.Fixtures = []workspace.FixtureItem{
		{
			ID:      "clamp-1",
			Name:    "Custom Toe Clamp",
			Kind:    "toe_clamp",
			Pose:    workspace.Pose{Position: clampPos},
			Size:    workspace.Vec3{20, 20, 15},
			ModelID: modelID,
		},
	}
	if _, err := c.SaveWorkspace(setup); err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}

	toolEnv := workspace.ToolEnvelope{
		Diameter:       6.0,
		Stickout:       20.0,
		HolderDiameter: 16.0,
		HolderLength:   30.0,
	}

	// Clear program well above the clamp (clamp top is at work Z=10).
	w = doJSON(t, h, http.MethodPost, "/workspace/workholding/mesh-clearance", map[string]any{
		"program": "G21 G90 G54\nG0 X0 Y0 Z25\nG1 X40 Y20 Z25 F300\n",
		"tool":    toolEnv,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /workspace/workholding/mesh-clearance (clear): %d %s", w.Code, w.Body.String())
	}
	var clearRep workspace.MeshClearanceReport
	_ = json.Unmarshal(w.Body.Bytes(), &clearRep)
	if !clearRep.Clear || clearRep.ObstacleCount != 1 || clearRep.TriangleCount == 0 {
		t.Fatalf("expected clear report with 1 mesh obstacle, got %+v", clearRep)
	}

	// Colliding program passes straight through clamp at work Z=2.
	w = doJSON(t, h, http.MethodPost, "/workspace/workholding/mesh-clearance", map[string]any{
		"program": "G21 G90 G54\nG0 X0 Y20 Z2\nG1 X40 Y20 Z2 F300\n",
		"tool":    toolEnv,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /workspace/workholding/mesh-clearance (collision): %d %s", w.Code, w.Body.String())
	}
	var hitRep workspace.MeshClearanceReport
	_ = json.Unmarshal(w.Body.Bytes(), &hitRep)
	if hitRep.Clear || len(hitRep.Hits) == 0 {
		t.Fatalf("expected collision hit against clamp mesh, got %+v", hitRep)
	}

	// Invalid tool envelope returns 400.
	w = doJSON(t, h, http.MethodPost, "/workspace/workholding/mesh-clearance", map[string]any{
		"program": "G21 G90 G54\nG0 X0 Y0 Z25\n",
		"tool":    map[string]any{"diameter_mm": -1, "stickout_mm": 10, "holder_diameter_mm": 16, "holder_length_mm": 20},
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid tool envelope, got %d", w.Code)
	}
}

func TestPillarsRestartEndpoints(t *testing.T) {
	c := openTestSimController(t, simulator.Faults{})
	h := (Server{Machine: c}).Handler()

	prog := strings.Join([]string{
		"G21 G90 G17 G54",
		"T1",
		"M3 S10000",
		"G0 Z10",
		"G0 X5 Y5",
		"G1 Z-1 F120",
		"G1 X25 Y5 F300",
		"G1 X25 Y25",
		"G0 Z10",
		"M5",
	}, "\n") + "\n"

	// 1. Offline restart plan from inline program.
	w := doJSON(t, h, http.MethodPost, "/machining/restart/plan", map[string]any{
		"program":            prog,
		"target_line":        8,
		"clearance_z_mm":     8.0,
		"plunge_feed_mm_min": 90.0,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /machining/restart/plan: %d %s", w.Code, w.Body.String())
	}
	var plan gcode.RestartPlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.TargetLine != 8 || plan.Modal.Tool != 1 || plan.Modal.SpindleRPM != 10000 || !strings.Contains(plan.Program, "G1 X25 Y25") {
		t.Fatalf("unexpected restart plan: %+v", plan)
	}

	// 2. Prepare restart program onto controller storage.
	w = doJSON(t, h, http.MethodPost, "/machining/restart/prepare", map[string]any{
		"name":               "resume-part.nc",
		"program":            prog,
		"target_line":        8,
		"clearance_z_mm":     8.0,
		"plunge_feed_mm_min": 90.0,
	})
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST /machining/restart/prepare: %d %s", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(w.Header().Get("Location"), "/operations/") {
		t.Fatalf("expected Location header /operations/..., got %q", w.Header().Get("Location"))
	}
	var prepResp struct {
		Plan      gcode.RestartPlan `json:"plan"`
		Operation carvera.Record    `json:"operation"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &prepResp); err != nil {
		t.Fatal(err)
	}
	if prepResp.Operation.ID == "" || prepResp.Operation.JobID == "" {
		t.Fatalf("expected operation with job_id, got %+v", prepResp.Operation)
	}
	waitRecordCompleted(t, c, prepResp.Operation.ID)

	// 3. Plan restart from a stored job ID on the controller.
	w = doJSON(t, h, http.MethodPost, "/machining/jobs/"+prepResp.Operation.JobID+"/restart-plan", map[string]any{
		"target_line":        len(prepResp.Plan.LeadInCommands) + 1,
		"clearance_z_mm":     10.0,
		"plunge_feed_mm_min": 80.0,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /machining/jobs/{id}/restart-plan: %d %s", w.Code, w.Body.String())
	}
	var jobPlan gcode.RestartPlan
	if err := json.Unmarshal(w.Body.Bytes(), &jobPlan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jobPlan.Program, "G1 X25 Y25") {
		t.Fatalf("expected remaining program lines in job restart plan: %s", jobPlan.Program)
	}

	// Missing job ID returns 404.
	w = doJSON(t, h, http.MethodPost, "/machining/jobs/missing-job/restart-plan", map[string]any{
		"target_line":        1,
		"clearance_z_mm":     5.0,
		"plunge_feed_mm_min": 80.0,
	})
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing job restart plan, got %d %s", w.Code, w.Body.String())
	}
}
