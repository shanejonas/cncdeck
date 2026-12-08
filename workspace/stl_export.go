package workspace

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const (
	stlHeaderBytes   = 80
	stlCountBytes    = 4
	stlTriangleBytes = 50
)

// STLExportSummary describes a binary STL export's geometry counts, byte size,
// coordinate frame, and axis-aligned extents.
type STLExportSummary struct {
	TriangleCount uint32   `json:"triangle_count"`
	Bytes         int      `json:"bytes"`
	ObstacleCount int      `json:"obstacle_count"`
	ObstacleNames []string `json:"obstacle_names,omitempty"`
	Frame         string   `json:"frame"`
	BoundsMin     Vec3     `json:"bounds_min_mm"`
	BoundsMax     Vec3     `json:"bounds_max_mm"`
}

func unitNormal(a, b, c Vec3) Vec3 {
	n := cross(sub(b, a), sub(c, a))
	length := norm(n)
	if length <= 1e-12 || !finite(length) {
		return Vec3{0, 0, 0}
	}
	return Vec3{n[0] / length, n[1] / length, n[2] / length}
}

type binarySTLWriter struct {
	buf       []byte
	offset    int
	triCount  uint32
	boundsMin Vec3
	boundsMax Vec3
	hasVerts  bool
}

func newBinarySTLWriter(header string, expectedTriangles uint32) *binarySTLWriter {
	totalBytes := stlHeaderBytes + stlCountBytes + int(expectedTriangles)*stlTriangleBytes
	buf := make([]byte, totalBytes)
	copy(buf[:stlHeaderBytes], header)
	return &binarySTLWriter{
		buf:    buf,
		offset: stlHeaderBytes + stlCountBytes,
	}
}

func (w *binarySTLWriter) addTriangle(a, b, c Vec3) {
	n := unitNormal(a, b, c)
	need := w.offset + stlTriangleBytes
	if need > len(w.buf) {
		grown := make([]byte, need)
		copy(grown, w.buf)
		w.buf = grown
	}
	writeVec3 := func(v Vec3) {
		binary.LittleEndian.PutUint32(w.buf[w.offset:w.offset+4], math.Float32bits(float32(v[0])))
		binary.LittleEndian.PutUint32(w.buf[w.offset+4:w.offset+8], math.Float32bits(float32(v[1])))
		binary.LittleEndian.PutUint32(w.buf[w.offset+8:w.offset+12], math.Float32bits(float32(v[2])))
		w.offset += 12
	}
	writeVec3(n)
	writeVec3(a)
	writeVec3(b)
	writeVec3(c)
	binary.LittleEndian.PutUint16(w.buf[w.offset:w.offset+2], 0)
	w.offset += 2
	w.triCount++

	for _, v := range [3]Vec3{a, b, c} {
		if !w.hasVerts {
			w.boundsMin = v
			w.boundsMax = v
			w.hasVerts = true
			continue
		}
		for axis := 0; axis < 3; axis++ {
			if v[axis] < w.boundsMin[axis] {
				w.boundsMin[axis] = v[axis]
			}
			if v[axis] > w.boundsMax[axis] {
				w.boundsMax[axis] = v[axis]
			}
		}
	}
}

func (w *binarySTLWriter) finish() []byte {
	binary.LittleEndian.PutUint32(w.buf[stlHeaderBytes:stlHeaderBytes+stlCountBytes], w.triCount)
	return w.buf[:w.offset]
}

// boxFaceTriangles lists the 12 outward-facing triangles of an axis-aligned box
// indexed into its 8 corners:
// 0:(x0,y0,z0), 1:(x1,y0,z0), 2:(x1,y1,z0), 3:(x0,y1,z0),
// 4:(x0,y0,z1), 5:(x1,y0,z1), 6:(x1,y1,z1), 7:(x0,y1,z1).
var boxFaceTriangles = [12][3]int{
	// Bottom (-Z)
	{0, 3, 2},
	{0, 2, 1},
	// Top (+Z)
	{4, 5, 6},
	{4, 6, 7},
	// Front (-Y)
	{0, 1, 5},
	{0, 5, 4},
	// Back (+Y)
	{3, 7, 6},
	{3, 6, 2},
	// Left (-X)
	{0, 4, 7},
	{0, 7, 3},
	// Right (+X)
	{1, 2, 6},
	{1, 6, 5},
}

