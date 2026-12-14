// Package workspace models a setup without controlling a machine.
package workspace

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

type Vec3 [3]float64
type Pose struct {
	Position Vec3    `json:"position"`
	Yaw      float64 `json:"yaw_degrees"`
}

func (p Pose) Apply(v Vec3) Vec3 {
	r := p.Yaw * math.Pi / 180
	c, s := math.Cos(r), math.Sin(r)
	return Vec3{p.Position[0] + c*v[0] - s*v[1], p.Position[1] + s*v[0] + c*v[1], p.Position[2] + v[2]}
}
func (p Pose) Inverse(v Vec3) Vec3 {
	x, y := v[0]-p.Position[0], v[1]-p.Position[1]
	r := p.Yaw * math.Pi / 180
	c, s := math.Cos(r), math.Sin(r)
	return Vec3{c*x + s*y, -s*x + c*y, v[2] - p.Position[2]}
}

// Positions are plate-relative. Stock positions describe the bottom center.
// A nil MachineFromPlate means that no machine registration is known.
type Setup struct {
	Intended         *IntendedSetup `json:"intended_setup,omitempty"`
	Schema           int            `json:"schema"`
	Revision         int            `json:"revision"`
	Name             string         `json:"name"`
	Units            string         `json:"units"`
	UpdatedAt        time.Time      `json:"updated_at"`
	Plate            Plate          `json:"plate"`
	Vises            []Vise         `json:"vises"`
	Fixtures         []FixtureItem  `json:"fixtures,omitempty"`
	Stock            Stock          `json:"stock"`
	WorkOrigin       Pose           `json:"work_origin"`
	MachineFromPlate *Pose          `json:"machine_from_plate"`
	Probe            ProbeProfile   `json:"probe"`
}
type Visual struct {
	ModelID  string `json:"model_id"`
	Offset   Vec3   `json:"offset"`
	Rotation Vec3   `json:"rotation_degrees"`
}
type Plate struct {
	HoleMapID string  `json:"hole_map_id"`
	CatalogID string  `json:"catalog_id"`
	Size      Vec3    `json:"size"`
	Pitch     float64 `json:"pitch_mm"`
	Visual    Visual  `json:"visual"`
}
type Vise struct {
	Jaws          *JawPair  `json:"jaws,omitempty"`
	Mounting      *Mounting `json:"mounting,omitempty"`
	ID            string    `json:"id"`
	CatalogID     string    `json:"catalog_id"`
	Pose          Pose      `json:"pose"`
	Opening       float64   `json:"opening_mm"`
	Width         float64   `json:"width_mm"`
	SupportHeight float64   `json:"support_height_mm"`
	// JawHeight is the clamping-face step height above the built-in parallels
	// (4.1275 mm nominal for SMW S1822 smooth inserts).
	JawHeight     float64   `json:"jaw_height_mm"`
	BaseDepth     float64   `json:"base_depth_mm"`
	Visual        Visual    `json:"visual"`
}
type Stock struct {
	Removed      bool         `json:"removed_for_setup"`
	Holding      StockHolding `json:"holding"`
	SeatedOnVise string       `json:"seated_on_vise,omitempty"`
	Size         Vec3         `json:"size"`
	Pose         Pose         `json:"pose"`
	Material     string       `json:"material"`
	Uncertainty  float64      `json:"placement_uncertainty_mm"`
	SupportKnown bool         `json:"support_known"`
	SupportZ     float64      `json:"support_z_mm"`
	Example      bool         `json:"example"`
}
type ProbeProfile struct {
	Kind          string  `json:"kind"`
	Label         string  `json:"label"`
	Verified      bool    `json:"verified"`
	TipDiameter   float64 `json:"tip_diameter_mm"`
	StemDiameter  float64 `json:"stem_diameter_mm"`
	StemLength    float64 `json:"stem_length_mm"`
	BodyDiameter  float64 `json:"body_diameter_mm"`
	BodyLength    float64 `json:"body_length_mm"`
	CalibrationID string  `json:"calibration_id"`
}
type CatalogItem struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Source   string   `json:"source"`
	Download string   `json:"download_url"`
	Notes    []string `json:"notes"`
}

