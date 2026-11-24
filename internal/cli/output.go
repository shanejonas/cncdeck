package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"cncdeck/protocol"
)

type cli struct {
	JSON     bool
	Out, Err io.Writer
}

func terminalCLI() *cli { return &cli{Out: os.Stdout, Err: os.Stderr} }
func (a *cli) flags(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(a.Err)
	f.BoolVar(&a.JSON, "json", a.JSON, "print JSON for scripts instead of readable output")
	return f
}

// Keep options usable before or after positional arguments, with -- available
// for filenames or values beginning with a dash. Option values are never moved
// away from their option or mistaken for output-mode flags.
func parseFlags(f *flag.FlagSet, args []string) error {
	var options, positionals []string
	for i := 0; i < len(args); i++ {
		v := args[i]
		if v == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(v, "-") || v == "-" {
			positionals = append(positionals, v)
			continue
		}
		options = append(options, v)
		name, _, hasValue := strings.Cut(strings.TrimLeft(v, "-"), "=")
		opt := f.Lookup(name)
		if opt == nil || hasValue {
			continue
		}
		if b, ok := opt.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		if i+1 >= len(args) {
			return fmt.Errorf("--%s requires a value", name)
		}
		i++
		options = append(options, args[i])
	}
	return f.Parse(append(append(options, "--"), positionals...))
}

func (a *cli) print(command string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return a.printBytes(command, b)
}
func (a *cli) printBytes(command string, b []byte) error {
	var v any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return fmt.Errorf("invalid daemon response: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("daemon returned more than one JSON value")
	}
	if a.JSON {
		_, err := fmt.Fprintln(a.Out, strings.TrimSpace(string(b)))
		return err
	}
	_, err := io.WriteString(a.Out, humanOutput(command, v))
	return err
}
func apiError(status int, b []byte) error {
	var response struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &response) == nil && response.Error != "" {
		return fmt.Errorf("%s (HTTP %d)", safeText(response.Error), status)
	}
	return fmt.Errorf("HTTP %d: %s", status, safeText(strings.TrimSpace(string(b))))
}
func connectionError(base string, err error) error {
	return fmt.Errorf("cannot reach CNCdeck at %s: %w; start the daemon with 'cncdeck serve --profile PATH/air.json' or use --url", base, err)
}

