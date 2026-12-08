package workspace

import (
	"cncdeck/gcode"
	"math"
	"testing"
)

func makeBoxMesh(name string, min, max Vec3) Mesh {
	x0, y0, z0 := min[0], min[1], min[2]
	x1, y1, z1 := max[0], max[1], max[2]
	positions := []float64{
		x0, y0, z0, // 0
		x1, y0, z0, // 1
		x1, y1, z0, // 2
		x0, y1, z0, // 3
		x0, y0, z1, // 4
		x1, y0, z1, // 5
		x1, y1, z1, // 6
		x0, y1, z1, // 7
	}
	indices := []uint32{
		// bottom (-Z)
		0, 2, 1, 0, 3, 2,
		// top (+Z)
		4, 5, 6, 4, 6, 7,
		// front (-Y)
		0, 1, 5, 0, 5, 4,
		// back (+Y)
		3, 7, 6, 3, 6, 2,
		// left (-X)
		0, 4, 7, 0, 7, 3,
		// right (+X)
		1, 2, 6, 1, 6, 5,
	}
	return Mesh{Name: name, Positions: positions, Indices: indices}
}

func makeLShapedClampMesh() Mesh {
	// L-shaped stepped block in local coordinates:
	// - Tall back tower: X in [0, 40], Y in [0, 10], Z in [0, 30]
	// - Low front step:  X in [0, 40], Y in [10, 30], Z in [0, 10]
	// Overall AABB is [0, 40] x [0, 30] x [0, 30], leaving a concave open notch
	// at X in [0, 40], Y in [10, 30], Z in (10, 30].
	tall := makeBoxMesh("tall", Vec3{0, 0, 0}, Vec3{40, 10, 30})
	low := makeBoxMesh("low", Vec3{0, 10, 0}, Vec3{40, 30, 10})
	vertOffset := uint32(len(tall.Positions) / 3)
	positions := append(append([]float64{}, tall.Positions...), low.Positions...)
	indices := append([]uint32{}, tall.Indices...)
	for _, idx := range low.Indices {
		indices = append(indices, idx+vertOffset)
	}
	return Mesh{Name: "stepped_clamp", Positions: positions, Indices: indices}
}

func TestBVHEmptyMesh(t *testing.T) {
	bvh := BuildBVH(Mesh{Name: "empty"}, Pose{})
	if !bvh.Empty() || bvh.TriangleCount() != 0 {
		t.Fatalf("expected empty BVH, got %d tris", bvh.TriangleCount())
	}
	if _, hit := bvh.SegmentHits(Vec3{0, 0, 0}, Vec3{10, 10, 10}, 5); hit {
		t.Fatal("empty BVH reported segment hit")
	}
	if bvh.VerticalCylinderSweptHits(Vec3{0, 0, 0}, Vec3{10, 10, 10}, 5, 0, 20) {
		t.Fatal("empty BVH reported swept cylinder hit")
	}
	var nilBVH *BVH
	if _, hit := nilBVH.SegmentHits(Vec3{}, Vec3{1, 0, 0}, 1); hit {
		t.Fatal("nil BVH reported segment hit")
	}
}

func TestBVHSegmentHitsExactAndPosed(t *testing.T) {
	boxMesh := makeBoxMesh("block", Vec3{0, 0, 0}, Vec3{20, 10, 10})
	pose := Pose{Position: Vec3{100, 50, 17.8}, Yaw: 90}
	// After 90 deg CCW yaw around Z: local X [0,20] -> +Y [50,70], local Y [0,10] -> -X [90,100], Z [17.8,27.8].
	bvh := BuildBVH(boxMesh, pose)
	if bvh.TriangleCount() != 12 {
		t.Fatalf("got %d triangles, want 12", bvh.TriangleCount())
	}
	minB, maxB := bvh.Bounds()
	closeTo(t, minB[0], 90)
	closeTo(t, maxB[0], 100)
	closeTo(t, minB[1], 50)
	closeTo(t, maxB[1], 70)
	closeTo(t, minB[2], 17.8)
	closeTo(t, maxB[2], 27.8)

	// Piercing segment along +X through the block face at X=90.
	pt, hit := bvh.SegmentHits(Vec3{80, 60, 22}, Vec3{110, 60, 22}, 0)
	if !hit {
		t.Fatal("expected piercing hit")
	}
	closeTo(t, pt[0], 90)
	closeTo(t, pt[1], 60)
	closeTo(t, pt[2], 22)

	// Parallel segment 2.0 mm away from X=90 face: misses with radius 1.5, hits with radius 2.5.
	if _, hit := bvh.SegmentHits(Vec3{88, 50, 22}, Vec3{88, 70, 22}, 1.5); hit {
		t.Fatal("expected miss with radius 1.5 mm at 2.0 mm distance")
	}
	if _, hit := bvh.SegmentHits(Vec3{88, 50, 22}, Vec3{88, 70, 22}, 2.5); !hit {
		t.Fatal("expected hit with radius 2.5 mm at 2.0 mm distance")
	}
}

