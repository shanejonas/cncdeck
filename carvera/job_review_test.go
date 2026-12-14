package carvera

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"cncdeck/gcode"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func verifyClosedCoverForReview(t *testing.T, c *Controller) {
	t.Helper()
	ctx := context.Background()
	check, err := c.BeginInputCheck(ctx, "cover")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.SampleInput(ctx, check.ID, "closed"); err != nil {
		t.Fatal(err)
	}
}

func TestReviewJobGeneralProbeWithoutSMWVise(t *testing.T) {
	ctx := context.Background()
	box := &simulator.ProbeBox{
		Min: [2]float64{-120, -100},
		Max: [2]float64{-60, -50},
		Top: -30.0,
	}
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-5.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box:        box,
		},
	})
	setupProfile(t, c)
	verifyClosedCoverForReview(t, c)

	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X10 Y10",
		"G1 Z-1 F120",
		"G1 X30 Y10 F300",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"

	op, err := c.Prepare(ctx, "toe-clamp.nc", []byte(prog), "review-general-probe-1")
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	until(t, c, op.ID, "completed")

	// Before probing and with no SMW vise fitted, ReviewJob preserves the exact SMW error.
	if _, err := c.ReviewJob(ctx, op.JobID); err == nil || !strings.Contains(err.Error(), "place stock and fit the adjustable jaw") {
		t.Fatalf("expected SMW jaw error before probing, got %v", err)
	}

	// Probe front-left corner into G54 using general 3D probing (no SMW vise fitted).
	sim.SetPosition([3]float64{-115, -95, -22})
	probeRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "xy_corner",
		Corner:           "front_left",
		WCS:              "G54",
		SetOrigin:        true,
		BallDiameterMM:   2.0,
		ProbeDepthMM:     4.0,
		ClearanceMM:      5.0,
		SearchDistanceMM: 15.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe failed: %v", err)
	}
	probeRec, err := c.RunGeneralProbe(ctx, probeRev.ID, true)
	if err != nil || probeRec.State != "completed" {
		t.Fatalf("RunGeneralProbe failed: state=%s err=%v detail=%s", probeRec.State, err, probeRec.Error)
	}

	// Load calibrated cutter T1 and review the G54 program.
	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(1),
		ToolOffset: floatPtr(-10.0),
	})

	review, err := c.ReviewJob(ctx, op.JobID)
	if err != nil {
		t.Fatalf("ReviewJob after general probe failed: %v", err)
	}
	if review.ID == "" || len(review.Problems) != 0 {
		t.Fatalf("expected clean ReviewJob, got id=%q problems=%v diags=%+v", review.ID, review.Problems, review.Diagnostics)
	}
	if review.WCS != "G54" || review.OriginSource != "probe_routine" {
		t.Fatalf("expected WCS=G54 OriginSource=probe_routine, got WCS=%q OriginSource=%q", review.WCS, review.OriginSource)
	}
	hasUncheckedInfo := false
	for _, d := range review.Diagnostics {
		if d.Code == "fixture_clearance_unchecked" && d.Severity == SeverityInfo {
			hasUncheckedInfo = true
		}
	}
	if !hasUncheckedInfo {
		t.Fatalf("expected informational fixture_clearance_unchecked diagnostic, got %+v", review.Diagnostics)
	}

	// Shifting live G54 away from the probed origin must block ReviewJob.
	if err := c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		return c.ack(tx, generalProbe, "G10 L2 P1 X-119.5000 Y-100.0000 Z-25.0000 R0")
	}); err != nil {
		t.Fatalf("shift G54: %v", err)
	}
	if _, err := c.ReviewJob(ctx, op.JobID); err == nil || !strings.Contains(err.Error(), "differs from the probed origin") {
		t.Fatalf("expected origin mismatch error after G54 shift, got %v", err)
	}
}

