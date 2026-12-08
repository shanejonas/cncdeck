package cli

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"cncdeck/carvera"
)

func (a *cli) machiningCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("machining")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "setup":
		f := a.flags("machining setup")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodGet, "/machining/setup", nil, "", "machining-setup")

	case "jog":
		f := a.flags("machining jog")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		axis := f.String("axis", "", "axis to jog: X, Y, or Z")
		distance := f.Float64("distance", 0, "jog distance in mm (signed)")
		confirm := f.Bool("confirm", false, "confirm physical machine motion")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		axisUpper := strings.ToUpper(strings.TrimSpace(*axis))
		if axisUpper != "X" && axisUpper != "Y" && axisUpper != "Z" {
			return errors.New("machining jog requires --axis X|Y|Z")
		}
		if *distance == 0 {
			return errors.New("machining jog requires a non-zero --distance in mm")
		}
		req := carvera.ManualRequest{
			Axis:      axisUpper,
			Distance:  *distance,
			Confirmed: *confirm,
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/manual/jog", req, *key, "machining-jog")

	case "home":
		f := a.flags("machining home")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm physical homing cycle")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		req := carvera.ManualRequest{Confirmed: *confirm}
		return a.apiRequest(*base, http.MethodPost, "/machining/manual/home", req, *key, "machining-home")

	case "clear-alarm":
		f := a.flags("machining clear-alarm")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm clearing the alarm")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		req := carvera.ManualRequest{Confirmed: *confirm}
		return a.apiRequest(*base, http.MethodPost, "/machining/manual/clear-alarm", req, *key, "machining-clear-alarm")

	case "ext":
		f := a.flags("machining ext")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		on := f.Bool("on", false, "turn EXT output on")
		off := f.Bool("off", false, "turn EXT output off")
		confirm := f.Bool("confirm", false, "confirm switching EXT output")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if *on == *off {
			return errors.New("machining ext requires exactly one of --on or --off")
		}
		enabled := *on
		req := carvera.ManualRequest{Enabled: &enabled, Confirmed: *confirm}
		return a.apiRequest(*base, http.MethodPost, "/machining/manual/ext", req, *key, "machining-ext")

	case "tool":
		return a.machiningToolCommand(rest)

	case "stock":
		return a.machiningStockCommand(rest)

	case "probe":
		return a.machiningProbeCommand(rest)

	case "override":
		f := a.flags("machining override")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		feed := f.Int("feed", 0, "feed rate override percentage (10–200)")
		spindle := f.Int("spindle", 0, "spindle speed override percentage (50–150)")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		visited := map[string]bool{}
		f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })
		if visited["feed"] == visited["spindle"] {
			return errors.New("machining override requires exactly one of --feed PCT or --spindle PCT")
		}
		if visited["feed"] {
			return a.apiRequest(*base, http.MethodPost, "/machining/overrides/feed", map[string]int{"percent": *feed}, "", "machining-override")
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/overrides/spindle", map[string]int{"percent": *spindle}, "", "machining-override")

	case "mdi":
		f := a.flags("machining mdi")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm executing the single-line MDI command")
		allowSpindle := f.Bool("allow-spindle", false, "explicitly allow M3/M4 spindle start commands")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("machining mdi requires a single G-code command argument")
		}
		req := carvera.MDIRequest{
			Command:      f.Arg(0),
			Confirmed:    *confirm,
			AllowSpindle: *allowSpindle,
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/mdi", req, "", "machining-mdi")

	case "job":
		return a.machiningJobCommand(rest)

	default:
		return fmt.Errorf("unknown machining subcommand %q; use 'cncdeck machining --help'", sub)
	}
}

func (a *cli) machiningToolCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("machining")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "prepare", "calibrate":
		f := a.flags("machining tool " + sub)
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		confirm := f.Bool("confirm", false, "confirm physical tool change or length calibration")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return fmt.Errorf("machining tool %s requires TOOL number (0, 1–99, or 999990)", sub)
		}
		toolNum, err := strconv.Atoi(f.Arg(0))
		if err != nil {
			return errors.New("tool number must be an integer (0, 1–99, or 999990)")
		}
		endpoint := "/machining/cutter"
		if sub == "calibrate" {
			endpoint = "/machining/tools/calibrate"
		}
		payload := map[string]any{
			"tool":      toolNum,
			"confirmed": *confirm,
		}
		return a.apiRequest(*base, http.MethodPost, endpoint, payload, "", "machining-tool-"+sub)

	case "confirm":
		f := a.flags("machining tool confirm")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/cutter/continue", map[string]bool{"confirmed": true}, "", "machining-tool-confirm")

	default:
		return fmt.Errorf("unknown machining tool subcommand %q; expected prepare, calibrate, or confirm", sub)
	}
}

