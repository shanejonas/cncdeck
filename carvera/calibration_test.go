package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestProbeCalibrationRingAndBlock(t *testing.T) {
	ctx := context.Background()

	t.Run("ring bore off-center with effective ball 1.90mm", func(t *testing.T) {
		c, sim := openMachiningController(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 0.95, // effective ball diameter = 1.90 mm
				Bore: &simulator.ProbeBore{
					Center: [2]float64{-80.0, -60.0},
					Radius: 10.0, // known diameter = 20.0 mm
					TopZ:   -20.0,
				},
			},
		})
		if _, err := c.GetProbeCalibration(); !errors.Is(err, ErrProbeCalibrationNotFound) {
			t.Fatalf("expected ErrProbeCalibrationNotFound initially, got %v", err)
		}

		// Start deliberately off-center in both X and Y.
		sim.SetPosition([3]float64{-78.2, -58.4, -26.0})

		events, unsub, _ := c.Events.Subscribe(0)
		defer unsub()

		cal, err := c.CalibrateProbe(ctx, ProbeCalibrationSpec{
			ReferenceKind:         "ring",
			KnownXMM:              20.0,
			KnownYMM:              20.0,
			NominalBallDiameterMM: 2.0,
			SearchMM:              15.0,
			ClearanceMM:           5.0,
			FeedMMMin:             30.0,
		}, true)
		if err != nil {
			t.Fatalf("CalibrateProbe(ring) failed: %v", err)
		}

		if math.Abs(cal.CalibratedBallDiameterMM-1.90) > 0.01 {
			t.Fatalf("CalibratedBallDiameterMM = %.4f, want 1.9000", cal.CalibratedBallDiameterMM)
		}
		if math.Abs(cal.EffectiveBallXMM-1.90) > 0.01 || math.Abs(cal.EffectiveBallYMM-1.90) > 0.01 {
			t.Fatalf("EffectiveBall X/Y = (%.4f, %.4f), want (1.90, 1.90)", cal.EffectiveBallXMM, cal.EffectiveBallYMM)
		}
		if math.Abs(cal.XRunoutOffsetMM-(-0.05)) > 0.01 || math.Abs(cal.YRunoutOffsetMM-(-0.05)) > 0.01 {
			t.Fatalf("Runout X/Y = (%.4f, %.4f), want (-0.05, -0.05)", cal.XRunoutOffsetMM, cal.YRunoutOffsetMM)
		}
		if math.Abs(cal.MeasuredSpanXMM-18.10) > 0.01 || math.Abs(cal.MeasuredSpanYMM-18.10) > 0.01 {
			t.Fatalf("MeasuredSpan X/Y = (%.4f, %.4f), want (18.10, 18.10)", cal.MeasuredSpanXMM, cal.MeasuredSpanYMM)
		}
		if cal.ReferenceKind != "ring" || cal.CalibratedAt.IsZero() {
			t.Fatalf("unexpected calibration metadata: %+v", cal)
		}

		// Verify persistence via GetProbeCalibration.
		loaded, err := c.GetProbeCalibration()
		if err != nil {
			t.Fatalf("GetProbeCalibration failed: %v", err)
		}
		if math.Abs(loaded.CalibratedBallDiameterMM-cal.CalibratedBallDiameterMM) > 1e-6 {
			t.Fatalf("loaded calibration differs: got %+v, want %+v", loaded, cal)
		}

		// Verify probe_calibration event emitted.
		gotEvent := false
		deadline := time.After(time.Second)
		for !gotEvent {
			select {
			case ev := <-events:
				if ev.Kind == "probe_calibration" {
					gotEvent = true
				}
			case <-deadline:
				t.Fatal("timed out waiting for probe_calibration event")
			}
		}
	})

	t.Run("gauge block with effective ball 2.10mm", func(t *testing.T) {
		c := machine(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 1.05, // effective ball diameter = 2.10 mm
				Box: &simulator.ProbeBox{
					Min: [2]float64{-115.0, -90.0},
					Max: [2]float64{-85.0, -70.0}, // 30 x 20 mm gauge block
					Top: -30.0,
				},
			},
		})
		c.sim.SetPosition([3]float64{-99.0, -81.0, -22.0})

		cal, err := c.CalibrateProbe(ctx, ProbeCalibrationSpec{
			ReferenceKind:         "block",
			KnownXMM:              30.0,
			KnownYMM:              20.0,
			NominalBallDiameterMM: 2.0,
			ProbeDepthMM:          4.0,
			SearchMM:              15.0,
			ClearanceMM:           5.0,
			FeedMMMin:             30.0,
		}, true)
		if err != nil {
			t.Fatalf("CalibrateProbe(block) failed: %v", err)
		}
		if math.Abs(cal.CalibratedBallDiameterMM-2.10) > 0.01 {
			t.Fatalf("CalibratedBallDiameterMM = %.4f, want 2.1000", cal.CalibratedBallDiameterMM)
		}
		if math.Abs(cal.MeasuredSpanXMM-32.10) > 0.01 || math.Abs(cal.MeasuredSpanYMM-22.10) > 0.01 {
			t.Fatalf("MeasuredSpan X/Y = (%.4f, %.4f), want (32.10, 22.10)", cal.MeasuredSpanXMM, cal.MeasuredSpanYMM)
		}
		if math.Abs(cal.XRunoutOffsetMM-0.05) > 0.01 || math.Abs(cal.YRunoutOffsetMM-0.05) > 0.01 {
			t.Fatalf("Runout X/Y = (%.4f, %.4f), want (+0.05, +0.05)", cal.XRunoutOffsetMM, cal.YRunoutOffsetMM)
		}
	})

	t.Run("validation and authorization", func(t *testing.T) {
		c := machine(t, simulator.Faults{ToolNumber: intPtr(999990)})
		if _, err := c.CalibrateProbe(ctx, ProbeCalibrationSpec{ReferenceKind: "ring", KnownXMM: 20}, false); err == nil {
			t.Fatal("expected unconfirmed CalibrateProbe to fail")
		}
		if _, err := c.CalibrateProbe(ctx, ProbeCalibrationSpec{ReferenceKind: "unknown", KnownXMM: 20}, true); err == nil {
			t.Fatal("expected invalid reference_kind to fail")
		}
		if err := c.SaveProbeCalibration(ProbeCalibration{CalibratedBallDiameterMM: 0, EffectiveBallXMM: 2, EffectiveBallYMM: 2}); err == nil {
			t.Fatal("expected invalid calibration save to fail")
		}
		if err := c.SaveProbeCalibration(ProbeCalibration{
			CalibratedBallDiameterMM: 1.98,
			EffectiveBallXMM:         1.97,
			EffectiveBallYMM:         1.99,
			ReferenceKind:            "manual",
		}); err != nil {
			t.Fatalf("SaveProbeCalibration valid manual failed: %v", err)
		}
		got, err := c.GetProbeCalibration()
		if err != nil || math.Abs(got.CalibratedBallDiameterMM-1.98) > 1e-6 {
			t.Fatalf("GetProbeCalibration after Save = %+v, err=%v", got, err)
		}
	})
}

