package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestMachiningWorkflow(t *testing.T) {
	if os.Getenv("CNCDECK_TEST_BROWSER") == "" {
		t.Skip("set CNCDECK_TEST_BROWSER to run the operator workflow in Chrome")
	}
	tool, target, tlo := 999990, -1, 48.402
	f := simulator.Faults{
		Version: "2.2.0c", JobDuration: 8 * time.Second, TargetTool: &target, ToolNumber: &tool, ToolOffset: &tlo,
		JawStart:   &[3]float64{-2, -2, -3},
		JawFixture: &simulator.JawFixture{TopXY: [2]float64{-98.5191, -96.14}, TopZ: -17, FaceAxis: 0, FaceSign: 1, FaceCenter: -105.478},
		ConfigText: "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
	}
	sim, err := simulator.Start(f)
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 105*time.Second)
	defer cancel()
	c, err := carvera.Open(ctx, carvera.Config{Target: sim.Address(), Capability: carvera.Machining, ExpectedModel: "CA1, 2, 0, 0", ExpectedFirmware: "2.2.0c", Database: t.TempDir() + "/test.db", ConfigurationDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cfg, err := c.BackupConfiguration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.SaveProfile(ctx, cfg.ID); err != nil {
		t.Fatal(err)
	}

	cover, err := c.BeginInputCheck(ctx, "cover")
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"closed", "open", "closed"} {
		f.OpenCover = state == "open"
		sim.SetFaults(f)
		cover, err = c.SampleInput(ctx, cover.ID, state)
		if err != nil {
			t.Fatal(err)
		}
	}
	f.OpenCover = true
	sim.SetFaults(f)

	s := workspace.Default()
	s.Probe.Kind = "xyz"
	s.Stock.Removed = true
	s.Stock.Size = workspace.Vec3{150, 100, 10}
	rotation := 270.0
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181", Rotation: &rotation})
	if err != nil {
		t.Fatal(err)
	}
	s, err = c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"overhead", "find"} {
		p, err := c.ReviewJaw(ctx, s.Revision, "vise-1", mode, 0)
		if err != nil || p.ID == "" {
			t.Fatalf("%s review %+v %v", mode, p.Problems, err)
		}
		r, err := c.RunJawSweep(ctx, p.ID, true)
		if err != nil || r.State != "completed" {
			t.Fatalf("%s: %s %s %v", mode, r.State, r.Error, err)
		}
	}

	j, err = workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	options, err := workspace.SearchJaws(workspace.JawSearch{Setup: j.Setup, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if err != nil || len(options.Candidates) == 0 {
		t.Fatal(options.Problems, err)
	}
	j.Setup.Vises[0].Jaws.Adjustable = options.Candidates[0].Adjustable
	s, err = c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	// A probe already triggered must stop the review before any move.
	f.StockFixture = &simulator.StockFixture{}
	f.ProbeInput = true
	sim.SetFaults(f)
	count := len(sim.Commands())
	if _, err = c.ReviewStock(ctx, s.Revision); err == nil {
		t.Fatal("accepted an active probe input")
	}
	if slices.ContainsFunc(sim.Commands()[count:], machiningCommand) {
		t.Fatal("review sent a machine command")
	}
	f.ProbeInput = false
	sim.SetFaults(f)
	p, err := c.ReviewStock(ctx, s.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.MeasureStock(ctx, p.ID, false); err == nil {
		t.Fatal("unconfirmed stock cycle accepted")
	}
	f.StockFixture = &simulator.StockFixture{
		Min: [2]float64{p.Stations[1][0] + p.Uncertainty + 2 + .12, p.Stations[2][1] + p.YBuffer + 2 - .07},
		Max: [2]float64{p.Stations[0][0] + 40, p.Stations[3][1] - p.YBuffer - 2 - .18},
		Top: p.ExpectedTop + .08,
	}
	sim.SetFaults(f)

	sim.SetPosition([3]float64{p.Stations[0][0], p.Stations[0][1], p.ExpectedTop - p.Radius})
	if _, err = c.ReviewStock(ctx, s.Revision); err == nil || !strings.Contains(err.Error(), "retract may touch stock") {
		t.Fatalf("accepted a retract through the modeled stock: %v", err)
	}
	sim.SetPosition([3]float64{-99.478, -96.140, -8})
	lowered, err := c.ReviewStock(ctx, s.Revision)
	if err != nil || lowered.RaiseToZ == nil || *lowered.RaiseToZ != -3 {
		t.Fatalf("could not review a lift from below clearance: %+v %v", lowered.RaiseToZ, err)
	}
	if _, err = c.MeasureStock(ctx, lowered.ID, false); err == nil {
		t.Fatal("unconfirmed retract accepted")
	}
	if slices.ContainsFunc(sim.Commands()[count:], machiningCommand) {
		t.Fatal("stock review moved the simulator")
	}

	app := (Server{Machine: c}).Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/test/close-cover" {
			closed := f
			closed.OpenCover = false
			sim.SetFaults(closed)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		app.ServeHTTP(w, r)
	}))
	defer server.Close()
	out, err := exec.CommandContext(ctx, "node", "../tests/machining_smoke.cjs", server.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\nwire: %v", out, err, sim.Commands()[count:])
	}
	wire := sim.Commands()[count:]
	firstMove := slices.IndexFunc(wire, machiningCommand)
	if firstMove < 0 || wire[firstMove] != "G53 G1 Z-3.000 F120" {
		t.Fatalf("the cycle did not retract before the first XY move: %v", wire)
	}
	seeks := 0
	for _, command := range wire {
		if strings.HasPrefix(command, "G38.2 ") {
			seeks++
		}
	}
	if seeks != 4 || !slices.Contains(wire, "G38.2 Y-24.000 F30") || slices.Contains(wire, "G38.2 X-8.000 F30") || !slices.Contains(wire, "M6 T3") || !slices.Contains(wire, "M490.2") ||
		!slices.ContainsFunc(wire, func(cmd string) bool { return strings.HasPrefix(cmd, "G10 L2 P1 ") }) ||
		!slices.ContainsFunc(wire, func(cmd string) bool { return strings.HasPrefix(cmd, "play /sd/") }) {
		t.Fatalf("unexpected motion and origin commands: %v", wire)
	}
	for _, cmd := range []string{"$H", "$X", "M851 S100", "M852", "M6 T12", "M6 T0", "M6 T999990", "M491"} {
		if !slices.Contains(wire, cmd) {
			t.Fatalf("Machine controls did not send %q", cmd)
		}
	}
	if slices.Contains(wire, "M6 T4") {
		t.Fatal("canceling tool selection changed the tool")
	}
	count = len(sim.Commands())
	if _, err := c.Manual(ctx, "jog", carvera.ManualRequest{Axis: "X", Distance: 1, Confirmed: true}, "past-home"); err == nil ||
		!strings.Contains(err.Error(), "outside the supplied travel limits") ||
		slices.ContainsFunc(sim.Commands()[count:], machiningCommand) {
		t.Fatalf("accepted a jog beyond machine travel: %v", err)
	}

	tools, err := c.InspectTools(ctx)
	if err != nil || len(tools.Offsets["G54"]) < 3 {
		t.Fatal(tools, err)
	}
	want := workspace.Vec3{f.StockFixture.Min[0] + p.Radius, f.StockFixture.Min[1] + p.Radius, f.StockFixture.Top - tlo}
	for i, value := range want {
		if math.Abs(tools.Offsets["G54"][i]-value) > .001 {
			t.Fatalf("G54 = %v, want %v", tools.Offsets["G54"], want)
		}
	}
	records, err := c.StockRecords()
	if err != nil || records["measurement"] == nil {
		t.Fatal(records, err)
	}
	var reading carvera.StockReading
	if err := json.Unmarshal(records["measurement"].Result, &reading); err != nil {
		t.Fatal(err)
	}
	wantSpan := f.StockFixture.Max[1] - f.StockFixture.Min[1] - 2*p.Radius
	if len(reading.Contacts) != 4 || reading.YSpan == nil || math.Abs(*reading.YSpan-wantSpan) > .001 {
		t.Fatalf("measured Y span = %v, want %.3f", reading.YSpan, wantSpan)
	}
	right := f.JawFixture.FaceCenter + p.Radius
	if reading.RightX == nil || math.Abs(*reading.RightX-right) > .002 ||
		reading.XSpan == nil || math.Abs(*reading.XSpan-(right-want[0])) > .002 {
		t.Fatal("X span did not use the indicated right face")
	}
	old := records["measurement"].ID
	if _, err := c.ReplaceStock(s.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ApplyStockOrigin(ctx, old, true); err == nil {
		t.Fatal("an identically sized replacement kept the old measurement valid")
	}

	f.Probe = "no-contact"
	sim.SetFaults(f)
	p, err = c.ReviewStock(ctx, s.Revision)
	if err != nil {
		t.Fatal(err)
	}
	count = len(sim.Commands())
	failed, err := c.MeasureStock(ctx, p.ID, true)
	if err != nil || failed.State == "completed" {
		t.Fatalf("missed contact accepted: %s %v", failed.State, err)
	}
	wire = sim.Commands()[count:]
	if slices.ContainsFunc(wire, func(cmd string) bool {
		return strings.HasPrefix(cmd, "G10 ") || strings.HasPrefix(cmd, "G38.2 X") || strings.HasPrefix(cmd, "G38.2 Y")
	}) {
		t.Fatal("continued probing or wrote G54 after missed top contact")
	}

	f.Probe = ""
	missing := *f.StockFixture
	missing.Max[1] = p.Stations[3][1] + 1
	f.StockFixture = &missing
	sim.SetFaults(f)
	p, err = c.ReviewStock(ctx, s.Revision)
	if err != nil {
		t.Fatal(err)
	}
	failed, err = c.MeasureStock(ctx, p.ID, true)
	if err != nil || failed.State == "completed" || !strings.Contains(failed.Error, "+Y face") {
		t.Fatalf("missed +Y contact accepted: %s %s %v", failed.State, failed.Error, err)
	}
	reading = carvera.StockReading{}
	if err := json.Unmarshal(failed.Result, &reading); err != nil {
		t.Fatal(err)
	}
	if len(reading.Contacts) != 3 || reading.G54 != nil || reading.YSpan != nil || reading.XSpan != nil {
		t.Fatal("missed +Y contact produced an origin or span")
	}

}

