package carvera

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cncdeck/workspace"
)

func float64Ptr(v float64) *float64 { return &v }

func TestCamCraftExportDefaultsOffline(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cncdeck.db")
	c, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	bundle, err := c.ExportCamCraft(context.Background())
	if err != nil {
		t.Fatalf("ExportCamCraft failed on default offline controller: %v", err)
	}

	if bundle.Context.WCS != "G54" {
		t.Fatalf("WCS = %q, want G54", bundle.Context.WCS)
	}
	if bundle.Context.WorkspaceRevision != 0 {
		t.Fatalf("WorkspaceRevision = %d, want 0", bundle.Context.WorkspaceRevision)
	}
	if bundle.Context.FixtureFilename != "fixtures-rev0.stl" {
		t.Fatalf("FixtureFilename = %q, want fixtures-rev0.stl", bundle.Context.FixtureFilename)
	}
	if bundle.Context.ToolCount != 0 {
		t.Fatalf("ToolCount = %d, want 0 (probes 0 and 999990 must be skipped)", bundle.Context.ToolCount)
	}
	if bundle.Context.ExportedAt.IsZero() {
		t.Fatal("expected non-zero ExportedAt")
	}

	// Verify machine.mch schema and Carvera Air default travels/feeds.
	var mch map[string]any
	if err := json.Unmarshal(bundle.MachineMCH, &mch); err != nil {
		t.Fatalf("invalid machine.mch JSON: %v", err)
	}
	general := mch["general"].(map[string]any)
	if general["model"] != "Makera Carvera Air (CNCdeck)" || general["vendor"] != "Makera" || general["kind"] != "mill" {
		t.Fatalf("unexpected machine.mch general section: %+v", general)
	}
	kin := mch["kinematics"].(map[string]any)["default"].(map[string]any)
	base := kin["parts"].([]any)[0].(map[string]any)
	col := base["parts"].([]any)[0].(map[string]any)
	ram := col["parts"].([]any)[0].(map[string]any)
	sld := ram["parts"].([]any)[0].(map[string]any)
	head := base["parts"].([]any)[1].(map[string]any)

	checkTravel := func(part map[string]any, name string, wantSpan float64) {
		t.Helper()
		if part["name"] != name {
			t.Fatalf("part name = %v, want %s", part["name"], name)
		}
		tr := part["travel"].(map[string]any)
		if tr["min"].(float64) != -wantSpan || tr["max"].(float64) != wantSpan {
			t.Fatalf("axis %s travel = [%v, %v], want [%v, %v]", name, tr["min"], tr["max"], -wantSpan, wantSpan)
		}
	}
	checkTravel(col, "Z", 121.0)
	checkTravel(ram, "Y", 212.0)
	checkTravel(sld, "X", 302.0)

	spindle := head["spindle"].(map[string]any)
	if spindle["max_speed"].(float64) != 13000.0 || spindle["power"].(float64) != 0.2 {
		t.Fatalf("unexpected spindle: %+v", spindle)
	}
	coolants, ok := head["tool_station"].(map[string]any)["coolants"].([]any)
	if !ok || len(coolants) != 0 {
		t.Fatalf("expected empty JSON array for coolants, got %#v", head["tool_station"])
	}

	ctrlParts := mch["controller"].(map[string]any)["synced_configuration"].(map[string]any)["parts"].(map[string]any)
	if ctrlParts["X"].(map[string]any)["max_rapid_speed"].(float64) != 3000.0 ||
		ctrlParts["Y"].(map[string]any)["max_rapid_speed"].(float64) != 3000.0 ||
		ctrlParts["Z"].(map[string]any)["max_rapid_speed"].(float64) != 2000.0 {
		t.Fatalf("unexpected default axis speeds: %+v", ctrlParts)
	}

	// Verify tools.camtools schema with empty tools slice (not null).
	var toolsDoc map[string]any
	if err := json.Unmarshal(bundle.ToolsCamTools, &toolsDoc); err != nil {
		t.Fatalf("invalid tools.camtools JSON: %v", err)
	}
	if toolsDoc["format"] != "camcraft-tools" || toolsDoc["version"].(float64) != 1 || toolsDoc["units"] != "mm" {
		t.Fatalf("unexpected tools.camtools header: %+v", toolsDoc)
	}
	if list, ok := toolsDoc["tools"].([]any); !ok || len(list) != 0 {
		t.Fatalf("expected empty tools array, got %#v", toolsDoc["tools"])
	}

	// Verify binary STL byte count == 84 + 50*triangles.
	triCount := binary.LittleEndian.Uint32(bundle.FixturesSTL[80:84])
	if triCount != bundle.FixtureSummary.TriangleCount || len(bundle.FixturesSTL) != 84+50*int(triCount) {
		t.Fatalf("STL mismatch: len=%d header_tris=%d summary_tris=%d", len(bundle.FixturesSTL), triCount, bundle.FixtureSummary.TriangleCount)
	}
}

