package workspace

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// TwoSidedStock tracks live material between BottomZ and TopZ at every (x, y)
// column across multi-operation flips (Op 1 -> Flip -> Op 2).
// Both TopZ and BottomZ are indexed row-major as iy*NX + ix in stock-local
// coordinates, where Z=0 is the bottom face of the stock envelope and
// Z=StockSize[2] is the top face. When TopZ[i] <= BottomZ[i], all material at
// column i has been cut away (breakthrough / carrier hat removed).
type TwoSidedStock struct {
	NX          int       `json:"nx"`
	NY          int       `json:"ny"`
	DX          float64   `json:"dx_mm"`
	DY          float64   `json:"dy_mm"`
	StockSize   Vec3      `json:"stock_size_mm"`
	StockPose   Pose      `json:"stock_pose"`
	TopZ        []float32 `json:"top_z"`
	BottomZ     []float32 `json:"bottom_z"`
	OpIndex     int       `json:"op_index"`
	FlippedAxis string    `json:"flipped_axis,omitempty"`
}

// Op2SimResult summarizes the combined two-sided in-process stock after
// simulating an Op 2 toolpath on a flipped Op 1 stock.
type Op2SimResult struct {
	FinalStock             TwoSidedStock `json:"final_stock"`
	Op2Cut                 CutSimResult  `json:"op2_cut"`
	ThroughCutCells        int           `json:"through_cut_cells"`
	RemainingPartCells     int           `json:"remaining_part_cells"`
	RemainingPartVolumeMM3 float64       `json:"remaining_part_volume_mm3"`
	RemovedOp2VolumeMM3    float64       `json:"removed_op2_volume_mm3"`
	MinPartThicknessMM     float64       `json:"min_part_thickness_mm"`
	MaxPartThicknessMM     float64       `json:"max_part_thickness_mm"`
}

// NewTwoSidedFromDexel creates an Op 1 two-sided in-process stock from a
// simulated dexel height field, with TopZ copied from grid.Heights and BottomZ
// initialized to zero across all columns.
func NewTwoSidedFromDexel(grid DexelGrid) TwoSidedStock {
	n := len(grid.Heights)
	top := make([]float32, n)
	copy(top, grid.Heights)
	bottom := make([]float32, n)
	return TwoSidedStock{
		NX:        grid.NX,
		NY:        grid.NY,
		DX:        grid.DX,
		DY:        grid.DY,
		StockSize: grid.StockSize,
		StockPose: grid.StockPose,
		TopZ:      top,
		BottomZ:   bottom,
		OpIndex:   1,
	}
}

func validateTwoSidedStock(stock TwoSidedStock) error {
	if stock.NX <= 0 || stock.NY <= 0 {
		return errors.New("two-sided stock grid dimensions must be positive")
	}
	expected := stock.NX * stock.NY
	if len(stock.TopZ) != expected || len(stock.BottomZ) != expected {
		return fmt.Errorf("two-sided stock height arrays must have length %d (got top=%d bottom=%d)", expected, len(stock.TopZ), len(stock.BottomZ))
	}
	if !validVec(stock.StockSize, true) || !validPose(stock.StockPose) {
		return errors.New("invalid two-sided stock dimensions or pose")
	}
	if !finite(stock.DX) || stock.DX <= 0 || !finite(stock.DY) || stock.DY <= 0 {
		return errors.New("two-sided stock cell spacing must be positive and finite")
	}
	return nil
}

// normalizeTwoSidedStockOrientation rotates an orthogonal stock grid (yaw within
// 0.5° of 0, 90, 180, or 270°) into strictly plate-aligned coordinates
// (StockPose.Yaw == 0) so axis flips always act in Plate/Machine X and Y.
func normalizeTwoSidedStockOrientation(stock TwoSidedStock) TwoSidedStock {
	if !finite(stock.StockPose.Yaw) || stock.StockPose.Yaw == 0 {
		return stock
	}
	nearest := math.Round(stock.StockPose.Yaw / 90.0)
	if math.Abs(stock.StockPose.Yaw-nearest*90.0) > 0.5 {
		return stock
	}
	q := (int(nearest)%4 + 4) % 4
	nx, ny := stock.NX, stock.NY
	if q == 0 {
		stock.StockPose.Yaw = 0
		return stock
	}
	newNX, newNY := nx, ny
	newDX, newDY := stock.DX, stock.DY
	newSize := stock.StockSize
	if q == 1 || q == 3 {
		newNX, newNY = ny, nx
		newDX, newDY = stock.DY, stock.DX
		newSize[0], newSize[1] = stock.StockSize[1], stock.StockSize[0]
	}
	newTop := make([]float32, newNX*newNY)
	newBottom := make([]float32, newNX*newNY)
	for iy := 0; iy < ny; iy++ {
		for ix := 0; ix < nx; ix++ {
			var dstX, dstY int
			switch q {
			case 1:
				dstX, dstY = ny-1-iy, ix
			case 2:
				dstX, dstY = nx-1-ix, ny-1-iy
			case 3:
				dstX, dstY = iy, nx-1-ix
			}
			srcIdx := iy*nx + ix
			dstIdx := dstY*newNX + dstX
			newTop[dstIdx] = stock.TopZ[srcIdx]
			newBottom[dstIdx] = stock.BottomZ[srcIdx]
		}
	}
	stock.NX = newNX
	stock.NY = newNY
	stock.DX = newDX
	stock.DY = newDY
	stock.StockSize = newSize
	stock.StockPose.Yaw = 0
	stock.TopZ = newTop
	stock.BottomZ = newBottom
	return stock
}

