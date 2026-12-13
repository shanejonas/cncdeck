package workspace

import (
	"math"
	"testing"
)

func TestSearchJawsTreatsStockSizeAsPlateAxes(t *testing.T) {
	// Plate-aligned stock: 64 mm in Plate X, 76.5 mm in Plate Y, 28.15 mm in Z.
	stockSize := Vec3{64.0, 76.5, 28.15}
	s := Default()
	res, err := SearchJaws(JawSearch{
		Setup:     s,
		ViseID:    "vise-1",
		Mode:      "both",
		StockSize: stockSize,
	})
	if err != nil {
		t.Fatalf("SearchJaws failed: %v", err)
	}
	if len(res.Candidates) == 0 {
		t.Fatalf("expected candidates, got problems=%v rejected=%v", res.Problems, res.Rejected)
	}

	for idx, cand := range res.Candidates {
		if cand.Stock.Pose.Yaw != 0 {
			t.Fatalf("candidate %d Stock.Pose.Yaw = %.3f, want 0", idx, cand.Stock.Pose.Yaw)
		}
		if cand.Stock.Size != stockSize {
			t.Fatalf("candidate %d Stock.Size = %v, want %v", idx, cand.Stock.Size, stockSize)
		}
		if !cand.Contact.Valid {
			t.Fatalf("candidate %d contact invalid: %+v", idx, cand.Contact)
		}
		// Verify jaw clamping span matches the plate-aligned stock dimension along the clamping axis.
		fixedFace := cand.Fixed.Pose.Apply(Vec3{0, SmoothInsert().Inset, 0})
		adjFace := cand.Adjustable.Pose.Apply(Vec3{0, -SmoothInsert().Inset, 0})
		_, expectedOpening := stockSpansInJaw(stockSize, cand.Fixed.Pose.Yaw)
		normalDelta := cand.Fixed.Pose.Inverse(fixedFace)[1] - cand.Fixed.Pose.Inverse(adjFace)[1]
		if math.Abs(normalDelta-expectedOpening) > 0.15 {
			t.Fatalf("candidate %d (yaw=%.0f) jaw face separation = %.3f mm, want %.3f mm",
				idx, cand.Fixed.Pose.Yaw, normalDelta, expectedOpening)
		}
	}

	// Stock wider than plate Y (240 mm in X, 60 mm in Y) fits only at jaw yaw 0°/180°
	// (clamping across 60 mm Y), and never rotates the stock onto Plate Y.
	wideX := Vec3{240.0, 60.0, 20.0}
	resWideX, err := SearchJaws(JawSearch{
		Setup:     s,
		ViseID:    "vise-1",
		Mode:      "both",
		StockSize: wideX,
	})
	if err != nil {
		t.Fatalf("SearchJaws(wideX) failed: %v", err)
	}
	if len(resWideX.Candidates) == 0 {
		t.Fatalf("expected candidates for 240x60 plate-aligned stock, got problems=%v rejected=%v", resWideX.Problems, resWideX.Rejected)
	}
	for idx, cand := range resWideX.Candidates {
		if cand.Stock.Pose.Yaw != 0 || cand.Stock.Size != wideX {
			t.Fatalf("wideX candidate %d altered stock alignment: size=%v yaw=%.3f", idx, cand.Stock.Size, cand.Stock.Pose.Yaw)
		}
		lo, hi := StockBox(cand.Stock).Bounds()
		if lo[0] < -1e-6 || lo[1] < -1e-6 || hi[0] > s.Plate.Size[0]+1e-6 || hi[1] > s.Plate.Size[1]+1e-6 {
			t.Fatalf("wideX candidate %d overhangs plate: lo=%v hi=%v", idx, lo, hi)
		}
	}

	// Stock taller than plate Y (60 mm in X, 240 mm in Y > 222 mm plate Y) must be rejected.
	tooTallY := Vec3{60.0, 240.0, 20.0}
	resTallY, err := SearchJaws(JawSearch{
		Setup:     s,
		ViseID:    "vise-1",
		Mode:      "both",
		StockSize: tooTallY,
	})
	if err != nil {
		t.Fatalf("SearchJaws(tooTallY) returned error: %v", err)
	}
	if len(resTallY.Candidates) != 0 || len(resTallY.Problems) == 0 {
		t.Fatalf("expected 60x240 stock to be rejected for 306x222 plate, got %d candidates, problems=%v",
			len(resTallY.Candidates), resTallY.Problems)
	}
}
