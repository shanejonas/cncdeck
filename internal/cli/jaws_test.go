package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"cncdeck/api"
	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestIndependentJawCLIWithSimulator(t *testing.T) {
	t.Setenv("CNCDECK_API_TOKEN", "")
	t.Setenv("CARVERA_API_TOKEN", "")
	sim, err := simulator.Start(simulator.Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	c, err := carvera.Open(context.Background(), carvera.Config{Target: sim.Address(), Database: filepath.Join(t.TempDir(), "state.db"), PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	server := httptest.NewServer((api.Server{Machine: c}).Handler())
	defer server.Close()
	run := func(asJSON bool, args ...string) (string, error) {
		t.Helper()
		var out, errs bytes.Buffer
		a := cli{Out: &out, Err: &errs, JSON: asJSON}
		args = append([]string{"workspace", "jaws"}, args...)
		args = append(args, "--url", server.URL)
		e := a.run(args)
		return out.String(), e
	}
	must := func(asJSON bool, args ...string) string {
		t.Helper()
		s, e := run(asJSON, args...)
		if e != nil {
			t.Fatal(e, s)
		}
		return s
	}
	before, _ := c.Workspace()
	text := must(false, "mount", "--jaw", "fixed", "--hole", "M6-X073-Y171")
	if !strings.Contains(text, "Independent jaw setup") || !strings.Contains(text, "M6-X073-Y171") {
		t.Fatal(text)
	}
	after, _ := c.Workspace()
	if !reflect.DeepEqual(before, after) {
		t.Fatal("default mount preview saved")
	}
	must(false, "mount", "--jaw", "fixed", "--hole", "M6-X073-Y171", "--save")
	s, _ := c.Workspace()
	s.Stock.Removed = true
	s, err = c.SaveWorkspace(s)
	if err != nil {
		t.Fatal(err)
	}
	text = must(false, "plan-face")
	if !strings.Contains(text, "5 contacts") {
		t.Fatal(text)
	}
	text = must(false, "simulate-face", "--error-mm", "0", "--error-degrees", "0.01", "--save")
	if !strings.Contains(text, "Simulated only") {
		t.Fatal(text)
	}
	must(false, "place-stock", "--save")
	s, _ = c.Workspace()
	reg := s.Vises[0].Jaws.Registration
	if reg == nil || reg.HardwareVerified {
		t.Fatal("registration missing or promoted")
	}
	file := filepath.Join(t.TempDir(), "candidates.json")
	text = must(false, "search", "--mode", "both", "--stock-x", "110", "--stock-y", "130", "--out", file)
	if !strings.Contains(text, "nominal mounting alternatives") || !strings.Contains(text, "JAW OFFSET MM") || strings.Contains(text, "SCORE") {
		t.Fatal(text)
	}
	text = must(false, "commit", "--candidates", file, "--index", "1")
	if !strings.Contains(text, "Intended setup recorded") || !strings.Contains(text, "no physical movement") {
		t.Fatal(text)
	}
	after, _ = c.Workspace()
	if after.Intended == nil || !reflect.DeepEqual(s.Vises, after.Vises) || !reflect.DeepEqual(s.Stock, after.Stock) {
		t.Fatal("commit modified installed state")
	}
	if _, err = run(false, "commit", "--candidates", file, "--index", "1"); err == nil {
		t.Fatal("stale CLI candidate accepted")
	}
	if _, err = run(false, "report-clamped"); err == nil {
		t.Fatal("missing operator confirmation accepted")
	}
	must(false, "report-clamped", "--operator-reported")
	if _, err = run(false, "mount", "--jaw", "fixed", "--hole", "M6-X093-Y171", "--save"); err == nil {
		t.Fatal("physical clamp did not lock CLI edits")
	}
	must(false, "report-released", "--operator-reported")
	text = must(true, "show")
	var preview workspace.JawPreview
	if err = json.Unmarshal([]byte(text), &preview); err != nil || preview.Setup.Stock.Holding.ClampState != "unclamped" {
		t.Fatal(text, err)
	}
	if len(sim.Commands()) != 0 {
		t.Fatal("workspace CLI used machine session", sim.Commands())
	}
}
