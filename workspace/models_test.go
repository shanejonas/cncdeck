package workspace

import (
	"context"
	"io"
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
