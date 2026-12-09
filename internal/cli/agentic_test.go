package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/api"
	"cncdeck/carvera"
)

func startTestAPIServer(t *testing.T) (*carvera.Controller, *httptest.Server) {
	t.Helper()
	t.Setenv("CNCDECK_API_TOKEN", "")
	ctrl, err := carvera.Open(context.Background(), carvera.Config{
		Database:     filepath.Join(t.TempDir(), "state.db"),
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ctrl.Close)
	srv := httptest.NewServer((api.Server{Machine: ctrl}).Handler())
	t.Cleanup(srv.Close)
	return ctrl, srv
}

func runCLI(t *testing.T, asJSON bool, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	a := &cli{JSON: asJSON, Out: &out, Err: &errOut}
	err := a.run(args)
	return out.String(), errOut.String(), err
}

func TestAutonomyCLI(t *testing.T) {
	_, srv := startTestAPIServer(t)

	out, _, err := runCLI(t, false, "autonomy", "show", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Autonomy policy") || !strings.Contains(out, "propose") {
		t.Fatalf("unexpected autonomy show output: %s", out)
	}

	out, _, err = runCLI(t, true, "autonomy", "set",
		"--url", srv.URL,
		"--level", "supervised_run",
		"--max-jog", "12.5",
		"--allow-feed-override=false",
		"--allow-mdi=true",
	)
	if err != nil {
		t.Fatal(err)
	}
	var policy carvera.AutonomyPolicy
	if err := json.Unmarshal([]byte(out), &policy); err != nil {
		t.Fatal(err, out)
	}
	if policy.Level != carvera.AutonomySupervisedRun || policy.MaxAgentJogMM != 12.5 || policy.AllowFeedOverride || !policy.AllowMDI {
		t.Fatalf("unexpected policy: %+v", policy)
	}

	// Default for supervised_run enables feed override when flag is omitted.
	out, _, err = runCLI(t, true, "autonomy", "set", "--url", srv.URL, "--level", "supervised_run")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &policy); err != nil {
		t.Fatal(err, out)
	}
	if !policy.AllowFeedOverride || policy.AllowMDI || policy.MaxAgentJogMM != 5.0 {
		t.Fatalf("expected default supervised_run policy, got: %+v", policy)
	}

	if _, _, err := runCLI(t, false, "autonomy", "set", "--url", srv.URL); err == nil {
		t.Fatal("expected error when --level is omitted")
	}
}

