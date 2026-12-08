package workspace

import (
	"cncdeck/gcode"
	"fmt"
	"math"
	"sort"
)

const (
	bvhLeafMaxTriangles = 8
	bvhGeomEpsilon      = 1e-12
	bvhGoldenRatio      = 0.6180339887498949
	bvhGoldenMaxIters   = 32
	bvhGoldenTolMM      = 1e-6
)

// AABB is an axis-aligned box defined by its minimum and maximum corners.
type AABB struct {
	Min Vec3 `json:"min"`
	Max Vec3 `json:"max"`
}

func emptyAABB() AABB {
	return AABB{
		Min: Vec3{math.Inf(1), math.Inf(1), math.Inf(1)},
		Max: Vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)},
	}
}

func (b *AABB) expandPoint(p Vec3) {
	for i := 0; i < 3; i++ {
		if p[i] < b.Min[i] {
			b.Min[i] = p[i]
		}
		if p[i] > b.Max[i] {
			b.Max[i] = p[i]
		}
	}
}

func (b *AABB) expandBox(o AABB) {
	for i := 0; i < 3; i++ {
		if o.Min[i] < b.Min[i] {
			b.Min[i] = o.Min[i]
		}
		if o.Max[i] > b.Max[i] {
			b.Max[i] = o.Max[i]
		}
	}
}

func (b AABB) longestAxis() int {
	dx := b.Max[0] - b.Min[0]
	dy := b.Max[1] - b.Min[1]
	dz := b.Max[2] - b.Min[2]
	if dy >= dx && dy >= dz {
		return 1
	}
	if dz >= dx && dz >= dy {
		return 2
	}
	return 0
}

// MeshPart pairs a local-frame triangle mesh with its plate-frame pose.
type MeshPart struct {
	Name string `json:"name,omitempty"`
	Mesh Mesh   `json:"mesh"`
	Pose Pose   `json:"pose"`
}

type bvhTriangle struct {
	v0, v1, v2 Vec3
	centroid   Vec3
	box        AABB
}

type bvhNode struct {
	box   AABB
	left  int
	right int
	start int
	count int
}

// BVH is an axis-aligned bounding volume hierarchy over posed triangle meshes.
type BVH struct {
	nodes []bvhNode
	tris  []bvhTriangle
}

// BuildBVH builds an AABB BVH for mesh positioned by pose.
// Empty meshes return an empty BVH whose collision queries return false.
func BuildBVH(mesh Mesh, pose Pose) *BVH {
	return BuildBVHFromParts([]MeshPart{{Name: mesh.Name, Mesh: mesh, Pose: pose}})
}

// BuildBVHFromMeshData builds a single AABB BVH for all meshes in data positioned by pose.
func BuildBVHFromMeshData(data MeshData, pose Pose) *BVH {
	parts := make([]MeshPart, len(data.Meshes))
	for i, m := range data.Meshes {
		parts[i] = MeshPart{Name: m.Name, Mesh: m, Pose: pose}
	}
	return BuildBVHFromParts(parts)
}

// BuildBVHFromParts builds a single AABB BVH across multiple posed mesh parts.
func BuildBVHFromParts(parts []MeshPart) *BVH {
	totalTris := 0
	for _, part := range parts {
		totalTris += len(part.Mesh.Indices) / 3
	}
	tris := make([]bvhTriangle, 0, totalTris)
	for _, part := range parts {
		pos := part.Mesh.Positions
		idx := part.Mesh.Indices
		nVerts := len(pos) / 3
		if nVerts < 3 || len(idx) < 3 {
			continue
		}
		for i := 0; i+2 < len(idx); i += 3 {
			i0, i1, i2 := int(idx[i]), int(idx[i+1]), int(idx[i+2])
			if i0 < 0 || i1 < 0 || i2 < 0 || i0 >= nVerts || i1 >= nVerts || i2 >= nVerts {
				continue
			}
			p0 := Vec3{pos[3*i0], pos[3*i0+1], pos[3*i0+2]}
			p1 := Vec3{pos[3*i1], pos[3*i1+1], pos[3*i1+2]}
			p2 := Vec3{pos[3*i2], pos[3*i2+1], pos[3*i2+2]}
			if !finiteVec(p0) || !finiteVec(p1) || !finiteVec(p2) {
				continue
			}
			v0 := part.Pose.Apply(p0)
			v1 := part.Pose.Apply(p1)
			v2 := part.Pose.Apply(p2)
			box := emptyAABB()
			box.expandPoint(v0)
			box.expandPoint(v1)
			box.expandPoint(v2)
			centroid := Vec3{
				(v0[0] + v1[0] + v2[0]) / 3.0,
				(v0[1] + v1[1] + v2[1]) / 3.0,
				(v0[2] + v1[2] + v2[2]) / 3.0,
			}
			tris = append(tris, bvhTriangle{
				v0: v0, v1: v1, v2: v2,
				centroid: centroid,
				box:      box,
			})
		}
	}
	if len(tris) == 0 {
		return &BVH{}
	}
	b := &BVH{
		nodes: make([]bvhNode, 0, max(1, (2*len(tris))/bvhLeafMaxTriangles+2)),
		tris:  tris,
	}
	b.buildNode(0, len(tris))
	return b
}

