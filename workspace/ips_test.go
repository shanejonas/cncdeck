package workspace

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestTwoSidedFromDexelAndFlipTransform(t *testing.T) {
	// 4x3 grid on a 20x15x10 mm stock.
	grid := DexelGrid{
		NX:        4,
		NY:        3,
		DX:        5.0,
		DY:        5.0,
		StockSize: Vec3{20, 15, 10},
		StockPose: Pose{Position: Vec3{153, 111, 43.2}},
		Heights: []float32{
			10, 10, 10, 10,
			10, 4, 10, 10,
			10, 10, 7, 10,
		},
	}

	ips := NewTwoSidedFromDexel(grid)
	if ips.OpIndex != 1 || ips.FlippedAxis != "" {
		t.Fatalf("unexpected Op 1 metadata: op=%d axis=%q", ips.OpIndex, ips.FlippedAxis)
	}
	if len(ips.TopZ) != 12 || len(ips.BottomZ) != 12 {
		t.Fatalf("unexpected slice lengths: top=%d bottom=%d", len(ips.TopZ), len(ips.BottomZ))
	}
	// Mutating original grid must not mutate ips.TopZ.
	grid.Heights[5] = 99
	if ips.TopZ[5] != 4 {
		t.Fatalf("NewTwoSidedFromDexel aliased grid.Heights: got %v, want 4", ips.TopZ[5])
	}
	for i, b := range ips.BottomZ {
		if b != 0 {
			t.Fatalf("BottomZ[%d] = %v, want 0", i, b)
		}
	}

	// Flip 180 deg around X: reverses Y index (j -> NY-1-j).
	// Cell (ix=1, iy=1) stays at (1, 1); cell (ix=2, iy=2) moves to (2, 0).
	flippedX, err := FlipTwoSidedStock(ips, "x")
	if err != nil {
		t.Fatalf("FlipTwoSidedStock(X) failed: %v", err)
	}
	if flippedX.OpIndex != 2 || flippedX.FlippedAxis != "X" {
		t.Fatalf("unexpected flippedX metadata: op=%d axis=%q", flippedX.OpIndex, flippedX.FlippedAxis)
	}
	// Original (ix=2, iy=2) had TopZ=7, BottomZ=0 -> at (ix=2, iy=0): TopZ=10-0=10, BottomZ=10-7=3.
	idxX := 0*4 + 2
	if flippedX.TopZ[idxX] != 10 || flippedX.BottomZ[idxX] != 3 {
		t.Fatalf("flippedX at (2,0): top=%v bottom=%v, want top=10 bottom=3", flippedX.TopZ[idxX], flippedX.BottomZ[idxX])
	}
	// Original (ix=1, iy=1) had TopZ=4, BottomZ=0 -> at (ix=1, iy=1): TopZ=10, BottomZ=6.
	idxMid := 1*4 + 1
	if flippedX.TopZ[idxMid] != 10 || flippedX.BottomZ[idxMid] != 6 {
		t.Fatalf("flippedX at (1,1): top=%v bottom=%v, want top=10 bottom=6", flippedX.TopZ[idxMid], flippedX.BottomZ[idxMid])
	}

	// Double flip around X recovers exact TopZ and BottomZ.
	backX, err := FlipTwoSidedStock(flippedX, "X")
	if err != nil {
		t.Fatalf("second FlipTwoSidedStock(X) failed: %v", err)
	}
	if backX.OpIndex != 3 {
		t.Fatalf("backX.OpIndex = %d, want 3", backX.OpIndex)
	}
	for i := range ips.TopZ {
		if backX.TopZ[i] != ips.TopZ[i] || backX.BottomZ[i] != ips.BottomZ[i] {
			t.Fatalf("round-trip X mismatch at %d: got (%v,%v) want (%v,%v)", i, backX.TopZ[i], backX.BottomZ[i], ips.TopZ[i], ips.BottomZ[i])
		}
	}

	// Flip 180 deg around Y: reverses X index (i -> NX-1-i).
	// Original (ix=2, iy=2) with TopZ=7 moves to (ix=1, iy=2): TopZ=10, BottomZ=3.
	flippedY, err := FlipTwoSidedStock(ips, "Y")
	if err != nil {
		t.Fatalf("FlipTwoSidedStock(Y) failed: %v", err)
	}
	if flippedY.OpIndex != 2 || flippedY.FlippedAxis != "Y" {
		t.Fatalf("unexpected flippedY metadata: op=%d axis=%q", flippedY.OpIndex, flippedY.FlippedAxis)
	}
	idxY := 2*4 + 1
	if flippedY.TopZ[idxY] != 10 || flippedY.BottomZ[idxY] != 3 {
		t.Fatalf("flippedY at (1,2): top=%v bottom=%v, want top=10 bottom=3", flippedY.TopZ[idxY], flippedY.BottomZ[idxY])
	}

	// Double flip around Y recovers exact TopZ and BottomZ.
	backY, err := FlipTwoSidedStock(flippedY, "Y")
	if err != nil {
		t.Fatalf("second FlipTwoSidedStock(Y) failed: %v", err)
	}
	for i := range ips.TopZ {
		if backY.TopZ[i] != ips.TopZ[i] || backY.BottomZ[i] != ips.BottomZ[i] {
			t.Fatalf("round-trip Y mismatch at %d: got (%v,%v) want (%v,%v)", i, backY.TopZ[i], backY.BottomZ[i], ips.TopZ[i], ips.BottomZ[i])
		}
	}

	// Invalid axis returns error.
	if _, err := FlipTwoSidedStock(ips, "Z"); err == nil {
		t.Fatal("expected error for flip axis Z")
	}
}