func safeText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}
func array(v any) []any { a, _ := v.([]any); return a }
func value(v any) string {
	if v == nil {
		return "unknown"
	}
	switch v := v.(type) {
	case bool:
		if v {
			return "yes"
		}
		return "no"
	case string:
		if v == "" {
			return "—"
		}
		return safeText(v)
	case json.Number:
		return v.String()
	case []any:
		var parts []string
		for _, x := range v {
			parts = append(parts, value(x))
		}
		if len(parts) == 0 {
			return "none"
		}
		return strings.Join(parts, ", ")
	default:
		return safeText(fmt.Sprint(v))
	}
}
func label(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

type human struct{ strings.Builder }

func (h *human) line(s string, args ...any) { fmt.Fprintf(&h.Builder, s+"\n", args...) }
func (h *human) row(k string, v any)        { h.line("  %-23s %s", k, value(v)) }
func (h *human) notes(title string, items any) {
	if len(array(items)) == 0 {
		return
	}
	h.line("\n%s", title)
	for _, v := range array(items) {
		h.line("  • %s", value(v))
	}
}
func (h *human) table(headers []string, rows [][]string) {
	tw := tabwriter.NewWriter(&h.Builder, 0, 4, 3, ' ', 0)
	fmt.Fprintln(tw, strings.Join(headers, "\t"))
	for _, row := range rows {
		for i := range row {
			row[i] = safeText(row[i])
		}
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	_ = tw.Flush()
}
func (h *human) generic(v any, indent string) {
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			if k != "raw" && k != "reports" && k != "fields" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			h.line("%sNo details.", indent)
		}
		for _, k := range keys {
			switch child := v[k].(type) {
			case map[string]any:
				h.line("%s%s", indent, label(k))
				h.generic(child, indent+"  ")
			case []any:
				if len(child) > 0 {
					if _, ok := child[0].(map[string]any); ok {
						h.line("%s%s", indent, label(k))
						h.generic(child, indent+"  ")
						continue
					}
				}
				h.line("%s%-23s %s", indent, label(k), value(child))
			default:
				h.line("%s%-23s %s", indent, label(k), value(child))
			}
		}
	case []any:
		if len(v) == 0 {
			h.line("%sNone.", indent)
		}
		for i, x := range v {
			if i > 0 {
				h.line("")
			}
			h.generic(x, indent)
		}
	default:
		h.line("%s%s", indent, value(v))
	}
}
func (h *human) status(m map[string]any) {
	r := object(m["report"])
	state := value(r["state"])
	if m["connected"] != true {
		state = "Disconnected"
	} else if m["stale"] == true {
		state += " (stale)"
	}
	h.line("CNCdeck · %s", state)
	h.row("Target", m["target"])
	h.row("Access", m["capability"])
	h.row("Protocol", m["protocol"])
	h.row("Observed", m["last_observed_at"])
	if len(r) == 0 {
		return
	}
	units := "unknown units"
	c := strings.Split(value(object(r["fields"])["C"]), ",")
	if len(c) >= 3 {
		if c[2] == "0" {
			units = "mm"
		}
		if c[2] == "1" {
			units = "inch"
		}
	}
	h.line("\nPosition (%s; rotary axes in degrees)", units)
	var rows [][]string
	for i, axis := range []string{"X", "Y", "Z", "A", "B"} {
		mp, wp := array(r["machine_position"]), array(r["work_position"])
		if i >= len(mp) && i >= len(wp) {
			continue
		}
		m, w := "unknown", "unknown"
		if i < len(mp) {
			m = value(mp[i])
		}
		if i < len(wp) {
			w = value(wp[i])
		}
		rows = append(rows, []string{"  " + axis, m, w})
	}
	h.table([]string{"  AXIS", "MACHINE", "WORK"}, rows)
	if s := array(r["spindle"]); len(s) > 0 {
		h.row("Spindle RPM", s[0])
	}
	if t := array(r["tool"]); len(t) > 1 {
		h.row("Active tool", t[0])
		h.row("TLO (mm)", t[1])
	}
}
func (h *human) program(m map[string]any) {
	h.line("Program inspection")
	h.row("SHA-256", m["sha256"])
	h.row("Motion blocks", m["motion_blocks"])
	h.row("Geometry complete", m["geometry_complete"])
	h.row("Units", m["units_used"])
	h.row("Coordinate systems", m["coordinate_systems"])
	h.row("Requested tools", array(m["requested_tools"]))
	var rows [][]string
	for _, axis := range []string{"X", "Y", "Z"} {
		if e := object(object(m["machine_bounds_mm"])[axis]); len(e) > 0 {
			rows = append(rows, []string{axis, value(e["min"]), value(e["max"])})
		}
	}
	if len(rows) > 0 {
		h.line("\nMachine extents (mm)")
		h.table([]string{"AXIS", "MINIMUM", "MAXIMUM"}, rows)
	}
	coordinates := object(m["work_bounds_mm"])
	keys := make([]string, 0, len(coordinates))
	for key := range coordinates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		var workRows [][]string
		for _, axis := range []string{"X", "Y", "Z"} {
			if e := object(object(coordinates[key])[axis]); len(e) > 0 {
				workRows = append(workRows, []string{axis, value(e["min"]), value(e["max"])})
			}
		}
		if len(workRows) > 0 {
			h.line("\n%s work extents (mm)", safeText(key))
			h.table([]string{"AXIS", "MINIMUM", "MAXIMUM"}, workRows)
		}
	}
	for _, key := range []string{"feed_mm_min", "spindle_rpm_commands"} {
		e := object(m[key])
		if len(e) > 0 {
			h.row(label(key), value(e["min"])+" – "+value(e["max"]))
		}
	}
	if len(array(m["issues"])) == 0 {
		h.line("\nNo issues reported by the supported checks.")
	} else {
		h.line("\nIssues")
		for _, item := range array(m["issues"]) {
			i := object(item)
			h.line("  Line %s · %s", value(i["line"]), value(i["message"]))
		}
	}
	if m["details_truncated"] == true {
		h.line("  Further details were omitted after the report limit.")
	}
	h.line("\nInspection does not execute the program or establish collision clearance.")
}
func (h *human) tools(m map[string]any) {
	h.line("Tools and offsets")
	h.row("Active tool", m["active_tool"])
	h.row("Target tool", m["target_tool"])
	h.row("Status TLO (mm)", m["status_tlo_mm"])
	h.row("Coordinate TLO (mm)", m["coordinate_tlo_mm"])
	h.row("TLO reports agree", m["tlo_reports_consistent"])
	h.row("Coordinate system", m["coordinate_system"])
	h.row("Setter position (mm)", m["setter_position_machine_mm"])
	h.row("Current measurement (mm)", m["current_tool_measurement_mm"])
	h.row("Reference (mm)", m["reference_tool_measurement_mm"])
	d := object(m["diagnostic"])
	h.row("Probe triggered", d["probe_triggered"])
	h.row("Tool setter triggered", d["calibration_triggered"])
	h.line("\nOffset agreement does not establish physical tool calibration.")
}
func humanOutput(command string, v any) string {
	h := &human{}
	m := object(v)
	switch command {
	case "status":
		h.status(m)
	case "identity":
		h.line("Machine identity")
		h.row("Model", m["model"])
		h.row("Firmware", m["version"])
	case "diagnostic":
		h.line("Machine inputs and outputs")
		d, err := protocol.ParseDiagnostic(value(m["raw"]))
		if err != nil {
			h.line("  Diagnostic fields could not be interpreted. Use --json to inspect the raw response.")
		} else {
			for _, field := range []struct {
				label string
				v     *bool
			}{{"Spindle on", d.SpindleOn}, {"Laser on", d.LaserOn}, {"Probe triggered", d.ProbeTriggered}, {"Tool setter triggered", d.CalibrationTriggered}, {"Emergency stop", d.EmergencyStop}, {"Cover input (raw)", d.CoverInput}} {
				if field.v == nil {
					h.row(field.label, nil)
				} else {
					h.row(field.label, *field.v)
				}
			}
		}
	case "firmware-check":
		h.line("Firmware updates")
		latest := object(m["latest"])
		h.row("Installed", m["installed_version"])
		h.row("Latest", latest["version"])
		h.row("Source", latest["source"])
		h.row("Status", strings.ReplaceAll(value(m["status"]), "_", " "))
		h.row("Pending installations", len(array(m["pending_installations"])))
		h.row("Release", latest["release_url"])
	case "firmware-download":
		h.line("Firmware downloaded")
		latest := object(m["release"])
		h.row("Version", latest["version"])
		h.row("Source", latest["source"])
		h.row("Artifact ID", m["id"])
		h.row("Bytes", latest["bytes"])
		h.row("Digest verified", m["publisher_digest_verified"])
		h.line("\nDownloaded only. No installation or reset was sent.")
	case "jobs", "firmware-operations":
		h.line("%s", label(strings.ReplaceAll(command, "-", " ")))
		var rows [][]string
		for _, item := range array(v) {
			r := object(item)
			rows = append(rows, []string{value(r["id"]), value(r["state"]), value(r["updated_at"]), value(r["error"])})
		}
		if len(rows) == 0 {
			h.line("  No records.")
		} else {
			h.table([]string{"ID", "STATE", "UPDATED", "ERROR"}, rows)
		}
	case "upload":
		h.line("File uploaded")
		h.row("Machine path", m["path"])
		h.row("Bytes", m["bytes"])
		h.row("Readback verified", m["verified"])
		h.row("SHA-256", m["sha256"])
		h.line("\nThe file was not executed.")
	case "readiness", "arm":
		h.status(object(m["status"]))
		h.line("\nReadiness")
		h.row("XYZ homed", m["homed"])
		h.row("Cover closed", m["lid_closed"])
		h.row("Motion allowed", m["motion_allowed"])
		h.notes("Needs attention", m["blockers"])
		h.notes("Notes", m["notes"])
	case "tools", "tlo":
		h.tools(m)
	case "tool-check", "probe-check":
		if m["passed"] == true {
			h.line("Check passed")
		} else {
			h.line("Check did not pass")
		}
		h.notes("Needs attention", m["problems"])
		h.line("")
		h.tools(object(m["inspection"]))
	case "inspect":
		h.program(m)
	case "preflight":
		h.program(object(m["program"]))
		h.notes("Machine setup needs attention", m["setup_problems"])
	case "config-backup", "config-show":
		h.line("Configuration backup %s", value(m["id"]))
		h.row("Saved", m["captured_at"])
		h.row("Private files", m["directory"])
		h.row("Config SHA-256", m["sha256"])
		h.line("\nSelected settings")
		h.generic(m["settings"], "  ")
		h.notes("Notes", m["notes"])
	case "config-list":
		h.line("Configuration backups")
		var rows [][]string
		for _, item := range array(v) {
			r := object(item)
			rows = append(rows, []string{value(r["id"]), value(r["captured_at"]), value(object(r["identity"])["version"])})
		}
		if len(rows) == 0 {
			h.line("  No backups. Run: cncdeck config backup")
		} else {
			h.table([]string{"ID", "CAPTURED", "FIRMWARE"}, rows)
		}
	case "config-diff":
		h.line("Configuration comparison")
		h.row("Before", m["before"])
		h.row("After", m["after"])
		h.row("File changed", m["content_changed"])
		var rows [][]string
		for _, item := range array(m["settings"]) {
			r := object(item)
			rows = append(rows, []string{value(r["key"]), value(r["before"]), value(r["after"])})
		}
		if len(rows) == 0 {
			h.line("\nNo selected settings changed.")
		} else {
			h.table([]string{"SETTING", "BEFORE", "AFTER"}, rows)
		}
		h.line("\n%s", value(m["notes"]))
	case "profile-save", "profile-show":
		h.line("Machine profile")
		for _, k := range []string{"target", "protocol", "model", "firmware", "configuration_id"} {
			h.row(label(k), m[k])
		}
		h.line("\nTravel and feed limits")
		var rows [][]string
		for _, axis := range []string{"X", "Y", "Z"} {
			r := object(object(m["axes"])[axis])
			rows = append(rows, []string{axis, value(r["minimum_mm"]), value(r["maximum_mm"]), value(r["max_feed_mm_min"])})
		}
		h.table([]string{"AXIS", "MIN (mm)", "MAX (mm)", "MAX FEED (mm/min)"}, rows)
		h.line("\nVerified inputs")
		if len(object(m["input_checks"])) == 0 {
			h.line("  None. Run: cncdeck inputs verify cover")
		} else {
			h.generic(m["input_checks"], "  ")
		}
	case "inputs-begin", "inputs-sample", "inputs-show", "inputs-verify":
		r := object(m["result"])
		h.line("%s input check · %s", label(value(r["input"])), value(m["state"]))
		h.row("ID", m["id"])
		h.row("Verified", r["verified"])
		for _, sample := range array(r["samples"]) {
			s := object(sample)
			h.row(value(s["operator_state"]), "reported "+value(s["reported_value"]))
		}
		steps, samples := array(r["steps"]), array(r["samples"])
		if m["state"] == "sampling" && len(samples) < len(steps) {
			h.line("\nNext: place %s in state '%s', then run:", value(r["input"]), value(steps[len(samples)]))
			h.line("  cncdeck inputs sample --state %s %s", value(steps[len(samples)]), value(m["id"]))
		}
		if m["error"] != nil && m["error"] != "" {
			h.row("Error", m["error"])
		}
	case "files":
		h.line("Machine files")
		var rows [][]string
		for _, item := range array(v) {
			r := object(item)
			rows = append(rows, []string{value(r["name"]), value(r["size"]), value(r["modified"])})
		}
		if len(rows) == 0 {
			h.line("  No files.")
		} else {
			h.table([]string{"NAME", "BYTES", "MODIFIED"}, rows)
		}
	case "discover":
		h.line("Carvera machines on the network")
		var rows [][]string
		for _, item := range array(m["machines"]) {
			r := object(item)
			rows = append(rows, []string{value(r["name"]), value(r["target"]), value(r["controller_connected"]), value(r["source_matches_address"])})
		}
		if len(rows) == 0 {
			h.line("  No advertisements received. Check that the machine and computer share a network.")
		} else {
			h.table([]string{"NAME", "ADDRESS", "CONTROLLER CONNECTED", "SOURCE MATCHES"}, rows)
		}
	case "stationary-check":
		h.line("Stationary check complete")
		h.row("Target", m["target"])
		h.row("Protocol", m["protocol"])
		h.row("Storage cases", strconv.Itoa(len(array(m["storage_tests"]))))
		h.row("Capture", m["capture_directory"])
	case "workspace-jaws-show", "workspace-jaws-mount", "workspace-jaws-rotate-setup", "workspace-jaws-smooth-inserts", "workspace-jaws-place-stock", "workspace-jaws-fit-adjustable", "workspace-jaws-simulate-clamp":
		setup := object(m["setup"])
		h.line("Independent jaw setup · revision %s", value(setup["revision"]))
		for _, item := range array(m["jaws"]) {
			j := object(item)
			h.row(value(j["vise_id"])+" "+value(j["kind"]), fmt.Sprintf("mounted %s · nominal valid %s", value(j["mounted"]), value(j["valid"])))
			h.row("  Bolt holes", j["bolt_holes"])
			h.row("  Problems", j["problems"])
		}
		holding := object(object(setup["stock"])["holding"])
		h.row("Seating", holding["seat_state"])
		h.row("Clamp", holding["clamp_state"])
		h.row("Contact problems", object(m["contact"])["problems"])
		h.row("Contact assumptions", object(m["contact"])["warnings"])
		h.line("  Local preview/records only. No machine commands sent.")
	case "workspace-jaws-plan-face":
		h.line("Fixed-face contact plan · %d contacts", len(array(m["contacts"])))
		h.row("Simulation allowed", m["simulation_allowed"])
		h.row("Problems", m["problems"])
		h.row("Limitations", m["warnings"])
	case "workspace-jaws-simulate-face":
		r := object(m["registration"])
		h.line("Face indication · %s", value(m["state"]))
		h.row("Alignment error (degrees)", r["alignment_error_degrees"])
		h.row("Normal offset (mm)", r["normal_offset_mm"])
		h.row("Fit RMS (mm)", r["fit_rms_mm"])
		h.row("Within review threshold", r["within_alignment_tolerance"])
		h.row("Problems", object(m["plan"])["problems"])
		h.line("  Simulated only. Probing measures error; physical adjustment aligns the jaw.")
	case "workspace-jaws-search":
		h.line("%d nominal mounting alternatives", len(array(m["candidates"])))
		rows := [][]string{}
		for i, item := range array(m["candidates"]) {
			c := object(item)
			rows = append(rows, []string{strconv.Itoa(i + 1), value(object(c["fixed"])["bolt_holes"]), value(object(c["adjustable"])["bolt_holes"]), value(object(c["adjustable"])["slot_offset_mm"]), value(c["jaw_offset_mm"])})
		}
		h.table([]string{"#", "FIXED BOLTS", "ADJUSTABLE BOLTS", "SLOT MM", "JAW OFFSET MM"}, rows)
		h.line("  Zero jaw offset means aligned. Alignment ranks ahead of repositioning distance.")
		h.row("No-fit reasons", m["problems"])
		h.row("Rejected constraints", m["rejected"])
		h.row("Unknown geometry", m["warnings"])
		h.line("  Installed jaws and registration unchanged. Use --out to retain candidate IDs for explicit commit.")
	case "workspace-jaws-commit":
		h.line("Intended setup recorded · revision %s", value(m["revision"]))
		intent := object(m["intended_setup"])
		h.row("State", intent["state"])
		h.row("Jaws needing physical repositioning", intent["moved_jaws"])
		h.row("Required verification", intent["requirements"])
		h.line("  Installed geometry remains unchanged; no physical movement occurred.")
	case "workspace-jaws-report-clamped", "workspace-jaws-report-released":
		h.line("Operator observation recorded · revision %s", value(m["revision"]))
		h.row("Clamp state", object(object(m["stock"])["holding"])["clamp_state"])
		h.line("  This record does not operate a clamp or verify seating.")
	case "workspace-show", "workspace-save":
		h.line("%s · revision %s", value(m["name"]), value(m["revision"]))
		h.row("Coordinates", "plate-relative millimeters; machine registration unverified")
		h.row("Plate", object(m["plate"])["catalog_id"])
		h.row("Vises", strconv.Itoa(len(array(m["vises"]))))
		h.row("Stock size (mm)", object(m["stock"])["size"])
		h.row("Stock bottom center", object(object(m["stock"])["pose"])["position"])
		h.row("Probe", object(m["probe"])["kind"])
		h.line("  Estimated setup only. No machine commands sent.")
	case "workspace-plan":
		h.line("%s", value(m["summary"]))
		h.row("Plan ID", m["id"])
		h.row("Simulation allowed", m["simulation_allowed"])
		h.row("Problems", m["problems"])
		h.row("Assumptions", m["warnings"])
	case "workspace-simulate":
		h.line("SIMULATED measurement · %s", value(m["state"]))
		h.row("Measurement ID", m["id"])
		h.row("Setup revision", m["revision"])
		h.generic(m["observed"], "  ")
		h.row("Still assumed", m["inferred_fields"])
		h.row("Notes", m["notes"])
	default:
		h.line("%s", label(strings.ReplaceAll(command, "-", " ")))
		h.generic(v, "  ")
	}
	return h.String()
}

