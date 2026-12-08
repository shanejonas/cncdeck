package workspace

import (
	"errors"
	"fmt"
	"strings"
)

const (
	MaxFixtures        = 32
	maxFixtureDimMM    = 1000.0
	maxFixtureIDLen    = 80
	maxFixtureNameLen  = 120
	maxFixtureNotesLen = 500
)

// FixtureItem describes a non-vise workholding component (clamp, pin,
// spoilboard, tape bed, soft jaw, or custom CAD fixture) placed on the plate.
// Pose specifies the plate-relative bottom-center origin of the item.
type FixtureItem struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Pose       Pose   `json:"pose"`
	Size       Vec3   `json:"size"`
	BoltHoleID string `json:"bolt_hole_id,omitempty"`
	ModelID    string `json:"model_id,omitempty"`
	Notes      string `json:"notes,omitempty"`
}

// FixturePreset defines default dimensions and metadata for common Carvera Air
// and SMW workholding hardware.
type FixturePreset struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Size        Vec3   `json:"size"`
	RequiresM6  bool   `json:"requires_m6_hole,omitempty"`
	Description string `json:"description"`
	Notes       string `json:"notes,omitempty"`
}

// ValidFixtureKind reports whether kind is one of the eight supported
// workholding item categories.
func ValidFixtureKind(kind string) bool {
	switch kind {
	case "toe_clamp", "step_clamp", "spoilboard", "tape_bed", "locating_pin", "soft_jaw", "custom_vise", "custom_mesh":
		return true
	default:
		return false
	}
}

// WorkholdingPresets returns standard Carvera Air / SMW workholding presets
// with nominal millimeter dimensions.
func WorkholdingPresets() []FixturePreset {
	return []FixturePreset{
		{
			ID:          "smw_toe_clamp",
			Name:        "SMW M6 Low-Profile Toe Clamp",
			Kind:        "toe_clamp",
			Size:        Vec3{38, 25, 12},
			RequiresM6:  true,
			Description: "Low-profile M6 toe clamp for securing plate stock directly to the SMW fixture plate.",
			Notes:       "Nominal envelope 38 x 25 x 12 mm; confirm fastener head clearance above clamp top.",
		},
		{
			ID:          "step_clamp",
			Name:        "M6 Step Clamp Assembly",
			Kind:        "step_clamp",
			Size:        Vec3{65, 24, 28},
			RequiresM6:  true,
			Description: "Stepped strap clamp, stud, and nut assembly for tall or irregular workpieces.",
			Notes:       "Nominal envelope 65 x 24 x 28 mm; verify actual stud height above the strap.",
		},
		{
			ID:          "locating_pin",
			Name:        "SMW M6 Dowel / Work Stop Pin",
			Kind:        "locating_pin",
			Size:        Vec3{12, 12, 18},
			RequiresM6:  true,
			Description: "M6 locating dowel or repeatable work-stop pin threaded into the SMW fixture plate.",
			Notes:       "Nominal envelope 12 x 12 x 18 mm; keep rapid and lead-in paths clear of the pin top.",
		},
		{
			ID:          "spoilboard",
			Name:        "MDF / HDPE Sacrificial Spoilboard",
			Kind:        "spoilboard",
			Size:        Vec3{300, 200, 12},
			Description: "Sacrificial MDF or HDPE spoilboard mounted atop the fixture plate for through-cuts.",
			Notes:       "Nominal 300 x 200 x 12 mm board; resurface and re-measure Z height after installation.",
		},
		{
			ID:          "tape_bed",
			Name:        "Tape & CA Glue Fixture Plate",
			Kind:        "tape_bed",
			Size:        Vec3{200, 150, 0.5},
			Description: "Painter's tape and cyanoacrylate adhesive holding layer for thin sheet stock.",
			Notes:       "Nominal 200 x 150 x 0.5 mm adhesive layer; verify bond strength for side-milling loads.",
		},
		{
			ID:          "soft_jaw_pair",
			Name:        "Machinable Aluminum Soft Jaw Block",
			Kind:        "soft_jaw",
			Size:        Vec3{100, 25, 30},
			Description: "Machinable 6061 aluminum soft jaw block for custom pocketed workholding.",
			Notes:       "Nominal 100 x 25 x 30 mm blank; attach a cached STEP/STL ModelID for exact contoured BVH checks.",
		},
	}
}

// WorkholdingPresetByID looks up a workholding preset by its ID.
func WorkholdingPresetByID(id string) (FixturePreset, bool) {
	for _, p := range WorkholdingPresets() {
		if p.ID == id {
			return p, true
		}
	}
	return FixturePreset{}, false
}

