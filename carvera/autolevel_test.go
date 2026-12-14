package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"cncdeck/gcode"
	"cncdeck/simulator"
)

func TestSurfaceMapSerpentineProbeAndWarp(t *testing.T) {
	ctx := context.Background()
	surface := -25.25
	tlo := -20.0
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(tlo),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			SurfaceZ: &surface,
		},
	})
	// Establish G54 origin at (-100, -80, -5.0) so work Z=0 corresponds to machine Z=-25.0 (-5 + -20 TLO).
	// Probed surface at machine Z=-25.25 -> work Z = -0.25 mm.
	sim.SetPosition([3]float64{-100, -80, -15})
	probeRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		SearchDistanceMM: 20,
		ClearanceMM:      5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RunGeneralProbe(ctx, probeRev.ID, true); err != nil {
		t.Fatal(err)
	}
	// Now G54 origin Z is -5.25 (so work Z=0 at machine Z=-25.25). Shift simulated surface slightly by +0.15 mm.
	shiftedSurface := -25.10
	sim.SetFaults(simulator.Faults{
		Version:     "2.2.0c",
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(tlo),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			SurfaceZ: &shiftedSurface,
		},
	})

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	rev, err := c.ReviewSurfaceMap(ctx, SurfaceMapSpec{
		WCS:            "G54",
		OriginX:        -100,
		OriginY:        -80,
		WidthX:         20,
		HeightY:        10,
		NX:             3,
		NY:             2,
		ClearanceZMM:   3.0,
		SearchDepthMM:  5.0,
		FeedMMMin:      60.0,
		ReferenceZMode: "zero",
	})
	if err != nil {
		t.Fatalf("ReviewSurfaceMap failed: %v", err)
	}
	if rev.ID == "" || rev.TotalPoints != 6 || rev.EstimatedDurationSec <= 0 {
		t.Fatalf("unexpected SurfaceMapReview: %+v", rev)
	}

	cmdCountBefore := len(sim.Commands())
	rec, err := c.RunSurfaceMap(ctx, rev.ID, true)
	if err != nil {
		t.Fatalf("RunSurfaceMap failed: %v", err)
	}
	if rec.Kind != "surface-map" || rec.State != "completed" {
		t.Fatalf("unexpected record: %+v", rec)
	}

	// Verify serpentine XY move order:
	// row 0 (Y=-80): X=-100 (already there), X=-90, X=-80
	// row 1 (Y=-70): X=-80, X=-90, X=-100
	cmds := sim.Commands()[cmdCountBefore:]
	var xyMoves []string
	var probeCount int
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd, "G53 G1 X") {
			xyMoves = append(xyMoves, cmd)
		}
		if strings.HasPrefix(cmd, "G38.2 Z") {
			probeCount++
		}
	}
	if probeCount != 6 {
		t.Fatalf("probeCount = %d, want 6", probeCount)
	}
	wantOrder := []string{
		"G53 G1 X-90.000 Y-80.000 F300",
		"G53 G1 X-80.000 Y-80.000 F300",
		"G53 G1 X-80.000 Y-70.000 F300",
		"G53 G1 X-90.000 Y-70.000 F300",
		"G53 G1 X-100.000 Y-70.000 F300",
	}
	if len(xyMoves) != len(wantOrder) {
		t.Fatalf("xyMoves = %v, want %v", xyMoves, wantOrder)
	}
	for i := range wantOrder {
		if xyMoves[i] != wantOrder[i] {
			t.Fatalf("serpentine move %d = %q, want %q", i, xyMoves[i], wantOrder[i])
		}
	}

	// Verify event published.
	gotEvent := false
	deadline := time.After(time.Second)
	for !gotEvent {
		select {
		case ev := <-events:
			if ev.Kind == "surface_map" {
				var g gcode.SurfaceGrid
				if err := json.Unmarshal(ev.Data, &g); err != nil {
					t.Fatalf("unmarshal surface_map event: %v", err)
				}
				if g.ID == rev.ID && g.NX == 3 && g.NY == 2 {
					gotEvent = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for surface_map event")
		}
	}

	// Verify SQLite persistence via ListSurfaceMaps and GetSurfaceMap.
	maps, err := c.ListSurfaceMaps()
	if err != nil || len(maps) != 1 || maps[0].ID != rev.ID {
		t.Fatalf("ListSurfaceMaps = %+v, err=%v", maps, err)
	}
	grid, err := c.GetSurfaceMap(rev.ID)
	if err != nil {
		t.Fatalf("GetSurfaceMap failed: %v", err)
	}
	if grid.ReferenceZ != 0 {
		t.Fatalf("ReferenceZ = %.4f, want 0", grid.ReferenceZ)
	}
	for row := 0; row < 2; row++ {
		for col := 0; col < 3; col++ {
			if math.Abs(grid.Z[row][col]-0.15) > 0.01 {
				t.Fatalf("grid.Z[%d][%d] = %.4f, want 0.1500", row, col, grid.Z[row][col])
			}
		}
	}

	// Verify WarpProgramWithSurfaceMap uses the stored map cleanly.
	prog := "G21 G90 G54\nG0 X-100 Y-80 Z5\nG1 Z-0.1 F100\nG1 X-90 Y-80 F200\nM30\n"
	warped, rep, err := c.WarpProgramWithSurfaceMap(rev.ID, []byte(prog), 2.5)
	if err != nil {
		t.Fatalf("WarpProgramWithSurfaceMap failed: %v", err)
	}
	if rep.SubdividedMoves != 1 || rep.WarpedPoints != 5 {
		t.Fatalf("unexpected warp report: %+v", rep)
	}
	if !strings.Contains(string(warped), "Z0.0500") {
		t.Fatalf("expected warped Z0.0500 (-0.1 + 0.15) in:\n%s", string(warped))
	}
}

func TestSurfaceMapValidationLimitsAndAuthorization(t *testing.T) {
	ctx := context.Background()

	// Capability restrictions.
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
			spec := SurfaceMapSpec{WCS: "G54", OriginX: -50, OriginY: -50, WidthX: 10, HeightY: 10, NX: 2, NY: 2}
			if _, err := c.ReviewSurfaceMap(ctx, spec); !errors.Is(err, ErrForbidden) {
				t.Fatalf("ReviewSurfaceMap under %s: got %v, want ErrForbidden", cap, err)
			}
			if _, err := c.RunSurfaceMap(ctx, "id", true); !errors.Is(err, ErrForbidden) {
				t.Fatalf("RunSurfaceMap under %s: got %v, want ErrForbidden", cap, err)
			}
		})
	}

	// Wrong tool rejected.
	c := machine(t, simulator.Faults{ToolNumber: intPtr(1)})
	if _, err := c.ReviewSurfaceMap(ctx, SurfaceMapSpec{OriginX: -50, OriginY: -50, WidthX: 10, HeightY: 10, NX: 2, NY: 2}); err == nil {
		t.Fatal("expected error for tool T1")
	}

	// Travel limits enforced when profile exists.
	cProf := setupMachine(t, "framed", simulator.Faults{ToolNumber: intPtr(999990)})
	setupProfile(t, cProf)
	cProf.sim.SetPosition([3]float64{-290, -50, -10})
	if _, err := cProf.ReviewSurfaceMap(ctx, SurfaceMapSpec{
		WCS:     "G54",
		OriginX: -310, // exceeds x_min -300
		OriginY: -50,
		WidthX:  20,
		HeightY: 10,
		NX:      2,
		NY:      2,
	}); err == nil || !strings.Contains(err.Error(), "travel limit") {
		t.Fatalf("expected travel limit error, got %v", err)
	}

	// Implicit upper=0.0 travel limit when soft_endstop.*_max is omitted and min < 0.
	cImplicit := setupMachine(t, "framed", simulator.Faults{
		ToolNumber: intPtr(999990),
		ConfigText: "soft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
	})
	setupProfile(t, cImplicit)
	cImplicit.sim.SetPosition([3]float64{-20, -20, -10})
	if _, err := cImplicit.ReviewSurfaceMap(ctx, SurfaceMapSpec{
		WCS:     "G54",
		OriginX: -5,
		OriginY: -20,
		WidthX:  10, // maxX = +5 > implicit upper 0.0
		HeightY: 10,
		NX:      2,
		NY:      2,
	}); err == nil || !strings.Contains(err.Error(), "maximum travel limit") {
		t.Fatalf("expected implicit 0.0 maximum travel limit error, got %v", err)
	}

	// Unconfirmed and moved position rejected.
	surface := -2.0
	cMove := machine(t, simulator.Faults{
		ToolNumber:   intPtr(999990),
		ProbeDelay:   5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{SurfaceZ: &surface},
	})
	cMove.sim.SetPosition([3]float64{-50, -50, 3})
	rev, err := cMove.ReviewSurfaceMap(ctx, SurfaceMapSpec{
		WCS:            "G54",
		OriginX:        -50,
		OriginY:        -50,
		WidthX:         10,
		HeightY:        10,
		NX:             2,
		NY:             2,
		ReferenceZMode: "origin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cMove.RunSurfaceMap(ctx, rev.ID, false); err == nil {
		t.Fatal("expected unconfirmed RunSurfaceMap to fail")
	}
	cMove.sim.SetPosition([3]float64{-55, -50, 3})
	if _, err := cMove.RunSurfaceMap(ctx, rev.ID, true); err == nil {
		t.Fatal("expected RunSurfaceMap to reject moved position")
	}
	if _, err := cMove.GetSurfaceMap("nonexistent"); !errors.Is(err, ErrSurfaceMapNotFound) {
		t.Fatalf("GetSurfaceMap missing: got %v, want ErrSurfaceMapNotFound", err)
	}
}