func Catalog() []CatalogItem {
	return []CatalogItem{
		{"smw-air-m6", "SMW Carvera Air fixture plate · M6", "https://saundersmachineworks.com/products/makera-carvera-air-fixture-tooling-plate", "https://saundersmachineworks.com/cdn/shop/files/Makera_Carvera_Air_Fixture_Plate_MM.step", []string{"Published size: 306 × 222 × 17.8 mm; Rev 2 CAD thickness 17.78 mm.", "281 nominal M6 hole positions extracted from Rev 2 vendor STEP, including omissions; no generated regular grid. Physical revision and installation remain unverified.", "Fallback cutout shading is approximate. Vendor CAD is downloaded on request, never bundled; no redistribution license is assumed."}},
		{"smw-hobby-gen3-m6", "SMW Hobby Mod Vise · Gen3 M6", "https://saundersmachineworks.com/products/modular-vise-system-hobby-gen3", "https://saundersmachineworks.com/cdn/shop/files/Gen3_Hobby_Mod_Vise_Metric.step", []string{"Published support height: 25.400 ± 0.038 mm above the plate.", "CAD base width 133.71576 mm; fixed bolts 120 mm apart, pin row 20 mm behind; adjustable slots have 20 mm center travel. Legacy free placements retain approximate dimensions until a hole is selected.", "Mounted components follow nominal CAD transforms. Opening is ledge-tip separation; inserts/contact offsets and physical clamping remain unverified."}},
		{"smw-smooth-insert-m5", "SMW smooth insert · M5", SmoothInsert().ProductURL, SmoothInsert().Source.URL, []string{"S1822 Rev 1. Nominal bar 95.504 × 12.7 × 8.6995 mm.", "Matching M5 holes and slot floor establish nominal assembly; 4.1275 mm clamping height above the built-in 25.4 mm parallels. Physical installation remains unverified."}},
	}
}
func Default() Setup {
	s := Migrate(Setup{Schema: 2, Name: "SMW · Carvera Air", Units: "mm", Plate: Plate{HoleMapID: Fixtures().ID, CatalogID: "smw-air-m6", Size: Vec3{306, 222, 17.78}, Pitch: 20}, Vises: []Vise{{ID: "vise-1", CatalogID: "smw-hobby-gen3-m6", Pose: Pose{Position: Vec3{153, 111, 17.78}}, Opening: 80, Width: 128, SupportHeight: 25.4, JawHeight: SmoothInsert().ContactHeight, BaseDepth: 50}}, Stock: Stock{Size: Vec3{120, 80, 20}, Pose: Pose{Position: Vec3{153, 111, 43.2}}, Material: "Aluminum · example", Uncertainty: 2, SupportZ: 43.2, Example: true}, WorkOrigin: Pose{Position: Vec3{93, 71, 63.2}}, Probe: ProbeProfile{Kind: "xyz", Label: "3D Touch Probe (T999990)", TipDiameter: 2, StemDiameter: 2, StemLength: 22, BodyDiameter: 30, BodyLength: 35}})
	useSmoothInserts(&s.Vises[0])
	return s
}
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func validID(s string) bool { return regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(s) }
func validVec(v Vec3, positive bool) bool {
	for _, x := range v {
		if !finite(x) || math.Abs(x) > 10000 || (positive && x <= 0) {
			return false
		}
	}
	return true
}
func validPose(p Pose) bool {
	return validVec(p.Position, false) && finite(p.Yaw) && math.Abs(p.Yaw) <= 360
}
func validVisual(v Visual) bool {
	return (v.ModelID == "" || validID(v.ModelID)) && validVec(v.Offset, false) && validVec(v.Rotation, false)
}
// NormalizeStockOrientation converts an orthogonal stock yaw (0, 90, 180, or
// 270 degrees within 0.5 degrees) into a strictly plate-aligned stock
// representation (Stock.Pose.Yaw == 0) while preserving the physical 3D stock
// footprint on the fixture plate. At 90 or 270 degrees, Stock.Size[0] (X) and
// Stock.Size[1] (Y) are swapped. Non-orthogonal yaws are left unchanged.
func NormalizeStockOrientation(s *Setup) {
	if s == nil || !finite(s.Stock.Pose.Yaw) || s.Stock.Pose.Yaw == 0 {
		return
	}
	nearest := math.Round(s.Stock.Pose.Yaw / 90.0)
	if math.Abs(s.Stock.Pose.Yaw-nearest*90.0) > 0.5 {
		return
	}
	h := &s.Stock.Holding
	var vise *Vise
	var placementMatched, checkMatched bool
	if h.ViseID != "" {
		if v, err := findVise(s, h.ViseID); err == nil && v.Jaws != nil {
			vise = v
			placementMatched = h.PlacementKey != "" && (h.PlacementKey == placementKey(*s, *v) || h.PlacementKey == legacyPlacementKey(*s, *v))
			checkMatched = h.CheckKey != "" && h.CheckKey == StockKey(*s)
		}
	}
	q := (int(nearest)%4 + 4) % 4
	if q == 1 || q == 3 {
		s.Stock.Size[0], s.Stock.Size[1] = s.Stock.Size[1], s.Stock.Size[0]
	}
	s.Stock.Pose.Yaw = 0
	if vise != nil {
		if placementMatched {
			h.PlacementKey = placementKey(*s, *vise)
		}
		if checkMatched {
			h.CheckKey = StockKey(*s)
		}
	}
}

