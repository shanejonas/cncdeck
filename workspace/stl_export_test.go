package workspace

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

type parsedSTLTri struct {
	normal Vec3
	v      [3]Vec3
	attr   uint16
}

func parseBinarySTL(t *testing.T, data []byte) (string, []parsedSTLTri) {
	t.Helper()
	if len(data) < 84 {
		t.Fatalf("binary STL too short: %d bytes", len(data))
	}
	header := strings.TrimRight(string(data[:80]), "\x00 ")
	count := binary.LittleEndian.Uint32(data[80:84])
	wantBytes := 84 + 50*int(count)
	if len(data) != wantBytes {
		t.Fatalf("binary STL byte length = %d, want 84 + 50*%d = %d", len(data), count, wantBytes)
	}
	tris := make([]parsedSTLTri, count)
	off := 84
	readVec := func() Vec3 {
		x := math.Float32frombits(binary.LittleEndian.Uint32(data[off : off+4]))
		y := math.Float32frombits(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		z := math.Float32frombits(binary.LittleEndian.Uint32(data[off+8 : off+12]))
		off += 12
		return Vec3{float64(x), float64(y), float64(z)}
	}
	for i := uint32(0); i < count; i++ {
		n := readVec()
		v0 := readVec()
		v1 := readVec()
		v2 := readVec()
		attr := binary.LittleEndian.Uint16(data[off : off+2])
		off += 2
		tris[i] = parsedSTLTri{normal: n, v: [3]Vec3{v0, v1, v2}, attr: attr}
	}
	return header, tris
}

// signedVolumeAndWatertight verifies that every non-degenerate directed edge
// has a matching opposite twin edge (watertight manifold) and returns the
// total signed volume computed via the divergence theorem.
func signedVolumeAndWatertight(t *testing.T, tris []parsedSTLTri) float64 {
	t.Helper()
	type qPt [3]int64
	quant := func(v Vec3) qPt {
		return qPt{
			int64(math.Round(v[0] * 1000)),
			int64(math.Round(v[1] * 1000)),
			int64(math.Round(v[2] * 1000)),
		}
	}
	type edge struct{ a, b qPt }
	edgeCount := make(map[edge]int, len(tris)*3)

	var vol6 float64
	for idx, tri := range tris {
		if tri.attr != 0 {
			t.Fatalf("triangle %d has non-zero attribute %d", idx, tri.attr)
		}
		v0, v1, v2 := tri.v[0], tri.v[1], tri.v[2]
		vol6 += dot(v0, cross(v1, v2))

		// Verify normal aligns with right-hand rule for non-degenerate triangles.
		c := cross(sub(v1, v0), sub(v2, v0))
		area2 := norm(c)
		if area2 > 1e-6 {
			nLen := norm(tri.normal)
			if math.Abs(nLen-1.0) > 1e-3 {
				t.Fatalf("triangle %d normal not unit length: %.6f", idx, nLen)
			}
			dir := dot(tri.normal, mul(c, 1.0/area2))
			if dir < 0.999 {
				t.Fatalf("triangle %d normal misaligned with winding: dot=%.6f", idx, dir)
			}
		}

		q := [3]qPt{quant(v0), quant(v1), quant(v2)}
		if q[0] == q[1] || q[1] == q[2] || q[2] == q[0] {
			continue
		}
		edgeCount[edge{q[0], q[1]}]++
		edgeCount[edge{q[1], q[2]}]++
		edgeCount[edge{q[2], q[0]}]++
	}

	for e, cnt := range edgeCount {
		rev := edge{e.b, e.a}
		if edgeCount[rev] != cnt {
			t.Fatalf("non-watertight mesh: edge %v->%v count=%d, reverse count=%d", e.a, e.b, cnt, edgeCount[rev])
		}
	}
	return vol6 / 6.0
}

func TestSTLObstaclesG54AndFixtures(t *testing.T) {
	setup := Default()
	clamp, err := NewFixtureFromPreset("smw_toe_clamp", "clamp-1", Pose{Position: Vec3{50, 50, 17.8}, Yaw: 30}, "")
	if err != nil {
		t.Fatalf("NewFixtureFromPreset failed: %v", err)
	}
	pin, err := NewFixtureFromPreset("locating_pin", "pin-1", Pose{Position: Vec3{240, 160, 17.8}}, "")
	if err != nil {
		t.Fatalf("NewFixtureFromPreset failed: %v", err)
	}
	setup.Fixtures = append(setup.Fixtures, clamp, pin)

	data, summary, err := ExportObstaclesSTL(setup, nil)
	if err != nil {
		t.Fatalf("ExportObstaclesSTL failed: %v", err)
	}

	wantObstacles := len(Obstacles(setup))
	if summary.ObstacleCount != wantObstacles {
		t.Fatalf("ObstacleCount = %d, want %d", summary.ObstacleCount, wantObstacles)
	}
	if summary.TriangleCount != uint32(wantObstacles*12) {
		t.Fatalf("TriangleCount = %d, want %d", summary.TriangleCount, wantObstacles*12)
	}
	if summary.Bytes != 84+50*int(summary.TriangleCount) || len(data) != summary.Bytes {
		t.Fatalf("Bytes = %d (len=%d), want %d", summary.Bytes, len(data), 84+50*int(summary.TriangleCount))
	}
	if summary.Frame != "G54" {
		t.Fatalf("Frame = %q, want G54", summary.Frame)
	}
	if !bytes.HasPrefix(data, []byte("CNCdeck G54 Fixtures")) {
		t.Fatalf("unexpected STL header: %q", string(data[:32]))
	}

	header, tris := parseBinarySTL(t, data)
	if header != "CNCdeck G54 Fixtures" {
		t.Fatalf("header = %q, want %q", header, "CNCdeck G54 Fixtures")
	}

	// Verify clamp and pin names are present in ObstacleNames.
	joined := strings.Join(summary.ObstacleNames, "|")
	if !strings.Contains(joined, clamp.Name) || !strings.Contains(joined, pin.Name) || !strings.Contains(joined, "fixture plate") {
		t.Fatalf("missing expected obstacles in %v", summary.ObstacleNames)
	}

	// Verify watertightness and exact total obstacle volume.
	gotVol := signedVolumeAndWatertight(t, tris)
	var wantVol float64
	for _, b := range Obstacles(setup) {
		wantVol += (b.Max[0] - b.Min[0]) * (b.Max[1] - b.Min[1]) * (b.Max[2] - b.Min[2])
	}
	if math.Abs(gotVol-wantVol)/wantVol > 1e-4 {
		t.Fatalf("signed volume = %.2f mm^3, want %.2f mm^3", gotVol, wantVol)
	}

	// Verify default WorkOrigin fallback when setup.WorkOrigin is zero.
	zeroOriginSetup := setup
	zeroOriginSetup.WorkOrigin = Pose{}
	dataFallback, sumFallback, err := ExportObstaclesSTL(zeroOriginSetup, nil)
	if err != nil {
		t.Fatalf("ExportObstaclesSTL with zero WorkOrigin failed: %v", err)
	}
	if sumFallback.Frame != "G54" {
		t.Fatalf("fallback Frame = %q, want G54", sumFallback.Frame)
	}
	// Default() has WorkOrigin equal to stock front-left-top corner, so outputs must match.
	if !bytes.Equal(data, dataFallback) {
		t.Fatal("expected zero WorkOrigin fallback to match stock front-left-top corner")
	}

	// Verify plate-frame export when passing pointer to zero Pose.
	plateOrigin := Pose{}
	plateData, plateSummary, err := ExportObstaclesSTL(setup, &plateOrigin)
	if err != nil {
		t.Fatalf("ExportObstaclesSTL plate frame failed: %v", err)
	}
	if plateSummary.Frame != "plate" {
		t.Fatalf("plateSummary.Frame = %q, want plate", plateSummary.Frame)
	}
	if math.Abs(plateSummary.BoundsMin[0]) > 1e-3 || math.Abs(plateSummary.BoundsMin[1]) > 1e-3 || math.Abs(plateSummary.BoundsMin[2]) > 1e-3 {
		t.Fatalf("plate frame BoundsMin = %v, want near (0,0,0)", plateSummary.BoundsMin)
	}
	_, plateTris := parseBinarySTL(t, plateData)
	plateVol := signedVolumeAndWatertight(t, plateTris)
	if math.Abs(plateVol-wantVol)/wantVol > 1e-4 {
		t.Fatalf("plate frame volume = %.2f, want %.2f", plateVol, wantVol)
	}
}

func TestSTLDexelWatertightAndVolume(t *testing.T) {
	// 1. Uncut flat block: exact volume and bounds.
	setup := testSimSetup(60, 40, 15)
	flatGrid, _, err := buildDexelGrid(setup.Stock, 2.0)
	if err != nil {
		t.Fatal(err)
	}
	flatBytes, flatSum, err := ExportDexelSTL(flatGrid)
	if err != nil {
		t.Fatalf("ExportDexelSTL(flat) failed: %v", err)
	}
	wantTris := uint32(2*flatGrid.NX*flatGrid.NY + 6*(flatGrid.NX+flatGrid.NY))
	if flatSum.TriangleCount != wantTris {
		t.Fatalf("flat TriangleCount = %d, want %d", flatSum.TriangleCount, wantTris)
	}
	if flatSum.Bytes != 84+50*int(wantTris) || len(flatBytes) != flatSum.Bytes {
		t.Fatalf("flat Bytes = %d (len=%d), want %d", flatSum.Bytes, len(flatBytes), 84+50*int(wantTris))
	}
	if math.Abs(flatSum.BoundsMin[0]+30) > 1e-6 || math.Abs(flatSum.BoundsMax[0]-30) > 1e-6 ||
		math.Abs(flatSum.BoundsMin[1]+20) > 1e-6 || math.Abs(flatSum.BoundsMax[1]-20) > 1e-6 ||
		math.Abs(flatSum.BoundsMin[2]) > 1e-6 || math.Abs(flatSum.BoundsMax[2]-15) > 1e-6 {
		t.Fatalf("unexpected flat bounds: min=%v max=%v", flatSum.BoundsMin, flatSum.BoundsMax)
	}
	_, flatTris := parseBinarySTL(t, flatBytes)
	flatVol := signedVolumeAndWatertight(t, flatTris)
	wantFlatVol := 60.0 * 40.0 * 15.0
	if math.Abs(flatVol-wantFlatVol) > 1e-1 {
		t.Fatalf("flat signed volume = %.3f, want %.3f", flatVol, wantFlatVol)
	}

	// 2. Machined pocket grid: watertight and matches remaining volume.
	prog := makeRectPocketGCode(-10, 10, -8, 8, 5.0, 1.5, 400, 12000)
	simRes, err := SimulateCut(setup, prog, CutSimOptions{
		ResolutionMM: 1.0,
		Material:     "delrin",
		DefaultTool: CutTool{
			Number:        1,
			Kind:          "endmill",
			DiameterMM:    4.0,
			FluteLengthMM: 12,
			Flutes:        2,
		},
	})
	if err != nil {
		t.Fatalf("SimulateCut failed: %v", err)
	}

	cutBytes, cutSum, err := ExportDexelSTL(simRes.Grid)
	if err != nil {
		t.Fatalf("ExportDexelSTL(machined) failed: %v", err)
	}
	if cutSum.Bytes != 84+50*int(cutSum.TriangleCount) {
		t.Fatalf("machined STL byte size mismatch: %d != 84 + 50*%d", cutSum.Bytes, cutSum.TriangleCount)
	}
	_, cutTris := parseBinarySTL(t, cutBytes)
	cutVol := signedVolumeAndWatertight(t, cutTris)
	wantCutVol := simRes.InitialVolumeMM3 - simRes.RemovedVolumeMM3
	if math.Abs(cutVol-wantCutVol)/wantCutVol > 0.01 {
		t.Fatalf("machined STL signed volume = %.2f, want ~%.2f", cutVol, wantCutVol)
	}

	// 3. Invalid grid returns error.
	if _, _, err := ExportDexelSTL(DexelGrid{NX: 2, NY: 2, Heights: []float32{1}}); err == nil {
		t.Fatal("expected error for mismatched dexel grid length")
	}
}

func TestDefaultWorkOriginInPlateUnifiedWithPlaceStockAt270Deg(t *testing.T) {
	s := Default()
	yaw := 270.0
	p, err := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181", Rotation: &yaw})
	if err != nil {
		t.Fatal(err)
	}
	p.Setup.Stock.Size = Vec3{64.0, 76.5, 28.15}
	p, err = PreviewJaws(JawRequest{Setup: p.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	placed := p.Setup
	if placed.Stock.Pose.Yaw != 0 {
		t.Fatalf("PlaceStock set Stock.Pose.Yaw = %.3f, want 0", placed.Stock.Pose.Yaw)
	}

	// Zero out WorkOrigin and verify DefaultWorkOriginInPlate returns identical front-left-top with Yaw=0.
	cleared := copySetup(placed)
	cleared.WorkOrigin = Pose{}
	got, err := DefaultWorkOriginInPlate(cleared)
	if err != nil {
		t.Fatalf("DefaultWorkOriginInPlate failed: %v", err)
	}
	if got.Yaw != 0 {
		t.Fatalf("DefaultWorkOriginInPlate Yaw = %.3f, want 0", got.Yaw)
	}
	for i := 0; i < 3; i++ {
		if math.Abs(got.Position[i]-placed.WorkOrigin.Position[i]) > 1e-6 {
			t.Fatalf("DefaultWorkOriginInPlate Position[%d] = %.4f, want %.4f", i, got.Position[i], placed.WorkOrigin.Position[i])
		}
	}

	// Even with a legacy un-normalized 270° stock pose, DefaultWorkOriginInPlate must return front-left-top with Yaw=0.
	legacy := copySetup(cleared)
	legacy.Stock.Size = Vec3{76.5, 64.0, 28.15}
	legacy.Stock.Pose.Yaw = 270.0
	gotLegacy, err := DefaultWorkOriginInPlate(legacy)
	if err != nil {
		t.Fatalf("DefaultWorkOriginInPlate(legacy) failed: %v", err)
	}
	if gotLegacy.Yaw != 0 {
		t.Fatalf("DefaultWorkOriginInPlate(legacy) Yaw = %.3f, want 0", gotLegacy.Yaw)
	}
	for i := 0; i < 3; i++ {
		if math.Abs(gotLegacy.Position[i]-placed.WorkOrigin.Position[i]) > 1e-6 {
			t.Fatalf("DefaultWorkOriginInPlate(legacy) Position[%d] = %.4f, want %.4f", i, gotLegacy.Position[i], placed.WorkOrigin.Position[i])
		}
	}
}
