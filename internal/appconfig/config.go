// Package appconfig defines CNCdeck defaults and compatibility with existing installations.
package appconfig

import (
	"os"
	"path/filepath"
)

// DataDirectory never moves an existing directory. Keep legacy data in use even
// if both names exist, unless the user explicitly selects CNCDECK_DATA_DIR.
func DataDirectory() string {
	if dir := os.Getenv("CNCDECK_DATA_DIR"); dir != "" {
		return dir
	}
	if _, err := os.Lstat(".carvera"); !os.IsNotExist(err) {
		return ".carvera"
	}
	return ".cncdeck"
}

func DataPath(name string) string { return filepath.Join(DataDirectory(), name) }

// An empty new variable must not accidentally disable authentication configured
// through the old variable. A nonempty CNCDECK_API_TOKEN takes precedence.
func APIToken() string {
	if token := os.Getenv("CNCDECK_API_TOKEN"); token != "" {
		return token
	}
	return os.Getenv("CARVERA_API_TOKEN")
}
