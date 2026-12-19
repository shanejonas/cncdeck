package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"cncdeck/simulator"
)

func TestFAIBoreAndClosedLoopComp(t *testing.T) {
	ctx := context.Background()
	// True bore diameter = 19.92 mm (radius 9.96 mm), nominal 20.00 mm ±0.05 mm.
	// Deviation = -0.08 mm -> fails tolerance, SuggestedRadialCompMM = -0.04 mm!
	// Also test a second pass where nominal is 19.90 mm ±0.05 mm -> passes!
	surfaceZ := -20.0
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 0.98, // calibrated ball diameter = 1.96 mm
			SurfaceZ:   &surfaceZ,
			Bore: &simulator.ProbeBore{
				Center: [2]float64{-80.0, -60.0},
				Radius: 9.96, // 19.92 mm bore
				TopZ:   -20.0,
			},
		},
	})

	// Save calibrated ball diameter 1.96 mm so FAI automatically applies it when BallDiameterMM == 0.
	if err := c.SaveProbeCalibration(ProbeCalibration{
		CalibratedBallDiameterMM: 1.96,
		EffectiveBallXMM:         1.96,
		EffectiveBallYMM:         1.96,
		ReferenceKind:            "ring",
	}); err != nil {
		t.Fatalf("SaveProbeCalibration failed: %v", err)
	}

	sim.SetPosition([3]float64{-79.0, -59.5, -25.0})

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	plan := FAIPlan{
		Name:         "Bracket Rev C FAI",
		PartNumber:   "PN-10042",
		SetupSheetID: "sheet-1",
		JobID:        "job-42",
		Features: []FAIFeatureSpec{
			{
				ID:               "feat-bore-1",
				Name:             "Bearing Bore 20mm H7",
				Kind:             "bore_diameter",
				NominalMM:        20.00,
				TolerancePlusMM:  0.05,
				ToleranceMinusMM: 0.05,
				ProbeSpec: GeneralProbeSpec{
					SearchDistanceMM: 15.0,
					ClearanceMM:      5.0,
				},
			},
		},
	}

	rep, err := c.RunFAIPlan(ctx, plan, true)
	if err != nil {
		t.Fatalf("RunFAIPlan failed: %v", err)
	}
	if rep.Passed || rep.PassCount != 0 || rep.FailCount != 1 || len(rep.Features) != 1 {
		t.Fatalf("unexpected FAIReport summary: %+v", rep)
	}
	f0 := rep.Features[0]
	if f0.Pass || f0.ProbeRecordID == "" || f0.Error != "" {
		t.Fatalf("unexpected feature 0: %+v", f0)
	}
	if math.Abs(f0.MeasuredMM-19.92) > 0.01 {
		t.Fatalf("MeasuredMM = %.4f, want 19.9200", f0.MeasuredMM)
	}
	if math.Abs(f0.DeviationMM-(-0.08)) > 0.01 {
		t.Fatalf("DeviationMM = %.4f, want -0.0800", f0.DeviationMM)
	}
	if math.Abs(f0.SuggestedRadialCompMM-(-0.04)) > 0.005 {
		t.Fatalf("SuggestedRadialCompMM = %.4f, want -0.0400", f0.SuggestedRadialCompMM)
	}

	// Verify fai_report event emitted.
	gotEvent := false
	deadline := time.After(time.Second)
	for !gotEvent {
		select {
		case ev := <-events:
			if ev.Kind == "fai_report" {
				var evRep FAIReport
				if err := json.Unmarshal(ev.Data, &evRep); err != nil {
					t.Fatalf("unmarshal fai_report event: %v", err)
				}
				if evRep.ID == rep.ID && evRep.PartNumber == "PN-10042" {
					gotEvent = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for fai_report event")
		}
	}

	// Verify SQLite persistence via ListFAIReports and GetFAIReport.
	list, err := c.ListFAIReports()
	if err != nil || len(list) != 1 || list[0].ID != rep.ID {
		t.Fatalf("ListFAIReports = %+v, err=%v", list, err)
	}
	got, err := c.GetFAIReport(rep.ID)
	if err != nil || got.ID != rep.ID || len(got.Features) != 1 {
		t.Fatalf("GetFAIReport = %+v, err=%v", got, err)
	}
}

func TestFAIMultiFeatureBossWebPocketAndSurfaceZ(t *testing.T) {
	ctx := context.Background()

	t.Run("boss_width and surface_z pass", func(t *testing.T) {
		c := machine(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 1.0,
				Box: &simulator.ProbeBox{
					Min: [2]float64{-115.0, -90.0},
					Max: [2]float64{-85.0, -70.0}, // 30 x 20 mm boss, top at -30.0
					Top: -30.0,
				},
			},
		})
		c.sim.SetPosition([3]float64{-99.0, -80.5, -22.0})

		rep, err := c.RunFAIPlan(ctx, FAIPlan{
			Name: "Boss + Top Z FAI",
			Features: []FAIFeatureSpec{
				{
					ID:               "boss-x",
					Name:             "Boss Width X",
					Kind:             "boss_width",
					NominalMM:        30.0,
					TolerancePlusMM:  0.05,
					ToleranceMinusMM: 0.05,
					ProbeSpec: GeneralProbeSpec{
						ExpectedWidthMM:  30.0,
						ExpectedLengthMM: 20.0,
						BallDiameterMM:   2.0,
						ProbeDepthMM:     4.0,
						ClearanceMM:      5.0,
						SearchDistanceMM: 15.0,
					},
				},
				{
					ID:               "top-z",
					Name:             "Top Datum Z",
					Kind:             "surface_z",
					NominalMM:        -30.0,
					TolerancePlusMM:  0.05,
					ToleranceMinusMM: 0.05,
					ProbeSpec: GeneralProbeSpec{
						SearchDistanceMM: 15.0,
						ClearanceMM:      5.0,
					},
				},
			},
		}, true)
		if err != nil {
			t.Fatalf("RunFAIPlan failed: %v", err)
		}
		if !rep.Passed || rep.PassCount != 2 || rep.FailCount != 0 {
			t.Fatalf("expected both features to pass, got %+v", rep)
		}
		if rep.Features[1].SuggestedRadialCompMM != 0 {
			t.Fatalf("surface_z should have 0 radial comp, got %.4f", rep.Features[1].SuggestedRadialCompMM)
		}
	})

	t.Run("pocket_width and web_width", func(t *testing.T) {
		c := machine(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 1.0,
				Pocket: &simulator.ProbePocket{
					Min:  [2]float64{-90.0, -70.0},
					Max:  [2]float64{-70.0, -30.0}, // 20 mm X pocket
					TopZ: -15.0,
				},
			},
		})
		c.sim.SetPosition([3]float64{-79.0, -50.0, -22.0})

		rep, err := c.RunFAIPlan(ctx, FAIPlan{
			Name: "Pocket X FAI",
			Features: []FAIFeatureSpec{
				{
					ID:               "slot-x",
					Name:             "Keyway Slot Width",
					Kind:             "pocket_width",
					NominalMM:        20.04, // measured 20.00 -> dev -0.04, radial comp -0.02
					TolerancePlusMM:  0.05,
					ToleranceMinusMM: 0.05,
					ProbeSpec: GeneralProbeSpec{
						Axis:             "X",
						BallDiameterMM:   2.0,
						SearchDistanceMM: 15.0,
						ClearanceMM:      5.0,
					},
				},
			},
		}, true)
		if err != nil {
			t.Fatalf("RunFAIPlan(pocket) failed: %v", err)
		}
		if !rep.Passed || math.Abs(rep.Features[0].SuggestedRadialCompMM-(-0.02)) > 0.005 {
			t.Fatalf("unexpected pocket FAI result: %+v", rep.Features[0])
		}

		// Web width on Y
		cWeb := machine(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 1.0,
				Box: &simulator.ProbeBox{
					Min: [2]float64{-120.0, -95.0},
					Max: [2]float64{-80.0, -75.0}, // 20 mm Y web
					Top: -30.0,
				},
			},
		})
		cWeb.sim.SetPosition([3]float64{-100.0, -84.0, -22.0})

		repWeb, err := cWeb.RunFAIPlan(ctx, FAIPlan{
			Name: "Web Y FAI",
			Features: []FAIFeatureSpec{
				{
					ID:               "web-y",
					Name:             "Center Rib Thickness",
					Kind:             "web_width",
					NominalMM:        20.0,
					TolerancePlusMM:  0.05,
					ToleranceMinusMM: 0.05,
					ProbeSpec: GeneralProbeSpec{
						Axis:             "Y",
						BallDiameterMM:   2.0,
						ProbeDepthMM:     4.0,
						ClearanceMM:      5.0,
						SearchDistanceMM: 15.0,
					},
				},
			},
		}, true)
		if err != nil {
			t.Fatalf("RunFAIPlan(web) failed: %v", err)
		}
		if !repWeb.Passed || math.Abs(repWeb.Features[0].MeasuredMM-20.0) > 0.01 {
			t.Fatalf("unexpected web FAI result: %+v", repWeb.Features[0])
		}
	})
}