func (a *cli) streamEvents(r io.Reader) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), 1024*1024)
	var lastStatus string
	for s.Scan() {
		if !strings.HasPrefix(s.Text(), "data: ") {
			continue
		}
		b := []byte(strings.TrimPrefix(s.Text(), "data: "))
		if a.JSON {
			if _, err := fmt.Fprintln(a.Out, string(b)); err != nil {
				return err
			}
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(b, &e); err != nil {
			return err
		}
		kind := value(e["kind"])
		if strings.HasPrefix(kind, "frame_") || strings.HasPrefix(kind, "wire_") || strings.HasPrefix(kind, "transport_") {
			continue
		}
		m := object(e["data"])
		detail := value(m["state"])
		if kind == "status" {
			r := object(m["report"])
			detail = value(r["state"]) + " · machine " + value(r["machine_position"])
			if detail == lastStatus {
				continue
			}
			lastStatus = detail
		}
		if kind == "connected" {
			detail = "Machine connected"
		}
		if kind == "disconnected" {
			detail = value(m["error"])
		}
		if m["id"] != nil {
			detail = value(m["id"]) + " · " + detail
		}
		if _, err := fmt.Fprintf(a.Out, "%s  %-16s %s\n", value(e["at"]), kind, detail); err != nil {
			return err
		}
	}
	return s.Err()
}

