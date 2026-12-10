package workspace

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"cncdeck/gcode"
)

// TestRealSolidCraftCamCraftPartsE2E exercises the full offline workspace
// pipeline against all four real SolidCraft CAD and CamCraft (Makera Carvera
// post) multi-tool Op 1 (G54) + Op 2 (G55) fixtures.
func TestRealSolidCraftCamCraftPartsE2E(t *testing.T) {
	zero := 0.0
	fPtr := func(v float64) *float64 { return &v }
	airLimits := map[string]gcode.Limit{
		"X": {Minimum: fPtr(-302), Maximum: fPtr(0)},
		"Y": {Minimum: fPtr(-212), Maximum: fPtr(0)},
		"Z": {Minimum: fPtr(-121), Maximum: fPtr(0)},
	}

	setup := testSimSetup(76.5, 64.0, 28.15)
	tools := map[int]CutTool{
		1:  {Number: 1, Kind: "endmill", DiameterMM: 3.175, FluteLengthMM: 12.0, StickoutMM: 19.0, Flutes: 1, ToolMaterial: "carbide"},
		11: {Number: 11, Kind: "endmill", DiameterMM: 6.35, FluteLengthMM: 19.05, StickoutMM: 29.8, Flutes: 1, ToolMaterial: "carbide"},
		20: {Number: 20, Kind: "ballnose", DiameterMM: 3.175, FluteLengthMM: 12.7, StickoutMM: 19.0, Flutes: 2, CornerRadiusMM: 1.5875, ToolMaterial: "carbide"},
		40: {Number: 40, Kind: "drill", DiameterMM: 2.5, FluteLengthMM: 16.0, StickoutMM: 24.0, Flutes: 2, TipAngleDeg: 118.0, ToolMaterial: "carbide"},
		50: {Number: 50, Kind: "threadmill", DiameterMM: 2.42, FluteLengthMM: 9.0, StickoutMM: 19.0, Flutes: 3, ToolMaterial: "carbide"},
		51: {Number: 51, Kind: "threadmill", DiameterMM: 3.15, FluteLengthMM: 12.0, StickoutMM: 19.0, Flutes: 3, ToolMaterial: "carbide"},
		52: {Number: 52, Kind: "threadmill", DiameterMM: 4.0, FluteLengthMM: 15.0, StickoutMM: 19.0, Flutes: 3, ToolMaterial: "carbide"},
	}

	parts := []struct {
		dir            string
		stlName        string
		extraSTL       string
		hatMM          float64
		wantOp1Tools   []int
		wantOp2Tools   []int
		minOp1Lines    int
		minRemovedMM3  float64
		minThroughCell int
		checkMaxThick  *float64
	}{
		{
			dir:            "metrology_block",
			stlName:        "metrology_block.stl",
			hatMM:          8.50,
			wantOp1Tools:   []int{1, 11, 40, 50, 51, 52},
			wantOp2Tools:   []int{11},
			minOp1Lines:    35000,
			minRemovedMM3:  18000,
			minThroughCell: 500,
			checkMaxThick:  fPtr(18.50),
		},
		{
			dir:            "machinist_valet",
			stlName:        "machinist_valet.stl",
			hatMM:          8.50,
			wantOp1Tools:   []int{1, 11, 52},
			wantOp2Tools:   []int{1, 11},
			minOp1Lines:    30000,
			minRemovedMM3:  15000,
			minThroughCell: 100,
			checkMaxThick:  fPtr(18.50),
		},
		{
			dir:            "smw_workstop",
			stlName:        "smw_workstop.stl",
			hatMM:          8.50,
			wantOp1Tools:   []int{1, 11, 52},
			wantOp2Tools:   []int{11},
			minOp1Lines:    20000,
			minRemovedMM3:  40000,
			minThroughCell: 1000,
			checkMaxThick:  fPtr(18.50),
		},
		{
			dir:            "wave_showpiece",
			stlName:        "wave_showpiece.stl",
			extraSTL:       "op2_cradle.stl",
			hatMM:          8.20,
			wantOp1Tools:   []int{1, 11, 20},
			wantOp2Tools:   []int{11},
			minOp1Lines:    100000,
			minRemovedMM3:  20000,
			minThroughCell: 300,
			checkMaxThick:  fPtr(18.93),
		},
	}

	for _, tc := range parts {
		tc := tc
		t.Run(tc.dir, func(t *testing.T) {
			fixtureDir := filepath.Join("..", "testdata", "e2e_parts", tc.dir)
			stlBytes, err := os.ReadFile(filepath.Join(fixtureDir, tc.stlName))
			if err != nil {
				t.Fatalf("read fixture STL: %v", err)
			}
			op1Bytes, err := os.ReadFile(filepath.Join(fixtureDir, "op1_g54.nc"))
			if err != nil {
				t.Fatalf("read fixture op1_g54.nc: %v", err)
			}
			op2Bytes, err := os.ReadFile(filepath.Join(fixtureDir, "op2_g55.nc"))
			if err != nil {
				t.Fatalf("read fixture op2_g55.nc: %v", err)
			}

			// 1. G-code parser preflight on real CamCraft Makera Carvera output (Op 1 + Op 2).
			for _, op := range []struct {
				name      string
				program   []byte
				wantTools []int
				minLines  int
			}{
				{"Op 1 (G54)", op1Bytes, tc.wantOp1Tools, tc.minOp1Lines},
				{"Op 2 (G55)", op2Bytes, tc.wantOp2Tools, 300},
			} {
				rep, err := gcode.Inspect(op.program, gcode.Setup{
					CoordinateSystem: "G54",
					AllowMultiTool:   true,
					TLO:              &zero,
					Limits:           airLimits,
					G92:              []float64{0, 0, 0},
					WorkOffsets: map[string][]float64{
						"G54": {-150, -100, -50},
						"G55": {-150, -100, -50},
					},
				})
				if err != nil {
					t.Fatalf("%s gcode.Inspect error: %v", op.name, err)
				}
				if rep.Lines < op.minLines {
					t.Errorf("%s lines = %d, want >= %d", op.name, rep.Lines, op.minLines)
				}
				for _, issue := range rep.Issues {
					if issue.Code != "tool_change" {
						t.Errorf("%s unexpected inspect issue: %+v", op.name, issue)
					}
				}
				haveTool := map[int]bool{}
				for _, num := range rep.Tools {
					haveTool[num] = true
				}
				for _, want := range op.wantTools {
					if !haveTool[want] {
						t.Errorf("%s missing expected tool T%d in %v", op.name, want, rep.Tools)
					}
				}
			}

			// 2. Import real SolidCraft binary STL(s) and confirm automatic mesh parsing.
			cache := ModelCache{Directory: t.TempDir()}
			model, err := cache.Import(tc.stlName, stlBytes, "", "")
			if err != nil {
				t.Fatalf("ModelCache.Import(%s) failed: %v", tc.stlName, err)
			}
			if !model.MeshAvailable {
				t.Fatalf("expected MeshAvailable=true immediately after importing %s", tc.stlName)
			}
			meshData, err := cache.Mesh(model.ID)
			if err != nil {
				t.Fatalf("ModelCache.Mesh(%s) failed: %v", tc.stlName, err)
			}
			if len(meshData.Meshes) != 1 || len(meshData.Meshes[0].Indices) < 15000 {
				t.Fatalf("unexpected STL mesh size: %d meshes, %d indices", len(meshData.Meshes), len(meshData.Meshes[0].Indices))
			}
			if tc.extraSTL != "" {
				extraBytes, err := os.ReadFile(filepath.Join(fixtureDir, tc.extraSTL))
				if err != nil {
					t.Fatalf("read extra STL %s: %v", tc.extraSTL, err)
				}
				extraModel, err := cache.Import(tc.extraSTL, extraBytes, "", "")
				if err != nil || !extraModel.MeshAvailable {
					t.Fatalf("Import(%s) err=%v meshAvailable=%v", tc.extraSTL, err, extraModel.MeshAvailable)
				}
			}

			// 3. 3D Dexel Cut Simulation + CAD Target Diff against imported SolidCraft STL.
			targetPose := Pose{Position: Vec3{0, 0, tc.hatMM}, Yaw: 0}
			simRes, err := SimulateCut(setup, op1Bytes, CutSimOptions{
				ResolutionMM: 0.75,
				Material:     "6061-T6",
				Tools:        tools,
				DefaultTool:  tools[11],
				TargetPart:   &meshData.Meshes[0],
				TargetPose:   &targetPose,
				ToleranceMM:  0.25,
			})
			if err != nil {
				t.Fatalf("SimulateCut + CAD Diff failed: %v", err)
			}
			if simRes.RemovedVolumeMM3 < tc.minRemovedMM3 {
				t.Errorf("Op 1 removed volume = %.1f mm3, want >= %.1f mm3", simRes.RemovedVolumeMM3, tc.minRemovedMM3)
			}
			if simRes.CADDiff == nil {
				t.Fatal("expected non-nil CADDiff result")
			}
			if simRes.CADDiff.GougeCells != 0 {
				t.Errorf("CAD Target Diff reported %d gouge cells (max %.3f mm), want 0", simRes.CADDiff.GougeCells, simRes.CADDiff.MaxGougeMM)
			}
			t.Logf("%s raw warning counts: %v", tc.dir, simRes.WarningCounts)
			if n := simRes.WarningCounts["excessive_plunge_rate"]; n != 0 {
				t.Errorf("Op 1 CutSim reported %d excessive_plunge_rate warnings", n)
			}
			for _, w := range simRes.Warnings {
				if w.Code == "excessive_plunge_rate" {
					t.Errorf("Op 1 CutSim reported excessive_plunge_rate: %+v", w)
					break
				}
			}

			// 4. XY Skew Rotation (+0.35 deg) on real G-code.
			rotOut, rotRep, err := gcode.RotateGCodeXY(op1Bytes, 0, 0, 0.35)
			if err != nil {
				t.Fatalf("gcode.RotateGCodeXY failed: %v", err)
			}
			if len(rotOut) == 0 || rotRep.RotatedMoves < 10000 {
				t.Errorf("unexpected rotation result: bytes=%d rotated_moves=%d", len(rotOut), rotRep.RotatedMoves)
			}

			// 5. OptiPath Full-Program Feed Optimization across all lines (past 5,000-move cap).
			optRes, err := OptimizeGCodeFeeds(
				setup,
				op1Bytes,
				CutSimOptions{
					ResolutionMM: 1.0,
					Material:     "aluminium_6061",
					Tools:        tools,
					DefaultTool:  tools[11],
				},
				FeedOptimizeOptions{
					Material: "6061-T6",
				},
			)
			if err != nil {
				t.Fatalf("OptimizeGCodeFeeds failed: %v", err)
			}
			if optRes.ModifiedLines < 1000 {
				t.Errorf("OptiPath modified only %d lines, want >= 1000", optRes.ModifiedLines)
			}
			if optRes.OptimizedPeakPowerW > 180.0 {
				t.Errorf("OptiPath OptimizedPeakPowerW = %.1f W, want <= 180.0 W (original %.1f W)", optRes.OptimizedPeakPowerW, optRes.OriginalPeakPowerW)
			}
			t.Logf("%s after-OptiPath warning counts: %v", tc.dir, optRes.AfterSim.WarningCounts)
			for _, zeroCode := range []string{
				"excessive_plunge_rate",
				"spindle_power_limit",
				"excessive_mrr",
				"excessive_depth_of_cut",
				"excessive_deflection",
				"excessive_chip_load",
				"depth_exceeds_flute_length",
				"rapid_in_stock",
				"through_cut_into_parallels",
			} {
				if n := optRes.AfterSim.WarningCounts[zeroCode]; n != 0 {
					t.Errorf("OptiPath AfterSim reported %d %s warnings, want 0", n, zeroCode)
				}
			}
			if n := optRes.AfterSim.WarningCounts["corner_engagement_spike"]; n > 100 {
				t.Errorf("OptiPath AfterSim corner_engagement_spike = %d, want <= 100", n)
			}

			// 6. Multi-Op In-Process Stock Breakthrough (Op 1 -> Flip X -> Op 2).
			ips := NewTwoSidedFromDexel(simRes.Grid)
			flipped, err := FlipTwoSidedStock(ips, "X")
			if err != nil {
				t.Fatalf("FlipTwoSidedStock(X) failed: %v", err)
			}
			op2Res, err := SimulateOp2Cut(setup, flipped, op2Bytes, CutSimOptions{
				ResolutionMM: 0.75,
				Material:     "aluminum_6061",
				Tools:        tools,
				DefaultTool:  tools[11],
			})
			if err != nil {
				t.Fatalf("SimulateOp2Cut failed: %v", err)
			}
			if op2Res.ThroughCutCells < tc.minThroughCell {
				t.Errorf("Op 2 through_cut_cells = %d, want >= %d", op2Res.ThroughCutCells, tc.minThroughCell)
			}
			if tc.checkMaxThick != nil && math.Abs(op2Res.MaxPartThicknessMM-*tc.checkMaxThick) > 0.15 {
				t.Errorf("Op 2 max_part_thickness_mm = %.2f, want %.2f ± 0.15 mm", op2Res.MaxPartThicknessMM, *tc.checkMaxThick)
			}
		})
	}
}
