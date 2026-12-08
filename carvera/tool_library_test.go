package carvera

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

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
