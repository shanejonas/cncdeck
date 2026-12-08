package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/internal/appconfig"
)

const maxPillarsResponseBytes = 34 * 1024 * 1024

func (a *cli) apiRequestRaw(base, method, endpoint string, body any, key string) ([]byte, error) {
	var raw []byte
	if body != nil {
		switch v := body.(type) {
		case []byte:
			raw = v
		default:
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				return nil, err
			}
		}
	}
	req, err := http.NewRequest(method, strings.TrimRight(base, "/")+endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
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
		return nil, connectionError(base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		return nil, apiError(resp.StatusCode, b)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxPillarsResponseBytes))
}

func writeProgramFromResponse(respBytes []byte, outPath string) error {
	var resp struct {
		Program *string `json:"program"`
	}
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		return fmt.Errorf("invalid daemon response: %w", err)
	}
	if resp.Program == nil || *resp.Program == "" {
		return errors.New("daemon response did not include a G-code program")
	}
	return os.WriteFile(outPath, []byte(*resp.Program), 0600)
}

func (a *cli) vacuumCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("vacuum")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "status":
		f := a.flags("vacuum status")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/vacuum", nil, "", "vacuum-status")

	case "on", "off":
		f := a.flags("vacuum " + sub)
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		payload := struct {
			Enabled bool `json:"enabled"`
		}{Enabled: sub == "on"}
		return a.apiRequest(*base, http.MethodPost, "/vacuum/ext", payload, *key, "vacuum-ext")

	case "policy":
		f := a.flags("vacuum policy")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		autoEXT := f.Bool("auto-ext", false, "automatically toggle EXT output during jobs")
		cooldown := f.Int("cooldown", 10, "post-job vacuum cooldown in seconds (0–120)")
		pauseOnToolChange := f.Bool("pause-on-tool-change", true, "turn EXT off while waiting for manual tool changes")
		power := f.Int("power", 100, "EXT power percentage (1–100)")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		policy := carvera.DefaultVacuumPolicy()
		changed := false
		f.Visit(func(fl *flag.Flag) {
			switch fl.Name {
			case "auto-ext":
				policy.AutoEXT = *autoEXT
				changed = true
			case "cooldown":
				policy.CooldownSeconds = *cooldown
				changed = true
			case "pause-on-tool-change":
				policy.PauseDuringToolChange = *pauseOnToolChange
				changed = true
			case "power":
				policy.PowerPercent = *power
				changed = true
			}
		})
		if !changed {
			return errors.New("vacuum policy requires at least one of --auto-ext, --cooldown, --pause-on-tool-change, or --power")
		}
		return a.apiRequest(*base, http.MethodPut, "/vacuum/policy", policy, "", "vacuum-policy")

	default:
		return fmt.Errorf("unknown vacuum subcommand %q; use 'cncdeck vacuum --help'", sub)
	}
}

