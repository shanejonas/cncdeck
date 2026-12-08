package workspace

import (
	"errors"
	"math"
)

// Cell classification values stored in CADDiffResult.Mask.
const (
	CADCellOutside     uint8 = 0
	CADCellInTolerance uint8 = 1
	CADCellGouge       uint8 = 2
	CADCellUncut       uint8 = 3
)

// CADDiffResult compares a simulated dexel height field against the upper envelope
// of a target CAD mesh over the same (NX, NY) grid layout.
type CADDiffResult struct {
	ToleranceMM        float64   `json:"tolerance_mm"`
	EvaluatedCells     int       `json:"evaluated_cells"`
	InToleranceCells   int       `json:"in_tolerance_cells"`
	InTolerancePercent float64   `json:"in_tolerance_percent"`
	GougeCells         int       `json:"gouge_cells"`
	MaxGougeMM         float64   `json:"max_gouge_mm"`
	WorstGougePlate    Vec3      `json:"worst_gouge_plate_mm"`
	UncutCells         int       `json:"uncut_cells"`
	MaxUncutMM         float64   `json:"max_uncut_mm"`
	WorstUncutPlate    Vec3      `json:"worst_uncut_plate_mm"`
	Deviations         []float32 `json:"deviations_mm"`
	Mask               []uint8   `json:"mask"`
}

