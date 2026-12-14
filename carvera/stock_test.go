package carvera

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"cncdeck/simulator"
	"cncdeck/workspace"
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

func TestFixedStockFaceAllOrientations(t *testing.T) {
	cases := []struct {
		name         string
		yaw          float64
		searchAxis   int
		searchSign   float64
		traverseSign float64
		wantAlong    int
		wantSign     float64
		wantOppAxis  int
		wantOppDir   float64
	}{
		{"0deg (+Y fixed)", 0, 1, 1, 1, 0, 1, 1, 1},
		{"90deg (-X fixed)", 90, 0, -1, 1, 1, -1, 0, -1},
		{"180deg (-Y fixed)", 180, 1, -1, -1, 0, -1, 1, -1},
		{"270deg (+X fixed)", 270, 0, 1, -1, 1, 1, 0, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sides, along, sign := stockSidesForFixedYaw(tc.yaw)
			if along != tc.wantAlong || sign != tc.wantSign {
				t.Fatalf("stockSidesForFixedYaw(%.0f) = along=%d sign=%.0f, want along=%d sign=%.0f",
					tc.yaw, along, sign, tc.wantAlong, tc.wantSign)
			}
			if sides[stockOppositeFace].axis != tc.wantOppAxis || sides[stockOppositeFace].direction != tc.wantOppDir {
				t.Fatalf("opposite face = %+v, want axis=%d dir=%.0f", sides[stockOppositeFace], tc.wantOppAxis, tc.wantOppDir)
			}
			// Verify slope recovery matches fitJawLine convention: localSlope = slope * SearchSign * TraverseSign.
			slope := 0.002
			localSlope := slope * tc.searchSign * tc.traverseSign
			jaw := JawReading{
				Plan: JawSweep{SearchAxis: tc.searchAxis, SearchSign: tc.searchSign, TraverseSign: tc.traverseSign, Span: 60},
				Fit:  &JawLine{Angle: math.Atan(localSlope) * 180 / math.Pi, FaceMidXY: [2]float64{-120, -90}},
			}
			face := fixedStockFace(jaw)
			alongMid := jaw.Fit.FaceMidXY[1-tc.searchAxis]
			searchMid := jaw.Fit.FaceMidXY[tc.searchAxis]
			got, ok := face.coordAt(alongMid + 10)
			want := searchMid + slope*10
			if !ok || math.Abs(got-want) > 1e-9 {
				t.Fatalf("coordAt(mid+10) = %.6f (ok=%v), want %.6f", got, ok, want)
			}
		})
	}
}