func (a *cli) telemetryCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("telemetry")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "recent":
		f := a.flags("telemetry recent")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		limit := f.Int("limit", 0, "maximum number of recent telemetry samples to return (up to 1800)")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		visited := map[string]bool{}
		f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })
		endpoint := "/telemetry"
		if visited["limit"] {
			if *limit <= 0 {
				return errors.New("--limit must be a positive integer")
			}
			endpoint += "?limit=" + strconv.Itoa(*limit)
		}
		return a.apiRequest(*base, http.MethodGet, endpoint, nil, "", "telemetry-recent")

	case "watchdog":
		f := a.flags("telemetry watchdog")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		enabled := f.Bool("enabled", true, "enable spindle stall and overtemperature watchdog")
		droop := f.Float64("droop", 25, "spindle RPM droop threshold percentage (10–80)")
		minTargetRPM := f.Float64("min-target-rpm", 3000, "minimum target RPM for droop checks (1000–24000)")
		samples := f.Int("samples", 3, "consecutive anomalous samples before triggering (2–20)")
		maxTemp := f.Float64("max-temp", 65, "maximum spindle temperature in °C (40–100)")
		action := f.String("action", "alert", "watchdog action: alert, feed_drop_50, or hold")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		policy := carvera.DefaultWatchdogPolicy()
		changed := false
		actionSet := false
		f.Visit(func(fl *flag.Flag) {
			switch fl.Name {
			case "enabled":
				policy.Enabled = *enabled
				changed = true
			case "droop":
				policy.RPMDroopPercent = *droop
				changed = true
			case "min-target-rpm":
				policy.MinTargetRPM = *minTargetRPM
				changed = true
			case "samples":
				policy.ConsecutiveSamples = *samples
				changed = true
			case "max-temp":
				policy.MaxSpindleTempC = *maxTemp
				changed = true
			case "action":
				policy.Action = strings.TrimSpace(*action)
				changed = true
				actionSet = true
			}
		})
		if !changed {
			return errors.New("telemetry watchdog requires at least one of --enabled, --droop, --min-target-rpm, --samples, --max-temp, or --action")
		}
		if actionSet && policy.Action != "alert" && policy.Action != "feed_drop_50" && policy.Action != "hold" {
			return errors.New("--action must be alert, feed_drop_50, or hold")
		}
		return a.apiRequest(*base, http.MethodPut, "/telemetry/watchdog", policy, "", "telemetry-watchdog")

	case "recordings":
		f := a.flags("telemetry recordings")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/telemetry/recordings", nil, "", "telemetry-recordings")

	case "recording":
		f := a.flags("telemetry recording")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("telemetry recording requires JOB_ID")
		}
		return a.apiRequest(*base, http.MethodGet, "/telemetry/recordings/"+url.PathEscape(f.Arg(0)), nil, "", "telemetry-recording")

	default:
		return fmt.Errorf("unknown telemetry subcommand %q; use 'cncdeck telemetry --help'", sub)
	}
}

type simulateCutRequest struct {
	Program        string  `json:"program"`
	Material       string  `json:"material,omitempty"`
	ResolutionMM   float64 `json:"resolution_mm,omitempty"`
	UseToolLibrary bool    `json:"use_tool_library"`
	MaxSnapshots   int     `json:"max_snapshots,omitempty"`
	TargetModelID  string  `json:"target_model_id,omitempty"`
	ToleranceMM    float64 `json:"tolerance_mm,omitempty"`
}

func (a *cli) simulateCutCommand(args []string) error {
	f := a.flags("simulate-cut")
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	material := f.String("material", "aluminum_6061", "material preset: aluminum_6061, aluminum_7075, brass, delrin, acrylic, fr4, hardwood")
	resolution := f.Float64("resolution", 0.5, "dexel cell size in mm (0.15–2.0)")
	useToolLibrary := f.Bool("use-tool-library", true, "use saved Tool Library cutter geometry")
	targetModel := f.String("target-model", "", "optional target CAD model ID for cut-vs-CAD comparison")
	tolerance := f.Float64("tolerance", 0.05, "CAD comparison tolerance in mm")
	snapshots := f.Int("snapshots", 0, "number of intermediate dexel snapshots to capture (0–100)")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck simulate-cut FILE.nc [--material aluminum_6061] [--resolution 0.5] [--target-model ID] [--tolerance 0.05] [--snapshots 0] [--url URL]")
		f.PrintDefaults()
	}
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("simulate-cut requires FILE.nc")
	}
	programBytes, err := readProgram(f.Arg(0))
	if err != nil {
		return err
	}
	req := simulateCutRequest{
		Program:        string(programBytes),
		Material:       strings.TrimSpace(*material),
		ResolutionMM:   *resolution,
		UseToolLibrary: *useToolLibrary,
		MaxSnapshots:   *snapshots,
		TargetModelID:  strings.TrimSpace(*targetModel),
		ToleranceMM:    *tolerance,
	}
	return a.apiRequest(*base, http.MethodPost, "/workspace/simulate-cut", req, "", "simulate-cut")
}