// SnapFixtureToHole snaps item's XY position to the nominal SMW M6 hole
// referenced by item.BoltHoleID while keeping its Z height and yaw unchanged.
func SnapFixtureToHole(item FixtureItem) (FixtureItem, error) {
	if item.BoltHoleID == "" {
		return item, errors.New("fixture bolt_hole_id is empty")
	}
	h, ok := holeByID(Fixtures(), item.BoltHoleID)
	if !ok {
		return item, fmt.Errorf("unknown SMW M6 bolt hole %q", item.BoltHoleID)
	}
	item.Pose.Position[0] = h.Position[0]
	item.Pose.Position[1] = h.Position[1]
	return item, nil
}

// NewFixtureFromPreset creates a FixtureItem from presetID and optionally snaps
// its XY position to boltHoleID when boltHoleID is non-empty.
func NewFixtureFromPreset(presetID, itemID string, pose Pose, boltHoleID string) (FixtureItem, error) {
	preset, ok := WorkholdingPresetByID(presetID)
	if !ok {
		return FixtureItem{}, fmt.Errorf("unknown workholding preset %q", presetID)
	}
	item := FixtureItem{
		ID:         itemID,
		Name:       preset.Name,
		Kind:       preset.Kind,
		Pose:       pose,
		Size:       preset.Size,
		BoltHoleID: boltHoleID,
		Notes:      preset.Notes,
	}
	if boltHoleID != "" {
		var err error
		item, err = SnapFixtureToHole(item)
		if err != nil {
			return FixtureItem{}, err
		}
	}
	if err := validateFixtureItem(item); err != nil {
		return FixtureItem{}, err
	}
	return item, nil
}

// FixtureBox returns the oriented collision box for f in plate coordinates,
// using f.Pose as the bottom-center origin.
func FixtureBox(f FixtureItem) Box {
	name := f.Name
	if name == "" {
		name = f.ID
	}
	return Box{
		Name: name,
		Pose: f.Pose,
		Min:  Vec3{-f.Size[0] / 2, -f.Size[1] / 2, 0},
		Max:  Vec3{f.Size[0] / 2, f.Size[1] / 2, f.Size[2]},
	}
}

func validateFixtureItem(f FixtureItem) error {
	if strings.TrimSpace(f.ID) == "" || len(f.ID) > maxFixtureIDLen {
		return fmt.Errorf("fixture id must be 1–%d non-blank characters", maxFixtureIDLen)
	}
	if strings.TrimSpace(f.Name) == "" || len(f.Name) > maxFixtureNameLen {
		return fmt.Errorf("fixture %q: name must be 1–%d non-blank characters", f.ID, maxFixtureNameLen)
	}
	if !ValidFixtureKind(f.Kind) {
		return fmt.Errorf("fixture %q: unsupported kind %q", f.ID, f.Kind)
	}
	if !validPose(f.Pose) {
		return fmt.Errorf("fixture %q: invalid pose", f.ID)
	}
	if !validVec(f.Size, true) {
		return fmt.Errorf("fixture %q: size dimensions must be positive finite numbers", f.ID)
	}
	for _, dim := range f.Size {
		if dim > maxFixtureDimMM {
			return fmt.Errorf("fixture %q: size dimensions must not exceed %.0f mm", f.ID, maxFixtureDimMM)
		}
	}
	if f.BoltHoleID != "" {
		if _, ok := holeByID(Fixtures(), f.BoltHoleID); !ok {
			return fmt.Errorf("fixture %q: unknown SMW M6 bolt hole %q", f.ID, f.BoltHoleID)
		}
	}
	if f.ModelID != "" && !validID(f.ModelID) {
		return fmt.Errorf("fixture %q: model_id must be a 64-character lowercase SHA-256 hex digest", f.ID)
	}
	if len(f.Notes) > maxFixtureNotesLen {
		return fmt.Errorf("fixture %q: notes must not exceed %d characters", f.ID, maxFixtureNotesLen)
	}
	return nil
}

func validateFixtures(fixtures []FixtureItem) error {
	if len(fixtures) > MaxFixtures {
		return fmt.Errorf("at most %d fixtures are supported", MaxFixtures)
	}
	seen := make(map[string]bool, len(fixtures))
	for _, f := range fixtures {
		if err := validateFixtureItem(f); err != nil {
			return err
		}
		if seen[f.ID] {
			return fmt.Errorf("duplicate fixture id %q", f.ID)
		}
		seen[f.ID] = true
	}
	return nil
}
