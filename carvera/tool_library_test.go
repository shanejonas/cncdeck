package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
	"cncdeck/workspace"
)

func formatReviewCoord(v float64) string { return fmt.Sprintf("%.4f", v) }

func TestToolLibraryDefaultSeedAndNoWriteOnRead(t *testing.T) {
	c := machine(t, simulator.Faults{})

	tools, err := c.ListTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 {
		t.Fatalf("expected 2 seeded tools, got %d: %+v", len(tools), tools)
	}
	if tools[0].Number != 0 || tools[0].Kind != "probe_z" {
		t.Fatalf("unexpected tool 0: %+v", tools[0])
	}
	if tools[1].Number != 999990 || tools[1].Kind != "probe_3d" || tools[1].DiameterMM != 2.0 {
		t.Fatalf("unexpected tool 999990: %+v", tools[1])
	}

	probe3d, err := c.GetTool(999990)
	if err != nil || probe3d.Name != "3D XYZ Probe" {
		t.Fatalf("GetTool(999990): %+v, err=%v", probe3d, err)
	}
	if _, err := c.GetTool(7); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("expected ErrToolNotFound, got %v", err)
	}

	// Verify read operations did not persist the default seed to SQLite.
	var stored []ToolDefinition
	if err := c.store.setting(toolLibrarySettingKey, &stored); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected no stored setting after read-only access, got err=%v data=%+v", err, stored)
	}
}

func TestToolLibraryCRUDCalibrationUsageAndEnvelopes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cncdeck.db")
	c, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	t1 := ToolDefinition{
		Number:           1,
		Name:             "1/8 in 2-Flute Flat Endmill",
		Kind:             "endmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12.0,
		StickoutMM:       22.0,
		Flutes:           2,
		CornerRadiusMM:   0,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   25.0,
		Material:         "carbide",
		Notes:            "Aluminum roughing",
	}
	saved, err := c.UpsertTool(t1)
	if err != nil {
		t.Fatal(err)
	}
	if saved.UpdatedAt.IsZero() {
		t.Fatal("expected UpdatedAt to be set")
	}

	// Verify "tool_library" SSE event was emitted.
	select {
	case ev := <-events:
		if ev.Kind != "tool_library" {
			t.Fatalf("expected tool_library event, got %q", ev.Kind)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for tool_library event")
	}

	// Add T5 and verify sorted listing includes seeded T0, T1, T5, T999990.
	t5 := t1
	t5.Number = 5
	t5.Name = "6 mm Ballnose"
	t5.Kind = "ballnose"
	t5.DiameterMM = 6.0
	t5.CornerRadiusMM = 3.0
	if _, err := c.UpsertTool(t5); err != nil {
		t.Fatal(err)
	}

	list, err := c.ListTools()
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []int{0, 1, 5, 999990}
	if len(list) != len(wantOrder) {
		t.Fatalf("got %d tools, want %d", len(list), len(wantOrder))
	}
	for i, num := range wantOrder {
		if list[i].Number != num {
			t.Fatalf("index %d: got tool %d, want %d", i, list[i].Number, num)
		}
	}

	// Calibration and usage updates.
	if err := c.RecordToolCalibration(1, -21.456); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordToolCalibration(42, -10.0); err != nil {
		t.Fatalf("expected no-op for absent tool, got %v", err)
	}
	if _, err := c.GetTool(42); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("absent tool should not be created by RecordToolCalibration")
	}
	if err := c.RecordToolUsage(1, 125.5); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordToolUsage(1, 74.5); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordToolUsage(42, 10); err != nil {
		t.Fatalf("expected no-op for absent tool usage, got %v", err)
	}

	got, err := c.GetTool(1)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastMeasuredTLO == nil || *got.LastMeasuredTLO != -21.456 || got.LastCalibratedAt == nil {
		t.Fatalf("calibration not recorded: %+v", got)
	}
	if got.UsageSeconds != 200.0 || got.JobCount != 2 {
		t.Fatalf("usage not recorded: seconds=%v jobs=%d", got.UsageSeconds, got.JobCount)
	}

	// Re-upserting geometry preserves calibration and usage when omitted.
	t1.Notes = "Updated note"
	updated, err := c.UpsertTool(t1)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastMeasuredTLO == nil || *updated.LastMeasuredTLO != -21.456 || updated.JobCount != 2 || updated.UsageSeconds != 200.0 {
		t.Fatalf("upsert wiped calibration/usage: %+v", updated)
	}

	// Envelopes.
	env := c.ToolEnvelopeFor(1)
	if env == nil || env.Diameter != 3.175 || env.Stickout != 22.0 || env.HolderDiameter != 16.0 || env.HolderLength != 25.0 {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	if c.ToolEnvelopeFor(77) != nil {
		t.Fatal("expected nil envelope for absent tool")
	}
	allEnv := c.AllToolEnvelopes()
	if len(allEnv) != 4 || allEnv[5].Diameter != 6.0 {
		t.Fatalf("unexpected all envelopes: %+v", allEnv)
	}

	// Built-in probes cannot be deleted.
	if err := c.DeleteTool(0); err == nil {
		t.Fatal("expected error deleting tool 0")
	}
	if err := c.DeleteTool(999990); err == nil {
		t.Fatal("expected error deleting tool 999990")
	}
	if err := c.DeleteTool(5); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteTool(5); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("expected ErrToolNotFound deleting absent tool, got %v", err)
	}

	// Verify persistence across controller close and reopen.
	c.Close()
	c2, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	reloaded, err := c2.GetTool(1)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Notes != "Updated note" || reloaded.LastMeasuredTLO == nil || *reloaded.LastMeasuredTLO != -21.456 || reloaded.JobCount != 2 {
		t.Fatalf("tool did not persist across reopen: %+v", reloaded)
	}
}

