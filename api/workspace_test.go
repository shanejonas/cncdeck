package api

import (
	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceDoesNotUseHardwareSession(t *testing.T) {
	sim, e := simulator.Start(simulator.Faults{})
	if e != nil {
		t.Fatal(e)
	}
	defer sim.Close()
	c, e := carvera.Open(context.Background(), carvera.Config{Target: sim.Address(), Database: t.TempDir() + "/state.db", ModelDirectory: t.TempDir(), PollInterval: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	h := (Server{Machine: c}).Handler()
	request := func(method, path string, body any, want int) []byte {
		t.Helper()
		b, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(string(b))))
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var s workspace.Setup
	if e = json.Unmarshal(request("GET", "/workspace", nil, 200), &s); e != nil {
		t.Fatal(e)
	}
	request("GET", "/workspace/models", nil, 200)
	if e = json.Unmarshal(request("PUT", "/workspace", s, 200), &s); e != nil {
		t.Fatal(e)
	}
	if s.Revision != 0 {
		t.Fatal(s.Revision)
	}
	var p workspace.Plan
	if e = json.Unmarshal(request("POST", "/workspace/plans", workspace.PlanRequest{Revision: s.Revision, Kind: "rectangle", Clearance: 10, Search: 8, Feed: 60}, 200), &p); e != nil {
		t.Fatal(e)
	}
	var m workspace.Measurement
	if e = json.Unmarshal(request("POST", "/workspace/measurements/simulate", workspace.SimulationRequest{PlanID: p.ID}, 200), &m); e != nil {
		t.Fatal(e)
	}
	if m.State != "completed" || !m.Simulated {
		t.Fatal(m)
	}
	request("POST", "/workspace/preflight", map[string]any{"revision": s.Revision, "program": "G21 G90 G54\nG0 X0 Y0 Z10\nG1 X10 Y10 Z-1 F100"}, 200)
	request("PUT", "/workspace", s, 200)
	s.Name = "Changed setup"
	request("PUT", "/workspace", s, 200)
	request("PUT", "/workspace", s, 409)
	request("POST", "/workspace/measurements/simulate", workspace.SimulationRequest{PlanID: p.ID}, 409)
	request("POST", "/probes", map[string]any{}, 403)
	request("POST", "/workspace/measurements/execute", nil, 404)
	var catalog workspace.FixtureCatalog
	if e = json.Unmarshal(request("GET", "/workspace/fixtures", nil, 200), &catalog); e != nil || len(catalog.Holes) != 281 {
		t.Fatal("fixture catalog", e)
	}
	if e = json.Unmarshal(request("GET", "/workspace", nil, 200), &s); e != nil {
		t.Fatal(e)
	}
	var fixture workspace.JawPreview
	if e = json.Unmarshal(request("POST", "/workspace/jaws/preview", workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"}, 200), &fixture); e != nil || !fixture.Jaws[0].Valid {
		t.Fatal("fixture preview", e, fixture.Jaws)
	}
	if e = json.Unmarshal(request("PUT", "/workspace", fixture.Setup, 200), &s); e != nil {
		t.Fatal(e)
	}
	s.Stock.Removed = true
	if e = json.Unmarshal(request("PUT", "/workspace", s, 200), &s); e != nil {
		t.Fatal(e)
	}
	request("POST", "/workspace/jaws/indication/plan", workspace.FaceRequest{Setup: s, ViseID: "vise-1", Search: 8, Clearance: 10}, 200)
	var face workspace.FaceResult
	if e = json.Unmarshal(request("POST", "/workspace/jaws/indication/simulate", workspace.FaceRequest{Setup: s, ViseID: "vise-1", Search: 8, Clearance: 10, Angle: .01}, 200), &face); e != nil || face.State != "simulated" || face.Registration.HardwareVerified {
		t.Fatal(e, face.State)
	}
	if e = json.Unmarshal(request("PUT", "/workspace", face.Setup, 200), &s); e != nil {
		t.Fatal(e)
	}
	var candidates workspace.JawAlternatives
	if e = json.Unmarshal(request("POST", "/workspace/jaws/search", workspace.JawSearch{Setup: s, ViseID: "vise-1", Mode: "both", StockSize: workspace.Vec3{110, 60, 20}}, 200), &candidates); e != nil || len(candidates.Candidates) == 0 {
		t.Fatal(e, candidates.Problems)
	}
	var committed workspace.Setup
	if e = json.Unmarshal(request("POST", "/workspace/jaws/commit", map[string]any{"revision": s.Revision, "candidate": candidates.Candidates[0]}, 200), &committed); e != nil || committed.Intended == nil {
		t.Fatal(e)
	}
	s = committed
	request("POST", "/workspace/jaws/indication/execute", nil, 404)
	s.Vises[0].Jaws.Fixed.Pose.Position[0] += .2
	request("PUT", "/workspace", s, 400)
	if len(sim.Commands()) != 0 {
		t.Fatal("workspace sent hardware commands", sim.Commands())
	}
}