func machiningCommand(command string) bool {
	for _, prefix := range []string{"G38.", "G53 ", "G10 ", "M6 ", "M490.", "M491", "play "} {
		if strings.HasPrefix(command, prefix) {
			return true
		}
	}
	return false
}

func TestContinuousJogHTTP(t *testing.T) {
	c, err := carvera.Open(context.Background(), carvera.Config{
		Database:        t.TempDir() + "/state.db",
		PollInterval:    200 * time.Millisecond,
		SimulatorFaults: simulator.Faults{MotionDelay: 15 * time.Millisecond},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()
	if _, err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	h := Server{Machine: c}.Handler()

	// Unconfirmed request rejected with 400.
	w := doJSON(t, h, http.MethodPost, "/machining/manual/jog/stream", map[string]any{"confirmed": false, "vx_mm_min": -300})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed stream: got %d, want 400 (%s)", w.Code, w.Body.String())
	}

	// Start continuous jog and send a couple ramping heartbeats.
	for _, vx := range []float64{-300, -900, -1400} {
		w = doJSON(t, h, http.MethodPost, "/machining/manual/jog/stream", map[string]any{"confirmed": true, "vx_mm_min": vx})
		if w.Code != http.StatusOK {
			t.Fatalf("stream vx=%v: got %d (%s)", vx, w.Code, w.Body.String())
		}
		var st carvera.ContinuousJogStatus
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatalf("decode stream status: %v", err)
		}
		if !st.Active {
			t.Fatalf("expected active continuous jog, got %+v", st)
		}
		time.Sleep(60 * time.Millisecond)
	}

	// GET status reflects active session.
	w = doJSON(t, h, http.MethodGet, "/machining/manual/jog/stream", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET stream: got %d (%s)", w.Code, w.Body.String())
	}

	// Stop cleanly via POST /machining/manual/jog/stop.
	w = doJSON(t, h, http.MethodPost, "/machining/manual/jog/stop", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST stop: got %d (%s)", w.Code, w.Body.String())
	}
	var stopped carvera.ContinuousJogStatus
	if err := json.Unmarshal(w.Body.Bytes(), &stopped); err != nil {
		t.Fatalf("decode stop status: %v", err)
	}
	if stopped.Active || stopped.Segments < 1 {
		t.Fatalf("expected clean stop with >=1 segments, got %+v", stopped)
	}
}

