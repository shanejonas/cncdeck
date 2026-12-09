package carvera

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestToolChangeSurvivesBriefStatusSilence(t *testing.T) {
	tool, target, tlo := 2, -1, 25.642
	f := simulator.Faults{
		Version:      "2.2.0c",
		MotionDelay:  25 * time.Millisecond,
		ToolNumber:   &tool,
		TargetTool:   &target,
		ToolOffset:   &tlo,
		StockFixture: &simulator.StockFixture{},
		ConfigText:   "soft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
	}
	sim, err := simulator.Start(f)
	if err != nil {
		t.Fatalf("Start simulator: %v", err)
	}
	defer sim.Close()

	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Target:                 sim.Address(),
		Capability:             Machining,
		ExpectedModel:          "CA1, 2, 0, 0",
		ExpectedFirmware:       "2.2.0c",
		Database:               filepath.Join(dir, "state.db"),
		ConfigurationDirectory: filepath.Join(dir, "cfg"),
		Timeout:                2 * time.Second,
		PollInterval:           time.Hour,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cfgBackup, err := c.BackupConfiguration(ctx)
	if err != nil {
		t.Fatalf("BackupConfiguration: %v", err)
	}
	if _, err := c.SaveProfile(ctx, cfgBackup.ID); err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}

	genBefore := c.Status().Generation
	rec, err := c.PrepareTool(ctx, 999990, true)
	if err != nil {
		t.Fatalf("PrepareTool(999990): %v", err)
	}

	// Wait until the machine enters tool_change_wait (State: Tool).
	waitTool := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitTool) {
		records, _ := c.StockRecords()
		if cur, ok := records["cutter"]; ok && cur != nil && cur.ID == rec.ID && cur.State == "tool_change_wait" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Simulate a 2.6 s status-reply silence (> 2 s c.cfg.Timeout) right as the
	// user confirms the tool change, then resume status replies.
	pendingTarget := 999990
	f.TargetTool = &pendingTarget
	f.SilentStatus = true
	sim.SetFaults(f)

	time.Sleep(2600 * time.Millisecond)

	f.SilentStatus = false
	sim.SetFaults(f)

	if res, err := c.ConfirmCutter(ctx, true); err != nil || !res["accepted"] {
		t.Fatalf("ConfirmCutter after brief status silence: res=%+v err=%v", res, err)
	}

	// Tool change must complete cleanly on the SAME TCP generation without context deadline exceeded.
	waitDone := time.Now().Add(8 * time.Second)
	for time.Now().Before(waitDone) {
		records, _ := c.StockRecords()
		if cur, ok := records["cutter"]; ok && cur != nil && cur.ID == rec.ID {
			if cur.State == "completed" {
				if c.Status().Generation != genBefore {
					t.Fatalf("TCP generation dropped during tool change: before=%d after=%d", genBefore, c.Status().Generation)
				}
				return
			}
			if cur.State == "failed" || cur.State == "unknown" {
				t.Fatalf("tool change failed after brief status silence: state=%s err=%s", cur.State, cur.Error)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for tool change completion")
}
