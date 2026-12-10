package workspace

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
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
	m, e := c.Get(id)
	if e != nil {
		return d, e
	}
	b, e := os.ReadFile(c.path(id, ".mesh.json"))
	if e != nil {
		if errors.Is(e, os.ErrNotExist) && m.Format == "stl" {
			orig, oe := c.Content(id)
			if oe != nil {
				return d, oe
			}
			parsed, pe := ParseSTL(m.Name, orig)
			if pe != nil {
				return d, pe
			}
			return c.SaveMesh(id, parsed)
		}
		return d, e
	}
	if e = json.Unmarshal(b, &d); e != nil {
		return d, e
	}
	return d, d.Validate()
}

// ParseSTL parses binary or ASCII STL bytes into validated millimeter MeshData
// with vertex deduplication so imported STLs are immediately usable for 3D CAD
// Target Diff and workholding clearance checks without a browser conversion step.
func ParseSTL(name string, b []byte) (MeshData, error) {
	meshName := strings.TrimSpace(name)
	if meshName == "" {
		meshName = "model"
	}
	if len(meshName) > 256 {
		meshName = meshName[:256]
	}

	type vkey [3]uint32
	vmap := make(map[vkey]uint32)
	var positions []float64
	var indices []uint32

	addVertex := func(x, y, z float64) (uint32, error) {
		if !finite(x) || !finite(y) || !finite(z) {
			return 0, errors.New("STL contains non-finite vertex coordinate")
		}
		k := vkey{math.Float32bits(float32(x)), math.Float32bits(float32(y)), math.Float32bits(float32(z))}
		if idx, ok := vmap[k]; ok {
			return idx, nil
		}
		if len(positions)/3 >= 500000 {
			return 0, errors.New("STL exceeds 500,000 unique vertices")
		}
		idx := uint32(len(positions) / 3)
		vmap[k] = idx
		positions = append(positions, x, y, z)
		return idx, nil
	}

	isBinary := len(b) >= 84 && uint64(84)+uint64(binary.LittleEndian.Uint32(b[80:84]))*50 == uint64(len(b))
	if isBinary {
		triCount := int(binary.LittleEndian.Uint32(b[80:84]))
		if triCount == 0 || triCount > 1000000 {
			return MeshData{}, errors.New("STL triangle count must be 1–1,000,000")
		}
		indices = make([]uint32, 0, triCount*3)
		for i := 0; i < triCount; i++ {
			off := 84 + i*50 + 12
			for v := 0; v < 3; v++ {
				vo := off + v*12
				x := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[vo : vo+4])))
				y := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[vo+4 : vo+8])))
				z := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[vo+8 : vo+12])))
				idx, err := addVertex(x, y, z)
				if err != nil {
					return MeshData{}, err
				}
				indices = append(indices, idx)
			}
		}
	} else {
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(strings.ToLower(line), "vertex ") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 4 {
				return MeshData{}, errors.New("malformed ASCII STL vertex line")
			}
			x, ex := strconv.ParseFloat(fields[1], 64)
			y, ey := strconv.ParseFloat(fields[2], 64)
			z, ez := strconv.ParseFloat(fields[3], 64)
			if ex != nil || ey != nil || ez != nil {
				return MeshData{}, errors.New("invalid numeric value in ASCII STL vertex")
			}
			idx, err := addVertex(x, y, z)
			if err != nil {
				return MeshData{}, err
			}
			indices = append(indices, idx)
			if len(indices) > 3000000 {
				return MeshData{}, errors.New("STL exceeds 1,000,000 triangles")
			}
		}
		if err := sc.Err(); err != nil {
			return MeshData{}, err
		}
	}

	if len(indices) == 0 || len(indices)%3 != 0 {
		return MeshData{}, errors.New("STL contains no complete triangles")
	}

	data := MeshData{
		Units: "mm",
		Meshes: []Mesh{{
			Name:      meshName,
			Positions: positions,
			Indices:   indices,
		}},
		Converter: "cncdeck-stl-parser",
	}
	if err := data.Validate(); err != nil {
		return MeshData{}, err
	}
	return data, nil
}
