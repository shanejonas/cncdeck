package carvera

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// A per-user, per-target advisory lock prevents two local service instances
// from opening the same machine, even when they use different database paths.
func lockTarget(target string) (*os.File, error) {
	if target == "simulator" {
		return nil, nil
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	// Keep the original namespace so CNCdeck and an older running daemon
	// cannot both acquire the same physical machine. Do not rename these locks.
	dir = filepath.Join(dir, "carvera-headless", "locks")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(target))
	f, err := lockFile(filepath.Join(dir, fmt.Sprintf("%x.lock", sum)))
	if err != nil {
		return nil, fmt.Errorf("another local controller owns target %s: %w", target, err)
	}
	return f, nil
}

func lockFile(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("resource is already locked: %w", err)
	}
	return f, nil
}
