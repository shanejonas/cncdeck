package carvera

import (
	"cncdeck/workspace"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestWorkspacePersistsAndRejectsStaleSaves(t *testing.T) {
	name := t.TempDir() + "/workspace.db"
	store, e := openStore(name, "workspace-test")
	if e != nil {
		t.Fatal(e)
	}
	c := Controller{store: store}
	s := workspace.Default()
	s.Stock.Size[0] = 143.5
	s, e = c.SaveWorkspace(s)
	if e != nil {
		store.close()
		t.Fatal(e)
	}
	store.close()
	store, e = openStore(name, "workspace-test")
	if e != nil {
		t.Fatal(e)
	}
	defer store.close()
	c = Controller{store: store}
	got, e := c.Workspace()
	if e != nil || got.Revision != 1 || got.Stock.Size[0] != 143.5 {
		t.Fatal(got, e)
	}
	if _, e = c.SaveWorkspace(workspace.Default()); !errors.Is(e, ErrBusy) {
		t.Fatal("stale save accepted", e)
	}
	history, e := c.WorkspaceHistory()
	if e != nil || len(history) != 1 {
		t.Fatal(history, e)
	}
	if _, e = c.PlanWorkspace(workspace.PlanRequest{Revision: 0, Kind: "top", Clearance: 10, Search: 8, Feed: 60}); e == nil {
		t.Fatal("stale plan accepted")
	}
}

func TestFixtureMigrationAndPersistence(t *testing.T) {
	name := t.TempDir() + "/workspace.db"
	store, e := openStore(name, "fixture-test")
	if e != nil {
		t.Fatal(e)
	}
	c := Controller{store: store}
	old := workspace.Default()
	old.Schema, old.Revision, old.Plate.HoleMapID = 1, 8, ""
	old.Vises[0].Jaws = nil
	old.Vises[0].Pose.Position[0] = 151.3
	if e = store.setSetting("workspace", old); e != nil {
		t.Fatal(e)
	}
	migrated, e := c.Workspace()
	if e != nil || migrated.Schema != 3 || migrated.Revision != 8 || migrated.Vises[0].Mounting != nil || migrated.Vises[0].Pose != old.Vises[0].Pose {
		t.Fatal(migrated, e)
	}
	var untouched workspace.Setup
	if e = store.setting("workspace", &untouched); e != nil || untouched.Schema != 1 {
		t.Fatal("read rewrote stored legacy setup", e)
	}
	p, e := workspace.PreviewJaws(workspace.JawRequest{Setup: migrated, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if e != nil {
		t.Fatal(e)
	}
	saved, e := c.SaveWorkspace(p.Setup)
	if e != nil {
		t.Fatal(e)
	}
	store.close()
	store, e = openStore(name, "fixture-test")
	if e != nil {
		t.Fatal(e)
	}
	defer store.close()
	c = Controller{store: store}
	got, e := c.Workspace()
	if e != nil || !reflect.DeepEqual(got, saved) || got.Revision != 9 {
		t.Fatal("mounted setup did not survive database reopen", e)
	}
	history, e := c.WorkspaceHistory()
	if e != nil || len(history) != 1 {
		t.Fatal(history, e)
	}
}

func TestJawRegistrationPersistenceLocksAndIntendedSetup(t *testing.T) {
	name := t.TempDir() + "/jaws.db"
	store, e := openStore(name, "jaw-test")
	if e != nil {
		t.Fatal(e)
	}
	c := Controller{store: store}
	s := workspace.Default()
	p, e := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if e != nil {
		t.Fatal(e)
	}
	s = p.Setup
	s.Stock.Removed = true
	fit, e := workspace.SimulateFace(workspace.FaceRequest{Setup: s, ViseID: "vise-1", Search: 8, Clearance: 10, Angle: .01})
	if e != nil {
		t.Fatal(e)
	}
	s = fit.Setup
	s, e = c.SaveWorkspace(s)
	if e != nil {
		t.Fatal(e)
	}
	registration := *s.Vises[0].Jaws.Registration
	s.Stock.Size[1] = 60
	s, e = c.SaveWorkspace(s)
	if e != nil || !reflect.DeepEqual(*s.Vises[0].Jaws.Registration, registration) {
		t.Fatal("stock edit lost fixed registration", e)
	}
	store.close()
	store, e = openStore(name, "jaw-test")
	if e != nil {
		t.Fatal(e)
	}
	defer store.close()
	c = Controller{store: store}
	s, e = c.Workspace()
	if e != nil || !reflect.DeepEqual(*s.Vises[0].Jaws.Registration, registration) {
		t.Fatal("registration lost on reopen", e)
	}
	s.Stock.Removed = false
	s, e = c.SaveWorkspace(s)
	if e != nil {
		t.Fatal(e)
	}
	s, e = c.ReportWorkspaceClamp(s.Revision, "vise-1", "report-clamped", true)
	if e != nil {
		t.Fatal(e)
	}
	forged := s
	forged.Stock.Holding.ClampState = "unclamped"
	if _, e = c.SaveWorkspace(forged); e == nil {
		t.Fatal("bulk save erased physical clamp record")
	}
	forged = s
	forged.Stock.Pose.Position[0] += 1
	if _, e = c.SaveWorkspace(forged); e == nil {
		t.Fatal("physically clamped stock moved")
	}
	plans, e := workspace.SearchJaws(workspace.JawSearch{Setup: s, ViseID: "vise-1", Mode: "both", StockSize: workspace.Vec3{110, 60, 20}})
	if e != nil || len(plans.Candidates) == 0 {
		t.Fatal(e, plans.Problems)
	}
	next, e := c.CommitWorkspaceCandidate(s.Revision, plans.Candidates[0])
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(next.Vises, s.Vises) || next.Stock.Pose != s.Stock.Pose || next.Stock.Holding.ClampState != "operator-reported" {
		t.Fatal("intended commit moved clamped setup")
	}
	next, e = c.ReportWorkspaceClamp(next.Revision, "vise-1", "report-released", true)
	if e != nil {
		t.Fatal(e)
	}
	p, e = workspace.PreviewJaws(workspace.JawRequest{Setup: next, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if e != nil {
		t.Fatal(e)
	}
	next, e = c.SaveWorkspace(p.Setup)
	if e != nil {
		t.Fatal(e)
	}
	if next.Vises[0].Jaws.Registration.State != "stale" || next.Intended.State != "stale-installed-setup-changed-search-again" {
		t.Fatal("same-hole remount failed to invalidate indication/intended dependencies")
	}
}

func TestUnchangedWorkspaceSaveKeepsRevisionAndHistory(t *testing.T) {
	store, e := openStore(t.TempDir()+"/workspace.db", "unchanged-setup")
	if e != nil {
		t.Fatal(e)
	}
	defer store.close()
	c := Controller{store: store}
	original, e := c.Workspace()
	if e != nil {
		t.Fatal(e)
	}
	same, e := c.SaveWorkspace(original)
	if e != nil || !reflect.DeepEqual(same, original) {
		t.Fatal("unchanged default was revised", e)
	}
	history, e := c.WorkspaceHistory()
	if e != nil || len(history) != 0 {
		t.Fatal("unchanged default created history", e)
	}
	edited := original
	edited.Name = "My setup"
	saved, e := c.SaveWorkspace(edited)
	if e != nil || saved.Revision != 1 {
		t.Fatal(e, saved.Revision)
	}
	for i := 0; i < 3; i++ {
		// Match an HTTP/CLI round trip, including an irrelevant client timestamp.
		data, _ := json.Marshal(saved)
		var incoming workspace.Setup
		if e = json.Unmarshal(data, &incoming); e != nil {
			t.Fatal(e)
		}
		incoming.UpdatedAt = incoming.UpdatedAt.Add(time.Hour)
		same, e = c.SaveWorkspace(incoming)
		if e != nil || !reflect.DeepEqual(same, saved) {
			t.Fatal("identical save changed stored content", e)
		}
	}
	history, e = c.WorkspaceHistory()
	if e != nil || len(history) != 1 {
		t.Fatal("identical saves created history", len(history), e)
	}
	stale := saved
	stale.Revision = 0
	if _, e = c.SaveWorkspace(stale); !errors.Is(e, ErrBusy) {
		t.Fatal("identical content bypassed revision conflict", e)
	}
	saved.Name = "A real edit"
	changed, e := c.SaveWorkspace(saved)
	if e != nil || changed.Revision != 2 {
		t.Fatal("real edit not saved", e)
	}
	history, e = c.WorkspaceHistory()
	if e != nil || len(history) != 2 {
		t.Fatal(len(history), e)
	}
}
