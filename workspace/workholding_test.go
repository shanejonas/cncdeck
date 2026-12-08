package workspace

import (
	"cncdeck/gcode"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestWorkholdingPresetsCatalog(t *testing.T) {
	presets := WorkholdingPresets()
	want := map[string]struct {
		kind string
		size Vec3
	}{
		"smw_toe_clamp": {"toe_clamp", Vec3{38, 25, 12}},
		"step_clamp":    {"step_clamp", Vec3{65, 24, 28}},
		"locating_pin":  {"locating_pin", Vec3{12, 12, 18}},
		"spoilboard":    {"spoilboard", Vec3{300, 200, 12}},
		"tape_bed":      {"tape_bed", Vec3{200, 150, 0.5}},
		"soft_jaw_pair": {"soft_jaw", Vec3{100, 25, 30}},
	}
	if len(presets) != len(want) {
		t.Fatalf("got %d presets, want %d", len(presets), len(want))
	}
	for _, p := range presets {
		expected, ok := want[p.ID]
		if !ok {
			t.Fatalf("unexpected preset ID %q", p.ID)
		}
		if p.Kind != expected.kind {
			t.Fatalf("preset %q: got kind %q, want %q", p.ID, p.Kind, expected.kind)
		}
		for i := 0; i < 3; i++ {
			closeTo(t, p.Size[i], expected.size[i])
		}
		if !ValidFixtureKind(p.Kind) {
			t.Fatalf("preset %q has invalid kind %q", p.ID, p.Kind)
		}
		if _, found := WorkholdingPresetByID(p.ID); !found {
			t.Fatalf("WorkholdingPresetByID(%q) returned false", p.ID)
		}
	}
}

func TestSnapFixtureToSMWBoltHole(t *testing.T) {
	// Verify M6-X073-Y171 exists in the SMW catalog and snaps XY while preserving Z and yaw.
	item, err := NewFixtureFromPreset("smw_toe_clamp", "clamp-fl", Pose{Position: Vec3{10, 10, 17.8}, Yaw: 45}, "M6-X073-Y171")
	if err != nil {
		t.Fatalf("NewFixtureFromPreset failed: %v", err)
	}
	closeTo(t, item.Pose.Position[0], 73)
	closeTo(t, item.Pose.Position[1], 171)
	closeTo(t, item.Pose.Position[2], 17.8)
	closeTo(t, item.Pose.Yaw, 45)
	if item.BoltHoleID != "M6-X073-Y171" {
		t.Fatalf("got BoltHoleID %q, want M6-X073-Y171", item.BoltHoleID)
	}

	if _, err := NewFixtureFromPreset("smw_toe_clamp", "bad-hole", Pose{Position: Vec3{0, 0, 17.8}}, "M6-X999-Y999"); err == nil {
		t.Fatal("expected error for unknown SMW M6 bolt hole")
	}
}

func TestSetupFixturesValidationAndBackwardCompatibility(t *testing.T) {
	// Legacy Setup JSON without "fixtures" field must unmarshal and validate cleanly.
	def := Default()
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"fixtures"`) {
		t.Fatalf("empty fixtures slice should be omitted from JSON: %s", raw)
	}
	var roundTrip Setup
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if err := roundTrip.Validate(); err != nil {
		t.Fatalf("legacy setup JSON failed validation: %v", err)
	}

	// All 8 fixture kinds with optional ModelID and BoltHoleID validate cleanly.
	validSHA := strings.Repeat("a", 64)
	kinds := []string{"toe_clamp", "step_clamp", "spoilboard", "tape_bed", "locating_pin", "soft_jaw", "custom_vise", "custom_mesh"}
	s := Default()
	for i, kind := range kinds {
		item := FixtureItem{
			ID:      fmt.Sprintf("fix-%d", i+1),
			Name:    "Fixture " + kind,
			Kind:    kind,
			Pose:    Pose{Position: Vec3{50 + float64(i)*10, 50, 17.8}, Yaw: 15},
			Size:    Vec3{30, 20, 12},
			ModelID: validSHA,
			Notes:   "verified placement note",
		}
		if kind == "toe_clamp" {
			item.BoltHoleID = "M6-X073-Y171"
		}
		s.Fixtures = append(s.Fixtures, item)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("valid fixtures failed validation: %v", err)
	}

	// Reject > 32 fixtures.
	tooMany := Default()
	for i := 0; i < MaxFixtures+1; i++ {
		tooMany.Fixtures = append(tooMany.Fixtures, FixtureItem{
			ID:   fmt.Sprintf("f-%d", i),
			Name: "Clamp",
			Kind: "toe_clamp",
			Pose: Pose{Position: Vec3{50, 50, 17.8}},
			Size: Vec3{38, 25, 12},
		})
	}
	if err := tooMany.Validate(); err == nil {
		t.Fatal("expected error for more than 32 fixtures")
	}

	// Reject invalid cases.
	badCases := []struct {
		name string
		fix  []FixtureItem
	}{
		{
			name: "duplicate id",
			fix: []FixtureItem{
				{ID: "dup", Name: "A", Kind: "toe_clamp", Pose: Pose{Position: Vec3{10, 10, 17.8}}, Size: Vec3{10, 10, 10}},
				{ID: "dup", Name: "B", Kind: "step_clamp", Pose: Pose{Position: Vec3{30, 10, 17.8}}, Size: Vec3{10, 10, 10}},
			},
		},
		{
			name: "blank id",
			fix:  []FixtureItem{{ID: "   ", Name: "A", Kind: "toe_clamp", Size: Vec3{10, 10, 10}}},
		},
		{
			name: "id too long",
			fix:  []FixtureItem{{ID: strings.Repeat("x", 81), Name: "A", Kind: "toe_clamp", Size: Vec3{10, 10, 10}}},
		},
		{
			name: "empty name",
			fix:  []FixtureItem{{ID: "f1", Name: "", Kind: "toe_clamp", Size: Vec3{10, 10, 10}}},
		},
		{
			name: "unsupported kind",
			fix:  []FixtureItem{{ID: "f1", Name: "A", Kind: "magnetic_chuck", Size: Vec3{10, 10, 10}}},
		},
		{
			name: "non-positive size",
			fix:  []FixtureItem{{ID: "f1", Name: "A", Kind: "toe_clamp", Size: Vec3{10, 0, 10}}},
		},
		{
			name: "oversized dimension",
			fix:  []FixtureItem{{ID: "f1", Name: "A", Kind: "spoilboard", Size: Vec3{1001, 200, 12}}},
		},
		{
			name: "unknown bolt hole",
			fix:  []FixtureItem{{ID: "f1", Name: "A", Kind: "toe_clamp", Size: Vec3{38, 25, 12}, BoltHoleID: "M6-X000-Y000"}},
		},
		{
			name: "bad model id",
			fix:  []FixtureItem{{ID: "f1", Name: "A", Kind: "custom_mesh", Size: Vec3{38, 25, 12}, ModelID: "not-a-sha256"}},
		},
		{
			name: "notes too long",
			fix:  []FixtureItem{{ID: "f1", Name: "A", Kind: "toe_clamp", Size: Vec3{38, 25, 12}, Notes: strings.Repeat("n", 501)}},
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			s := Default()
			s.Fixtures = tc.fix
			if err := s.Validate(); err == nil {
				t.Fatalf("case %q: expected validation error, got nil", tc.name)
			}
		})
	}
}

func TestObstaclesAndClearanceRespectFixtures(t *testing.T) {
	s := Default()
	s.Vises = nil
	s.Stock.Removed = true
	s.WorkOrigin = Pose{Position: Vec3{0, 0, 17.8}}

	clamp, err := NewFixtureFromPreset("smw_toe_clamp", "clamp-1", Pose{Position: Vec3{0, 0, 17.8}, Yaw: 0}, "M6-X073-Y171")
	if err != nil {
		t.Fatal(err)
	}
	s.Fixtures = []FixtureItem{clamp}

	obs := Obstacles(s)
	found := false
	for _, b := range obs {
		if b.Name == clamp.Name {
			found = true
			minB, maxB := b.Bounds()
			// Centered at (73, 171), size 38 x 25 x 12 starting at Z=17.8.
			closeTo(t, minB[0], 73-19)
			closeTo(t, maxB[0], 73+19)
			closeTo(t, minB[1], 171-12.5)
			closeTo(t, maxB[1], 171+12.5)
			closeTo(t, minB[2], 17.8)
			closeTo(t, maxB[2], 29.8)
		}
	}
	if !found {
		t.Fatalf("Obstacles(s) did not include fixture %q", clamp.Name)
	}

	// Toolpath passing through (73, 171) at Z=5 above plate (Z=22.8 plate) must report overlap with the toe clamp.
	prog := "G21 G90 G17 G54\nG0 X40 Y171 Z5\nG1 X110 Y171 Z5 F500\nM30\n"
	rep, err := gcode.Inspect([]byte(prog), gcode.Setup{
		IncludeMoves:     true,
		Units:            "mm",
		DistanceMode:     "G90",
		Plane:            "G17",
		CoordinateSystem: "G54",
		MachinePosition:  []float64{40, 171, 20},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
		G92:              []float64{0, 0, 0},
		TLO:              floatPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	clearance := CheckProgramMoves(s, rep, ClearanceOptions{
		Tool: &ToolEnvelope{Diameter: 6, Stickout: 18, HolderDiameter: 20, HolderLength: 25},
	})
	hitClamp := false
	for _, issue := range clearance.Issues {
		if issue.Obstacle == clamp.Name {
			hitClamp = true
		}
	}
	if !hitClamp {
		t.Fatalf("CheckProgramMoves did not detect collision with fixture %q; issues=%+v", clamp.Name, clearance.Issues)
	}
}