func TestFAIHaltBetweenFeaturesValidationAndAuth(t *testing.T) {
	ctx := context.Background()

	// Halt during a 2-feature plan must abort before feature 2 completes.
	surface := -25.0
	c := machine(t, simulator.Faults{
		ToolNumber:   intPtr(999990),
		ToolOffset:   floatPtr(0),
		ProbeDelay:   150 * time.Millisecond,
		MotionDelay:  20 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{SurfaceZ: &surface},
	})
	c.sim.SetPosition([3]float64{-50, -50, -15})

	go func() {
		time.Sleep(60 * time.Millisecond)
		_, _ = c.Control(context.Background(), "halt")
	}()

	rep, err := c.RunFAIPlan(ctx, FAIPlan{
		Name: "Halted Plan",
		Features: []FAIFeatureSpec{
			{
				ID:               "z1",
				Name:             "Surface Z 1",
				Kind:             "surface_z",
				NominalMM:        -25.0,
				TolerancePlusMM:  0.05,
				ToleranceMinusMM: 0.05,
				ProbeSpec:        GeneralProbeSpec{SearchDistanceMM: 15.0, ClearanceMM: 5.0},
			},
			{
				ID:               "z2",
				Name:             "Surface Z 2",
				Kind:             "surface_z",
				NominalMM:        -25.0,
				TolerancePlusMM:  0.05,
				ToleranceMinusMM: 0.05,
				ProbeSpec:        GeneralProbeSpec{SearchDistanceMM: 15.0, ClearanceMM: 5.0},
			},
		},
	}, true)
	if !errors.Is(err, ErrHalted) {
		t.Fatalf("expected ErrHalted, got err=%v rep=%+v", err, rep)
	}
	if rep.Passed || len(rep.Features) > 1 {
		t.Fatalf("halted FAI should stop before feature 2, got %+v", rep)
	}

	// Validation & authorization checks.
	if _, err := c.RunFAIPlan(ctx, FAIPlan{Name: "Unconfirmed"}, false); err == nil {
		t.Fatal("expected unconfirmed FAI plan to fail")
	}
	if _, err := c.RunFAIPlan(ctx, FAIPlan{Name: "Empty"}, true); err == nil {
		t.Fatal("expected empty feature list to fail")
	}
	if _, err := c.RunFAIPlan(ctx, FAIPlan{
		Name: "Negative Tol",
		Features: []FAIFeatureSpec{
			{Name: "Z", Kind: "surface_z", NominalMM: 0, TolerancePlusMM: -0.1},
		},
	}, true); err == nil {
		t.Fatal("expected negative tolerance to fail")
	}
	if _, err := c.GetFAIReport("nonexistent"); !errors.Is(err, ErrFAIReportNotFound) {
		t.Fatalf("expected ErrFAIReportNotFound, got %v", err)
	}

	// ReadOnly capability rejected.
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
	if _, err := cRO.RunFAIPlan(ctx, FAIPlan{
		Name:     "RO",
		Features: []FAIFeatureSpec{{Name: "Z", Kind: "surface_z", NominalMM: 0}},
	}, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden under ReadOnly, got %v", err)
	}
}