func makePerimeterClearGCode(stockHalfX, stockHalfY, bossHalfX, bossHalfY, depth, toolR, stepover, feed, rpm float64) []byte {
	var b strings.Builder
	b.WriteString("G21 G90 G17 G54\n")
	b.WriteString(fmt.Sprintf("T1 M6\nS%.0f M3\n", rpm))

	// Clear 4 strips around the central boss without touching [-bossHalfX, +bossHalfX] x [-bossHalfY, +bossHalfY].
	type rect struct{ x0, x1, y0, y1 float64 }
	strips := []rect{
		// Bottom strip (y < -bossHalfY)
		{-stockHalfX - toolR, stockHalfX + toolR, -stockHalfY - toolR, -bossHalfY - toolR},
		// Top strip (y > +bossHalfY)
		{-stockHalfX - toolR, stockHalfX + toolR, bossHalfY + toolR, stockHalfY + toolR},
		// Left strip (x < -bossHalfX)
		{-stockHalfX - toolR, -bossHalfX - toolR, -bossHalfY - toolR, bossHalfY + toolR},
		// Right strip (x > +bossHalfX)
		{bossHalfX + toolR, stockHalfX + toolR, -bossHalfY - toolR, bossHalfY + toolR},
	}

	for _, r := range strips {
		b.WriteString(fmt.Sprintf("G0 X%.3f Y%.3f Z5.000\n", r.x0, r.y0))
		b.WriteString(fmt.Sprintf("G1 Z%.3f F%.1f\n", -depth, math.Min(feed, 100)))
		y := r.y0
		dir := 1
		for {
			if dir > 0 {
				b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", r.x1, y, feed))
			} else {
				b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", r.x0, y, feed))
			}
			if y >= r.y1-1e-9 {
				break
			}
			y += stepover
			if y > r.y1 {
				y = r.y1
			}
			if dir > 0 {
				b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", r.x1, y, feed))
			} else {
				b.WriteString(fmt.Sprintf("G1 X%.3f Y%.3f F%.1f\n", r.x0, y, feed))
			}
			dir = -dir
		}
		b.WriteString("G0 Z5.000\n")
	}

	b.WriteString("M5\nM30\n")
	return []byte(b.String())
}

