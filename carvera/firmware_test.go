package carvera

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cncdeck/firmware"
	"cncdeck/simulator"
)

func cachedFirmware(t *testing.T, dir string, source firmware.Source, version string) firmware.Artifact {
	t.Helper()
	b := make([]byte, 16385)
	binary.LittleEndian.PutUint32(b, 0x10008000)
	binary.LittleEndian.PutUint32(b[4:], 65)
	copy(b[100:], version)
	h := fmt.Sprintf("%x", sha256.Sum256(b))
	repo, _ := source.Repository()
	a := firmware.Artifact{ID: h, PublisherDigestVerified: true, Release: firmware.Release{Source: source, Repository: repo, Version: version, SHA256: h, Bytes: int64(len(b))}}
	meta, _ := json.Marshal(a)
	if err := os.WriteFile(filepath.Join(dir, h+".bin"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, h+".json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	return a
}

func firmwareMachine(t *testing.T, wire string, f simulator.Faults) *Controller {
	t.Helper()
	if f.Version == "" {
		f.Version = "2.0.0c"
	}
	if f.FirmwareVersion == "" {
		f.FirmwareVersion = "2.2.0c"
	}
	c, err := Open(context.Background(), Config{Protocol: wire, Timeout: time.Second, PollInterval: time.Hour, FirmwareRebootTimeout: time.Second, FirmwareDirectory: t.TempDir(), SimulatorFaults: f})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestFirmwareInstallProtocolsAndBackups(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		source        firmware.Source
		version       string
	}{
		{"framed", "framed", firmware.Community, "2.2.0c"}, {"legacy", "legacy", firmware.Community, "2.2.0c"},
		{"legacy", "framed", firmware.Official, "1.0.8"}, {"framed", "legacy", firmware.Community, "2.2.0c"},
	} {
		t.Run(tc.before+"-"+tc.after, func(t *testing.T) {
			c := firmwareMachine(t, tc.before, simulator.Faults{FirmwareVersion: tc.version, FirmwareProtocol: tc.after})
			a := cachedFirmware(t, c.cfg.FirmwareDirectory, tc.source, tc.version)
			q := FirmwareInstall{Artifact: a.ID, ExpectedVersion: "2.0.0c", AfterProtocol: tc.after, AllowStartupMotion: true}
			events, unsub, _ := c.Events.Subscribe(0)
			done := make(chan []byte, 1)
			go func() {
				var b []byte
				for e := range events {
					var event struct {
						Data []byte `json:"data"`
					}
					_ = json.Unmarshal(e.Data, &event)
					b = append(b, event.Data...)
				}
				done <- b
			}()
			op, err := c.InstallFirmware(context.Background(), q, "install-once")
			if err != nil {
				t.Fatal(err)
			}
			final := until(t, c, op.ID, "completed")
			unsub()
			if wireData := <-done; bytes.Contains(wireData, []byte("test-secret")) {
				t.Fatal("configuration leaked into events")
			}
			var result FirmwareResult
			if err := json.Unmarshal(final.Result, &result); err != nil {
				t.Fatal(err)
			}
			if result.After["version"] != tc.version || result.BootImageMayBePresent || c.Status().Protocol != tc.after {
				t.Fatal(result, c.Status())
			}
			backup, err := os.ReadFile(filepath.Join(result.BackupDirectory, "config.txt"))
			if err != nil || !bytes.Contains(backup, []byte("test-secret")) {
				t.Fatal(string(backup), err)
			}
			info, _ := os.Stat(filepath.Join(result.BackupDirectory, "config.txt"))
			if info.Mode().Perm() != 0600 {
				t.Fatal(info.Mode())
			}
			again, err := c.InstallFirmware(context.Background(), q, "install-once")
			if err != nil || again.ID != op.ID {
				t.Fatal(again, err)
			}
			q.AfterProtocol = "wrong"
			if _, err := c.InstallFirmware(context.Background(), q, "install-once"); err == nil {
				t.Fatal("changed request accepted")
			}
			resets, publishes := 0, 0
			for _, cmd := range c.sim.Commands() {
				if cmd == "reset" {
					resets++
				}
				if strings.HasPrefix(cmd, "mv ") {
					publishes++
				}
				if strings.HasPrefix(cmd, "G1 ") || cmd == "$H" || strings.HasPrefix(cmd, "M3") || strings.HasPrefix(cmd, "play ") {
					t.Fatal("motion command", cmd)
				}
			}
			if resets != 1 || publishes != 1 {
				t.Fatal(resets, publishes, c.sim.Commands())
			}
		})
	}
}

func TestFirmwareFailuresNeverRepeatReset(t *testing.T) {
	for _, wire := range []string{"framed", "legacy"} {
		for _, tc := range []struct {
			name, state       string
			faults            simulator.Faults
			resets, publishes int
		}{
			{"existing", "failed", simulator.Faults{ExistingFirmware: true}, 0, 0},
			{"existing-compressed", "failed", simulator.Faults{ExistingCompressedFirmware: true}, 0, 0},
			{"no-config", "failed", simulator.Faults{MissingConfig: true}, 0, 0},
			{"corrupt-readback", "failed", simulator.Faults{CorruptDownload: true}, 0, 0},
			{"rename-rejected", "unknown", simulator.Faults{RefuseFirmwareRename: true}, 0, 1},
			{"reset-disconnect", "unknown", simulator.Faults{DropCommand: "reset"}, 1, 1},
			{"old-version", "unknown", simulator.Faults{KeepFirmwareVersion: true}, 1, 1},
			{"spindle", "failed", simulator.Faults{SpindleRPM: 1000}, 0, 0},
		} {
			t.Run(wire+"/"+tc.name, func(t *testing.T) {
				c := firmwareMachine(t, wire, tc.faults)
				a := cachedFirmware(t, c.cfg.FirmwareDirectory, firmware.Community, "2.2.0c")
				q := FirmwareInstall{Artifact: a.ID, ExpectedVersion: "2.0.0c", AfterProtocol: wire, AllowStartupMotion: true}
				op, err := c.InstallFirmware(context.Background(), q, "test")
				if err != nil {
					t.Fatal(err)
				}
				until(t, c, op.ID, tc.state)
				if _, err := c.InstallFirmware(context.Background(), q, "test"); err != nil {
					t.Fatal(err)
				}
				if tc.state == "unknown" {
					if _, err := c.InstallFirmware(context.Background(), q, "different"); err == nil {
						t.Fatal("uncertain operation repeated")
					}
				}
				resets, publishes := 0, 0
				for _, cmd := range c.sim.Commands() {
					if cmd == "reset" {
						resets++
					}
					if strings.HasPrefix(cmd, "mv ") {
						publishes++
					}
				}
				if resets != tc.resets || publishes != tc.publishes {
					t.Fatal(resets, publishes, c.sim.Commands())
				}
			})
		}
	}
}

func TestFirmwareCapabilityAndValidationBeforeWire(t *testing.T) {
	s, err := simulator.Start(simulator.Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, cap := range []Capability{ReadOnly, Storage, FirmwareMaintenance} {
		c, err := Open(context.Background(), Config{Target: s.Address(), Capability: cap, PollInterval: time.Hour, FirmwareDirectory: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		q := FirmwareInstall{Artifact: strings.Repeat("0", 64), ExpectedVersion: "2.0.0c", AfterProtocol: "legacy", AllowStartupMotion: true}
		_, err = c.InstallFirmware(context.Background(), q, "key")
		if cap != FirmwareMaintenance && !errors.Is(err, ErrForbidden) {
			t.Fatal(cap, err)
		}
		if err == nil {
			t.Fatal("invalid artifact accepted")
		}
		if c.authorize(rawCommand) == nil || c.authorize(homeAxes) == nil || c.Status().MotionEnabled {
			t.Fatal("hardware motion enabled")
		}
		if _, err := c.downloadAs(context.Background(), "/sd/arbitrary.txt", readFirmware); cap != FirmwareMaintenance && err == nil {
			t.Fatal("arbitrary read")
		}
		c.Close()
	}
	for _, cmd := range s.Commands() {
		if cmd != "realtime:3f" {
			t.Fatal("unexpected command", cmd)
		}
	}
	for _, wire := range []string{"legacy", "framed"} {
		c := firmwareMachine(t, wire, simulator.Faults{})
		a := cachedFirmware(t, c.cfg.FirmwareDirectory, firmware.Community, "2.2.0c")
		q := FirmwareInstall{Artifact: a.ID, ExpectedVersion: "2.0.0c", AfterProtocol: wire}
		if _, err := c.InstallFirmware(context.Background(), q, "key"); err == nil {
			t.Fatal("startup motion acknowledgement omitted")
		}
		if len(c.sim.Commands()) != 0 {
			t.Fatal(c.sim.Commands())
		}
	}
}

func TestFirmwareRestartDoesNotReplay(t *testing.T) {
	s, err := simulator.Start(simulator.Faults{Version: "2.0.0c"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := t.TempDir()
	cfg := Config{Target: s.Address(), Capability: FirmwareMaintenance, FirmwareDirectory: dir, Database: filepath.Join(dir, "state.db"), PollInterval: time.Hour}
	c, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	a := cachedFirmware(t, dir, firmware.Community, "2.2.0c")
	result, _ := json.Marshal(FirmwareResult{Artifact: a, Before: map[string]string{"model": "CA1, 2, 0, 0", "version": "2.0.0c"}, BootImageMayBePresent: true, ResetAttempted: true, AfterProtocol: "framed"})
	record := Record{ID: newID(), Kind: "operation", State: "resetting", RequestedAction: "firmware-install", Result: result}
	if err := c.store.save(&record); err != nil {
		t.Fatal(err)
	}
	c.Close()
	c, err = Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.Record(record.ID)
	if err != nil || r.State != "unknown" {
		t.Fatal(r, err)
	}
	q := FirmwareInstall{Artifact: a.ID, ExpectedVersion: "2.0.0c", AfterProtocol: "framed", AllowStartupMotion: true}
	if _, err := c.InstallFirmware(context.Background(), q, "new-key"); err == nil {
		t.Fatal("restarted uncertain operation was repeated")
	}
	if len(s.Commands()) != 0 {
		t.Fatal("startup sent commands", s.Commands())
	}
	s.SetFaults(simulator.Faults{Version: "2.2.0c"})
	r, err = c.VerifyFirmware(context.Background(), record.ID)
	if err != nil || r.State != "completed" || r.Error != "" {
		t.Fatal(r, err)
	}
	var verified FirmwareResult
	if err := json.Unmarshal(r.Result, &verified); err != nil || verified.ObservedProtocol != "framed" || verified.BootImageMayBePresent {
		t.Fatal(verified, err)
	}
	// A completed record may be inspected again, including old records that
	// retained a stale timeout error before explicit verification was fixed.
	r.Error = "previous connection timed out"
	if err := c.store.save(&r); err != nil {
		t.Fatal(err)
	}
	r, err = c.VerifyFirmware(context.Background(), record.ID)
	if err != nil || r.Error != "" || r.State != "completed" {
		t.Fatal(r, err)
	}
	s.SetFaults(simulator.Faults{Version: "2.3.0c"})
	if _, err := c.VerifyFirmware(context.Background(), record.ID); err == nil {
		t.Fatal("different current firmware accepted")
	}
	retained, err := c.Record(record.ID)
	if err != nil || retained.State != "completed" || !bytes.Equal(retained.Result, r.Result) {
		t.Fatal(retained, err)
	}
	for _, cmd := range s.Commands() {
		if cmd == "reset" || strings.HasPrefix(cmd, "mv ") || strings.HasPrefix(cmd, "upload ") {
			t.Fatal("verification replayed installation", cmd)
		}
	}
}

func TestFirmwareMaintenanceOnExternalSimulator(t *testing.T) {
	for _, wire := range []string{"legacy", "framed"} {
		t.Run(wire, func(t *testing.T) {
			s, err := simulator.StartProtocol(wire, simulator.Faults{Version: "2.0.0c", FirmwareVersion: "2.2.0c"})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			c, err := Open(context.Background(), Config{Target: s.Address(), Capability: FirmwareMaintenance, Protocol: wire, FirmwareDirectory: t.TempDir(), PollInterval: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			a := cachedFirmware(t, c.cfg.FirmwareDirectory, firmware.Community, "2.2.0c")
			op, err := c.InstallFirmware(context.Background(), FirmwareInstall{Artifact: a.ID, ExpectedVersion: "2.0.0c", AfterProtocol: wire, AllowStartupMotion: true}, "external")
			if err != nil {
				t.Fatal(err)
			}
			until(t, c, op.ID, "completed")
			if c.Status().MotionEnabled || c.authorize(rawCommand) == nil || c.authorize(playJob) == nil {
				t.Fatal("motion permission changed")
			}
		})
	}
}

func TestFirmwareCompressedBackupAliases(t *testing.T) {
	for _, wire := range []string{"legacy", "framed"} {
		t.Run(wire, func(t *testing.T) {
			c := firmwareMachine(t, wire, simulator.Faults{CompressedConfig: true})
			a := cachedFirmware(t, c.cfg.FirmwareDirectory, firmware.Community, "2.2.0c")
			op, err := c.InstallFirmware(context.Background(), FirmwareInstall{Artifact: a.ID, ExpectedVersion: "2.0.0c", AfterProtocol: wire, AllowStartupMotion: true}, "compressed")
			if err != nil {
				t.Fatal(err)
			}
			done := until(t, c, op.ID, "completed")
			var result FirmwareResult
			if err := json.Unmarshal(done.Result, &result); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(filepath.Join(result.BackupDirectory, "config.txt.lz"))
			if err != nil || string(content) != "opaque-compressed-test-secret" {
				t.Fatal(string(content), err)
			}
			manifest, err := os.ReadFile(filepath.Join(result.BackupDirectory, "manifest.json"))
			if err != nil || !strings.Contains(string(manifest), "/sd/gcodes/.lz/nfig.txt") || !strings.Contains(string(manifest), "quicklz (opaque)") {
				t.Fatal(string(manifest), err)
			}
		})
	}
}