func TestMachiningSetupProbedOriginsAndStockAngleHTTP(t *testing.T) {
	tool3D := 999990
	zero := 0.0
	surfZ := -30.0
	start := [3]float64{-110.0, -96.0, -22.0}
	c, err := carvera.Open(context.Background(), carvera.Config{
		Database:     t.TempDir() + "/state.db",
		PollInterval: time.Hour,
		SimulatorFaults: simulator.Faults{
			ToolNumber:  &tool3D,
			ToolOffset:  &zero,
			JawStart:    &start,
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
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()
	if _, err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	h := Server{Machine: c}.Handler()

	// Initial GET /machining/setup has empty probed_origins map and null stock_angle.
	w := doJSON(t, h, http.MethodGet, "/machining/setup", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /machining/setup: %d %s", w.Code, w.Body.String())
	}
	var setupResp struct {
		ActiveWCS     string                             `json:"active_wcs"`
		ProbedOrigins map[string]carvera.ProbedWCSOrigin `json:"probed_origins"`
		StockAngle    *carvera.StockAngleResult          `json:"stock_angle"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &setupResp); err != nil {
		t.Fatal(err)
	}
	if setupResp.ProbedOrigins == nil || len(setupResp.ProbedOrigins) != 0 || setupResp.StockAngle != nil {
		t.Fatalf("expected empty probed_origins and nil stock_angle initially, got %+v", setupResp)
	}

	// Run a general z_surface probe into G55 via HTTP.
	w = doJSON(t, h, http.MethodPost, "/machining/probe-routines/review", carvera.GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G55",
		SetOrigin:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /machining/probe-routines/review: %d %s", w.Code, w.Body.String())
	}
	var rev carvera.GeneralProbeReview
	_ = json.Unmarshal(w.Body.Bytes(), &rev)
	w = doJSON(t, h, http.MethodPost, "/machining/probe-routines/run", map[string]any{
		"review_id": rev.ID,
		"confirmed": true,
	})
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST /machining/probe-routines/run: %d %s", w.Code, w.Body.String())
	}

	// GET /machining/setup now reflects active_wcs=G55 and probed_origins["G55"].
	w = doJSON(t, h, http.MethodGet, "/machining/setup", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /machining/setup after probe: %d %s", w.Code, w.Body.String())
	}
	setupResp = struct {
		ActiveWCS     string                             `json:"active_wcs"`
		ProbedOrigins map[string]carvera.ProbedWCSOrigin `json:"probed_origins"`
		StockAngle    *carvera.StockAngleResult          `json:"stock_angle"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &setupResp); err != nil {
		t.Fatal(err)
	}
	if setupResp.ActiveWCS != "G55" {
		t.Fatalf("expected active_wcs=G55, got %q", setupResp.ActiveWCS)
	}
	g55, ok := setupResp.ProbedOrigins["G55"]
	if !ok || !g55.CurrentSession || !g55.ProbedAxes[2] {
		t.Fatalf("expected current_session G55 probed origin with Z probed, got %+v", g55)
	}
}