func TestStagedFAIPlansCRUDAndVirtualFAICarryover(t *testing.T) {
	ctx := context.Background()
	surfaceZ := -20.0
	c, _ := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfaceZ,
		},
	})

	predDev := 0.004
	predYield := 99.6
	overallYield := 99.4
	saved, err := c.SaveFAIPlan(FAIPlan{
		ID:              "plan-option3-002",
		Name:            "Option 3 Workstop FAI",
		PartNumber:      "CNCDECK-002",
		SetupSheetID:    "option3-smw20-workstop-002",
		Source:          "solidcraft",
		Notes:           "Derived from SolidCraft STEP + CamCraft Op 2",
		VirtualYieldPct: &overallYield,
		Features: []FAIFeatureSpec{
			{
				ID:                   "top-z",
				Name:                 "Top Mirror Deck Z",
				Kind:                 "surface_z",
				NominalMM:            -20.0,
				TolerancePlusMM:      0.5,
				ToleranceMinusMM:     0.5,
				Source:               "solidcraft",
				PredictedDeviationMM: &predDev,
				PredictedYieldPct:    &predYield,
				ProbeSpec:            GeneralProbeSpec{Routine: "z_surface", WCS: "G54", FeedMMMin: 60},
			},
		},
	})
	if err != nil {
		t.Fatalf("SaveFAIPlan: %v", err)
	}
	if saved.ID != "plan-option3-002" || saved.Source != "solidcraft" || saved.VirtualYieldPct == nil || *saved.VirtualYieldPct != 99.4 {
		t.Fatalf("unexpected saved plan: %+v", saved)
	}

	list, err := c.ListFAIPlans()
	if err != nil || len(list) != 1 || list[0].ID != "plan-option3-002" {
		t.Fatalf("ListFAIPlans = %+v err=%v", list, err)
	}
	got, err := c.GetFAIPlan("plan-option3-002")
	if err != nil || got.Name != "Option 3 Workstop FAI" {
		t.Fatalf("GetFAIPlan = %+v err=%v", got, err)
	}
	if _, err := c.GetFAIPlan("missing"); !errors.Is(err, ErrFAIPlanNotFound) {
		t.Fatalf("expected ErrFAIPlanNotFound, got %v", err)
	}

	// Execute saved plan and verify Virtual FAI prediction carries onto report feature.
	rep, err := c.RunSavedFAIPlan(ctx, "plan-option3-002", true)
	if err != nil {
		t.Fatalf("RunSavedFAIPlan: %v", err)
	}
	if len(rep.Features) != 1 || rep.Features[0].PredictedDeviationMM == nil || *rep.Features[0].PredictedDeviationMM != predDev {
		t.Fatalf("expected PredictedDeviationMM carried onto FAIReport feature, got %+v", rep.Features)
	}

	if err := c.DeleteFAIPlan("plan-option3-002"); err != nil {
		t.Fatalf("DeleteFAIPlan: %v", err)
	}
	if err := c.DeleteFAIPlan("plan-option3-002"); !errors.Is(err, ErrFAIPlanNotFound) {
		t.Fatalf("expected ErrFAIPlanNotFound on second delete, got %v", err)
	}
}

