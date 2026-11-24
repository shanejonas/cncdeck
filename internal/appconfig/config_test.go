package appconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDataPathDefaultAndOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir(".carvera", 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CNCDECK_DATA_DIR", "")
	if got, want := DataPath("state.db"), filepath.Join(".cncdeck", "state.db"); got != want {
		t.Fatalf("default path = %q, want %q", got, want)
	}
	t.Setenv("CNCDECK_DATA_DIR", ".carvera")
	if got, want := DataPath("state.db"), filepath.Join(".carvera", "state.db"); got != want {
		t.Fatalf("explicit path = %q, want %q", got, want)
	}
}
