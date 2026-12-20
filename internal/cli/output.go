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
	In       io.Reader
	Out, Err io.Writer
}

func terminalCLI() *cli { return &cli{In: os.Stdin, Out: os.Stdout, Err: os.Stderr} }
func (a *cli) stdin() io.Reader {
	if a.In != nil {
		return a.In
	}
	return os.Stdin
}
func (a *cli) stdout() io.Writer {
	if a.Out != nil {
		return a.Out
	}
	return os.Stdout
}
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
	if m["autonomy"] != nil && m["autonomy"] != "" {
		h.row("Autonomy", m["autonomy"])
	}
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
func (h *human) studio(m map[string]any) {
	h.line("Makera %s — saved Studio project", value(m["machine"]))
	stock := object(m["stock"])
	h.row("Stock (mm)", fmt.Sprintf("%s × %s × %s  %s", value(stock["x_mm"]), value(stock["y_mm"]), value(stock["z_mm"]), value(stock["material"])))
	h.row("Studio estimate", seconds(m["studio_seconds"]))
	var rows [][]string
	for i, entry := range array(m["operations"]) {
		op := object(entry)
		rows = append(rows, []string{
			strconv.Itoa(i + 1), value(op["kind"]), "T" + value(op["tool"]), value(op["diameter_mm"]),
			value(op["start_depth_mm"]) + "–" + value(op["end_depth_mm"]),
			value(op["objects"]), value(op["tabs"]), seconds(op["studio_seconds"]),
		})
	}
	h.line("")
	h.table([]string{"#", "OPERATION", "TOOL", "Ø MM", "DEPTH MM", "FEATURES", "TABS", "ESTIMATE"}, rows)
	h.notes("Check in Studio", m["warnings"])
	h.line("\nSaved estimates only. Verify paths and setup in Studio before machining.")
}

func (h *human) studioLog(m map[string]any) {
	h.line("Makera Z1 — Studio playback markers")
	var rows [][]string
	for i, entry := range array(m["plays"]) {
		play := object(entry)
		rows = append(rows, []string{
			strconv.Itoa(i + 1), value(play["program_bytes"]), value(play["tool_confirmations"]),
			seconds(play["first_probe_seconds"]), seconds(play["first_clearance_seconds"]),
		})
	}
	h.table([]string{"PLAY", "FILE BYTES", "TOOL CONFIRMATIONS", "FIRST PROBE DONE", "FIRST CLEARANCE"}, rows)
	h.notes("About these times", m["notes"])
}

func seconds(v any) string {
	if v == nil {
		return "—"
	}
	n, _ := strconv.ParseFloat(value(v), 64)
	return fmt.Sprintf("%.2f s", n)
}

