package workspace

import (
	"encoding/json"
	"errors"
	"os"
)

// Meshes contain only local geometry. External URLs, textures and scripts are
// not accepted. Dimensions are derived from vertices, never a fit-to-box scale.
type Mesh struct {
	Name      string    `json:"name"`
	Positions []float64 `json:"positions"`
	Indices   []uint32  `json:"indices"`
	Color     []float64 `json:"color,omitempty"`
}
type MeshData struct {
	Units     string   `json:"units"`
	Meshes    []Mesh   `json:"meshes"`
	Bounds    *Extents `json:"bounds,omitempty"`
	Converter string   `json:"converter"`
}

func (d *MeshData) Validate() error {
	if d.Units != "mm" || len(d.Meshes) == 0 || len(d.Meshes) > 512 {
		return errors.New("mesh data requires millimeters and 1–512 meshes")
	}
	count, indices := 0, 0
	var min, max Vec3
	first := true
	for _, m := range d.Meshes {
		if len(m.Name) > 256 || len(m.Positions) < 9 || len(m.Positions)%3 != 0 || len(m.Indices) == 0 || len(m.Indices)%3 != 0 {
			return errors.New("invalid mesh arrays")
		}
		count += len(m.Positions) / 3
		indices += len(m.Indices)
		if count > 500000 || indices > 3000000 {
			return errors.New("model exceeds 500,000 vertices or 1,000,000 triangles")
		}
		for i := 0; i < len(m.Positions); i += 3 {
			v := Vec3{m.Positions[i], m.Positions[i+1], m.Positions[i+2]}
			if !validVec(v, false) {
				return errors.New("invalid mesh coordinates")
			}
			if first {
				min, max = v, v
				first = false
			}
			for a, x := range v {
				if x < min[a] {
					min[a] = x
				}
				if x > max[a] {
					max[a] = x
				}
			}
		}
		for _, index := range m.Indices {
			if int(index) >= len(m.Positions)/3 {
				return errors.New("mesh triangle index out of range")
			}
		}
		if len(m.Color) != 0 && len(m.Color) != 3 {
			return errors.New("mesh colors require RGB")
		}
		for _, x := range m.Color {
			if !finite(x) || x < 0 || x > 1 {
				return errors.New("invalid mesh color")
			}
		}
	}
	if len(d.Converter) > 120 {
		return errors.New("invalid converter label")
	}
	d.Bounds = &Extents{min, max}
	return nil
}
func (c ModelCache) SaveMesh(id string, d MeshData) (MeshData, error) {
	if _, e := c.Content(id); e != nil {
		return d, e
	}
	if e := d.Validate(); e != nil {
		return d, e
	}
	b, e := json.Marshal(d)
	if e != nil {
		return d, e
	}
	return d, atomicFile(c.path(id, ".mesh.json"), b)
}
func (c ModelCache) Mesh(id string) (MeshData, error) {
	var d MeshData
	if _, e := c.Get(id); e != nil {
		return d, e
	}
	b, e := os.ReadFile(c.path(id, ".mesh.json"))
	if e != nil {
		return d, e
	}
	if e = json.Unmarshal(b, &d); e != nil {
		return d, e
	}
	return d, d.Validate()
}
