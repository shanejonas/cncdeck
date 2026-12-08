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
)

func TestCLITokenPropagationAndHTTPErrors(t *testing.T) {
	const envToken = "env-secret-token"
	const flagToken = "flag-override-token"

	var lastAuth string
	var statusToReturn int
	var bodyToReturn string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		if statusToReturn >= 400 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(statusToReturn)
			_, _ = io.WriteString(w, bodyToReturn)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/autonomy":
			_, _ = io.WriteString(w, `{"level":"propose","max_agent_jog_mm":5,"allow_feed_override":false,"allow_mdi":false}`)
		case "/vacuum":
			_, _ = io.WriteString(w, `{"ext_on":false,"policy":{"auto_ext":false,"cooldown_seconds":10,"pause_during_tool_change":true,"power_percent":100}}`)
		case "/camcraft/export":
			_, _ = io.WriteString(w, `{"context":{"workspace_revision":2,"wcs":"G54","tool_count":1},"fixture_filename":"","fixture_summary":{"triangle_count":4}}`)
		case "/camcraft/machine.mch":
			_, _ = io.WriteString(w, `{"general":{"model":"Carvera Air"}}`)
		case "/camcraft/tools.camtools":
			_, _ = io.WriteString(w, `{"format":"camcraft-tools","tools":[]}`)
		case "/camcraft/fixtures.stl":
			w.Header().Set("Content-Disposition", `attachment; filename="from-header.stl"`)
			_, _ = w.Write(make([]byte, 84))
		case "/gcode/rotate":
			_, _ = io.WriteString(w, `{"program":"G1 X0 Y10 F300\n","report":{"angle_degrees":90,"rotated_moves":1}}`)
		case "/vision/checkpoints":
			if r.Method == http.MethodPost {
				_, _ = io.WriteString(w, `{"id":"cp-123","stage":"manual","bytes":4}`)
			} else {
				_, _ = io.WriteString(w, `[{"id":"cp-123","stage":"manual","bytes":4}]`)
			}
		case "/vision/checkpoints/cp-123/image":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xD9})
		case "/mcp":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","serverInfo":{"name":"cncdeck","version":"1.0.0"}}}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	defer srv.Close()

	// 1. CNCDECK_API_TOKEN env var propagation across agentic, pillars, mcp, client, workspace commands.
	t.Setenv("CNCDECK_API_TOKEN", envToken)
	if _, _, err := runCLI(t, true, "autonomy", "show", "--url", srv.URL); err != nil {
		t.Fatalf("autonomy show with env token: %v", err)
	}
	if lastAuth != "Bearer "+envToken {
		t.Fatalf("autonomy Authorization = %q, want Bearer %s", lastAuth, envToken)
	}

	if _, _, err := runCLI(t, false, "vacuum", "status", "--url", srv.URL); err != nil {
		t.Fatalf("vacuum status with env token: %v", err)
	}
	if lastAuth != "Bearer "+envToken {
		t.Fatalf("vacuum Authorization = %q, want Bearer %s", lastAuth, envToken)
	}

	if _, _, err := runCLI(t, true, "workspace", "show", "--url", srv.URL); err != nil {
		t.Fatalf("workspace show with env token: %v", err)
	}
	if lastAuth != "Bearer "+envToken {
		t.Fatalf("workspace Authorization = %q, want Bearer %s", lastAuth, envToken)
	}

	// MCP stdio proxy propagates CNCDECK_API_TOKEN.
	var mcpOut, mcpErr bytes.Buffer
	mcpApp := &cli{
		In:  strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}` + "\n"),
		Out: &mcpOut,
		Err: &mcpErr,
	}
	if err := mcpApp.run([]string{"mcp", "--url", srv.URL}); err != nil {
		t.Fatalf("mcp proxy with token: %v", err)
	}
	if lastAuth != "Bearer "+envToken || !strings.Contains(mcpOut.String(), `"cncdeck"`) {
		t.Fatalf("mcp proxy auth=%q out=%q", lastAuth, mcpOut.String())
	}

	// 2. --token flag overrides CNCDECK_API_TOKEN on Wave D moonshot commands.
	outDir := filepath.Join(t.TempDir(), "cc-out")
	out, _, err := runCLI(t, false, "camcraft", "export", "--out-dir", outDir, "--url", srv.URL, "--token", flagToken)
	if err != nil {
		t.Fatalf("camcraft export with --token: %v", err)
	}
	if lastAuth != "Bearer "+flagToken {
		t.Fatalf("camcraft --token Authorization = %q, want Bearer %s", lastAuth, flagToken)
	}
	if !strings.Contains(out, "from-header.stl") {
		t.Fatalf("expected Content-Disposition fallback filename in output:\n%s", out)
	}

	progFile := filepath.Join(t.TempDir(), "part.nc")
	if err := os.WriteFile(progFile, []byte("G21\nG90\nG1 X10 Y0 F300\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rotOut := filepath.Join(t.TempDir(), "rot.nc")
	if _, _, err := runCLI(t, false, "rotate-gcode", progFile, "--angle", "90", "--out", rotOut, "--url", srv.URL, "--token", flagToken); err != nil {
		t.Fatalf("rotate-gcode with --token: %v", err)
	}
	if lastAuth != "Bearer "+flagToken {
		t.Fatalf("rotate-gcode --token Authorization = %q", lastAuth)
	}

	imgOut := filepath.Join(t.TempDir(), "cp.jpg")
	if _, _, err := runCLI(t, false, "vision", "capture", "--stage", "manual", "--out", imgOut, "--url", srv.URL, "--token", flagToken); err != nil {
		t.Fatalf("vision capture with --token: %v", err)
	}
	if lastAuth != "Bearer "+flagToken {
		t.Fatalf("vision capture --token Authorization = %q", lastAuth)
	}

	// 3. HTTP 401, 404, and 500 error propagation across command families.
	errorStatuses := []struct {
		code int
		body string
		want string
	}{
		{http.StatusUnauthorized, `{"error":"API token required"}`, "API token required"},
		{http.StatusNotFound, `{"error":"not found"}`, "not found"},
		{http.StatusInternalServerError, "plain text failure", "500"},
	}
	for _, es := range errorStatuses {
		statusToReturn = es.code
		bodyToReturn = es.body
		for _, cmd := range [][]string{
			{"autonomy", "show", "--url", srv.URL},
			{"vacuum", "status", "--url", srv.URL},
			{"vision", "list", "--url", srv.URL},
			{"workspace", "show", "--url", srv.URL},
			{"status", "--url", srv.URL},
		} {
			_, _, err := runCLI(t, false, cmd...)
			if err == nil || !strings.Contains(err.Error(), es.want) {
				t.Fatalf("cmd %v with HTTP %d: err=%v, want substring %q", cmd, es.code, err, es.want)
			}
		}
	}

	// 4. Connection error formatting (unreachable closed server).
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	if _, _, err := runCLI(t, false, "autonomy", "show", "--url", closedURL); err == nil || !strings.Contains(err.Error(), "cannot reach CNCdeck") {
		t.Fatalf("expected connectionError message for closed server, got %v", err)
	}
	if _, _, err := runCLI(t, false, "vacuum", "status", "--url", closedURL); err == nil || !strings.Contains(err.Error(), "cannot reach CNCdeck") {
		t.Fatalf("expected connectionError on pillars command, got %v", err)
	}
	if _, _, err := runCLI(t, false, "vision", "list", "--url", closedURL); err == nil || !strings.Contains(err.Error(), "cannot reach CNCdeck") {
		t.Fatalf("expected connectionError on moonshot command, got %v", err)
	}
}

func TestCLIAgenticPillarsMoonshotMockCoverage(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	tmp := t.TempDir()

	progFile := filepath.Join(tmp, "job.nc")
	if err := os.WriteFile(progFile, []byte("G21 G90 G54\nG0 X10 Y10 Z10\nG1 Z-1 F120\nG1 X20 Y10 F400\n"), 0600); err != nil {
		t.Fatal(err)
	}
	calFile := filepath.Join(tmp, "cal.json")
	_ = os.WriteFile(calFile, []byte(`{"reference_kind":"ring","known_x_mm":20}`), 0600)
	angleFile := filepath.Join(tmp, "angle.json")
	_ = os.WriteFile(angleFile, []byte(`{"edge":"front_y","span_mm":25}`), 0600)
	faiFile := filepath.Join(tmp, "fai.json")
	_ = os.WriteFile(faiFile, []byte(`{"name":"FAI-1","features":[{"name":"b1","kind":"bore_diameter","nominal_mm":10}]}`), 0600)
	surfFile := filepath.Join(tmp, "surf.json")
	_ = os.WriteFile(surfFile, []byte(`{"width_x_mm":20,"height_y_mm":20,"nx":2,"ny":2}`), 0600)
	badJSONFile := filepath.Join(tmp, "bad.json")
	_ = os.WriteFile(badJSONFile, []byte(`{"id":"a"}{"id":"b"}`), 0600)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/vacuum":
			_, _ = io.WriteString(w, `{"ext_on":true,"policy":{"auto_ext":true,"cooldown_seconds":15,"pause_during_tool_change":true,"power_percent":100}}`)
		case r.URL.Path == "/vacuum/ext":
			_, _ = io.WriteString(w, `{"ext_on":true}`)
		case r.URL.Path == "/vacuum/policy":
			_, _ = io.WriteString(w, `{"auto_ext":true,"cooldown_seconds":20,"pause_during_tool_change":false,"power_percent":90}`)
		case r.URL.Path == "/telemetry":
			_, _ = io.WriteString(w, `{"samples":[{"spindle_rpm":12000,"target_rpm":12000,"spindle_temp_c":38}],"alerts":[],"watchdog":{"enabled":true,"rpm_droop_percent":25,"min_target_rpm":3000,"consecutive_samples":3,"max_spindle_temp_c":65,"action":"alert"}}`)
		case r.URL.Path == "/telemetry/watchdog":
			_, _ = io.WriteString(w, `{"enabled":true,"rpm_droop_percent":30,"min_target_rpm":4000,"consecutive_samples":4,"max_spindle_temp_c":70,"action":"hold"}`)
		case r.URL.Path == "/telemetry/recordings":
			_, _ = io.WriteString(w, `[{"job_id":"job-1","sample_count":10,"peak_spindle_rpm":12000,"peak_spindle_temp_c":40}]`)
		case r.URL.Path == "/telemetry/recordings/job-1":
			_, _ = io.WriteString(w, `{"job_id":"job-1","sample_count":10,"peak_spindle_rpm":12000,"peak_spindle_temp_c":40,"samples":[]}`)
		case r.URL.Path == "/workspace/simulate-cut":
			_, _ = io.WriteString(w, `{"removed_volume_mm3":125.5,"peak_mrr_mm3_per_sec":8.2,"warnings":[]}`)
		case r.URL.Path == "/metrology/probe-calibration" || r.URL.Path == "/metrology/probe-calibration/run":
			_, _ = io.WriteString(w, `{"calibrated_ball_diameter_mm":2.002,"x_runout_offset_mm":0.003,"y_runout_offset_mm":-0.002,"reference_kind":"ring"}`)
		case r.URL.Path == "/metrology/stock-angle":
			_, _ = io.WriteString(w, `{"angle_degrees":0.42,"edge":"front_y"}`)
		case r.URL.Path == "/metrology/fai":
			_, _ = io.WriteString(w, `[{"id":"fai-1","name":"FAI-1","passed":true,"features":[]}]`)
		case r.URL.Path == "/metrology/fai/fai-1" || r.URL.Path == "/metrology/fai/run":
			_, _ = io.WriteString(w, `{"id":"fai-1","name":"FAI-1","passed":true,"features":[{"name":"b1","measured_mm":10.001,"nominal_mm":10,"passed":true}]}`)
		case r.URL.Path == "/metrology/surface-maps":
			_, _ = io.WriteString(w, `[{"id":"sm-1","nx":2,"ny":2,"min_z_mm":-0.05,"max_z_mm":0.04}]`)
		case r.URL.Path == "/metrology/surface-maps/sm-1" || r.URL.Path == "/metrology/surface-maps/run":
			_, _ = io.WriteString(w, `{"id":"sm-1","nx":2,"ny":2,"min_z_mm":-0.05,"max_z_mm":0.04}`)
		case r.URL.Path == "/metrology/surface-maps/review":
			_, _ = io.WriteString(w, `{"id":"sm-rev-1","point_count":4}`)
		case r.URL.Path == "/metrology/surface-maps/sm-1/warp":
			_, _ = io.WriteString(w, `{"program":"G1 X10 Y10 Z-1.02 F300\n","report":{"warped_moves":1}}`)
		case r.URL.Path == "/machining/restart/plan" || r.URL.Path == "/machining/jobs/job-1/restart-plan":
			_, _ = io.WriteString(w, `{"program":"G21\nG90\nG0 Z10\nG1 X20 Y10 F400\n","target_line":4,"source_lines":4}`)
		case r.URL.Path == "/workspace/optimize-feed":
			_, _ = io.WriteString(w, `{"optimized_program":"G1 X20 Y10 F250\n","modified_lines":1,"slowed_lines":1,"original_peak_force_n":24,"optimized_peak_force_n":14}`)
		case r.URL.Path == "/workspace/simulate-op2":
			_, _ = io.WriteString(w, `{"op1":{"removed_volume_mm3":50},"flipped":{"op_index":2,"flipped_axis":"Y"},"op2":{"through_cut_cells":2,"remaining_part_cells":100,"remaining_part_volume_mm3":500}}`)
		case r.URL.Path == "/gcode/rotate":
			_, _ = io.WriteString(w, `{"program":"G1 X0 Y10 F300\n","report":{"angle_degrees":90,"rotated_moves":1}}`)
		case r.URL.Path == "/vision/checkpoints":
			_, _ = io.WriteString(w, `[{"id":"cp-1","stage":"pre_start","bytes":12}]`)
		case r.URL.Path == "/tool-library/7":
			_, _ = io.WriteString(w, `{"number":7,"name":"M6 Threadmill","kind":"threadmill","diameter_mm":4.8,"stickout_mm":22,"pitch_mm":1.0,"pitch_min_mm":0.5,"tip_angle_deg":60,"single_form":true}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	defer srv.Close()

	// Exercise valid text & JSON paths for pillars, moonshot, and threadmill tool-library.
	validRuns := []struct {
		asJSON bool
		args   []string
	}{
		{false, []string{"vacuum", "status", "--url", srv.URL}},
		{true, []string{"vacuum", "on", "--key", "v-on-1", "--url", srv.URL}},
		{false, []string{"vacuum", "off", "--url", srv.URL}},
		{false, []string{"vacuum", "policy", "--auto-ext=true", "--cooldown", "20", "--pause-on-tool-change=false", "--power", "90", "--url", srv.URL}},
		{false, []string{"telemetry", "recent", "--limit", "50", "--url", srv.URL}},
		{true, []string{"telemetry", "recent", "--url", srv.URL}},
		{false, []string{"telemetry", "watchdog", "--enabled=true", "--droop", "30", "--min-target-rpm", "4000", "--samples", "4", "--max-temp", "70", "--action", "hold", "--url", srv.URL}},
		{false, []string{"telemetry", "recordings", "--url", srv.URL}},
		{false, []string{"telemetry", "recording", "job-1", "--url", srv.URL}},
		{false, []string{"simulate-cut", progFile, "--material", "aluminum_6061", "--resolution", "1.0", "--snapshots", "2", "--url", srv.URL}},
		{true, []string{"simulate-cut", progFile, "--url", srv.URL}},
		{false, []string{"metrology", "calibration", "--url", srv.URL}},
		{false, []string{"metrology", "calibrate", calFile, "--confirm", "--url", srv.URL}},
		{false, []string{"metrology", "stock-angle", angleFile, "--confirm", "--url", srv.URL}},
		{false, []string{"metrology", "fai", "list", "--url", srv.URL}},
		{false, []string{"metrology", "fai", "show", "fai-1", "--url", srv.URL}},
		{false, []string{"metrology", "fai", "run", faiFile, "--confirm", "--url", srv.URL}},
		{false, []string{"metrology", "surface-map", "list", "--url", srv.URL}},
		{false, []string{"metrology", "surface-map", "show", "sm-1", "--url", srv.URL}},
		{false, []string{"metrology", "surface-map", "review", surfFile, "--url", srv.URL}},
		{false, []string{"metrology", "surface-map", "run", "sm-rev-1", "--confirm", "--url", srv.URL}},
		{false, []string{"metrology", "surface-map", "warp", "sm-1", progFile, "--max-segment", "2.0", "--out", filepath.Join(tmp, "warped.nc"), "--url", srv.URL}},
		{false, []string{"restart-plan", "--line", "4", "--clearance-z", "8", "--plunge-feed", "100", "--out", filepath.Join(tmp, "restart.nc"), progFile, "--url", srv.URL}},
		{true, []string{"restart-plan", "--line", "4", "--job", "job-1", "--url", srv.URL}},
		{false, []string{"optimize-feed", progFile, "--max-force", "18", "--max-deflection", "0.02", "--max-power", "140", "--target-engagement", "90", "--min-scale", "0.25", "--max-scale", "1.5", "--cell", "1.0", "--out", filepath.Join(tmp, "opt.nc"), "--url", srv.URL}},
		{true, []string{"optimize-feed", progFile, "--url", srv.URL}},
		{false, []string{"rotate-gcode", progFile, "--angle", "90", "--origin-x", "1", "--origin-y", "2", "--url", srv.URL}},
		{true, []string{"rotate-gcode", progFile, "--angle", "90", "--url", srv.URL}},
		{false, []string{"simulate-op2", "--op1", progFile, "--op2", progFile, "--flip", "Y", "--z-offset", "0.5", "--cell", "1.0", "--url", srv.URL}},
		{false, []string{"vision", "list", "--job", "job-1", "--limit", "5", "--url", srv.URL}},
		{true, []string{"tool-library", "set", "7", "--name", "M6 Threadmill", "--kind", "threadmill", "--diameter", "4.8", "--stickout", "22", "--pitch", "1.0", "--pitch-min", "0.5", "--tip-angle", "60", "--single-form=true", "--url", srv.URL}},
	}
	for _, r := range validRuns {
		if _, _, err := runCLI(t, r.asJSON, r.args...); err != nil {
			t.Fatalf("runCLI(json=%v, %v) failed: %v", r.asJSON, r.args, err)
		}
	}

	// Help commands for pillars & moonshot groups.
	for _, group := range []string{"vacuum", "telemetry", "metrology", "camcraft", "vision"} {
		if _, _, err := runCLI(t, false, group, "--help"); err != nil {
			t.Fatalf("%s --help failed: %v", group, err)
		}
	}
	for _, subHelp := range [][]string{
		{"metrology", "fai", "--help"},
		{"metrology", "surface-map", "--help"},
		{"simulate-cut", "--help"},
		{"restart-plan", "--help"},
		{"optimize-feed", "--help"},
		{"rotate-gcode", "--help"},
		{"simulate-op2", "--help"},
		{"camcraft", "export", "--help"},
	} {
		if _, _, err := runCLI(t, false, subHelp...); err != nil {
			t.Fatalf("help %v failed: %v", subHelp, err)
		}
	}

	// Comprehensive invalid flag / missing arg / missing file / unknown subcommand error cases.
	invalidRuns := [][]string{
		{"autonomy", "bogus"},
		{"autonomy", "show", "extra"},
		{"autonomy", "set", "--level", "propose", "extra"},
		{"approvals", "bogus"},
		{"approvals", "list", "extra"},
		{"approvals", "show"},
		{"approvals", "approve"},
		{"approvals", "reject"},
		{"tool-library", "bogus"},
		{"tool-library", "list", "extra"},
		{"tool-library", "show"},
		{"tool-library", "show", "not-int"},
		{"tool-library", "set"},
		{"tool-library", "set", "not-int"},
		{"tool-library", "set", "2"},
		{"tool-library", "set", "2", "--name", "E"},
		{"tool-library", "set", "2", "--name", "E", "--kind", "endmill"},
		{"tool-library", "set", "2", "--name", "E", "--kind", "endmill", "--diameter", "3"},
		{"tool-library", "delete"},
		{"tool-library", "delete", "not-int"},
		{"setup-sheets", "bogus"},
		{"setup-sheets", "list", "extra"},
		{"setup-sheets", "show"},
		{"setup-sheets", "save"},
		{"setup-sheets", "save", filepath.Join(tmp, "missing.json")},
		{"setup-sheets", "save", badJSONFile},
		{"setup-sheets", "delete"},
		{"setup-sheets", "op"},
		{"setup-sheets", "op", "s1", "op1"},
		{"mcp", "extra-arg"},
		{"vacuum", "bogus"},
		{"vacuum", "status", "extra"},
		{"vacuum", "on", "extra"},
		{"vacuum", "policy"},
		{"vacuum", "policy", "--auto-ext", "extra"},
		{"telemetry", "bogus"},
		{"telemetry", "recent", "extra"},
		{"telemetry", "recent", "--limit", "0"},
		{"telemetry", "watchdog"},
		{"telemetry", "watchdog", "--action", "invalid"},
		{"telemetry", "watchdog", "--enabled", "extra"},
		{"telemetry", "recordings", "extra"},
		{"telemetry", "recording"},
		{"simulate-cut"},
		{"simulate-cut", filepath.Join(tmp, "missing.nc")},
		{"metrology", "bogus"},
		{"metrology", "calibration", "extra"},
		{"metrology", "calibrate"},
		{"metrology", "calibrate", filepath.Join(tmp, "missing.json")},
		{"metrology", "stock-angle"},
		{"metrology", "stock-angle", badJSONFile},
		{"metrology", "fai", "bogus"},
		{"metrology", "fai", "list", "extra"},
		{"metrology", "fai", "show"},
		{"metrology", "fai", "run"},
		{"metrology", "surface-map", "bogus"},
		{"metrology", "surface-map", "list", "extra"},
		{"metrology", "surface-map", "show"},
		{"metrology", "surface-map", "review"},
		{"metrology", "surface-map", "run"},
		{"metrology", "surface-map", "warp"},
		{"restart-plan"},
		{"restart-plan", "--line", "1", "--plunge-feed", "-5", progFile},
		{"restart-plan", "--line", "1", "--job", "j1", progFile},
		{"restart-plan", "--line", "1"},
		{"restart-plan", "--line", "1", progFile, progFile},
		{"camcraft", "bogus"},
		{"camcraft", "export"},
		{"camcraft", "export", "--out-dir", tmp, "extra"},
		{"optimize-feed"},
		{"optimize-feed", "--cell", "0", progFile},
		{"optimize-feed", "--max-force", "-1", progFile},
		{"optimize-feed", "--max-deflection", "-1", progFile},
		{"optimize-feed", "--max-power", "-1", progFile},
		{"optimize-feed", "--target-engagement", "200", progFile},
		{"optimize-feed", "--min-scale", "0", progFile},
		{"optimize-feed", "--max-scale", "0.5", progFile},
		{"optimize-feed", filepath.Join(tmp, "missing.nc")},
		{"rotate-gcode"},
		{"rotate-gcode", progFile},
		{"rotate-gcode", "--angle", "10", filepath.Join(tmp, "missing.nc")},
		{"simulate-op2"},
		{"simulate-op2", "--op1", progFile},
		{"simulate-op2", "--op1", progFile, "--op2", progFile, "--flip", "Z"},
		{"simulate-op2", "--op1", progFile, "--op2", progFile, "--cell", "0"},
		{"simulate-op2", "--op1", progFile, "--op2", progFile, "extra"},
		{"vision", "bogus"},
		{"vision", "list", "extra"},
		{"vision", "list", "--limit", "0"},
		{"vision", "capture", "extra"},
		{"vision", "capture", "--stage", ""},
	}
	for _, args := range invalidRuns {
		if _, _, err := runCLI(t, false, args...); err == nil {
			t.Fatalf("expected error for invalid CLI args %v, got nil", args)
		}
	}

	// Unit tests for helper functions in moonshot.go and pillars.go.
	if got := sanitizeFixtureFilename(`../dir/weird\path/my.stl`); got != "my.stl" {
		t.Fatalf("sanitizeFixtureFilename = %q", got)
	}
	if got := sanitizeFixtureFilename(".."); got != "fixtures.stl" {
		t.Fatalf("sanitizeFixtureFilename(..) = %q", got)
	}
	if got := filenameFromContentDisposition("not-valid;;;"); got != "" {
		t.Fatalf("filenameFromContentDisposition invalid = %q", got)
	}
	if err := writeProgramFromResponse([]byte(`{"program":""}`), filepath.Join(tmp, "x.nc")); err == nil {
		t.Fatal("expected error for empty program in writeProgramFromResponse")
	}
	if err := writeOptimizedProgramFromResponse([]byte(`{}`), filepath.Join(tmp, "x.nc")); err == nil {
		t.Fatal("expected error for empty optimized program")
	}
	if err := writeOptimizedProgramFromResponse([]byte(`{"optimized_gcode":"G1 X1\n"}`), filepath.Join(tmp, "opt2.nc")); err != nil {
		t.Fatalf("writeOptimizedProgramFromResponse optimized_gcode: %v", err)
	}
}

