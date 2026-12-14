package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"cncdeck/protocol"
	"cncdeck/simulator"
)

func intPtr(v int) *int          { return &v }
func floatPtr(v float64) *float64 { return &v }

func openMachiningController(t *testing.T, f simulator.Faults) (*Controller, *simulator.Server) {
	t.Helper()
	f.Version = "2.2.0c"
	sim, err := simulator.Start(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sim.Close)
	c, err := Open(context.Background(), Config{
		Target:                 sim.Address(),
		Protocol:               "framed",
		Capability:             Machining,
		ExpectedModel:          "CA1, 2, 0, 0",
		ExpectedFirmware:       "2.2.0c",
		ConfigurationDirectory: t.TempDir(),
		Timeout:                2 * time.Second,
		PollInterval:           time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, sim
}

func TestGeneralProbeZSurfaceTouchplateAnd3DProbe(t *testing.T) {
	ctx := context.Background()

	t.Run("wired touchplate T0 with plate thickness into G55", func(t *testing.T) {
		surface := -25.0
		c := machine(t, simulator.Faults{
			ToolNumber: intPtr(0),
			ToolOffset: floatPtr(0),
			ProbeDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				SurfaceZ: &surface,
			},
		})
		c.sim.SetPosition([3]float64{-50, -40, -15})

		review, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
			Routine:          "z_surface",
			WCS:              "G55",
			SetOrigin:        true,
			PlateThicknessMM: 12.5,
			SearchDistanceMM: 20,
			ClearanceMM:      5,
			FeedMMMin:        60,
		})
		if err != nil {
			t.Fatal(err)
		}
		if review.ID == "" || review.ActiveTool != 0 || len(review.Waypoints) < 2 {
			t.Fatalf("unexpected review: %+v", review)
		}

		rec, err := c.RunGeneralProbe(ctx, review.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Kind != "general-probe" || rec.State != "completed" {
			t.Fatalf("unexpected record: %+v", rec)
		}
		var res GeneralProbeResult
		if err := json.Unmarshal(rec.Result, &res); err != nil {
			t.Fatal(err)
		}
		wantSurface := -37.5 // -25.0 contact - 12.5 plate
		if res.SurfaceZ == nil || math.Abs(*res.SurfaceZ-wantSurface) > 0.01 {
			t.Fatalf("SurfaceZ = %v, want %.3f", res.SurfaceZ, wantSurface)
		}
		if res.WCS != "G55" || res.AppliedOrigin == nil || math.Abs(res.AppliedOrigin[2]-wantSurface) > 0.01 {
			t.Fatalf("AppliedOrigin = %v (WCS=%s), want Z=%.3f", res.AppliedOrigin, res.WCS, wantSurface)
		}

		// Verify SQLite persistence and live $# readback.
		stored, err := c.Record(rec.ID)
		if err != nil || stored.State != "completed" {
			t.Fatalf("stored record: %+v err=%v", stored, err)
		}
		tools, err := c.InspectTools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if tools.CoordinateSystem != "G55" || math.Abs(tools.Offsets["G55"][2]-wantSurface) > 0.01 {
			t.Fatalf("live WCS mismatch: active=%s G55=%v", tools.CoordinateSystem, tools.Offsets["G55"])
		}
	})

	t.Run("3D probe T999990 with TLO into G54", func(t *testing.T) {
		surface := -30.0
		tlo := -20.5
		c, sim := openMachiningController(t, simulator.Faults{
			ToolNumber: intPtr(999990),
			ToolOffset: floatPtr(tlo),
			ProbeDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				SurfaceZ: &surface,
			},
		})
		sim.SetPosition([3]float64{-60, -60, -20})

		review, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
			Routine:   "z_surface",
			WCS:       "G54",
			SetOrigin: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := c.RunGeneralProbe(ctx, review.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		var res GeneralProbeResult
		if err := json.Unmarshal(rec.Result, &res); err != nil {
			t.Fatal(err)
		}
		wantOriginZ := surface - tlo // -30.0 - (-20.5) = -9.5
		if res.AppliedOrigin == nil || math.Abs(res.AppliedOrigin[2]-wantOriginZ) > 0.01 {
			t.Fatalf("AppliedOrigin Z = %v, want %.3f", res.AppliedOrigin, wantOriginZ)
		}
	})
}

