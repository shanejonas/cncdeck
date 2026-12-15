package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cncdeck/carvera"
	"cncdeck/internal/appconfig"
	"cncdeck/mcp"
)

func validateCameraURL(raw string) (string, error) {
	v, err := carvera.ValidateCameraSource(raw)
	if err != nil {
		return "", fmt.Errorf("--camera-url: %w", err)
	}
	return v, nil
}

func (a *cli) apiRequest(base, method, endpoint string, body any, key, command string) error {
	var raw []byte
	if body != nil {
		switch v := body.(type) {
		case []byte:
			raw = v
		default:
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				return err
			}
		}
	}
	req, err := http.NewRequest(method, strings.TrimRight(base, "/")+endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if token := appconfig.APIToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	httpClient := &http.Client{Timeout: 3 * time.Minute}
	resp, err := httpClient.Do(req)
	if err != nil {
		return connectionError(base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		return apiError(resp.StatusCode, b)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return err
	}
	return a.printBytes(command, b)
}

func decodeSingleJSONFile(path string, maxBytes int64, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > maxBytes {
		return fmt.Errorf("%s exceeds %d byte limit", path, maxBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("expected exactly one JSON object")
	}
	return nil
}

func (a *cli) mcpCommand(args []string) error {
	f := a.flags("mcp")
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL for stdio-to-HTTP proxy mode")
	sim := f.Bool("simulator", false, "run an embedded simulator controller in-process over stdio")
	autonomy := f.String("autonomy", "", "initial autonomy level in --simulator mode")
	db := f.String("db", "", "SQLite state file for --simulator mode (in-memory when omitted)")
	cameraURL := f.String("camera-url", "", "optional shop camera source (http(s):// snapshot URL, avfoundation:0, or v4l2:/dev/video0) for --simulator mode")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck mcp [--url URL] | cncdeck mcp --simulator [--autonomy LEVEL] [--db PATH] [--camera-url URL]")
		f.PrintDefaults()
	}
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	visited := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })

	if *sim {
		if visited["url"] {
			return errors.New("--simulator cannot be combined with --url")
		}
		validatedCamera, err := validateCameraURL(*cameraURL)
		if err != nil {
			return err
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		ctrl, err := carvera.Open(ctx, carvera.Config{
			Database:      *db,
			AutonomyLevel: carvera.AutonomyLevel(*autonomy),
		})
		if err != nil {
			return err
		}
		defer ctrl.Close()
		err = mcp.NewServer(ctrl, validatedCamera).ServeStdio(ctx, a.stdin(), a.stdout())
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	if visited["autonomy"] || visited["db"] || visited["camera-url"] {
		return errors.New("--autonomy, --db, and --camera-url require --simulator")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	err := mcp.ServeHTTPProxyStdio(ctx, *base, appconfig.APIToken(), a.stdin(), a.stdout())
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func (a *cli) autonomyCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("autonomy")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "show":
		f := a.flags("autonomy show")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/autonomy", nil, "", "autonomy-show")

	case "set":
		f := a.flags("autonomy set")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		level := f.String("level", "", "autonomy level: observe, propose, supervised_probe, supervised_run, autonomous, autonomous_sim")
		maxJog := f.Float64("max-jog", 5.0, "maximum autonomous agent jog distance in mm (0.1–25.0)")
		allowFeedOverride := f.Bool("allow-feed-override", false, "allow autonomous feed/spindle overrides")
		allowMDI := f.Bool("allow-mdi", false, "allow controlled single-line MDI commands")
		by := f.String("by", "cli", "operator or client name recorded in updated_by")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if strings.TrimSpace(*level) == "" {
			return errors.New("autonomy set requires --level LEVEL")
		}
		policy := carvera.DefaultAutonomyPolicyFor(carvera.AutonomyLevel(strings.TrimSpace(*level)))
		policy.UpdatedBy = *by
		f.Visit(func(fl *flag.Flag) {
			switch fl.Name {
			case "max-jog":
				policy.MaxAgentJogMM = *maxJog
			case "allow-feed-override":
				policy.AllowFeedOverride = *allowFeedOverride
			case "allow-mdi":
				policy.AllowMDI = *allowMDI
			}
		})
		return a.apiRequest(*base, http.MethodPut, "/autonomy", policy, "", "autonomy-set")

	default:
		return fmt.Errorf("unknown autonomy subcommand %q; use 'cncdeck autonomy --help'", sub)
	}
}

func (a *cli) approvalsCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("approvals")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		f := a.flags("approvals list")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		state := f.String("state", "", "filter by state: pending, approved, rejected, expired, executing, completed, failed")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		endpoint := "/approvals"
		if strings.TrimSpace(*state) != "" {
			endpoint += "?state=" + url.QueryEscape(strings.TrimSpace(*state))
		}
		return a.apiRequest(*base, http.MethodGet, endpoint, nil, "", "approvals-list")

	case "show":
		f := a.flags("approvals show")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("approvals show requires a proposal ID")
		}
		return a.apiRequest(*base, http.MethodGet, "/approvals/"+url.PathEscape(f.Arg(0)), nil, "", "approvals-show")

	case "approve", "reject":
		f := a.flags("approvals " + sub)
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		by := f.String("by", "", "operator name recorded on the decision")
		note := f.String("note", "", "optional decision note")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return fmt.Errorf("approvals %s requires a proposal ID", sub)
		}
		payload := map[string]string{
			"decided_by": *by,
			"note":       *note,
		}
		endpoint := "/approvals/" + url.PathEscape(f.Arg(0)) + "/" + sub
		return a.apiRequest(*base, http.MethodPost, endpoint, payload, "", "approvals-"+sub)

	default:
		return fmt.Errorf("unknown approvals subcommand %q; use 'cncdeck approvals --help'", sub)
	}
}