func finiteVec(v Vec3) bool {
	return finite(v[0]) && finite(v[1]) && finite(v[2])
}

func (b *BVH) buildNode(start, count int) int {
	nodeIdx := len(b.nodes)
	b.nodes = append(b.nodes, bvhNode{left: -1, right: -1, start: start, count: count})

	box := emptyAABB()
	for i := start; i < start+count; i++ {
		box.expandBox(b.tris[i].box)
	}
	b.nodes[nodeIdx].box = box

	if count <= bvhLeafMaxTriangles {
		return nodeIdx
	}

	axis := box.longestAxis()
	subSlice := b.tris[start : start+count]
	sort.Slice(subSlice, func(i, j int) bool {
		return subSlice[i].centroid[axis] < subSlice[j].centroid[axis]
	})

	mid := count / 2
	leftIdx := b.buildNode(start, mid)
	rightIdx := b.buildNode(start+mid, count-mid)
	b.nodes[nodeIdx].left = leftIdx
	b.nodes[nodeIdx].right = rightIdx
	b.nodes[nodeIdx].count = 0
	return nodeIdx
}

// Empty reports whether the BVH contains zero triangles.
func (b *BVH) Empty() bool {
	return b == nil || len(b.nodes) == 0 || len(b.tris) == 0
}

// TriangleCount returns the number of triangles indexed by the BVH.
func (b *BVH) TriangleCount() int {
	if b == nil {
		return 0
	}
	return len(b.tris)
}

// Bounds returns the root AABB minimum and maximum corners.
func (b *BVH) Bounds() (Vec3, Vec3) {
	if b.Empty() {
		return Vec3{}, Vec3{}
	}
	return b.nodes[0].box.Min, b.nodes[0].box.Max
}

// SegmentHits tests whether segment a->b comes within radius of any triangle
// in the BVH. On a hit, it returns the earliest hit point along a->b and true.
func (b *BVH) SegmentHits(a, bPos Vec3, radius float64) (Vec3, bool) {
	if b.Empty() || radius < 0 || !finite(radius) {
		return Vec3{}, false
	}
	threshSq := radius*radius + bvhGeomEpsilon
	ab := sub(bPos, a)
	abLenSq := dot(ab, ab)

	bestHit := false
	bestT := math.Inf(1)
	bestDistSq := math.Inf(1)
	var bestPt Vec3

	stack := make([]int, 0, 64)
	stack = append(stack, 0)
	for len(stack) > 0 {
		idx := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		node := b.nodes[idx]

		expandedMin := Vec3{node.box.Min[0] - radius, node.box.Min[1] - radius, node.box.Min[2] - radius}
		expandedMax := Vec3{node.box.Max[0] + radius, node.box.Max[1] + radius, node.box.Max[2] + radius}
		if !segmentHitsAABB(a, bPos, expandedMin, expandedMax) {
			continue
		}

		if node.left == -1 {
			for i := node.start; i < node.start+node.count; i++ {
				tri := b.tris[i]
				triMin := Vec3{tri.box.Min[0] - radius, tri.box.Min[1] - radius, tri.box.Min[2] - radius}
				triMax := Vec3{tri.box.Max[0] + radius, tri.box.Max[1] + radius, tri.box.Max[2] + radius}
				if !segmentHitsAABB(a, bPos, triMin, triMax) {
					continue
				}
				segPt, dSq := segmentTriangleClosest(a, bPos, tri.v0, tri.v1, tri.v2)
				if dSq <= threshSq {
					t := 0.0
					if abLenSq > bvhGeomEpsilon {
						t = clamp(dot(sub(segPt, a), ab)/abLenSq, 0, 1)
					}
					if !bestHit || t < bestT-1e-9 || (math.Abs(t-bestT) <= 1e-9 && dSq < bestDistSq) {
						bestHit = true
						bestT = t
						bestDistSq = dSq
						bestPt = segPt
					}
				}
			}
			continue
		}
		stack = append(stack, node.right, node.left)
	}
	return bestPt, bestHit
}