// DefaultWorkOriginInPlate returns s.WorkOrigin when non-zero, or otherwise
// computes the stock front-left-top corner in plate coordinates.
func DefaultWorkOriginInPlate(s Setup) (Pose, error) {
	if s.WorkOrigin != (Pose{}) {
		if !validPose(s.WorkOrigin) {
			return Pose{}, errors.New("invalid setup work origin pose")
		}
		return s.WorkOrigin, nil
	}
	if !validVec(s.Stock.Size, true) || !validPose(s.Stock.Pose) {
		return Pose{}, errors.New("invalid stock dimensions or pose for default work origin")
	}
	corner := Vec3{-s.Stock.Size[0] / 2, -s.Stock.Size[1] / 2, s.Stock.Size[2]}
	return Pose{
		Position: s.Stock.Pose.Apply(corner),
		Yaw:      s.Stock.Pose.Yaw,
	}, nil
}

// ExportObstaclesSTL exports every obstacle in Obstacles(s) (fixture plate,
// Gen3 vise bases/jaws, S1822 inserts, and non-vise fixtures) as a binary STL.
// When workOriginInPlate is nil, s.WorkOrigin is used (or the stock front-left-top
// corner if s.WorkOrigin is zero) and Frame is "G54". Passing a pointer to the
// zero Pose exports directly in the plate frame with Frame "plate".
func ExportObstaclesSTL(s Setup, workOriginInPlate *Pose) ([]byte, STLExportSummary, error) {
	var origin Pose
	frame := "G54"
	header := "CNCdeck G54 Fixtures"

	if workOriginInPlate != nil {
		if !validPose(*workOriginInPlate) {
			return nil, STLExportSummary{}, errors.New("invalid work origin pose")
		}
		origin = *workOriginInPlate
		if origin == (Pose{}) {
			frame = "plate"
			header = "CNCdeck Plate Fixtures"
		}
	} else {
		var err error
		origin, err = DefaultWorkOriginInPlate(s)
		if err != nil {
			return nil, STLExportSummary{}, err
		}
	}

	obstacles := Obstacles(s)
	validBoxes := make([]Box, 0, len(obstacles))
	names := make([]string, 0, len(obstacles))
	for _, box := range obstacles {
		if !validPose(box.Pose) || !validVec(box.Min, false) || !validVec(box.Max, false) {
			return nil, STLExportSummary{}, fmt.Errorf("obstacle %q has invalid geometry or pose", box.Name)
		}
		if box.Max[0] <= box.Min[0] || box.Max[1] <= box.Min[1] || box.Max[2] <= box.Min[2] {
			continue
		}
		validBoxes = append(validBoxes, box)
		names = append(names, box.Name)
	}
	if len(validBoxes) == 0 {
		return nil, STLExportSummary{}, errors.New("no valid obstacles to export")
	}

	expectedTris := uint32(len(validBoxes) * 12)
	w := newBinarySTLWriter(header, expectedTris)

	for _, box := range validBoxes {
		x0, y0, z0 := box.Min[0], box.Min[1], box.Min[2]
		x1, y1, z1 := box.Max[0], box.Max[1], box.Max[2]
		localCorners := [8]Vec3{
			{x0, y0, z0},
			{x1, y0, z0},
			{x1, y1, z0},
			{x0, y1, z0},
			{x0, y0, z1},
			{x1, y0, z1},
			{x1, y1, z1},
			{x0, y1, z1},
		}
		var corners [8]Vec3
		for i, c := range localCorners {
			platePt := box.Pose.Apply(c)
			corners[i] = origin.Inverse(platePt)
		}
		for _, tri := range boxFaceTriangles {
			w.addTriangle(corners[tri[0]], corners[tri[1]], corners[tri[2]])
		}
	}

	data := w.finish()
	summary := STLExportSummary{
		TriangleCount: w.triCount,
		Bytes:         len(data),
		ObstacleCount: len(validBoxes),
		ObstacleNames: names,
		Frame:         frame,
		BoundsMin:     w.boundsMin,
		BoundsMax:     w.boundsMax,
	}
	return data, summary, nil
}

