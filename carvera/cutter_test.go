package carvera

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cncdeck/protocol"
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

func TestJobSurvivesMidJobToolChangeAndRunStatusSilence(t *testing.T) {
	tool, target, tlo := 11, -1, -10.0
	f := simulator.Faults{
		Version:      "2.2.0c",
		MotionDelay:  20 * time.Millisecond,
		ToolNumber:   &tool,
		TargetTool:   &target,
		ToolOffset:   &tlo,
		StockFixture: &simulator.StockFixture{},
		ConfigText:   "soft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
	}
	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Capability:             Simulation,
		SimulatorFaults:        f,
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

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	prog := "G21 G90 G54 G17\nM6 T11\nM3 S12000\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F120\nG1 X20 Y10 F400\nG0 Z10\nM5\nM6 T1\nM3 S12000\nG0 Z10\nG1 Z-1 F120\nG0 Z10\nM5\nM30\n"
	prep, err := c.Prepare(ctx, "multitool-silence.nc", []byte(prog), "mt-silence-prep")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	until(t, c, prep.ID, "completed")
	genBefore := c.Status().Generation

	startOp, err := c.StartJob(ctx, prep.JobID, "mt-silence-start")
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}

	// Wait for mid-job M6 T1 manual tool change pause.
	until(t, c, prep.JobID, "tool_change_wait")

	// Resume from tool change and immediately inject a 2.6 s status silence (> 2 s Timeout)
	// simulating Carvera Air blocking '?' replies during M490.2 tool-length probing.
	if _, err := c.JobAction(ctx, prep.JobID, "resume"); err != nil {
		t.Fatalf("JobAction(resume) from tool_change_wait: %v", err)
	}
	f.SilentStatus = true
	c.sim.SetFaults(f)
	time.Sleep(2600 * time.Millisecond)
	f.SilentStatus = false
	c.sim.SetFaults(f)

	until(t, c, prep.JobID, "completed")
	until(t, c, startOp.ID, "completed")
	if c.Status().Generation != genBefore {
		t.Fatalf("TCP generation dropped during job status silence: before=%d after=%d", genBefore, c.Status().Generation)
	}
}

func TestTransferTimeoutScalesWithFileSize(t *testing.T) {
	if got := transferTimeout(0); got != 2*time.Minute {
		t.Fatalf("transferTimeout(0) = %v, want 2m", got)
	}
	if got := transferTimeout(4_600_000); got < 10*time.Minute || got > 15*time.Minute {
		t.Fatalf("transferTimeout(4.6MB) = %v, want between 10m and 15m", got)
	}
	if got := transferTimeout(32 * 1024 * 1024); got != 30*time.Minute {
		t.Fatalf("transferTimeout(32MB) = %v, want 30m cap", got)
	}
}

func TestToolChangeRunStateConsoleGate(t *testing.T) {
	c := &Controller{owner: make(chan struct{}, 1)}
	c.owner <- struct{}{}

	// Run with Feed==0, Spindle==0 (e.g. M490.2/M491 pause) MUST NOT allow console commands.
	probePause := &protocol.Report{
		State:    "Run",
		Feed:     []float64{0, 1000, 100},
		Spindle:  []float64{0, 0, 100},
		Progress: []float64{0, 0, 0, 0},
	}
	if c.stateAllowsConsole(probePause) {
		t.Fatal("expected stateAllowsConsole=false during Run with Spindle=0")
	}

	// Stationary spindle-on MDI (Spindle>0, Feed==0, no SD job, no tool change) IS allowed.
	spindleMDI := &protocol.Report{
		State:    "Run",
		Feed:     []float64{0, 1000, 100},
		Spindle:  []float64{10000, 10000, 100},
		Progress: []float64{0, 0, 0, 0},
	}
	if !c.stateAllowsConsole(spindleMDI) {
		t.Fatal("expected stateAllowsConsole=true for stationary spindle-on MDI")
	}

	// Even if spindle were non-zero, an active tool change MUST forbid console access in Run.
	c.toolChangeRunning = true
	if c.stateAllowsConsole(spindleMDI) {
		t.Fatal("expected stateAllowsConsole=false when toolChangeRunning is true")
	}
}

