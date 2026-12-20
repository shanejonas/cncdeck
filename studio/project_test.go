package studio

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"io"
	"strings"
	"testing"
)

// This is synthetic metadata. The placeholder binary contains no geometry.
//
//go:embed testdata/project.json
var sample string

func archive(t *testing.T, pairs ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for i := 0; i < len(pairs); i += 2 {
		f, err := z.Create(pairs[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, pairs[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func inspectSample(t *testing.T, raw string) (Report, error) {
	t.Helper()
	return Inspect(archive(t, "makera.prj", raw, "makera.bin", "placeholder"))
}

func TestInspect(t *testing.T) {
	report, err := inspectSample(t, sample)
	if err != nil {
		t.Fatal(err)
	}
	if report.Machine != "Z1" || report.Stock != (Stock{"6061 Aluminum", 80, 65, 3}) ||
		report.StudioSeconds != 32.625 || len(report.Warnings) != 0 || len(report.Operations) != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
	pocket := report.Operations[0]
	if pocket.Kind != "pocket" || pocket.Tool != 4 || pocket.ToolName != "Flat" || pocket.Diameter != 3.175 ||
		pocket.Feed != 500 || pocket.Plunge != 200 || pocket.StepDown != 0.2 || pocket.RPM != 12000 ||
		pocket.StartDepth != 0 || pocket.EndDepth != 2 || pocket.Objects != 1 || pocket.StudioSeconds != 7.125 {
		t.Fatalf("unexpected pocket: %+v", pocket)
	}
	if last := report.Operations[1]; last.Kind != "outside contour" || last.Tabs != 2 {
		t.Fatal(last)
	}
}

func TestWarningsPreserveSavedTime(t *testing.T) {
	raw := strings.NewReplacer(
		`"contourPosition":0`, `"contourPosition":1`,
		`"nSelectObjCount":1, "selectedmeshes":["b"]`, `"nSelectObjCount":2, "selectedmeshes":["b","c"]`,
		`"path-b"`, `"path-a"`,
		`"endDepth":3`, `"endDepth":3.2`,
	).Replace(sample)
	report, err := inspectSample(t, raw)
	if err != nil {
		t.Fatal(err)
	}
	if report.StudioSeconds != 32.625 || report.Operations[1].Kind != "inside contour" {
		t.Fatal(report)
	}
	for _, want := range []string{"groups multiple", "repeats", "below the stock"} {
		if !strings.Contains(strings.Join(report.Warnings, " "), want) {
			t.Errorf("missing %q warning: %v", want, report.Warnings)
		}
	}
}

func TestUnsupportedOrIncomplete(t *testing.T) {
	for _, test := range []struct{ from, to string }{
		{`"Z1"`, `"other"`}, {`"emUnit":0,`, ""}, {`"emUnit":0`, `"emUnit":1`},
		{`"b4DType":false`, `"b4DType":true`}, {`"emSchemeType":30`, `"emSchemeType":1`},
		{`"StockShape":1`, `"StockShape":2`}, {`"height":3`, `"height":0`},
		{`"TOP"`, `"BOTTOM"`}, {`"active":true`, `"active":false`},
		{`"type":0,`, ""}, {`"contourPosition":0`, `"contourPosition":9`},
		{`"emPathState":1`, `"emPathState":0`}, {`"processingTime":7.125`, `"processingTime":0`},
		{`"nSelectObjCount":1`, `"nSelectObjCount":2`}, {`["path-a"]`, `[]`},
		{`"startDepth":0,`, ""}, {`"endDepth":2`, `"endDepth":0`},
		{`"Flat"`, `"Bad\u001b"`}, {`"diameter":3.175`, `"diameter":-1`},
		{`"feedrate":500`, `"feedrate":0`}, {`"width":1`, `"width":0`},
	} {
		raw := strings.Replace(sample, test.from, test.to, 1)
		if r, err := inspectSample(t, raw); err == nil || len(r.Operations) > 0 {
			t.Errorf("accepted change to %s: %+v", test.from, r)
		}
	}
}

func TestRejectsBadArchive(t *testing.T) {
	for _, data := range [][]byte{
		nil, []byte("G90"), make([]byte, MaxBytes+1),
		archive(t, "makera.prj", sample),
		archive(t, "makera.prj", sample, "makera.bin", ""),
		archive(t, "makera.prj", sample, "makera.prj", sample, "makera.bin", "x"),
		archive(t, "makera.prj", sample, "makera.bin", "x", "makera.bin", "x"),
		archive(t, "makera.prj", strings.Repeat(" ", maxMetadata+1)+sample, "makera.bin", "x"),
		archive(t, "makera.prj", "{", "makera.bin", "x"),
	} {
		if _, err := Inspect(data); err == nil {
			t.Error("accepted an invalid archive")
		}
	}
}
