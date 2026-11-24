package carvera

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cncdeck/simulator"
)

// Reproduce the old daemon's lock without opening any physical connection.
func TestCNCdeckHonorsLegacyTargetLock(t *testing.T) {
	sim, err := simulator.Start(simulator.Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	dir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "carvera-headless", "locks")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(sim.Address()))
	name := filepath.Join(dir, fmt.Sprintf("%x.lock", sum))
	legacy, err := lockFile(name)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(name)
	defer legacy.Close()
	c, err := Open(context.Background(), Config{Target: sim.Address(), Database: filepath.Join(t.TempDir(), "state.db")})
	if err == nil {
		c.Close()
		t.Fatal("CNCdeck bypassed an existing daemon's target lock")
	}
	if !strings.Contains(err.Error(), "another local controller owns target") {
		t.Fatal(err)
	}
	if len(sim.Commands()) != 0 {
		t.Fatal("lock check sent machine commands")
	}
}
