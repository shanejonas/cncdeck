package carvera

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestAutoStageGeneralProbeAndStockAngle(t *testing.T) {
	ctx := context.Background()
	tool, target, tlo := 999990, -1, 48.392
	// Simulate an SMW Carvera Air layout: stock top at Z -32.88 mm, box X [-168.87, -104.87], Y [-134.39, -57.89].
	boxTop := -32.88
	f := simulator.Faults{
		JawStart:   &[3]float64{-2, -2, -2},
		ToolNumber: &tool,
		TargetTool: &target,
		ToolOffset: &tlo,
		ConfigText: "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box: &simulator.ProbeBox{
				Min: [2]float64{-169.0, -135.0},
				Max: [2]float64{-104.0, -57.0},
				Top: boxTop,
			},
		},
	}
	c := setupMachine(t, "framed", f)
	setupProfile(t, c)

	s := workspace.Default()
	s.Stock.Removed = false
	s.Stock.Size = workspace.Vec3{76.5, 64.0, 28.15}
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181"})
	if err != nil {
		t.Fatal(err)
	}
	// Rotate until fixed jaw yaw == 270 deg.
	for j.Setup.Vises[0].Jaws.Fixed.Pose.Yaw != 270 {
		j, err = workspace.PreviewJaws(workspace.JawRequest{Setup: j.Setup, ViseID: "vise-1", Action: "rotate-setup"})
		if err != nil {
			t.Fatal(err)
		}
	}
	j, err = workspace.PreviewJaws(workspace.JawRequest{Setup: j.Setup, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181"})
	if err != nil {
		t.Fatal(err)
	}
	j, err = workspace.PreviewJaws(workspace.JawRequest{Setup: j.Setup, ViseID: "vise-1", Action: "place-stock"})
	if err != nil {
		t.Fatal(err)
	}
	s, err = c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	// Record a synthetic jaw indication matching the saved fixed jaw.
	jawTop := workspace.Vec3{-98.519, -96.141, -56.905}
	jawRec := Record{
		ID:              newID(),
		Kind:            "jaw-indication",
		Target:          c.Status().Target,
		State:           "completed",
		RequestedAction: "indicate fixed jaw",
	}
	jawRes := JawReading{
		TopContact: &jawTop,
		Plan: JawSweep{
			Revision: s.Revision,
			Vise:     "vise-1",
			Key:      workspace.FixedKey(s, s.Vises[0]),
			Probe:    s.Probe,
			TLO:      tlo,
		},
		Fit: &JawLine{
			Angle:     -0.04,
			FaceMidXY: [2]float64{-104.45, -96.14},
		},
	}
	raw, _ := json.Marshal(jawRes)
	jawRec.Result = raw
	c.mu.Lock()
	if err := c.store.save(&jawRec); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()

	// 1. Auto-staged Z Surface right from homed park [-2, -2, -2]
	rev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		AutoStage:        true,
		SearchDistanceMM: 15,
		FeedMMMin:        40,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe z_surface auto_stage: %v", err)
	}
	if !rev.AutoStaged || rev.StagePosition == nil {
		t.Fatalf("expected auto_staged review with stage_position, got %+v", rev)
	}
	rec, err := c.RunGeneralProbe(ctx, rev.ID, true)
	if err != nil {
		t.Fatalf("RunGeneralProbe z_surface auto_stage: %v", err)
	}
	if rec.State != "completed" {
		t.Fatalf("expected completed record, got %s (%s)\nstage=%s pos=%v\ncmds=%v", rec.State, rec.Error, rev.StageNote, rev.StagePosition, c.sim.Commands())
	}
	var zRes GeneralProbeResult
	_ = json.Unmarshal(rec.Result, &zRes)
	if zRes.SurfaceZ == nil || math.Abs(*zRes.SurfaceZ-boxTop) > 0.02 {
		t.Fatalf("SurfaceZ = %v, want %.2f", zRes.SurfaceZ, boxTop)
	}
	cmds := strings.Join(c.sim.Commands(), "\n")
	if !strings.Contains(cmds, "G38.3 Z-") {
		t.Fatalf("expected protected G38.3 descent during auto-stage, commands:\n%s", cmds)
	}

	// 2. Auto-staged XY Corner (front_left)
	revCorner, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "xy_corner",
		Corner:           "front_left",
		WCS:              "G54",
		SetOrigin:        true,
		AutoStage:        true,
		SearchDistanceMM: 15,
		ProbeDepthMM:     4,
		FeedMMMin:        40,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe xy_corner auto_stage: %v", err)
	}
	recCorner, err := c.RunGeneralProbe(ctx, revCorner.ID, true)
	if err != nil {
		t.Fatalf("RunGeneralProbe xy_corner auto_stage: %v", err)
	}
	if recCorner.State != "completed" {
		t.Fatalf("expected completed xy_corner, got %s (%s)", recCorner.State, recCorner.Error)
	}

	// 3. Auto-staged Stock Angle (front_y)
	angRes, err := c.ProbeStockAngle(ctx, StockAngleSpec{
		WCS:       "G54",
		Edge:      "front_y",
		SpanMM:    40,
		SearchMM:  12,
		FeedMMMin: 40,
		AutoStage: true,
	}, true)
	if err != nil {
		t.Fatalf("ProbeStockAngle auto_stage: %v", err)
	}
	if math.Abs(angRes.AngleDegrees) > 0.05 {
		t.Fatalf("expected ~0 deg on aligned box, got %.4f", angRes.AngleDegrees)
	}
}
