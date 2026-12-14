package carvera

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func moveSpec() MoveSpec {
	lo, hi := -10.0, 10.0
	return MoveSpec{Axis: "X", Distance: 1, Feed: 60, Units: "mm", CoordinateFrame: "machine", Minimum: &lo, Maximum: &hi}
}

func TestMotionBothProtocols(t *testing.T) {
	for _, wire := range []string{"framed", "legacy"} {
		t.Run(wire, func(t *testing.T) {
			ctx := context.Background()
			c, err := Open(ctx, Config{Protocol: wire, PollInterval: time.Hour, SimulatorFaults: simulator.Faults{Unhomed: true, Fragment: 3}})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			r, err := c.Readiness(ctx)
			if err != nil || r.Homed == nil || *r.Homed || r.MotionAllowed {
				t.Fatal(r, err)
			}
			if _, err = c.Move(ctx, moveSpec(), "unarmed"); err == nil {
				t.Fatal("unarmed move accepted")
			}
			r, err = c.ArmMotion(ctx)
			if err != nil || !r.Armed {
				t.Fatal(r, err)
			}
			home, err := c.Home(ctx, "home")
			if err != nil {
				t.Fatal(err)
			}
			until(t, c, home.ID, "completed")
			r, err = c.Readiness(ctx)
			if err != nil || !r.MotionAllowed {
				t.Fatal(r, err)
			}
			move, err := c.Move(ctx, moveSpec(), "move")
			if err != nil {
				t.Fatal(err)
			}
			until(t, c, move.ID, "completed")
			again, err := c.Move(ctx, moveSpec(), "move")
			if err != nil || again.ID != move.ID {
				t.Fatal(again, err)
			}
			count := 0
			for _, command := range c.sim.Commands() {
				if strings.HasPrefix(command, "G53 G1 ") {
					count++
				}
			}
			if count != 1 {
				t.Fatal("duplicate motion", c.sim.Commands())
			}
			if err = c.Reconnect(ctx); err != nil {
				t.Fatal(err)
			}
			r, err = c.Readiness(ctx)
			if err != nil || r.Armed || r.MotionAllowed {
				t.Fatal(r, err)
			}
			if _, err = c.Move(ctx, moveSpec(), "after-reconnect"); err == nil {
				t.Fatal("motion survived reconnect")
			}
		})
	}
}

func TestMotionPlansAndReadinessFailures(t *testing.T) {
	s := moveSpec()
	if _, err := PlanMove(s, 10); err == nil {
		t.Fatal("travel limit ignored")
	}
	for _, v := range []float64{0, 0.00001, 6} {
		s.Distance = v
		if _, err := PlanMove(s, 0); err == nil {
			t.Fatal(v)
		}
	}
	for _, fault := range []simulator.Faults{{EmergencyStop: true}, {SpindleRPM: 1000}, {Version: "unknown"}} {
		c := machine(t, fault)
		if _, err := c.ArmMotion(context.Background()); err == nil {
			t.Fatal("armed with failed inspection", fault)
		}
	}
	cOpen := machine(t, simulator.Faults{OpenCover: true})
	if r, err := cOpen.ArmMotion(context.Background()); err != nil || !r.MotionAllowed || r.CuttingAllowed {
		t.Fatalf("expected OpenCover to allow spindle-off motion but block cutting, got %+v err=%v", r, err)
	}
	c := machine(t, simulator.Faults{})
	if _, err := c.ArmMotion(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.sim.SetFaults(simulator.Faults{Version: "2.3.0c"})
	r, err := c.Readiness(context.Background())
	if err != nil || !r.IdentityChanged || r.Armed {
		t.Fatal(r, err)
	}
}

func TestNewOperationsStayDisabledOnHardware(t *testing.T) {
	for _, wire := range []string{"framed", "legacy"} {
		s, err := simulator.StartProtocol(wire, simulator.Faults{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		c, err := Open(context.Background(), Config{Target: s.Address(), Protocol: wire, Capability: Storage, PollInterval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err = c.Home(context.Background(), "h"); !errors.Is(err, ErrForbidden) {
			t.Fatal(err)
		}
		if _, err = c.Move(context.Background(), moveSpec(), "m"); !errors.Is(err, ErrForbidden) {
			t.Fatal(err)
		}
		if _, err = c.ArmMotion(context.Background()); !errors.Is(err, ErrForbidden) {
			t.Fatal(err)
		}
		if len(s.Commands()) != 0 {
			t.Fatal(s.Commands())
		}
		r, err := c.Readiness(context.Background())
		if err != nil || r.Homed == nil || !*r.Homed || r.MotionAllowed || r.LidClosed != nil {
			t.Fatal(r, err)
		}
	}
}

func TestHaltDuringStalledWrite(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	events := NewEvents()
	s := newSession("test", 5*time.Second, time.Second, events)
	s.conn = client
	s.generation = 1
	c := &Controller{cfg: Config{Capability: Simulation, Timeout: 5 * time.Second}, session: s, Events: events, store: &store{target: "simulator"}, dispatchGate: make(chan struct{}, 1), sequenceStop: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- c.dispatch(context.Background(), nil, rawCommand, "G1 X1") }()
	deadline := time.Now().Add(time.Second)
	for len(s.writeGate) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("write never started")
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	result, err := c.Control(context.Background(), "halt")
	if err == nil || result["transmitted"] != false || result["stopped_confirmed"] != false || time.Since(start) > time.Second {
		t.Fatal(result, err, time.Since(start))
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stalled writer was not interrupted")
	}
	if s.snapshot().Connected {
		t.Fatal("uncertain stream retained")
	}
}

func TestHaltPreventsMoveContinuation(t *testing.T) {
	for _, wire := range []string{"framed", "legacy"} {
		t.Run(wire, func(t *testing.T) {
			c, err := Open(context.Background(), Config{Protocol: wire, PollInterval: time.Hour, SimulatorFaults: simulator.Faults{MotionDelay: time.Second}})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, err = c.ArmMotion(context.Background()); err != nil {
				t.Fatal(err)
			}
			op, err := c.Move(context.Background(), moveSpec(), "move")
			if err != nil {
				t.Fatal(err)
			}
			until(t, c, op.ID, "running")
			time.Sleep(30 * time.Millisecond)
			if _, err = c.Control(context.Background(), "halt"); err != nil {
				t.Fatal(err)
			}
			until(t, c, op.ID, "unknown")
			for _, cmd := range c.sim.Commands() {
				if cmd == "M121" {
					t.Fatal("post-halt sequence command", cmd)
				}
			}
			r, err := c.Readiness(context.Background())
			if err != nil || r.Armed {
				t.Fatal(r, err)
			}
		})
	}
}