func (a *cli) toolLibraryCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("tool-library")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		f := a.flags("tool-library list")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/tool-library", nil, "", "tool-library-list")

	case "show":
		f := a.flags("tool-library show")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("tool-library show requires a tool NUMBER")
		}
		num, err := strconv.Atoi(f.Arg(0))
		if err != nil {
			return errors.New("tool number must be an integer")
		}
		return a.apiRequest(*base, http.MethodGet, "/tool-library/"+strconv.Itoa(num), nil, "", "tool-library-show")

	case "set":
		f := a.flags("tool-library set")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		name := f.String("name", "", "tool display name (required)")
		kind := f.String("kind", "", "tool kind: endmill, ballnose, chamfer, drill, facemill, vbit, engraver, threadmill, probe_3d, probe_z (required)")
		diameter := f.Float64("diameter", 0, "cutting diameter in mm (required)")
		stickout := f.Float64("stickout", 0, "tool stickout below holder in mm (required)")
		fluteLength := f.Float64("flute-length", 0, "cutting flute length in mm")
		flutes := f.Int("flutes", 0, "number of flutes (0–12)")
		cornerRadius := f.Float64("corner-radius", 0, "corner radius in mm")
		pitch := f.Float64("pitch", 0, "thread pitch in mm for threadmills (0–25)")
		pitchMin := f.Float64("pitch-min", 0, "minimum thread pitch in mm for single-form threadmills (0–25)")
		tipAngle := f.Float64("tip-angle", 0, "included tip angle in degrees (0–180)")
		singleForm := f.Bool("single-form", false, "mark threadmill as single-form")
		holderDiameter := f.Float64("holder-diameter", 16.0, "holder/collet nut outer diameter in mm (1–80)")
		holderLength := f.Float64("holder-length", 25.0, "holder length in mm (1–150)")
		material := f.String("material", "", "tool material: carbide, hss, diamond, steel, ceramic")
		notes := f.String("notes", "", "optional notes")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("tool-library set requires a tool NUMBER")
		}
		num, err := strconv.Atoi(f.Arg(0))
		if err != nil {
			return errors.New("tool number must be an integer")
		}
		if strings.TrimSpace(*name) == "" {
			return errors.New("tool-library set requires --name")
		}
		if strings.TrimSpace(*kind) == "" {
			return errors.New("tool-library set requires --kind")
		}
		if *diameter <= 0 {
			return errors.New("tool-library set requires --diameter")
		}
		if *stickout <= 0 {
			return errors.New("tool-library set requires --stickout")
		}
		def := carvera.ToolDefinition{
			Number:           num,
			Name:             *name,
			Kind:             *kind,
			DiameterMM:       *diameter,
			FluteLengthMM:    *fluteLength,
			StickoutMM:       *stickout,
			Flutes:           *flutes,
			CornerRadiusMM:   *cornerRadius,
			PitchMM:          *pitch,
			PitchMinMM:       *pitchMin,
			TipAngleDeg:      *tipAngle,
			SingleForm:       *singleForm,
			HolderDiameterMM: *holderDiameter,
			HolderLengthMM:   *holderLength,
			Material:         *material,
			Notes:            *notes,
		}
		return a.apiRequest(*base, http.MethodPut, "/tool-library/"+strconv.Itoa(num), def, "", "tool-library-set")

	case "delete":
		f := a.flags("tool-library delete")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("tool-library delete requires a tool NUMBER")
		}
		num, err := strconv.Atoi(f.Arg(0))
		if err != nil {
			return errors.New("tool number must be an integer")
		}
		return a.apiRequest(*base, http.MethodDelete, "/tool-library/"+strconv.Itoa(num), nil, "", "tool-library-delete")

	case "import":
		f := a.flags("tool-library import")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
		mode := f.String("mode", "merge", "import mode: merge, replace, or skip_existing")
		numbering := f.String("numbering", "preserve", "numbering strategy: preserve, by_kind, or sequential")
		autoAssign := f.Bool("auto-assign", false, "assign free 1–99 slots to missing or duplicate tool numbers")
		startNumber := f.Int("start-number", 1, "starting tool number for sequential or auto-assigned slots (1–99)")
		dryRun := f.Bool("dry-run", false, "preview import without modifying the tool library")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("tool-library import requires FILE")
		}
		filePath := f.Arg(0)
		const maxImportBytes = 4 << 20 // 4 MiB
		file, err := os.Open(filePath)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(io.LimitReader(file, maxImportBytes+1))
		_ = file.Close()
		if err != nil {
			return err
		}
		if len(raw) > maxImportBytes {
			return fmt.Errorf("%s exceeds %d byte limit", filePath, maxImportBytes)
		}

		q := url.Values{}
		q.Set("filename", filepath.Base(filePath))
		if v := strings.TrimSpace(*mode); v != "" {
			q.Set("mode", v)
		}
		if v := strings.TrimSpace(*numbering); v != "" {
			q.Set("numbering", v)
		}
		if *autoAssign {
			q.Set("auto_assign_numbers", "true")
		}
		if *startNumber != 1 {
			q.Set("start_number", strconv.Itoa(*startNumber))
		}
		if *dryRun {
			q.Set("dry_run", "true")
		}
		endpoint := "/tool-library/import?" + q.Encode()

		req, err := http.NewRequest(http.MethodPost, strings.TrimRight(*base, "/")+endpoint, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-CNCdeck-Raw-Import", "1")
		tok := strings.TrimSpace(*token)
		if tok == "" {
			tok = appconfig.APIToken()
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		httpClient := &http.Client{Timeout: 3 * time.Minute}
		resp, err := httpClient.Do(req)
		if err != nil {
			return connectionError(*base, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
			return apiError(resp.StatusCode, b)
		}
		respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		if err != nil {
			return err
		}
		return a.printBytes("tool-library-import", respBytes)

	case "export":
		f := a.flags("tool-library export")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
		format := f.String("format", "json", "export format: json, camtools, or csv")
		outFile := f.String("out", "", "write exported tool library to FILE instead of stdout")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		fmtName := strings.TrimSpace(*format)
		if fmtName == "" {
			fmtName = "json"
		}
		endpoint := "/tool-library/export?format=" + url.QueryEscape(fmtName)
		data, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodGet, endpoint, nil, "")
		if err != nil {
			return err
		}
		if strings.TrimSpace(*outFile) != "" {
			if err := os.WriteFile(*outFile, data, 0o644); err != nil {
				return err
			}
			return a.print("tool-library-export", map[string]any{
				"format": fmtName,
				"out":    *outFile,
				"bytes":  len(data),
			})
		}
		_, err = a.stdout().Write(data)
		return err

	default:
		return fmt.Errorf("unknown tool-library subcommand %q; use 'cncdeck tool-library --help'", sub)
	}
}