// FlipTwoSidedStock rotates stock 180 degrees around the specified Plate/Machine
// axis ("X" reverses Machine Y indices j -> NY-1-j; "Y" reverses Machine X
// indices i -> NX-1-i), maps each column's live interval to
// [sz - oldTop, sz - oldBottom], increments OpIndex, and records FlippedAxis.
func FlipTwoSidedStock(stock TwoSidedStock, axis string) (TwoSidedStock, error) {
	if err := validateTwoSidedStock(stock); err != nil {
		return TwoSidedStock{}, err
	}
	normAxis := strings.ToUpper(strings.TrimSpace(axis))
	if normAxis != "X" && normAxis != "Y" {
		return TwoSidedStock{}, fmt.Errorf("flip axis must be \"X\" or \"Y\" (got %q)", axis)
	}
	stock = normalizeTwoSidedStockOrientation(stock)

	nx, ny := stock.NX, stock.NY
	sz := stock.StockSize[2]
	newTop := make([]float32, nx*ny)
	newBottom := make([]float32, nx*ny)

	for iy := 0; iy < ny; iy++ {
		for ix := 0; ix < nx; ix++ {
			srcX, srcY := ix, iy
			if normAxis == "X" {
				srcY = ny - 1 - iy
			} else {
				srcX = nx - 1 - ix
			}
			srcIdx := srcY*nx + srcX
			dstIdx := iy*nx + ix

			newTop[dstIdx] = float32(sz - float64(stock.BottomZ[srcIdx]))
			newBottom[dstIdx] = float32(sz - float64(stock.TopZ[srcIdx]))
		}
	}

	return TwoSidedStock{
		NX:          nx,
		NY:          ny,
		DX:          stock.DX,
		DY:          stock.DY,
		StockSize:   stock.StockSize,
		StockPose:   stock.StockPose,
		TopZ:        newTop,
		BottomZ:     newBottom,
		OpIndex:     stock.OpIndex + 1,
		FlippedAxis: normAxis,
	}, nil
}

// matchingDexelResolution selects a resolution within [minDexelResolutionMM, maxDexelResolutionMM]
// so buildDexelGrid produces the exact (targetNX, targetNY) grid when possible.
func matchingDexelResolution(stock Stock, targetNX, targetNY int, requested float64) float64 {
	if requested > 0 {
		if g, _, err := buildDexelGrid(stock, requested); err == nil && g.NX == targetNX && g.NY == targetNY {
			return requested
		}
	}
	sx, sy := stock.Size[0], stock.Size[1]
	lo := math.Max(sx/float64(targetNX), sy/float64(targetNY))
	hi := math.Inf(1)
	if targetNX > 1 {
		hi = math.Min(hi, sx/float64(targetNX-1))
	}
	if targetNY > 1 {
		hi = math.Min(hi, sy/float64(targetNY-1))
	}
	var candidate float64
	if !math.IsInf(hi, 1) && lo < hi {
		candidate = 0.5 * (lo + hi)
	} else {
		candidate = lo
	}
	if candidate < minDexelResolutionMM {
		candidate = minDexelResolutionMM
	}
	if candidate > maxDexelResolutionMM {
		candidate = maxDexelResolutionMM
	}
	if g, _, err := buildDexelGrid(stock, candidate); err == nil && g.NX == targetNX && g.NY == targetNY {
		return candidate
	}
	if requested > 0 {
		return requested
	}
	return candidate
}

