package cli

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"cncdeck/studio"
)

func TestZ1ExportKeepsTheOrdinaryInspection(t *testing.T) {
	name := filepath.Join(t.TempDir(), "export.nc")
	data := `;@MKR|BEGIN
;@MKR|SCHEMA|v=1.0.0
;@MKR|MACHINE|id=Z1
;@MKR|CAM|id=MakeraStudio
;@MKR|UNIT|value=mm
;@MKR|TIME|seconds=2
;@MKR|END
G90 G21
T2 M6
G0 X0 Y0 Z1
G1 X10 F60
`
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	inspect := func(options ...string) string {
		t.Helper()
		out.Reset()
		c := cli{Out: &out, Err: io.Discard}
		if err := c.run(append([]string{"inspect", name}, options...)); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if strings.Contains(inspect(), "Z1 time check") || !strings.Contains(inspect("--z1"), "10.00 s") {
		t.Fatal("unexpected timing output")
	}
	var plain, extra map[string]any
	if err := json.Unmarshal([]byte(inspect("--json")), &plain); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(inspect("--z1", "--json")), &extra); err != nil {
		t.Fatal(err)
	}
	if object(extra["z1"])["linear_feed_seconds"] != float64(10) {
		t.Fatal(extra)
	}
	delete(extra, "z1")
	if !reflect.DeepEqual(plain, extra) || plain["geometry_complete"] != false || len(array(plain["issues"])) == 0 {
		t.Fatal("timing changed the normal inspection")
	}
}

func TestStudioLogInspect(t *testing.T) {
	name := filepath.Join(t.TempDir(), "private-name.txt")
	log := `Debug | 2025-01-02 | "[INFO]11:00:00.000 - Normal info: model = Z1, Idle\n"
Debug | 2025-01-02 | "[INFO]11:00:01.000 - Playing file: private-program.nc"
Debug | 2025-01-02 | "[INFO]11:00:02.500 - Normal info: Probe completed.\n"
`
	if err := os.WriteFile(name, []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := cli{Out: &out, Err: io.Discard}
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"inspect", "--z1-log", name}, "1.50 s"},
		{[]string{"inspect", name, "--z1-log", "--json"}, `"first_probe_seconds":1.5`},
	} {
		out.Reset()
		if err := c.run(test.args); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), test.want) || strings.Contains(out.String(), "private-") || strings.Contains(out.String(), "first_clearance_seconds") {
			t.Fatal(out.String())
		}
	}
	for _, args := range [][]string{
		{"inspect", "--z1-log", name, "--z1"},
		{"inspect", "--z1-log", name, "--setup", name},
		{"inspect", "--z1-log", name + ".missing"},
		{"inspect", "--z1-log", t.TempDir()},
	} {
		if err := c.run(args); err == nil || strings.Contains(err.Error(), "private-") {
			t.Fatal("expected a private error", err)
		}
	}
}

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