func (a *cli) help(group string) error {
	text := `CNCdeck — machine inspection, setup and control

Usage: cncdeck [--json] COMMAND [options]

  serve               Start the daemon and web interface (simulator by default)
  status              Connection, coordinates, spindle and tool
  readiness           Homing, inputs and reasons motion is unavailable
  tools, tlo          Tool length offsets and probe/setter observations
  tool-check          Compare --tool and optional --tlo expectations
  probe-check         Check --tool and --probe-type without probing movement
  config              backup | list | show | diff
  profile             save | show
  inputs              verify | begin | sample | show
  inspect FILE        Inspect G-code entirely offline
  preflight FILE      Inspect G-code against the current machine setup
  workspace           Fixture/stock editor data, CAD cache and simulation
  firmware            check | download | install | operations | verify
  discover            Listen for machine advertisements
  stationary-check    Inspect a direct connection and optionally test storage
  files               List files; upload, download and delete manage owned files
  jobs                Job history; job and operation show individual records
  events              Follow readable events (--json emits JSON Lines)
  demo                Exercise the embedded simulator

Simulation commands: arm, home-plan, home, move-plan, move, prepare, start,
pause, resume, cancel, probe-plan, probe, command, hold, feed-resume, halt.
Physical motion remains disabled. Firmware installation is a separate reset operation.

Examples:
  cncdeck serve --profile PATH/air.json
  cncdeck status
  cncdeck status --json
  cncdeck inputs verify cover
  cncdeck inspect part.nc

HTTP listens on 0.0.0.0:8080 by default, without token authentication.
To require a token, use serve --require-api-token and set CNCDECK_API_TOKEN.
Open http://127.0.0.1:8080 locally, or use this computer's LAN address.
Use --listen 127.0.0.1:8080 for a local-only daemon.
Use COMMAND --help for options. Daemon clients accept --url; JSON files and
HTTP API responses keep their structured format regardless of CLI output mode.
`
	if group != "" {
		text = "Usage: cncdeck " + group + " SUBCOMMAND [options]\n\n" + map[string]string{"config": "backup   Create a private configuration backup\nlist     List backups\nshow ID  Show selected settings\ndiff BEFORE AFTER  Compare selected settings\n", "profile": "save BACKUP_ID  Save the machine profile; --out FILE exports JSON\nshow            Show the profile; --out FILE exports JSON\n", "inputs": "verify INPUT  Guide physical cover/probe/toolsetter/estop checks\nbegin INPUT   Begin a check for separate confirmations\nsample ID     Record the next physical state with --state\nshow ID       Show check progress\n", "firmware": "check       Query pending updates (--source community|official)\ndownload    Download a release into the local cache\ninstall ID  Install a cached release in firmware maintenance mode\noperations  Show installation history\nverify ID   Reinspect an uncertain installation without replay\n"}[group] + "\nUse a subcommand with --help for options. Add --json for scripts.\n"
	}
	_, err := io.WriteString(a.Out, text)
	return err
}

func run(args []string) error        { return terminalCLI().run(args) }
func stationary(args []string) error { return terminalCLI().stationary(args) }
func inputWizard(args []string, in io.Reader, prompts io.Writer) error {
	return terminalCLI().inputWizard(args, in, prompts)
}

var errHelp = flag.ErrHelp

func helpResult(err error) error {
	if errors.Is(err, errHelp) {
		return nil
	}
	return err
}
