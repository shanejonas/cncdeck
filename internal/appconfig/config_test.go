package appconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDataDirectoryPreservesLegacyData(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("CNCDECK_DATA_DIR", "")
	if got := DataPath("state.db"); got != filepath.Join(".cncdeck", "state.db") {
		t.Fatal(got)
	}
	if err := os.Mkdir(".carvera", 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("existing data must not move")
	if err := os.WriteFile(".carvera/state.db", sentinel, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(".cncdeck", 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"state.db", "configuration", "firmware"} {
		if got := DataPath(name); got != filepath.Join(".carvera", name) {
			t.Fatal("legacy data lost precedence", got)
		}
	}
	b, err := os.ReadFile(".carvera/state.db")
	if err != nil || string(b) != string(sentinel) {
		t.Fatal("existing data changed", err)
	}
	t.Setenv("CNCDECK_DATA_DIR", "custom-data")
	if got := DataPath("state.db"); got != filepath.Join("custom-data", "state.db") {
		t.Fatal(got)
	}
}

func TestTokenCompatibilityAndPrecedence(t *testing.T) {
	for _, test := range []struct{ name, current, legacy, want string }{
		{"none", "", "", ""},
		{"legacy", "", "old-token", "old-token"},
		{"current", "new-token", "", "new-token"},
		{"both", "new-token", "old-token", "new-token"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CNCDECK_API_TOKEN", test.current)
			t.Setenv("CARVERA_API_TOKEN", test.legacy)
			if got := APIToken(); got != test.want {
				t.Fatal("incorrect token precedence")
			}
		})
	}
}