func TestGeneralProbeXYCorner(t *testing.T) {
	ctx := context.Background()
	box := &simulator.ProbeBox{
		Min: [2]float64{-120, -100},
		Max: [2]float64{-60, -50},
		Top: -30.0,
	}

	cases := []struct {
		corner string
		start  [3]float64
		wantXY [2]float64
		wcs    string
	}{
		{"front_left", [3]float64{-115, -95, -22}, [2]float64{-120, -100}, "G54"},
		{"back_right", [3]float64{-65, -55, -22}, [2]float64{-60, -50}, "G56"},
	}

	for _, tc := range cases {
		t.Run(tc.corner, func(t *testing.T) {
			c := machine(t, simulator.Faults{
				ToolNumber:  intPtr(999990),
				ToolOffset:  floatPtr(0),
				ProbeDelay:  5 * time.Millisecond,
				MotionDelay: 5 * time.Millisecond,
				ProbeTargets: &simulator.ProbeTargets{
					BallRadius: 1.0,
					Box:        box,
				},
			})
			c.sim.SetPosition(tc.start)

			review, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
				Routine:          "xy_corner",
				Corner:           tc.corner,
				WCS:              tc.wcs,
				SetOrigin:        true,
				BallDiameterMM:   2.0,
				ProbeDepthMM:     4.0,
				ClearanceMM:      5.0,
				SearchDistanceMM: 15.0,
			})
			if err != nil {
				t.Fatal(err)
			}
			rec, err := c.RunGeneralProbe(ctx, review.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			var res GeneralProbeResult
			if err := json.Unmarshal(rec.Result, &res); err != nil {
				t.Fatal(err)
			}
			if res.CornerXY == nil || math.Abs(res.CornerXY[0]-tc.wantXY[0]) > 0.02 || math.Abs(res.CornerXY[1]-tc.wantXY[1]) > 0.02 {
				t.Fatalf("CornerXY = %v, want %v", res.CornerXY, tc.wantXY)
			}
			if res.SurfaceZ == nil || math.Abs(*res.SurfaceZ-box.Top) > 0.02 {
				t.Fatalf("SurfaceZ = %v, want %.3f", res.SurfaceZ, box.Top)
			}
			if res.AppliedOrigin == nil || math.Abs(res.AppliedOrigin[0]-tc.wantXY[0]) > 0.02 || math.Abs(res.AppliedOrigin[1]-tc.wantXY[1]) > 0.02 || math.Abs(res.AppliedOrigin[2]-box.Top) > 0.02 {
				t.Fatalf("AppliedOrigin = %v, want (%v, %.3f)", res.AppliedOrigin, tc.wantXY, box.Top)
			}
		})
	}
}

