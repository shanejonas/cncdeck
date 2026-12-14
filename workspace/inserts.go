package workspace

import (
	_ "embed"
	"encoding/json"
	"errors"
	"sync"
)

//go:embed smw_smooth_insert_s1822.json
var insertData []byte

type InsertCatalog struct {
	ID            string         `json:"id"`
	Source        GeometrySource `json:"source"`
	ProductURL    string         `json:"product_url"`
	DrawingURL    string         `json:"drawing_url"`
	Size          Vec3           `json:"size_mm"`
	SourceMin     Vec3           `json:"source_min"`
	SourceMax     Vec3           `json:"source_max"`
	FixedOffset   Vec3           `json:"fixed_offset_mm"`
	Inset         float64        `json:"contact_inset_mm"`
	SupportHeight float64 `json:"support_height_mm"`
	TopHeight     float64 `json:"top_height_mm"`
	// ContactHeight is the nominal clamping height above the 25.4 mm built-in
	// parallels (4.1275 mm for SMW S1822 smooth inserts). By contrast,
	// ReferenceFace.Height (28.4 mm) is the plate-relative side-probe contact Z.
	ContactHeight float64   `json:"contact_height_mm"`
	MountCenters  []float64 `json:"mount_centers_x_mm"`
	Notes         []string  `json:"notes"`
}

var readSmoothInsert = sync.OnceValue(func() InsertCatalog {
	var c InsertCatalog
	if e := json.Unmarshal(insertData, &c); e != nil {
		panic(e)
	}
	return c
})

func SmoothInsert() InsertCatalog { return readSmoothInsert() }
func useSmoothInserts(v *Vise) {
	c := SmoothInsert()
	v.JawHeight = c.ContactHeight
	v.Jaws.Inserts = c.ID
	f, a := c.Inset, c.Inset
	v.Jaws.Reference.Inset = &f
	v.Jaws.AdjustableInset = &a
	v.Jaws.Reference.Height = 28.4
	v.Jaws.Reference.Description = "SMW S1822 smooth insert; side-probe contact Z 28.4 mm above vise base (4.1275 mm nominal clamping step above 25.4 mm parallels)"
}
func insertBox(v Vise, kind string) Box {
	c := SmoothInsert()
	p := v.Jaws.Fixed.Pose
	offset := c.FixedOffset
	if kind == "adjustable" {
		p = v.Jaws.Adjustable.Pose
		offset[1] = -offset[1]
	}
	return Box{Name: v.ID + " " + kind + "-insert", Pose: p, Min: Vec3{-c.Size[0] / 2, offset[1] - c.Size[1]/2, c.TopHeight - c.Size[2]}, Max: Vec3{c.Size[0] / 2, offset[1] + c.Size[1]/2, c.TopHeight}}
}
func validateInserts(v Vise) error {
	if v.Jaws.Inserts != "" && v.Jaws.Inserts != SmoothInsert().ID {
		return errors.New("unknown insert profile")
	}
	if v.Jaws.Inserts != "" {
		c := SmoothInsert()
		if v.Jaws.Reference.Inset == nil || v.Jaws.AdjustableInset == nil || *v.Jaws.Reference.Inset != c.Inset || *v.Jaws.AdjustableInset != c.Inset {
			return errors.New("smooth insert contact offsets must match the nominal profile; choose custom geometry to edit them")
		}
	}
	return nil
}