func TestApprovalsCLI(t *testing.T) {
	ctrl, srv := startTestAPIServer(t)

	prop1, err := ctrl.CreateProposal(carvera.ProposalRequest{
		Actor:   "mcp",
		Action:  carvera.ActionOverride,
		Kind:    "set_override",
		Title:   "Set feed override 110%",
		Summary: "Increase feed rate override to 110%",
		Payload: json.RawMessage(`{"kind":"feed","percent":110}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	prop2, err := ctrl.CreateProposal(carvera.ProposalRequest{
		Actor:   "mcp",
		Action:  carvera.ActionJobStart,
		Kind:    "start_job",
		Title:   "Start op1",
		Summary: "Start job op1",
		Payload: json.RawMessage(`{"job_id":"job-1"}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	out, _, err := runCLI(t, false, "approvals", "list", "--state", "pending", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, prop1.ID) || !strings.Contains(out, prop2.ID) {
		t.Fatalf("expected both pending proposals in list:\n%s", out)
	}

	out, _, err = runCLI(t, false, "approvals", "show", prop1.ID, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Set feed override 110%") {
		t.Fatalf("unexpected show output:\n%s", out)
	}

	out, _, err = runCLI(t, true, "approvals", "approve", "--by", "alice", "--note", "looks good", prop1.ID, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var approved carvera.Proposal
	if err := json.Unmarshal([]byte(out), &approved); err != nil {
		t.Fatal(err, out)
	}
	if approved.State != carvera.ProposalCompleted || approved.DecidedBy != "alice" || approved.DecisionNote != "looks good" {
		t.Fatalf("unexpected approved proposal: %+v", approved)
	}

	out, _, err = runCLI(t, false, "approvals", "reject", "--by", "bob", "--note", "hold off", prop2.ID, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "rejected") || !strings.Contains(out, "bob") {
		t.Fatalf("unexpected reject output:\n%s", out)
	}
}

func TestToolLibraryAndCribAliasCLI(t *testing.T) {
	_, srv := startTestAPIServer(t)

	out, _, err := runCLI(t, false, "crib", "list", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Wired Z Probe") || !strings.Contains(out, "3D XYZ Probe") {
		t.Fatalf("expected default probes in crib list:\n%s", out)
	}

	out, _, err = runCLI(t, true, "tool-library", "set", "3",
		"--url", srv.URL,
		"--name", "1/8 Flat Endmill",
		"--kind", "endmill",
		"--diameter", "3.175",
		"--stickout", "18",
		"--flute-length", "12",
		"--flutes", "2",
		"--corner-radius", "0",
		"--holder-diameter", "16",
		"--holder-length", "25",
		"--material", "carbide",
		"--notes", "Alu roughing",
	)
	if err != nil {
		t.Fatal(err)
	}
	var tool carvera.ToolDefinition
	if err := json.Unmarshal([]byte(out), &tool); err != nil {
		t.Fatal(err, out)
	}
	if tool.Number != 3 || tool.Name != "1/8 Flat Endmill" || tool.DiameterMM != 3.175 || tool.Flutes != 2 {
		t.Fatalf("unexpected saved tool: %+v", tool)
	}

	out, _, err = runCLI(t, false, "crib", "show", "3", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Tool T3 · 1/8 Flat Endmill") || !strings.Contains(out, "Alu roughing") {
		t.Fatalf("unexpected tool show output:\n%s", out)
	}

	out, _, err = runCLI(t, true, "tool-library", "delete", "3", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"deleted":true`) {
		t.Fatalf("unexpected delete output: %s", out)
	}
}

func TestToolLibraryImportExportCLI(t *testing.T) {
	_, srv := startTestAPIServer(t)

	csvFile := filepath.Join(t.TempDir(), "cutters.csv")
	csvContent := "number,name,kind,diameter_mm,flute_length_mm,stickout_mm,flutes,material\n" +
		"0,3.175mm Flat,endmill,3.175,12,22,2,carbide\n" +
		"0,4mm Ballnose,ballnose,4.0,10,20,2,carbide\n"
	if err := os.WriteFile(csvFile, []byte(csvContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// Dry-run human output.
	out, _, err := runCLI(t, false, "tool-library", "import", csvFile,
		"--url", srv.URL,
		"--mode", "merge",
		"--numbering", "by_kind",
		"--dry-run",
	)
	if err != nil {
		t.Fatalf("tool-library import --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "Tool library import (dry run)") || !strings.Contains(out, "3.175mm Flat") || !strings.Contains(out, "T20") {
		t.Fatalf("unexpected dry-run CLI output:\n%s", out)
	}

	// Actual import in --json mode with --auto-assign and --start-number.
	out, _, err = runCLI(t, true, "crib", "import", csvFile,
		"--url", srv.URL,
		"--mode", "merge",
		"--numbering", "preserve",
		"--auto-assign",
		"--start-number", "5",
	)
	if err != nil {
		t.Fatalf("crib import failed: %v", err)
	}
	var res carvera.ToolImportResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("unmarshal import result: %v\n%s", err, out)
	}
	if res.Imported != 2 || len(res.Tools) != 2 || res.Tools[0].Number != 5 || res.Tools[1].Number != 6 {
		t.Fatalf("unexpected CLI import result: %+v", res)
	}

	// Export CSV directly to stdout.
	csvOut, _, err := runCLI(t, false, "tool-library", "export", "--format", "csv", "--url", srv.URL)
	if err != nil {
		t.Fatalf("tool-library export --format csv failed: %v", err)
	}
	if !strings.Contains(csvOut, "number,name,kind,diameter_mm") || !strings.Contains(csvOut, "3.175mm Flat") {
		t.Fatalf("unexpected CSV stdout export:\n%s", csvOut)
	}

	// Export camtools to file with --out.
	outPath := filepath.Join(t.TempDir(), "shop.camtools")
	out, _, err = runCLI(t, false, "tool-library", "export", "--format", "camtools", "--out", outPath, "--url", srv.URL)
	if err != nil {
		t.Fatalf("tool-library export --out failed: %v", err)
	}
	if !strings.Contains(out, "Tool library exported") || !strings.Contains(out, outPath) {
		t.Fatalf("unexpected export --out summary:\n%s", out)
	}
	exportedBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(exportedBytes), `"format": "camcraft-tools"`) || !strings.Contains(string(exportedBytes), "T5") {
		t.Fatalf("unexpected exported camtools file:\n%s", string(exportedBytes))
	}

	// Verify --token override header on both import and export.
	var lastAuth string
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"format":"csv","mode":"merge","numbering":"preserve","dry_run":false,"imported":0,"created":0,"updated":0,"skipped":0,"deleted":0,"tools":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"format":"cncdeck-tools","version":1,"tools":[]}`))
	}))
	defer authSrv.Close()

	if _, _, err := runCLI(t, true, "tool-library", "import", csvFile, "--url", authSrv.URL, "--token", "secret-imp"); err != nil {
		t.Fatalf("import --token failed: %v", err)
	}
	if lastAuth != "Bearer secret-imp" {
		t.Fatalf("import Authorization = %q, want Bearer secret-imp", lastAuth)
	}
	if _, _, err := runCLI(t, false, "tool-library", "export", "--url", authSrv.URL, "--token", "secret-exp"); err != nil {
		t.Fatalf("export --token failed: %v", err)
	}
	if lastAuth != "Bearer secret-exp" {
		t.Fatalf("export Authorization = %q, want Bearer secret-exp", lastAuth)
	}
}