// VerticalCylinderSweptHits tests whether a vertical cylinder of radius extending
// from zMin to zMax above the tool tip hits any triangle when swept along a->bPos.
func (b *BVH) VerticalCylinderSweptHits(a, bPos Vec3, radius, zMin, zMax float64) bool {
	if b.Empty() || radius < 0 || !finite(radius) || !finite(zMin) || !finite(zMax) {
		return false
	}
	if zMin > zMax {
		zMin, zMax = zMax, zMin
	}
	rSq := radius*radius + bvhGeomEpsilon

	stack := make([]int, 0, 64)
	stack = append(stack, 0)
	for len(stack) > 0 {
		idx := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		node := b.nodes[idx]

		expMin := Vec3{node.box.Min[0] - radius, node.box.Min[1] - radius, node.box.Min[2] - zMax}
		expMax := Vec3{node.box.Max[0] + radius, node.box.Max[1] + radius, node.box.Max[2] - zMin}
		if !segmentHitsAABB(a, bPos, expMin, expMax) {
			continue
		}

		if node.left == -1 {
			for i := node.start; i < node.start+node.count; i++ {
				tri := b.tris[i]
				tMin := Vec3{tri.box.Min[0] - radius, tri.box.Min[1] - radius, tri.box.Min[2] - zMax}
				tMax := Vec3{tri.box.Max[0] + radius, tri.box.Max[1] + radius, tri.box.Max[2] - zMin}
				if !segmentHitsAABB(a, bPos, tMin, tMax) {
					continue
				}
				if sweptVerticalCylinderHitsTriangle(a, bPos, rSq, zMin, zMax, tri) {
					return true
				}
			}
			continue
		}
		stack = append(stack, node.right, node.left)
	}
	return false
}

// MeshObstacle describes a triangle-mesh obstacle for exact BVH clearance checks.
// If BVH is nil, CheckMeshClearance builds one from Data (when non-nil) or Mesh using Pose.
type MeshObstacle struct {
	ID   string    `json:"id,omitempty"`
	Name string    `json:"name"`
	Pose Pose      `json:"pose"`
	Mesh Mesh      `json:"mesh,omitempty"`
	Data *MeshData `json:"mesh_data,omitempty"`
	BVH  *BVH      `json:"-"`
}

// MeshClearanceHit records one move overlapping a triangle-mesh obstacle.
type MeshClearanceHit struct {
	Line       int    `json:"line"`
	ObstacleID string `json:"obstacle_id,omitempty"`
	Obstacle   string `json:"obstacle"`
	Part       string `json:"part"` // "tool_tip", "exposed_tool", "holder"
	Motion     string `json:"motion"`
	Tool       *int   `json:"tool,omitempty"`
	StartPlate Vec3   `json:"start_plate_mm"`
	EndPlate   Vec3   `json:"end_plate_mm"`
	HitPlate   *Vec3  `json:"hit_plate_mm,omitempty"`
	Message    string `json:"message"`
}

// MeshClearanceReport summarizes exact triangle-mesh BVH clearance results across moves.
type MeshClearanceReport struct {
	Clear            bool               `json:"clear"`
	CoverageComplete bool               `json:"path_coverage_complete"`
	CheckedMoves     int                `json:"checked_moves"`
	SkippedMoves     int                `json:"skipped_moves"`
	ObstacleCount    int                `json:"obstacle_count"`
	TriangleCount    int                `json:"triangle_count"`
	Tool             *ToolEnvelope      `json:"assumed_tool,omitempty"`
	Hits             []MeshClearanceHit `json:"hits"`
	Warnings         []string           `json:"warnings"`
}

