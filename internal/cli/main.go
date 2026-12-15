package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cncdeck/api"
	"cncdeck/carvera"
	"cncdeck/discovery"
	"cncdeck/internal/appconfig"
	"cncdeck/simulator"
)

// Main runs the CNCdeck command. The legacy carvera entrypoint calls the same code.
func Main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "cncdeck:", err)
		os.Exit(1)
	}
}
func (a *cli) run(args []string) (err error) {
	defer func() { err = helpResult(err) }()
	for len(args) > 0 && (args[0] == "--json" || args[0] == "--json=true" || args[0] == "--json=false") {
		a.JSON = args[0] != "--json=false"
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		return a.help("")
	}
	switch args[0] {
	case "workspace":
		return a.workspaceCommand(args[1:])
	case "inspect":
		return a.inspect(args[1:])
	case "mcp":
		return a.mcpCommand(args[1:])
	case "autonomy":
		return a.autonomyCommand(args[1:])
	case "approvals":
		return a.approvalsCommand(args[1:])
	case "tool-library", "crib":
		return a.toolLibraryCommand(args[1:])
	case "setup-sheets":
		return a.setupSheetsCommand(args[1:])
	case "machining":
		return a.machiningCommand(args[1:])
	case "vacuum":
		return a.vacuumCommand(args[1:])
	case "telemetry":
		return a.telemetryCommand(args[1:])
	case "simulate-cut":
		return a.simulateCutCommand(args[1:])
	case "metrology":
		return a.metrologyCommand(args[1:])
	case "restart-plan":
		return a.restartPlanCommand(args[1:])
	case "camcraft":
		return a.camcraftCommand(args[1:])
	case "optimize-feed":
		return a.optimizeFeedCommand(args[1:])
	case "rotate-gcode":
		return a.rotateGCodeCommand(args[1:])
	case "simulate-op2":
		return a.simulateOp2Command(args[1:])
	case "vision":
		return a.visionCommand(args[1:])
	case "inputs", "config", "profile", "firmware":
		if len(args) < 2 || args[1] == "--help" || args[1] == "-h" {
			return a.help(args[0])
		}
		if args[0] == "inputs" && args[1] == "verify" {
			return a.inputWizard(args[2:], os.Stdin, a.Err)
		}
		return a.client(args[0]+"-"+args[1], args[2:])
	case "serve":
		return a.serve(args[1:])
	case "demo":
		return a.demo(args[1:])
	case "stationary-check":
		return a.stationary(args[1:])
	case "discover":
		return a.discover(args[1:])
	default:
		return a.client(args[0], args[1:])
	}
}
func (a *cli) discover(args []string) error {
	flags := a.flags("discover")
	duration := flags.Duration("duration", 5*time.Second, "passive listening duration (maximum 1m)")
	bind := flags.String("listen", "0.0.0.0:3333", "local UDP listen address")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	machines, err := discovery.Listen(ctx, *bind, *duration)
	if err != nil {
		return err
	}
	return a.print("discover", map[string]any{"method": "passive UDP advertisements", "packets_sent": 0, "machines": machines})
}
func (a *cli) serve(args []string) error {
	flags := a.flags("serve")
	target := flags.String("target", "", "machine host:port; omit for embedded simulator")
	profileFile := flags.String("profile", "", "saved machine profile; checks identity and firmware on connection")
	configDirectory := flags.String("config-directory", appconfig.DataPath("configuration"), "private configuration backup directory")
	modelDirectory := flags.String("model-directory", "", "local vendor/imported CAD cache; defaults beside the state database")
	wireProtocol := flags.String("protocol", "framed", "framed or legacy wire protocol")
	indicate := flags.Bool("live-indication", false, "allow reviewed fixed-jaw sweeps on the saved Air profile")
	storage := flags.Bool("storage", false, "allow stationary file operations in the dedicated directory")
	liveJobs := flags.Bool("live-jobs", false, "allow stock probing, tool preparation and reviewed job starts on the saved Air profile")
	firmwareUpdates := flags.Bool("firmware-updates", false, "enable firmware installation and reset; startup may move axes")
	firmwareDirectory := flags.String("firmware-directory", appconfig.DataPath("firmware"), "firmware cache and private configuration backup directory")
	disableWeb := flags.Bool("disable-web-ui", false, "serve only the HTTP API")
	requireToken := flags.Bool("require-api-token", false, "require CNCDECK_API_TOKEN for API and web access")
	listen := flags.String("listen", "0.0.0.0:8080", "HTTP listen address (all interfaces by default)")
	db := flags.String("db", appconfig.DataPath("state.db"), "SQLite state file")
	directory := flags.String("directory", "/sd/headless-tests", "dedicated storage directory")
	autonomy := flags.String("autonomy", "", "initial agent autonomy level: observe, propose, supervised_probe, supervised_run, autonomous, autonomous_sim")
	cameraURL := flags.String("camera-url", "", "optional shop camera source (http(s):// snapshot URL, avfoundation:0, v4l2:/dev/video0, or sim://)")
	audioInput := flags.String("audio-input", "", "optional daemon audio input for acoustic chatter FFT (e.g. sim://, avfoundation::0, alsa:default, pulse:default, or file:/path/to.wav)")
	audioAutoStart := flags.Bool("audio-autostart", false, "start daemon acoustic chatter audio capture automatically on startup")
	allowOffline := flags.Bool("allow-offline", true, "start HTTP/UI and local storage even when the machine is powered off, and auto-connect when it powers on")
	simProfile := flags.String("sim-profile", "fast", "embedded simulator fidelity profile: fast or carvera-air")
	simTimeScale := flags.Float64("sim-time-scale", 20.0, "embedded simulator physics and delay time scale (e.g. 1.0 real-time, 20.0 fast)")
	simReplay := flags.String("sim-replay", "", "optional path to a saved FlightRecording JSON file to replay through the embedded simulator")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	normalizedSimProfile := strings.ToLower(strings.TrimSpace(*simProfile))
	switch normalizedSimProfile {
	case "", "fast", "carvera-air", "carvera-air-2.2.0c":
	default:
		return fmt.Errorf("--sim-profile must be fast or carvera-air (got %q)", *simProfile)
	}
	if math.IsNaN(*simTimeScale) || math.IsInf(*simTimeScale, 0) || *simTimeScale <= 0 {
		return errors.New("--sim-time-scale must be a positive number")
	}
	var validatedCameraURL string
	if trimmedCam := strings.TrimSpace(*cameraURL); strings.HasPrefix(trimmedCam, "sim://") {
		validatedCameraURL = trimmedCam
	} else {
		var camErr error
		validatedCameraURL, camErr = validateCameraURL(*cameraURL)
		if camErr != nil {
			return camErr
		}
	}
	var saved carvera.MachineProfile
	if *profileFile != "" {
		conflict := false
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "target" || f.Name == "protocol" {
				conflict = true
			}
		})
		if conflict {
			return errors.New("--profile cannot be combined with --target or --protocol")
		}
		b, e := os.ReadFile(*profileFile)
		if e != nil {
			return e
		}
		if e = json.Unmarshal(b, &saved); e != nil {
			return e
		}
		if saved.Target == "" || saved.Model == "" || saved.Firmware == "" || (saved.Protocol != "legacy" && saved.Protocol != "framed") {
			return errors.New("incomplete machine profile")
		}
		*target, *wireProtocol = saved.Target, saved.Protocol
		if saved.Target == "simulator" {
			*target = ""
		}
	}
	var token string
	if *requireToken {
		token = appconfig.APIToken()
		if token == "" {
			return errors.New("--require-api-token requires CNCDECK_API_TOKEN")
		}
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	cap := carvera.ReadOnly
	if *storage {
		cap = carvera.Storage
	}
	if *firmwareUpdates {
		cap = carvera.FirmwareMaintenance
	}
	if *indicate {
		if *profileFile == "" || *target == "" || *storage || *firmwareUpdates {
			return errors.New("--live-indication requires a hardware --profile and exclusive indication access")
		}
		cap = carvera.JawIndication
	}
	if *liveJobs {
		if *profileFile == "" || *target == "" || *storage || *firmwareUpdates {
			return errors.New("--live-jobs requires a hardware --profile and exclusive machining access")
		}
		cap = carvera.Machining
	}
	if a.JSON {
		slog.SetDefault(slog.New(slog.NewJSONHandler(a.Err, nil)))
	}
	var simFaults simulator.Faults
	if *target == "" {
		if normalizedSimProfile == "carvera-air" || normalizedSimProfile == "carvera-air-2.2.0c" {
			simFaults = simulator.CarveraAir220cFaults(*simTimeScale)
		} else {
			surfaceZ := -16.0
			simFaults.ProbeTargets = &simulator.ProbeTargets{
				BallRadius:    1.0,
				SurfaceZ:      &surfaceZ,
				SurfaceSlopeX: 0.0025,
				SurfaceSlopeY: -0.0035,
				SurfaceRef:    [2]float64{-120.0, -90.0},
			}
		}
	}
	c, err := carvera.Open(ctx, carvera.Config{ModelDirectory: *modelDirectory, ExpectedModel: saved.Model, ExpectedFirmware: saved.Firmware, ConfigurationDirectory: *configDirectory, FirmwareDirectory: *firmwareDirectory, Target: *target, Capability: cap, Database: *db, Directory: *directory, Protocol: *wireProtocol, AutonomyLevel: carvera.AutonomyLevel(*autonomy), AudioInput: *audioInput, AudioAutoStart: *audioAutoStart, CameraSource: validatedCameraURL, AllowOffline: *allowOffline, SimulatorFaults: simFaults})
	if err != nil {
		return err
	}
	defer c.Close()
	if sim := c.Simulator(); sim != nil {
		c.AttachSimulator(sim)
		if replayPath := strings.TrimSpace(*simReplay); replayPath != "" {
			raw, readErr := os.ReadFile(replayPath)
			if readErr != nil {
				return fmt.Errorf("--sim-replay: %w", readErr)
			}
			var rec carvera.FlightRecording
			if unmarshalErr := json.Unmarshal(raw, &rec); unmarshalErr != nil {
				return fmt.Errorf("--sim-replay: invalid FlightRecording JSON: %w", unmarshalErr)
			}
			replaySpeed := 1.0
			flags.Visit(func(f *flag.Flag) {
				if f.Name == "sim-time-scale" {
					replaySpeed = *simTimeScale
				}
			})
			if startErr := sim.StartReplay(carvera.FlightRecordingToReplay(rec, nil), replaySpeed); startErr != nil {
				return fmt.Errorf("--sim-replay: %w", startErr)
			}
		}
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	var allowedHosts []string
	if ip != nil && ip.IsLoopback() {
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		for _, hostname := range []string{"localhost", "127.0.0.1", "::1"} {
			allowedHosts = append(allowedHosts, net.JoinHostPort(hostname, port))
		}
	}
	s := &http.Server{Addr: *listen, Handler: (api.Server{Machine: c, Token: token, DisableWeb: *disableWeb, CameraSnapshotURL: validatedCameraURL, AllowedHosts: allowedHosts}).Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	st := c.Status()
	if a.JSON {
		slog.Info("controller listening", "http", listener.Addr().String(), "target", st.Target, "capability", st.Capability, "connected", st.Connected, "allow_offline", *allowOffline, "fixed_jaw_indication_enabled", cap == carvera.JawIndication)
	} else {
		connState := "connected"
		if !st.Connected {
			connState = "offline (waiting for machine)"
		}
		fmt.Fprintf(a.Err, "CNCdeck listening at http://%s\nMachine: %s · %s · %s\n", listener.Addr(), st.Target, st.Capability, connState)
		if !*disableWeb {
			fmt.Fprintf(a.Err, "Web interface: http://%s\n", listener.Addr())
		}
	}
	stopped := make(chan struct{})
	go func() {
		<-ctx.Done()
		shutdown, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = s.Shutdown(shutdown)
		_ = s.Close()
		close(stopped)
	}()
	err = s.Serve(listener)
	cancel()
	<-stopped
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func (app *cli) client(command string, args []string) error {
	flags := app.flags(command)
	base := flags.String("url", "http://127.0.0.1:8080", "daemon URL")
	key := flags.String("key", "", "idempotency key for asynchronous operations")
	out := flags.String("out", "", "download output path")
	source := flags.String("source", "community", "firmware release source: community or official")
	version := flags.String("version", "", "stable firmware version; omit for latest")
	expectedVersion := flags.String("from-version", "", "expected installed firmware version")
	afterProtocol := flags.String("after-protocol", "", "wire protocol after firmware reset: legacy or framed")
	expectedTool := flags.Int("tool", -1, "expected active tool for tool/probe checks; does not select a tool")
	expectedTLO := flags.String("tlo", "", "expected active TLO in millimeters; does not change it")
	tolerance := flags.Float64("tolerance", 0.002, "TLO comparison tolerance in millimeters")
	probeType := flags.String("probe-type", "", "wired-touchplate or wireless-probe")
	inputState := flags.String("state", "", "operator-observed physical state for input sample")
	allowStartupMotion := flags.Bool("allow-startup-motion", false, "acknowledge that firmware reset can home axes or run startup G-code")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	a := flags.Args()
	one := func() (string, error) {
		if len(a) != 1 {
			return "", errors.New("exactly one positional argument is required")
		}
		return a[0], nil
	}
	method, endpoint := http.MethodGet, "/"+command
	var body []byte
	switch command {
	case "tools", "tlo":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		endpoint = "/tools"
	case "tool-check", "probe-check":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		q := carvera.ToolCheckSpec{Tolerance: *tolerance, ProbeType: *probeType}
		if *expectedTool < -1 {
			return errors.New("expected tool must be 0–999999")
		}
		if *expectedTool >= 0 {
			q.ExpectedTool = expectedTool
		}
		if *expectedTLO != "" {
			v, e := strconv.ParseFloat(*expectedTLO, 64)
			if e != nil {
				return e
			}
			q.ExpectedTLO = &v
		}
		method, endpoint = http.MethodPost, "/tools/check"
		if command == "probe-check" {
			endpoint = "/probes/check"
		}
		var err error
		body, err = json.Marshal(q)
		if err != nil {
			return err
		}
	case "config-backup", "config-list", "profile-show":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		endpoint = "/configuration"
		if command == "config-backup" {
			method = http.MethodPost
		}
		if command == "profile-show" {
			endpoint = "/profile"
		}
	case "config-show":
		id, e := one()
		if e != nil {
			return e
		}
		endpoint = "/configuration/" + url.PathEscape(id)
	case "config-diff":
		if len(a) != 2 {
			return errors.New("config diff requires BEFORE_ID AFTER_ID")
		}
		endpoint = "/configuration/diff?before=" + url.QueryEscape(a[0]) + "&after=" + url.QueryEscape(a[1])
	case "profile-save":
		id, e := one()
		if e != nil {
			return e
		}
		method, endpoint = http.MethodPost, "/profile"
		body, _ = json.Marshal(map[string]string{"configuration_id": id})
	case "inputs-begin":
		input, e := one()
		if e != nil {
			return e
		}
		method, endpoint = http.MethodPost, "/input-checks"
		body, _ = json.Marshal(map[string]string{"input": input})
	case "inputs-show", "inputs-sample":
		id, e := one()
		if e != nil {
			return e
		}
		endpoint = "/input-checks/" + url.PathEscape(id)
		if command == "inputs-sample" {
			method = http.MethodPost
			endpoint += "/samples"
			body, _ = json.Marshal(map[string]string{"state": *inputState})
		}
	case "preflight":
		name, e := one()
		if e != nil {
			return e
		}
		body, e = readProgram(name)
		if e != nil {
			return e
		}
		method, endpoint = http.MethodPost, "/gcode/preflight"
	case "firmware-check", "firmware-operations":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		endpoint = "/firmware/updates?source=" + url.QueryEscape(*source)
		if command == "firmware-operations" {
			endpoint = "/firmware/operations"
		}
	case "firmware-download":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		method, endpoint = http.MethodPost, "/firmware/downloads"
		body, _ = json.Marshal(map[string]string{"source": *source, "version": *version})
	case "firmware-install":
		id, e := one()
		if e != nil {
			return e
		}
		method, endpoint = http.MethodPost, "/firmware/installations"
		body, _ = json.Marshal(carvera.FirmwareInstall{Artifact: id, ExpectedVersion: *expectedVersion, AfterProtocol: *afterProtocol, AllowStartupMotion: *allowStartupMotion})
	case "firmware-verify":
		id, e := one()
		if e != nil {
			return e
		}
		method, endpoint = http.MethodPost, "/firmware/installations/"+url.PathEscape(id)+"/verify"
	case "status":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		endpoint = "/status?refresh=true"
	case "identity", "diagnostic", "events", "files", "jobs", "readiness":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
	case "job", "operation":
		id, e := one()
		if e != nil {
			return e
		}
		endpoint = "/" + command + "s/" + url.PathEscape(id)
	case "upload", "prepare":
		name, e := one()
		if e != nil {
			return e
		}
		body, e = os.ReadFile(name)
		if e != nil {
			return e
		}
		method = http.MethodPost
		endpoint = "/files?name=" + url.QueryEscape(filepath.Base(name))
		if command == "prepare" {
			endpoint = "/jobs?name=" + url.QueryEscape(filepath.Base(name))
		}
	case "download", "delete":
		name, e := one()
		if e != nil {
			return e
		}
		endpoint = "/files/content?path=" + url.QueryEscape(name)
		if command == "delete" {
			method = http.MethodDelete
			endpoint = "/files?path=" + url.QueryEscape(name)
		} else if *out == "" {
			return errors.New("download requires --out before the remote path")
		}
	case "start", "pause", "resume", "cancel":
		id, e := one()
		if e != nil {
			return e
		}
		method = http.MethodPost
		endpoint = "/jobs/" + url.PathEscape(id) + "/" + command
	case "hold", "feed-resume", "halt":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		action := command
		if command == "feed-resume" {
			action = "resume"
		}
		method = http.MethodPost
		endpoint = "/control/" + action
	case "command":
		cmd, e := one()
		if e != nil {
			return e
		}
		method = http.MethodPost
		endpoint = "/commands"
		body, _ = json.Marshal(map[string]string{"command": cmd})
	case "arm", "home", "home-plan":
		if len(a) != 0 {
			return errors.New("unexpected arguments")
		}
		endpoint = "/motion/" + command
		method = http.MethodPost
		if command == "home-plan" {
			endpoint = "/motion/home/plan"
			method = http.MethodGet
		}
	case "probe", "probe-plan", "move", "move-plan":
		name, e := one()
		if e != nil {
			return e
		}
		body, e = os.ReadFile(name)
		if e != nil {
			return e
		}
		method = http.MethodPost
		endpoint = "/probes"
		if command == "probe-plan" {
			endpoint += "/plan"
		}
		if command == "move" {
			endpoint = "/motion/move"
		}
		if command == "move-plan" {
			endpoint = "/motion/move/plan"
		}
	default:
		return fmt.Errorf("unknown command %q", command)
	}
	req, err := http.NewRequest(method, strings.TrimRight(*base, "/")+endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Idempotency-Key", *key)
	req.Header.Set("Content-Type", "application/json")
	if token := appconfig.APIToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	httpClient := &http.Client{Timeout: 3 * time.Minute}
	if command == "events" {
		httpClient.Timeout = 0
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return connectionError(*base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		return apiError(resp.StatusCode, b)
	}
	if (command == "profile-save" || command == "profile-show") && *out != "" {
		b, e := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
		if e != nil {
			return e
		}
		f, e := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, e = f.Write(b)
		e = errors.Join(e, f.Close())
		if e != nil {
			return e
		}
		if e = app.printBytes(command, b); e != nil {
			return e
		}
		if !app.JSON {
			_, e = fmt.Fprintln(app.Out, "\nSaved JSON profile to", *out)
		}
		return e
	}
	if command == "download" {
		f, e := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		n, e := io.Copy(f, resp.Body)
		closeErr := f.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		return app.print("download", map[string]any{"saved_to": *out, "bytes": n})
	}
	if command == "events" {
		return app.streamEvents(resp.Body)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return err
	}
	return app.printBytes(command, b)
}
func waitRecord(ctx context.Context, c *carvera.Controller, id string, states ...string) (carvera.Record, error) {
	for {
		r, e := c.Record(id)
		if e != nil {
			return r, e
		}
		for _, s := range states {
			if r.State == s {
				return r, nil
			}
		}
		if r.State == "failed" || r.State == "unknown" {
			return r, fmt.Errorf("%s: %s", r.State, r.Error)
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
func (a *cli) demo(args []string) error {
	flags := a.flags("demo")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("demo accepts no target; it always owns a simulator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, e := carvera.Open(ctx, carvera.Config{SimulatorFaults: simulator.Faults{JobDuration: time.Second}})
	if e != nil {
		return e
	}
	defer c.Close()
	op, e := c.Prepare(ctx, "demo.nc", []byte("G21\nG90\nG1 X1 F100\n"), "demo-prepare")
	if e != nil {
		return e
	}
	if _, e = waitRecord(ctx, c, op.ID, "completed"); e != nil {
		return e
	}
	start, e := c.StartJob(ctx, op.JobID, "demo-start")
	if e != nil {
		return e
	}
	if _, e = waitRecord(ctx, c, op.JobID, "running"); e != nil {
		return e
	}
	if _, e = c.JobAction(ctx, op.JobID, "pause"); e != nil {
		return e
	}
	if _, e = c.JobAction(ctx, op.JobID, "resume"); e != nil {
		return e
	}
	if _, e = waitRecord(ctx, c, start.ID, "completed"); e != nil {
		return e
	}
	probe, e := c.Probe(ctx, carvera.ProbeSpec{Axis: "Z", Direction: -1, Travel: 10, Feed: 60, Retract: 2, Units: "mm", CoordinateFrame: "G54", Tool: "wired-touchplate"}, "demo-probe")
	if e != nil {
		return e
	}
	result, e := waitRecord(ctx, c, probe.ID, "completed")
	if e != nil {
		return e
	}
	job, e := c.Record(op.JobID)
	if e != nil {
		return e
	}
	return a.print("demo", map[string]any{"target": "embedded simulator", "job": job, "probe": result})
}
func (a *cli) stationary(args []string) (resultErr error) {
	flags := a.flags("stationary-check")
	target := flags.String("target", "", "required machine host:port")
	wireProtocol := flags.String("protocol", "framed", "framed or legacy wire protocol")
	storageSizes := flags.String("storage-sizes", "76", "comma-separated test file sizes in bytes; requires --storage")
	storage := flags.Bool("storage", false, "also verify a unique non-executed file and delete it")
	out := flags.String("out", appconfig.DataPath("capture-"+time.Now().UTC().Format("20060102T150405Z")), "new capture directory")
	if e := parseFlags(flags, args); e != nil {
		return e
	}
	if *target == "" {
		return errors.New("stationary-check requires --target host:port")
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	sizes, err := parseStorageSizes(*storageSizes)
	if err != nil {
		return err
	}
	if !*storage && *storageSizes != "76" {
		return errors.New("--storage-sizes requires --storage")
	}
	if e := os.MkdirAll(filepath.Dir(*out), 0700); e != nil {
		return e
	}
	if e := os.Mkdir(*out, 0700); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cap := carvera.ReadOnly
	if *storage {
		cap = carvera.Storage
	}
	c, e := carvera.Open(ctx, carvera.Config{Target: *target, Capability: cap, Database: filepath.Join(*out, "state.db"), Protocol: *wireProtocol})
	if e != nil {
		return e
	}
	defer c.Close()
	log, e := os.OpenFile(filepath.Join(*out, "events.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	events, unsubscribe, _ := c.Events.Subscribe(0)
	finished := make(chan error, 1)
	go func() {
		enc := json.NewEncoder(log)
		var err error
		sawEnd := false
		for event := range events {
			if event.Kind == "capture_end" {
				sawEnd = true
			}
			if err == nil {
				err = enc.Encode(event)
			}
		}
		if !sawEnd {
			err = errors.Join(err, errors.New("event capture ended before completion"))
		}
		if closeErr := log.Close(); err == nil {
			err = closeErr
		}
		finished <- err
	}()
	summary := map[string]any{"target": *target, "protocol": *wireProtocol, "capability": cap, "hardware_motion_enabled": false, "at": time.Now().UTC()}
	defer func() {
		c.Events.Publish("capture_end", map[string]bool{"finished": true})
		unsubscribe()
		resultErr = errors.Join(resultErr, <-finished)
		summary["completed"] = resultErr == nil
		if resultErr != nil {
			summary["error"] = resultErr.Error()
		}
		b, err := json.MarshalIndent(summary, "", "  ")
		if err == nil {
			if err = os.WriteFile(filepath.Join(*out, "summary.json"), append(b, '\n'), 0600); err != nil {
				resultErr = errors.Join(resultErr, err)
			}
		}
	}()
	status, e := c.Refresh(ctx)
	if e != nil {
		return e
	}
	summary["before"] = status
	baseline := status
	identity, e := c.Identity(ctx)
	if e != nil {
		return e
	}
	summary["identity"] = identity
	diag, e := c.Diagnostic(ctx)
	if e != nil {
		summary["diagnostic_error"] = e.Error()
	} else {
		summary["diagnostic"] = diag
	}
	if e = c.Reconnect(ctx); e != nil {
		return e
	}
	status, e = c.Refresh(ctx)
	if e != nil {
		return e
	}
	summary["after_reconnect"] = status
	ready, readyErr := c.Readiness(ctx)
	summary["readiness"] = ready
	if readyErr != nil {
		summary["readiness_error"] = readyErr.Error()
	}
	if *storage {
		var tests []map[string]any
		for _, size := range sizes {
			content := storageContent(size)
			file, err := c.Upload(ctx, "stationary-test.txt", content)
			summary["file"] = file
			summary["test_file_deleted"] = false
			if err != nil {
				return fmt.Errorf("storage test failed; owned artifact %s: %w", file.Path, err)
			}
			list, err := c.ListFiles(ctx)
			if err != nil {
				return err
			}
			summary["listing"] = list
			found := false
			for _, entry := range list {
				if entry.Name == filepath.Base(file.Path) && entry.Size == int64(file.Bytes) {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("verified file %s was not listed with its exact name and size", file.Path)
			}
			if e = c.Delete(ctx, file.Path); e != nil {
				return fmt.Errorf("verified file remains at %s: %w", file.Path, e)
			}
			summary["test_file_deleted"] = true
			remaining, err := c.ListFiles(ctx)
			if err != nil {
				return err
			}
			summary["listing_after_delete"] = remaining
			for _, entry := range remaining {
				if entry.Name == filepath.Base(file.Path) {
					return errors.New("test file still appears after deletion")
				}
			}
			finalStatus, err := c.Refresh(ctx)
			if err != nil {
				return err
			}
			summary["after_storage"] = finalStatus
			if err = compareStationary(baseline, finalStatus); err != nil {
				return err
			}
			tests = append(tests, map[string]any{"file": file, "deleted": true, "status": finalStatus})
			summary["storage_tests"] = tests
		}
		summary["storage_tests"] = tests
	}
	summary["completed"] = true
	b, e := json.MarshalIndent(summary, "", "  ")
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(*out, "summary.json"), append(b, '\n'), 0600); e != nil {
		return e
	}
	summary["capture_directory"] = *out
	return a.print("stationary-check", summary)
}

func parseStorageSizes(value string) ([]int, error) {
	parts := strings.Split(value, ",")
	if len(parts) > 10 {
		return nil, errors.New("at most 10 storage test sizes")
	}
	var sizes []int
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 1 || n > carvera.MaxFileBytes {
			return nil, errors.New("storage size must be 1–33554432 bytes")
		}
		sizes = append(sizes, n)
	}
	return sizes, nil
}
func storageContent(size int) []byte {
	line := []byte("CNCdeck stationary storage test.\nThis file must never be executed.\n")
	data := make([]byte, size)
	for offset := 0; offset < size; offset += len(line) {
		copy(data[offset:], line)
	}
	return data
}

func compareStationary(before, after carvera.Status) error {
	if after.Stale || after.Report == nil || before.Report == nil || after.Report.State != "Idle" || len(after.Report.Spindle) == 0 || after.Report.Spindle[0] != 0 {
		return errors.New("machine was not confirmed idle with zero spindle speed after storage check")
	}
	if len(before.Report.Machine) < 3 || !slices.Equal(before.Report.Machine, after.Report.Machine) {
		return errors.New("reported machine coordinates changed during stationary check")
	}
	return nil
}
