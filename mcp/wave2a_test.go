package mcp_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/mcp"
	"cncdeck/simulator"
	"cncdeck/workspace"

	_ "modernc.org/sqlite"
)

func seedMCPFlightMedia(t *testing.T, dbPath, jobID string, media *carvera.FlightMedia) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	var raw string
	if err := db.QueryRow(`SELECT data FROM records WHERE kind = 'telemetry' AND id = ?`, "telemetry:"+jobID).Scan(&raw); err != nil {
		t.Fatalf("select flight-recording: %v", err)
	}
	var dbRec carvera.Record
	if err := json.Unmarshal([]byte(raw), &dbRec); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	var rec carvera.FlightRecording
	if err := json.Unmarshal(dbRec.Result, &rec); err != nil {
		t.Fatalf("unmarshal flight-recording: %v", err)
	}
	rec.Media = media
	updatedRes, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal flight-recording: %v", err)
	}
	dbRec.Result = updatedRes
	updatedRec, err := json.Marshal(dbRec)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	if _, err := db.Exec(`UPDATE records SET data = ? WHERE kind = 'telemetry' AND id = ?`, string(updatedRec), "telemetry:"+jobID); err != nil {
		t.Fatalf("update flight-recording: %v", err)
	}
}

func TestMCPWave2ASchemasCameraStockAndMediaPolicy(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomyPropose)); err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(c, "sim://")

	// 1. Verify tools/list registration and schemas for all Wave 2A tools and fields.
	resps := callStdio(t, srv, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if len(resps) != 1 || resps[0].Error != nil {
		t.Fatalf("tools/list failed: %+v", resps)
	}
	var listRes struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resps[0].Result, &listRes); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	schemas := map[string]map[string]any{}
	for _, tool := range listRes.Tools {
		schemas[tool.Name] = tool.InputSchema
	}

	checkProps := func(toolName string, want ...string) {
		t.Helper()
		sc, ok := schemas[toolName]
		if !ok {
			t.Fatalf("tool %q not registered in tools/list", toolName)
		}
		props, _ := sc["properties"].(map[string]any)
		for _, k := range want {
			if _, ok := props[k]; !ok {
				t.Fatalf("tool %q missing schema property %q (have: %v)", toolName, k, props)
			}
		}
	}

	checkProps("review_general_probe", "auto_stage", "stage_target", "target_wcs_xyz_mm", "park_after")
	checkProps("probe_stock_angle", "auto_stage")
	checkProps("review_job", "job_id", "allow_stock_rapid_override", "prior_job_ids")
	checkProps("update_workspace_stock", "size_mm", "support_height_mm", "measured_step_height_mm", "reseat")
	checkProps("generate_flight_timelapse", "flight_id", "mode")
	checkProps("set_media_recording_policy", "video_crf", "video_max_bitrate_kbps")

	// 2. get_camera_snapshot routes through LiveCameraSnapshot so sim:// returns a valid JPEG.
	tr, _ := callTool(t, srv, "get_camera_snapshot", nil)
	if tr.IsError || len(tr.Content) != 1 || tr.Content[0].Type != "image" || tr.Content[0].MimeType != "image/jpeg" {
		t.Fatalf("get_camera_snapshot(sim://) failed: %+v", tr)
	}
	imgBytes, err := base64.StdEncoding.DecodeString(tr.Content[0].Data)
	if err != nil || len(imgBytes) < 4 || imgBytes[0] != 0xFF || imgBytes[1] != 0xD8 {
		t.Fatalf("expected valid JPEG from sim:// snapshot, got err=%v len=%d", err, len(imgBytes))
	}

	// 3. update_workspace_stock via MCP.
	s := workspace.Default()
	s.Stock.Removed = false
	s.Stock.Size = workspace.Vec3{100, 60, 20}
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if err != nil {
		t.Fatal(err)
	}
	j, err = workspace.PreviewJaws(workspace.JawRequest{Setup: j.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReportWorkspaceClamp(saved.Revision, "vise-1", "report-clamped", true); err != nil {
		t.Fatal(err)
	}

	tr, wsOut := callTool(t, srv, "update_workspace_stock", map[string]any{
		"size_mm":                 []float64{100, 60, 18.2},
		"measured_step_height_mm": 3.25,
		"reseat":                  false,
	})
	if tr.IsError {
		t.Fatalf("update_workspace_stock Z-only failed: %s", tr.Content[0].Text)
	}
	stockMap, _ := wsOut["stock"].(map[string]any)
	sizeSlice, _ := stockMap["size"].([]any)
	if len(sizeSlice) != 3 || sizeSlice[2].(float64) != 18.2 {
		t.Fatalf("expected updated stock Z=18.2, got %v", stockMap["size"])
	}

	// Release clamp before reseating with new XY dimensions.
	revNum := int(wsOut["revision"].(float64))
	if _, err := c.ReportWorkspaceClamp(revNum, "vise-1", "report-released", true); err != nil {
		t.Fatal(err)
	}
	tr, _ = callTool(t, srv, "update_workspace_stock", map[string]any{
		"size_mm":           []float64{105, 62, 19.0},
		"support_height_mm": 5.0,
		"reseat":            true,
	})
	if tr.IsError {
		t.Fatalf("update_workspace_stock reseat failed: %s", tr.Content[0].Text)
	}
	tr, _ = callTool(t, srv, "update_workspace_stock", map[string]any{
		"size_mm": []float64{100, 60},
	})
	if !tr.IsError {
		t.Fatalf("expected error for 2-element size_mm")
	}

	// 4. set_media_recording_policy with video_crf & video_max_bitrate_kbps.
	tr, polOut := callTool(t, srv, "set_media_recording_policy", map[string]any{
		"video_crf":              20,
		"video_max_bitrate_kbps": 3500,
	})
	if tr.IsError {
		t.Fatalf("set_media_recording_policy valid failed: %s", tr.Content[0].Text)
	}
	if int(polOut["video_crf"].(float64)) != 20 || int(polOut["video_max_bitrate_kbps"].(float64)) != 3500 {
		t.Fatalf("unexpected saved media policy: %v", polOut)
	}
	if tr, _ := callTool(t, srv, "set_media_recording_policy", map[string]any{"video_crf": 99}); !tr.IsError {
		t.Fatalf("expected error for video_crf=99")
	}
	if tr, _ := callTool(t, srv, "set_media_recording_policy", map[string]any{"video_max_bitrate_kbps": 100}); !tr.IsError {
		t.Fatalf("expected error for video_max_bitrate_kbps=100")
	}
}

func TestMCPWave2AZeroJogProbingAndReviewJobOptions(t *testing.T) {
	tool, target, tlo := 999990, -1, 48.392

	// Build workspace first so simulator ProbeBox aligns exactly with the modeled stock.
	s := workspace.Default()
	s.Stock.Removed = false
	s.Stock.Size = workspace.Vec3{76.5, 64.0, 28.15}
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if err != nil {
		t.Fatal(err)
	}
	j, err = workspace.PreviewJaws(workspace.JawRequest{Setup: j.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	platePose := workspace.Pose{Position: workspace.Vec3{-302.765, -217.14, -87.35}}
	j.Setup.MachineFromPlate = &platePose

	st := j.Setup.Stock
	cx := platePose.Position[0] + st.Pose.Position[0]
	cy := platePose.Position[1] + st.Pose.Position[1]
	boxMin := [2]float64{cx - st.Size[0]/2, cy - st.Size[1]/2}
	boxMax := [2]float64{cx + st.Size[0]/2, cy + st.Size[1]/2}
	boxTop := platePose.Position[2] + st.Pose.Position[2] + st.Size[2]

	c := openSim(t, simulator.Faults{
		JawStart:   &[3]float64{-2, -2, -2},
		ToolNumber: &tool,
		TargetTool: &target,
		ToolOffset: &tlo,
		ConfigText: "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box: &simulator.ProbeBox{
				Min: boxMin,
				Max: boxMax,
				Top: boxTop,
			},
		},
	})
	if _, err := c.SetAutonomy(carvera.DefaultAutonomyPolicyFor(carvera.AutonomySupervisedProbe)); err != nil {
		t.Fatal(err)
	}

	// Save machine profile so travel checks and auto_stage work.
	cfgBackup, err := c.BackupConfiguration(context.Background())
	if err != nil {
		t.Fatalf("BackupConfiguration: %v", err)
	}
	if _, err := c.SaveProfile(context.Background(), cfgBackup.ID); err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	if _, err := c.SaveWorkspace(j.Setup); err != nil {
		t.Fatal(err)
	}

	srv := mcp.NewServer(c, "sim://")

	// 1. review_general_probe with auto_stage + stage_target + park_after.
	tr, rev := callTool(t, srv, "review_general_probe", map[string]any{
		"routine":            "z_surface",
		"wcs":                "G54",
		"set_origin":         true,
		"auto_stage":         true,
		"stage_target":       "stock_top",
		"park_after":         true,
		"search_distance_mm": 25,
		"clearance_mm":       5,
	})
	if tr.IsError {
		t.Fatalf("review_general_probe auto_stage failed: %s", tr.Content[0].Text)
	}
	if autoStaged, _ := rev["auto_staged"].(bool); !autoStaged {
		t.Fatalf("expected auto_staged=true, got %v", rev)
	}
	specMap, _ := rev["spec"].(map[string]any)
	if specMap["stage_target"] != "stock_top" || specMap["park_after"] != true {
		t.Fatalf("expected stage_target=stock_top and park_after=true, got %v", specMap)
	}

	// Execute z_surface to seed G54 Z so wcs_xyz stage_target can also be tested.
	tr, _ = callTool(t, srv, "run_general_probe", map[string]any{"review_id": rev["id"]})
	if tr.IsError {
		t.Fatalf("run_general_probe auto_stage failed: %s", tr.Content[0].Text)
	}

	// Verify stage_target="wcs_xyz" + target_wcs_xyz_mm parses and routes cleanly.
	tr, revWCS := callTool(t, srv, "review_general_probe", map[string]any{
		"routine":            "z_surface",
		"wcs":                "G54",
		"set_origin":         false,
		"auto_stage":         true,
		"stage_target":       "wcs_xyz",
		"target_wcs_xyz_mm":  []float64{cx, cy, 0.0},
		"park_after":         true,
		"search_distance_mm": 25,
		"clearance_mm":       5,
	})
	// Note: if G54 XY is still 0, target_wcs_xyz_mm [-130,-90,0] lands squarely on the stock box!
	if tr.IsError {
		t.Fatalf("review_general_probe wcs_xyz failed: %s", tr.Content[0].Text)
	}
	wcsSpec, _ := revWCS["spec"].(map[string]any)
	if wcsSpec["stage_target"] != "wcs_xyz" {
		t.Fatalf("expected stage_target=wcs_xyz, got %v", wcsSpec)
	}

	// 2. probe_stock_angle with auto_stage=true executes cleanly.
	tr, ang := callTool(t, srv, "probe_stock_angle", map[string]any{
		"wcs":            "G54",
		"edge":           "front_y",
		"span_mm":        20.0,
		"search_mm":      20.0,
		"apply_rotation": false,
		"auto_stage":     true,
	})
	if tr.IsError {
		t.Fatalf("probe_stock_angle auto_stage failed: %s", tr.Content[0].Text)
	}
	if ang["edge"] != "front_y" {
		t.Fatalf("unexpected probe_stock_angle response: %v", ang)
	}

	// 3. review_job accepts allow_stock_rapid_override and prior_job_ids.
	tr, prepOp := callTool(t, srv, "prepare_job", map[string]any{
		"name":    "stage2.nc",
		"program": "G21\nG90\nG0 Z5\nG1 X10 F300\n",
	})
	if tr.IsError || prepOp["job_id"] == nil {
		t.Fatalf("prepare_job failed: %s", tr.Content[0].Text)
	}
	jobID := prepOp["job_id"].(string)
	waitRecordState(t, c, prepOp["id"].(string), "completed")

	tr, _ = callTool(t, srv, "review_job", map[string]any{
		"job_id":                     jobID,
		"allow_stock_rapid_override": true,
		"prior_job_ids":              []string{"prior-job-1"},
	})
	if strings.Contains(tr.Content[0].Text, "unknown field") {
		t.Fatalf("review_job rejected options fields: %s", tr.Content[0].Text)
	}
}

func TestMCPGenerateFlightTimelapse(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "state.db")
	mediaDir := filepath.Join(tmp, "media")
	c, err := carvera.Open(context.Background(), carvera.Config{
		Database:       dbPath,
		MediaDirectory: mediaDir,
		PollInterval:   time.Hour,
		AllowOffline:   true,
	})
	if err != nil {
		t.Fatalf("carvera.Open: %v", err)
	}
	defer c.Close()

	srv := mcp.NewServer(c, "sim://")

	// Missing flight_id -> error.
	if tr, _ := callTool(t, srv, "generate_flight_timelapse", map[string]any{"flight_id": ""}); !tr.IsError {
		t.Fatalf("expected error for empty flight_id")
	}
	// Missing flight -> error.
	if tr, _ := callTool(t, srv, "generate_flight_timelapse", map[string]any{"flight_id": "missing-id", "mode": "stepdowns"}); !tr.IsError {
		t.Fatalf("expected error for missing flight_id")
	}
	// Invalid mode -> error.
	if tr, _ := callTool(t, srv, "generate_flight_timelapse", map[string]any{"flight_id": "job-mcp-tl", "mode": "bogus"}); !tr.IsError {
		t.Fatalf("expected error for bogus mode")
	}

	// End-to-end generation when ffmpeg is available.
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed; skipping MCP end-to-end timelapse generation")
	}

	jobID := "job-mcp-tl"
	opsDir := filepath.Join(mediaDir, jobID, "ops")
	if err := os.MkdirAll(opsDir, 0700); err != nil {
		t.Fatal(err)
	}
	segMP4 := filepath.Join(opsDir, "01_Op1.mp4")
	cmd := exec.Command(ffmpegPath,
		"-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=160x90:rate=8",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-movflags", "+faststart",
		"-y", segMP4,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg seed mp4 failed: %v (%s)", err, string(out))
	}

	t0 := time.Now().UTC().Add(-3 * time.Second)
	c.BeginFlightRecording(jobID, "mcp_tl.nc")
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(200 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{0, 0, -0.5}})
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(1000 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{20, 0, -1.0}})
	c.RecordTelemetrySample(carvera.TelemetrySample{At: t0.Add(1800 * time.Millisecond), State: "Run", SpindleRPM: 12000, FeedMMMin: 600, Work: [3]float64{0, 4, -1.5}})
	if _, err := c.FinishFlightRecording(jobID); err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}
	seedMCPFlightMedia(t, dbPath, jobID, &carvera.FlightMedia{
		SplitByOperation: true,
		Segments: []carvera.MediaSegment{
			{
				Index:         1,
				OperationName: "Op1",
				StartedAt:     t0,
				EndedAt:       t0.Add(2 * time.Second),
				DurationSec:   2.0,
				VideoFile:     "ops/01_Op1.mp4",
			},
		},
	})

	tr, out := callTool(t, srv, "generate_flight_timelapse", map[string]any{
		"flight_id": jobID,
		"mode":      "stepdowns",
	})
	if tr.IsError {
		t.Fatalf("generate_flight_timelapse failed: %s", tr.Content[0].Text)
	}
	if out["mode"] != "stepdowns" || out["file"] != "timelapse_stepdowns.mp4" {
		t.Fatalf("unexpected timelapse output: %v", out)
	}
	if fc, _ := out["frame_count"].(float64); fc <= 0 {
		t.Fatalf("expected positive frame_count, got %v", out)
	}
}
