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

func TestAutoStageTargetsFixedJawViseDeckWCSAndBorePocket(t *testing.T) {
	ctx := context.Background()
	tool, target, tlo := 999990, -1, 48.392
	jawTopZ := -56.905
	deckTopZ := jawTopZ - (workspace.SmoothInsert().TopHeight - workspace.Fixtures().Components[1].Max[2])
	boreCenter := [2]float64{-136.0, -96.0}
	boreTopZ := -32.88
	pocketMin := [2]float64{-146.0, -106.0}
	pocketMax := [2]float64{-126.0, -86.0}

	f := simulator.Faults{
		JawStart:   &[3]float64{-2, -2, -2},
		ToolNumber: &tool,
		TargetTool: &target,
		ToolOffset: &tlo,
		ConfigText: "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &jawTopZ,
			Bore: &simulator.ProbeBore{
				Center: boreCenter,
				Radius: 10.0,
				TopZ:   boreTopZ,
			},
			Pocket: &simulator.ProbePocket{
				Min:  pocketMin,
				Max:  pocketMax,
				TopZ: boreTopZ,
			},
		},
	}
	c := setupMachine(t, "framed", f)
	setupProfile(t, c)

	s := workspace.Default()
	s.Stock.Removed = true // fixed_jaw_top and vise_deck must work even with stock removed!
	j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181"})
	if err != nil {
		t.Fatal(err)
	}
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
	s, err = c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}

	jawTop := workspace.Vec3{-98.519, -96.141, jawTopZ}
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
			Angle:     -0.02,
			FaceMidXY: [2]float64{-104.45, -96.14},
		},
	}
	raw, _ := json.Marshal(jawRes)
	jawRec := Record{
		ID:              newID(),
		Kind:            "jaw-indication",
		Target:          c.Status().Target,
		State:           "completed",
		RequestedAction: "indicate fixed jaw",
		Result:          raw,
	}
	c.mu.Lock()
	if err := c.store.save(&jawRec); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()

	// 1. stage_target: "fixed_jaw_top"
	revJaw, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:     "z_surface",
		WCS:         "G55",
		SetOrigin:   false,
		AutoStage:   true,
		StageTarget: "fixed_jaw_top",
		FeedMMMin:   40,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe fixed_jaw_top: %v", err)
	}
	if revJaw.StagePosition == nil || math.Abs(revJaw.StagePosition[2]-(jawTopZ+8.0)) > 0.05 {
		t.Fatalf("fixed_jaw_top stage = %v, want Z=%.3f", revJaw.StagePosition, jawTopZ+8.0)
	}
	recJaw, err := c.RunGeneralProbe(ctx, revJaw.ID, true)
	if err != nil || recJaw.State != "completed" {
		t.Fatalf("RunGeneralProbe fixed_jaw_top: state=%s err=%v detail=%s", recJaw.State, err, recJaw.Error)
	}

	// 2. stage_target: "vise_deck" (+40 mm behind fixed jaw ledge => +X on 270 deg vise)
	f.ProbeTargets.SurfaceZ = &deckTopZ
	c.sim.SetFaults(f)
	c.sim.SetPosition([3]float64{-2, -2, -2})
	revDeck, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:     "z_surface",
		WCS:         "G55",
		SetOrigin:   false,
		AutoStage:   true,
		StageTarget: "vise_deck",
		FeedMMMin:   40,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe vise_deck: %v", err)
	}
	if revDeck.StagePosition == nil || math.Abs(revDeck.StagePosition[2]-(deckTopZ+8.0)) > 0.05 {
		t.Fatalf("vise_deck stage = %v, want Z=%.3f", revDeck.StagePosition, deckTopZ+8.0)
	}
	if revDeck.StagePosition[0] <= revJaw.StagePosition[0]+25.0 {
		t.Fatalf("vise_deck X=%.2f should be behind fixed jaw insert X=%.2f", revDeck.StagePosition[0], revJaw.StagePosition[0])
	}
	recDeck, err := c.RunGeneralProbe(ctx, revDeck.ID, true)
	if err != nil || recDeck.State != "completed" {
		t.Fatalf("RunGeneralProbe vise_deck: state=%s err=%v detail=%s", recDeck.State, err, recDeck.Error)
	}

	// 3. Establish G55 origin at bore top center via Z surface + bore center probes,
	// then park at [-2, -2, -2] and verify wcs_xyz, auto-staged bore_center, and auto-staged web_pocket.
	f.ProbeTargets.SurfaceZ = &boreTopZ
	c.sim.SetFaults(f)
	c.sim.SetPosition([3]float64{boreCenter[0], boreCenter[1], boreTopZ + 5.0})
	seedZRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G55",
		SetOrigin:        true,
		SearchDistanceMM: 15.0,
		ClearanceMM:      5.0,
		FeedMMMin:        40,
	})
	if err != nil {
		t.Fatalf("seed G55 Z review: %v", err)
	}
	if rec, err := c.RunGeneralProbe(ctx, seedZRev.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("seed G55 Z run: state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}
	f.ProbeTargets.SurfaceZ = nil
	c.sim.SetFaults(f)
	c.sim.SetPosition([3]float64{boreCenter[0], boreCenter[1], boreTopZ - 4.0})
	seedXYRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:            "bore_center",
		WCS:                "G55",
		SetOrigin:          true,
		ExpectedDiameterMM: 20.0,
		BallDiameterMM:     2.0,
		SearchDistanceMM:   15.0,
		ClearanceMM:        5.0,
		FeedMMMin:          40,
	})
	if err != nil {
		t.Fatalf("seed G55 XY review: %v", err)
	}
	if rec, err := c.RunGeneralProbe(ctx, seedXYRev.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("seed G55 XY run: state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}

	// 3a. stage_target: "wcs_xyz" on z_surface
	f.ProbeTargets.SurfaceZ = &boreTopZ
	c.sim.SetFaults(f)
	c.sim.SetPosition([3]float64{-2, -2, -2})
	wcsPt := workspace.Vec3{10, -5, 0}
	revWCS, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:        "z_surface",
		WCS:            "G55",
		SetOrigin:      false,
		AutoStage:      true,
		StageTarget:    "wcs_xyz",
		TargetWCSXYZMM: &wcsPt,
		FeedMMMin:      40,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe wcs_xyz: %v", err)
	}
	if revWCS.StagePosition == nil ||
		math.Abs(revWCS.StagePosition[0]-(boreCenter[0]+10)) > 0.05 ||
		math.Abs(revWCS.StagePosition[1]-(boreCenter[1]-5)) > 0.05 ||
		math.Abs(revWCS.StagePosition[2]-(boreTopZ+8.0)) > 0.05 {
		t.Fatalf("wcs_xyz stage = %v, want [%.2f %.2f %.2f]", revWCS.StagePosition, boreCenter[0]+10, boreCenter[1]-5, boreTopZ+8.0)
	}

	// 3b. Auto-staged bore_center with TargetWCSXYZMM descending via protected G38.3 into bore
	f.ProbeTargets.SurfaceZ = nil
	c.sim.SetFaults(f)
	c.sim.SetPosition([3]float64{-2, -2, -2})
	boreTgt := workspace.Vec3{1.5, -1.0, -4.0}
	revBore, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:            "bore_center",
		WCS:                "G55",
		SetOrigin:          true,
		AutoStage:          true,
		TargetWCSXYZMM:     &boreTgt,
		ExpectedDiameterMM: 20.0,
		BallDiameterMM:     2.0,
		SearchDistanceMM:   15.0,
		ClearanceMM:        5.0,
		FeedMMMin:          40,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe bore_center auto_stage: %v", err)
	}
	recBore, err := c.RunGeneralProbe(ctx, revBore.ID, true)
	if err != nil || recBore.State != "completed" {
		t.Fatalf("RunGeneralProbe bore_center auto_stage: state=%s err=%v detail=%s", recBore.State, err, recBore.Error)
	}
	var boreRes GeneralProbeResult
	_ = json.Unmarshal(recBore.Result, &boreRes)
	if boreRes.CenterXY == nil || math.Abs(boreRes.CenterXY[0]-boreCenter[0]) > 0.05 || math.Abs(boreRes.CenterXY[1]-boreCenter[1]) > 0.05 {
		t.Fatalf("bore CenterXY = %v, want %v", boreRes.CenterXY, boreCenter)
	}
	if boreRes.DiameterMM == nil || math.Abs(*boreRes.DiameterMM-20.0) > 0.05 {
		t.Fatalf("bore DiameterMM = %v, want 20.0", boreRes.DiameterMM)
	}
	if !strings.Contains(strings.Join(c.sim.Commands(), "\n"), "G38.3 Z-") {
		t.Fatal("expected protected G38.3 descent into bore")
	}

	// 3c. Auto-staged web_pocket (pocket) with TargetWCSXYZMM
	c.sim.SetPosition([3]float64{-2, -2, -2})
	pocketTgt := workspace.Vec3{1.0, 0, -4.0}
	revPocket, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:            "web_pocket",
		Axis:               "X",
		Feature:            "pocket",
		WCS:                "G55",
		SetOrigin:          false,
		AutoStage:          true,
		TargetWCSXYZMM:     &pocketTgt,
		ExpectedDiameterMM: 20.0,
		BallDiameterMM:     2.0,
		SearchDistanceMM:   15.0,
		ClearanceMM:        5.0,
		FeedMMMin:          40,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe web_pocket auto_stage: %v", err)
	}
	recPocket, err := c.RunGeneralProbe(ctx, revPocket.ID, true)
	if err != nil || recPocket.State != "completed" {
		t.Fatalf("RunGeneralProbe web_pocket auto_stage: state=%s err=%v detail=%s", recPocket.State, err, recPocket.Error)
	}
	var pocketRes GeneralProbeResult
	_ = json.Unmarshal(recPocket.Result, &pocketRes)
	if pocketRes.CenterAxis == nil || math.Abs(*pocketRes.CenterAxis-boreCenter[0]) > 0.05 {
		t.Fatalf("pocket CenterAxis = %v, want %.2f", pocketRes.CenterAxis, boreCenter[0])
	}

	// 3d. bore_center auto_stage without TargetWCSXYZMM must return a clear error.
	if _, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:            "bore_center",
		WCS:                "G55",
		AutoStage:          true,
		ExpectedDiameterMM: 20.0,
		SearchDistanceMM:   15.0,
	}); err == nil {
		t.Fatal("expected bore_center auto_stage without target_wcs_xyz_mm to fail")
	}
}