func TestCamCraftExportEndToEndProfileToolsMeasurementsAndWrite(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cncdeck.db")
	c, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// 1. Add a fixture clamp and save workspace to increment revision to 1.
	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	clamp, err := workspace.NewFixtureFromPreset("smw_toe_clamp", "clamp-1", workspace.Pose{Position: workspace.Vec3{60, 60, 17.8}}, "")
	if err != nil {
		t.Fatal(err)
	}
	setup.Fixtures = append(setup.Fixtures, clamp)
	setup, err = c.SaveWorkspace(setup)
	if err != nil {
		t.Fatal(err)
	}
	if setup.Revision != 1 {
		t.Fatalf("expected revision 1 after save, got %d", setup.Revision)
	}

	// 2. Save a MachineProfile with custom travel limits and max feeds.
	profile := MachineProfile{
		Target:      c.store.target,
		Protocol:    "community",
		Model:       "CA1,1",
		Firmware:    "2.2.0c",
		Fingerprint: "deadbeef01234567",
		Axes: map[string]AxisLimits{
			"X": {Minimum: float64Ptr(-305.0), Maximum: float64Ptr(0.0), MaxFeed: float64Ptr(3200.0)},
			"Y": {Minimum: float64Ptr(-215.0), Maximum: float64Ptr(0.0), MaxFeed: float64Ptr(3100.0)},
			"Z": {Minimum: float64Ptr(-125.0), Maximum: float64Ptr(0.0), MaxFeed: float64Ptr(2200.0)},
		},
		Settings: map[string]string{
			"spindle.default_rpm": "11000",
		},
	}
	c.mu.Lock()
	if err := c.store.setSetting("profile", profile); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()

	// 3. Persist a completed StockReading for revision 1 with measured spans & G54.
	g54Machine := workspace.Vec3{-200.0, -140.0, -55.0}
	xSpan := 119.85
	ySpan := 79.92
	reading := StockReading{
		Plan: StockReview{
			Revision: setup.Revision,
			ProbeTLO: -20.0,
			Plate:    workspace.Pose{Position: workspace.Vec3{-293.0, -211.0, -138.2}, Yaw: 0},
		},
		G54:   &g54Machine,
		XSpan: &xSpan,
		YSpan: &ySpan,
	}
	readingJSON, err := json.Marshal(reading)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{
		ID:              newID(),
		Kind:            "stock-reading",
		RequestedAction: "locate stock",
		State:           "completed",
		Result:          readingJSON,
	}
	c.mu.Lock()
	if err := c.persist(&rec); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()

	// 4. Add cutters T3 (endmill), T5 (ballnose), T7 (chamfer), T9 (drill).
	cutters := []ToolDefinition{
		{
			Number:           3,
			Name:             "1/8 in 2F Flat Endmill",
			Kind:             "endmill",
			DiameterMM:       3.175,
			FluteLengthMM:    12.0,
			StickoutMM:       30.0,
			Flutes:           2,
			CornerRadiusMM:   0.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   30.0,
			Material:         "carbide",
		},
		{
			Number:           5,
			Name:             "4 mm Ballnose",
			Kind:             "ballnose",
			DiameterMM:       4.0,
			FluteLengthMM:    10.0,
			StickoutMM:       24.0,
			Flutes:           2,
			CornerRadiusMM:   2.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "carbide",
		},
		{
			Number:           7,
			Name:             "90 deg Chamfer",
			Kind:             "chamfer",
			DiameterMM:       6.0,
			FluteLengthMM:    6.0,
			StickoutMM:       20.0,
			Flutes:           2,
			CornerRadiusMM:   0.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "carbide",
		},
		{
			Number:           8,
			Name:             "M6x1 Single-Form Threadmill",
			Kind:             "threadmill",
			DiameterMM:       4.8,
			FluteLengthMM:    12.0,
			StickoutMM:       25.0,
			Flutes:           3,
			CornerRadiusMM:   0.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "carbide",
			PitchMM:          1.0,
			TipAngleDeg:      60.0,
			SingleForm:       true,
		},
		{
			Number:           9,
			Name:             "3.3 mm Twist Drill",
			Kind:             "drill",
			DiameterMM:       3.3,
			FluteLengthMM:    25.0,
			StickoutMM:       35.0,
			Flutes:           2,
			CornerRadiusMM:   0.0,
			HolderDiameterMM: 16.0,
			HolderLengthMM:   25.0,
			Material:         "hss",
		},
	}
	for _, tool := range cutters {
		if _, err := c.UpsertTool(tool); err != nil {
			t.Fatalf("UpsertTool(T%d) failed: %v", tool.Number, err)
		}
	}

	if got := mapCamCraftToolKind("threadmill", true); got != "thread_mill_single" {
		t.Fatalf("mapCamCraftToolKind(threadmill, true) = %q, want thread_mill_single", got)
	}
	if got := mapCamCraftToolKind("threadmill", false); got != "thread_mill" {
		t.Fatalf("mapCamCraftToolKind(threadmill, false) = %q, want thread_mill", got)
	}

	// 5. Run ExportCamCraft and ExportWorkspaceFixturesSTL.
	bundle, err := c.ExportCamCraft(context.Background())
	if err != nil {
		t.Fatalf("ExportCamCraft failed: %v", err)
	}

	stlDirect, sumDirect, err := c.ExportWorkspaceFixturesSTL()
	if err != nil {
		t.Fatalf("ExportWorkspaceFixturesSTL failed: %v", err)
	}
	if !bytes.Equal(stlDirect, bundle.FixturesSTL) || sumDirect.TriangleCount != bundle.FixtureSummary.TriangleCount {
		t.Fatal("ExportWorkspaceFixturesSTL output differs from ExportCamCraft bundle STL")
	}

	// Verify context.json fields.
	if bundle.Context.WorkspaceRevision != 1 {
		t.Fatalf("WorkspaceRevision = %d, want 1", bundle.Context.WorkspaceRevision)
	}
	if bundle.Context.FixtureFilename != "fixtures-rev1.stl" {
		t.Fatalf("FixtureFilename = %q, want fixtures-rev1.stl", bundle.Context.FixtureFilename)
	}
	if bundle.Context.ToolCount != 5 {
		t.Fatalf("ToolCount = %d, want 5", bundle.Context.ToolCount)
	}
	if bundle.Context.ProfileFingerprint != "deadbeef01234567" {
		t.Fatalf("ProfileFingerprint = %q, want deadbeef01234567", bundle.Context.ProfileFingerprint)
	}
	if bundle.Context.MeasuredXSpanMM == nil || math.Abs(*bundle.Context.MeasuredXSpanMM-119.85) > 1e-6 {
		t.Fatalf("MeasuredXSpanMM = %v, want 119.85", bundle.Context.MeasuredXSpanMM)
	}
	if bundle.Context.MeasuredYSpanMM == nil || math.Abs(*bundle.Context.MeasuredYSpanMM-79.92) > 1e-6 {
		t.Fatalf("MeasuredYSpanMM = %v, want 79.92", bundle.Context.MeasuredYSpanMM)
	}
	// Expected G54 plate origin:
	// zero = (-200, -140, -55 + (-20)) = (-200, -140, -75)
	// plate.Inverse(zero) = (-200 - (-293), -140 - (-211), -75 - (-138.2)) = (93, 71, 63.2)
	wantOrigin := workspace.Vec3{93.0, 71.0, 63.2}
	for i := 0; i < 3; i++ {
		if math.Abs(bundle.Context.G54PlateOriginMM[i]-wantOrigin[i]) > 1e-6 {
			t.Fatalf("G54PlateOriginMM = %v, want %v", bundle.Context.G54PlateOriginMM, wantOrigin)
		}
	}

	// Verify profile-derived travels and feeds in machine.mch.
	var mch camCraftMachineFile
	if err := json.Unmarshal(bundle.MachineMCH, &mch); err != nil {
		t.Fatalf("unmarshal machine.mch: %v", err)
	}
	col := mch.Kinematics.Default.Parts[0].Parts[0]
	ram := col.Parts[0]
	sld := ram.Parts[0]
	if col.Travel.Max != 125.0 || ram.Travel.Max != 215.0 || sld.Travel.Max != 305.0 {
		t.Fatalf("unexpected profile travels: Z=%+v Y=%+v X=%+v", col.Travel, ram.Travel, sld.Travel)
	}
	if mch.Controller.SyncedConfiguration.Parts["X"].MaxRapidSpeed != 3200.0 ||
		mch.Controller.SyncedConfiguration.Parts["Y"].MaxRapidSpeed != 3100.0 ||
		mch.Controller.SyncedConfiguration.Parts["Z"].MaxRapidSpeed != 2200.0 {
		t.Fatalf("unexpected profile feeds: %+v", mch.Controller.SyncedConfiguration.Parts)
	}

	// Verify tools.camtools entries.
	var toolsFile camCraftToolsFile
	if err := json.Unmarshal(bundle.ToolsCamTools, &toolsFile); err != nil {
		t.Fatalf("unmarshal tools.camtools: %v", err)
	}
	if len(toolsFile.Tools) != 5 {
		t.Fatalf("got %d tools, want 5", len(toolsFile.Tools))
	}
	t3 := toolsFile.Tools[0]
	if t3.Number != 3 || t3.Name != "T3 · 1/8 in 2F Flat Endmill" || t3.Definition.Kind != "end_mill" ||
		t3.Definition.ShankLen != 18.0 || t3.Definition.RPM != 11000.0 || t3.Definition.MaterialGroup != "aluminum" {
		t.Fatalf("unexpected T3 entry: %+v", t3)
	}
	if toolsFile.Tools[1].Definition.Kind != "ball_nose" || toolsFile.Tools[1].Definition.NoseRadius != 2.0 {
		t.Fatalf("unexpected T5 entry: %+v", toolsFile.Tools[1])
	}
	if toolsFile.Tools[2].Definition.Kind != "taper" || toolsFile.Tools[2].Definition.TipAngle != 90.0 {
		t.Fatalf("unexpected T7 entry: %+v", toolsFile.Tools[2])
	}
	if toolsFile.Tools[3].Definition.Kind != "thread_mill_single" || toolsFile.Tools[3].Definition.Pitch != 1.0 || toolsFile.Tools[3].Definition.TipAngle != 60.0 {
		t.Fatalf("unexpected T8 entry: %+v", toolsFile.Tools[3])
	}
	if toolsFile.Tools[4].Definition.Kind != "drill" || toolsFile.Tools[4].Definition.TipAngle != 118.0 || toolsFile.Tools[4].Definition.ToolMaterial != "hss" {
		t.Fatalf("unexpected T9 entry: %+v", toolsFile.Tools[4])
	}

	// 6. Write bundle to disk and verify all 4 files.
	outDir := filepath.Join(t.TempDir(), "camcraft-export")
	written, err := WriteCamCraftBundle(outDir, bundle)
	if err != nil {
		t.Fatalf("WriteCamCraftBundle failed: %v", err)
	}
	if len(written) != 4 {
		t.Fatalf("wrote %d files, want 4: %v", len(written), written)
	}
	expected := map[string][]byte{
		"machine.mch":       bundle.MachineMCH,
		"tools.camtools":    bundle.ToolsCamTools,
		"fixtures-rev1.stl": bundle.FixturesSTL,
		"context.json":      bundle.ContextJSON,
	}
	for name, wantData := range expected {
		gotData, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatalf("reading written %s failed: %v", name, err)
		}
		if !bytes.Equal(gotData, wantData) {
			t.Fatalf("written %s contents do not match bundle bytes", name)
		}
	}

	// 7. Error checks: cancelled context and unsafe output filename.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.ExportCamCraft(cancelledCtx); err == nil {
		t.Fatal("expected error for cancelled context")
	}
	badBundle := bundle
	badBundle.Context.FixtureFilename = "../escape.stl"
	if _, err := WriteCamCraftBundle(outDir, badBundle); err == nil {
		t.Fatal("expected error for path-traversal fixture filename")
	}
	if _, err := WriteCamCraftBundle("", bundle); err == nil {
		t.Fatal("expected error for empty output directory")
	}
}