func TestSetupSheetsCLI(t *testing.T) {
	_, srv := startTestAPIServer(t)

	sheetFile := filepath.Join(t.TempDir(), "sheet.json")
	sheetJSON := `{
  "id": "sheet-bracket",
  "name": "Mounting Bracket",
  "part_number": "BRK-01",
  "material": "6061-T6",
  "operations": [
    {
      "id": "op1",
      "order": 1,
      "name": "Face and Profile",
      "wcs": "G54",
      "stock_size_mm": [80, 50, 12],
      "required_tools": [1, 3],
      "status": "pending"
    }
  ]
}`
	if err := os.WriteFile(sheetFile, []byte(sheetJSON), 0600); err != nil {
		t.Fatal(err)
	}

	out, _, err := runCLI(t, false, "setup-sheets", "save", sheetFile, "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Mounting Bracket") || !strings.Contains(out, "Face and Profile") {
		t.Fatalf("unexpected save output:\n%s", out)
	}

	out, _, err = runCLI(t, false, "setup-sheets", "list", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "sheet-bracket") || !strings.Contains(out, "BRK-01") {
		t.Fatalf("unexpected list output:\n%s", out)
	}

	out, _, err = runCLI(t, true, "setup-sheets", "op", "sheet-bracket", "op1",
		"--status", "completed", "--job", "job-42", "--notes", "within tolerance", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var updated carvera.SetupSheet
	if err := json.Unmarshal([]byte(out), &updated); err != nil {
		t.Fatal(err, out)
	}
	if len(updated.Operations) != 1 || updated.Operations[0].Status != "completed" || updated.Operations[0].JobID != "job-42" {
		t.Fatalf("unexpected updated sheet: %+v", updated)
	}

	out, _, err = runCLI(t, false, "setup-sheets", "show", "sheet-bracket", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "completed") || !strings.Contains(out, "job-42") {
		t.Fatalf("unexpected show output:\n%s", out)
	}

	out, _, err = runCLI(t, true, "setup-sheets", "delete", "sheet-bracket", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"deleted":true`) {
		t.Fatalf("unexpected delete output: %s", out)
	}
}

func TestMachiningLiveAgainstSimulator(t *testing.T) {
	_, srv := startTestAPIServer(t)

	out, _, err := runCLI(t, false, "machining", "setup", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Machining setup") || !strings.Contains(out, "Workspace revision") {
		t.Fatalf("unexpected machining setup output:\n%s", out)
	}

	out, _, err = runCLI(t, false, "machining", "override", "--feed", "125", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Feed override") || !strings.Contains(out, "M220 S125") {
		t.Fatalf("unexpected feed override output:\n%s", out)
	}

	out, _, err = runCLI(t, true, "machining", "override", "--spindle", "90", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var ov carvera.OverrideResult
	if err := json.Unmarshal([]byte(out), &ov); err != nil {
		t.Fatal(err, out)
	}
	if ov.Kind != "spindle" || ov.Observed != 90 {
		t.Fatalf("unexpected spindle override: %+v", ov)
	}

	out, _, err = runCLI(t, false, "machining", "mdi", "--confirm", "G90", "--url", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "MDI · completed") || !strings.Contains(out, "G90") {
		t.Fatalf("unexpected mdi output:\n%s", out)
	}

	if _, _, err := runCLI(t, false, "machining", "override", "--feed", "100", "--spindle", "100", "--url", srv.URL); err == nil {
		t.Fatal("expected error when both --feed and --spindle are set")
	}
}

func TestMachiningCLIRoutesAndPayloads(t *testing.T) {
	type captured struct {
		method string
		path   string
		key    string
		body   string
	}
	var last captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last = captured{
			method: r.Method,
			path:   r.URL.RequestURI(),
			key:    r.Header.Get("Idempotency-Key"),
			body:   strings.TrimSpace(string(b)),
		}
		_, _ = w.Write([]byte(`{"id":"rec-1","state":"accepted"}` + "\n"))
	}))
	defer srv.Close()

	probeSpec := filepath.Join(t.TempDir(), "probe.json")
	if err := os.WriteFile(probeSpec, []byte(`{"routine":"z_surface","wcs":"G54","set_origin":true}`), 0600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		args       []string
		wantMethod string
		wantPath   string
		wantKey    string
		wantSubstr []string
	}{
		{
			name:       "jog",
			args:       []string{"machining", "jog", "--axis", "Z", "--distance", "-2.5", "--confirm", "--key", "jog-1", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/manual/jog",
			wantKey:    "jog-1",
			wantSubstr: []string{`"axis":"Z"`, `"distance_mm":-2.5`, `"confirmed":true`},
		},
		{
			name:       "home",
			args:       []string{"machining", "home", "--confirm", "--key", "home-1", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/manual/home",
			wantKey:    "home-1",
			wantSubstr: []string{`"confirmed":true`},
		},
		{
			name:       "clear-alarm",
			args:       []string{"machining", "clear-alarm", "--confirm", "--key", "alarm-1", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/manual/clear-alarm",
			wantKey:    "alarm-1",
			wantSubstr: []string{`"confirmed":true`},
		},
		{
			name:       "ext-on",
			args:       []string{"machining", "ext", "--on", "--confirm", "--key", "ext-1", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/manual/ext",
			wantKey:    "ext-1",
			wantSubstr: []string{`"enabled":true`, `"confirmed":true`},
		},
		{
			name:       "ext-off",
			args:       []string{"machining", "ext", "--off", "--confirm", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/manual/ext",
			wantSubstr: []string{`"enabled":false`, `"confirmed":true`},
		},
		{
			name:       "tool-prepare",
			args:       []string{"machining", "tool", "prepare", "3", "--confirm", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/cutter",
			wantSubstr: []string{`"tool":3`, `"confirmed":true`},
		},
		{
			name:       "tool-calibrate",
			args:       []string{"machining", "tool", "calibrate", "3", "--confirm", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/tools/calibrate",
			wantSubstr: []string{`"tool":3`, `"confirmed":true`},
		},
		{
			name:       "tool-confirm",
			args:       []string{"machining", "tool", "confirm", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/cutter/continue",
			wantSubstr: []string{`"confirmed":true`},
		},
		{
			name:       "stock-review",
			args:       []string{"machining", "stock", "review", "--revision", "4", "--y-buffer", "3.5", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/stock/review",
			wantSubstr: []string{`"revision":4`, `"y_buffer_mm":3.5`},
		},
		{
			name:       "stock-probe",
			args:       []string{"machining", "stock", "probe", "--review", "rev-9", "--confirm", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/stock/probe",
			wantSubstr: []string{`"id":"rev-9"`, `"confirmed":true`},
		},
		{
			name:       "stock-set-origin",
			args:       []string{"machining", "stock", "set-origin", "--measurement", "meas-2", "--confirm", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/stock/set-origin",
			wantSubstr: []string{`"id":"meas-2"`, `"confirmed":true`},
		},
		{
			name:       "stock-replace",
			args:       []string{"machining", "stock", "replace", "--revision", "4", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/stock/replace",
			wantSubstr: []string{`"revision":4`},
		},
		{
			name:       "probe-review",
			args:       []string{"machining", "probe", "review", probeSpec, "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/probe-routines/review",
			wantSubstr: []string{`"routine":"z_surface"`, `"wcs":"G54"`, `"set_origin":true`},
		},
		{
			name:       "probe-run",
			args:       []string{"machining", "probe", "run", "--review", "pr-1", "--confirm", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/probe-routines/run",
			wantSubstr: []string{`"review_id":"pr-1"`, `"confirmed":true`},
		},
		{
			name:       "mdi-spindle",
			args:       []string{"machining", "mdi", "--confirm", "--allow-spindle", "M3 S8000", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/mdi",
			wantSubstr: []string{`"command":"M3 S8000"`, `"confirmed":true`, `"allow_spindle":true`},
		},
		{
			name:       "job-review",
			args:       []string{"machining", "job", "review", "job-7", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/jobs/job-7/review",
		},
		{
			name:       "job-start",
			args:       []string{"machining", "job", "start", "--review", "jrev-3", "--confirm", "--key", "start-7", "job-7", "--url", srv.URL},
			wantMethod: "POST",
			wantPath:   "/machining/jobs/job-7/start",
			wantKey:    "start-7",
			wantSubstr: []string{`"review_id":"jrev-3"`, `"confirmed":true`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := runCLI(t, false, tc.args...); err != nil {
				t.Fatal(err)
			}
			if last.method != tc.wantMethod || last.path != tc.wantPath || last.key != tc.wantKey {
				t.Fatalf("got %s %s key=%q; want %s %s key=%q", last.method, last.path, last.key, tc.wantMethod, tc.wantPath, tc.wantKey)
			}
			for _, sub := range tc.wantSubstr {
				if !strings.Contains(last.body, sub) {
					t.Fatalf("body %s missing %s", last.body, sub)
				}
			}
		})
	}
}

func TestHelpIncludesAgenticAndRemovesStaleNotice(t *testing.T) {
	out, _, err := runCLI(t, false, "--help")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Physical motion remains disabled.") {
		t.Fatalf("stale help line still present:\n%s", out)
	}
	for _, entry := range []string{"mcp", "autonomy", "approvals", "tool-library", "setup-sheets", "machining"} {
		if !strings.Contains(out, entry) {
			t.Fatalf("top-level help missing %q:\n%s", entry, out)
		}
	}

	for _, group := range []string{"autonomy", "approvals", "tool-library", "crib", "setup-sheets", "machining"} {
		gOut, _, err := runCLI(t, false, group, "--help")
		if err != nil {
			t.Fatalf("%s --help failed: %v", group, err)
		}
		if !strings.Contains(gOut, "Usage: cncdeck ") {
			t.Fatalf("unexpected %s help:\n%s", group, gOut)
		}
	}

	_, mcpErrOut, err := runCLI(t, false, "mcp", "--help")
	if err != nil {
		t.Fatalf("mcp --help failed: %v", err)
	}
	if !strings.Contains(mcpErrOut, "--simulator") || !strings.Contains(mcpErrOut, "--camera-url") {
		t.Fatalf("unexpected mcp help:\n%s", mcpErrOut)
	}
}

func TestMCPProxyAndSimulatorModes(t *testing.T) {
	_, srv := startTestAPIServer(t)

	rpcInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_autonomy","arguments":{}}}`,
	}, "\n") + "\n"

	// Proxy mode against running daemon POST /mcp
	var out, errOut bytes.Buffer
	proxyCLI := &cli{In: strings.NewReader(rpcInput), Out: &out, Err: &errOut}
	if err := proxyCLI.run([]string{"mcp", "--url", srv.URL}); err != nil {
		t.Fatalf("mcp proxy failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses in proxy mode, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"cncdeck"`) || !strings.Contains(lines[1], `"get_status"`) || !strings.Contains(lines[2], `propose`) {
		t.Fatalf("unexpected proxy responses:\n%s", out.String())
	}

	// Embedded simulator mode over stdio
	out.Reset()
	errOut.Reset()
	simCLI := &cli{In: strings.NewReader(rpcInput), Out: &out, Err: &errOut}
	if err := simCLI.run([]string{"mcp", "--simulator", "--autonomy", "autonomous_sim", "--db", filepath.Join(t.TempDir(), "sim.db"), "--camera-url", "http://127.0.0.1:9/latest.jpg"}); err != nil {
		t.Fatalf("mcp simulator failed: %v", err)
	}
	lines = strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses in simulator mode, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[2], `autonomous_sim`) {
		t.Fatalf("expected autonomous_sim in simulator response:\n%s", lines[2])
	}

	// Conflicting/invalid flag validation
	if _, _, err := runCLI(t, false, "mcp", "--simulator", "--url", srv.URL); err == nil {
		t.Fatal("expected error combining --simulator with --url")
	}
	if _, _, err := runCLI(t, false, "mcp", "--autonomy", "observe"); err == nil {
		t.Fatal("expected error using --autonomy without --simulator")
	}
	if _, _, err := runCLI(t, false, "mcp", "--simulator", "--camera-url", "ftp://invalid/snap.jpg"); err == nil {
		t.Fatal("expected error for non-HTTP camera URL")
	}
}