func (h *human) program(m map[string]any) {
	h.line("Program inspection")
	h.row("SHA-256", m["sha256"])
	h.row("Motion blocks", m["motion_blocks"])
	h.row("Geometry complete", m["geometry_complete"])
	h.row("Units", m["units_used"])
	h.row("Coordinate systems", m["coordinate_systems"])
	h.row("Requested tools", array(m["requested_tools"]))
	if timing := object(m["z1"]); len(timing) != 0 {
		h.line("\nZ1 time check")
		h.row("Studio header", seconds(timing["studio_seconds"]))
		h.row("Linear feed subtotal", seconds(timing["linear_feed_seconds"]))
		h.row("G1 moves timed", timing["linear_feed_moves"])
		h.notes("Timing assumptions", timing["notes"])
		h.notes("Review before quoting", timing["warnings"])
		h.line("")
	}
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
	case "studio":
		h.studio(m)
	case "z1-log":
		h.studioLog(m)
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
	case "autonomy-show", "autonomy-set":
		h.line("Autonomy policy")
		h.row("Level", m["level"])
		h.row("Max agent jog (mm)", m["max_agent_jog_mm"])
		h.row("Allow feed override", m["allow_feed_override"])
		h.row("Allow MDI", m["allow_mdi"])
		if m["updated_at"] != nil && m["updated_at"] != "" {
			h.row("Updated", m["updated_at"])
		}
		if m["updated_by"] != nil && m["updated_by"] != "" {
			h.row("Updated by", m["updated_by"])
		}
	case "approvals-list":
		h.line("Approval proposals")
		var rows [][]string
		for _, item := range array(v) {
			p := object(item)
			rows = append(rows, []string{value(p["id"]), value(p["state"]), value(p["action"]), value(p["kind"]), value(p["title"]), value(p["expires_at"])})
		}
		if len(rows) == 0 {
			h.line("  No approval proposals.")
		} else {
			h.table([]string{"ID", "STATE", "ACTION", "KIND", "TITLE", "EXPIRES"}, rows)
		}
	case "approvals-show", "approvals-approve", "approvals-reject":
		h.line("Approval proposal %s · %s", value(m["id"]), value(m["state"]))
		h.row("Title", m["title"])
		h.row("Action", m["action"])
		h.row("Kind", m["kind"])
		h.row("Actor", m["actor"])
		if m["summary"] != nil && m["summary"] != "" {
			h.row("Summary", m["summary"])
		}
		h.row("Created", m["created_at"])
		h.row("Expires", m["expires_at"])
		if m["decided_at"] != nil && m["decided_at"] != "" {
			h.row("Decided at", m["decided_at"])
		}
		if m["decided_by"] != nil && m["decided_by"] != "" {
			h.row("Decided by", m["decided_by"])
		}
		if m["decision_note"] != nil && m["decision_note"] != "" {
			h.row("Decision note", m["decision_note"])
		}
		if m["execution_record_id"] != nil && m["execution_record_id"] != "" {
			h.row("Execution record", m["execution_record_id"])
		}
		if m["error"] != nil && m["error"] != "" {
			h.row("Error", m["error"])
		}
	case "tool-library-list":
		h.line("Tool library")
		var rows [][]string
		for _, item := range array(v) {
			t := object(item)
			tlo := "—"
			if t["last_measured_tlo_mm"] != nil {
				tlo = value(t["last_measured_tlo_mm"])
			}
			rows = append(rows, []string{"T" + value(t["number"]), value(t["name"]), value(t["kind"]), value(t["diameter_mm"]), value(t["stickout_mm"]), value(t["flutes"]), tlo})
		}
		if len(rows) == 0 {
			h.line("  No tools.")
		} else {
			h.table([]string{"TOOL", "NAME", "KIND", "DIAMETER (mm)", "STICKOUT (mm)", "FLUTES", "LAST TLO (mm)"}, rows)
		}
	case "tool-library-show", "tool-library-set":
		h.line("Tool T%s · %s", value(m["number"]), value(m["name"]))
		h.row("Kind", m["kind"])
		h.row("Diameter (mm)", m["diameter_mm"])
		h.row("Flute length (mm)", m["flute_length_mm"])
		h.row("Stickout (mm)", m["stickout_mm"])
		h.row("Flutes", m["flutes"])
		h.row("Corner radius (mm)", m["corner_radius_mm"])
		if m["pitch_mm"] != nil {
			h.row("Pitch (mm)", m["pitch_mm"])
		}
		if m["pitch_min_mm"] != nil {
			h.row("Min pitch (mm)", m["pitch_min_mm"])
		}
		if m["tip_angle_deg"] != nil {
			h.row("Tip angle (deg)", m["tip_angle_deg"])
		}
		if m["single_form"] == true {
			h.row("Single form", m["single_form"])
		}
		h.row("Holder diameter (mm)", m["holder_diameter_mm"])
		h.row("Holder length (mm)", m["holder_length_mm"])
		if m["material"] != nil && m["material"] != "" {
			h.row("Material", m["material"])
		}
		if m["last_measured_tlo_mm"] != nil {
			h.row("Last measured TLO (mm)", m["last_measured_tlo_mm"])
		}
		if m["last_calibrated_at"] != nil && m["last_calibrated_at"] != "" {
			h.row("Last calibrated", m["last_calibrated_at"])
		}
		h.row("Usage (s)", m["usage_seconds"])
		h.row("Jobs", m["job_count"])
		if m["notes"] != nil && m["notes"] != "" {
			h.row("Notes", m["notes"])
		}
	case "tool-library-delete":
		h.line("Tool library entry deleted")
		h.row("Deleted", m["deleted"])
	case "tool-library-import":
		if m["dry_run"] == true {
			h.line("Tool library import (dry run)")
		} else {
			h.line("Tool library import")
		}
		h.row("Format", m["format"])
		h.row("Mode", m["mode"])
		h.row("Numbering", m["numbering"])
		h.row("Imported", m["imported"])
		h.row("Created", m["created"])
		h.row("Updated", m["updated"])
		h.row("Skipped", m["skipped"])
		h.row("Deleted", m["deleted"])
		h.notes("Warnings", m["warnings"])
		if tools := array(m["tools"]); len(tools) > 0 {
			var rows [][]string
			for _, item := range tools {
				t := object(item)
				rows = append(rows, []string{
					"T" + value(t["number"]),
					value(t["name"]),
					value(t["kind"]),
					value(t["diameter_mm"]),
					value(t["stickout_mm"]),
					value(t["flutes"]),
				})
			}
			h.line("")
			h.table([]string{"TOOL", "NAME", "KIND", "DIAMETER (mm)", "STICKOUT (mm)", "FLUTES"}, rows)
		}
	case "tool-library-export":
		h.line("Tool library exported")
		h.row("Format", m["format"])
		h.row("File", m["out"])
		h.row("Bytes", m["bytes"])
	case "setup-sheets-list":
		h.line("Setup sheets")
		var rows [][]string
		for _, item := range array(v) {
			s := object(item)
			rows = append(rows, []string{value(s["id"]), value(s["name"]), value(s["part_number"]), value(s["material"]), strconv.Itoa(len(array(s["operations"]))), value(s["updated_at"])})
		}
		if len(rows) == 0 {
			h.line("  No setup sheets.")
		} else {
			h.table([]string{"ID", "NAME", "PART", "MATERIAL", "OPS", "UPDATED"}, rows)
		}
	case "setup-sheets-show", "setup-sheets-save", "setup-sheets-op":
		h.line("Setup sheet %s · %s", value(m["name"]), value(m["id"]))
		if m["part_number"] != nil && m["part_number"] != "" {
			h.row("Part number", m["part_number"])
		}
		if m["material"] != nil && m["material"] != "" {
			h.row("Material", m["material"])
		}
		if m["notes"] != nil && m["notes"] != "" {
			h.row("Notes", m["notes"])
		}
		h.row("Updated", m["updated_at"])
		var rows [][]string
		for _, item := range array(m["operations"]) {
			op := object(item)
			rows = append(rows, []string{value(op["order"]), value(op["id"]), value(op["name"]), value(op["wcs"]), value(op["required_tools"]), value(op["status"]), value(op["job_id"])})
		}
		if len(rows) == 0 {
			h.line("\n  No operations.")
		} else {
			h.line("\nOperations")
			h.table([]string{"#", "ID", "NAME", "WCS", "TOOLS", "STATUS", "JOB"}, rows)
		}
	case "setup-sheets-delete":
		h.line("Setup sheet deleted")
		h.row("Deleted", m["deleted"])
	case "machining-setup":
		h.line("Machining setup")
		h.row("Workspace revision", m["workspace_revision"])
		h.row("Can apply origin", m["can_apply_origin"])
		for _, key := range []string{"measurement", "origin", "cutter"} {
			rec := object(m[key])
			if len(rec) == 0 {
				h.row(label(key), "none")
			} else {
				h.row(label(key), value(rec["id"])+" · "+value(rec["state"]))
			}
		}
	case "machining-override":
		h.line("%s override", label(value(m["kind"])))
		h.row("Requested (%)", m["requested_percent"])
		h.row("Observed (%)", m["observed_percent"])
		h.row("Command", m["command"])
	case "machining-probe-review":
		spec := object(m["spec"])
		h.line("Probe routine review · %s", value(spec["routine"]))
		h.row("Review ID", m["id"])
		h.row("WCS", spec["wcs"])
		h.row("Set origin", spec["set_origin"])
		h.row("Active tool", m["active_tool"])
		h.row("TLO (mm)", m["tlo_mm"])
		h.row("Waypoints", strconv.Itoa(len(array(m["waypoints"]))))
		h.row("Expires", m["expires_at"])
	case "machining-job-review":
		h.line("Job review · %s", value(m["job_id"]))
		h.row("Review ID", m["id"])
		h.row("Active tool", m["tool"])
		if len(array(m["tools"])) > 0 {
			h.row("Program tools", m["tools"])
		}
		h.row("Multi-tool", m["multi_tool"])
		h.row("TLO (mm)", m["tlo_mm"])
		h.row("Tool library used", m["tool_library_used"])
		if m["estimated_seconds"] != nil {
			h.row("Estimated seconds", m["estimated_seconds"])
		}
		h.row("Unchecked moves", m["unchecked_moves"])
		h.row("Expires", m["expires_at"])
		h.notes("Needs attention", m["problems"])
	case "machining-mdi":
		r := object(m["result"])
		h.line("MDI · %s", value(m["state"]))
		h.row("Record ID", m["id"])
		h.row("Command", r["command"])
		h.row("Has motion", r["has_motion"])
		if r["response"] != nil && r["response"] != "" {
			h.row("Response", r["response"])
		}
		if m["error"] != nil && m["error"] != "" {
			h.row("Error", m["error"])
		}
	case "vacuum-status", "vacuum-ext":
		h.line("Vacuum / EXT output")
		h.row("EXT on", m["ext_on"])
		h.row("Firmware auto EXT", m["firmware_auto_ext"])
		if m["firmware_ext_pin"] != nil && m["firmware_ext_pin"] != "" {
			h.row("Firmware EXT pin", m["firmware_ext_pin"])
		}
		h.row("Cooldown active", m["cooldown_active"])
		if m["cooldown_ends_at"] != nil && m["cooldown_ends_at"] != "" {
			h.row("Cooldown ends", m["cooldown_ends_at"])
		}
		if p := object(m["policy"]); len(p) > 0 {
			h.line("\nPolicy")
			h.row("Auto EXT", p["auto_ext"])
			h.row("Cooldown (s)", p["cooldown_seconds"])
			h.row("Pause on tool change", p["pause_during_tool_change"])
			h.row("Power (%)", p["power_percent"])
		}
		if m["note"] != nil && m["note"] != "" {
			h.line("\nNote: %s", value(m["note"]))
		}
	case "vacuum-policy":
		h.line("Vacuum policy")
		h.row("Auto EXT", m["auto_ext"])
		h.row("Cooldown (s)", m["cooldown_seconds"])
		h.row("Pause on tool change", m["pause_during_tool_change"])
		h.row("Power (%)", m["power_percent"])
		if m["updated_at"] != nil && m["updated_at"] != "" {
			h.row("Updated", m["updated_at"])
		}
	case "telemetry-recent":
		h.line("Telemetry")
		var samples []any
		if arr := array(v); arr != nil {
			samples = arr
		} else {
			samples = array(m["samples"])
			p := object(m["watchdog"])
			if len(p) == 0 {
				p = object(m["policy"])
			}
			if len(p) > 0 {
				h.row("Watchdog enabled", p["enabled"])
				h.row("Watchdog action", p["action"])
				h.row("Droop threshold (%)", p["rpm_droop_percent"])
				h.row("Max spindle temp (C)", p["max_spindle_temp_c"])
			}
		}
		var rows [][]string
		for _, item := range samples {
			s := object(item)
			temp := "—"
			if s["spindle_temp_c"] != nil {
				temp = value(s["spindle_temp_c"])
			}
			rows = append(rows, []string{
				value(s["at"]),
				value(s["state"]),
				value(s["spindle_rpm"]),
				value(s["target_rpm"]),
				value(s["feed_mm_min"]),
				temp,
				"T" + value(s["active_tool"]),
				value(s["progress_pct"]) + "%",
			})
		}
		if len(rows) == 0 {
			h.line("  No telemetry samples.")
		} else {
			h.line("")
			h.table([]string{"AT", "STATE", "RPM", "TARGET", "FEED", "TEMP (C)", "TOOL", "PROGRESS"}, rows)
		}
		if alerts := array(m["alerts"]); len(alerts) > 0 {
			var arows [][]string
			for _, item := range alerts {
				al := object(item)
				arows = append(arows, []string{value(al["at"]), value(al["code"]), value(al["severity"]), value(al["action_taken"]), value(al["message"])})
			}
			h.line("\nWatchdog alerts")
			h.table([]string{"AT", "CODE", "SEVERITY", "ACTION", "MESSAGE"}, arows)
		}
	case "telemetry-watchdog":
		h.line("Telemetry watchdog policy")
		h.row("Enabled", m["enabled"])
		h.row("RPM droop (%)", m["rpm_droop_percent"])
		h.row("Min target RPM", m["min_target_rpm"])
		h.row("Consecutive samples", m["consecutive_samples"])
		h.row("Max spindle temp (C)", m["max_spindle_temp_c"])
		h.row("Action", m["action"])
		if m["updated_at"] != nil && m["updated_at"] != "" {
			h.row("Updated", m["updated_at"])
		}
	case "telemetry-recordings":
		h.line("Flight recordings")
		var rows [][]string
		for _, item := range array(v) {
			rec := object(item)
			rows = append(rows, []string{
				value(rec["job_id"]),
				value(rec["job_name"]),
				value(rec["sample_count"]),
				value(rec["peak_rpm"]),
				value(rec["peak_temp_c"]),
				strconv.Itoa(len(array(rec["alerts"]))),
				value(rec["started_at"]),
			})
		}
		if len(rows) == 0 {
			h.line("  No flight recordings.")
		} else {
			h.table([]string{"JOB ID", "JOB NAME", "SAMPLES", "PEAK RPM", "PEAK TEMP (C)", "ALERTS", "STARTED"}, rows)
		}
	case "telemetry-recording":
		h.line("Flight recording · %s", value(m["job_id"]))
		h.row("Job name", m["job_name"])
		h.row("Started", m["started_at"])
		h.row("Ended", m["ended_at"])
		h.row("Sample count", m["sample_count"])
		h.row("Peak RPM", m["peak_rpm"])
		h.row("Min RPM under load", m["min_rpm_under_load"])
		h.row("Peak temp (C)", m["peak_temp_c"])
		h.row("Alerts", strconv.Itoa(len(array(m["alerts"]))))
		if alerts := array(m["alerts"]); len(alerts) > 0 {
			var arows [][]string
			for _, item := range alerts {
				al := object(item)
				arows = append(arows, []string{value(al["at"]), value(al["code"]), value(al["severity"]), value(al["action_taken"]), value(al["message"])})
			}
			h.line("\nWatchdog alerts")
			h.table([]string{"AT", "CODE", "SEVERITY", "ACTION", "MESSAGE"}, arows)
		}
	case "simulate-cut":
		h.line("Cut simulation · %s", value(m["material"]))
		h.row("SHA-256", m["sha256"])
		h.row("Resolution (mm)", m["resolution_mm"])
		if g := object(m["grid"]); len(g) > 0 {
			h.row("Grid cells", value(g["nx"])+" x "+value(g["ny"]))
		}
		h.row("Initial volume (mm³)", m["initial_volume_mm3"])
		h.row("Removed volume (mm³)", m["removed_volume_mm3"])
		h.row("Removed (%)", m["removed_percent"])
		h.row("Peak MRR (mm³/s)", m["peak_mrr_mm3_per_sec"])
		h.row("Peak depth (mm)", m["peak_depth_mm"])
		h.row("Peak chip load (mm)", m["peak_chip_load_mm"])
		h.row("Estimated seconds", m["estimated_seconds"])
		if snaps := array(m["snapshots"]); len(snaps) > 0 {
			h.row("Snapshots", strconv.Itoa(len(snaps)))
		}
		if cad := object(m["cad_diff"]); len(cad) > 0 {
			h.line("\nCAD comparison")
			h.row("Tolerance (mm)", cad["tolerance_mm"])
			h.row("Evaluated cells", cad["evaluated_cells"])
			h.row("In tolerance (%)", cad["in_tolerance_percent"])
			h.row("Gouge cells", cad["gouge_cells"])
			h.row("Max gouge (mm)", cad["max_gouge_mm"])
			h.row("Uncut cells", cad["uncut_cells"])
			h.row("Max uncut (mm)", cad["max_uncut_mm"])
		}
		if warnings := array(m["warnings"]); len(warnings) == 0 {
			h.line("\nNo physics warnings.")
		} else {
			h.line("\nPhysics warnings")
			for _, item := range warnings {
				w := object(item)
				h.line("  Line %s · [%s] %s: %s", value(w["line"]), value(w["severity"]), value(w["code"]), value(w["message"]))
			}
			if m["warnings_truncated"] == true {
				h.line("  Additional warnings were omitted after the 2,000-warning limit.")
			}
		}
	case "metrology-calibration", "metrology-calibrate":
		h.line("Probe calibration")
		h.row("Reference", m["reference_kind"])
		h.row("Calibrated ball (mm)", m["calibrated_ball_diameter_mm"])
		h.row("Effective ball X (mm)", m["effective_ball_x_mm"])
		h.row("Effective ball Y (mm)", m["effective_ball_y_mm"])
		h.row("X runout offset (mm)", m["x_runout_offset_mm"])
		h.row("Y runout offset (mm)", m["y_runout_offset_mm"])
		h.row("Measured span X (mm)", m["measured_span_x_mm"])
		h.row("Measured span Y (mm)", m["measured_span_y_mm"])
		h.row("Calibrated at", m["calibrated_at"])
		h.notes("Notes", m["notes"])
	case "metrology-stock-angle":
		h.line("Stock angle measurement · %s", value(m["wcs"]))
		h.row("Edge", m["edge"])
		h.row("Angle (deg)", m["angle_degrees"])
		h.row("Point 1 machine (mm)", m["point1_machine_mm"])
		h.row("Point 2 machine (mm)", m["point2_machine_mm"])
		h.row("Rotation applied", m["applied"])
		if m["rotation_command"] != nil && m["rotation_command"] != "" {
			h.row("Rotation command", m["rotation_command"])
		}
		if m["note"] != nil && m["note"] != "" {
			h.row("Note", m["note"])
		}
		h.row("Measured at", m["measured_at"])
	case "metrology-fai-list":
		h.line("First-article inspection reports")
		var rows [][]string
		for _, item := range array(v) {
			r := object(item)
			rows = append(rows, []string{
				value(r["id"]),
				value(r["name"]),
				value(r["part_number"]),
				value(r["passed"]),
				value(r["pass_count"]),
				value(r["fail_count"]),
				value(r["completed_at"]),
			})
		}
		if len(rows) == 0 {
			h.line("  No FAI reports.")
		} else {
			h.table([]string{"ID", "NAME", "PART", "PASSED", "PASS", "FAIL", "COMPLETED"}, rows)
		}
	case "metrology-fai-show", "metrology-fai-run":
		verdict := "FAILED"
		if m["passed"] == true {
			verdict = "PASSED"
		}
		h.line("FAI report %s · %s", value(m["name"]), verdict)
		h.row("ID", m["id"])
		if m["part_number"] != nil && m["part_number"] != "" {
			h.row("Part number", m["part_number"])
		}
		if m["setup_sheet_id"] != nil && m["setup_sheet_id"] != "" {
			h.row("Setup sheet", m["setup_sheet_id"])
		}
		if m["job_id"] != nil && m["job_id"] != "" {
			h.row("Job ID", m["job_id"])
		}
		h.row("Pass / Fail", value(m["pass_count"])+" / "+value(m["fail_count"]))
		h.row("Completed", m["completed_at"])
		var rows [][]string
		for _, item := range array(m["features"]) {
			ft := object(item)
			rows = append(rows, []string{
				value(ft["id"]),
				value(ft["name"]),
				value(ft["kind"]),
				value(ft["nominal_mm"]),
				value(ft["measured_mm"]),
				value(ft["deviation_mm"]),
				value(ft["pass"]),
				value(ft["suggested_radial_comp_mm"]),
			})
		}
		if len(rows) > 0 {
			h.line("\nFeatures")
			h.table([]string{"ID", "NAME", "KIND", "NOMINAL", "MEASURED", "DEV (mm)", "PASS", "RADIAL COMP"}, rows)
		}
	case "metrology-surface-map-list":
		h.line("Surface maps")
		var rows [][]string
		for _, item := range array(v) {
			g := object(item)
			rows = append(rows, []string{
				value(g["id"]),
				value(g["wcs"]),
				value(g["nx"]) + "x" + value(g["ny"]),
				value(g["width_x_mm"]) + "x" + value(g["height_y_mm"]),
				value(g["min_z_mm"]),
				value(g["max_z_mm"]),
				value(g["range_z_mm"]),
				value(g["created_at"]),
			})
		}
		if len(rows) == 0 {
			h.line("  No surface maps.")
		} else {
			h.table([]string{"ID", "WCS", "GRID", "SIZE (mm)", "MIN Z", "MAX Z", "RANGE Z", "CREATED"}, rows)
		}
	case "metrology-surface-map-show":
		h.line("Surface map %s", value(m["id"]))
		h.row("WCS", m["wcs"])
		h.row("Origin XY (mm)", value(m["origin_x_mm"])+", "+value(m["origin_y_mm"]))
		h.row("Size XY (mm)", value(m["width_x_mm"])+" x "+value(m["height_y_mm"]))
		h.row("Grid", value(m["nx"])+" x "+value(m["ny"]))
		h.row("Reference Z (mm)", m["reference_z_mm"])
		h.row("Min Z (mm)", m["min_z_mm"])
		h.row("Max Z (mm)", m["max_z_mm"])
		h.row("Range Z (mm)", m["range_z_mm"])
		h.row("Created", m["created_at"])
	case "metrology-surface-map-review":
		spec := object(m["spec"])
		h.line("Surface map review · %s", value(spec["wcs"]))
		h.row("Review ID", m["id"])
		h.row("Grid", value(spec["nx"])+" x "+value(spec["ny"]))
		h.row("Total points", m["total_points"])
		h.row("Estimated seconds", m["estimated_duration_sec"])
		h.row("Active tool", m["active_tool"])
		h.row("TLO (mm)", m["tlo_mm"])
		h.row("Expires", m["expires_at"])
	case "metrology-surface-map-run":
		if m["result"] != nil {
			h.line("Surface map run · %s", value(m["state"]))
			h.row("Record ID", m["id"])
			g := object(m["result"])
			if len(g) > 0 {
				h.row("Surface map ID", g["id"])
				h.row("WCS", g["wcs"])
				h.row("Grid", value(g["nx"])+" x "+value(g["ny"]))
				h.row("Min / Max Z (mm)", value(g["min_z_mm"])+" / "+value(g["max_z_mm"]))
				h.row("Range Z (mm)", g["range_z_mm"])
			}
			if m["error"] != nil && m["error"] != "" {
				h.row("Error", m["error"])
			}
		} else {
			h.line("Surface map %s", value(m["id"]))
			h.row("WCS", m["wcs"])
			h.row("Grid", value(m["nx"])+" x "+value(m["ny"]))
			h.row("Range Z (mm)", m["range_z_mm"])
		}
	case "metrology-surface-map-warp":
		rep := object(m["report"])
		h.line("Surface map G-code warp")
		h.row("Original lines", rep["original_lines"])
		h.row("Output lines", rep["output_lines"])
		h.row("Subdivided moves", rep["subdivided_moves"])
		h.row("Warped points", rep["warped_points"])
		h.row("Min Z offset (mm)", rep["min_offset_mm"])
		h.row("Max Z offset (mm)", rep["max_offset_mm"])
		h.notes("Notes", rep["notes"])
	case "restart-plan":
		h.line("Restart plan · line %s of %s", value(m["target_line"]), value(m["total_lines"]))
		h.row("Source SHA-256", m["source_sha256"])
		h.row("Program SHA-256", m["program_sha256"])
		h.row("Clearance Z (mm)", m["clearance_z_mm"])
		h.row("Plunge feed (mm/min)", m["safe_plunge_feed_mm_min"])
		h.row("Resume XYZ (mm)", m["resume_xyz_mm"])
		h.row("Remaining lines", m["remaining_lines"])
		if modal := object(m["modal"]); len(modal) > 0 {
			h.line("\nReconstructed modal state")
			h.row("Units", modal["units"])
			h.row("Distance mode", modal["distance_mode"])
			h.row("Plane", modal["plane"])
			h.row("Coordinate system", modal["coordinate_system"])
			h.row("Motion", modal["motion"])
			h.row("Tool", "T"+value(modal["tool"]))
			h.row("Spindle", value(modal["spindle_state"])+" @ "+value(modal["spindle_rpm"])+" RPM")
			h.row("Feed (mm/min)", modal["feed_mm_min"])
			h.row("EXT on", modal["ext_on"])
		}
		h.notes("Lead-in commands", m["lead_in_commands"])
		h.notes("Warnings", m["warnings"])
	case "camcraft-export":
		h.line("CamCraft bundle exported")
		h.row("Output directory", m["out_dir"])
		h.row("Workspace revision", m["workspace_revision"])
		if m["wcs"] != nil && m["wcs"] != "" {
			h.row("WCS", m["wcs"])
		}
		h.row("Tools", m["tool_count"])
		h.row("Fixture file", m["fixture_filename"])
		h.row("Fixture triangles", m["fixture_triangles"])
		h.row("Fixture bytes", m["fixture_bytes"])
		h.notes("Written files", m["files"])
	case "optimize-feed":
		h.line("Feed rate optimization")
		h.row("Peak force (N)", value(m["original_peak_force_n"])+" -> "+value(m["optimized_peak_force_n"]))
		h.row("Peak deflection (mm)", value(m["original_peak_deflection_mm"])+" -> "+value(m["optimized_peak_deflection_mm"]))
		h.row("Peak power (W)", value(m["original_peak_power_w"])+" -> "+value(m["optimized_peak_power_w"]))
		h.row("Cycle time (s)", value(m["original_seconds"])+" -> "+value(m["optimized_seconds"])+" ("+value(m["time_delta_percent"])+"%)")
		h.row("Modified lines", m["modified_lines"])
		h.row("Slowed moves", m["slowed_lines"])
		h.row("Accelerated moves", m["accelerated_lines"])
		if m["changes_truncated"] == true {
			h.line("  Additional per-line changes were omitted after the 500-entry report limit.")
		}
	case "rotate-gcode":
		rep := object(m["report"])
		h.line("G-code XY rotation")
		h.row("Angle (deg)", rep["angle_degrees"])
		h.row("Origin XY (mm)", rep["origin_xy_mm"])
		h.row("Rotated moves", rep["rotated_moves"])
		h.row("Rotated arcs", rep["rotated_arcs"])
		h.row("Skipped G53 moves", rep["skipped_machine_moves"])
		h.notes("Notes", rep["notes"])
	case "simulate-op2":
		op1 := object(m["op1"])
		flipped := object(m["flipped"])
		op2 := object(m["op2"])
		op2Cut := object(op2["op2_cut"])
		finalStock := object(op2["final_stock"])
		flipAxis := flipped["flipped_axis"]
		if flipAxis == nil || flipAxis == "" {
			flipAxis = finalStock["flipped_axis"]
		}
		h.line("Two-sided Op 1 / Op 2 simulation")
		if op1["material"] != nil && op1["material"] != "" {
			h.row("Material", op1["material"])
		}
		h.row("Op 1 removed (mm³)", op1["removed_volume_mm3"])
		if op1["removed_percent"] != nil {
			h.row("Op 1 removed (%)", op1["removed_percent"])
		}
		h.row("Flip axis", flipAxis)
		if op2["removed_op2_volume_mm3"] != nil {
			h.row("Op 2 removed (mm³)", op2["removed_op2_volume_mm3"])
		} else {
			h.row("Op 2 removed (mm³)", op2Cut["removed_volume_mm3"])
		}
		h.row("Remaining volume (mm³)", op2["remaining_part_volume_mm3"])
		h.row("Remaining cells", op2["remaining_part_cells"])
		h.row("Breakthrough cells", op2["through_cut_cells"])
		h.row("Thickness min/max (mm)", value(op2["min_part_thickness_mm"])+" / "+value(op2["max_part_thickness_mm"]))
		var carrierWarnings []any
		if num, ok := op2["through_cut_cells"].(json.Number); ok {
			if n, err := num.Int64(); err == nil && n > 0 {
				carrierWarnings = append(carrierWarnings, fmt.Sprintf("Op 2 cuts through Op 1 cavities in %d cells; verify carrier hat, tabs, or soft-jaw support before release.", n))
				if remNum, ok := op2["remaining_part_cells"].(json.Number); ok {
					if r, err := remNum.Int64(); err == nil && r == 0 {
						carrierWarnings = append(carrierWarnings, "All stock columns were cut through (0 remaining part cells).")
					}
				}
			}
		}
		for _, w := range array(m["warnings"]) {
			carrierWarnings = append(carrierWarnings, w)
		}
		if len(carrierWarnings) > 0 {
			h.notes("Carrier-hat and breakthrough warnings", carrierWarnings)
		}
		if warnings := array(op2Cut["warnings"]); len(warnings) > 0 {
			h.line("\nOp 2 physics warnings")
			for _, item := range warnings {
				w := object(item)
				h.line("  Line %s · [%s] %s: %s", value(w["line"]), value(w["severity"]), value(w["code"]), value(w["message"]))
			}
		}
	case "vision-list":
		h.line("Visual checkpoints")
		var rows [][]string
		for _, item := range array(v) {
			cp := object(item)
			rows = append(rows, []string{
				value(cp["id"]),
				value(cp["stage"]),
				value(cp["job_id"]),
				value(cp["machine_state"]),
				value(cp["bytes"]),
				value(cp["captured_at"]),
				value(cp["notes"]),
			})
		}
		if len(rows) == 0 {
			h.line("  No visual checkpoints.")
		} else {
			h.table([]string{"ID", "STAGE", "JOB", "STATE", "BYTES", "CAPTURED", "NOTES"}, rows)
		}
	case "vision-capture":
		h.line("Visual checkpoint %s · %s", value(m["id"]), value(m["stage"]))
		if m["job_id"] != nil && m["job_id"] != "" {
			h.row("Job ID", m["job_id"])
		}
		h.row("Captured", m["captured_at"])
		h.row("Content type", m["content_type"])
		h.row("Bytes", m["bytes"])
		h.row("SHA-256", m["sha256"])
		if m["machine_state"] != nil && m["machine_state"] != "" {
			h.row("Machine state", m["machine_state"])
		}
		if m["active_tool"] != nil {
			h.row("Active tool", "T"+value(m["active_tool"]))
		}
		if m["notes"] != nil && m["notes"] != "" {
			h.row("Notes", m["notes"])
		}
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
  mcp                 Serve MCP over stdio (daemon proxy or --simulator)
  status              Connection, coordinates, spindle and tool
  readiness           Homing, inputs and reasons motion is unavailable
  tools, tlo          Tool length offsets and probe/setter observations
  tool-check          Compare --tool and optional --tlo expectations
  probe-check         Check --tool and --probe-type without probing movement
  tool-library        list | show | set | delete | import | export (alias: crib)
  autonomy            show | set agent autonomy policy
  approvals           list | show | approve | reject agent action proposals
  setup-sheets        list | show | save | delete | op
  machining           setup | jog | home | clear-alarm | ext | tool | stock | probe | override | mdi | job
  vacuum              status | on | off | policy for EXT SSR dust collector
  telemetry           recent | watchdog | recordings | recording JOB_ID
  simulate-cut FILE   Run 3D dexel material removal simulation and CAD diff
  simulate-op2        Simulate two-sided Op 1 -> flip -> Op 2 material removal
  optimize-feed FILE  Optimize G-code feed rates using cutting physics
  rotate-gcode FILE   Rotate work-coordinate XY moves and G17 arcs
  camcraft            export CamCraft machine, tool library, and fixture STL bundle
  vision              list | capture camera visual checkpoints
  metrology           calibration | calibrate | stock-angle | fai | surface-map
  restart-plan        Build a modal-restored G-code restart plan from a line
  config              backup | list | show | diff
  profile             save | show
  inputs              verify | begin | sample | show
  inspect FILE        Inspect G-code or a Z1 Studio .mks project offline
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
Hardware access is stationary by default; enable live workflows with
serve --profile PATH --live-indication or --live-jobs. Firmware installation
is a separate reset operation.

Examples:
  cncdeck serve --profile PATH/air.json --live-jobs --autonomy propose
  cncdeck mcp --url http://127.0.0.1:8080
  cncdeck status
  cncdeck status --json
  cncdeck approvals list --state pending
  cncdeck inspect part.nc
  cncdeck inspect part.mks --json
  cncdeck inspect --z1 export.nc
  cncdeck inspect --z1-log studio.txt

HTTP listens on 0.0.0.0:8080 by default, without token authentication.
To require a token, use serve --require-api-token and set CNCDECK_API_TOKEN.
Open http://127.0.0.1:8080 locally, or use this computer's LAN address.
Use --listen 127.0.0.1:8080 for a local-only daemon.
Use COMMAND --help for options. Daemon clients accept --url; JSON files and
HTTP API responses keep their structured format regardless of CLI output mode.
`
	if group != "" {
		groups := map[string]string{
			"config":       "backup   Create a private configuration backup\nlist     List backups\nshow ID  Show selected settings\ndiff BEFORE AFTER  Compare selected settings\n",
			"profile":      "save BACKUP_ID  Save the machine profile; --out FILE exports JSON\nshow            Show the profile; --out FILE exports JSON\n",
			"inputs":       "verify INPUT  Guide physical cover/probe/toolsetter/estop checks\nbegin INPUT   Begin a check for separate confirmations\nsample ID     Record the next physical state with --state\nshow ID       Show check progress\n",
			"firmware":     "check       Query pending updates (--source community|official)\ndownload    Download a release into the local cache\ninstall ID  Install a cached release in firmware maintenance mode\noperations  Show installation history\nverify ID   Reinspect an uncertain installation without replay\n",
			"autonomy":     "show         Show current agent autonomy policy\nset          Update policy (--level LEVEL [--max-jog MM] [--allow-feed-override=bool] [--allow-mdi=bool])\n",
			"approvals":    "list         List approval proposals (--state STATE)\nshow ID      Show proposal details\napprove ID   Approve and execute a pending proposal (--by NAME --note TEXT)\nreject ID    Reject a pending proposal (--by NAME --note TEXT)\n",
			"tool-library": "list          List all tool definitions in the library\nshow NUMBER   Show one tool definition (0, 1–99, or 999990)\nset NUMBER    Create or update a tool (--name --kind --diameter --stickout ...)\ndelete NUMBER Delete a cutter from the library (1–99)\nimport FILE   Bulk import tools from Fusion 360 .tools/.json, CamCraft .camtools, CNCdeck JSON, or CSV\nexport        Export tools (--format json|camtools|csv [--out FILE])\n",
			"setup-sheets": "list              List multi-operation setup sheets\nshow ID           Show one setup sheet and its operations\nsave FILE.json    Create or update a setup sheet from JSON\ndelete ID         Delete a setup sheet\nop SHEET OP       Update an operation (--status STATUS [--job ID] [--notes TEXT])\n",
			"machining":    "setup                               Show latest stock, G54, and tool-change setup state\njog --axis X|Y|Z --distance MM --confirm [--key KEY]  Run a machine-coordinate jog\nhome --confirm [--key KEY]          Run the firmware homing cycle\nclear-alarm --confirm [--key KEY]   Unlock the controller after E-stop release\next --on|--off --confirm [--key KEY] Toggle the Carvera EXT output\ntool prepare TOOL --confirm         Start native tool change or length calibration\ntool calibrate TOOL --confirm       Measure active tool length offset\ntool confirm                        Confirm manual tool installation and continue\nstock review --revision N [--y-buffer MM]  Review stock probing plan\nstock probe --review ID --confirm   Run reviewed stock probing sequence\nstock set-origin --measurement ID --confirm  Write and verify G54 origin\nstock replace --revision N          Invalidate stock measurements for new stock\nprobe review FILE.json              Review a general probing routine spec\nprobe run --review ID --confirm     Run a reviewed general probing routine\noverride --feed PCT | --spindle PCT Set live feed (10–200%) or spindle (50–150%) override\nmdi --confirm [--allow-spindle] CMD Execute a single validated G-code line\njob review JOB_ID                   Review a prepared job against live setup\njob start --review ID --confirm [--key KEY] JOB_ID  Start a reviewed job\n",
			"vacuum":       "status                              Show EXT relay state, firmware auto_ext_out, policy, and cooldown\non [--key KEY]                      Turn EXT SSR output on\noff [--key KEY]                     Turn EXT SSR output off\npolicy [--auto-ext=bool] [--cooldown SEC] [--pause-on-tool-change=bool] [--power PCT]  Update EXT vacuum policy\n",
			"telemetry":    "recent [--limit N]                  Show recent telemetry samples, watchdog policy, and alerts\nwatchdog [--enabled=bool] [--droop PCT] [--min-target-rpm RPM] [--samples N] [--max-temp C] [--action alert|feed_drop_50|hold]  Configure spindle watchdog\nrecordings                          List saved per-job flight recordings\nrecording JOB_ID                    Show flight recording summary and alerts for one job\n",
			"metrology":    "calibration                         Show saved 3D probe ball calibration and runout offsets\ncalibrate FILE.json --confirm       Run 3D probe calibration against a ring bore or gauge block\nstock-angle FILE.json --confirm     Probe two points along a stock edge and measure skew angle\nfai list                            List saved first-article inspection (FAI) reports\nfai show ID                         Show one FAI report and feature deviations\nfai run FILE.json --confirm         Run a multi-feature FAI plan\nsurface-map list                    List saved Z auto-level surface maps\nsurface-map show ID                 Show one Z surface map\nsurface-map review FILE.json        Review a Z surface grid probing plan\nsurface-map run REVIEW_ID --confirm Run a reviewed Z surface grid probing plan\nsurface-map warp MAP_ID FILE.nc [--max-segment 2.0] [--out OUT.nc]  Warp G-code Z depths onto a surface map\n",
			"camcraft":     "export --out-dir DIR [--url URL] [--token TOKEN]  Export machine.mch, tools.camtools, fixture STL, and context.json\n",
			"vision":       "list [--job JOB_ID] [--limit N]                   List saved visual checkpoints\ncapture [--stage manual] [--job JOB_ID] [--notes TEXT] [--out FILE]  Capture a camera checkpoint and optionally save its image\n",
		}
		text = "Usage: cncdeck " + group + " SUBCOMMAND [options]\n\n" + groups[group] + "\nUse a subcommand with --help for options. Add --json for scripts.\n"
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