func TestTwoSidedOp1FlipOp2BreakthroughRevealsPart(t *testing.T) {
	// Stock: 40 x 40 x 12 mm.
	// Op 1: machine a 20 x 20 mm central boss by clearing the perimeter 9 mm deep,
	// leaving a 3 mm carrier hat under the perimeter.
	// Flip 180 deg around X: the 3 mm carrier hat sits on top (Z = 9..12 in perimeter).
	// Op 2: face off the entire top 4 mm (Z = 12 down to Z = 8), breaking through the
	// 3 mm carrier hat and revealing the finished 20 x 20 x 8 mm boss.
	setup := testSimSetup(40, 40, 12)
	toolDia := 4.0
	toolR := toolDia / 2.0
	tool := CutTool{
		Number:        1,
		Kind:          "endmill",
		DiameterMM:    toolDia,
		FluteLengthMM: 16,
		Flutes:        2,
	}

	op1Prog := makePerimeterClearGCode(20, 20, 10, 10, 9.0, toolR, 1.5, 400, 12000)
	op1Res, err := SimulateCut(setup, op1Prog, CutSimOptions{
		ResolutionMM: 0.5,
		Material:     "delrin",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("Op 1 SimulateCut failed: %v", err)
	}

	ipsOp1 := NewTwoSidedFromDexel(op1Res.Grid)
	flipped, err := FlipTwoSidedStock(ipsOp1, "X")
	if err != nil {
		t.Fatalf("FlipTwoSidedStock failed: %v", err)
	}

	// Calculate pre-Op2 remaining volume directly from flipped stock.
	cellArea := flipped.DX * flipped.DY
	var preOp2Vol float64
	for i := range flipped.TopZ {
		thick := float64(flipped.TopZ[i]) - float64(flipped.BottomZ[i])
		if thick > 0 {
			preOp2Vol += thick * cellArea
		}
	}

	// Op 2 faces the entire 40 x 40 mm top down 4 mm (leaving Z = 8 mm from Op 2 floor).
	op2Prog := makeRectPocketGCode(-22, 22, -22, 22, 4.0, 1.5, 400, 12000)
	// Intentionally omit ResolutionMM to verify automatic grid-dimension matching.
	op2Res, err := SimulateOp2Cut(setup, flipped, op2Prog, CutSimOptions{
		Material:    "delrin",
		DefaultTool: tool,
	})
	if err != nil {
		t.Fatalf("SimulateOp2Cut failed: %v", err)
	}

	if op2Res.FinalStock.NX != flipped.NX || op2Res.FinalStock.NY != flipped.NY {
		t.Fatalf("FinalStock grid = %dx%d, want %dx%d", op2Res.FinalStock.NX, op2Res.FinalStock.NY, flipped.NX, flipped.NY)
	}
	if op2Res.ThroughCutCells == 0 {
		t.Fatal("expected perimeter breakthrough cells (ThroughCutCells > 0)")
	}
	if op2Res.RemainingPartCells == 0 {
		t.Fatal("expected remaining boss cells (RemainingPartCells > 0)")
	}
	if op2Res.ThroughCutCells+op2Res.RemainingPartCells != flipped.NX*flipped.NY {
		t.Fatalf("cell counts do not sum to grid size: %d + %d != %d", op2Res.ThroughCutCells, op2Res.RemainingPartCells, flipped.NX*flipped.NY)
	}

	// Check center cell of boss: TopZ = 8, BottomZ = 0 -> thickness 8 mm.
	cx := op2Res.FinalStock.NX / 2
	cy := op2Res.FinalStock.NY / 2
	centerIdx := cy*op2Res.FinalStock.NX + cx
	if math.Abs(float64(op2Res.FinalStock.TopZ[centerIdx])-8.0) > 1e-3 || math.Abs(float64(op2Res.FinalStock.BottomZ[centerIdx])-0.0) > 1e-3 {
		t.Fatalf("center boss cell: top=%v bottom=%v, want top=8 bottom=0", op2Res.FinalStock.TopZ[centerIdx], op2Res.FinalStock.BottomZ[centerIdx])
	}

	// Check corner perimeter cell: broken through (TopZ=8 <= BottomZ=9).
	if op2Res.FinalStock.TopZ[0] > op2Res.FinalStock.BottomZ[0] {
		t.Fatalf("expected corner breakthrough: top=%v bottom=%v", op2Res.FinalStock.TopZ[0], op2Res.FinalStock.BottomZ[0])
	}

	// Finished boss volume: 20 x 20 x 8 = 3200 mm^3 (allow small discretization tolerance).
	wantBossVol := 20.0 * 20.0 * 8.0
	relErr := math.Abs(op2Res.RemainingPartVolumeMM3-wantBossVol) / wantBossVol
	if relErr > 0.08 {
		t.Fatalf("RemainingPartVolumeMM3 = %.1f, want ~%.1f (relErr=%.3f)", op2Res.RemainingPartVolumeMM3, wantBossVol, relErr)
	}

	// Volume conservation: remaining + removed in Op 2 == pre-Op 2 volume.
	if math.Abs((op2Res.RemainingPartVolumeMM3+op2Res.RemovedOp2VolumeMM3)-preOp2Vol) > 1e-3 {
		t.Fatalf("volume not conserved: remaining=%.3f + removed=%.3f != preOp2=%.3f",
			op2Res.RemainingPartVolumeMM3, op2Res.RemovedOp2VolumeMM3, preOp2Vol)
	}

	// Remaining boss thickness should be 8 mm everywhere on the flat boss.
	if math.Abs(op2Res.MaxPartThicknessMM-8.0) > 1e-3 {
		t.Fatalf("MaxPartThicknessMM = %.3f, want 8.0", op2Res.MaxPartThicknessMM)
	}
	if op2Res.MinPartThicknessMM <= 0 || op2Res.MinPartThicknessMM > op2Res.MaxPartThicknessMM+1e-6 {
		t.Fatalf("unexpected thickness range: min=%.3f max=%.3f", op2Res.MinPartThicknessMM, op2Res.MaxPartThicknessMM)
	}

	// Verify clean JSON serialization.
	if _, err := json.Marshal(op2Res); err != nil {
		t.Fatalf("json.Marshal(Op2SimResult) failed: %v", err)
	}
}

func TestOp2ValidationErrors(t *testing.T) {
	setup := testSimSetup(40, 40, 12)
	grid, _, err := buildDexelGrid(setup.Stock, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	ips := NewTwoSidedFromDexel(grid)
	flipped, err := FlipTwoSidedStock(ips, "Y")
	if err != nil {
		t.Fatal(err)
	}

	// Mismatched stock size must fail.
	badSetup := testSimSetup(50, 40, 12)
	if _, err := SimulateOp2Cut(badSetup, flipped, []byte("G21 G90 G54\nG0 Z5\nM30\n"), CutSimOptions{}); err == nil {
		t.Fatal("expected error for mismatched stock size")
	}

	// Removed stock must fail.
	removedSetup := setup
	removedSetup.Stock.Removed = true
	if _, err := SimulateOp2Cut(removedSetup, flipped, []byte("G21 G90 G54\nG0 Z5\nM30\n"), CutSimOptions{}); err == nil {
		t.Fatal("expected error when stock is removed")
	}

	// Corrupted height array length must fail.
	corrupt := flipped
	corrupt.TopZ = corrupt.TopZ[:2]
	if _, err := SimulateOp2Cut(setup, corrupt, []byte("G21 G90 G54\nG0 Z5\nM30\n"), CutSimOptions{}); err == nil {
		t.Fatal("expected error for mismatched TopZ slice length")
	}
}

func TestFlipTwoSidedStock270ViseOp2AroundPlateX(t *testing.T) {
	// Set up a 270° vise with plate-aligned 64 x 76.5 x 12 mm stock.
	s := Default()
	yaw := 270.0
	p, err := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181", Rotation: &yaw})
	if err != nil {
		t.Fatal(err)
	}
	p.Setup.Stock.Size = Vec3{64.0, 76.5, 12.0}
	p, err = PreviewJaws(JawRequest{Setup: p.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	setup := p.Setup
	if setup.Stock.Pose.Yaw != 0 {
		t.Fatalf("expected Stock.Pose.Yaw == 0 on 270° vise, got %.3f", setup.Stock.Pose.Yaw)
	}
	// Use top-center WorkOrigin for clean symmetric pocket coordinates.
	setup.WorkOrigin = Pose{Position: Vec3{setup.Stock.Pose.Position[0], setup.Stock.Pose.Position[1], setup.Stock.Pose.Position[2] + setup.Stock.Size[2]}}

	tool := CutTool{Number: 1, Kind: "endmill", DiameterMM: 4.0, FluteLengthMM: 16, Flutes: 2}
	// Op 1 cuts a deep pocket strictly in the +X, +Y quadrant (X in [10, 22], Y in [15, 28]) to depth 8 mm.
	op1Prog := makeRectPocketGCode(10, 22, 15, 28, 8.0, 1.5, 400, 12000)
	op1Res, err := SimulateCut(setup, op1Prog, CutSimOptions{
		ResolutionMM: 1.0,
		Material:     "delrin",
		DefaultTool:  tool,
	})
	if err != nil {
		t.Fatalf("Op 1 SimulateCut failed: %v", err)
	}

	ips := NewTwoSidedFromDexel(op1Res.Grid)
	flipped, err := FlipTwoSidedStock(ips, "X")
	if err != nil {
		t.Fatalf("FlipTwoSidedStock(X) failed: %v", err)
	}
	if flipped.StockPose.Yaw != 0 {
		t.Fatalf("flipped StockPose.Yaw = %.3f, want 0", flipped.StockPose.Yaw)
	}

	// After flipping 180° around Plate X, the Op 1 pocket at (+X, +Y) must now be on the bottom at (+X, -Y)
	// (Plate X preserved, Plate Y reversed!).
	cellAt := func(st TwoSidedStock, localX, localY float64) (float32, float32) {
		ix := int(math.Floor((localX + st.StockSize[0]*0.5) / st.DX))
		iy := int(math.Floor((localY + st.StockSize[1]*0.5) / st.DY))
		idx := iy*st.NX + ix
		return st.TopZ[idx], st.BottomZ[idx]
	}
	_, botFlippedPosXNegY := cellAt(flipped, 16, -21)
	_, botFlippedPosXPosY := cellAt(flipped, 16, 21)
	_, botFlippedNegXPosY := cellAt(flipped, -16, 21)
	if botFlippedPosXNegY < 7.0 {
		t.Fatalf("expected flipped Op 1 pocket at (+X,-Y) with BottomZ ~8, got %.2f", botFlippedPosXNegY)
	}
	if botFlippedPosXPosY > 0.5 || botFlippedNegXPosY > 0.5 {
		t.Fatalf("expected uncut BottomZ ~0 at (+X,+Y)=%.2f and (-X,+Y)=%.2f", botFlippedPosXPosY, botFlippedNegXPosY)
	}

	// Also verify legacy un-normalized 270° TwoSidedStock normalizes cleanly before flipping around Plate X.
	legacyGrid := TwoSidedStock{
		NX:        4,
		NY:        3,
		DX:        5.0,
		DY:        5.0,
		StockSize: Vec3{20, 15, 10},
		StockPose: Pose{Position: Vec3{153, 111, 43.2}, Yaw: 270},
		TopZ: []float32{
			10, 10, 10, 10,
			10, 10, 10, 10,
			10, 10, 10, 4, // local (ix=3, iy=2): at 270°, plate X=+max (iy=2), plate Y=-min (ix=3 -> dstY=0)
		},
		BottomZ: make([]float32, 12),
		OpIndex: 1,
	}
	legacyFlipped, err := FlipTwoSidedStock(legacyGrid, "X")
	if err != nil {
		t.Fatalf("FlipTwoSidedStock(legacy 270°) failed: %v", err)
	}
	if legacyFlipped.StockPose.Yaw != 0 || legacyFlipped.NX != 3 || legacyFlipped.NY != 4 {
		t.Fatalf("legacy 270° flip did not normalize to plate grid 3x4 yaw=0: got %dx%d yaw=%.1f",
			legacyFlipped.NX, legacyFlipped.NY, legacyFlipped.StockPose.Yaw)
	}
	// Plate (ix'=2, iy'=0) flipped around X -> (ix'=2, iy'=3): BottomZ = 10 - 4 = 6.
	if legacyFlipped.BottomZ[3*3+2] != 6 {
		t.Fatalf("legacy 270° flip moved cut cell to wrong location: BottomZ[(2,3)] = %v, want 6", legacyFlipped.BottomZ[3*3+2])
	}
}