func TestReviewJobMultiStepG55AndZSurfaceOnly(t *testing.T) {
	ctx := context.Background()
	surfZ := -28.0
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-6.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
			Bore: &simulator.ProbeBore{
				Center: [2]float64{-120.0, -90.0},
				Radius: 10.0,
				TopZ:   -20.0,
			},
		},
	})
	setupProfile(t, c)
	verifyClosedCoverForReview(t, c)

	// Step 1: Probe XY bore center into G55.
	sim.SetPosition([3]float64{-118.0, -88.5, -26.0})
	revXY, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:            "bore_center",
		WCS:                "G55",
		SetOrigin:          true,
		ExpectedDiameterMM: 20.0,
		BallDiameterMM:     2.0,
		SearchDistanceMM:   15.0,
		ClearanceMM:        5.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe(bore_center): %v", err)
	}
	if rec, err := c.RunGeneralProbe(ctx, revXY.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe(bore_center): state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}

	// Step 2: Probe Z surface into G55.
	sim.SetPosition([3]float64{-120.0, -90.0, -18.0})
	revZ, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G55",
		SetOrigin:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe(z_surface): %v", err)
	}
	if rec, err := c.RunGeneralProbe(ctx, revZ.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe(z_surface): state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}

	probed, err := c.ProbedOrigins()
	if err != nil {
		t.Fatalf("ProbedOrigins: %v", err)
	}
	g55Info, ok := probed["G55"]
	if !ok || !g55Info.CurrentSession || g55Info.ProbedAxes != [3]bool{true, true, true} {
		t.Fatalf("unexpected ProbedOrigins[G55]: %+v", g55Info)
	}

	// Switch to calibrated cutter T2 and review a G55 Op 2 program.
	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(2),
		ToolOffset: floatPtr(-10.0),
	})

	progG55 := strings.Join([]string{
		"G21 G90 G55 G17",
		"M6 T2",
		"M3 S14000",
		"G0 Z8",
		"G0 X5 Y5",
		"G1 Z-1 F120",
		"G1 X20 Y5 F300",
		"G0 Z8",
		"M5",
		"M30",
	}, "\n") + "\n"
	opG55, err := c.Prepare(ctx, "op2-g55.nc", []byte(progG55), "review-g55-key")
	if err != nil {
		t.Fatalf("Prepare(G55): %v", err)
	}
	until(t, c, opG55.ID, "completed")

	review, err := c.ReviewJob(ctx, opG55.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(G55) failed: %v", err)
	}
	if review.ID == "" || len(review.Problems) != 0 || review.WCS != "G55" || review.OriginSource != "probe_routine" {
		t.Fatalf("unexpected G55 ReviewJob: id=%q wcs=%q src=%q problems=%v", review.ID, review.WCS, review.OriginSource, review.Problems)
	}

	// Reviewing a G54 program while active WCS is G55 must flag a WCS mismatch problem.
	progG54 := strings.ReplaceAll(progG55, "G55", "G54")
	opG54, err := c.Prepare(ctx, "op1-g54.nc", []byte(progG54), "review-g54-mismatch")
	if err != nil {
		t.Fatalf("Prepare(G54): %v", err)
	}
	until(t, c, opG54.ID, "completed")
	badRev, err := c.ReviewJob(ctx, opG54.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(G54 on G55) unexpected hard error: %v", err)
	}
	if badRev.ID != "" || len(badRev.Problems) == 0 || !strings.Contains(badRev.Problems[0], "G55") {
		t.Fatalf("expected G55 WCS problem, got id=%q problems=%v", badRev.ID, badRev.Problems)
	}

	// Z-surface-only probe on already-zeroed G56 must also pass ReviewJob.
	sim.SetFaults(simulator.Faults{
		Version:      "2.2.0c",
		ToolNumber:   intPtr(999990),
		ToolOffset:   floatPtr(-6.0),
		ProbeDelay:   5 * time.Millisecond,
		MotionDelay:  5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{SurfaceZ: &surfZ},
	})
	if err := c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		return c.ack(tx, generalProbe, "G10 L2 P3 X-100.0000 Y-80.0000 Z0.0000 R0")
	}); err != nil {
		t.Fatalf("seed G56: %v", err)
	}
	sim.SetPosition([3]float64{-100.0, -80.0, -18.0})
	revG56, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G56",
		SetOrigin:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe(G56 z_surface): %v", err)
	}
	if rec, err := c.RunGeneralProbe(ctx, revG56.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe(G56 z_surface): state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}
	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(2),
		ToolOffset: floatPtr(-10.0),
	})
	progG56 := strings.ReplaceAll(progG55, "G55", "G56")
	opG56, err := c.Prepare(ctx, "op3-g56.nc", []byte(progG56), "review-g56-z-only")
	if err != nil {
		t.Fatalf("Prepare(G56): %v", err)
	}
	until(t, c, opG56.ID, "completed")
	rev56Job, err := c.ReviewJob(ctx, opG56.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(G56 z-only): %v", err)
	}
	if rev56Job.ID == "" || len(rev56Job.Problems) != 0 || rev56Job.WCS != "G56" {
		t.Fatalf("expected clean G56 z-only review, got id=%q wcs=%q problems=%v", rev56Job.ID, rev56Job.WCS, rev56Job.Problems)
	}
}