// CheckMeshClearance checks G-code moves mapped by workOrigin against exact
// triangle-mesh obstacles using AABB BVH acceleration.
func CheckMeshClearance(moves []gcode.Move, workOrigin Pose, obstacles []MeshObstacle, tool *ToolEnvelope) MeshClearanceReport {
	report := MeshClearanceReport{
		Clear:            true,
		CoverageComplete: true,
		ObstacleCount:    len(obstacles),
		Tool:             tool,
		Hits:             []MeshClearanceHit{},
		Warnings: []string{
			"Software preview only. Triangle-mesh clearance checks require verified CAD units, pose, work origin, and tool dimensions.",
		},
	}
	if tool == nil {
		report.Warnings = append(report.Warnings, "No tool envelope supplied: only the tool-tip centerline is checked against mesh obstacles.")
	}

	type preparedObstacle struct {
		id   string
		name string
		bvh  *BVH
	}
	prepared := make([]preparedObstacle, 0, len(obstacles))
	for _, obs := range obstacles {
		bvh := obs.BVH
		if bvh == nil {
			if obs.Data != nil {
				bvh = BuildBVHFromMeshData(*obs.Data, obs.Pose)
			} else {
				bvh = BuildBVH(obs.Mesh, obs.Pose)
			}
		}
		if bvh.Empty() {
			continue
		}
		name := obs.Name
		if name == "" {
			name = obs.ID
		}
		if name == "" {
			name = "mesh obstacle"
		}
		report.TriangleCount += bvh.TriangleCount()
		prepared = append(prepared, preparedObstacle{id: obs.ID, name: name, bvh: bvh})
	}

	for _, m := range moves {
		if m.MachineCoordinates || m.CoordinateSystem != "G54" {
			report.SkippedMoves++
			report.CoverageComplete = false
			continue
		}
		if m.Motion != "G0" && m.Motion != "G1" && m.Motion != "G2" && m.Motion != "G3" {
			report.SkippedMoves++
			report.CoverageComplete = false
			continue
		}
		if (m.Motion == "G2" || m.Motion == "G3") && m.Arc == nil {
			report.SkippedMoves++
			report.CoverageComplete = false
			continue
		}
		coordsKnown := true
		for i := 0; i < 3; i++ {
			if m.Start[i] == nil || m.End[i] == nil {
				coordsKnown = false
				break
			}
		}
		if !coordsKnown {
			report.SkippedMoves++
			report.CoverageComplete = false
			continue
		}

		report.CheckedMoves++
		startG54 := Vec3{*m.Start[0], *m.Start[1], *m.Start[2]}
		endG54 := Vec3{*m.End[0], *m.End[1], *m.End[2]}
		var platePts []Vec3
		if m.Arc != nil {
			g54Pts := sampleArcG54(startG54, endG54, m.Arc)
			platePts = make([]Vec3, len(g54Pts))
			for i, pt := range g54Pts {
				platePts[i] = workOrigin.Apply(pt)
			}
		} else {
			platePts = []Vec3{workOrigin.Apply(startG54), workOrigin.Apply(endG54)}
		}

		seen := map[string]bool{}
		recordHit := func(obs preparedObstacle, part string, segA, segB Vec3, hitPt *Vec3, msg string) {
			key := obs.id + "\x00" + obs.name + "\x00" + part
			if seen[key] {
				return
			}
			seen[key] = true
			var toolCopy *int
			if m.Tool != nil {
				t := *m.Tool
				toolCopy = &t
			}
			report.Hits = append(report.Hits, MeshClearanceHit{
				Line:       m.Line,
				ObstacleID: obs.id,
				Obstacle:   obs.name,
				Part:       part,
				Motion:     m.Motion,
				Tool:       toolCopy,
				StartPlate: segA,
				EndPlate:   segB,
				HitPlate:   hitPt,
				Message:    msg,
			})
			report.Clear = false
		}

		for k := 0; k < len(platePts)-1; k++ {
			segA, segB := platePts[k], platePts[k+1]
			for _, obs := range prepared {
				if tool == nil {
					if pt, hit := obs.bvh.SegmentHits(segA, segB, 0); hit {
						hitCopy := pt
						recordHit(obs, "tool_tip", segA, segB, &hitCopy, fmt.Sprintf("Line %d (%s): tool tip hits mesh obstacle %s", m.Line, m.Motion, obs.name))
					}
					continue
				}
				if obs.bvh.VerticalCylinderSweptHits(segA, segB, tool.Diameter/2, 0, tool.Stickout) {
					recordHit(obs, "exposed_tool", segA, segB, nil, fmt.Sprintf("Line %d (%s): exposed tool hits mesh obstacle %s", m.Line, m.Motion, obs.name))
				}
				if obs.bvh.VerticalCylinderSweptHits(segA, segB, tool.HolderDiameter/2, tool.Stickout, tool.Stickout+tool.HolderLength) {
					recordHit(obs, "holder", segA, segB, nil, fmt.Sprintf("Line %d (%s): tool holder hits mesh obstacle %s", m.Line, m.Motion, obs.name))
				}
			}
		}
	}

	if report.SkippedMoves > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("%d moves were skipped because they lacked known G54 start/end coordinates or supported motion parameters.", report.SkippedMoves))
	}
	return report
}