func TestReviewAndMeasureStockAllOrientations(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		yaw       float64
		anchor    string
		stockSize workspace.Vec3
	}{
		{"0deg (+Y fixed)", 0, "M6-X073-Y171", workspace.Vec3{100, 60, 14}},
		{"90deg (-X fixed)", 90, "M6-X073-Y051", workspace.Vec3{60, 100, 14}},
		{"180deg (-Y fixed)", 180, "M6-X213-Y051", workspace.Vec3{100, 60, 14}},
		{"270deg (+X fixed)", 270, "M6-X233-Y171", workspace.Vec3{60, 100, 14}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool, target, tlo := 999990, -1, 15.0
			f := simulator.Faults{
				Version:     "2.2.0c",
				JawStart:    &[3]float64{-2, -2, -3},
				ToolNumber:  &tool,
				TargetTool:  &target,
				ToolOffset:  &tlo,
				ProbeDelay:  5 * time.Millisecond,
				MotionDelay: 5 * time.Millisecond,
				ConfigText:  "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
			}
			c, sim := openMachiningController(t, f)
			setupProfile(t, c)

			s := workspace.Default()
			s.Probe.Kind = "xyz"
			yaw := tc.yaw
			j, err := workspace.PreviewJaws(workspace.JawRequest{
				Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: tc.anchor, Rotation: &yaw,
			})
			if err != nil {
				t.Fatal(err)
			}
			j.Setup.Stock.Size = tc.stockSize
			j, err = workspace.PreviewJaws(workspace.JawRequest{
				Setup: j.Setup, ViseID: "vise-1", Action: "place-stock",
			})
			if err != nil {
				t.Fatal(err)
			}
			adj, err := workspace.SearchJaws(workspace.JawSearch{
				Setup: j.Setup, ViseID: "vise-1", Mode: "adjustable", StockSize: tc.stockSize,
			})
			if err != nil || len(adj.Candidates) == 0 {
				t.Fatalf("SearchJaws failed: %v %v", err, adj.Problems)
			}
			j.Setup.Vises[0].Jaws.Adjustable = adj.Candidates[0].Adjustable
			s, err = c.SaveWorkspace(j.Setup)
			if err != nil {
				t.Fatal(err)
			}

			// Synthesize an indicated fixed jaw reading matching this orientation and anchor.
			plate := workspace.Pose{Position: workspace.Vec3{-302.765, -217.14, -70.0}}
			v := s.Vises[0]
			fixedFacePlate := v.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, workspace.SmoothInsert().Inset, 0})
			fixedFaceMach := plate.Apply(fixedFacePlate)
			jawTopMach := workspace.Vec3{
				fixedFaceMach[0],
				fixedFaceMach[1],
				plate.Position[2] + v.Jaws.Fixed.Pose.Position[2] + workspace.SmoothInsert().TopHeight,
			}
			quarter := (int(math.Round(tc.yaw/90.0))%4 + 4) % 4
			var sAxis int
			var sSign, tSign float64
			switch quarter {
			case 0:
				sAxis, sSign, tSign = 1, 1, 1
			case 1:
				sAxis, sSign, tSign = 0, -1, 1
			case 2:
				sAxis, sSign, tSign = 1, -1, -1
			case 3:
				sAxis, sSign, tSign = 0, 1, -1
			}
			prof, err := c.Profile()
			if err != nil {
				t.Fatal(err)
			}
			jawRes := JawReading{
				TopContact: &jawTopMach,
				Plan: JawSweep{
					Revision:     s.Revision,
					Vise:         "vise-1",
					Key:          workspace.FixedKey(s, v),
					Profile:      prof.Fingerprint,
					Probe:        s.Probe,
					TLO:          tlo,
					Span:         60,
					SearchAxis:   sAxis,
					SearchSign:   sSign,
					TraverseSign: tSign,
				},
				Fit: &JawLine{
					Angle:     0,
					FaceMidXY: [2]float64{fixedFaceMach[0], fixedFaceMach[1]},
				},
			}
			rawJaw, _ := json.Marshal(jawRes)
			jawRec := Record{
				ID:              newID(),
				Kind:            "jaw-indication",
				Target:          c.Status().Target,
				State:           "completed",
				RequestedAction: "indicate fixed jaw",
				Result:          rawJaw,
			}
			c.mu.Lock()
			if err := c.store.save(&jawRec); err != nil {
				c.mu.Unlock()
				t.Fatal(err)
			}
			c.mu.Unlock()

			// Compute exact modeled stock machine bounds and configure simulator StockFixture.
			box := workspace.StockBox(s.Stock)
			box.Pose = workspace.Pose{Position: plate.Apply(box.Pose.Position), Yaw: 0}
			lo, hi := box.Bounds()
			radius := s.Probe.TipDiameter / 2
			f.StockFixture = &simulator.StockFixture{
				Min: [2]float64{lo[0] - radius, lo[1] - radius},
				Max: [2]float64{hi[0] + radius, hi[1] + radius},
				Top: hi[2],
			}
			sim.SetFaults(f)
			sim.SetPosition([3]float64{-2, -2, -3})

			rev, err := c.ReviewStock(ctx, s.Revision)
			if err != nil {
				t.Fatalf("ReviewStock failed: %v", err)
			}
			if math.Abs(rev.Plate.Position[2]-plate.Position[2]) > 1e-6 {
				t.Fatalf("Plate.Position[2] = %.4f, want %.4f (bottom-of-ball Z-datum)", rev.Plate.Position[2], plate.Position[2])
			}
			if math.Abs(rev.ExpectedTop-hi[2]) > 1e-6 {
				t.Fatalf("ExpectedTop = %.4f, want %.4f", rev.ExpectedTop, hi[2])
			}
			sideBot, _ := rev.stationPath(stockOppositeFace, hi[2])
			if math.Abs(sideBot[2]-(hi[2]-stockSideDepth)) > 1e-6 {
				t.Fatalf("side probe Z = %.4f, want %.4f (top - stockSideDepth)", sideBot[2], hi[2]-stockSideDepth)
			}
			rec, err := c.MeasureStock(ctx, rev.ID, true)
			if err != nil || rec.State != "completed" {
				t.Fatalf("MeasureStock failed: state=%s err=%v detail=%s", rec.State, err, rec.Error)
			}
			var reading StockReading
			if err := json.Unmarshal(rec.Result, &reading); err != nil {
				t.Fatal(err)
			}
			if reading.G54 == nil || reading.XSpan == nil || reading.YSpan == nil {
				t.Fatalf("incomplete StockReading: G54=%v XSpan=%v YSpan=%v", reading.G54, reading.XSpan, reading.YSpan)
			}
			wantG54 := workspace.Vec3{lo[0], lo[1], hi[2] - tlo}
			for i := 0; i < 3; i++ {
				if math.Abs((*reading.G54)[i]-wantG54[i]) > 0.05 {
					t.Fatalf("G54[%d] = %.4f, want %.4f", i, (*reading.G54)[i], wantG54[i])
				}
			}
			if math.Abs(*reading.XSpan-tc.stockSize[0]) > 0.05 {
				t.Fatalf("XSpan = %.4f, want %.4f", *reading.XSpan, tc.stockSize[0])
			}
			if math.Abs(*reading.YSpan-tc.stockSize[1]) > 0.05 {
				t.Fatalf("YSpan = %.4f, want %.4f", *reading.YSpan, tc.stockSize[1])
			}
		})
	}
}

