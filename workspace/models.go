package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const MaxModelBytes = 32 << 20

type Model struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Format        string    `json:"format"`
	Bytes         int       `json:"bytes"`
	SHA256        string    `json:"sha256"`
	CatalogID     string    `json:"catalog_id"`
	SourceURL     string    `json:"source_url"`
	CachedAt      time.Time `json:"cached_at"`
	Note          string    `json:"note"`
	MeshAvailable bool      `json:"mesh_available"`
}
type ModelCache struct {
	Directory string
	Client    *http.Client
}

func (c ModelCache) path(id, suffix string) string { return filepath.Join(c.Directory, id+suffix) }
func (c ModelCache) List() ([]Model, error) {
	files, e := filepath.Glob(c.path("*", ".meta.json"))
	if e != nil {
		return nil, e
	}
	out := []Model{}
	for _, p := range files {
		id := strings.TrimSuffix(filepath.Base(p), ".meta.json")
		m, e := c.Get(id)
		if e != nil {
			return nil, e
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CachedAt.Before(out[j].CachedAt) })
	return out, nil
}
func (c ModelCache) Get(id string) (Model, error) {
	var m Model
	if !validID(id) {
		return m, errors.New("invalid model ID")
	}
	b, e := os.ReadFile(c.path(id, ".meta.json"))
	if e != nil {
		return m, e
	}
	e = json.Unmarshal(b, &m)
	if e == nil && (m.ID != id || m.SHA256 != id) {
		e = errors.New("model metadata identity mismatch")
	}
	_, me := os.Stat(c.path(id, ".mesh.json"))
	m.MeshAvailable = me == nil
	return m, e
}
func (c ModelCache) Content(id string) ([]byte, error) {
	if _, e := c.Get(id); e != nil {
		return nil, e
	}
	b, e := os.ReadFile(c.path(id, ".original"))
	if e == nil {
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != id {
			return nil, errors.New("cached model checksum mismatch")
		}
	}
	return b, e
}
func atomicFile(path string, b []byte) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".model-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}
func (c ModelCache) Import(name string, b []byte, source, catalog string) (Model, error) {
	var m Model
	if len(b) == 0 || len(b) > MaxModelBytes {
		return m, errors.New("models must contain 1 byte to 32 MiB of data")
	}
	name = filepath.Base(name)
	if len(name) > 180 {
		return m, errors.New("model filename too long")
	}
	format := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if format == "stp" {
		format = "step"
	}
	switch format {
	case "step":
		if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("ISO-10303-21;")) || !bytes.Contains(b, []byte("END-ISO-10303-21;")) {
			return m, errors.New("file is not a STEP exchange file")
		}
	case "stl":
		binaryOK := len(b) >= 84 && uint64(84)+uint64(binary.LittleEndian.Uint32(b[80:84]))*50 == uint64(len(b))
		asciiOK := bytes.HasPrefix(bytes.TrimSpace(b), []byte("solid")) && bytes.Contains(b, []byte("endsolid")) && bytes.Contains(b, []byte("vertex"))
		if !binaryOK && !asciiOK {
			return m, errors.New("file is not a binary or ASCII STL")
		}
	default:
		return m, errors.New("supported model formats: STEP (.step/.stp) and STL")
	}
	sum := sha256.Sum256(b)
	id := hex.EncodeToString(sum[:])
	if old, e := c.Get(id); e == nil {
		if old.Format == "stl" && !old.MeshAvailable {
			if parsed, pe := ParseSTL(old.Name, b); pe == nil {
				if _, se := c.SaveMesh(id, parsed); se == nil {
					old.MeshAvailable = true
				}
			}
		}
		return old, nil
	}
	m = Model{ID: id, Name: name, Format: format, Bytes: len(b), SHA256: id, CatalogID: catalog, SourceURL: source, CachedAt: time.Now().UTC(), Note: "Visual reference only. Units, orientation, installed opening and placement require verification. No vendor CAD is bundled or redistributed."}
	if e := atomicFile(c.path(id, ".original"), b); e != nil {
		return m, e
	}
	meta, _ := json.Marshal(m)
	if e := atomicFile(c.path(id, ".meta.json"), meta); e != nil {
		return m, e
	}
	if format == "stl" {
		if parsed, pe := ParseSTL(name, b); pe == nil {
			if _, se := c.SaveMesh(id, parsed); se == nil {
				m.MeshAvailable = true
			}
		}
	}
	return m, nil
}
func (c ModelCache) Download(ctx context.Context, id string) (Model, error) {
	var item *CatalogItem
	for _, v := range Catalog() {
		if v.ID == id {
			copy := v
			item = &copy
			break
		}
	}
	if item == nil {
		return Model{}, errors.New("unknown vendor catalog entry")
	}
	list, e := c.List()
	if e != nil {
		return Model{}, e
	}
	for _, m := range list {
		if m.CatalogID == id && m.SourceURL == item.Download {
			if _, e := c.Content(m.ID); e != nil {
				return Model{}, e
			}
			return m, nil
		}
	}
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	copyClient := *client
	copyClient.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || r.URL.Scheme != "https" || r.URL.Host != "saundersmachineworks.com" || r.URL.User != nil {
			return errors.New("vendor download redirect left the approved HTTPS host")
		}
		return nil
	}
	req, e := http.NewRequestWithContext(ctx, "GET", item.Download, nil)
	if e != nil {
		return Model{}, e
	}
	resp, e := copyClient.Do(req)
	if e != nil {
		return Model{}, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Model{}, fmt.Errorf("vendor download returned HTTP %d", resp.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, MaxModelBytes+1))
	if e != nil {
		return Model{}, e
	}
	return c.Import(filepath.Base(req.URL.Path), b, item.Download, id)
}