func (a *cli) setupSheetsCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("setup-sheets")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		f := a.flags("setup-sheets list")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/setup-sheets", nil, "", "setup-sheets-list")

	case "show":
		f := a.flags("setup-sheets show")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("setup-sheets show requires a setup sheet ID")
		}
		return a.apiRequest(*base, http.MethodGet, "/setup-sheets/"+url.PathEscape(f.Arg(0)), nil, "", "setup-sheets-show")

	case "save":
		f := a.flags("setup-sheets save")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("setup-sheets save requires FILE.json")
		}
		var sheet carvera.SetupSheet
		if err := decodeSingleJSONFile(f.Arg(0), 1<<20, &sheet); err != nil {
			return err
		}
		return a.apiRequest(*base, http.MethodPost, "/setup-sheets", sheet, "", "setup-sheets-save")

	case "delete":
		f := a.flags("setup-sheets delete")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("setup-sheets delete requires a setup sheet ID")
		}
		return a.apiRequest(*base, http.MethodDelete, "/setup-sheets/"+url.PathEscape(f.Arg(0)), nil, "", "setup-sheets-delete")

	case "op":
		f := a.flags("setup-sheets op")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		status := f.String("status", "", "operation status: pending, in_progress, completed, skipped (required)")
		jobID := f.String("job", "", "optional linked job ID")
		notes := f.String("notes", "", "optional operation notes")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 2 {
			return errors.New("setup-sheets op requires SHEET_ID OP_ID")
		}
		if strings.TrimSpace(*status) == "" {
			return errors.New("setup-sheets op requires --status")
		}
		payload := map[string]string{
			"status": strings.TrimSpace(*status),
			"job_id": *jobID,
			"notes":  *notes,
		}
		endpoint := "/setup-sheets/" + url.PathEscape(f.Arg(0)) + "/operations/" + url.PathEscape(f.Arg(1))
		return a.apiRequest(*base, http.MethodPost, endpoint, payload, "", "setup-sheets-op")

	default:
		return fmt.Errorf("unknown setup-sheets subcommand %q; use 'cncdeck setup-sheets --help'", sub)
	}
}
