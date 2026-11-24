package cli

import (
	"bytes"
	"cncdeck/workspace"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkspaceCLIOutputAndRoutes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/workspace" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(workspace.Default())
	}))
	defer server.Close()
	for _, asJSON := range []bool{false, true} {
		var out, errOut bytes.Buffer
		a := cli{Out: &out, Err: &errOut, JSON: asJSON}
		if e := a.run([]string{"workspace", "--url", server.URL}); e != nil {
			t.Fatal(e)
		}
		if asJSON {
			var s workspace.Setup
			if e := json.Unmarshal(out.Bytes(), &s); e != nil || s.Plate.CatalogID != "smw-air-m6" {
				t.Fatal(out.String(), e)
			}
		} else if !strings.Contains(out.String(), "Estimated setup only") || !strings.Contains(out.String(), "120, 80, 20") {
			t.Fatal(out.String())
		}
	}
}