func TestGeneralProbeBoreCenter(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Bore: &simulator.ProbeBore{
				Center: [2]float64{-80.0, -60.0},
				Radius: 10.0,
				TopZ:   -20.0,
			},
		},
	})
	// Start deliberately off-center inside the bore.
	c.sim.SetPosition([3]float64{-77.5, -58.5, -26.0})

	review, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:            "bore_center",
		WCS:                "G57",
		SetOrigin:          true,
		ExpectedDiameterMM: 20.0,
		BallDiameterMM:     2.0,
		SearchDistanceMM:   15.0,
		ClearanceMM:        5.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := c.RunGeneralProbe(ctx, review.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	var res GeneralProbeResult
	if err := json.Unmarshal(rec.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.CenterXY == nil || math.Abs(res.CenterXY[0]-(-80.0)) > 0.02 || math.Abs(res.CenterXY[1]-(-60.0)) > 0.02 {
		t.Fatalf("CenterXY = %v, want [-80 -60]", res.CenterXY)
	}
	if res.DiameterMM == nil || math.Abs(*res.DiameterMM-20.0) > 0.02 {
		t.Fatalf("DiameterMM = %v, want 20.0", res.DiameterMM)
	}
	if res.WCS != "G57" || res.AppliedOrigin == nil || math.Abs(res.AppliedOrigin[0]-(-80.0)) > 0.02 || math.Abs(res.AppliedOrigin[1]-(-60.0)) > 0.02 {
		t.Fatalf("AppliedOrigin = %v (WCS=%s)", res.AppliedOrigin, res.WCS)
	}
}

func TestGeneralProbeBossCenter(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box: &simulator.ProbeBox{
				Min: [2]float64{-115.0, -90.0},
				Max: [2]float64{-85.0, -70.0},
				Top: -30.0,
			},
		},
	})
	// Start slightly off-center above the 30x20 boss (true center -100, -80).
	c.sim.SetPosition([3]float64{-98.5, -81.5, -22.0})

	review, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "boss_center",
		WCS:              "G58",
		SetOrigin:        true,
		ExpectedWidthMM:  30.0,
		ExpectedLengthMM: 20.0,
		BallDiameterMM:   2.0,
		ProbeDepthMM:     4.0,
		ClearanceMM:      5.0,
		SearchDistanceMM: 15.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := c.RunGeneralProbe(ctx, review.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	var res GeneralProbeResult
	if err := json.Unmarshal(rec.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.CenterXY == nil || math.Abs(res.CenterXY[0]-(-100.0)) > 0.02 || math.Abs(res.CenterXY[1]-(-80.0)) > 0.02 {
		t.Fatalf("CenterXY = %v, want [-100 -80]", res.CenterXY)
	}
	if res.WidthMM == nil || math.Abs(*res.WidthMM-30.0) > 0.02 || res.LengthMM == nil || math.Abs(*res.LengthMM-20.0) > 0.02 {
		t.Fatalf("Width=%v Length=%v, want 30x20", res.WidthMM, res.LengthMM)
	}
	if res.WCS != "G58" || res.AppliedOrigin == nil || math.Abs(res.AppliedOrigin[0]-(-100.0)) > 0.02 || math.Abs(res.AppliedOrigin[1]-(-80.0)) > 0.02 || math.Abs(res.AppliedOrigin[2]-(-30.0)) > 0.02 {
		t.Fatalf("AppliedOrigin = %v (WCS=%s), want [-100 -80 -30]", res.AppliedOrigin, res.WCS)
	}
}

func TestGeneralProbeWebAndPocket(t *testing.T) {
	ctx := context.Background()

	t.Run("pocket along X", func(t *testing.T) {
		c := machine(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 1.0,
				Pocket: &simulator.ProbePocket{
					Min:  [2]float64{-90.0, -70.0},
					Max:  [2]float64{-70.0, -30.0},
					TopZ: -15.0,
				},
			},
		})
		c.sim.SetPosition([3]float64{-78.0, -50.0, -22.0})

		review, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
			Routine:            "web_pocket",
			Axis:               "X",
			Feature:            "pocket",
			WCS:                "G59",
			SetOrigin:          true,
			ExpectedDiameterMM: 20.0,
			BallDiameterMM:     2.0,
			SearchDistanceMM:   15.0,
			ClearanceMM:        5.0,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := c.RunGeneralProbe(ctx, review.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		var res GeneralProbeResult
		if err := json.Unmarshal(rec.Result, &res); err != nil {
			t.Fatal(err)
		}
		if res.CenterAxis == nil || math.Abs(*res.CenterAxis-(-80.0)) > 0.02 {
			t.Fatalf("CenterAxis = %v, want -80", res.CenterAxis)
		}
		if res.SpanMM == nil || math.Abs(*res.SpanMM-20.0) > 0.02 {
			t.Fatalf("SpanMM = %v, want 20", res.SpanMM)
		}
		if res.AppliedOrigin == nil || math.Abs(res.AppliedOrigin[0]-(-80.0)) > 0.02 {
			t.Fatalf("AppliedOrigin = %v, want X=-80", res.AppliedOrigin)
		}
	})

	t.Run("web along Y", func(t *testing.T) {
		c := machine(t, simulator.Faults{
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{
				BallRadius: 1.0,
				Box: &simulator.ProbeBox{
					Min: [2]float64{-120.0, -95.0},
					Max: [2]float64{-80.0, -75.0},
					Top: -30.0,
				},
			},
		})
		c.sim.SetPosition([3]float64{-100.0, -84.0, -22.0})

		review, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
			Routine:            "web_pocket",
			Axis:               "Y",
			Feature:            "web",
			WCS:                "G54",
			SetOrigin:          true,
			ExpectedDiameterMM: 20.0,
			BallDiameterMM:     2.0,
			ProbeDepthMM:       4.0,
			ClearanceMM:        5.0,
			SearchDistanceMM:   15.0,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := c.RunGeneralProbe(ctx, review.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		var res GeneralProbeResult
		if err := json.Unmarshal(rec.Result, &res); err != nil {
			t.Fatal(err)
		}
		if res.CenterAxis == nil || math.Abs(*res.CenterAxis-(-85.0)) > 0.02 {
			t.Fatalf("CenterAxis = %v, want -85", res.CenterAxis)
		}
		if res.SpanMM == nil || math.Abs(*res.SpanMM-20.0) > 0.02 {
			t.Fatalf("SpanMM = %v, want 20", res.SpanMM)
		}
		if res.AppliedOrigin == nil || math.Abs(res.AppliedOrigin[1]-(-85.0)) > 0.02 {
			t.Fatalf("AppliedOrigin = %v, want Y=-85", res.AppliedOrigin)
		}
	})
}

func TestGeneralProbeValidationLimitsAndAuthorization(t *testing.T) {
	ctx := context.Background()

	// Capability restrictions: ReadOnly, Storage, FirmwareMaintenance, JawIndication are forbidden.
	for _, cap := range []Capability{ReadOnly, Storage, FirmwareMaintenance, JawIndication} {
		t.Run("forbidden_"+string(cap), func(t *testing.T) {
			f := simulator.Faults{ToolNumber: intPtr(999990)}
			if cap == JawIndication {
				f.Version = "2.2.0c"
			}
			sim, err := simulator.Start(f)
			if err != nil {
				t.Fatal(err)
			}
			defer sim.Close()
			cfg := Config{Target: sim.Address(), Capability: cap, Timeout: time.Second, PollInterval: time.Hour}
			if cap == JawIndication {
				cfg.Protocol = "framed"
				cfg.ExpectedModel = "CA1, 2, 0, 0"
				cfg.ExpectedFirmware = "2.2.0c"
			}
			c, err := Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{Routine: "z_surface"}); !errors.Is(err, ErrForbidden) {
				t.Fatalf("ReviewGeneralProbe under %s: got %v, want ErrForbidden", cap, err)
			}
			if _, err := c.RunGeneralProbe(ctx, "id", true); !errors.Is(err, ErrForbidden) {
				t.Fatalf("RunGeneralProbe under %s: got %v, want ErrForbidden", cap, err)
			}
		})
	}

	// Wrong tool rejected.
	c := machine(t, simulator.Faults{ToolNumber: intPtr(1)})
	if _, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{Routine: "z_surface"}); err == nil {
		t.Fatal("expected error when active tool is T1 for z_surface")
	}

	// T0 rejected for non-z_surface routines.
	c.sim.SetFaults(simulator.Faults{ToolNumber: intPtr(0)})
	if _, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{Routine: "bore_center", ExpectedDiameterMM: 20}); err == nil {
		t.Fatal("expected error when active tool is T0 for bore_center")
	}

	// Travel limits checked when profile exists.
	cProf := setupMachine(t, "framed", simulator.Faults{ToolNumber: intPtr(999990)})
	setupProfile(t, cProf)
	// Default simulator x_min is -300; place near -295 and probe -X by 15 mm -> exceeds -300.
	cProf.sim.SetPosition([3]float64{-295, -50, -20})
	if _, err := cProf.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:            "bore_center",
		ExpectedDiameterMM: 20,
		SearchDistanceMM:   15,
	}); err == nil || !strings.Contains(err.Error(), "travel limit") {
		t.Fatalf("expected travel limit error, got %v", err)
	}

	// Unconfirmed or moved position between review and run rejected.
	surface := -25.0
	cMove := machine(t, simulator.Faults{
		ToolNumber:   intPtr(999990),
		ProbeDelay:   5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{SurfaceZ: &surface},
	})
	cMove.sim.SetPosition([3]float64{-50, -50, -15})
	rev, err := cMove.ReviewGeneralProbe(ctx, GeneralProbeSpec{Routine: "z_surface"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cMove.RunGeneralProbe(ctx, rev.ID, false); err == nil {
		t.Fatal("expected unconfirmed RunGeneralProbe to fail")
	}
	// Move machine after review; RunGeneralProbe must reject.
	cMove.sim.SetPosition([3]float64{-55, -50, -15})
	if _, err := cMove.RunGeneralProbe(ctx, rev.ID, true); err == nil {
		t.Fatal("expected RunGeneralProbe to reject moved position")
	}
}

func TestBossCenterResolvedPlateAndWorkspaceOrigin(t *testing.T) {
	if axes := generalProbeAxes(GeneralProbeSpec{Routine: "boss_center"}); axes != [3]bool{true, true, true} {
		t.Fatalf("boss_center axes = %v, want [true true true]", axes)
	}
	if axes := generalProbeAxes(GeneralProbeSpec{Routine: "surface_map_max_z"}); axes != [3]bool{false, false, true} {
		t.Fatalf("surface_map_max_z axes = %v, want [false false true]", axes)
	}

	ctx := context.Background()
	c := setupMachine(t, "framed", simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(48.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box: &simulator.ProbeBox{
				Min: [2]float64{-168.0, -133.0},
				Max: [2]float64{-104.0, -56.5},
				Top: -33.0,
			},
		},
	})
	setupProfile(t, c)
	pt, ok := c.ResolvedPlateTransform()
	if !ok {
		t.Fatal("ResolvedPlateTransform returned ok=false with valid profile and mounted vise")
	}
	if pt.Pose.Yaw != 0 {
		t.Fatalf("ResolvedPlateTransform yaw = %.3f, want 0", pt.Pose.Yaw)
	}

	// Probe boss_center and verify ProbedOrigins and WorkspaceForSimulation resolve to top-center in plate frame.
	c.sim.SetPosition([3]float64{-136.0, -95.0, -25.0})
	rev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "boss_center",
		WCS:              "G54",
		SetOrigin:        true,
		ExpectedWidthMM:  64.0,
		ExpectedLengthMM: 76.5,
		BallDiameterMM:   2.0,
		ProbeDepthMM:     4.0,
		ClearanceMM:      5.0,
		SearchDistanceMM: 15.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe boss_center: %v", err)
	}
	if _, err := c.RunGeneralProbe(ctx, rev.ID, true); err != nil {
		t.Fatalf("RunGeneralProbe boss_center: %v", err)
	}

	origins, err := c.ProbedOrigins()
	if err != nil {
		t.Fatalf("ProbedOrigins: %v", err)
	}
	po, ok := origins["G54"]
	if !ok || !po.CurrentSession {
		t.Fatalf("expected current-session G54 probed origin, got %+v", origins)
	}
	if po.ProbedAxes != [3]bool{true, true, true} {
		t.Fatalf("G54 ProbedAxes = %v, want [true true true]", po.ProbedAxes)
	}
	wantOriginZ := -33.0 - 48.0
	if math.Abs(po.Origin[2]-wantOriginZ) > 0.05 {
		t.Fatalf("G54 Origin Z = %.4f, want %.4f", po.Origin[2], wantOriginZ)
	}

	simSetup, err := c.WorkspaceForSimulation()
	if err != nil {
		t.Fatalf("WorkspaceForSimulation: %v", err)
	}
	wantPlate := pt.Pose.Inverse([3]float64{-136.0, -94.75, -33.0})
	for i := 0; i < 3; i++ {
		if math.Abs(simSetup.WorkOrigin.Position[i]-wantPlate[i]) > 0.25 {
			t.Fatalf("WorkspaceForSimulation WorkOrigin[%d] = %.3f, want %.3f", i, simSetup.WorkOrigin.Position[i], wantPlate[i])
		}
	}

	// Simulate a daemon restart while the live machine stays powered on with the same G54.
	c.machiningSession = newID()
	originsAfterRestart, err := c.ProbedOrigins()
	if err != nil {
		t.Fatalf("ProbedOrigins after restart: %v", err)
	}
	if !originsAfterRestart["G54"].CurrentSession {
		t.Fatalf("expected G54 CurrentSession=true after restart while live machine holds matching offset, got %+v", originsAfterRestart["G54"])
	}
}

