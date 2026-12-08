package simulator

import (
	"fmt"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"cncdeck/protocol"
)

type testClient struct {
	t    *testing.T
	conn net.Conn
	dec  protocol.Decoder
}

func dialSim(t *testing.T, s *Server) *testClient {
	t.Helper()
	conn, err := net.DialTimeout("tcp", s.Address(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &testClient{t: t, conn: conn}
}

func (c *testClient) send(typ byte, data []byte) {
	c.t.Helper()
	wire, err := protocol.Encode(protocol.Frame{Type: typ, Data: data})
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.conn.Write(wire); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testClient) readFrame(timeout time.Duration) protocol.Frame {
	c.t.Helper()
	buf := make([]byte, 4096)
	deadline := time.Now().Add(timeout)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if err != nil {
			c.t.Fatalf("read frame failed: %v", err)
		}
		frames := c.dec.Feed(buf[:n])
		if len(frames) > 0 {
			return frames[0]
		}
	}
}

func (c *testClient) command(cmd string) string {
	c.t.Helper()
	c.send(protocol.Command, []byte(cmd))
	var out strings.Builder
	deadline := time.Now().Add(2 * time.Second)
	buf := make([]byte, 4096)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if err != nil {
			c.t.Fatalf("command %q read failed (got %q): %v", cmd, out.String(), err)
		}
		for _, f := range c.dec.Feed(buf[:n]) {
			if f.Type == protocol.Text {
				out.Write(f.Data)
			}
		}
		text := out.String()
		for _, line := range strings.Split(text, "\n") {
			l := strings.TrimSpace(line)
			if l == "ok" || strings.HasPrefix(strings.ToLower(l), "error") {
				return text
			}
		}
	}
}

func (c *testClient) status() protocol.Report {
	c.t.Helper()
	c.send(protocol.Realtime, []byte{'?'})
	deadline := time.Now().Add(2 * time.Second)
	buf := make([]byte, 4096)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if err != nil {
			c.t.Fatalf("status read failed: %v", err)
		}
		for _, f := range c.dec.Feed(buf[:n]) {
			if f.Type == protocol.Status {
				r, err := protocol.ParseReport(string(f.Data))
				if err != nil {
					c.t.Fatal(err)
				}
				return r
			}
		}
	}
}