func TestBVHConcaveNotchClearsWhereBoundingBoxFails(t *testing.T) {
	mesh := makeLShapedClampMesh()
	pose := Pose{Position: Vec3{50, 40, 17.8}}
	bvh := BuildBVH(mesh, pose)

	// Overall AABB box of the L-shaped clamp: X [50,90], Y [40,70], Z [17.8,47.8].
	// Open notch is Y in [50,70], Z in (27.8, 47.8].
	aabbMin, aabbMax := bvh.Bounds()
	outerBox := Box{Name: "clamp AABB", Min: aabbMin, Max: aabbMax}

	// Move a 6 mm cutter (radius 3 mm, stickout 18 mm) across the open notch at Y=60, Z=32.
	// Distance to back tower (Y=50) is 10 mm (> 3 mm), distance above low step (Z=27.8) is 4.2 mm (> 0).
	segA := Vec3{45, 60, 32}
	segB := Vec3{95, 60, 32}

	if !sweptHits(segA, segB, outerBox, 3.0, 0, 18) {
		t.Fatal("test setup invalid: bounding box check should report a false-positive hit inside the concave notch")
	}
	if bvh.VerticalCylinderSweptHits(segA, segB, 3.0, 0, 18) {
		t.Fatal("BVH reported false-positive hit inside the open concave notch")
	}

	// Now lower Z to 26.0 mm: cutter tip dips into the low front step (top at 27.8 mm) -> must hit!
	if !bvh.VerticalCylinderSweptHits(Vec3{45, 60, 26}, Vec3{95, 60, 26}, 3.0, 0, 18) {
		t.Fatal("BVH missed cutter hitting the low step of the clamp")
	}

	// Move at Z=32 but shift Y to 52.5 mm (2.5 mm from back tower at Y=50) with radius 3 mm -> must hit!
	if !bvh.VerticalCylinderSweptHits(Vec3{45, 52.5, 32}, Vec3{95, 52.5, 32}, 3.0, 0, 18) {
		t.Fatal("BVH missed cutter hitting the tall back tower")
	}

	// Holder clearance test: cutter (r=3, z=[0,12]) clears at Y=60, Z=32,
	// while a wide holder (r=12, z=[12,30]) at Y=60 reaches Y=48 and clips the tall tower (Y<=50, Z<=47.8)!
	if bvh.VerticalCylinderSweptHits(segA, segB, 3.0, 0, 12) {
		t.Fatal("cutter unexpectedly hit inside concave notch")
	}
	if !bvh.VerticalCylinderSweptHits(segA, segB, 12.0, 12, 30) {
		t.Fatal("wide tool holder should hit the tall back tower at Z=44..47.8")
	}
}

func TestBVHSlopedRampHitsInteriorZSlice(t *testing.T) {
	// Single sloped ramp triangle in XZ plane: Z rises from 0 at X=0 to 20 at X=20, Y in [0, 10].
	ramp := Mesh{
		Name: "ramp",
		Positions: []float64{
			0, 0, 0,
			20, 0, 20,
			20, 10, 20,
			0, 10, 0,
		},
		Indices: []uint32{0, 1, 2, 0, 2, 3},
	}
	bvh := BuildBVH(ramp, Pose{})

	// Diagonal move whose start (0, 5, 18) and end (20, 5, 2) are both far from the ramp at their endpoints
	// if checked only at Z=0 or Z=20, but crosses right through the ramp around X=10, Z=10!
	if !bvh.VerticalCylinderSweptHits(Vec3{0, 5, 18}, Vec3{20, 5, 2}, 1.0, 0, 2) {
		t.Fatal("BVH missed diagonal move piercing sloped ramp at midpoint")
	}

	// Parallel diagonal move staying strictly 5 mm above the ramp surface everywhere:
	// ramp Z = X, move Z = X + 5 -> vertical clearance 5 mm, tool extends [0, 20] upward (never below tip).
	if bvh.VerticalCylinderSweptHits(Vec3{0, 5, 5}, Vec3{20, 5, 25}, 1.0, 0, 20) {
		t.Fatal("BVH reported false hit for move staying above sloped ramp")
	}
}