func TestToolLibraryValidation(t *testing.T) {
	c := machine(t, simulator.Faults{})

	base := ToolDefinition{
		Number:           2,
		Name:             "Test Cutter",
		Kind:             "endmill",
		DiameterMM:       3.0,
		FluteLengthMM:    10.0,
		StickoutMM:       20.0,
		Flutes:           3,
		CornerRadiusMM:   0.5,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   25.0,
		Material:         "carbide",
	}

	cases := []struct {
		name   string
		mutate func(*ToolDefinition)
	}{
		{"negative number", func(d *ToolDefinition) { d.Number = -1 }},
		{"tool 100 invalid", func(d *ToolDefinition) { d.Number = 100 }},
		{"tool 999991 invalid", func(d *ToolDefinition) { d.Number = 999991 }},
		{"empty name", func(d *ToolDefinition) { d.Name = "   " }},
		{"long name", func(d *ToolDefinition) { d.Name = strings.Repeat("a", 81) }},
		{"bad kind", func(d *ToolDefinition) { d.Kind = "saw" }},
		{"diameter too small", func(d *ToolDefinition) { d.DiameterMM = 0.01 }},
		{"diameter too large", func(d *ToolDefinition) { d.DiameterMM = 51 }},
		{"diameter NaN", func(d *ToolDefinition) { d.DiameterMM = math.NaN() }},
		{"flute length negative", func(d *ToolDefinition) { d.FluteLengthMM = -1 }},
		{"flute length too large", func(d *ToolDefinition) { d.FluteLengthMM = 101 }},
		{"stickout too small", func(d *ToolDefinition) { d.StickoutMM = 0.2 }},
		{"stickout too large", func(d *ToolDefinition) { d.StickoutMM = 151 }},
		{"flutes negative", func(d *ToolDefinition) { d.Flutes = -1 }},
		{"flutes too many", func(d *ToolDefinition) { d.Flutes = 13 }},
		{"corner radius negative", func(d *ToolDefinition) { d.CornerRadiusMM = -0.1 }},
		{"corner radius too large", func(d *ToolDefinition) { d.CornerRadiusMM = 26 }},
		{"holder diameter too small", func(d *ToolDefinition) { d.HolderDiameterMM = 0.5 }},
		{"holder diameter too large", func(d *ToolDefinition) { d.HolderDiameterMM = 81 }},
		{"holder length too small", func(d *ToolDefinition) { d.HolderLengthMM = 0.5 }},
		{"holder length too large", func(d *ToolDefinition) { d.HolderLengthMM = 151 }},
		{"bad material", func(d *ToolDefinition) { d.Material = "plastic" }},
		{"long notes", func(d *ToolDefinition) { d.Notes = strings.Repeat("x", 501) }},
		{"negative usage", func(d *ToolDefinition) { d.UsageSeconds = -1 }},
		{"negative job count", func(d *ToolDefinition) { d.JobCount = -1 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := base
			tc.mutate(&d)
			if _, err := c.UpsertTool(d); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}

	if err := c.RecordToolCalibration(0, math.NaN()); err == nil {
		t.Fatal("expected error for NaN calibration")
	}
	if err := c.RecordToolUsage(0, -5); err == nil {
		t.Fatal("expected error for negative usage")
	}
}

func TestToolLibraryThreadmillAndGeometryFields(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cncdeck.db")
	c, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	tm := ToolDefinition{
		Number:           8,
		Name:             "M4-M8 Single-Form Thread Mill",
		Kind:             "threadmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12.0,
		StickoutMM:       24.0,
		Flutes:           3,
		CornerRadiusMM:   0.0,
		PitchMM:          1.25,
		PitchMinMM:       0.5,
		TipAngleDeg:      60.0,
		SingleForm:       true,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   25.0,
		Material:         "carbide",
		Notes:            "Carvera 60-deg single-form metric thread mill",
	}
	saved, err := c.UpsertTool(tm)
	if err != nil {
		t.Fatalf("UpsertTool(threadmill) failed: %v", err)
	}
	if saved.Kind != "threadmill" || saved.PitchMM != 1.25 || saved.PitchMinMM != 0.5 || saved.TipAngleDeg != 60.0 || !saved.SingleForm {
		t.Fatalf("threadmill fields not preserved: %+v", saved)
	}

	// Verify persistence across reopen.
	c.Close()
	c2, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	reloaded, err := c2.GetTool(8)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Kind != "threadmill" || reloaded.PitchMM != 1.25 || reloaded.PitchMinMM != 0.5 || reloaded.TipAngleDeg != 60.0 || !reloaded.SingleForm {
		t.Fatalf("threadmill fields did not persist: %+v", reloaded)
	}

	// Validation of threadmill / geometry fields.
	badCases := []struct {
		name   string
		mutate func(*ToolDefinition)
	}{
		{"negative pitch", func(d *ToolDefinition) { d.PitchMM = -0.5 }},
		{"pitch too large", func(d *ToolDefinition) { d.PitchMM = 25.1 }},
		{"pitch NaN", func(d *ToolDefinition) { d.PitchMM = math.NaN() }},
		{"negative pitch min", func(d *ToolDefinition) { d.PitchMinMM = -0.1 }},
		{"pitch min too large", func(d *ToolDefinition) { d.PitchMinMM = 26 }},
		{"pitch min exceeds pitch", func(d *ToolDefinition) { d.PitchMM = 1.0; d.PitchMinMM = 1.5 }},
		{"negative tip angle", func(d *ToolDefinition) { d.TipAngleDeg = -1 }},
		{"tip angle over 180", func(d *ToolDefinition) { d.TipAngleDeg = 181 }},
		{"tip angle NaN", func(d *ToolDefinition) { d.TipAngleDeg = math.NaN() }},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			d := tm
			tc.mutate(&d)
			if _, err := c2.UpsertTool(d); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestReviewJobMultiToolDiagnostics(t *testing.T) {
	ctx := context.Background()
	c, _ := openMachiningController(t, simulator.Faults{
		ToolNumber: intPtr(1),
		ToolOffset: floatPtr(-10),
	})
	setupProfile(t, c)

	// Verify cover input so machiningState passes cleanly.
	check, err := c.BeginInputCheck(ctx, "cover")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.SampleInput(ctx, check.ID, "closed"); err != nil {
		t.Fatal(err)
	}
	// Mount fixed jaw, seat stock, fit adjustable jaw, and save workspace.
	s, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	prevFixed, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
	if err != nil {
		t.Fatal(err)
	}
	prevStock, err := workspace.PreviewJaws(workspace.JawRequest{Setup: prevFixed.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	s = prevStock.Setup
	adj, err := workspace.SearchJaws(workspace.JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if err != nil || len(adj.Candidates) == 0 {
		t.Fatalf("SearchJaws failed: err=%v problems=%v", err, adj.Problems)
	}
	s.Vises[0].Jaws.Adjustable = adj.Candidates[0].Adjustable
	s, err = c.SaveWorkspace(s)
	if err != nil {
		t.Fatal(err)
	}
	// Set G54 at the stock front-left top corner in machine coordinates so moves at Z=15..11 stay clear of stock and fixtures.
	lo, hi := workspace.StockBox(s.Stock).Bounds()
	plateOrigin := workspace.Pose{Position: workspace.Vec3{-300, -200, -110}}
	g54 := plateOrigin.Apply(workspace.Vec3{lo[0], lo[1], hi[2]})
	if err := c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		return c.ack(tx, setStockOrigin, "G10 L2 P1 X"+formatReviewCoord(g54[0])+" Y"+formatReviewCoord(g54[1])+" Z"+formatReviewCoord(g54[2])+" R0")
	}); err != nil {
		t.Fatal(err)
	}
	measBytes, err := json.Marshal(StockReading{
		Plan: StockReview{
			Plate:    plateOrigin,
			ProbeTLO: 0,
		},
		G54: &g54,
	})
	if err != nil {
		t.Fatal(err)
	}
	origBytes, err := json.Marshal(AppliedOrigin{
		MeasurementID: "meas-1",
		Revision:      s.Revision,
		G54:           g54,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	if err := c.store.save(&Record{ID: "meas-1", Kind: "stock-reading", State: "completed", Result: measBytes}); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	if err := c.store.save(&Record{ID: "orig-1", Kind: "stock-origin", State: "completed", Result: origBytes}); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()

	// Register T1 and T2 in tool library, with LastMeasuredTLO on T2.
	t1 := ToolDefinition{
		Number: 1, Name: "3mm Rougher", Kind: "endmill",
		DiameterMM: 3, FluteLengthMM: 10, StickoutMM: 20, Flutes: 2,
		HolderDiameterMM: 16, HolderLengthMM: 25, Material: "carbide",
	}
	t2 := ToolDefinition{
		Number: 2, Name: "2mm Finisher", Kind: "ballnose",
		DiameterMM: 2, FluteLengthMM: 8, StickoutMM: 18, Flutes: 2, CornerRadiusMM: 1,
		HolderDiameterMM: 16, HolderLengthMM: 25, Material: "carbide",
	}
	if _, err := c.UpsertTool(t1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpsertTool(t2); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordToolCalibration(2, -12.5); err != nil {
		t.Fatal(err)
	}

	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 X30 Y10 Z12 F300",
		"M5",
		"M6 T1",
		"M3 S12000",
		"G1 X35 Y10 Z12 F300",
		"M5",
		"M6 T2",
		"M3 S16000",
		"G0 Z15",
		"G0 X10 Y10",
		"G1 X30 Y10 Z11 F400",
		"M5",
		"M30",
	}, "\n") + "\n"

	op, err := c.Prepare(ctx, "multi.nc", []byte(prog), "review-multi-key")
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	until(t, c, op.ID, "completed")

	review, err := c.ReviewJob(ctx, op.JobID)
	if err != nil {
		t.Fatalf("ReviewJob failed: %v", err)
	}
	if !review.MultiTool {
		t.Fatalf("expected MultiTool=true, got %+v", review)
	}
	if !review.Program.GeometryComplete {
		t.Fatalf("expected Program.GeometryComplete=true for multi-tool job, got issues=%+v", review.Program.Issues)
	}
	if len(review.Problems) != 0 {
		t.Fatalf("expected ReviewJob to pass without blocking problems, got problems=%v diags=%+v", review.Problems, review.Diagnostics)
	}
	if review.ID == "" {
		t.Fatalf("expected ReviewJob to issue preview ID when problems is empty")
	}

	hasInfoT2 := false
	hasWarnPending := false
	for _, d := range review.Diagnostics {
		if d.Severity == SeverityInfo && strings.Contains(d.Message, "T2") && strings.Contains(d.Message, "-12.500") {
			hasInfoT2 = true
		}
		if d.Severity == SeverityWarning && strings.Contains(d.Message, "M490.2") {
			hasWarnPending = true
		}
	}
	if !hasInfoT2 {
		t.Fatalf("expected info diagnostic with T2 stored TLO estimated Z bounds, got %+v", review.Diagnostics)
	}
	if !hasWarnPending {
		t.Fatalf("expected warning diagnostic about M490.2 post-M6 Z soft limits, got %+v", review.Diagnostics)
	}
}