func (s Setup) Validate() error {
	s = Migrate(s)
	NormalizeStockOrientation(&s)
	return s.validate(true)
}
func (s Setup) validate(checkMounts bool) error {
	if s.Schema != 3 || s.Units != "mm" || s.Revision < 0 || len(s.Name) == 0 || len(s.Name) > 120 {
		return errors.New("workspace requires schema 3, millimeter units, a name and a nonnegative revision")
	}
	if s.Plate.CatalogID != "smw-air-m6" || !validVec(s.Plate.Size, true) || !finite(s.Plate.Pitch) || s.Plate.Pitch < 5 || s.Plate.Pitch > 100 || !validVisual(s.Plate.Visual) {
		return errors.New("invalid plate dimensions, model or catalog entry")
	}
	if len(s.Vises) > 8 {
		return errors.New("at most 8 vises are supported")
	}
	for _, v := range s.Plate.Size {
		if v > 1000 {
			return errors.New("plate dimensions must not exceed 1000 mm")
		}
	}
	ids := map[string]bool{}
	for _, v := range s.Vises {
		if v.ID == "" || len(v.ID) > 80 || ids[v.ID] || v.CatalogID != "smw-hobby-gen3-m6" || !validPose(v.Pose) || !validVisual(v.Visual) {
			return errors.New("invalid or duplicate vise")
		}
		ids[v.ID] = true
		if v.Visual.ModelID != "" {
			return errors.New("vise CAD is currently a source preview; installed jaw component registration is not implemented")
		}
		for _, x := range []float64{v.Opening, v.Width, v.SupportHeight, v.JawHeight, v.BaseDepth} {
			if !finite(x) || x <= 0 || x > 1000 {
				return errors.New("vise dimensions must be positive and at most 1000 mm")
			}
		}
	}
	if !validVec(s.Stock.Size, true) || !validPose(s.Stock.Pose) || !finite(s.Stock.Uncertainty) || s.Stock.Uncertainty < 0 || s.Stock.Uncertainty > 50 || !finite(s.Stock.SupportZ) || math.Abs(s.Stock.SupportZ) > 10000 || len(s.Stock.Material) > 120 {
		return errors.New("invalid stock dimensions, placement or uncertainty")
	}
	if !validPose(s.WorkOrigin) || (s.MachineFromPlate != nil && !validPose(*s.MachineFromPlate)) {
		return errors.New("invalid coordinate transform")
	}
	if s.Probe.Kind != "unknown" && s.Probe.Kind != "z-only" && s.Probe.Kind != "xyz" && s.Probe.Kind != "corner-block" {
		return errors.New("probe kind must be unknown, z-only, xyz or corner-block")
	}
	if s.Probe.Verified {
		return errors.New("physical probe verification is unavailable in this software-only workspace")
	}
	for _, x := range []float64{s.Probe.TipDiameter, s.Probe.StemDiameter, s.Probe.StemLength, s.Probe.BodyDiameter, s.Probe.BodyLength} {
		if !finite(x) || x <= 0 || x > 500 {
			return fmt.Errorf("probe envelope dimensions must be positive and at most 500 mm")
		}
	}
	if err := validateJaws(s, checkMounts); err != nil {
		return err
	}
	if err := validateFixtures(s.Fixtures); err != nil {
		return err
	}
	return nil
}
