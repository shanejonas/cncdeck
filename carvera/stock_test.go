package carvera

import (
	"math"
	"testing"
)

func TestRightStockFace(t *testing.T) {
	jaw := JawReading{
		Plan: JawSweep{SearchAxis: 0, SearchSign: 1, TraverseSign: -1, Span: 60},
		Fit:  &JawLine{Angle: -math.Atan(.001) * 180 / math.Pi, FaceMidXY: [2]float64{-104.5, -96}},
	}
	face := rightStockFace(jaw)
	for _, tc := range []struct{ y, want float64 }{{-96, -104.5}, {-76, -104.48}, {-116, -104.52}} {
		x, ok := face.xAt(tc.y)
		if !ok || math.Abs(x-tc.want) > 1e-9 {
			t.Errorf("Y %.3f: got X %.3f (available %v), want %.3f", tc.y, x, ok, tc.want)
		}
	}
	if _, ok := face.xAt(-65); ok {
		t.Error("reported a right edge beyond the indicated span")
	}
	jaw.Plan.SearchSign = -1
	if _, ok := rightStockFace(jaw).xAt(-96); ok {
		t.Error("a left-side fixed jaw supplied a right edge")
	}
}