func TestStockAngleSkewedAndAligned(t *testing.T) {
	ctx := context.Background()

	t.Run("skewed front_y edge measures exact atan2 angle", func(t *testing.T) {
		// JawFixture with FaceAxis=1 (+Y search) creates a face at y = FaceCenter + 0.001*(x - TopXY[0]).
		// Over SpanMM = 50, dy = +0.050 mm -> angle = atan2(0.05, 50) * 180/pi = +0.0572957 deg.
		c, sim := openMachiningController(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			JawFixture: &simulator.JawFixture{
				TopXY:      [2]float64{-100, -80},
				TopZ:       -20.0,
				FaceAxis:   1,
				FaceSign:   1,
				FaceCenter: -80.0,
			},
		})
		sim.SetPosition([3]float64{-100.0, -84.0, -25.0})

		res, err := c.ProbeStockAngle(ctx, StockAngleSpec{
			WCS:           "G54",
			Edge:          "front_y",
			SpanMM:        50.0,
			SearchMM:      10.0,
			FeedMMMin:     30.0,
			ApplyRotation: true,
		}, true)
		if err != nil {
			t.Fatalf("ProbeStockAngle(front_y) failed: %v", err)
		}
		wantAngle := math.Atan2(0.05, 50.0) * 180 / math.Pi
		if math.Abs(res.AngleDegrees-wantAngle) > 0.003 {
			t.Fatalf("AngleDegrees = %.5f, want %.5f", res.AngleDegrees, wantAngle)
		}
		if !res.Applied {
			t.Fatalf("expected Applied=true for non-zero angle rotation, got %+v", res)
		}
		if !strings.Contains(res.RotationCommand, "G10 L2 P1") {
			t.Fatalf("expected RotationCommand on applied rotation: %+v", res)
		}

		// Verify persisted as Record{Kind: "stock-angle"}.
		recs, err := c.store.list(stockAngleRecordKind)
		if err != nil || len(recs) != 1 || recs[0].State != "completed" {
			t.Fatalf("stock-angle records = %+v, err=%v", recs, err)
		}
		var saved StockAngleResult
		if err := json.Unmarshal(recs[0].Result, &saved); err != nil {
			t.Fatalf("unmarshal stock-angle record: %v", err)
		}
		if math.Abs(saved.AngleDegrees-wantAngle) > 0.003 {
			t.Fatalf("saved AngleDegrees = %.5f, want %.5f", saved.AngleDegrees, wantAngle)
		}
	})

	t.Run("skewed left_x edge has negative CCW sign for +X drift along +Y", func(t *testing.T) {
		// FaceAxis=0 (+X search): x = FaceCenter + 0.001*(y - TopXY[1]).
		// Over +Y span 50 mm, dx = +0.05 mm -> edge leans clockwise -> CCW angle = atan2(-0.05, 50) = -0.0572957 deg.
		c := machine(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			JawFixture: &simulator.JawFixture{
				TopXY:      [2]float64{-120, -100},
				TopZ:       -20.0,
				FaceAxis:   0,
				FaceSign:   1,
				FaceCenter: -120.0,
			},
		})
		c.sim.SetPosition([3]float64{-124.0, -100.0, -25.0})

		res, err := c.ProbeStockAngle(ctx, StockAngleSpec{
			WCS:           "G54",
			Edge:          "left_x",
			SpanMM:        50.0,
			SearchMM:      10.0,
			FeedMMMin:     30.0,
			ApplyRotation: false,
		}, true)
		if err != nil {
			t.Fatalf("ProbeStockAngle(left_x) failed: %v", err)
		}
		wantAngle := math.Atan2(-0.05, 50.0) * 180 / math.Pi
		if math.Abs(res.AngleDegrees-wantAngle) > 0.003 {
			t.Fatalf("AngleDegrees = %.5f, want %.5f", res.AngleDegrees, wantAngle)
		}
	})

	t.Run("aligned front_y edge applies G10 L2 R0 to G55", func(t *testing.T) {
		c, sim := openMachiningController(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 1.0,
				Box: &simulator.ProbeBox{
					Min: [2]float64{-120.0, -80.0},
					Max: [2]float64{-40.0, -30.0},
					Top: -20.0,
				},
			},
		})
		sim.SetPosition([3]float64{-110.0, -85.0, -25.0})

		res, err := c.ProbeStockAngle(ctx, StockAngleSpec{
			WCS:           "G55",
			Edge:          "front_y",
			SpanMM:        40.0,
			SearchMM:      10.0,
			FeedMMMin:     30.0,
			ApplyRotation: true,
		}, true)
		if err != nil {
			t.Fatalf("ProbeStockAngle(aligned) failed: %v", err)
		}
		if math.Abs(res.AngleDegrees) > 1e-4 {
			t.Fatalf("AngleDegrees = %.5f, want 0", res.AngleDegrees)
		}
		if !res.Applied {
			t.Fatalf("expected Applied=true for aligned edge, got %+v", res)
		}
		tools, err := c.InspectTools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if tools.CoordinateSystem != "G55" {
			t.Fatalf("active WCS = %s, want G55", tools.CoordinateSystem)
		}
	})

	t.Run("validation and authorization", func(t *testing.T) {
		sim, err := simulator.Start(simulator.Faults{ToolNumber: intPtr(999990)})
		if err != nil {
			t.Fatal(err)
		}
		defer sim.Close()
		cRO, err := Open(ctx, Config{Target: sim.Address(), Capability: ReadOnly, Timeout: time.Second, PollInterval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		defer cRO.Close()
		if _, err := cRO.ProbeStockAngle(ctx, StockAngleSpec{Edge: "front_y", SpanMM: 20}, true); !errors.Is(err, ErrForbidden) {
			t.Fatalf("expected ErrForbidden under ReadOnly, got %v", err)
		}

		c := machine(t, simulator.Faults{ToolNumber: intPtr(999990)})
		if _, err := c.ProbeStockAngle(ctx, StockAngleSpec{Edge: "front_y", SpanMM: 20}, false); err == nil {
			t.Fatal("expected unconfirmed ProbeStockAngle to fail")
		}
		if _, err := c.ProbeStockAngle(ctx, StockAngleSpec{Edge: "top_z", SpanMM: 20}, true); err == nil {
			t.Fatal("expected invalid edge to fail")
		}
		if _, err := c.ProbeStockAngle(ctx, StockAngleSpec{Edge: "front_y", SpanMM: 5}, true); err == nil {
			t.Fatal("expected span < 10 mm to fail")
		}
	})
}
