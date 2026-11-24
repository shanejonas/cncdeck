package workspace

import (
	"embed"
	"encoding/json"
	"errors"
	"math"
	"sync"
)

//go:embed smw_air_m6_rev2.json
var fixtureData embed.FS

type GeometrySource struct {
	URL      string `json:"url"`
	SHA256   string `json:"sha256"`
	Revision string `json:"revision"`
}
type Hole struct {
	ID       string `json:"id"`
	Position Vec3   `json:"position"`
	Entity   int    `json:"step_entity"`
}
type Component struct {
	ID  string `json:"id"`
	Min Vec3   `json:"min"`
	Max Vec3   `json:"max"`
}
type FixtureCatalog struct {
	Insert        InsertCatalog  `json:"smooth_insert"`
	ID            string         `json:"id"`
	PlateSource   GeometrySource `json:"plate_source"`
	ViseSource    GeometrySource `json:"vise_source"`
	Units         string         `json:"units"`
	PlateSize     Vec3           `json:"plate_size"`
	Holes         []Hole         `json:"holes"`
	FixedBolts    [2][2]float64  `json:"fixed_bolts"`
	FixedPins     [2][2]float64  `json:"fixed_pins"`
	SlotEnds      [4][2]float64  `json:"adjustable_slot_ends"`
	Components    []Component    `json:"components"`
	SupportHeight float64        `json:"support_height_mm"`
	MinOpening    float64        `json:"minimum_opening_mm"`
	Notes         []string       `json:"notes"`
}

var readFixtureCatalog = sync.OnceValue(func() FixtureCatalog {
	b, _ := fixtureData.ReadFile("smw_air_m6_rev2.json")
	var c FixtureCatalog
	if e := json.Unmarshal(b, &c); e != nil {
		panic(e)
	}
	return c
})

func Fixtures() FixtureCatalog {
	c := readFixtureCatalog()
	c.Insert = SmoothInsert()
	c.Holes = append([]Hole(nil), c.Holes...)
	c.Components = append([]Component(nil), c.Components...)
	c.Notes = append([]string(nil), c.Notes...)
	return c
}

// Mounting refers to nominal catalog holes, never measured machine coordinates.
type Mounting struct {
	CatalogID       string    `json:"catalog_id"`
	FixedBolts      [2]string `json:"fixed_bolt_holes"`
	Pins            [2]string `json:"pin_holes"`
	AdjustableBolts [2]string `json:"adjustable_bolt_holes"`
}
type MountStatus struct {
	ViseID     string   `json:"vise_id"`
	Valid      bool     `json:"valid"`
	Legacy     bool     `json:"legacy"`
	Problems   []string `json:"problems"`
	Warnings   []string `json:"warnings"`
	Binding    Mounting `json:"binding"`
	Components []Box    `json:"components"`
}
type FixturePreview struct {
	Setup  Setup         `json:"setup"`
	Mounts []MountStatus `json:"mounts"`
}
type FixtureRequest struct {
	Setup     Setup    `json:"setup"`
	ViseID    string   `json:"vise_id"`
	Anchor    string   `json:"anchor_hole_id"`
	Rotation  *float64 `json:"rotation_degrees,omitempty"`
	SeatStock bool     `json:"seat_stock"`
}

func Migrate(s Setup) Setup {
	if s.Schema == 1 {
		s.Schema = 2
		s.Plate.HoleMapID = Fixtures().ID
	}
	if s.Schema != 2 {
		return s
	}
	s = copySetup(s)
	s.Schema = 3
	c := Fixtures()
	for i := range s.Vises {
		v := &s.Vises[i]
		if v.Jaws != nil {
			continue
		}
		f, a := v.Pose, v.Pose
		f.Position = v.Pose.Apply(Vec3{0, v.Opening / 2, 0})
		a.Position = v.Pose.Apply(Vec3{0, -v.Opening / 2, 0})
		v.Jaws = &JawPair{Fixed: JawMount{Pose: f}, Adjustable: JawMount{Pose: a}, Reference: ReferenceFace{Height: c.SupportHeight + 3, Span: 60, Description: "Unverified insert face; height/span are editable simulation assumptions"}}
		if v.Mounting != nil {
			v.Jaws.Fixed.Mounted = true
			v.Jaws.Fixed.Bolts = v.Mounting.FixedBolts
			v.Jaws.Fixed.Pins = v.Mounting.Pins
			v.Jaws.Adjustable.Mounted = true
			v.Jaws.Adjustable.Bolts = v.Mounting.AdjustableBolts
			if h, ok := holeByID(c, v.Mounting.AdjustableBolts[0]); ok {
				p := a.Inverse(h.Position)
				v.Jaws.Adjustable.SlotOffset = p[1] - (c.SlotEnds[0][1]+c.SlotEnds[1][1])/2 - jawLocalShift(c, "adjustable")
			}
		}
	}
	if s.Stock.Holding.SeatState == "" {
		s.Stock.Holding = StockHolding{ViseID: s.Stock.SeatedOnVise, SupportHeight: c.SupportHeight, SeatState: "unverified", ClampState: "unclamped", Basis: "legacy-estimate", Notes: []string{"Migrated placement retained; no indication, seating or physical clamp was inferred."}}
	}
	return s
}
func holeAt(c FixtureCatalog, p Vec3) string {
	for _, h := range c.Holes {
		if math.Hypot(h.Position[0]-p[0], h.Position[1]-p[1]) < .001 {
			return h.ID
		}
	}
	return ""
}
func holeByID(c FixtureCatalog, id string) (Hole, bool) {
	for _, h := range c.Holes {
		if h.ID == id {
			return h, true
		}
	}
	return Hole{}, false
}

// The former coupled endpoint remains read-only for older clients.
func PreviewFixture(q FixtureRequest) (FixturePreview, error) {
	if q.Anchor != "" || q.Rotation != nil || q.SeatStock {
		return FixturePreview{}, errors.New("the coupled vise workflow was replaced: choose a fixed or adjustable jaw through /workspace/jaws/preview")
	}
	s := copySetup(Migrate(q.Setup))
	RefreshDependencies(&s)
	return FixturePreview{s, Mounts(s)}, nil
}
func MountedComponents(v Vise) []Box {
	if v.Jaws == nil {
		return nil
	}
	c := Fixtures()
	out := append(jawComponents(c, v.ID, "fixed", v.Jaws.Fixed), jawComponents(c, v.ID, "adjustable", v.Jaws.Adjustable)...)
	if v.Jaws.Inserts != "" {
		out = append(out, insertBox(v, "fixed"), insertBox(v, "adjustable"))
	}
	return out
}
func Mounts(s Setup) []MountStatus {
	out := []MountStatus{}
	for _, v := range s.Vises {
		r := MountStatus{ViseID: v.ID, Valid: true, Legacy: true, Problems: []string{}, Warnings: []string{}, Components: []Box{}}
		for _, j := range JawStatuses(s) {
			if j.ViseID != v.ID {
				continue
			}
			r.Components = append(r.Components, j.Components...)
			r.Problems = append(r.Problems, j.Problems...)
			r.Warnings = append(r.Warnings, j.Warnings...)
			if j.Mounted {
				r.Legacy = false
				r.Valid = r.Valid && j.Valid
			}
			if j.Kind == "fixed" {
				r.Binding.FixedBolts = j.Bolts
				r.Binding.Pins = j.Pins
			} else {
				r.Binding.AdjustableBolts = j.Bolts
			}
		}
		r.Binding.CatalogID = Fixtures().ID
		out = append(out, r)
	}
	return out
}