func (a *cli) machiningStockCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("machining")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "review":
		f := a.flags("machining stock review")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		revision := f.Int("revision", -1, "workspace setup revision number (required)")
		yBuffer := f.Float64("y-buffer", 0, "optional extra Y search buffer in mm")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		visited := map[string]bool{}
		f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })
		if !visited["revision"] || *revision < 0 {
			return errors.New("machining stock review requires --revision N")
		}
		payload := map[string]any{"revision": *revision}
		if visited["y-buffer"] {
			payload["y_buffer_mm"] = *yBuffer
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/stock/review", payload, "", "machining-stock-review")

	case "probe":
		f := a.flags("machining stock probe")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		reviewID := f.String("review", "", "stock review ID (required)")
		confirm := f.Bool("confirm", false, "confirm physical stock probing")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if strings.TrimSpace(*reviewID) == "" {
			return errors.New("machining stock probe requires --review ID")
		}
		payload := map[string]any{"id": strings.TrimSpace(*reviewID), "confirmed": *confirm}
		return a.apiRequest(*base, http.MethodPost, "/machining/stock/probe", payload, "", "machining-stock-probe")

	case "set-origin":
		f := a.flags("machining stock set-origin")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		measurementID := f.String("measurement", "", "stock measurement ID (required)")
		confirm := f.Bool("confirm", false, "confirm writing G54 work origin")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if strings.TrimSpace(*measurementID) == "" {
			return errors.New("machining stock set-origin requires --measurement ID")
		}
		payload := map[string]any{"id": strings.TrimSpace(*measurementID), "confirmed": *confirm}
		return a.apiRequest(*base, http.MethodPost, "/machining/stock/set-origin", payload, "", "machining-stock-set-origin")

	case "replace":
		f := a.flags("machining stock replace")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		revision := f.Int("revision", -1, "workspace setup revision number (required)")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		visited := map[string]bool{}
		f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })
		if !visited["revision"] || *revision < 0 {
			return errors.New("machining stock replace requires --revision N")
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/stock/replace", map[string]int{"revision": *revision}, "", "machining-stock-replace")

	default:
		return fmt.Errorf("unknown machining stock subcommand %q; expected review, probe, set-origin, or replace", sub)
	}
}

func (a *cli) machiningProbeCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("machining")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "review":
		f := a.flags("machining probe review")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("machining probe review requires FILE.json")
		}
		var spec carvera.GeneralProbeSpec
		if err := decodeSingleJSONFile(f.Arg(0), 64*1024, &spec); err != nil {
			return err
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/probe-routines/review", spec, "", "machining-probe-review")

	case "run":
		f := a.flags("machining probe run")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		reviewID := f.String("review", "", "probe routine review ID (required)")
		confirm := f.Bool("confirm", false, "confirm running the reviewed probing routine")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if strings.TrimSpace(*reviewID) == "" {
			return errors.New("machining probe run requires --review ID")
		}
		payload := map[string]any{"review_id": strings.TrimSpace(*reviewID), "confirmed": *confirm}
		return a.apiRequest(*base, http.MethodPost, "/machining/probe-routines/run", payload, "", "machining-probe-run")

	default:
		return fmt.Errorf("unknown machining probe subcommand %q; expected review or run", sub)
	}
}

func (a *cli) machiningJobCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("machining")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "review":
		f := a.flags("machining job review")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("machining job review requires JOB_ID")
		}
		return a.apiRequest(*base, http.MethodPost, "/machining/jobs/"+url.PathEscape(f.Arg(0))+"/review", nil, "", "machining-job-review")

	case "start":
		f := a.flags("machining job start")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		reviewID := f.String("review", "", "job review ID (required)")
		confirm := f.Bool("confirm", false, "confirm starting the reviewed job")
		key := f.String("key", "", "idempotency key")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("machining job start requires JOB_ID")
		}
		if strings.TrimSpace(*reviewID) == "" {
			return errors.New("machining job start requires --review REVIEW_ID")
		}
		payload := map[string]any{"review_id": strings.TrimSpace(*reviewID), "confirmed": *confirm}
		return a.apiRequest(*base, http.MethodPost, "/machining/jobs/"+url.PathEscape(f.Arg(0))+"/start", payload, *key, "machining-job-start")

	default:
		return fmt.Errorf("unknown machining job subcommand %q; expected review or start", sub)
	}
}