// ExportDexelSTL exports a machined DexelGrid (top sculpted surface, four outer
// walls, and bottom face) as a watertight binary STL in stock-local coordinates
// spanning [-StockSize[0]/2, +StockSize[0]/2] x [-StockSize[1]/2, +StockSize[1]/2]
// with Z=0 at the bottom face.
func ExportDexelSTL(grid DexelGrid) ([]byte, STLExportSummary, error) {
	if grid.NX <= 0 || grid.NY <= 0 || len(grid.Heights) != grid.NX*grid.NY {
		return nil, STLExportSummary{}, errors.New("dexel grid dimensions do not match height array length")
	}
	if !validVec(grid.StockSize, true) || !finite(grid.DX) || grid.DX <= 0 || !finite(grid.DY) || grid.DY <= 0 {
		return nil, STLExportSummary{}, errors.New("invalid dexel grid dimensions or cell spacing")
	}

	nx, ny := grid.NX, grid.NY
	sx, sy := grid.StockSize[0], grid.StockSize[1]
	dx := sx / float64(nx)
	dy := sy / float64(ny)
	halfSX := sx * 0.5
	halfSY := sy * 0.5

	// Build (NX+1) x (NY+1) top height vertices by averaging adjacent cells.
	vxCount := nx + 1
	vyCount := ny + 1
	topZ := make([]float64, vxCount*vyCount)
	for iy := 0; iy <= ny; iy++ {
		for ix := 0; ix <= nx; ix++ {
			var sum float64
			var count int
			for oy := -1; oy <= 0; oy++ {
				cy := iy + oy
				if cy < 0 || cy >= ny {
					continue
				}
				rowOff := cy * nx
				for ox := -1; ox <= 0; ox++ {
					cx := ix + ox
					if cx < 0 || cx >= nx {
						continue
					}
					h := float64(grid.Heights[rowOff+cx])
					if !finite(h) || h < 0 {
						h = 0
					}
					sum += h
					count++
				}
			}
			if count > 0 {
				topZ[iy*vxCount+ix] = sum / float64(count)
			}
		}
	}

	topVert := func(ix, iy int) Vec3 {
		return Vec3{
			-halfSX + float64(ix)*dx,
			-halfSY + float64(iy)*dy,
			topZ[iy*vxCount+ix],
		}
	}
	botVert := func(ix, iy int) Vec3 {
		return Vec3{
			-halfSX + float64(ix)*dx,
			-halfSY + float64(iy)*dy,
			0,
		}
	}

	totalTris := uint64(2*nx*ny + 6*(nx+ny))
	if totalTris > math.MaxUint32 {
		return nil, STLExportSummary{}, errors.New("dexel grid exceeds binary STL triangle count limit")
	}

	w := newBinarySTLWriter("CNCdeck Dexel Stock", uint32(totalTris))

	// 1. Top sculpted surface (+Z outward).
	for iy := 0; iy < ny; iy++ {
		for ix := 0; ix < nx; ix++ {
			v00 := topVert(ix, iy)
			v10 := topVert(ix+1, iy)
			v11 := topVert(ix+1, iy+1)
			v01 := topVert(ix, iy+1)
			w.addTriangle(v00, v10, v11)
			w.addTriangle(v00, v11, v01)
		}
	}

	// 2. Four outer walls + 3. Bottom face fan from (0, 0, 0) (-Z outward).
	botCenter := Vec3{0, 0, 0}
	emitWallAndBottom := func(b0, b1, t0, t1 Vec3) {
		w.addTriangle(b0, b1, t1)
		w.addTriangle(b0, t1, t0)
		w.addTriangle(botCenter, b1, b0)
	}

	// Front wall (iy = 0, outward -Y): ix from 0 to nx-1.
	for ix := 0; ix < nx; ix++ {
		emitWallAndBottom(botVert(ix, 0), botVert(ix+1, 0), topVert(ix, 0), topVert(ix+1, 0))
	}
	// Right wall (ix = nx, outward +X): iy from 0 to ny-1.
	for iy := 0; iy < ny; iy++ {
		emitWallAndBottom(botVert(nx, iy), botVert(nx, iy+1), topVert(nx, iy), topVert(nx, iy+1))
	}
	// Back wall (iy = ny, outward +Y): ix from nx down to 1.
	for ix := nx - 1; ix >= 0; ix-- {
		emitWallAndBottom(botVert(ix+1, ny), botVert(ix, ny), topVert(ix+1, ny), topVert(ix, ny))
	}
	// Left wall (ix = 0, outward -X): iy from ny down to 1.
	for iy := ny - 1; iy >= 0; iy-- {
		emitWallAndBottom(botVert(0, iy+1), botVert(0, iy), topVert(0, iy+1), topVert(0, iy))
	}

	data := w.finish()
	summary := STLExportSummary{
		TriangleCount: w.triCount,
		Bytes:         len(data),
		ObstacleCount: 1,
		ObstacleNames: []string{"stock"},
		Frame:         "stock",
		BoundsMin:     w.boundsMin,
		BoundsMax:     w.boundsMax,
	}
	return data, summary, nil
}
