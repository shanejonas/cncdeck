package carvera

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func reserveClosedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestAllowOfflineStartupAndLocalOperations(t *testing.T) {
	addr := reserveClosedAddr(t)
	dir := t.TempDir()

	// Without AllowOffline, Open must still fail fast against an unreachable target.
	if _, err := Open(context.Background(), Config{
		Target:   addr,
		Database: filepath.Join(dir, "fail.db"),
		Timeout:  300 * time.Millisecond,
	}); err == nil {
		t.Fatal("expected Open without AllowOffline to fail against closed address")
	}

	// With AllowOffline, Open starts cleanly while offline.
	c, err := Open(context.Background(), Config{
		Target:           addr,
		Capability:       Machining,
		ExpectedModel:    "CA1, 2, 0, 0",
		ExpectedFirmware: "2.2.0c",
		AllowOffline:     true,
		Database:         filepath.Join(dir, "state.db"),
		Timeout:          500 * time.Millisecond,
		PollInterval:     150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Open(AllowOffline): %v", err)
	}
	defer c.Close()

	st := c.Status()
	if st.Connected {
		t.Fatalf("expected Connected=false while target is down, got %+v", st)
	}

	// Local tool library and bulk import/export must work completely offline.
	res, err := c.ImportTools(ToolImportRequest{
		Filename:  "offline.csv",
		Data:      []byte("name,kind,diameter_mm,flute_length_mm,stickout_mm,flutes\nOffline 1/8 Endmill,endmill,3.175,12,19,1\n"),
		Mode:      "merge",
		Numbering: "by_kind",
	})
	if err != nil || res.Imported != 1 {
		t.Fatalf("ImportTools while offline failed: res=%+v err=%v", res, err)
	}
	tools, err := c.ListTools()
	if err != nil || len(tools) < 3 {
		t.Fatalf("ListTools while offline failed: len=%d err=%v", len(tools), err)
	}

	// Live machine motion must fail cleanly with ErrDisconnected (no hang/panic).
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := c.ContinuousJog(ctx, ContinuousJogRequest{Confirmed: true, VX: -200}); err == nil {
		t.Fatal("expected ContinuousJog while offline to fail")
	}
}

func TestAllowOfflineAutoConnectAndIdentityVerification(t *testing.T) {
	// Start a simulator, capture its address, stop it temporarily to simulate a powered-off mill,
	// OR start a TCP proxy/listener on a known address. Here we use a simulator on a known TCP port.
	sim1, err := simulator.Start(simulator.Faults{
		Version:     "2.2.0c",
		MotionDelay: 15 * time.Millisecond,
		ConfigText:  "soft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
	})
	if err != nil {
		t.Fatalf("Start sim1: %v", err)
	}
	// Proxy listens on a controlled port that we can start/stop on demand.
	proxyAddr := reserveClosedAddr(t)
	var proxyLn net.Listener
	startProxy := func(targetAddr string) {
		ln, e := net.Listen("tcp", proxyAddr)
		if e != nil {
			t.Fatalf("listen proxy: %v", e)
		}
		proxyLn = ln
		go func() {
			for {
				in, e := ln.Accept()
				if e != nil {
					return
				}
				out, e := net.DialTimeout("tcp", targetAddr, time.Second)
				if e != nil {
					_ = in.Close()
					continue
				}
				go func() {
					defer in.Close()
					defer out.Close()
					buf := make([]byte, 4096)
					for {
						n, rerr := in.Read(buf)
						if n > 0 {
							_, _ = out.Write(buf[:n])
						}
						if rerr != nil {
							return
						}
					}
				}()
				go func() {
					defer in.Close()
					defer out.Close()
					buf := make([]byte, 4096)
					for {
						n, rerr := out.Read(buf)
						if n > 0 {
							_, _ = in.Write(buf[:n])
						}
						if rerr != nil {
							return
						}
					}
				}()
			}
		}()
	}
	defer func() {
		if proxyLn != nil {
			_ = proxyLn.Close()
		}
		sim1.Close()
	}()

	dir := t.TempDir()
	c, err := Open(context.Background(), Config{
		Target:                 proxyAddr,
		Capability:             Machining,
		ExpectedModel:          "CA1, 2, 0, 0",
		ExpectedFirmware:       "2.2.0c",
		AllowOffline:           true,
		Database:               filepath.Join(dir, "state.db"),
		ConfigurationDirectory: filepath.Join(dir, "cfg"),
		Timeout:                time.Second,
		PollInterval:           100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Open(AllowOffline): %v", err)
	}
	defer c.Close()

	if c.Status().Connected {
		t.Fatal("expected controller offline before machine powers on")
	}

	// Power on the machine (start proxy to matching 2.2.0c simulator).
	startProxy(sim1.Address())

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		st := c.Status()
		if st.Connected && st.Report != nil && st.Report.State == "Idle" && st.IdentityError == "" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	st := c.Status()
	if !st.Connected || st.Report == nil || st.Report.State != "Idle" || st.IdentityError != "" {
		t.Fatalf("expected auto-connect + verified Idle, got %+v", st)
	}

	// Save a machine profile and verify live homing works immediately after auto-connect without restarting the daemon.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfgBackup, err := c.BackupConfiguration(ctx)
	if err != nil {
		t.Fatalf("BackupConfiguration after auto-connect: %v", err)
	}
	if _, err := c.SaveProfile(ctx, cfgBackup.ID); err != nil {
		t.Fatalf("SaveProfile after auto-connect: %v", err)
	}
	rec, err := c.Manual(ctx, "home", ManualRequest{Confirmed: true}, "home-after-poweron")
	if err != nil {
		t.Fatalf("Manual(home) after auto-connect: %v", err)
	}
	until(t, c, rec.ID, "completed")

	// Power off, then power on a MISMATCHED firmware machine -> must report IdentityError and block motion.
	_ = proxyLn.Close()
	sim1.Disconnect()
	waitOff := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitOff) && c.Status().Connected {
		time.Sleep(30 * time.Millisecond)
	}

	simWrong, err := simulator.Start(simulator.Faults{Version: "1.9.9-wrong"})
	if err != nil {
		t.Fatalf("Start simWrong: %v", err)
	}
	defer simWrong.Close()
	startProxy(simWrong.Address())

	waitMismatch := time.Now().Add(4 * time.Second)
	for time.Now().Before(waitMismatch) {
		if c.Status().IdentityError != "" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !strings.Contains(c.Status().IdentityError, "machine identity or firmware differs") {
		t.Fatalf("expected IdentityError on mismatched reconnect, got %+v", c.Status())
	}
	if _, err := c.Manual(ctx, "home", ManualRequest{Confirmed: true}, "home-wrong-fw"); err == nil {
		t.Fatal("expected motion to be refused after mismatched firmware reconnect")
	}
}