func TestCLIClientWorkspaceDemoAndServeValidation(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	tmp := t.TempDir()

	progFile := filepath.Join(tmp, "p.nc")
	_ = os.WriteFile(progFile, []byte("G21\nG90\nG1 X5 F200\n"), 0600)
	specFile := filepath.Join(tmp, "spec.json")
	_ = os.WriteFile(specFile, []byte(`{"axis":"Z","distance_mm":-1}`), 0600)
	stlFile := filepath.Join(tmp, "part.stl")
	_ = os.WriteFile(stlFile, []byte("solid p\nendsolid p\n"), 0600)
	wsFile := filepath.Join(tmp, "ws.json")
	_ = os.WriteFile(wsFile, []byte(`{"revision":1}`), 0600)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/content":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "G21\nG1 X1\n")
		case "/workspace":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"revision":3,"machine":"Carvera Air"}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"rec-1","state":"completed","ok":true}`)
		}
	}))
	defer srv.Close()

	// Exercise client subcommands in internal/cli/main.go.
	clientCmds := [][]string{
		{"status", "--url", srv.URL},
		{"identity", "--url", srv.URL},
		{"diagnostic", "--url", srv.URL},
		{"readiness", "--url", srv.URL},
		{"files", "--url", srv.URL},
		{"jobs", "--url", srv.URL},
		{"job", "job-1", "--url", srv.URL},
		{"operation", "op-1", "--url", srv.URL},
		{"upload", progFile, "--url", srv.URL},
		{"prepare", progFile, "--key", "k1", "--url", srv.URL},
		{"download", "--out", filepath.Join(tmp, "dl.nc"), "/sd/p.nc", "--url", srv.URL},
		{"delete", "/sd/p.nc", "--url", srv.URL},
		{"start", "job-1", "--url", srv.URL},
		{"pause", "job-1", "--url", srv.URL},
		{"resume", "job-1", "--url", srv.URL},
		{"cancel", "job-1", "--url", srv.URL},
		{"hold", "--url", srv.URL},
		{"feed-resume", "--url", srv.URL},
		{"halt", "--url", srv.URL},
		{"command", "G90", "--url", srv.URL},
		{"arm", "--url", srv.URL},
		{"home", "--url", srv.URL},
		{"home-plan", "--url", srv.URL},
		{"probe", specFile, "--url", srv.URL},
		{"probe-plan", specFile, "--url", srv.URL},
		{"move", specFile, "--url", srv.URL},
		{"move-plan", specFile, "--url", srv.URL},
		{"tools", "--url", srv.URL},
		{"tool-check", "--tool", "1", "--tlo", "0.0", "--url", srv.URL},
		{"probe-check", "--probe-type", "wired-touchplate", "--url", srv.URL},
		{"config", "list", "--url", srv.URL},
		{"config", "backup", "--url", srv.URL},
		{"config", "show", "cfg-1", "--url", srv.URL},
		{"config", "diff", "cfg-1", "cfg-2", "--url", srv.URL},
		{"profile", "show", "--out", filepath.Join(tmp, "prof.json"), "--url", srv.URL},
		{"profile", "save", "cfg-1", "--url", srv.URL},
		{"inputs", "begin", "probe", "--url", srv.URL},
		{"inputs", "show", "in-1", "--url", srv.URL},
		{"inputs", "sample", "--state", "idle", "in-1", "--url", srv.URL},
		{"preflight", progFile, "--url", srv.URL},
		{"firmware", "check", "--source", "community", "--url", srv.URL},
		{"firmware", "operations", "--url", srv.URL},
		{"firmware", "download", "--source", "community", "--version", "2.2.0", "--url", srv.URL},
		{"firmware", "install", "art-1", "--from-version", "2.1.0", "--after-protocol", "framed", "--allow-startup-motion", "--url", srv.URL},
		{"firmware", "verify", "inst-1", "--url", srv.URL},
	}
	for _, args := range clientCmds {
		if _, _, err := runCLI(t, true, args...); err != nil {
			t.Fatalf("client cmd %v failed: %v", args, err)
		}
	}

	// Exercise workspace subcommands in internal/cli/workspace.go.
	wsCmds := [][]string{
		{"workspace", "show", "--url", srv.URL},
		{"workspace", "catalog", "--url", srv.URL},
		{"workspace", "models", "--url", srv.URL},
		{"workspace", "measurements", "--url", srv.URL},
		{"workspace", "history", "--url", srv.URL},
		{"workspace", "save", wsFile, "--url", srv.URL},
		{"workspace", "download", "smw-plate", "--url", srv.URL},
		{"workspace", "import", stlFile, "--url", srv.URL},
		{"workspace", "plan", "top", "--url", srv.URL},
		{"workspace", "preflight", progFile, "--out", filepath.Join(tmp, "pf.json"), "--url", srv.URL},
		{"workspace", "simulate", "plan-1", "--dx", "0.1", "--url", srv.URL},
	}
	for _, args := range wsCmds {
		if _, _, err := runCLI(t, true, args...); err != nil {
			t.Fatalf("workspace cmd %v failed: %v", args, err)
		}
	}

	// Client, workspace, and serve flag validation errors.
	badMisc := [][]string{
		{"unknown-top-cmd"},
		{"download", "/sd/a.nc", "--url", srv.URL},
		{"config", "diff", "only-one", "--url", srv.URL},
		{"tool-check", "--tool", "-2", "--url", srv.URL},
		{"tool-check", "--tlo", "not-a-float", "--url", srv.URL},
		{"workspace", "bogus", "--url", srv.URL},
		{"workspace", "show", "extra", "--url", srv.URL},
		{"workspace", "save", "--url", srv.URL},
		{"serve", "unexpected-arg"},
		{"serve", "--camera-url", "ftp://bad"},
		{"serve", "--require-api-token"},
		{"serve", "--live-indication"},
		{"serve", "--live-jobs"},
		{"serve", "--profile", filepath.Join(tmp, "missing.json")},
		{"demo", "unexpected-arg"},
	}
	for _, args := range badMisc {
		if _, _, err := runCLI(t, false, args...); err == nil {
			t.Fatalf("expected error for %v, got nil", args)
		}
	}

	// Run embedded simulator demo end-to-end (exercises demo and waitRecord).
	demoOut, _, err := runCLI(t, true, "demo")
	if err != nil {
		t.Fatalf("demo failed: %v", err)
	}
	var demoJSON map[string]any
	if err := json.Unmarshal([]byte(demoOut), &demoJSON); err != nil {
		t.Fatalf("demo output not valid JSON: %v\n%s", err, demoOut)
	}
	if demoJSON["target"] != "embedded simulator" {
		t.Fatalf("unexpected demo JSON: %+v", demoJSON)
	}
}
