package cli

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cncdeck/studio"
)

func TestOfflineStudioInspect(t *testing.T) {
	data, err := os.ReadFile("../../studio/testdata/project.json")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zipfile := zip.NewWriter(&buf)
	for name, body := range map[string][]byte{"makera.prj": data, "makera.bin": []byte("placeholder")} {
		file, err := zipfile.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zipfile.Close(); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "sample.MKS")
	if err := os.WriteFile(name, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := cli{Out: &out, Err: io.Discard}
	if err := c.run([]string{"inspect", name}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Makera Z1", "80 × 65 × 3", "6061 Aluminum", "32.62 s", "T4", "outside contour", "Saved estimates only"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
	out.Reset()
	if err := c.run([]string{"inspect", name, "--json"}); err != nil {
		t.Fatal(err)
	}
	var report studio.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.StudioSeconds != 32.625 {
		t.Fatal(out.String(), err)
	}
	if err := c.run([]string{"inspect", name, "--setup", "absent.json"}); err == nil || !strings.Contains(err.Error(), "--setup") {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.run([]string{"inspect", name}); err == nil {
		t.Error("invalid project fell through to G-code inspection")
	}
}