// --- Exact geometric primitives ---

func cross(a, b Vec3) Vec3 {
	return Vec3{
		a[1]*b[2] - a[2]*b[1],
		a[2]*b[0] - a[0]*b[2],
		a[0]*b[1] - a[1]*b[0],
	}
}

func distSq3(a, b Vec3) float64 {
	d := sub(a, b)
	return dot(d, d)
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func segmentHitsAABB(a, b, boxMin, boxMax Vec3) bool {
	lo, hi := 0.0, 1.0
	for i := 0; i < 3; i++ {
		d := b[i] - a[i]
		if math.Abs(d) < bvhGeomEpsilon {
			if a[i] < boxMin[i]-bvhGeomEpsilon || a[i] > boxMax[i]+bvhGeomEpsilon {
				return false
			}
			continue
		}
		invD := 1.0 / d
		t0 := (boxMin[i] - a[i]) * invD
		t1 := (boxMax[i] - a[i]) * invD
		if t0 > t1 {
			t0, t1 = t1, t0
		}
		if t0 > lo {
			lo = t0
		}
		if t1 < hi {
			hi = t1
		}
		if lo > hi+bvhGeomEpsilon {
			return false
		}
	}
	return true
}

// segmentIntersectsTriangle runs the Möller–Trumbore intersection test for segment a->b.
func segmentIntersectsTriangle(a, b, v0, v1, v2 Vec3) (Vec3, bool) {
	dir := sub(b, a)
	e1 := sub(v1, v0)
	e2 := sub(v2, v0)
	pvec := cross(dir, e2)
	det := dot(e1, pvec)
	if math.Abs(det) < bvhGeomEpsilon {
		return Vec3{}, false
	}
	invDet := 1.0 / det
	tvec := sub(a, v0)
	u := dot(tvec, pvec) * invDet
	if u < -1e-9 || u > 1.0+1e-9 {
		return Vec3{}, false
	}
	qvec := cross(tvec, e1)
	v := dot(dir, qvec) * invDet
	if v < -1e-9 || u+v > 1.0+1e-9 {
		return Vec3{}, false
	}
	t := dot(e2, qvec) * invDet
	if t < -1e-9 || t > 1.0+1e-9 {
		return Vec3{}, false
	}
	t = clamp(t, 0, 1)
	return add(a, mul(dir, t)), true
}

// closestPointOnTriangle computes the exact closest point on triangle (a, b, c) to p.
func closestPointOnTriangle(p, a, b, c Vec3) Vec3 {
	ab := sub(b, a)
	ac := sub(c, a)
	ap := sub(p, a)
	d1 := dot(ab, ap)
	d2 := dot(ac, ap)
	if d1 <= 0 && d2 <= 0 {
		return a
	}

	bp := sub(p, b)
	d3 := dot(ab, bp)
	d4 := dot(ac, bp)
	if d3 >= 0 && d4 <= d3 {
		return b
	}

	vc := d1*d4 - d3*d2
	if vc <= 0 && d1 >= 0 && d3 <= 0 {
		v := d1 / (d1 - d3)
		return add(a, mul(ab, v))
	}

	cp := sub(p, c)
	d5 := dot(ab, cp)
	d6 := dot(ac, cp)
	if d6 >= 0 && d5 <= d6 {
		return c
	}

	vb := d5*d2 - d1*d6
	if vb <= 0 && d2 >= 0 && d6 <= 0 {
		w := d2 / (d2 - d6)
		return add(a, mul(ac, w))
	}

	va := d3*d6 - d5*d4
	if va <= 0 && (d4-d3) >= 0 && (d5-d6) >= 0 {
		w := (d4 - d3) / ((d4 - d3) + (d5 - d6))
		return add(b, mul(sub(c, b), w))
	}

	denom := 1.0 / (va + vb + vc)
	v := vb * denom
	w := vc * denom
	return add(a, add(mul(ab, v), mul(ac, w)))
}

// closestPointsSegments returns the closest point on segment p1->q1, the closest
// point on segment p2->q2, and their squared Euclidean distance.
func closestPointsSegments(p1, q1, p2, q2 Vec3) (Vec3, Vec3, float64) {
	d1 := sub(q1, p1)
	d2 := sub(q2, p2)
	r := sub(p1, p2)
	a := dot(d1, d1)
	e := dot(d2, d2)
	f := dot(d2, r)

	var s, t float64
	if a <= bvhGeomEpsilon && e <= bvhGeomEpsilon {
		return p1, p2, distSq3(p1, p2)
	}
	if a <= bvhGeomEpsilon {
		s = 0
		t = clamp(f/e, 0, 1)
	} else {
		c := dot(d1, r)
		if e <= bvhGeomEpsilon {
			t = 0
			s = clamp(-c/a, 0, 1)
		} else {
			b := dot(d1, d2)
			denom := a*e - b*b
			if denom > bvhGeomEpsilon {
				s = clamp((b*f-c*e)/denom, 0, 1)
			} else {
				s = 0
			}
			t = (b*s + f) / e
			if t < 0 {
				t = 0
				s = clamp(-c/a, 0, 1)
			} else if t > 1 {
				t = 1
				s = clamp((b-c)/a, 0, 1)
			}
		}
	}
	c1 := add(p1, mul(d1, s))
	c2 := add(p2, mul(d2, t))
	return c1, c2, distSq3(c1, c2)
}

// segmentTriangleClosest returns the point on segment a->b closest to triangle (v0, v1, v2)
// and the squared Euclidean distance between segment a->b and the triangle.
func segmentTriangleClosest(a, b, v0, v1, v2 Vec3) (Vec3, float64) {
	if hitPt, ok := segmentIntersectsTriangle(a, b, v0, v1, v2); ok {
		return hitPt, 0
	}

	qa := closestPointOnTriangle(a, v0, v1, v2)
	bestPt := a
	bestDistSq := distSq3(a, qa)

	qb := closestPointOnTriangle(b, v0, v1, v2)
	if d := distSq3(b, qb); d < bestDistSq {
		bestDistSq = d
		bestPt = b
	}

	edges := [3][2]Vec3{{v0, v1}, {v1, v2}, {v2, v0}}
	for _, edge := range edges {
		c1, _, d := closestPointsSegments(a, b, edge[0], edge[1])
		if d < bestDistSq {
			bestDistSq = d
			bestPt = c1
		}
	}
	return bestPt, bestDistSq
}

// sweptVerticalCylinderHitsTriangle checks whether the vertical cylinder
// {(dx, dy, dz) : dx^2 + dy^2 <= rSq, zMin <= dz <= zMax} swept along a->b
// intersects triangle tri.
//
// At any fixed horizontal slice height z, the swept cylinder cross-section is a
// 2D capsule of radius r around the segment of a->b whose vertical cylinder
// covers z, and the triangle cross-section is a 2D segment (or 2D triangle if
// horizontal). Because both cross-sections come from convex polyhedra sliced by
// plane Z=z, the squared 2D distance f(z) is a convex function on [zLo, zHi],
// so checking critical Z planes followed by golden-section search finds the
// exact minimum squared distance.
func sweptVerticalCylinderHitsTriangle(a, b Vec3, rSq, zMin, zMax float64, tri bvhTriangle) bool {
	segMinZ := math.Min(a[2], b[2]) + zMin
	segMaxZ := math.Max(a[2], b[2]) + zMax
	zLo := math.Max(segMinZ, tri.box.Min[2])
	zHi := math.Min(segMaxZ, tri.box.Max[2])
	if zLo > zHi+bvhGeomEpsilon {
		return false
	}
	if zLo > zHi {
		zLo = zHi
	}

	isHorizontal := tri.box.Max[2]-tri.box.Min[2] <= bvhGeomEpsilon
	sliceDistSq := func(z float64) float64 {
		p0, p1, ok := sweptSegmentAtZ(a, b, zMin, zMax, z)
		if !ok {
			return math.Inf(1)
		}
		if isHorizontal {
			return segToTri2DDistSq(p0, p1, [2]float64{tri.v0[0], tri.v0[1]}, [2]float64{tri.v1[0], tri.v1[1]}, [2]float64{tri.v2[0], tri.v2[1]})
		}
		q0, q1, ok := triangleSliceAtZ(tri.v0, tri.v1, tri.v2, z)
		if !ok {
			return math.Inf(1)
		}
		return segToSeg2DDistSq(p0, p1, q0, q1)
	}

	if zHi-zLo <= bvhGeomEpsilon {
		return sliceDistSq(0.5*(zLo+zHi)) <= rSq
	}

	// Evaluate endpoints, midpoint, and any interior triangle vertex Z planes first.
	if sliceDistSq(zLo) <= rSq || sliceDistSq(zHi) <= rSq || sliceDistSq(0.5*(zLo+zHi)) <= rSq {
		return true
	}
	for _, vz := range []float64{tri.v0[2], tri.v1[2], tri.v2[2]} {
		if vz > zLo && vz < zHi {
			if sliceDistSq(vz) <= rSq {
				return true
			}
		}
	}

	// Golden-section minimization of convex f(z) over [zLo, zHi].
	lo, hi := zLo, zHi
	m1 := hi - bvhGoldenRatio*(hi-lo)
	m2 := lo + bvhGoldenRatio*(hi-lo)
	f1 := sliceDistSq(m1)
	if f1 <= rSq {
		return true
	}
	f2 := sliceDistSq(m2)
	if f2 <= rSq {
		return true
	}
	for iter := 0; iter < bvhGoldenMaxIters && (hi-lo) > bvhGoldenTolMM; iter++ {
		if f1 <= f2 {
			hi = m2
			m2 = m1
			f2 = f1
			m1 = hi - bvhGoldenRatio*(hi-lo)
			f1 = sliceDistSq(m1)
			if f1 <= rSq {
				return true
			}
		} else {
			lo = m1
			m1 = m2
			f1 = f2
			m2 = lo + bvhGoldenRatio*(hi-lo)
			f2 = sliceDistSq(m2)
			if f2 <= rSq {
				return true
			}
		}
	}
	return sliceDistSq(0.5*(lo+hi)) <= rSq
}

// sweptSegmentAtZ returns the XY segment of tool-tip positions along a->b whose
// vertical cylinder [zMin, zMax] spans height z.
func sweptSegmentAtZ(a, b Vec3, zMin, zMax, z float64) ([2]float64, [2]float64, bool) {
	dz := b[2] - a[2]
	tLo, tHi := 0.0, 1.0
	if math.Abs(dz) <= bvhGeomEpsilon {
		if z < a[2]+zMin-bvhGeomEpsilon || z > a[2]+zMax+bvhGeomEpsilon {
			return [2]float64{}, [2]float64{}, false
		}
	} else {
		// z - zMax <= a.z + t*dz <= z - zMin
		u0 := (z - zMax - a[2]) / dz
		u1 := (z - zMin - a[2]) / dz
		if u0 > u1 {
			u0, u1 = u1, u0
		}
		if u0 > tLo {
			tLo = u0
		}
		if u1 < tHi {
			tHi = u1
		}
		if tLo > tHi+bvhGeomEpsilon {
			return [2]float64{}, [2]float64{}, false
		}
		if tLo > tHi {
			tLo = tHi
		}
	}
	dx, dy := b[0]-a[0], b[1]-a[1]
	p0 := [2]float64{a[0] + tLo*dx, a[1] + tLo*dy}
	p1 := [2]float64{a[0] + tHi*dx, a[1] + tHi*dy}
	return p0, p1, true
}

// triangleSliceAtZ intersects a non-horizontal triangle with plane Z = z.
func triangleSliceAtZ(v0, v1, v2 Vec3, z float64) ([2]float64, [2]float64, bool) {
	var pts [6][2]float64
	n := 0
	verts := [3]Vec3{v0, v1, v2}
	for _, v := range verts {
		if math.Abs(v[2]-z) <= bvhGeomEpsilon {
			pts[n] = [2]float64{v[0], v[1]}
			n++
		}
	}
	edges := [3][2]Vec3{{v0, v1}, {v1, v2}, {v2, v0}}
	for _, e := range edges {
		da := e[0][2] - z
		db := e[1][2] - z
		if (da < -bvhGeomEpsilon && db > bvhGeomEpsilon) || (da > bvhGeomEpsilon && db < -bvhGeomEpsilon) {
			t := da / (da - db)
			pts[n] = [2]float64{
				e[0][0] + t*(e[1][0]-e[0][0]),
				e[0][1] + t*(e[1][1]-e[0][1]),
			}
			n++
		}
	}
	if n == 0 {
		return [2]float64{}, [2]float64{}, false
	}
	if n == 1 {
		return pts[0], pts[0], true
	}
	// When multiple points exist (collinear along the intersection line), pick the
	// farthest pair so duplicates at shared vertices collapse cleanly.
	bestA, bestB := pts[0], pts[1]
	bestDist := distSq2(bestA, bestB)
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if d := distSq2(pts[i], pts[j]); d > bestDist {
				bestDist = d
				bestA, bestB = pts[i], pts[j]
			}
		}
	}
	return bestA, bestB, true
}