func TestReviewJobWithRotatedWCSAndTravelCheck(t *testing.T) {
	ctx := context.Background()
	surfZ := -30.0
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
		},
		JawFixture: &simulator.JawFixture{
			TopXY:      [2]float64{-100, -80},
			TopZ:       -20.0,
			FaceAxis:   1,
			FaceSign:   1,
			FaceCenter: -80.0,
		},
	})
	setupProfile(t, c)
	verifyClosedCoverForReview(t, c)

	// Seed G54 XY and probe Z surface.
	if err := c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		return c.ack(tx, generalProbe, "G10 L2 P1 X-120.0000 Y-90.0000 Z-30.0000 R0")
	}); err != nil {
		t.Fatal(err)
	}
	sim.SetPosition([3]float64{-120.0, -90.0, -20.0})
	revZ, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := c.RunGeneralProbe(ctx, revZ.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe: state=%s err=%v", rec.State, err)
	}

	// Measure and apply non-zero WCS rotation via ProbeStockAngle.
	sim.SetFaults(simulator.Faults{
		Version:     "2.2.0c",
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
	angleRes, err := c.ProbeStockAngle(ctx, StockAngleSpec{
		WCS:           "G54",
		Edge:          "front_y",
		SpanMM:        50.0,
		SearchMM:      10.0,
		FeedMMMin:     30.0,
		ApplyRotation: true,
	}, true)
	if err != nil || !angleRes.Applied || math.Abs(angleRes.AngleDegrees) < 0.01 {
		t.Fatalf("ProbeStockAngle: %+v err=%v", angleRes, err)
	}

	// Verify LatestStockAngle persisted the measurement.
	savedAngle, err := c.LatestStockAngle()
	if err != nil || savedAngle == nil || math.Abs(savedAngle.AngleDegrees-angleRes.AngleDegrees) > 1e-6 {
		t.Fatalf("LatestStockAngle: %+v err=%v", savedAngle, err)
	}

	// Load cutter T1 and verify ReviewJob accepts rotated G54 cleanly.
	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(1),
		ToolOffset: floatPtr(-10.0),
	})
	progOK := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X10 Y10",
		"G1 Z-1 F120",
		"G2 X30 Y10 I10 J0 F300",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	opOK, err := c.Prepare(ctx, "rotated-ok.nc", []byte(progOK), "review-rot-ok")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opOK.ID, "completed")

	rev, err := c.ReviewJob(ctx, opOK.JobID)
	if err != nil {
		t.Fatalf("ReviewJob with rotated WCS failed: %v", err)
	}
	if rev.ID == "" || len(rev.Problems) != 0 {
		t.Fatalf("expected clean rotated ReviewJob, got id=%q problems=%v diags=%+v", rev.ID, rev.Problems, rev.Diagnostics)
	}

	// Verify rotated travel limit violation is detected (X=+130 from G54 X=-120 -> X=+10 > 0 max).
	progOut := strings.ReplaceAll(progOK, "G2 X30 Y10 I10 J0 F300", "G1 X130 Y10 F300")
	opOut, err := c.Prepare(ctx, "rotated-oob.nc", []byte(progOut), "review-rot-oob")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opOut.ID, "completed")
	revOOB, err := c.ReviewJob(ctx, opOut.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(OOB) unexpected hard error: %v", err)
	}
	if revOOB.ID != "" || len(revOOB.Problems) == 0 {
		t.Fatalf("expected travel limit problem on rotated OOB move, got id=%q problems=%v", revOOB.ID, revOOB.Problems)
	}
}

func TestCheckRotatedXYTravel(t *testing.T) {
	// Origin at (-120, -10, -30), profile limits X=[-300,0], Y=[-200,0].
	// Unrotated move from (0,0) to (115,0) stays at X=-5, Y=-10 (inside limits).
	// Rotated +15 deg CCW around origin, (115,0) maps to Y = -10 + 115*sin(15 deg) = +19.76 mm > 0 max.
	profile := MachineProfile{
		Axes: map[string]AxisLimits{
			"X": {Minimum: floatPtr(-300), Maximum: floatPtr(0)},
			"Y": {Minimum: floatPtr(-200), Maximum: floatPtr(0)},
			"Z": {Minimum: floatPtr(-120), Maximum: floatPtr(0)},
		},
	}
	x0, y0, z0 := 0.0, 0.0, 5.0
	x1, y1, z1 := 115.0, 0.0, 5.0
	rep := gcode.Report{
		Moves: []gcode.Move{
			{
				Line:             5,
				Motion:           "G1",
				CoordinateSystem: "G54",
				Start:            [3]*float64{&x0, &y0, &z0},
				End:              [3]*float64{&x1, &y1, &z1},
			},
		},
	}
	checkRotatedXYTravel(&rep, workspace.Vec3{-120, -10, -30}, 15.0, profile)
	if len(rep.Issues) == 0 || rep.Issues[0].Code != "travel_limit" || !strings.Contains(rep.Issues[0].Message, "Y ") {
		t.Fatalf("expected rotated Y travel_limit issue, got %+v", rep.Issues)
	}
	if rep.MachineBounds["Y"].Max < 19.0 {
		t.Fatalf("expected rotated MachineBounds Y.Max > 19, got %+v", rep.MachineBounds["Y"])
	}
}