func TestSimulatorWCSTable(t *testing.T) {
	s, err := Start(Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetPosition([3]float64{-100, -50, -10})
	c := dialSim(t, s)

	// Set G54 via G10 L2 P1 and G55 via G10 L2 P2, G59 via G10 L20 P6.
	if resp := c.command("G10 L2 P1 X-120.5000 Y-60.2500 Z-20.0000 R0"); !strings.Contains(resp, "ok") {
		t.Fatalf("G10 L2 P1 failed: %q", resp)
	}
	if resp := c.command("G10 L2 P2 X-10.0000 Y-20.0000 Z-5.0000"); !strings.Contains(resp, "ok") {
		t.Fatalf("G10 L2 P2 failed: %q", resp)
	}
	// At MPos (-100, -50, -10), G10 L20 P6 X5 Y10 Z2 sets G59 offset to (-105, -60, -12).
	if resp := c.command("G10 L20 P6 X5.0000 Y10.0000 Z2.0000"); !strings.Contains(resp, "ok") {
		t.Fatalf("G10 L20 P6 failed: %q", resp)
	}

	// Verify $# reports all six WCS entries accurately.
	offsets := c.command("$#")
	for _, want := range []string{
		"[G54:-120.5000,-60.2500,-20.0000,0,0,0]",
		"[G55:-10.0000,-20.0000,-5.0000,0,0,0]",
		"[G56:0.0000,0.0000,0.0000,0,0,0]",
		"[G57:0.0000,0.0000,0.0000,0,0,0]",
		"[G58:0.0000,0.0000,0.0000,0,0,0]",
		"[G59:-105.0000,-60.0000,-12.0000,0,0,0]",
	} {
		if !strings.Contains(offsets, want) {
			t.Fatalf("$# missing %s in:\n%s", want, offsets)
		}
	}

	// Switch to G55 and verify $G and WPos.
	if resp := c.command("G55"); !strings.Contains(resp, "ok") {
		t.Fatalf("G55 failed: %q", resp)
	}
	if modal := c.command("$G"); !strings.Contains(modal, " G55 ") {
		t.Fatalf("$G did not reflect G55: %q", modal)
	}
	r := c.status()
	if math.Abs(r.Work[0]-(-90)) > 1e-3 || math.Abs(r.Work[1]-(-30)) > 1e-3 || math.Abs(r.Work[2]-(-5)) > 1e-3 {
		t.Fatalf("unexpected G55 WPos: %v", r.Work)
	}

	// Switch to G59 and verify WPos matches G10 L20 values (5, 10, 2).
	if resp := c.command("G59"); !strings.Contains(resp, "ok") {
		t.Fatalf("G59 failed: %q", resp)
	}
	if modal := c.command("$G"); !strings.Contains(modal, " G59 ") {
		t.Fatalf("$G did not reflect G59: %q", modal)
	}
	r = c.status()
	if math.Abs(r.Work[0]-5) > 1e-3 || math.Abs(r.Work[1]-10) > 1e-3 || math.Abs(r.Work[2]-2) > 1e-3 {
		t.Fatalf("unexpected G59 WPos: %v", r.Work)
	}
}

func TestSimulatorOverrides(t *testing.T) {
	s, err := Start(Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := dialSim(t, s)

	r := c.status()
	if len(r.Feed) < 3 || r.Feed[2] != 100 || len(r.Spindle) < 3 || r.Spindle[2] != 100 {
		t.Fatalf("unexpected default overrides: F=%v S=%v", r.Feed, r.Spindle)
	}

	if resp := c.command("M220 S145"); !strings.Contains(resp, "ok") {
		t.Fatalf("M220 S145 failed: %q", resp)
	}
	if resp := c.command("M223 S80"); !strings.Contains(resp, "ok") {
		t.Fatalf("M223 S80 failed: %q", resp)
	}
	r = c.status()
	if r.Feed[2] != 145 || r.Spindle[2] != 80 {
		t.Fatalf("overrides not reflected in status: F=%v S=%v", r.Feed, r.Spindle)
	}

	// Out-of-range overrides are rejected.
	if resp := c.command("M220 S5"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected error for M220 S5, got %q", resp)
	}
	if resp := c.command("M220 S250"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected error for M220 S250, got %q", resp)
	}
	if resp := c.command("M223 S40"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected error for M223 S40, got %q", resp)
	}
	if resp := c.command("M223 S160"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected error for M223 S160, got %q", resp)
	}
}

func TestSimulatorPlaybackMotionAndMultiTool(t *testing.T) {
	s, err := Start(Faults{JobDuration: 400 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetPosition([3]float64{0, 0, 10})
	s.mu.Lock()
	s.files["/sd/headless-tests/multi.nc"] = []byte(strings.Join([]string{
		"G21 G90 G54",
		"G0 X-20 Y-10 Z5",
		"G1 X-60 Y-30 Z-2 F300",
		"M6 T3",
		"G1 X-100 Y-50 Z-4 F300",
		"M5",
	}, "\n"))
	s.mu.Unlock()

	c := dialSim(t, s)
	c.send(protocol.Command, []byte("play /sd/headless-tests/multi.nc"))

	sawIntermediateMove := false
	sawToolPause := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := c.status()
		if r.State == "Run" && len(r.Machine) >= 3 && r.Machine[0] < -5 && r.Machine[0] > -99 {
			sawIntermediateMove = true
		}
		if r.State == "Tool" {
			if len(r.Tool) < 3 || int(r.Tool[2]) != 3 {
				t.Fatalf("expected TargetTool=3 in Tool state, got %v", r.Tool)
			}
			sawToolPause = true
			if resp := c.command("M490.2"); !strings.Contains(resp, "ok") {
				t.Fatalf("M490.2 failed: %q", resp)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawToolPause {
		t.Fatal("did not pause in Tool state for mid-job M6 T3")
	}

	// Wait for M490.2 measurement and resumed playback to finish at (-100, -50, -4).
	completed := false
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := c.status()
		if r.State == "Run" && len(r.Machine) >= 3 && r.Machine[0] < -60 && r.Machine[0] > -99 {
			sawIntermediateMove = true
		}
		if r.State == "Idle" && len(r.Progress) >= 2 && r.Progress[1] == 100 {
			completed = true
			if int(r.Tool[0]) != 3 {
				t.Fatalf("expected active tool 3 after M490.2, got %v", r.Tool)
			}
			if math.Abs(r.Machine[0]-(-100)) > 1e-2 || math.Abs(r.Machine[1]-(-50)) > 1e-2 || math.Abs(r.Machine[2]-(-4)) > 1e-2 {
				t.Fatalf("unexpected final playback position: %v", r.Machine)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !completed {
		t.Fatal("playback did not complete after M490.2")
	}
	if !sawIntermediateMove {
		t.Fatal("did not observe intermediate spindle motion during playback")
	}
}

func TestSimulatorGeneralProbingTargets(t *testing.T) {
	surface := -25.5
	s, err := Start(Faults{
		ProbeDelay: 5 * time.Millisecond,
		ProbeTargets: &ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surface,
			Bore: &ProbeBore{
				Center: [2]float64{-80, -60},
				Radius: 10.0, // effective ball-center trigger radius = 9.0
				TopZ:   -20.0,
			},
			Box: &ProbeBox{
				Min: [2]float64{-150, -140},
				Max: [2]float64{-110, -100},
				Top: -30.0,
			},
			Pocket: &ProbePocket{
				Min:  [2]float64{-40, -40},
				Max:  [2]float64{-20, -20},
				TopZ: -10.0,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := dialSim(t, s)

	probeAt := func(pos [3]float64, cmd string) protocol.ProbeResult {
		t.Helper()
		s.SetPosition(pos)
		resp := c.command(cmd)
		for _, line := range strings.Split(resp, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[PRB:") {
				prb, err := protocol.ParseProbe(line)
				if err != nil {
					t.Fatal(err)
				}
				return prb
			}
		}
		t.Fatalf("no [PRB:] line in %q", resp)
		return protocol.ProbeResult{}
	}

	// Z surface probe
	zHit := probeAt([3]float64{-5, -5, -15}, "G38.2 Z-15.000 F60")
	if !zHit.Contact || math.Abs(zHit.Position[2]-surface) > 1e-3 {
		t.Fatalf("unexpected Z surface contact: %+v", zHit)
	}

	// Bore -X/+X off-center chord at Y=-59 (dy=1 => halfChord = sqrt(81-1) = 8.94427)
	negX := probeAt([3]float64{-78, -59, -25}, "G38.2 X-15.000 F60")
	posX := probeAt([3]float64{-78, -59, -25}, "G38.2 X15.000 F60")
	if !negX.Contact || !posX.Contact {
		t.Fatalf("bore X probes missed: neg=%+v pos=%+v", negX, posX)
	}
	cx := (negX.Position[0] + posX.Position[0]) / 2
	if math.Abs(cx-(-80)) > 0.01 {
		t.Fatalf("bore center X = %.4f, want -80", cx)
	}

	// Box -X face (approaching +X) hits MinX - BallRadius = -151
	boxX := probeAt([3]float64{-158, -120, -34}, "G38.2 X15.000 F60")
	if !boxX.Contact || math.Abs(boxX.Position[0]-(-151)) > 1e-3 {
		t.Fatalf("unexpected box X contact: %+v", boxX)
	}

	// Pocket -X and +X walls hit MinX+r = -39 and MaxX-r = -21
	pkNeg := probeAt([3]float64{-30, -30, -15}, "G38.2 X-15.000 F60")
	pkPos := probeAt([3]float64{-30, -30, -15}, "G38.2 X15.000 F60")
	if !pkNeg.Contact || !pkPos.Contact || math.Abs(pkNeg.Position[0]-(-39)) > 1e-3 || math.Abs(pkPos.Position[0]-(-21)) > 1e-3 {
		t.Fatalf("unexpected pocket contacts: %+v %+v", pkNeg, pkPos)
	}

	// Miss check when travel is too short
	miss := probeAt([3]float64{-5, -5, -10}, fmt.Sprintf("G38.2 Z-5.000 F60"))
	if miss.Contact {
		t.Fatalf("expected no contact, got %+v", miss)
	}
}