func distSq2(a, b [2]float64) float64 {
	dx, dy := a[0]-b[0], a[1]-b[1]
	return dx*dx + dy*dy
}

func pointToSeg2DDistSq(p, a, b [2]float64) float64 {
	abx, aby := b[0]-a[0], b[1]-a[1]
	lenSq := abx*abx + aby*aby
	if lenSq <= bvhGeomEpsilon {
		return distSq2(p, a)
	}
	t := clamp(((p[0]-a[0])*abx+(p[1]-a[1])*aby)/lenSq, 0, 1)
	cx, cy := a[0]+t*abx, a[1]+t*aby
	dx, dy := p[0]-cx, p[1]-cy
	return dx*dx + dy*dy
}

func orient2D(a, b, c [2]float64) float64 {
	return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0])
}

func segsIntersect2D(a, b, c, d [2]float64) bool {
	o1 := orient2D(a, b, c)
	o2 := orient2D(a, b, d)
	o3 := orient2D(c, d, a)
	o4 := orient2D(c, d, b)
	if ((o1 > 0 && o2 < 0) || (o1 < 0 && o2 > 0)) && ((o3 > 0 && o4 < 0) || (o3 < 0 && o4 > 0)) {
		return true
	}
	return false
}

func segToSeg2DDistSq(a, b, c, d [2]float64) float64 {
	if segsIntersect2D(a, b, c, d) {
		return 0
	}
	best := pointToSeg2DDistSq(a, c, d)
	if v := pointToSeg2DDistSq(b, c, d); v < best {
		best = v
	}
	if v := pointToSeg2DDistSq(c, a, b); v < best {
		best = v
	}
	if v := pointToSeg2DDistSq(d, a, b); v < best {
		best = v
	}
	return best
}

func pointInTri2D(p, a, b, c [2]float64) bool {
	if math.Abs(orient2D(a, b, c)) <= bvhGeomEpsilon {
		return false
	}
	d1 := orient2D(a, b, p)
	d2 := orient2D(b, c, p)
	d3 := orient2D(c, a, p)
	hasNeg := (d1 < -bvhGeomEpsilon) || (d2 < -bvhGeomEpsilon) || (d3 < -bvhGeomEpsilon)
	hasPos := (d1 > bvhGeomEpsilon) || (d2 > bvhGeomEpsilon) || (d3 > bvhGeomEpsilon)
	return !(hasNeg && hasPos)
}

func segToTri2DDistSq(p0, p1, a, b, c [2]float64) float64 {
	if pointInTri2D(p0, a, b, c) || pointInTri2D(p1, a, b, c) {
		return 0
	}
	best := segToSeg2DDistSq(p0, p1, a, b)
	if v := segToSeg2DDistSq(p0, p1, b, c); v < best {
		best = v
	}
	if v := segToSeg2DDistSq(p0, p1, c, a); v < best {
		best = v
	}
	return best
}
