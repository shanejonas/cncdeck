package workspace

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const sampleSTEP = "ISO-10303-21;\nHEADER;ENDSEC;DATA;ENDSEC;END-ISO-10303-21;"

func TestModelCacheAndVendorDownload(t *testing.T) {
	calls := 0
	c := ModelCache{Directory: t.TempDir(), Client: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "saundersmachineworks.com" {
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sampleSTEP)), Header: make(http.Header)}, nil
	})}}
	m, e := c.Download(context.Background(), "smw-air-m6")
	if e != nil {
		t.Fatal(e)
	}
	if m.SourceURL == "" || m.SHA256 == "" {
		t.Fatal("lost provenance")
	}
	if _, e = c.Download(context.Background(), "smw-air-m6"); e != nil || calls != 1 {
		t.Fatal("cache not reused", calls, e)
	}
	if _, e = c.Download(context.Background(), "http://127.0.0.1:2222"); e == nil {
		t.Fatal("arbitrary URL accepted")
	}
	if _, e = c.Content("../../secret"); e == nil {
		t.Fatal("path traversal accepted")
	}
	if _, e = c.Import("bad.step", []byte("<html>error</html>"), "", ""); e == nil {
		t.Fatal("HTML accepted as CAD")
	}
	if e = os.WriteFile(c.path(m.ID, ".original"), []byte("tampered"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Content(m.ID); e == nil {
		t.Fatal("corrupt model accepted")
	}
}
func TestMeshValidation(t *testing.T) {
	d := MeshData{Units: "mm", Meshes: []Mesh{{Positions: []float64{0, 0, 0, 2, 0, 0, 0, 3, 0}, Indices: []uint32{0, 1, 2}}}}
	if e := d.Validate(); e != nil {
		t.Fatal(e)
	}
	closeTo(t, d.Bounds.Max[1], 3)
	d.Meshes[0].Indices[2] = 3
	if d.Validate() == nil {
		t.Fatal("invalid index accepted")
	}
}

func makeBinarySTLBox(dx, dy, dz float32) []byte {
	// 12 triangles forming an axis-aligned box [0..dx] x [0..dy] x [0..dz].
	tris := [][3][3]float32{
		{{0, 0, 0}, {dx, dy, 0}, {dx, 0, 0}},
		{{0, 0, 0}, {0, dy, 0}, {dx, dy, 0}},
		{{0, 0, dz}, {dx, 0, dz}, {dx, dy, dz}},
		{{0, 0, dz}, {dx, dy, dz}, {0, dy, dz}},
		{{0, 0, 0}, {dx, 0, 0}, {dx, 0, dz}},
		{{0, 0, 0}, {dx, 0, dz}, {0, 0, dz}},
		{{0, dy, 0}, {dx, dy, dz}, {dx, dy, 0}},
		{{0, dy, 0}, {0, dy, dz}, {dx, dy, dz}},
		{{0, 0, 0}, {0, 0, dz}, {0, dy, dz}},
		{{0, 0, 0}, {0, dy, dz}, {0, dy, 0}},
		{{dx, 0, 0}, {dx, dy, 0}, {dx, dy, dz}},
		{{dx, 0, 0}, {dx, dy, dz}, {dx, 0, dz}},
	}
	var buf bytes.Buffer
	buf.Write(make([]byte, 80))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(tris)))
	for _, tri := range tris {
		_ = binary.Write(&buf, binary.LittleEndian, [3]float32{0, 0, 1})
		for _, v := range tri {
			_ = binary.Write(&buf, binary.LittleEndian, v)
		}
		_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	}
	return buf.Bytes()
}

func TestSTLImportAutoGeneratesMeshAndLazyFallback(t *testing.T) {
	c := ModelCache{Directory: t.TempDir()}
	stlBytes := makeBinarySTLBox(20, 15, 10)
	m, err := c.Import("part.stl", stlBytes, "", "")
	if err != nil {
		t.Fatalf("Import(binary STL) failed: %v", err)
	}
	if !m.MeshAvailable {
		t.Fatal("expected MeshAvailable=true immediately after STL import")
	}
	meshData, err := c.Mesh(m.ID)
	if err != nil {
		t.Fatalf("Mesh() after STL import failed: %v", err)
	}
	if len(meshData.Meshes) != 1 || len(meshData.Meshes[0].Indices) != 36 {
		t.Fatalf("unexpected binary STL mesh: %d meshes, %d indices", len(meshData.Meshes), len(meshData.Meshes[0].Indices))
	}
	if len(meshData.Meshes[0].Positions)/3 != 8 {
		t.Fatalf("expected 8 deduplicated vertices for box, got %d", len(meshData.Meshes[0].Positions)/3)
	}
	if math.Abs(meshData.Bounds.Max[0]-20) > 1e-4 || math.Abs(meshData.Bounds.Max[1]-15) > 1e-4 || math.Abs(meshData.Bounds.Max[2]-10) > 1e-4 {
		t.Fatalf("unexpected bounds: %+v", meshData.Bounds)
	}

	// Verify lazy fallback when .mesh.json is absent on disk (legacy cached STL).
	if err := os.Remove(c.path(m.ID, ".mesh.json")); err != nil {
		t.Fatalf("remove .mesh.json: %v", err)
	}
	meshData2, err := c.Mesh(m.ID)
	if err != nil {
		t.Fatalf("lazy Mesh() fallback failed: %v", err)
	}
	if len(meshData2.Meshes[0].Indices) != 36 {
		t.Fatalf("lazy fallback indices = %d, want 36", len(meshData2.Meshes[0].Indices))
	}

	// Verify ASCII STL parsing as well.
	asciiSTL := []byte(`solid tri
  facet normal 0 0 1
    outer loop
      vertex 0 0 0
      vertex 10 0 0
      vertex 0 5 0
    endloop
  endfacet
endsolid tri
`)
	m2, err := c.Import("tri.stl", asciiSTL, "", "")
	if err != nil {
		t.Fatalf("Import(ASCII STL) failed: %v", err)
	}
	if !m2.MeshAvailable {
		t.Fatal("expected MeshAvailable=true for ASCII STL")
	}
	md2, err := c.Mesh(m2.ID)
	if err != nil || len(md2.Meshes[0].Indices) != 3 {
		t.Fatalf("ASCII STL mesh error=%v data=%+v", err, md2)
	}
}
