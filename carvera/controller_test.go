package carvera

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func machine(t *testing.T, f simulator.Faults) *Controller {
	t.Helper()
	c, e := Open(context.Background(), Config{Timeout: time.Second, PollInterval: time.Hour, SimulatorFaults: f})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(c.Close)
	return c
}
func until(t *testing.T, c *Controller, id string, states ...string) Record {
	t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		r, e := c.Record(id)
		if e != nil {
			t.Fatal(e)
		}
		for _, state := range states {
			if r.State == state {
				return r
			}
		}
		if r.State == "failed" || r.State == "unknown" {
			t.Fatalf("unexpected outcome: %+v", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := c.Record(id)
	t.Fatalf("timed out waiting for %v: %+v", states, r)
	return Record{}
}
func prepared(t *testing.T, c *Controller) Record {
	t.Helper()
	op, e := c.Prepare(context.Background(), "job.nc", []byte("G1 X1 F100\n"), newID())
	if e != nil {
		t.Fatal(e)
	}
	until(t, c, op.ID, "completed")
	return until(t, c, op.JobID, "ready")
}
func TestStatusIdentityReconnect(t *testing.T) {
	c := machine(t, simulator.Faults{Fragment: 1})
	s, e := c.Refresh(context.Background())
	if e != nil || s.Stale || s.Report.State != "Idle" {
		t.Fatal(s, e)
	}
	id, e := c.Identity(context.Background())
	if e != nil || !strings.HasPrefix(id["model"], "CA1") {
		t.Fatal(id, e)
	}
	c.sim.Disconnect()
	time.Sleep(30 * time.Millisecond)
	if !c.Status().Stale {
		t.Fatal("disconnected status is not stale")
	}
	time.Sleep(300 * time.Millisecond)
	s, e = c.Refresh(context.Background())
	if e != nil || s.Generation <= 1 {
		t.Fatal(s, e)
	}
}
func TestFileRoundTripRetryAndOwnership(t *testing.T) {
	c := machine(t, simulator.Faults{Fragment: 3, RetryUploadPacket: 2})
	data := bytes.Repeat([]byte("abcdefgh\n"), 2000)
	f, e := c.Upload(context.Background(), "test.txt", data)
	if e != nil || !f.Verified {
		t.Fatal(f, e)
	}
	list, e := c.ListFiles(context.Background())
	if e != nil || len(list) != 1 {
		t.Fatal(list, e)
	}
	read, e := c.Download(context.Background(), f.Path)
	if e != nil || !bytes.Equal(read, data) {
		t.Fatal("readback", e)
	}
	if e = c.Delete(context.Background(), "/sd/config.txt"); e == nil {
		t.Fatal("unowned deletion allowed")
	}
	if e = c.Delete(context.Background(), f.Path); e != nil {
		t.Fatal(e)
	}
	list, e = c.ListFiles(context.Background())
	if e != nil || len(list) != 0 {
		t.Fatal(list, e)
	}
}
func TestStationaryBoundary(t *testing.T) {
	for _, cap := range []Capability{ReadOnly, Storage} {
		t.Run(string(cap), func(t *testing.T) {
			sim, e := simulator.Start(simulator.Faults{})
			if e != nil {
				t.Fatal(e)
			}
			defer sim.Close()
			c, e := Open(context.Background(), Config{Target: sim.Address(), Capability: cap, PollInterval: time.Hour, Timeout: time.Second})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			ctx := context.Background()
			if _, e = c.Refresh(ctx); e != nil {
				t.Fatal(e)
			}
			if _, e = c.Identity(ctx); e != nil {
				t.Fatal(e)
			}
			for _, cmd := range []string{"?", "version\nM3", "G0 X1", "reset", "$X", "M3"} {
				if _, e = c.Command(ctx, cmd); !errors.Is(e, ErrForbidden) {
					t.Fatal(cmd, e)
				}
			}
			for _, action := range []string{"hold", "resume", "halt"} {
				if _, e = c.Control(ctx, action); !errors.Is(e, ErrForbidden) {
					t.Fatal(action, e)
				}
			}
			if _, e = c.StartJob(ctx, "absent", "key"); !errors.Is(e, ErrForbidden) {
				t.Fatal(e)
			}
			if _, e = c.Probe(ctx, ProbeSpec{}, "key"); !errors.Is(e, ErrForbidden) {
				t.Fatal(e)
			}
			if cap == ReadOnly {
				if _, e = c.Upload(ctx, "test.txt", []byte("test")); !errors.Is(e, ErrForbidden) {
					t.Fatal(e)
				}
			} else {
				f, e := c.Upload(ctx, "test.txt", []byte("never executed\n"))
				if e != nil {
					t.Fatal(e)
				}
				if e = c.Delete(ctx, f.Path); e != nil {
					t.Fatal(e)
				}
			}
			for _, cmd := range sim.Commands() {
				if strings.HasPrefix(cmd, "play ") || strings.HasPrefix(cmd, "G") || cmd == "realtime:18" {
					t.Fatal("stationary command escaped", cmd)
				}
			}
		})
	}
}
func TestUnsafeConfigurationsAndInput(t *testing.T) {
	if _, e := Open(context.Background(), Config{Target: "127.0.0.1:1", Capability: Simulation}); e == nil {
		t.Fatal("simulation capability attached to arbitrary target")
	}
	c := machine(t, simulator.Faults{})
	for _, name := range []string{"../config.txt", "a\nM3", "bad.lz", "a;b"} {
		if _, e := c.Upload(context.Background(), name, []byte("test")); e == nil {
			t.Fatal(name)
		}
	}
	for _, cmd := range []string{"?\nM3", "?;M3", "M3\r", "M3\x00"} {
		if _, e := c.Command(context.Background(), cmd); e == nil {
			t.Fatal(cmd)
		}
	}
}
func TestJobLifecycleIdempotency(t *testing.T) {
	c := machine(t, simulator.Faults{StartDelay: 150 * time.Millisecond, JobDuration: time.Second})
	ctx := context.Background()
	job := prepared(t, c)
	op, e := c.StartJob(ctx, job.ID, "one")
	if e != nil {
		t.Fatal(e)
	}
	again, e := c.StartJob(ctx, job.ID, "one")
	if e != nil || again.ID != op.ID {
		t.Fatal(again, e)
	}
	time.Sleep(50 * time.Millisecond)
	j, _ := c.Record(job.ID)
	if j.State == "completed" {
		t.Fatal("Idle before deferred start was treated as completion")
	}
	until(t, c, job.ID, "running")
	if _, e = c.JobAction(ctx, job.ID, "pause"); e != nil {
		t.Fatal(e)
	}
	until(t, c, job.ID, "paused")
	if _, e = c.JobAction(ctx, job.ID, "resume"); e != nil {
		t.Fatal(e)
	}
	until(t, c, op.ID, "completed")
	count := 0
	for _, cmd := range c.sim.Commands() {
		if strings.HasPrefix(cmd, "play ") {
			count++
		}
	}
	if count != 1 {
		t.Fatal("start sent", count, "times")
	}
}
func TestJobRefusalDisconnectAndCancel(t *testing.T) {
	for _, scenario := range []string{"refused", "disconnect", "cancel", "halt", "tool"} {
		t.Run(scenario, func(t *testing.T) {
			c := machine(t, simulator.Faults{JobDuration: time.Second})
			job := prepared(t, c)
			f := simulator.Faults{JobDuration: time.Second}
			if scenario == "refused" {
				f.RefuseStart = true
			}
			if scenario == "disconnect" {
				f.DropCommand = "play " + job.File
			}
			if scenario == "tool" {
				f.ManualToolChange = true
			}
			c.sim.SetFaults(f)
			op, e := c.StartJob(context.Background(), job.ID, "start")
			if e != nil {
				t.Fatal(e)
			}
			switch scenario {
			case "refused":
				until(t, c, op.ID, "failed")
			case "disconnect":
				until(t, c, op.ID, "unknown")
			case "cancel":
				until(t, c, job.ID, "running")
				if _, e = c.JobAction(context.Background(), job.ID, "cancel"); e != nil {
					t.Fatal(e)
				}
				until(t, c, op.ID, "canceled")
			case "halt":
				until(t, c, job.ID, "running")
				if _, e = c.Control(context.Background(), "halt"); e != nil {
					t.Fatal(e)
				}
				until(t, c, op.ID, "halted")
			case "tool":
				until(t, c, job.ID, "tool_change_wait")
				if _, e = c.JobAction(context.Background(), job.ID, "resume"); e != nil {
					t.Fatal(e)
				}
				until(t, c, op.ID, "completed")
			}
		})
	}
}
func spec() ProbeSpec {
	return ProbeSpec{Axis: "Z", Direction: -1, Travel: 10, Feed: 60, Retract: 2, Units: "mm", CoordinateFrame: "G54", Tool: "wired-touchplate"}
}
func TestProbes(t *testing.T) {
	for _, scenario := range []string{"success", "no-contact", "triggered", "malformed", "timeout", "disconnect", "halt"} {
		t.Run(scenario, func(t *testing.T) {
			f := simulator.Faults{Probe: scenario}
			if scenario == "halt" {
				f.Probe = "timeout"
			}
			c := machine(t, f)
			op, e := c.Probe(context.Background(), spec(), "probe")
			if e != nil {
				t.Fatal(e)
			}
			if scenario == "halt" {
				until(t, c, op.ID, "running")
				time.Sleep(30 * time.Millisecond)
				start := time.Now()
				if _, e = c.Control(context.Background(), "halt"); e != nil {
					t.Fatal(e)
				}
				if time.Since(start) > 200*time.Millisecond {
					t.Fatal("halt blocked behind probe")
				}
			}
			want := "failed"
			if scenario == "success" {
				want = "completed"
			}
			if scenario == "timeout" || scenario == "disconnect" || scenario == "halt" {
				want = "unknown"
			}
			until(t, c, op.ID, want)
			if scenario != "success" {
				for _, cmd := range c.sim.Commands() {
					if strings.HasPrefix(cmd, "G0 ") || strings.HasPrefix(cmd, "G1 ") {
						t.Fatal("automatic retract after failure", cmd)
					}
				}
			}
		})
	}
}
func TestReadbackMismatchAndTransferDisconnect(t *testing.T) {
	for _, f := range []simulator.Faults{{CorruptDownload: true}, {DropUploadPacket: 1}} {
		c := machine(t, f)
		file, e := c.Upload(context.Background(), "test.txt", []byte("verification"))
		if e == nil || file.Verified {
			t.Fatal(file, e)
		}
	}
}
func TestStaleIdleCannotPermitWrite(t *testing.T) {
	c := machine(t, simulator.Faults{})
	if _, e := c.Refresh(context.Background()); e != nil {
		t.Fatal(e)
	}
	c.sim.SetFaults(simulator.Faults{SilentStatus: true})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, e := c.Upload(ctx, "test.txt", []byte("test")); e == nil {
		t.Fatal("stale idle permitted upload")
	}
	for _, cmd := range c.sim.Commands() {
		if strings.HasPrefix(cmd, "upload ") {
			t.Fatal(cmd)
		}
	}
}
func TestPersistenceNoReplay(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state.db")
	s, e := openStore(db, "simulator")
	if e != nil {
		t.Fatal(e)
	}
	r := Record{ID: "pending", Kind: "job", State: "starting", RequestedAction: "start"}
	if e = s.save(&r); e != nil {
		t.Fatal(e)
	}
	s.close()
	c, e := Open(context.Background(), Config{Database: db, PollInterval: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	saved, e := c.Record("pending")
	if e != nil || saved.State != "unknown" {
		t.Fatal(saved, e)
	}
	if len(c.sim.Commands()) != 0 {
		t.Fatal("startup emitted commands", c.sim.Commands())
	}
}
func TestEventsGapAndSlowConsumer(t *testing.T) {
	b := NewEvents()
	ch, cancel, _ := b.Subscribe(0)
	defer cancel()
	for i := 0; i < 600; i++ {
		b.Publish("test", fmt.Sprint(i))
	}
	count := 0
	for range ch {
		count++
	}
	if count != 512 {
		t.Fatal(count)
	}
	_, done, gap := b.Subscribe(1)
	defer done()
	if !gap {
		t.Fatal("history gap not signaled")
	}
}