func TestToolChangeStateMachineSettledIdleLongSwapAndModalRetry(t *testing.T) {
	origStartTimeout := toolChangeStartTimeout
	toolChangeStartTimeout = 350 * time.Millisecond
	t.Cleanup(func() { toolChangeStartTimeout = origStartTimeout })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	var (
		mu              sync.Mutex
		statusQueue     []string
		defaultStatus   = "<Idle|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:1,-10.000,-1|C:0,0,0,1|R:0.000>"
		m4902Seen       bool
		modalCalls      int
		modalBlankLimit = 0 // set once M490.2 runs to test both $G 4x retry and post-probe retry
		modalDuringRun  bool
		activeTool      = 1
		currentMeas     = -100.0
		refMeas         = -90.0
		tloVal          = -10.0
		inRunState      bool
	)

	sendFrame := func(conn net.Conn, typ byte, body string) {
		raw, _ := protocol.Encode(protocol.Frame{Type: typ, Data: []byte(body)})
		_, _ = conn.Write(raw)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(cn net.Conn) {
				defer cn.Close()
				var dec protocol.Decoder
				buf := make([]byte, 4096)
				for {
					n, err := cn.Read(buf)
					if err != nil {
						return
					}
					for _, f := range dec.Feed(buf[:n]) {
						switch f.Type {
						case protocol.Realtime:
							if string(f.Data) == "?" {
								mu.Lock()
								st := defaultStatus
								if len(statusQueue) > 0 {
									st = statusQueue[0]
									statusQueue = statusQueue[1:]
								}
								inRunState = strings.HasPrefix(st, "<Run|")
								mu.Unlock()
								sendFrame(cn, protocol.Status, st)
							}
						case protocol.Command:
							cmd := strings.TrimSpace(string(f.Data))
							switch {
							case cmd == "model":
								sendFrame(cn, protocol.Text, "model = CA1, 2, 0, 0\n")
							case cmd == "version":
								sendFrame(cn, protocol.Text, "version = 2.2.0c\n")
							case cmd == "diagnose":
								sendFrame(cn, protocol.Diagnostic, "{S:0|L:0|P:0,0|I:0|E:0,0,0,0,0,1|G:0,0,0,0}\n")
							case cmd == "G28.6":
								sendFrame(cn, protocol.Text, "X:1 Y:1 Z:1\nok\n")
							case cmd == "$G":
								mu.Lock()
								if inRunState {
									modalDuringRun = true
								}
								modalCalls++
								callNum := modalCalls
								blankLimit := modalBlankLimit
								tool := activeTool
								mu.Unlock()
								if blankLimit > 0 && callNum <= blankLimit {
									sendFrame(cn, protocol.Text, "ok\n")
								} else {
									sendFrame(cn, protocol.Text, fmt.Sprintf("[G0 G54 G17 G21 G90 G94 M0 M5 M9 T%d F0. S0.]\nok\n", tool))
								}
							case cmd == "$#":
								mu.Lock()
								tlo := tloVal
								mu.Unlock()
								sendFrame(cn, protocol.Text, fmt.Sprintf("[G54:0.000,0.000,0.000]\n[G92:0.000,0.000,0.000]\n[TLO:%.4f]\nok\n", tlo))
							case cmd == "M493.4":
								mu.Lock()
								cur, ref := currentMeas, refMeas
								mu.Unlock()
								sendFrame(cn, protocol.Text, fmt.Sprintf("current tool offset [%.4f] , reference tool offset [%.4f]\nTool setter position (MCS): X[-10.000] Y[-20.000] Z[-100.000]\nok\n", cur, ref))
							case cmd == "M6 T32":
								mu.Lock()
								// Pre-Tool Run (moving to change pos), then Tool wait, then a transient
								// Idle frame with old tool after >startDeadline, then back to Tool wait.
								statusQueue = []string{
									"<Run|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:1,-10.000,32|C:0,0,0,1|R:0.000>",
									"<Tool|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:1,-10.000,32|C:0,0,0,1|R:0.000>",
									"<Idle|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:1,-10.000,32|C:0,0,0,1|R:0.000>",
								}
								defaultStatus = "<Tool|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:1,-10.000,32|C:0,0,0,1|R:0.000>"
								mu.Unlock()
								sendFrame(cn, protocol.Text, "ok\n")
							case cmd == "M490.2":
								mu.Lock()
								m4902Seen = true
								activeTool = 32
								currentMeas = -102.5
								refMeas = -90.0
								tloVal = -12.5
								// Trigger 5 blank $G replies after settling:
								// First inspectTools attempt consumes 4 blank $G replies and fails with transient error,
								// then post-probe retry's first $G consumes #5 (blank) and succeeds on retry #2!
								modalCalls = 0
								modalBlankLimit = 5
								statusQueue = []string{
									// Post-Tool Run with Feed=0, Spindle=0 (M490.2 probing pause).
									"<Run|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:1,-10.000,32|C:0,0,0,1|R:0.000>",
									// Unsettled Idle with ATC active flag A:1 (must not trigger inspection).
									"<Idle|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:32,-12.500,-1|A:1|C:0,0,0,1|R:0.000>",
									// Single settled Idle followed by a Run blip (debounce must reset!).
									"<Idle|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:32,-12.500,-1|C:0,0,0,1|R:0.000>",
									"<Run|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:32,-12.500,-1|C:0,0,0,1|R:0.000>",
								}
								defaultStatus = "<Idle|MPos:-10.000,-10.000,-5.000|WPos:-10.000,-10.000,-5.000|F:0,1000,100|S:0,0,100|T:32,-12.500,-1|C:0,0,0,1|R:0.000>"
								mu.Unlock()
								sendFrame(cn, protocol.Text, "ok\n")
							default:
								sendFrame(cn, protocol.Text, "ok\n")
							}
						}
					}
				}
			}(conn)
		}
	}()

	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Target:                 ln.Addr().String(),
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

	// Seed a saved profile + current-configuration directly so machiningState finds them without downloading config.txt.
	xMin, yMin, zMin := -302.0, -212.0, -121.0
	prof := MachineProfile{
		Target:              ln.Addr().String(),
		Protocol:            "framed",
		Model:               "CA1, 2, 0, 0",
		Firmware:            "2.2.0c",
		ConfigurationSHA256: "test-sha",
		Fingerprint:         "test-fp",
		Axes: map[string]AxisLimits{
			"X": {Minimum: &xMin},
			"Y": {Minimum: &yMin},
			"Z": {Minimum: &zMin},
		},
	}
	cfgSnap := Configuration{
		ID:     "cfg-test",
		SHA256: "test-sha",
	}
	c.mu.Lock()
	if err := c.store.setSetting("current-configuration", cfgSnap); err != nil {
		c.mu.Unlock()
		t.Fatalf("save current-configuration: %v", err)
	}
	if err := c.store.setSetting("profile", prof); err != nil {
		c.mu.Unlock()
		t.Fatalf("save profile: %v", err)
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	rec, err := c.PrepareTool(ctx, 32, true)
	if err != nil {
		t.Fatalf("PrepareTool(32): %v", err)
	}

	// Wait until tool_change_wait is entered, then wait PAST toolChangeStartTimeout
	// to verify long manual swaps (even with a transient old-tool Idle frame) do not abort.
	waitTool := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitTool) {
		cur, _ := c.Record(rec.ID)
		if cur.State == "tool_change_wait" {
			break
		}
		if cur.State == "failed" || cur.State == "unknown" {
			t.Fatalf("PrepareTool failed before Tool wait: state=%s err=%s", cur.State, cur.Error)
		}
		time.Sleep(30 * time.Millisecond)
	}
	// Wait past toolChangeStartTimeout AND until the queued transient Idle frame has been polled,
	// proving long manual swaps with transient old-tool Idle frames do not abort.
	waitQueue := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitQueue) {
		mu.Lock()
		rem := len(statusQueue)
		mu.Unlock()
		if rem == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	time.Sleep(450 * time.Millisecond) // > 350ms toolChangeStartTimeout

	if res, err := c.ConfirmCutter(ctx, true); err != nil || !res["accepted"] {
		t.Fatalf("ConfirmCutter: res=%+v err=%v", res, err)
	}

	// Wait for completion.
	var finalRec Record
	waitDone := time.Now().Add(12 * time.Second)
	for time.Now().Before(waitDone) {
		cur, _ := c.Record(rec.ID)
		if cur.State == "completed" {
			finalRec = cur
			break
		}
		if cur.State == "failed" || cur.State == "unknown" {
			t.Fatalf("PrepareTool failed: state=%s err=%s obs=%+v", cur.State, cur.Error, cur.Observations)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if finalRec.State != "completed" {
		t.Fatalf("timed out waiting for PrepareTool completion")
	}

	mu.Lock()
	sawM4902 := m4902Seen
	sawModalInRun := modalDuringRun
	totalModal := modalCalls
	mu.Unlock()
	if !sawM4902 {
		t.Fatal("expected M490.2 to be dispatched")
	}
	if sawModalInRun {
		t.Fatal("$G was erroneously sent while machine was in Run state")
	}
	if totalModal < 6 {
		t.Fatalf("expected >= 6 $G calls across stepped + post-probe retries, got %d", totalModal)
	}

	var change CutterChange
	if err := json.Unmarshal(finalRec.Result, &change); err != nil || change.TLO == nil || *change.TLO != -12.5 {
		t.Fatalf("unexpected CutterChange result: %+v err=%v", change, err)
	}

	// Verify distinct pre-Tool and post-Tool transition messages.
	var sawMovePos, sawToolWait, sawMeasure bool
	for _, obs := range finalRec.Observations {
		if obs.State == "running" && obs.Detail == "Moving to tool-change position." {
			sawMovePos = true
		}
		if obs.State == "tool_change_wait" {
			sawToolWait = true
		}
		if obs.State == "running" && obs.Detail == "Measuring tool length." {
			sawMeasure = true
		}
	}
	if !sawMovePos || !sawToolWait || !sawMeasure {
		t.Fatalf("missing expected state transitions (move=%v wait=%v measure=%v): %+v", sawMovePos, sawToolWait, sawMeasure, finalRec.Observations)
	}
}