// DiffCutAgainstCAD transforms target triangles from targetPose into grid's stock-local
// frame, rasterizes the upper Z envelope of target onto the (NX, NY) grid using 2D
// barycentric interpolation, and classifies every covered cell as in-tolerance, gouge
// (cutZ < cadZ - toleranceMM), or uncut (cutZ > cadZ + toleranceMM).
func DiffCutAgainstCAD(grid DexelGrid, target Mesh, targetPose Pose, toleranceMM float64) (CADDiffResult, error) {
	if grid.NX <= 0 || grid.NY <= 0 || len(grid.Heights) != grid.NX*grid.NY {
		return CADDiffResult{}, errors.New("dexel grid dimensions do not match height array length")
	}
	if !validVec(grid.StockSize, true) || !validPose(grid.StockPose) || !finite(grid.DX) || grid.DX <= 0 || !finite(grid.DY) || grid.DY <= 0 {
		return CADDiffResult{}, errors.New("invalid dexel grid geometry or pose")
	}
	if !validPose(targetPose) {
		return CADDiffResult{}, errors.New("invalid target pose")
	}
	if toleranceMM == 0 {
		toleranceMM = defaultCADToleranceMM
	}
	if !finite(toleranceMM) || toleranceMM < 0 {
		return CADDiffResult{}, errors.New("tolerance_mm must be finite and non-negative")
	}
	if len(target.Positions) < 9 || len(target.Positions)%3 != 0 || len(target.Indices) == 0 || len(target.Indices)%3 != 0 {
		return CADDiffResult{}, errors.New("target mesh requires at least one valid triangle")
	}

	numVerts := len(target.Positions) / 3
	verts := make([]Vec3, numVerts)
	for i := 0; i < numVerts; i++ {
		v := Vec3{target.Positions[3*i], target.Positions[3*i+1], target.Positions[3*i+2]}
		if !validVec(v, false) {
			return CADDiffResult{}, errors.New("target mesh contains invalid vertex coordinates")
		}
		platePt := targetPose.Apply(v)
		verts[i] = grid.StockPose.Inverse(platePt)
	}
	for _, idx := range target.Indices {
		if int(idx) >= numVerts {
			return CADDiffResult{}, errors.New("target mesh triangle index out of range")
		}
	}

	nx, ny := grid.NX, grid.NY
	dx, dy := grid.DX, grid.DY
	halfSX, halfSY := grid.StockSize[0]*0.5, grid.StockSize[1]*0.5
	invDX, invDY := 1.0/dx, 1.0/dy
	nCells := nx * ny

	cadZ := make([]float64, nCells)
	covered := make([]bool, nCells)

	const baryEps = -1e-9

	for i := 0; i < len(target.Indices); i += 3 {
		a := verts[target.Indices[i]]
		b := verts[target.Indices[i+1]]
		c := verts[target.Indices[i+2]]

		denom := (b[1]-c[1])*(a[0]-c[0]) + (c[0]-b[0])*(a[1]-c[1])
		if math.Abs(denom) < 1e-12 {
			continue
		}
		invDenom := 1.0 / denom

		minX := math.Min(a[0], math.Min(b[0], c[0]))
		maxX := math.Max(a[0], math.Max(b[0], c[0]))
		minY := math.Min(a[1], math.Min(b[1], c[1]))
		maxY := math.Max(a[1], math.Max(b[1], c[1]))

		ixMin := int(math.Floor((minX+halfSX)*invDX - 0.5))
		ixMax := int(math.Ceil((maxX+halfSX)*invDX - 0.5))
		iyMin := int(math.Floor((minY+halfSY)*invDY - 0.5))
		iyMax := int(math.Ceil((maxY+halfSY)*invDY - 0.5))
		if ixMin < 0 {
			ixMin = 0
		}
		if iyMin < 0 {
			iyMin = 0
		}
		if ixMax >= nx {
			ixMax = nx - 1
		}
		if iyMax >= ny {
			iyMax = ny - 1
		}
		if ixMin > ixMax || iyMin > iyMax {
			continue
		}

		bcY := b[1] - c[1]
		cbX := c[0] - b[0]
		caY := c[1] - a[1]
		acX := a[0] - c[0]

		for iy := iyMin; iy <= iyMax; iy++ {
			py := -halfSY + (float64(iy)+0.5)*dy
			dyc := py - c[1]
			rowOff := iy * nx
			for ix := ixMin; ix <= ixMax; ix++ {
				px := -halfSX + (float64(ix)+0.5)*dx
				dxc := px - c[0]

				w0 := (bcY*dxc + cbX*dyc) * invDenom
				if w0 < baryEps {
					continue
				}
				w1 := (caY*dxc + acX*dyc) * invDenom
				if w1 < baryEps {
					continue
				}
				w2 := 1.0 - w0 - w1
				if w2 < baryEps {
					continue
				}

				z := w0*a[2] + w1*b[2] + w2*c[2]
				cellIdx := rowOff + ix
				if !covered[cellIdx] || z > cadZ[cellIdx] {
					covered[cellIdx] = true
					cadZ[cellIdx] = z
				}
			}
		}
	}

	deviations := make([]float32, nCells)
	mask := make([]uint8, nCells)
	res := CADDiffResult{
		ToleranceMM: toleranceMM,
		Deviations:  deviations,
		Mask:        mask,
	}

	for iy := 0; iy < ny; iy++ {
		rowOff := iy * nx
		for ix := 0; ix < nx; ix++ {
			idx := rowOff + ix
			if !covered[idx] {
				mask[idx] = CADCellOutside
				deviations[idx] = 0
				continue
			}
			res.EvaluatedCells++
			cutZ := float64(grid.Heights[idx])
			dev := cutZ - cadZ[idx]
			deviations[idx] = float32(dev)

			if dev < -toleranceMM {
				mask[idx] = CADCellGouge
				res.GougeCells++
				gouge := -dev
				if gouge > res.MaxGougeMM {
					res.MaxGougeMM = gouge
					res.WorstGougePlate = grid.CellCenterPlate(ix, iy, cutZ)
				}
			} else if dev > toleranceMM {
				mask[idx] = CADCellUncut
				res.UncutCells++
				if dev > res.MaxUncutMM {
					res.MaxUncutMM = dev
					res.WorstUncutPlate = grid.CellCenterPlate(ix, iy, cutZ)
				}
			} else {
				mask[idx] = CADCellInTolerance
				res.InToleranceCells++
			}
		}
	}

	if res.EvaluatedCells > 0 {
		res.InTolerancePercent = (float64(res.InToleranceCells) / float64(res.EvaluatedCells)) * 100.0
	}

	return res, nil
}