func TestInferThreadMillPitchMMAndZeroPitchExport(t *testing.T) {
	cases := []struct {
		name string
		dia  float64
		want float64
	}{
		{"Makera M3 Threadmill (d2.42x9mm)", 2.42, 0.5},
		{"Makera M4 Threadmill (d3.15x12mm)", 3.15, 0.7},
		{"Makera M5 Threadmill (d4.0x15mm)", 4.0, 0.8},
		{"M6 Single Form", 4.8, 1.0},
		{"M10x1.5 Threadmill", 8.0, 1.5},
		{"M12 Threadmill", 9.0, 1.75},
		{"Unnamed small threadmill", 2.4, 0.5},
		{"Unnamed medium threadmill", 4.0, 0.8},
	}
	for _, tc := range cases {
		got := inferThreadMillPitchMM(tc.name, tc.dia)
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("inferThreadMillPitchMM(%q, %.2f) = %.2f, want %.2f", tc.name, tc.dia, got, tc.want)
		}
	}

	// Verify buildCamCraftTools never exports pitch <= 0 for threadmills.
	tools := []ToolDefinition{
		{Number: 50, Name: "Makera M3 Threadmill (d2.42x9mm)", Kind: "threadmill", DiameterMM: 2.42, FluteLengthMM: 9, StickoutMM: 19, Flutes: 3, SingleForm: true, PitchMM: 0},
		{Number: 51, Name: "Makera M4 Threadmill (d3.15x12mm)", Kind: "threadmill", DiameterMM: 3.15, FluteLengthMM: 12, StickoutMM: 19, Flutes: 3, SingleForm: true, PitchMM: 0},
		{Number: 52, Name: "Makera M5 Threadmill (d4.0x15mm)", Kind: "threadmill", DiameterMM: 4.0, FluteLengthMM: 15, StickoutMM: 19, Flutes: 3, SingleForm: true, PitchMM: 0},
		{Number: 53, Name: "Custom Fine Pitch Threadmill", Kind: "threadmill", DiameterMM: 4.0, FluteLengthMM: 12, StickoutMM: 19, Flutes: 3, SingleForm: true, PitchMM: 0.5},
	}
	raw, count, err := buildCamCraftTools(tools, "aluminum_6061", nil)
	if err != nil {
		t.Fatalf("buildCamCraftTools failed: %v", err)
	}
	if count != 4 {
		t.Fatalf("count = %d, want 4", count)
	}
	var doc camCraftToolsFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal tools.camtools: %v", err)
	}
	wantPitches := map[int]float64{50: 0.5, 51: 0.7, 52: 0.8, 53: 0.5}
	for _, entry := range doc.Tools {
		want := wantPitches[entry.Number]
		if math.Abs(entry.Definition.Pitch-want) > 1e-9 {
			t.Errorf("T%d pitch = %.3f, want %.3f", entry.Number, entry.Definition.Pitch, want)
		}
	}
}

