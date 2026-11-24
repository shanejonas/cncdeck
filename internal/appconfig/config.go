// Package appconfig defines CNCdeck defaults.
package appconfig

import (
	"os"
	"path/filepath"
)

// DataDirectory returns the configured directory or the default in the working directory.
func DataDirectory() string {
	if dir := os.Getenv("CNCDECK_DATA_DIR"); dir != "" {
		return dir
	}
	return ".cncdeck"
}

func DataPath(name string) string { return filepath.Join(DataDirectory(), name) }

func APIToken() string { return os.Getenv("CNCDECK_API_TOKEN") }
