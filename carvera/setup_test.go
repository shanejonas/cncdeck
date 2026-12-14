package carvera

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/protocol"
	"cncdeck/simulator"
)

func setupMachine(t *testing.T, wire string, f simulator.Faults) *Controller {
	t.Helper()
	c, e := Open(context.Background(), Config{Protocol: wire, ConfigurationDirectory: t.TempDir(), PollInterval: time.Hour, SimulatorFaults: f})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(c.Close)
	return c
}
func setupProfile(t *testing.T, c *Controller) MachineProfile {
	t.Helper()
	b, e := c.BackupConfiguration(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	p, e := c.SaveProfile(context.Background(), b.ID)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestConfigurationBackupPrivacyAndDiff(t *testing.T) {
	for _, wire := range []string{"legacy", "framed"} {
		t.Run(wire, func(t *testing.T) {
			c := setupMachine(t, wire, simulator.Faults{})
			events, unsub, _ := c.Events.Subscribe(0)
			done := make(chan []byte, 1)
			go func() {
				var all []byte
				for e := range events {
					var d struct {
						Data []byte `json:"data"`
					}
					_ = json.Unmarshal(e.Data, &d)
					all = append(all, d.Data...)
				}
				done <- all
			}()
			b, e := c.BackupConfiguration(context.Background())
			if e != nil {
				t.Fatal(e)
			}
			unsub()
			if bytes.Contains(<-done, []byte("test-secret")) {
				t.Fatal("wire events leaked config")
			}
			encoded, _ := json.Marshal(b)
			if bytes.Contains(encoded, []byte("test-secret")) || bytes.Contains(encoded, []byte("wifi.password")) {
				t.Fatal("public backup leaked config")
			}
			file := filepath.Join(b.Directory, "config.txt")
			raw, e := os.ReadFile(file)
			if e != nil || !bytes.Contains(raw, []byte("test-secret")) {
				t.Fatal(e)
			}
			info, _ := os.Stat(file)
			if info.Mode().Perm() != 0600 {
				t.Fatal(info.Mode())
			}
			p, e := c.SaveProfile(context.Background(), b.ID)
			if e != nil || p.Protocol != wire || p.Axes["X"].Minimum == nil || *p.Axes["X"].Minimum != -300 {
				t.Fatal(p, e)
			}
			second, e := c.BackupConfiguration(context.Background())
			if e != nil {
				t.Fatal(e)
			}
			d, e := c.CompareConfiguration(b.ID, second.ID)
			if e != nil || d.ContentChanged || len(d.Settings) != 0 {
				t.Fatal(d, e)
			}
			if _, e := c.downloadAs(context.Background(), "/sd/firmware.bin", readConfiguration); e == nil {
				t.Fatal("configuration endpoint read firmware")
			}
		})
	}
}
func TestConfigurationValueSelection(t *testing.T) {
	v, e := configSettings([]byte("wifi.password supersecret\nsoft_endstop.x_min -302 # note\nunknown credential\n"))
	if e != nil || len(v) != 1 || v["soft_endstop.x_min"] != "-302" {
		t.Fatal(v, e)
	}
	if _, e := configSettings([]byte("soft_endstop.x_min -1\nsoft_endstop.x_min -2\n")); e == nil {
		t.Fatal("ambiguous config accepted")
	}
}
func TestToolAndProbeInspection(t *testing.T) {
	for _, wire := range []string{"legacy", "framed"} {
		t.Run(wire, func(t *testing.T) {
			tlo := -20.734
			tool := 3
			c := setupMachine(t, wire, simulator.Faults{ToolNumber: &tool, ToolOffset: &tlo})
			r, e := c.InspectTools(context.Background())
			if e != nil || r.TLOConsistent == nil || !*r.TLOConsistent || r.CoordinateTLO == nil || *r.CoordinateTLO != tlo || r.ActiveTool == nil || *r.ActiveTool != 3 {
				t.Fatal(r, e)
			}
			check, e := c.CheckTools(context.Background(), ToolCheckSpec{ExpectedTool: &tool, ExpectedTLO: &tlo})
			if e != nil || !check.Passed {
				t.Fatal(check, e)
			}
			check, e = c.CheckTools(context.Background(), ToolCheckSpec{ExpectedTool: &tool, ProbeType: "wireless-probe"})
			if e != nil || check.Passed {
				t.Fatal(check, e)
			}
			wrong := 2.0
			c.sim.SetFaults(simulator.Faults{ToolNumber: &tool, ToolOffset: &tlo, ReportedTLO: &wrong})
			check, e = c.CheckTools(context.Background(), ToolCheckSpec{ExpectedTool: &tool})
			if e != nil || check.Passed {
				t.Fatal(check, e)
			}
			for _, cmd := range c.sim.Commands() {
				if strings.HasPrefix(cmd, "M493.") && cmd != "M493.4" || strings.HasPrefix(cmd, "G38") || strings.HasPrefix(cmd, "M6") {
					t.Fatal("mutation", cmd)
				}
			}
		})
	}
}
func TestOffsetUnitsAndTLZero(t *testing.T) {
	r := ToolInspection{Units: "inch", CoordinateSystem: "G54", Offsets: map[string][]float64{}, Rotations: map[string]float64{}}
	e := parseOffsets(&r, "[G54:1,2,3,4,5,30]\n[G92:0,0,0]\n[TL0:-1]\n[PRB:1,2,3:1]\n")
	if e != nil || *r.CoordinateTLO != -25.4 || r.Offsets["G54"][0] != 25.4 || r.Rotations["G54"] != 30 || r.LastProbe.Position[0] != 25.4 {
		t.Fatal(r, e)
	}
	if e := parseOffsets(&r, "[TLO:NaN]\n"); e == nil {
		t.Fatal("NaN offset")
	}
}

func TestPhysicalToolInspectionFixture(t *testing.T) {
	b, e := os.ReadFile("testdata/community-2.2.0c-tools.json")
	if e != nil {
		t.Fatal(e)
	}
	var f struct {
		Reports map[string]string
		Status  string
	}
	if e := json.Unmarshal(b, &f); e != nil {
		t.Fatal(e)
	}
	r := ToolInspection{Units: "mm", CoordinateSystem: "G54", Offsets: map[string][]float64{}, Rotations: map[string]float64{}}
	if e := parseOffsets(&r, f.Reports["$#"]); e != nil {
		t.Fatal(e)
	}
	if e := parseSetter(&r, f.Reports["M493.4"]); e != nil {
		t.Fatal(e)
	}
	s, e := protocol.ParseReport(f.Status)
	if e != nil || s.Tool[0] != 3 || math.Abs(s.Tool[1]-*r.CoordinateTLO) > .002 {
		t.Fatal(r, s, e)
	}
	if *r.CoordinateTLO != -20.7344 || *r.CurrentMeasurement != -87.631 || *r.ReferenceMeasurement != -115.340 || r.SetterPosition[2] != -148 || len(r.Offsets) != 10 || r.LastProbe.Contact {
		t.Fatal(r)
	}
	// These measurements need not subtract to the active TLO; firmware has
	// more than one offset-setting path. Preserve each reported quantity.
	if math.Abs((*r.CurrentMeasurement-*r.ReferenceMeasurement)-*r.CoordinateTLO) < .002 {
		t.Fatal("fixture no longer exercises distinct TLO paths")
	}
}
func TestInputVerificationRequiresObservedTransitions(t *testing.T) {
	c := setupMachine(t, "framed", simulator.Faults{})
	p := setupProfile(t, c)
	for _, input := range []string{"cover", "probe", "toolsetter", "estop"} {
		r, e := c.BeginInputCheck(context.Background(), input)
		if e != nil {
			t.Fatal(input, e)
		}
		steps := []string{"released", "pressed", "released"}
		if input == "cover" {
			steps = []string{"closed", "open", "closed"}
		}
		for i, state := range steps {
			f := simulator.Faults{}
			switch input {
			case "cover":
				f.OpenCover = i == 1
			case "probe":
				f.ProbeInput = i == 1
			case "toolsetter":
				f.CalibrationInput = i == 1
			case "estop":
				f.EmergencyStop = i == 1
			}
			c.sim.SetFaults(f)
			r, e = c.SampleInput(context.Background(), r.ID, state)
			if e != nil {
				t.Fatal(input, state, r, e)
			}
		}
		if r.State != "completed" {
			t.Fatal(r)
		}
	}
	id, _ := c.Identity(context.Background())
	v, e := c.verifiedInput("cover", id)
	if e != nil || !v.Verified {
		t.Fatal(v, e)
	}
	updated, e := c.Profile()
	if e != nil || len(updated.InputChecks) != 4 || p.Fingerprint != updated.Fingerprint {
		t.Fatal(updated, e)
	}
	ready, e := c.Readiness(context.Background())
	if e != nil || ready.LidClosed == nil || !*ready.LidClosed {
		t.Fatal(ready, e)
	}
	tool := 1
	check, e := c.CheckTools(context.Background(), ToolCheckSpec{ExpectedTool: &tool, ProbeType: "wired-touchplate"})
	if e != nil || !check.Passed {
		t.Fatal(check, e)
	}
	r, e := c.BeginInputCheck(context.Background(), "probe")
	if e != nil {
		t.Fatal(e)
	}
	for _, state := range []string{"released", "pressed", "released"} {
		r, e = c.SampleInput(context.Background(), r.ID, state)
	}
	if e == nil || r.State != "failed" {
		t.Fatal("unchanged input passed", r, e)
	}
	if _, e := c.verifiedInput("probe", id); e == nil {
		t.Fatal("failed replacement retained previous verification")
	}
}

func TestProfilePersistenceAndChangedConfiguration(t *testing.T) {
	s, e := simulator.Start(simulator.Faults{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	cfg := Config{Target: s.Address(), Protocol: "framed", Database: filepath.Join(t.TempDir(), "state.db"), ConfigurationDirectory: t.TempDir(), PollInterval: time.Hour}
	c, e := Open(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	p := setupProfile(t, c)
	r, e := c.BeginInputCheck(context.Background(), "cover")
	if e != nil {
		t.Fatal(e)
	}
	for i, state := range []string{"closed", "open", "closed"} {
		s.SetFaults(simulator.Faults{OpenCover: i == 1})
		r, e = c.SampleInput(context.Background(), r.ID, state)
		if e != nil {
			t.Fatal(e)
		}
	}
	c.Close()
	c, e = Open(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	id, e := c.Identity(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if _, e := c.verifiedInput("cover", id); e != nil {
		t.Fatal("verification lost on restart", e)
	}
	s.SetFaults(simulator.Faults{OpenCover: true})
	// Spindle-off program should not be blocked by open lid in preflight.
	pfNoSpindle, e := c.Preflight(context.Background(), []byte("G21 G90 G54 G0 X-1"))
	if e != nil || strings.Contains(strings.Join(pfNoSpindle.Problems, " "), "lid is open") {
		t.Fatal(pfNoSpindle, e)
	}
	// Spindle-on program must flag the open enclosure lid.
	pf, e := c.Preflight(context.Background(), []byte("G21 G90 G54\nM3 S10000\nG0 X-1\nM5\n"))
	if e != nil || !strings.Contains(strings.Join(pf.Problems, " "), "Enclosure lid is open") {
		t.Fatal(pf, e)
	}
	s.SetFaults(simulator.Faults{ConfigText: "wifi.password changed-secret\nsoft_endstop.x_min -290\nsoft_endstop.x_max 0\n"})
	b, e := c.BackupConfiguration(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	d, e := c.CompareConfiguration(p.ConfigurationID, b.ID)
	encoded, _ := json.Marshal(d)
	if e != nil || !d.ContentChanged || len(d.Settings) == 0 || bytes.Contains(encoded, []byte("secret")) {
		t.Fatal(d, e)
	}
	if _, e := c.verifiedInput("cover", id); e == nil {
		t.Fatal("outdated profile accepted")
	}
	if _, e := c.BeginInputCheck(context.Background(), "cover"); e == nil {
		t.Fatal("outdated profile used for new check")
	}
	if _, e := c.Preflight(context.Background(), []byte("G0 X-1")); e == nil {
		t.Fatal("outdated profile used for preflight")
	}
	if _, e := c.SaveProfile(context.Background(), p.ConfigurationID); e == nil {
		t.Fatal("older differing backup accepted")
	}
	updated, e := c.SaveProfile(context.Background(), b.ID)
	if e != nil || updated.Fingerprint == p.Fingerprint || len(updated.InputChecks) != 0 {
		t.Fatal(updated, e)
	}
}

func TestProbeVerificationTracksInstalledTool(t *testing.T) {
	c := setupMachine(t, "framed", simulator.Faults{})
	setupProfile(t, c)
	r, e := c.BeginInputCheck(context.Background(), "probe")
	if e != nil {
		t.Fatal(e)
	}
	for i, state := range []string{"released", "pressed", "released"} {
		c.sim.SetFaults(simulator.Faults{ProbeInput: i == 1})
		r, e = c.SampleInput(context.Background(), r.ID, state)
		if e != nil {
			t.Fatal(e)
		}
	}
	tool := 2
	c.sim.SetFaults(simulator.Faults{ToolNumber: &tool})
	check, e := c.CheckTools(context.Background(), ToolCheckSpec{ExpectedTool: &tool, ProbeType: "wired-touchplate"})
	if e != nil || check.Passed || !strings.Contains(strings.Join(check.Problems, " "), "changed since") {
		t.Fatal(check, e)
	}
}
func TestInputCheckDisconnectAndStateOrder(t *testing.T) {
	c := setupMachine(t, "framed", simulator.Faults{})
	setupProfile(t, c)
	r, e := c.BeginInputCheck(context.Background(), "probe")
	if e != nil {
		t.Fatal(e)
	}
	if _, e := c.SampleInput(context.Background(), r.ID, "pressed"); e == nil {
		t.Fatal("wrong step accepted")
	}
	if e := c.Reconnect(context.Background()); e != nil {
		t.Fatal(e)
	}
	r, e = c.SampleInput(context.Background(), r.ID, "released")
	if !errors.Is(e, ErrDisconnected) || r.State != "failed" {
		t.Fatal(r, e)
	}
}
func TestPreflightOnlyQueries(t *testing.T) {
	c := setupMachine(t, "framed", simulator.Faults{})
	setupProfile(t, c)
	r, e := c.Preflight(context.Background(), []byte("G21 G90 G54\nG1 X-5 F100\nM3 S10000\nT3 M6\nM30"))
	if e != nil || r.Program.GeometryComplete || len(r.Program.Tools) != 1 {
		t.Fatal(r, e)
	}
	for _, cmd := range c.sim.Commands() {
		if cmd == "M3" || cmd == "M6" || strings.HasPrefix(cmd, "play ") || strings.HasPrefix(cmd, "G1 ") {
			t.Fatal("preflight executed program", cmd)
		}
	}
}
func TestProfileRejectsDifferentMachine(t *testing.T) {
	s, e := simulator.Start(simulator.Faults{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	_, e = Open(context.Background(), Config{Target: s.Address(), ExpectedModel: "CA1, wrong", ExpectedFirmware: "SIMULATOR-2.2.0c", PollInterval: time.Hour})
	if e == nil {
		t.Fatal("profile mismatch accepted")
	}
	for _, cmd := range s.Commands() {
		if cmd != "model" && cmd != "version" {
			t.Fatal(cmd)
		}
	}
}