// SimulateOp2Cut simulates op2Program on setup starting from the flipped Op 1
// in-process stock, intersects the Op 2 top height field with flipped.TopZ, and
// calculates breakthrough (carrier removal) counts, remaining part volume,
// Op 2 removed material volume, and remaining wall thickness extremes.
func SimulateOp2Cut(setup Setup, flipped TwoSidedStock, op2Program []byte, opts CutSimOptions) (Op2SimResult, error) {
	if err := validateTwoSidedStock(flipped); err != nil {
		return Op2SimResult{}, err
	}
	NormalizeStockOrientation(&setup)
	flipped = normalizeTwoSidedStockOrientation(flipped)
	if setup.Stock.Removed {
		return Op2SimResult{}, errors.New("cannot simulate Op 2 cut when stock is removed")
	}
	for axis := 0; axis < 3; axis++ {
		if math.Abs(setup.Stock.Size[axis]-flipped.StockSize[axis]) > 1e-4 {
			return Op2SimResult{}, fmt.Errorf("setup stock size %.3f mm does not match flipped stock size %.3f mm on axis %d", setup.Stock.Size[axis], flipped.StockSize[axis], axis)
		}
	}

	simOpts := opts
	simOpts.ResolutionMM = matchingDexelResolution(setup.Stock, flipped.NX, flipped.NY, opts.ResolutionMM)

	op2Cut, err := SimulateCut(setup, op2Program, simOpts)
	if err != nil {
		return Op2SimResult{}, err
	}

	nx, ny := flipped.NX, flipped.NY
	nCells := nx * ny
	finalTop := make([]float32, nCells)
	finalBottom := make([]float32, nCells)
	copy(finalBottom, flipped.BottomZ)

	op2Grid := op2Cut.Grid
	sameGrid := op2Grid.NX == nx && op2Grid.NY == ny && len(op2Grid.Heights) == nCells

	halfSX := flipped.StockSize[0] * 0.5
	halfSY := flipped.StockSize[1] * 0.5
	cellArea := flipped.DX * flipped.DY

	var (
		throughCutCells    int
		remainingPartCells int
		remainingVol       float64
		removedOp2Vol      float64
		minThick           float64
		maxThick           float64
	)

	for iy := 0; iy < ny; iy++ {
		rowOff := iy * nx
		cy := -halfSY + (float64(iy)+0.5)*flipped.DY
		for ix := 0; ix < nx; ix++ {
			idx := rowOff + ix
			var op2H float32
			if sameGrid {
				op2H = op2Grid.Heights[idx]
			} else {
				cx := -halfSX + (float64(ix)+0.5)*flipped.DX
				ox := int(math.Floor((cx + halfSX) / op2Grid.DX))
				oy := int(math.Floor((cy + halfSY) / op2Grid.DY))
				if ox < 0 {
					ox = 0
				} else if ox >= op2Grid.NX {
					ox = op2Grid.NX - 1
				}
				if oy < 0 {
					oy = 0
				} else if oy >= op2Grid.NY {
					oy = op2Grid.NY - 1
				}
				op2H = op2Grid.Heights[oy*op2Grid.NX+ox]
			}

			ft := flipped.TopZ[idx]
			if op2H < ft {
				ft = op2H
			}
			finalTop[idx] = ft

			bot := float64(finalBottom[idx])
			beforeThick := float64(flipped.TopZ[idx]) - bot
			if beforeThick < 0 {
				beforeThick = 0
			}
			afterThick := float64(ft) - bot
			if ft <= finalBottom[idx] || afterThick <= 0 {
				throughCutCells++
				afterThick = 0
			} else {
				remainingPartCells++
				if remainingPartCells == 1 || afterThick < minThick {
					minThick = afterThick
				}
				if afterThick > maxThick {
					maxThick = afterThick
				}
			}

			remainingVol += afterThick * cellArea
			if beforeThick > afterThick {
				removedOp2Vol += (beforeThick - afterThick) * cellArea
			}
		}
	}

	finalStock := TwoSidedStock{
		NX:          nx,
		NY:          ny,
		DX:          flipped.DX,
		DY:          flipped.DY,
		StockSize:   flipped.StockSize,
		StockPose:   flipped.StockPose,
		TopZ:        finalTop,
		BottomZ:     finalBottom,
		OpIndex:     flipped.OpIndex,
		FlippedAxis: flipped.FlippedAxis,
	}

	return Op2SimResult{
		FinalStock:             finalStock,
		Op2Cut:                 op2Cut,
		ThroughCutCells:        throughCutCells,
		RemainingPartCells:     remainingPartCells,
		RemainingPartVolumeMM3: remainingVol,
		RemovedOp2VolumeMM3:    removedOp2Vol,
		MinPartThicknessMM:     minThick,
		MaxPartThicknessMM:     maxThick,
	}, nil
}