func TestBVHDeepTreeMultiPart(t *testing.T) {
	// Create 25 small cube parts (300 triangles total) to exercise multi-level BVH splitting (leaf threshold 8).
	parts := make([]MeshPart, 0, 25)
	for ix := 0; ix < 5; ix++ {
		for iy := 0; iy < 5; iy++ {
			box := makeBoxMesh("pin", Vec3{-2, -2, 0}, Vec3{2, 2, 15})
			parts = append(parts, MeshPart{
				Name: "pin",
				Mesh: box,
				Pose: Pose{Position: Vec3{float64(ix) * 20, float64(iy) * 20, 0}},
			})
		}
	}
	bvh := BuildBVHFromParts(parts)
	if bvh.TriangleCount() != 300 {
		t.Fatalf("got %d triangles, want 300", bvh.TriangleCount())
	}

	// Pass cleanly down the aisle at X=10 (8 mm away from pin walls at X=2 and X=18) with radius 3 mm.
	if bvh.VerticalCylinderSweptHits(Vec3{10, -10, 5}, Vec3{10, 90, 5}, 3.0, 0, 20) {
		t.Fatal("aisle move should clear all 25 pins")
	}

	// Pass right through pin at (40, 60) -> must hit!
	if !bvh.VerticalCylinderSweptHits(Vec3{-10, 60, 5}, Vec3{90, 60, 5}, 1.0, 0, 20) {
		t.Fatal("expected hit on pin row Y=60")
	}
}

func TestCheckMeshClearanceWithGCodeMovesAndArcs(t *testing.T) {
	// L-shaped clamp placed at plate (50, 40, 17.8).
	// Work origin is at plate (50, 40, 17.8), so work coordinates match clamp local coordinates.
	workOrigin := Pose{Position: Vec3{50, 40, 17.8}}
	clamp := MeshObstacle{
		ID:   "clamp-1",
		Name: "Contoured Soft Jaw",
		Pose: workOrigin,
		Mesh: makeLShapedClampMesh(),
	}

	tool := &ToolEnvelope{
		Diameter:       6,
		Stickout:       12,
		HolderDiameter: 24,
		HolderLength:   20,
	}

	// Program 1: moves strictly inside the open concave notch (Y=22, Z=15) -> clears clamp!
	// Note: distance to tall wall (Y=10) is 12 mm; holder radius is 12 mm so put Y=24 (14 mm away).
	progClear := "G21 G90 G17 G54\nG0 X0 Y24 Z15\nG1 X40 Y24 Z15 F600\nG3 X40 Y28 I0 J2 F400\nM30\n"
	repClear, err := gcode.Inspect([]byte(progClear), gcode.Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{0, 24, 30},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		G92:              []float64{0, 0, 0},
		TLO:              floatPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	resClear := CheckMeshClearance(repClear.Moves, workOrigin, []MeshObstacle{clamp}, tool)
	if !resClear.Clear || len(resClear.Hits) != 0 {
		t.Fatalf("expected clear mesh report inside concave notch, got hits: %+v", resClear.Hits)
	}
	if resClear.CheckedMoves != 3 || resClear.TriangleCount != 24 {
		t.Fatalf("unexpected counts: checked=%d tris=%d", resClear.CheckedMoves, resClear.TriangleCount)
	}

	// Program 2: holder clips tall wall at Y=20, Z=15 (holder radius 12 reaches Y=8 <= 10 at Z=27..30),
	// and second move dips exposed tool into the low step at Z=8.
	progHit := "G21 G90 G17 G54\nG0 X0 Y20 Z15\nG1 X40 Y20 Z15 F600\nG1 Z8 F200\nM30\n"
	repHit, err := gcode.Inspect([]byte(progHit), gcode.Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{0, 20, 30},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		G92:              []float64{0, 0, 0},
		TLO:              floatPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	resHit := CheckMeshClearance(repHit.Moves, workOrigin, []MeshObstacle{clamp}, tool)
	if resHit.Clear || len(resHit.Hits) == 0 {
		t.Fatal("expected mesh clearance hits")
	}
	var sawHolder, sawTool bool
	for _, h := range resHit.Hits {
		if h.Part == "holder" {
			sawHolder = true
		}
		if h.Part == "exposed_tool" {
			sawTool = true
		}
	}
	if !sawHolder || !sawTool {
		t.Fatalf("expected both holder and exposed_tool hits, got %+v", resHit.Hits)
	}

	// Program 3: centerline check (tool == nil) reports hit point and warning.
	resTip := CheckMeshClearance(repHit.Moves, workOrigin, []MeshObstacle{clamp}, nil)
	if resTip.Clear || len(resTip.Hits) == 0 {
		t.Fatal("expected centerline hit on Z=8 dip into low step")
	}
	if resTip.Hits[0].Part != "tool_tip" || resTip.Hits[0].HitPlate == nil {
		t.Fatalf("expected tool_tip hit with HitPlate, got %+v", resTip.Hits[0])
	}
	if math.Abs(resTip.Hits[0].HitPlate[2]-(17.8+10.0)) > 1e-6 {
		t.Fatalf("expected hit at low-step top Z=27.8, got %.4f", resTip.Hits[0].HitPlate[2])
	}
}

func floatPtr(v float64) *float64 { return &v }
