package carvera

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestCommunityJobPauseAndSpindleRestore(t *testing.T) {
	for _, wire := range []string{"framed", "legacy"} {
		t.Run(wire, func(t *testing.T) {
			c, err := Open(context.Background(), Config{Protocol: wire, PollInterval: time.Hour, SimulatorFaults: simulator.Faults{SpindleRPM: 1000, JobDuration: time.Second}})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			job := prepared(t, c)
			op, err := c.StartJob(context.Background(), job.ID, "start")
			if err != nil {
				t.Fatal(err)
			}
			until(t, c, job.ID, "running")
			if _, err = c.JobAction(context.Background(), job.ID, "pause"); err != nil {
				t.Fatal(err)
			}
			status, err := c.Refresh(context.Background())
			if err != nil || status.Report.Spindle[0] != 0 || status.Report.State != "Pause" {
				t.Fatal(status, err)
			}
			if _, err = c.JobAction(context.Background(), job.ID, "resume"); err != nil {
				t.Fatal(err)
			}
			status, err = c.Refresh(context.Background())
			if err != nil || status.Report.Spindle[0] != 1000 {
				t.Fatal(status, err)
			}
			until(t, c, op.ID, "completed")
		})
	}
}

func TestCommunityRefusesUnhomedFile(t *testing.T) {
	c := machine(t, simulator.Faults{Unhomed: true})
	job := prepared(t, c)
	op, err := c.StartJob(context.Background(), job.ID, "start")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, op.ID, "failed")
}

func TestTextFilesAcrossPacketSizesAndSequenceWrap(t *testing.T) {
	c, err := Open(context.Background(), Config{Protocol: "legacy", PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, size := range []int{128, 129, 8192, 8193, 256*8192 + 129} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(i * 31)
		}
		file, err := c.Upload(context.Background(), "test.bin", data)
		if err != nil {
			t.Fatal(size, err)
		}
		read, err := c.Download(context.Background(), file.Path)
		if err != nil || !bytes.Equal(data, read) {
			t.Fatal(size, err)
		}
		if err = c.Delete(context.Background(), file.Path); err != nil {
			t.Fatal(size, err)
		}
	}
}

func TestProbePreflightAndTimeBudget(t *testing.T) {
	plan, err := PlanProbe(spec())
	if err != nil || plan.TimeoutSeconds < 22 {
		t.Fatal(plan, err)
	}
	if strings.Contains(strings.Join(plan.AfterContact, " "), "G0 ") {
		t.Fatal("rapid retract")
	}
	wireless := spec()
	wireless.Tool = "wireless-probe"
	if _, err = PlanProbe(wireless); err == nil {
		t.Fatal("wireless tool not specified")
	}
	tool := 9999
	wireless.ExpectedTool = &tool
	c := machine(t, simulator.Faults{})
	op, err := c.Probe(context.Background(), wireless, "wrong-tool")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, op.ID, "failed")
	for _, cmd := range c.sim.Commands() {
		if strings.HasPrefix(cmd, "G38") || strings.HasPrefix(cmd, "M6") {
			t.Fatal(cmd)
		}
	}
	c2 := machine(t, simulator.Faults{ProbeInput: true})
	op, err = c2.Probe(context.Background(), spec(), "triggered")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c2, op.ID, "failed")
	for _, cmd := range c2.sim.Commands() {
		if strings.HasPrefix(cmd, "G38") {
			t.Fatal(cmd)
		}
	}
}

func TestProbeCanOutlastQueryTimeout(t *testing.T) {
	c, err := Open(context.Background(), Config{Timeout: 100 * time.Millisecond, PollInterval: time.Hour, SimulatorFaults: simulator.Faults{ProbeDelay: 300 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	op, err := c.Probe(context.Background(), spec(), "long-probe")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, op.ID, "completed")
}