func TestFAISurfaceZWithNonZeroWCSOriginAndTLO(t *testing.T) {
	ctx := context.Background()
	// Reproduce real Op 2 G55 FAI: establish G55 Z origin = -42.172 using T999990 TLO = -48.418
	// on surface Z = -90.623 with PlateThicknessMM = 0.033 (sets G55 Z0 at -90.656 - TLO = -42.238),
	// then probe the same surface in FAI -> WCS Z must read +0.033 mm (not raw machine Z -90.623!).
	surfaceZ := -90.623
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-48.418),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfaceZ,
		},
	})
	sim.SetPosition([3]float64{-132.474, -97.214, -85.0})
	rev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G55",
		SetOrigin:        true,
		PlateThicknessMM: 0.033,
		SearchDistanceMM: 12.0,
		ClearanceMM:      4.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe(G55 datum): %v", err)
	}
	if _, err := c.RunGeneralProbe(ctx, rev.ID, true); err != nil {
		t.Fatalf("RunGeneralProbe(G55 datum): %v", err)
	}

	rep, err := c.RunFAIPlan(ctx, FAIPlan{
		Name: "G55 Surface Z Datum Check",
		Features: []FAIFeatureSpec{
			{
				ID:               "tower-z",
				Name:             "Tower Deck Z",
				Kind:             "surface_z",
				NominalMM:        0.0,
				TolerancePlusMM:  0.08,
				ToleranceMinusMM: 0.08,
				ProbeSpec: GeneralProbeSpec{
					WCS:              "G55",
					SearchDistanceMM: 12.0,
					ClearanceMM:      4.0,
				},
			},
		},
	}, true)
	if err != nil {
		t.Fatalf("RunFAIPlan failed: %v", err)
	}
	if !rep.Passed || len(rep.Features) != 1 {
		t.Fatalf("expected passing G55 surface_z report, got %+v", rep)
	}
	if math.Abs(rep.Features[0].MeasuredMM-0.033) > 0.005 {
		t.Fatalf("MeasuredMM = %.4f, want +0.0330 (WCS Z, not raw machine Z)", rep.Features[0].MeasuredMM)
	}
}