func TestProbeTravelZUpperZeroFallbackAndNonG54RotatedLiveMatch(t *testing.T) {
	// P1-5: When profile has negative Minimum and nil Maximum (real Carvera Air config.txt),
	// checkTravelPoints must enforce upper = 0.0 and reject Z > 0 retracts.
	zMin := -121.0
	xMin := -302.0
	yMin := -212.0
	profile := &MachineProfile{
		Axes: map[string]AxisLimits{
			"X": {Minimum: &xMin, Maximum: nil},
			"Y": {Minimum: &yMin, Maximum: nil},
			"Z": {Minimum: &zMin, Maximum: nil},
		},
	}
	if err := checkTravelPoints(profile, []ProbeWaypoint{
		{Label: "retract clearance Z", Position: [3]float64{-100, -100, 2.5}},
	}); err == nil || !strings.Contains(err.Error(), "Z maximum travel limit") {
		t.Fatalf("expected Z > 0 retract to fail with nil Maximum and negative Minimum, got %v", err)
	}
	if err := checkTravelPoints(profile, []ProbeWaypoint{
		{Label: "safe retract Z", Position: [3]float64{-100, -100, -1.0}},
	}); err != nil {
		t.Fatalf("expected Z = -1.0 to pass, got %v", err)
	}

	// P1-6a: Non-G54 active WCS (G55) after daemon restart when ActiveWCS() is empty.
	ctx := context.Background()
	surface := -30.0
	c := setupMachine(t, "framed", simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(40.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surface,
		},
	})
	setupProfile(t, c)
	c.sim.SetPosition([3]float64{-120.0, -80.0, -20.0})
	revG55, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G55",
		SetOrigin:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe G55: %v", err)
	}
	if _, err := c.RunGeneralProbe(ctx, revG55.ID, true); err != nil {
		t.Fatalf("RunGeneralProbe G55: %v", err)
	}

	// Simulate daemon restart: new machiningSession and empty lastWCS (ActiveWCS() == "").
	c.machiningSession = newID()
	c.mu.Lock()
	c.lastWCS = ""
	c.mu.Unlock()
	origins, err := c.ProbedOrigins()
	if err != nil {
		t.Fatalf("ProbedOrigins after restart on G55: %v", err)
	}
	if !origins["G55"].CurrentSession {
		t.Fatalf("expected G55 CurrentSession=true after restart when ActiveWCS() is empty, got %+v", origins)
	}

	// P1-6b: liveOriginFromReport applies WCS rotation R (rotZ(R) * WPos + Origin = MPos).
	wantOrigin := [3]float64{-140.0, -90.0, -70.0}
	tlo := 40.0
	rotDeg := 2.5
	rad := rotDeg * math.Pi / 180.0
	wpos := []float64{50.0, 30.0, 10.0}
	mpos := []float64{
		wantOrigin[0] + math.Cos(rad)*wpos[0] - math.Sin(rad)*wpos[1],
		wantOrigin[1] + math.Sin(rad)*wpos[0] + math.Cos(rad)*wpos[1],
		wantOrigin[2] + wpos[2] + tlo,
	}
	report := &protocol.Report{
		State:   "Idle",
		Machine: mpos,
		Work:    wpos,
		Tool:    []float64{999990, tlo, -1},
		Fields:  map[string]string{"R": "2.5000"},
	}
	gotOrigin, ok := liveOriginFromReport(report, true)
	if !ok {
		t.Fatal("liveOriginFromReport returned ok=false")
	}
	for i := 0; i < 3; i++ {
		if math.Abs(gotOrigin[i]-wantOrigin[i]) > 1e-6 {
			t.Fatalf("liveOriginFromReport[%d] = %.6f, want %.6f", i, gotOrigin[i], wantOrigin[i])
		}
	}
}

