package carvera

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestSetupSheetCRUDAndOperationUpdates(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "setup_sheets.db")
	c, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	sheet, err := c.SaveSetupSheet(SetupSheet{
		Name:       "Bracket Rev B",
		PartNumber: "BRK-102-B",
		Material:   "6061-T6 Aluminum",
		Notes:      "Two-op vise workflow",
		Operations: []SetupOperation{
			{
				Order:         2,
				Name:          "Op 2 - Flip & Face",
				Workholding:   "Soft jaws",
				WCS:           "G55",
				StockSize:     [3]float64{60, 40, 12},
				RequiredTools: []int{999990, 2},
				ProbeNotes:    "Probe top and rear-left corner",
				ProgramName:   "op2_flip.nc",
			},
			{
				Order:         1,
				Name:          "Op 1 - Rough & Profile",
				Workholding:   "Mod Vise smooth jaws",
				StockSize:     [3]float64{60, 40, 14},
				RequiredTools: []int{999990, 1},
				ProbeNotes:    "Probe left-front corner G54",
				ProgramName:   "op1_rough.nc",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sheet.ID == "" || sheet.CreatedAt.IsZero() || sheet.UpdatedAt.IsZero() {
		t.Fatalf("expected ID and timestamps: %+v", sheet)
	}
	if len(sheet.Operations) != 2 {
		t.Fatalf("expected 2 operations, got %d", len(sheet.Operations))
	}
	// Operations must be sorted by Order, with defaults applied.
	if sheet.Operations[0].Order != 1 || sheet.Operations[0].WCS != "G54" || sheet.Operations[0].Status != SetupOpPending {
		t.Fatalf("unexpected op 1: %+v", sheet.Operations[0])
	}
	if sheet.Operations[1].Order != 2 || sheet.Operations[1].WCS != "G55" || sheet.Operations[1].Status != SetupOpPending {
		t.Fatalf("unexpected op 2: %+v", sheet.Operations[1])
	}

	select {
	case ev := <-events:
		if ev.Kind != "setup_sheet" {
			t.Fatalf("expected setup_sheet event, got %q", ev.Kind)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for setup_sheet event")
	}

	op1ID := sheet.Operations[0].ID

	// Update Op 1 -> in_progress -> completed.
	updated, err := c.UpdateSetupOperation(sheet.ID, op1ID, SetupOpInProgress, "job-abc", "Cutting Op 1")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Operations[0].Status != SetupOpInProgress || updated.Operations[0].JobID != "job-abc" || updated.Operations[0].Notes != "Cutting Op 1" || updated.Operations[0].CompletedAt != nil {
		t.Fatalf("unexpected in_progress op: %+v", updated.Operations[0])
	}

	completed, err := c.UpdateSetupOperation(sheet.ID, op1ID, SetupOpCompleted, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if completed.Operations[0].Status != SetupOpCompleted || completed.Operations[0].CompletedAt == nil || completed.Operations[0].JobID != "job-abc" || completed.Operations[0].Notes != "Cutting Op 1" {
		t.Fatalf("unexpected completed op: %+v", completed.Operations[0])
	}

	// Re-saving preserves CreatedAt.
	origCreated := completed.CreatedAt
	completed.Notes = "Revised notes"
	resaved, err := c.SaveSetupSheet(completed)
	if err != nil {
		t.Fatal(err)
	}
	if !resaved.CreatedAt.Equal(origCreated) || resaved.Notes != "Revised notes" {
		t.Fatalf("expected preserved CreatedAt: got %v want %v", resaved.CreatedAt, origCreated)
	}

	// Persistence across reopen.
	c.Close()
	c2, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	got, err := c2.GetSetupSheet(sheet.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Notes != "Revised notes" || got.Operations[0].Status != SetupOpCompleted || got.Operations[0].CompletedAt == nil {
		t.Fatalf("setup sheet did not persist: %+v", got)
	}

	list, err := c2.ListSetupSheets()
	if err != nil || len(list) != 1 || list[0].ID != sheet.ID {
		t.Fatalf("unexpected list: %+v err=%v", list, err)
	}

	// Delete sheet.
	if err := c2.DeleteSetupSheet(sheet.ID); err != nil {
		t.Fatal(err)
	}
	if err := c2.DeleteSetupSheet(sheet.ID); !errors.Is(err, ErrSetupSheetNotFound) {
		t.Fatalf("expected ErrSetupSheetNotFound, got %v", err)
	}
	if _, err := c2.GetSetupSheet(sheet.ID); !errors.Is(err, ErrSetupSheetNotFound) {
		t.Fatalf("expected ErrSetupSheetNotFound after delete, got %v", err)
	}
}

func TestSetupSheetValidation(t *testing.T) {
	c := machine(t, simulator.Faults{})

	if _, err := c.SaveSetupSheet(SetupSheet{Name: "   "}); err == nil {
		t.Fatal("accepted empty setup sheet name")
	}
	if _, err := c.SaveSetupSheet(SetupSheet{
		Name: "Bad WCS",
		Operations: []SetupOperation{
			{Name: "Op 1", WCS: "G53"},
		},
	}); err == nil {
		t.Fatal("accepted invalid WCS G53")
	}
	if _, err := c.SaveSetupSheet(SetupSheet{
		Name: "Bad Tool",
		Operations: []SetupOperation{
			{Name: "Op 1", WCS: "G54", RequiredTools: []int{500}},
		},
	}); err == nil {
		t.Fatal("accepted invalid required tool 500")
	}
	if _, err := c.SaveSetupSheet(SetupSheet{
		Name: "Duplicate Op ID",
		Operations: []SetupOperation{
			{ID: "dup", Name: "Op 1", WCS: "G54"},
			{ID: "dup", Name: "Op 2", WCS: "G55"},
		},
	}); err == nil {
		t.Fatal("accepted duplicate operation ID")
	}
	if _, err := c.UpdateSetupOperation("missing", "op", SetupOpCompleted, "", ""); !errors.Is(err, ErrSetupSheetNotFound) {
		t.Fatalf("expected ErrSetupSheetNotFound, got %v", err)
	}
	s, err := c.SaveSetupSheet(SetupSheet{
		Name:       "Valid",
		Operations: []SetupOperation{{ID: "op-1", Name: "Op 1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateSetupOperation(s.ID, "missing-op", SetupOpCompleted, "", ""); !errors.Is(err, ErrSetupOperationNotFound) {
		t.Fatalf("expected ErrSetupOperationNotFound, got %v", err)
	}
	if _, err := c.UpdateSetupOperation(s.ID, "op-1", "bogus", "", ""); err == nil {
		t.Fatal("accepted invalid operation status")
	}
}