func TestMachiningHoldResumeAndSimulationReview(t *testing.T) {
	ctx := context.Background()

	// 1. Machining capability permits holdControl and resumeControl.
	cMach, _ := openMachiningController(t, simulator.Faults{})
	if _, err := cMach.Control(ctx, "hold"); err != nil {
		t.Fatalf("Machining Control(hold) failed: %v", err)
	}
	if _, err := cMach.Control(ctx, "resume"); err != nil {
		t.Fatalf("Machining Control(resume) failed: %v", err)
	}

	// 2. Simulation capability supports ReviewJob after general probing.
	surfZ := -25.0
	startPos := [3]float64{-100, -80, -15}
	cSim, err := Open(ctx, Config{
		Capability:             Simulation,
		ConfigurationDirectory: t.TempDir(),
		Timeout:                2 * time.Second,
		PollInterval:           time.Hour,
		SimulatorFaults: simulator.Faults{
			Version:      "2.2.0c",
			ToolNumber:   intPtr(999990),
			ToolOffset:   floatPtr(0),
			JawStart:     &startPos,
			ProbeDelay:   5 * time.Millisecond,
			MotionDelay:  5 * time.Millisecond,
			ProbeTargets: &simulator.ProbeTargets{SurfaceZ: &surfZ},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cSim.Close()
	setupProfile(t, cSim)
	verifyClosedCoverForReview(t, cSim)

	if err := cSim.session.transaction(ctx, func(tx *transaction) error {
		cSim.trackHalt(tx)
		return cSim.ack(tx, generalProbe, "G10 L2 P1 X-100.0000 Y-80.0000 Z-25.0000 R0")
	}); err != nil {
		t.Fatalf("seed G54: %v", err)
	}

	probeRev, err := cSim.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if err != nil {
		t.Fatalf("Simulation ReviewGeneralProbe: %v", err)
	}
	if rec, err := cSim.RunGeneralProbe(ctx, probeRev.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("Simulation RunGeneralProbe: state=%s err=%v", rec.State, err)
	}
	cSim.sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(1),
		ToolOffset: floatPtr(-10.0),
	})
	prog := "G21 G90 G54 G17\nM6 T1\nM3 S10000\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F120\nG0 Z10\nM5\nM30\n"
	op, err := cSim.Prepare(ctx, "sim-review.nc", []byte(prog), "sim-review-key")
	if err != nil {
		t.Fatalf("Simulation Prepare: %v", err)
	}
	until(t, cSim, op.ID, "completed")
	rev, err := cSim.ReviewJob(ctx, op.JobID)
	if err != nil {
		t.Fatalf("Simulation ReviewJob failed: %v", err)
	}
	if rev.ID == "" || len(rev.Problems) != 0 {
		t.Fatalf("expected clean Simulation ReviewJob, got id=%q problems=%v", rev.ID, rev.Problems)
	}

	// 3. WorkspaceForSimulation resolves probed SMW stock-origin without changing setup revision.
	s, err := cSim.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	plateOrigin := workspace.Pose{Position: workspace.Vec3{-300, -200, -110}}
	g54 := workspace.Vec3{-200, -130, -50}
	measBytes, _ := json.Marshal(StockReading{Plan: StockReview{Revision: s.Revision, Plate: plateOrigin, ProbeTLO: -2}, G54: &g54})
	origBytes, _ := json.Marshal(AppliedOrigin{MeasurementID: "m-sim", Revision: s.Revision, G54: g54})
	cSim.mu.Lock()
	_ = cSim.store.save(&Record{ID: "m-sim", Kind: "stock-reading", State: "completed", Result: measBytes})
	_ = cSim.store.save(&Record{ID: "o-sim", Kind: "stock-origin", State: "completed", Result: origBytes})
	cSim.mu.Unlock()

	simSetup, err := cSim.WorkspaceForSimulation()
	if err != nil {
		t.Fatalf("WorkspaceForSimulation: %v", err)
	}
	wantPos := plateOrigin.Inverse(workspace.Vec3{-200, -130, -52})
	if simSetup.Revision != s.Revision || !nearVec3(simSetup.WorkOrigin.Position, wantPos, 1e-6) {
		t.Fatalf("WorkspaceForSimulation WorkOrigin=%+v (rev %d), want %+v (rev %d)", simSetup.WorkOrigin, simSetup.Revision, wantPos, s.Revision)
	}
}

func TestReviewJobLargeMoveCountAndSpindleAndPostM6ZHeadroom(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	surfZ := -30.0
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-5.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
		},
	})
	setupProfile(t, c)
	verifyClosedCoverForReview(t, c)

	sim.SetPosition([3]float64{-100, -80, -20})
	probeRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		BallDiameterMM:   2.0,
		ClearanceMM:      5.0,
		SearchDistanceMM: 25.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe: %v", err)
	}
	probeRec, err := c.RunGeneralProbe(ctx, probeRev.ID, true)
	if err != nil || probeRec.State != "completed" {
		t.Fatalf("RunGeneralProbe: state=%s err=%v detail=%s", probeRec.State, err, probeRec.Error)
	}

	// Switch to calibrated cutter T11 and store T2 TLO that overshoots machine Z+0.0 at Z15.
	sim.SetFaults(simulator.Faults{
		Version:      "2.2.0c",
		ToolNumber:   intPtr(11),
		ToolOffset:   floatPtr(-10.0),
		StockFixture: &simulator.StockFixture{},
	})
	highTLO := 35.0
	if _, err := c.UpsertTool(ToolDefinition{Number: 2, Name: "Long Ball", Kind: "endmill", DiameterMM: 3.175, FluteLengthMM: 12, StickoutMM: 35, HolderDiameterMM: 16, HolderLengthMM: 25, Flutes: 2, LastMeasuredTLO: &highTLO}); err != nil {
		t.Fatalf("UpsertTool(T2): %v", err)
	}

	// 1. Program exceeding the 100k default move cap (105,000 moves) must NOT fail ReviewJob with MovesTruncated.
	var sb strings.Builder
	sb.WriteString("G21 G90 G54 G17\nM6 T11\nM3 S12000\nG0 Z8\nG0 X-10 Y-10\nG1 Z-1 F120\n")
	for i := 0; i < 105000; i++ {
		if i%2 == 0 {
			sb.WriteString("G1 X-11 Y-10 F400\n")
		} else {
			sb.WriteString("G1 X-10 Y-10 F400\n")
		}
	}
	sb.WriteString("G0 Z8\nM5\nM30\n")
	opBig, err := c.Prepare(ctx, "large-105k.nc", []byte(sb.String()), "large-105k")
	if err != nil {
		t.Fatalf("Prepare(large-105k): %v", err)
	}
	until(t, c, opBig.ID, "completed")
	revBig, err := c.ReviewJob(ctx, opBig.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(large-105k): %v", err)
	}
	if revBig.Program.MovesTruncated || len(revBig.Problems) != 0 {
		t.Fatalf("expected 105k-move program to review cleanly: truncated=%v problems=%v", revBig.Program.MovesTruncated, revBig.Problems)
	}

	// 2. Multi-tool program with S14000 on CA1 (above 13k rating) and post-M6 T2 Z overshoot must emit both warnings.
	progWarn := "G21 G90 G54 G17\nM6 T11\nM3 S14000\nG0 Z10\nG0 X-10 Y-10\nG1 Z-1 F120\nG0 Z10\nM5\nM6 T2\nM3 S12000\nG0 Z15\nG0 X-10 Y-10\nG1 Z-1 F120\nG0 Z15\nM5\nM30\n"
	opWarn, err := c.Prepare(ctx, "warn-rpm-z.nc", []byte(progWarn), "warn-rpm-z")
	if err != nil {
		t.Fatalf("Prepare(warn-rpm-z): %v", err)
	}
	until(t, c, opWarn.ID, "completed")
	revWarn, err := c.ReviewJob(ctx, opWarn.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(warn-rpm-z): %v", err)
	}
	hasRPMWarn, hasZWarn := false, false
	for _, d := range revWarn.Diagnostics {
		if d.Code == "spindle_rpm_above_air_rating" && d.Severity == SeverityWarning {
			hasRPMWarn = true
		}
		if d.Code == "multi_tool_estimated_z_limit_exceeded" && d.Severity == SeverityWarning {
			hasZWarn = true
		}
	}
	if !hasRPMWarn {
		t.Fatalf("expected spindle_rpm_above_air_rating warning, got diagnostics=%+v", revWarn.Diagnostics)
	}
	if !hasZWarn {
		t.Fatalf("expected multi_tool_estimated_z_limit_exceeded warning, got diagnostics=%+v", revWarn.Diagnostics)
	}

	// 3. When machine config declares spindle.max_rpm 13000, S14000 must become a hard spindle_rpm_limit error.
	sim.SetFaults(simulator.Faults{
		Version:      "2.2.0c",
		ToolNumber:   intPtr(11),
		ToolOffset:   floatPtr(-10.0),
		StockFixture: &simulator.StockFixture{},
		ConfigText:   "soft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\nspindle.max_rpm 13000\n",
	})
	setupProfile(t, c)
	revMaxRPM, err := c.ReviewJob(ctx, opWarn.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(with spindle.max_rpm): %v", err)
	}
	hasRPMBlock := false
	for _, d := range revMaxRPM.Diagnostics {
		if d.Code == "spindle_rpm_limit" && d.Severity == SeverityBlocker {
			hasRPMBlock = true
		}
	}
	if !hasRPMBlock {
		t.Fatalf("expected spindle_rpm_limit error when spindle.max_rpm=13000, got diagnostics=%+v", revMaxRPM.Diagnostics)
	}
}