func (a *cli) metrologyCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("metrology")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "calibration":
		f := a.flags("metrology calibration")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/metrology/probe-calibration", nil, "", "metrology-calibration")

	case "calibrate":
		f := a.flags("metrology calibrate")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm physical 3D probe calibration motion")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("metrology calibrate requires FILE.json")
		}
		var spec carvera.ProbeCalibrationSpec
		if err := decodeSingleJSONFile(f.Arg(0), 64*1024, &spec); err != nil {
			return err
		}
		payload := struct {
			Spec      carvera.ProbeCalibrationSpec `json:"spec"`
			Confirmed bool                         `json:"confirmed"`
		}{Spec: spec, Confirmed: *confirm}
		return a.apiRequest(*base, http.MethodPost, "/metrology/probe-calibration/run", payload, *key, "metrology-calibrate")

	case "stock-angle":
		f := a.flags("metrology stock-angle")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm physical 2-point stock edge probing")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("metrology stock-angle requires FILE.json")
		}
		var spec carvera.StockAngleSpec
		if err := decodeSingleJSONFile(f.Arg(0), 64*1024, &spec); err != nil {
			return err
		}
		payload := struct {
			Spec      carvera.StockAngleSpec `json:"spec"`
			Confirmed bool                   `json:"confirmed"`
		}{Spec: spec, Confirmed: *confirm}
		return a.apiRequest(*base, http.MethodPost, "/metrology/stock-angle", payload, *key, "metrology-stock-angle")

	case "fai":
		return a.metrologyFAICommand(rest)

	case "surface-map":
		return a.metrologySurfaceMapCommand(rest)

	default:
		return fmt.Errorf("unknown metrology subcommand %q; use 'cncdeck metrology --help'", sub)
	}
}

func (a *cli) metrologyFAICommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("metrology")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		f := a.flags("metrology fai list")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/metrology/fai", nil, "", "metrology-fai-list")

	case "show":
		f := a.flags("metrology fai show")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("metrology fai show requires ID")
		}
		return a.apiRequest(*base, http.MethodGet, "/metrology/fai/"+url.PathEscape(f.Arg(0)), nil, "", "metrology-fai-show")

	case "run":
		f := a.flags("metrology fai run")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm physical first-article inspection probing")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("metrology fai run requires FILE.json")
		}
		var plan carvera.FAIPlan
		if err := decodeSingleJSONFile(f.Arg(0), 1<<20, &plan); err != nil {
			return err
		}
		payload := struct {
			Plan      carvera.FAIPlan `json:"plan"`
			Confirmed bool            `json:"confirmed"`
		}{Plan: plan, Confirmed: *confirm}
		return a.apiRequest(*base, http.MethodPost, "/metrology/fai/run", payload, *key, "metrology-fai-run")

	default:
		return fmt.Errorf("unknown metrology fai subcommand %q; expected list, show, or run", sub)
	}
}

func (a *cli) metrologySurfaceMapCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("metrology")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		f := a.flags("metrology surface-map list")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/metrology/surface-maps", nil, "", "metrology-surface-map-list")

	case "show":
		f := a.flags("metrology surface-map show")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("metrology surface-map show requires ID")
		}
		return a.apiRequest(*base, http.MethodGet, "/metrology/surface-maps/"+url.PathEscape(f.Arg(0)), nil, "", "metrology-surface-map-show")

	case "review":
		f := a.flags("metrology surface-map review")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("metrology surface-map review requires FILE.json")
		}
		var spec carvera.SurfaceMapSpec
		if err := decodeSingleJSONFile(f.Arg(0), 64*1024, &spec); err != nil {
			return err
		}
		return a.apiRequest(*base, http.MethodPost, "/metrology/surface-maps/review", spec, "", "metrology-surface-map-review")

	case "run":
		f := a.flags("metrology surface-map run")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm physical surface grid probing")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("metrology surface-map run requires REVIEW_ID")
		}
		payload := struct {
			ReviewID  string `json:"review_id"`
			Confirmed bool   `json:"confirmed"`
		}{ReviewID: strings.TrimSpace(f.Arg(0)), Confirmed: *confirm}
		return a.apiRequest(*base, http.MethodPost, "/metrology/surface-maps/run", payload, *key, "metrology-surface-map-run")

	case "warp":
		f := a.flags("metrology surface-map warp")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		maxSegment := f.Float64("max-segment", 2.0, "maximum XY segment length after subdivision in mm (0.25–20.0)")
		out := f.String("out", "", "write warped G-code program to FILE")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 2 {
			return errors.New("metrology surface-map warp requires MAP_ID FILE.nc")
		}
		programBytes, err := readProgram(f.Arg(1))
		if err != nil {
			return err
		}
		payload := struct {
			Program      string  `json:"program"`
			MaxSegmentMM float64 `json:"max_segment_mm"`
		}{
			Program:      string(programBytes),
			MaxSegmentMM: *maxSegment,
		}
		endpoint := "/metrology/surface-maps/" + url.PathEscape(f.Arg(0)) + "/warp"
		respBytes, err := a.apiRequestRaw(*base, http.MethodPost, endpoint, payload, "")
		if err != nil {
			return err
		}
		if *out != "" {
			if err := writeProgramFromResponse(respBytes, *out); err != nil {
				return err
			}
		}
		if err := a.printBytes("metrology-surface-map-warp", respBytes); err != nil {
			return err
		}
		if *out != "" && !a.JSON {
			_, err = fmt.Fprintln(a.Out, "\nSaved warped G-code to", *out)
			return err
		}
		return nil

	default:
		return fmt.Errorf("unknown metrology surface-map subcommand %q; expected list, show, review, run, or warp", sub)
	}
}