func TestGeneralProbeParkAfterCurrentSessionStaleAndPlainEnglishErrors(t *testing.T) {
	ctx := context.Background()

	// 1. Plain-English validation errors (no raw snake_case field identifiers).
	badSpecs := []GeneralProbeSpec{
		{Routine: "z_surface", ProbeDepthMM: 99},
		{Routine: "z_surface", ClearanceMM: 99},
		{Routine: "z_surface", SearchDistanceMM: 99},
		{Routine: "z_surface", FeedMMMin: 5},
		{Routine: "z_surface", BallDiameterMM: 20},
		{Routine: "z_surface", PlateThicknessMM: 99},
		{Routine: "bore_center", PlateThicknessMM: 5, ExpectedDiameterMM: 20},
		{Routine: "bore_center", ExpectedDiameterMM: 1},
		{Routine: "bore_center", ExpectedDiameterMM: 40, SearchDistanceMM: 5},
		{Routine: "boss_center", ExpectedWidthMM: 0, ExpectedLengthMM: 0},
		{Routine: "web_pocket", Axis: "X", Feature: "pocket", ExpectedDiameterMM: 1},
	}
	rawTokens := []string{"probe_depth_mm", "clearance_mm", "search_distance_mm", "feed_mm_min", "ball_diameter_mm", "plate_thickness_mm", "expected_diameter_mm"}
	for idx, sp := range badSpecs {
		_, err := normalizeGeneralProbeSpec(sp)
		if err == nil {
			t.Fatalf("case %d: expected validation error for %+v", idx, sp)
		}
		for _, tok := range rawTokens {
			if strings.Contains(err.Error(), tok) {
				t.Fatalf("case %d: validation error %q still exposes raw field name %q", idx, err.Error(), tok)
			}
		}
	}

	// 2. ParkAfter emits G53 G0 Z-2 at the end of RunGeneralProbe and adds park waypoint.
	surface := -30.0
	c := setupMachine(t, "framed", simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(40.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surface,
		},
	})
	setupProfile(t, c)
	c.sim.SetPosition([3]float64{-120.0, -80.0, -20.0})
	rev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		ParkAfter:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe ParkAfter: %v", err)
	}
	lastWP := rev.Waypoints[len(rev.Waypoints)-1]
	if lastWP.Label != "park clearance Z" || math.Abs(lastWP.Position[2]-(-2.0)) > 1e-6 {
		t.Fatalf("expected park clearance Z waypoint at Z=-2, got %+v", lastWP)
	}
	rec, err := c.RunGeneralProbe(ctx, rev.ID, true)
	if err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe ParkAfter: state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}
	if !strings.Contains(strings.Join(c.sim.Commands(), "\n"), "G53 G0 Z-2") {
		t.Fatalf("expected G53 G0 Z-2 park command, got %v", c.sim.Commands())
	}

	// 3. ProbedOrigins preserves CurrentSession=true across a transient stale status packet
	// when the connection is still up on the same generation/session.
	c.session.mu.Lock()
	c.session.last = time.Now().Add(-10 * time.Minute)
	c.session.mu.Unlock()
	if !c.session.snapshot().Stale {
		t.Fatal("expected test snapshot to be marked Stale")
	}
	originsStale, err := c.ProbedOrigins()
	if err != nil {
		t.Fatalf("ProbedOrigins during transient stale: %v", err)
	}
	if !originsStale["G54"].CurrentSession {
		t.Fatalf("expected G54 CurrentSession=true during transient stale packet, got %+v", originsStale["G54"])
	}

	// An actual disconnect/session mismatch clears CurrentSession.
	c.session.mu.Lock()
	savedConn := c.session.conn
	c.session.conn = nil
	c.session.mu.Unlock()
	originsDisc, err := c.ProbedOrigins()
	c.session.mu.Lock()
	c.session.conn = savedConn
	c.session.mu.Unlock()
	if err != nil {
		t.Fatalf("ProbedOrigins when disconnected: %v", err)
	}
	if originsDisc["G54"].CurrentSession {
		t.Fatalf("expected G54 CurrentSession=false when disconnected, got %+v", originsDisc["G54"])
	}
}