func TestCamCraftExport270VisePlateAlignedStockAndLegacyMigration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cncdeck.db")
	c, err := Open(context.Background(), Config{Database: dbPath, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Build a 270° vise setup clamping a 64 mm (Plate X) x 76.5 mm (Plate Y) x 28.15 mm (Z) stock.
	s, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	yaw := 270.0
	p, err := workspace.PreviewJaws(workspace.JawRequest{
		Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181", Rotation: &yaw,
	})
	if err != nil {
		t.Fatal(err)
	}
	p.Setup.Stock.Size = workspace.Vec3{64.0, 76.5, 28.15}
	p, err = workspace.PreviewJaws(workspace.JawRequest{
		Setup: p.Setup, ViseID: "vise-1", Action: "place-stock",
	})
	if err != nil {
		t.Fatal(err)
	}
	adj, err := workspace.SearchJaws(workspace.JawSearch{
		Setup: p.Setup, ViseID: "vise-1", Mode: "adjustable", StockSize: p.Setup.Stock.Size,
	})
	if err != nil || len(adj.Candidates) == 0 {
		t.Fatalf("SearchJaws 270° failed: err=%v problems=%v", err, adj.Problems)
	}
	p.Setup.Vises[0].Jaws.Adjustable = adj.Candidates[0].Adjustable
	saved, err := c.SaveWorkspace(p.Setup)
	if err != nil {
		t.Fatalf("SaveWorkspace failed: %v", err)
	}

	// Simulate an older persisted state.db record with swapped Stock.Size + Stock.Pose.Yaw=270.
	legacy := saved
	legacy.Stock.Size = workspace.Vec3{76.5, 64.0, 28.15}
	legacy.Stock.Pose.Yaw = 270.0
	c.mu.Lock()
	if err := c.store.setSetting("workspace", legacy); err != nil {
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()

	// Loading via Workspace() and ExportCamCraft() must normalize to Plate [64, 76.5, 28.15] with Yaw=0.
	loaded, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Stock.Pose.Yaw != 0 ||
		math.Abs(loaded.Stock.Size[0]-64.0) > 1e-6 ||
		math.Abs(loaded.Stock.Size[1]-76.5) > 1e-6 ||
		math.Abs(loaded.Stock.Size[2]-28.15) > 1e-6 {
		t.Fatalf("normalized Workspace Stock = size=%v yaw=%.3f, want [64 76.5 28.15] yaw=0",
			loaded.Stock.Size, loaded.Stock.Pose.Yaw)
	}

	bundle, err := c.ExportCamCraft(context.Background())
	if err != nil {
		t.Fatalf("ExportCamCraft failed: %v", err)
	}
	if math.Abs(bundle.Context.StockSizeMM[0]-64.0) > 1e-6 ||
		math.Abs(bundle.Context.StockSizeMM[1]-76.5) > 1e-6 ||
		math.Abs(bundle.Context.StockSizeMM[2]-28.15) > 1e-6 {
		t.Fatalf("CamCraft StockSizeMM = %v, want [64 76.5 28.15]", bundle.Context.StockSizeMM)
	}

	// Verify the exported fixture STL smooth insert inner faces in G54 X span exactly [0, 64.0] mm.
	origin, err := workspace.DefaultWorkOriginInPlate(loaded)
	if err != nil {
		t.Fatal(err)
	}
	var fixedInsertMinX, adjInsertMaxX float64
	foundFixed, foundAdj := false, false
	for _, box := range workspace.Obstacles(loaded) {
		if box.Name == "vise-1 fixed-insert" {
			lo, _ := box.Bounds()
			fixedInsertMinX = origin.Inverse(lo)[0]
			foundFixed = true
		}
		if box.Name == "vise-1 adjustable-insert" {
			_, hi := box.Bounds()
			adjInsertMaxX = origin.Inverse(hi)[0]
			foundAdj = true
		}
	}
	if !foundFixed || !foundAdj {
		t.Fatalf("missing insert obstacles in setup: fixed=%v adj=%v", foundFixed, foundAdj)
	}
	gapX := fixedInsertMinX - adjInsertMaxX
	if math.Abs(adjInsertMaxX-0.0) > 0.1 || math.Abs(fixedInsertMinX-64.0) > 0.1 || math.Abs(gapX-64.0) > 0.1 {
		t.Fatalf("exported fixture insert gap in G54 X = [%.3f, %.3f] (span %.3f mm), want [0, 64.0] (span 64.0 mm)",
			adjInsertMaxX, fixedInsertMinX, gapX)
	}
}