func (a *cli) restartPlanCommand(args []string) error {
	f := a.flags("restart-plan")
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	line := f.Int("line", 0, "1-based target G-code line number to resume from (required)")
	clearanceZ := f.Float64("clearance-z", 10.0, "safe retract clearance Z height in mm")
	plungeFeed := f.Float64("plunge-feed", 120.0, "safe re-entry plunge feed rate in mm/min")
	jobID := f.String("job", "", "existing job ID to build a restart plan for")
	out := f.String("out", "", "write generated restart G-code program to FILE")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck restart-plan --line N [--clearance-z 10] [--plunge-feed 120] [--job JOB_ID | FILE.nc] [--out OUT.nc] [--url URL]")
		f.PrintDefaults()
	}
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if *line < 1 {
		return errors.New("restart-plan requires --line N (N >= 1)")
	}
	if *plungeFeed <= 0 {
		return errors.New("--plunge-feed must be positive")
	}
	job := strings.TrimSpace(*jobID)
	if job != "" && f.NArg() > 0 {
		return errors.New("restart-plan accepts either --job JOB_ID or FILE.nc, not both")
	}
	if job == "" && f.NArg() == 0 {
		return errors.New("restart-plan requires --job JOB_ID or FILE.nc")
	}
	if f.NArg() > 1 {
		return errors.New("restart-plan accepts at most one program FILE.nc")
	}

	var endpoint string
	var payload any
	if job != "" {
		endpoint = "/machining/jobs/" + url.PathEscape(job) + "/restart-plan"
		payload = struct {
			TargetLine      int     `json:"target_line"`
			ClearanceZMM    float64 `json:"clearance_z_mm"`
			PlungeFeedMMMin float64 `json:"plunge_feed_mm_min"`
		}{
			TargetLine:      *line,
			ClearanceZMM:    *clearanceZ,
			PlungeFeedMMMin: *plungeFeed,
		}
	} else {
		programBytes, err := readProgram(f.Arg(0))
		if err != nil {
			return err
		}
		endpoint = "/machining/restart/plan"
		payload = struct {
			Program         string  `json:"program"`
			TargetLine      int     `json:"target_line"`
			ClearanceZMM    float64 `json:"clearance_z_mm"`
			PlungeFeedMMMin float64 `json:"plunge_feed_mm_min"`
		}{
			Program:         string(programBytes),
			TargetLine:      *line,
			ClearanceZMM:    *clearanceZ,
			PlungeFeedMMMin: *plungeFeed,
		}
	}

	respBytes, err := a.apiRequestRaw(*base, http.MethodPost, endpoint, payload, "")
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeProgramFromResponse(respBytes, *out); err != nil {
			return err
		}
	}
	if err := a.printBytes("restart-plan", respBytes); err != nil {
		return err
	}
	if *out != "" && !a.JSON {
		_, err = fmt.Fprintln(a.Out, "\nSaved restart G-code to", *out)
		return err
	}
	return nil
}