func TestReviewJobMultiToolRepeatedWCSAndFacedRapid(t *testing.T) {
	ctx := context.Background()
	box := &simulator.ProbeBox{
		Min: [2]float64{-130, -100},
		Max: [2]float64{-70, -50},
		Top: -30.0,
	}
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-5.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			Box:        box,
		},
	})
	setupProfile(t, c)
	verifyClosedCoverForReview(t, c)

	// Probe stock corner + Z into G54.
	sim.SetPosition([3]float64{-125, -95, -22})
	probeRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "xy_corner",
		Corner:           "front_left",
		WCS:              "G54",
		SetOrigin:        true,
		BallDiameterMM:   2.0,
		ProbeDepthMM:     4.0,
		ClearanceMM:      5.0,
		SearchDistanceMM: 15.0,
	})
	if err != nil {
		t.Fatalf("ReviewGeneralProbe: %v", err)
	}
	if rec, err := c.RunGeneralProbe(ctx, probeRev.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe: state=%s err=%v detail=%s", rec.State, err, rec.Error)
	}

	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(11),
		ToolOffset: floatPtr(-10.0),
	})

	// Multi-tool program: T11 faces top, switches to T1, then a second T1 operation
	// repeats G17 G90 G54 (its redundant M6 T1 is stripped by PrepareMultiToolProgram).
	prog := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T11",
		"M3 S12000",
		"G0 Z15",
		"G0 X10 Y10",
		"G0 Z0.6",
		"G1 Z-1.15 F120",
		"G1 X40 Y10 F400",
		"G0 Z5",
		"G0 X20 Y10 Z-0.55",
		"G0 Z15",
		"M5",
		"M6 T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X20 Y10",
		"G1 Z-2 F120",
		"G0 Z15",
		"M5",
		"G17 G90 G54",
		"M6 T1",
		"M3 S12000",
		"G0 Z15",
		"G0 X30 Y10",
		"G1 Z-3 F120",
		"G0 Z15",
		"M5",
		"M30",
	}, "\n") + "\n"

	op, err := c.Prepare(ctx, "multi-op-wcs.nc", []byte(prog), "multi-op-wcs")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	until(t, c, op.ID, "completed")

	rev, err := c.ReviewJob(ctx, op.JobID)
	if err != nil {
		t.Fatalf("ReviewJob: %v", err)
	}
	if rev.ID == "" || !rev.Program.GeometryComplete || len(rev.Problems) != 0 {
		t.Fatalf("expected clean multi-tool review, got id=%q complete=%v problems=%v diags=%+v", rev.ID, rev.Program.GeometryComplete, rev.Problems, rev.Diagnostics)
	}

	// Simulate a post-restart persisted probe (different session ID) + stale status
	// snapshot (like right after a long XMODEM download in runJob) before StartReviewedJob.
	c.machiningSession = "restarted-session"
	c.session.mu.Lock()
	c.session.last = time.Now().Add(-10 * time.Minute)
	c.session.mu.Unlock()

	revAfterRestart, err := c.ReviewJob(ctx, op.JobID)
	if err != nil {
		t.Fatalf("ReviewJob after restart + stale status failed: %v", err)
	}
	if revAfterRestart.ID == "" || len(revAfterRestart.Problems) != 0 {
		t.Fatalf("expected clean post-restart review, got id=%q problems=%v", revAfterRestart.ID, revAfterRestart.Problems)
	}
	// Make status stale again right before StartReviewedJob (reproducing long SD download before runJob re-inspects).
	c.session.mu.Lock()
	c.session.last = time.Now().Add(-10 * time.Minute)
	c.session.mu.Unlock()

	startOp, err := c.StartReviewedJob(op.JobID, "start-after-stale", revAfterRestart.ID, true)
	if err != nil {
		t.Fatalf("StartReviewedJob failed: %v", err)
	}
	// Wait until startOp leaves "accepted" (either running/accepted_by_firmware or failed).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, recErr := c.Record(startOp.ID)
		if recErr != nil {
			t.Fatalf("Record(startOp): %v", recErr)
		}
		if cur.State == "failed" {
			t.Fatalf("StartReviewedJob failed asynchronously with stale status: %s", cur.Error)
		}
		if cur.State != "accepted" && cur.State != "transmitting" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestReviewJobOpenLidReviewCloseLidStartAndFeedWarningAndPriorJobs(t *testing.T) {
	ctx := context.Background()
	surfZ := -30.0
	cfgText := "soft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\ngamma_max_rate 2000\n"
	c, sim := openMachiningController(t, simulator.Faults{
		Version:     "2.2.0c",
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-5.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ConfigText:  cfgText,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
		},
	})
	setupProfile(t, c)
	verifyClosedCoverForMDI(t, c, sim, simulator.Faults{
		Version:     "2.2.0c",
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(-5.0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ConfigText:  cfgText,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfZ,
		},
	})

	// Set up workspace with an indicated plate + stock aligned with G54 (-130,-100,-30) + ProbeTLO(-5) = (-130,-100,-35).
	// Stock spans plate X=[60..140], Y=[50..110], Z=[12.7..32.7] (center 100,80,12.7).
	// Plate origin in machine coords: (-190, -150, -67.7) so G54 (0,0,0) maps to plate (60, 50, 32.7) = stock front-left top!
	ws, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	ws.Vises = nil
	ws.Stock.Removed = false
	ws.Stock.Size = workspace.Vec3{80, 60, 20}
	ws.Stock.Pose = workspace.Pose{Position: workspace.Vec3{100, 80, 12.7}}
	plate := workspace.Pose{Position: workspace.Vec3{-190, -150, -67.7}}
	ws.MachineFromPlate = &plate
	if _, err := c.SaveWorkspace(ws); err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}

	// Probe G54 Z surface.
	if err := c.session.transaction(ctx, func(tx *transaction) error {
		c.trackHalt(tx)
		return c.ack(tx, generalProbe, "G10 L2 P1 X-130.0000 Y-100.0000 Z-30.0000 R0")
	}); err != nil {
		t.Fatal(err)
	}
	sim.SetPosition([3]float64{-130, -100, -20})
	probeRev, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{
		Routine:          "z_surface",
		WCS:              "G54",
		SetOrigin:        true,
		SearchDistanceMM: 20.0,
		ClearanceMM:      5.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := c.RunGeneralProbe(ctx, probeRev.ID, true); err != nil || rec.State != "completed" {
		t.Fatalf("RunGeneralProbe: state=%s err=%v", rec.State, err)
	}

	// Register 6 mm cutter T1 in library and load it on the machine.
	if _, err := c.UpsertTool(ToolDefinition{
		Number: 1, Name: "6mm Flat", Kind: "endmill", DiameterMM: 6.0,
		FluteLengthMM: 18, StickoutMM: 25, HolderDiameterMM: 16, HolderLengthMM: 20, Flutes: 3,
	}); err != nil {
		t.Fatal(err)
	}
	sim.SetFaults(simulator.Faults{
		Version:     "2.2.0c",
		ToolNumber:  intPtr(1),
		ToolOffset:  floatPtr(-10.0),
		ConfigText:  cfgText,
		MotionDelay: 5 * time.Millisecond,
		OpenCover:   true,
	})

	// 1. Open lid: ReviewJob on spindle program returns full bounds + ID + lid_open problem/blocker!
	// Also includes a pure Z plunge at F2400 (> gamma_max_rate=2000) to verify feed_limit is SeverityWarning, not a blocker!
	spindleProg := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X10 Y10",
		"G1 Z-2 F2400",
		"G1 X40 Y10 F400",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	opSpin, err := c.Prepare(ctx, "lid-open-spindle.nc", []byte(spindleProg), "lid-open-spindle-prep")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opSpin.ID, "completed")

	revOpen, err := c.ReviewJob(ctx, opSpin.JobID)
	if err != nil {
		t.Fatalf("ReviewJob with open lid must return review data, not hard error: %v", err)
	}
	if revOpen.ID == "" {
		t.Fatalf("expected review ID when only lid_open is present, got problems=%v", revOpen.Problems)
	}
	if len(revOpen.Program.MachineBounds) == 0 {
		t.Fatal("expected full MachineBounds even when lid is open")
	}
	if !hasDiagnostic(revOpen.Diagnostics, DiagLidOpen, SeverityBlocker) {
		t.Fatalf("expected lid_open blocker diagnostic on spindle program, got %+v", revOpen.Diagnostics)
	}
	if !hasDiagnostic(revOpen.Diagnostics, "feed_limit", SeverityWarning) {
		t.Fatalf("expected feed_limit as SeverityWarning, got %+v", revOpen.Diagnostics)
	}

	// Starting while lid is STILL open must fail and leave job ready.
	badStart, err := c.StartReviewedJob(opSpin.JobID, "start-still-open", revOpen.ID, true)
	if err != nil {
		t.Fatalf("StartReviewedJob submit failed: %v", err)
	}
	until(t, c, badStart.ID, "failed")
	badRec, _ := c.Record(badStart.ID)
	if !strings.Contains(strings.ToLower(badRec.Error), "lid") {
		t.Fatalf("expected lid error when starting with open lid, got %q", badRec.Error)
	}

	// Re-review with lid open, then CLOSE the lid, and start using the same review ID!
	revOpen2, err := c.ReviewJob(ctx, opSpin.JobID)
	if err != nil || revOpen2.ID == "" {
		t.Fatalf("second open-lid review failed: id=%q err=%v", revOpen2.ID, err)
	}
	sim.SetFaults(simulator.Faults{
		Version:     "2.2.0c",
		ToolNumber:  intPtr(1),
		ToolOffset:  floatPtr(-10.0),
		ConfigText:  cfgText,
		MotionDelay: 5 * time.Millisecond,
		OpenCover:   false,
	})
	goodStart, err := c.StartReviewedJob(opSpin.JobID, "start-after-close-lid", revOpen2.ID, true)
	if err != nil {
		t.Fatalf("StartReviewedJob after closing lid failed: %v", err)
	}
	until(t, c, goodStart.ID, "completed")

	// 2. Spindle-off program reviews cleanly with zero problems even while lid is open!
	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(1),
		ToolOffset: floatPtr(-10.0),
		ConfigText: cfgText,
		OpenCover:  true,
	})
	dryProg := "G21 G90 G54 G17\nM6 T1\nG0 Z10\nG0 X10 Y10\nG1 X20 Y10 F300\nG0 Z10\nM30\n"
	opDry, err := c.Prepare(ctx, "spindle-off.nc", []byte(dryProg), "spindle-off-prep")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, opDry.ID, "completed")
	revDry, err := c.ReviewJob(ctx, opDry.JobID)
	if err != nil || revDry.ID == "" || len(revDry.Problems) != 0 {
		t.Fatalf("expected spindle-off program to review cleanly with open lid, got id=%q problems=%v err=%v", revDry.ID, revDry.Problems, err)
	}

	// 3. Multi-stage PriorJobIDs pre-carving: Stage 2A carves down to Z=-4 across X=[10..50], Y=[10..50].
	// Stage 2B rapids down to Z=-2 inside the carved zone: fails without PriorJobIDs, passes with PriorJobIDs!
	sim.SetFaults(simulator.Faults{
		Version:    "2.2.0c",
		ToolNumber: intPtr(1),
		ToolOffset: floatPtr(-10.0),
		ConfigText: cfgText,
		OpenCover:  false,
	})
	stage2AProg := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X20 Y20",
		"G1 Z-4 F150",
		"G1 X40 Y20 F400",
		"G1 X40 Y40 F400",
		"G1 X20 Y40 F400",
		"G1 X20 Y20 F400",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	op2A, err := c.Prepare(ctx, "stage-2a.nc", []byte(stage2AProg), "stage-2a-prep")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, op2A.ID, "completed")

	stage2BProg := strings.Join([]string{
		"G21 G90 G54 G17",
		"M6 T1",
		"M3 S12000",
		"G0 Z10",
		"G0 X30 Y20",
		"G0 Z-2",
		"G1 Z-5 F120",
		"G0 Z10",
		"M5",
		"M30",
	}, "\n") + "\n"
	op2B, err := c.Prepare(ctx, "stage-2b.nc", []byte(stage2BProg), "stage-2b-prep")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, op2B.ID, "completed")

	revNoPrior, err := c.ReviewJob(ctx, op2B.JobID)
	if err != nil {
		t.Fatalf("ReviewJob(2B without prior): %v", err)
	}
	if !hasDiagnostic(revNoPrior.Diagnostics, DiagRapidIntoStock, SeverityBlocker) {
		t.Fatalf("expected rapid_into_stock without PriorJobIDs, got problems=%v diags=%+v", revNoPrior.Problems, revNoPrior.Diagnostics)
	}

	revWithPrior, err := c.ReviewJob(ctx, op2B.JobID, JobReviewOptions{PriorJobIDs: []string{op2A.JobID}})
	if err != nil {
		t.Fatalf("ReviewJob(2B with PriorJobIDs): %v", err)
	}
	if revWithPrior.ID == "" || len(revWithPrior.Problems) != 0 {
		t.Fatalf("expected Stage 2B to pass with Stage 2A PriorJobIDs, got id=%q problems=%v diags=%+v", revWithPrior.ID, revWithPrior.Problems, revWithPrior.Diagnostics)
	}
	if !hasDiagnostic(revWithPrior.Diagnostics, "prior_job_stock_precarved", SeverityInfo) {
		t.Fatalf("expected prior_job_stock_precarved info diagnostic, got %+v", revWithPrior.Diagnostics)
	}
}