func TestWorkspaceForSimulationRespectsLiveZeroRotation(t *testing.T) {
	ctx := context.Background()
	tool, target, tlo := 999990, -1, 48.0
	c, sim := openMachiningController(t, simulator.Faults{
		ToolNumber:  &tool,
		TargetTool:  &target,
		ToolOffset:  &tlo,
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

	// Probe boss_center in G54 so ProbedOrigins has a current-session G54 entry.
	sim.SetPosition([3]float64{-136.0, -95.0, -25.0})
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
		t.Fatal(err)
	}
	if _, err := c.RunGeneralProbe(ctx, rev.ID, true); err != nil {
		t.Fatal(err)
	}

	// Persist a stale StockAngleResult in SQLite with Applied=true and AngleDegrees=1.75.
	staleAngle := StockAngleResult{
		WCS:          "G54",
		Edge:         "front_y",
		AngleDegrees: 1.75,
		Applied:      true,
		MeasuredAt:   time.Now().UTC(),
	}
	c.mu.Lock()
	if err := c.store.setSetting(stockAngleSettingKey, staleAngle); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()

	// Live simulator $# has R=0 for G54: WorkspaceForSimulation must NOT blindly apply stale 1.75°.
	simSetup, err := c.WorkspaceForSimulation()
	if err != nil {
		t.Fatalf("WorkspaceForSimulation (live R=0): %v", err)
	}
	if math.Abs(simSetup.WorkOrigin.Yaw) > 1e-6 {
		t.Fatalf("expected WorkOrigin.Yaw == 0 when live $# R == 0, got %.4f", simSetup.WorkOrigin.Yaw)
	}

	// Verify $# parser extracts non-zero WCS rotation accurately.
	if rot, ok := parseWCSRotationFromOffsets("[G54:-136.0000,-94.7500,-81.0000,0,0,1.7500]\n[G55:0,0,0,0,0,0]\nok\n", "G54"); !ok || math.Abs(rot-1.75) > 1e-6 {
		t.Fatalf("parseWCSRotationFromOffsets = (%.4f, %v), want (1.75, true)", rot, ok)
	}

	// When controller is busy (cannot send $#), liveWCSRotation falls back to live status R field.
	c.session.mu.Lock()
	if c.session.report != nil {
		c.session.report.Fields["R"] = "1.7500"
	}
	c.session.mu.Unlock()
	if err := c.acquire(); err != nil {
		t.Fatal(err)
	}
	simSetupBusy, err := c.WorkspaceForSimulation()
	c.release()
	if err != nil {
		t.Fatalf("WorkspaceForSimulation (live status R=1.75): %v", err)
	}
	if math.Abs(simSetupBusy.WorkOrigin.Yaw-1.75) > 0.01 {
		t.Fatalf("expected WorkOrigin.Yaw == 1.75 from live status R field, got %.4f", simSetupBusy.WorkOrigin.Yaw)
	}
}

func TestUpdateWorkspaceStockPreservesSeatingAndClampState(t *testing.T) {
	c, _ := openMachiningController(t, simulator.Faults{})

	s := workspace.Default()
	j, err := workspace.PreviewJaws(workspace.JawRequest{
		Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171",
	})
	if err != nil {
		t.Fatal(err)
	}
	j.Setup.Stock.Size = workspace.Vec3{100, 60, 28}
	j, err = workspace.PreviewJaws(workspace.JawRequest{
		Setup: j.Setup, ViseID: "vise-1", Action: "place-stock",
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err = c.SaveWorkspace(j.Setup)
	if err != nil {
		t.Fatal(err)
	}
	// Report physically clamped, simulating Op 2 Stage 2A in progress.
	s, err = c.ReportWorkspaceClamp(s.Revision, "vise-1", "report-clamped", true)
	if err != nil {
		t.Fatal(err)
	}
	if s.Stock.Holding.SeatState != "planned" || s.Stock.Holding.ClampState != "operator-reported" {
		t.Fatalf("unexpected initial holding state: %+v", s.Stock.Holding)
	}

	// Updating only stock height (Z) and measured vise step height while clamped must succeed
	// and preserve SeatState == "planned" and ClampState == "operator-reported".
	step := 3.81
	updated, err := c.UpdateWorkspaceStock(workspace.Vec3{100, 60, 17.5}, nil, &step, false)
	if err != nil {
		t.Fatalf("UpdateWorkspaceStock height-only while clamped failed: %v", err)
	}
	if updated.Stock.Size[2] != 17.5 {
		t.Fatalf("Stock.Size[2] = %.2f, want 17.5", updated.Stock.Size[2])
	}
	if updated.Stock.Holding.SeatState != "planned" {
		t.Fatalf("SeatState = %q, want planned", updated.Stock.Holding.SeatState)
	}
	if updated.Stock.Holding.ClampState != "operator-reported" {
		t.Fatalf("ClampState = %q, want operator-reported", updated.Stock.Holding.ClampState)
	}
	if updated.Vises[0].Jaws.MeasuredStepHeightMM == nil || math.Abs(*updated.Vises[0].Jaws.MeasuredStepHeightMM-3.81) > 1e-6 {
		t.Fatalf("MeasuredStepHeightMM = %v, want 3.81", updated.Vises[0].Jaws.MeasuredStepHeightMM)
	}

	// Changing XY footprint while physically clamped must still be rejected.
	if _, err := c.UpdateWorkspaceStock(workspace.Vec3{110, 60, 17.5}, nil, nil, false); err == nil {
		t.Fatal("expected XY change while physically clamped to fail")
	}

	// Release clamp, then update size + support height with reseat=true.
	released, err := c.ReportWorkspaceClamp(updated.Revision, "vise-1", "report-released", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = released
	sup := 28.0
	reseated, err := c.UpdateWorkspaceStock(workspace.Vec3{110, 65, 19.0}, &sup, nil, true)
	if err != nil {
		t.Fatalf("UpdateWorkspaceStock with reseat failed: %v", err)
	}
	if reseated.Stock.Holding.SeatState != "planned" || math.Abs(reseated.Stock.Holding.SupportHeight-28.0) > 1e-6 {
		t.Fatalf("reseated holding = %+v", reseated.Stock.Holding)
	}
	if math.Abs(reseated.Stock.Pose.Position[2]-(reseated.Plate.Size[2]+28.0)) > 1e-6 {
		t.Fatalf("reseated stock Z = %.4f, want %.4f", reseated.Stock.Pose.Position[2], reseated.Plate.Size[2]+28.0)
	}
}
