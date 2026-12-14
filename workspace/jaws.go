package workspace

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// Jaw coordinates start at the CAD ledge tip, at base-bottom Z. Both components
// keep the source assembly's XY axes; fixed body is +Y, adjustable body is -Y.
type JawMount struct {
	MountRevision   int       `json:"mount_revision"`
	Pose            Pose      `json:"pose"`
	Mounted         bool      `json:"mounted"`
	Bolts           [2]string `json:"bolt_holes"`
	Pins            [2]string `json:"pin_holes"`
	SlotOffset      float64   `json:"slot_offset_mm"`
	NeedsReposition bool      `json:"needs_physical_reposition"`
}
type ReferenceFace struct {
	Inset *float64 `json:"inset_from_ledge_mm"`
	// Height is the plate-relative (vise-base-relative) side-probe contact Z
	// on the insert face (28.4 mm default for SMW S1822). The JSON key
	// "contact_height_mm" is preserved for compatibility and differs from
	// InsertCatalog.ContactHeight (4.1275 mm clamping height above the 25.4 mm parallel).
	Height      float64 `json:"contact_height_mm"`
	Span        float64 `json:"sample_span_mm"`
	Description string  `json:"description"`
}
type JawPair struct {
	Inserts         string        `json:"insert_profile,omitempty"`
	Fixed           JawMount      `json:"fixed"`
	Adjustable      JawMount      `json:"adjustable"`
	Reference       ReferenceFace `json:"reference"`
	AdjustableInset *float64      `json:"adjustable_inset_mm"`
	// MeasuredStepHeightMM optionally stores the operator's physically measured
	// vertical step from jaw-insert top down to the parallel seating plane
	// (e.g. 3.81 mm / 0.150 in) instead of relying on the 4.1275 mm nominal CAD step.
	MeasuredStepHeightMM *float64           `json:"measured_step_height_mm,omitempty"`
	Registration         *FaceRegistration  `json:"registration,omitempty"`
	RegistrationHistory  []FaceRegistration `json:"registration_history,omitempty"`
}
type StockHolding struct {
	ViseID        string   `json:"vise_id"`
	SupportHeight float64  `json:"support_height_mm"`
	AlongFace     float64  `json:"along_face_mm"`
	Basis         string   `json:"basis"`
	SeatState     string   `json:"seat_state"`
	ClampState    string   `json:"clamp_state"`
	PlacementKey  string   `json:"placement_key"`
	CheckKey      string   `json:"check_key"`
	Notes         []string `json:"notes"`
}
type JawStatus struct {
	ViseID     string    `json:"vise_id"`
	Kind       string    `json:"kind"`
	Valid      bool      `json:"valid"`
	Mounted    bool      `json:"mounted"`
	Problems   []string  `json:"problems"`
	Warnings   []string  `json:"warnings"`
	Bolts      [2]string `json:"bolt_holes"`
	Pins       [2]string `json:"pin_holes"`
	Components []Box     `json:"components"`
}
type JawRequest struct {
	Setup            Setup    `json:"setup"`
	Action           string   `json:"action"`
	ViseID           string   `json:"vise_id"`
	Kind             string   `json:"kind"`
	Anchor           string   `json:"anchor_hole_id"`
	Rotation         *float64 `json:"rotation_degrees,omitempty"`
	SlotOffset       *float64 `json:"slot_offset_mm,omitempty"`
	SupportHeight    *float64 `json:"support_height_mm,omitempty"`
	AlongFace        *float64 `json:"along_face_mm,omitempty"`
	OperatorReported bool     `json:"operator_reported"`
}
type JawPreview struct {
	Setup   Setup        `json:"setup"`
	Jaws    []JawStatus  `json:"jaws"`
	Contact ContactCheck `json:"contact"`
}

func copySetup(s Setup) Setup {
	b, _ := json.Marshal(s)
	var out Setup
	_ = json.Unmarshal(b, &out)
	return out
}
func fingerprint(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func inset(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}
func findVise(s *Setup, id string) (*Vise, error) {
	for i := range s.Vises {
		if s.Vises[i].ID == id {
			return &s.Vises[i], nil
		}
	}
	return nil, errors.New("vise not found")
}
func jawLocalShift(c FixtureCatalog, kind string) float64 {
	if kind == "fixed" {
		return -c.Components[1].Min[1]
	}
	return -c.Components[3].Max[1]
}
func jawComponents(c FixtureCatalog, id, kind string, j JawMount) []Box {
	out := []Box{}
	start := 0
	if kind == "adjustable" {
		start = 2
	}
	for i := start; i < start+2; i++ {
		p := c.Components[i]
		p.Min[1] += jawLocalShift(c, kind)
		p.Max[1] += jawLocalShift(c, kind)
		out = append(out, Box{Name: id + " " + p.ID, Pose: j.Pose, Min: p.Min, Max: p.Max})
	}
	return out
}
func mountedJaw(c FixtureCatalog, plate Plate, kind, anchor string, yaw, slot float64) (JawMount, error) {
	h, ok := holeByID(c, anchor)
	if !ok {
		return JawMount{}, errors.New("unknown M6 mounting hole")
	}
	p := Vec3{c.FixedBolts[0][0], c.FixedBolts[0][1] + jawLocalShift(c, kind), 0}
	if kind == "adjustable" {
		p = Vec3{c.SlotEnds[0][0], (c.SlotEnds[0][1]+c.SlotEnds[1][1])/2 + jawLocalShift(c, kind) + slot, 0}
	}
	r := (Pose{Yaw: yaw}).Apply(p)
	return JawMount{Pose: Pose{Position: Vec3{h.Position[0] - r[0], h.Position[1] - r[1], plate.Size[2]}, Yaw: yaw}, Mounted: true, SlotOffset: slot, NeedsReposition: true}, nil
}
func checkJaw(c FixtureCatalog, s Setup, id, kind string, j JawMount) JawStatus {
	r := JawStatus{ViseID: id, Kind: kind, Mounted: j.Mounted, Problems: []string{}, Warnings: []string{"Nominal mounting only; physical installation, cutout support, bolt engagement and pin fits are unverified."}, Components: jawComponents(c, id, kind, j)}
	if !j.Mounted {
		r.Warnings = append(r.Warnings, "Unattached placement preserved from the previous setup; choose real holes to mount this component.")
		return r
	}
	if s.Plate.HoleMapID != c.ID {
		r.Problems = append(r.Problems, "Unknown plate hole catalog.")
	}
	for i, n := range s.Plate.Size {
		if math.Abs(n-c.PlateSize[i]) > .05 {
			r.Problems = append(r.Problems, "Plate size differs from the hole catalog.")
			break
		}
	}
	if math.Abs(j.Pose.Position[2]-s.Plate.Size[2]) > .001 {
		r.Problems = append(r.Problems, "Base Z must be at the plate top.")
	}
	if math.Abs(j.Pose.Yaw/90-math.Round(j.Pose.Yaw/90)) > 1e-7 {
		r.Problems = append(r.Problems, "Only nominal right-angle mounts are modeled; physical bolt/pin angular clearance is unknown.")
	}
	shift := jawLocalShift(c, kind)
	if kind == "fixed" {
		if math.Abs(j.SlotOffset) > 1e-7 {
			r.Problems = append(r.Problems, "The fixed base has no modeled sliding adjustment.")
		}
		for i, p := range c.FixedBolts {
			r.Bolts[i] = holeAt(c, j.Pose.Apply(Vec3{p[0], p[1] + shift, 0}))
			if r.Bolts[i] == "" {
				r.Problems = append(r.Problems, fmt.Sprintf("Fixed bolt %d misses an M6 hole.", i+1))
			}
		}
		for i, p := range c.FixedPins {
			r.Pins[i] = holeAt(c, j.Pose.Apply(Vec3{p[0], p[1] + shift, 0}))
			if r.Pins[i] == "" {
				r.Problems = append(r.Problems, fmt.Sprintf("Locating pin %d misses an M6 hole.", i+1))
			}
		}
	} else {
		travel := (c.SlotEnds[1][1] - c.SlotEnds[0][1]) / 2
		if math.Abs(j.SlotOffset) > travel+.00001 {
			r.Problems = append(r.Problems, fmt.Sprintf("Slot offset exceeds %.3f mm either side of center.", travel))
		}
		for i := 0; i < 2; i++ {
			a, b := c.SlotEnds[i*2], c.SlotEnds[i*2+1]
			r.Bolts[i] = holeAt(c, j.Pose.Apply(Vec3{a[0], (a[1]+b[1])/2 + shift + j.SlotOffset, 0}))
			if r.Bolts[i] == "" {
				r.Problems = append(r.Problems, fmt.Sprintf("Adjustable slot bolt %d misses an M6 hole at this offset.", i+1))
			}
		}
	}
	for _, b := range r.Components {
		mi, ma := b.Bounds()
		if mi[0] < -.001 || mi[1] < -.001 || ma[0] > s.Plate.Size[0]+.001 || ma[1] > s.Plate.Size[1]+.001 {
			r.Problems = append(r.Problems, "Component extends beyond the rectangular plate boundary.")
			break
		}
	}
	r.Valid = len(r.Problems) == 0
	return r
}
func boxesOverlap(a, b Box) bool {
	mi, ma := a.Bounds()
	ni, na := b.Bounds()
	for i := range mi {
		if ma[i] <= ni[i]+.001 || na[i] <= mi[i]+.001 {
			return false
		}
	}
	return true
}
func JawStatuses(s Setup) []JawStatus {
	c := Fixtures()
	out := []JawStatus{}
	for _, v := range s.Vises {
		if v.Jaws == nil {
			continue
		}
		out = append(out, checkJaw(c, s, v.ID, "fixed", v.Jaws.Fixed), checkJaw(c, s, v.ID, "adjustable", v.Jaws.Adjustable))
		if v.Jaws.Inserts != "" {
			out[len(out)-2].Components = append(out[len(out)-2].Components, insertBox(v, "fixed"))
			out[len(out)-1].Components = append(out[len(out)-1].Components, insertBox(v, "adjustable"))
		}
	}
	for i := range out {
		for j := 0; j < i; j++ {
			if !out[i].Mounted || !out[j].Mounted {
				continue
			}
			reason := ""
			for _, a := range append(out[i].Bolts[:], out[i].Pins[:]...) {
				if a == "" {
					continue
				}
				for _, b := range append(out[j].Bolts[:], out[j].Pins[:]...) {
					if a == b {
						reason = "Mounting hole " + a + " is shared by components."
					}
				}
			}
			for _, a := range out[i].Components {
				for _, b := range out[j].Components {
					if boxesOverlap(a, b) {
						reason = "Nominal component envelopes overlap; exact surface clearance is unverified."
					}
				}
			}
			if reason != "" {
				out[i].Problems = append(out[i].Problems, reason)
				out[j].Problems = append(out[j].Problems, reason)
				out[i].Valid = false
				out[j].Valid = false
			}
		}
	}
	return out
}
func bindJaws(s *Setup) {
	for _, r := range JawStatuses(*s) {
		v, _ := findVise(s, r.ViseID)
		j := &v.Jaws.Fixed
		if r.Kind == "adjustable" {
			j = &v.Jaws.Adjustable
		}
		j.Bolts, j.Pins = r.Bolts, r.Pins
	}
}
func FixedKey(s Setup, v Vise) string {
	j := v.Jaws.Fixed
	j.NeedsReposition = false
	parts := []any{s.Plate.Size, s.Plate.HoleMapID, s.MachineFromPlate, j, v.Jaws.Reference}
	if v.Jaws.Inserts != "" {
		parts = append(parts, v.Jaws.Inserts)
	}
	return fingerprint(parts)
}
func referencePose(v Vise) (Pose, string) {
	p := v.Jaws.Fixed.Pose
	p.Position = p.Apply(Vec3{0, inset(v.Jaws.Reference.Inset), 0})
	basis := "nominal-assumption"
	if r := v.Jaws.Registration; r != nil {
		switch r.State {
		case "indicated":
			p = r.Face
			basis = "measured-registration"
		case "simulated":
			p = r.Face
			basis = "simulated-registration"
		}
	}
	return p, basis
}
func placementKey(s Setup, v Vise) string {
	p, b := referencePose(v)
	footprintXY := [2]float64{s.Stock.Size[0], s.Stock.Size[1]}
	return fingerprint([]any{FixedKey(s, v), p, b, footprintXY, s.Stock.Holding.SupportHeight, s.Stock.Holding.AlongFace, s.Stock.Pose})
}
func legacyPlacementKey(s Setup, v Vise) string {
	p, b := referencePose(v)
	return fingerprint([]any{FixedKey(s, v), p, b, s.Stock.Size, s.Stock.Holding.SupportHeight, s.Stock.Holding.AlongFace, s.Stock.Pose})
}
func StockKey(s Setup) string {
	return fingerprint([]any{s.Plate, s.Vises, s.Stock.Size, s.Stock.Pose, s.Stock.Removed, s.Stock.Uncertainty, s.Stock.SupportZ, s.Stock.SupportKnown, s.Stock.Holding.SupportHeight, s.Stock.Holding.AlongFace, s.Probe, s.WorkOrigin})
}
func RefreshDependencies(s *Setup) {
	if s.Intended != nil && s.Intended.Dependencies != StockKey(*s) {
		s.Intended.State = "stale-installed-setup-changed-search-again"
	}
	for i := range s.Vises {
		v := &s.Vises[i]
		if v.Jaws == nil {
			continue
		}
		if r := v.Jaws.Registration; r != nil && r.Key != FixedKey(*s, *v) {
			r.State = "stale"
			r.Reason = "Fixed mount, plate registration or reference geometry changed; indicate again."
		}
	}
	h := &s.Stock.Holding
	if h.ViseID == "" {
		return
	}
	v, e := findVise(s, h.ViseID)
	if e != nil {
		h.SeatState = "needs-review"
		if h.ClampState == "simulated" {
			h.ClampState = "needs-review"
		}
		h.Notes = []string{"The referenced fixed jaw is missing."}
		return
	}
	if h.PlacementKey != "" {
		wantKey := placementKey(*s, *v)
		if h.PlacementKey == legacyPlacementKey(*s, *v) {
			h.PlacementKey = wantKey
		} else if h.PlacementKey != wantKey {
			h.SeatState = "needs-review"
			if h.ClampState == "simulated" {
				h.ClampState = "needs-review"
			}
			h.Notes = []string{"Reference, stock or support changed. Stock stayed in place; explicitly place/seat it again."}
		}
	}
	if h.CheckKey != "" && h.CheckKey != StockKey(*s) {
		if h.ClampState == "simulated" {
			h.ClampState = "needs-review"
		}
		note := "Clamping/clearance dependencies changed; check again."
		found := false
		for _, previous := range h.Notes {
			found = found || previous == note
		}
		if !found {
			h.Notes = append(h.Notes, note)
		}
	}
}
func physicalGeometry(s Setup) string {
	mounts := []any{}
	for _, v := range s.Vises {
		if v.Jaws != nil {
			mounts = append(mounts, []any{v.ID, v.Jaws.Fixed, v.Jaws.Adjustable, v.Jaws.Reference, v.Jaws.AdjustableInset, v.Jaws.Inserts})
		}
	}
	return fingerprint([]any{s.Plate, mounts, s.Stock.Size, s.Stock.Pose, s.Stock.Removed, s.Stock.Holding.SupportHeight, s.Stock.Holding.AlongFace})
}

func CheckPhysicalLock(old, next Setup, allowReport bool) error {
	if old.Stock.Holding.ClampState == "operator-reported" {
		if physicalGeometry(old) != physicalGeometry(next) {
			return errors.New("stock is recorded physically clamped: report its physical release before editing jaws, reference geometry, stock or supports")
		}
		if next.Stock.Holding.ClampState != "operator-reported" && !allowReport {
			return errors.New("physical clamp record requires the explicit report-released action")
		}
	} else if next.Stock.Holding.ClampState == "operator-reported" && !allowReport {
		return errors.New("use the explicit operator-reported clamp action")
	}
	return nil
}
func isStockFrontLeftTopOrigin(origin Pose, stock Stock) bool {
	if origin == (Pose{}) || origin == Default().WorkOrigin {
		return true
	}
	if math.Abs(origin.Yaw) > 1e-3 {
		return false
	}
	lo, hi := StockBox(stock).Bounds()
	return math.Abs(origin.Position[0]-lo[0]) <= 1e-3 &&
		math.Abs(origin.Position[1]-lo[1]) <= 1e-3 &&
		math.Abs(origin.Position[2]-hi[2]) <= 1e-3
}

// stockSpansInJaw projects plate-aligned stock dimensions [WidthX, LengthY, HeightZ]
// into jaw-local axes (alongJaw, betweenJaws) for a jaw oriented at jawYaw degrees.
// At 0°/180°, alongJaw is Size[0] (X) and betweenJaws is Size[1] (Y).
// At 90°/270°, alongJaw is Size[1] (Y) and betweenJaws is Size[0] (X).
func stockSpansInJaw(stockSize Vec3, jawYaw float64) (alongJaw, betweenJaws float64) {
	q := (int(math.Round(jawYaw/90.0))%4 + 4) % 4
	if q == 1 || q == 3 {
		return stockSize[1], stockSize[0]
	}
	return stockSize[0], stockSize[1]
}

func PlaceStock(s *Setup, id string) error {
	v, e := findVise(s, id)
	if e != nil {
		return e
	}
	if !v.Jaws.Fixed.Mounted {
		return errors.New("mount the fixed jaw first")
	}
	NormalizeStockOrientation(s)
	syncOrigin := isStockFrontLeftTopOrigin(s.WorkOrigin, s.Stock)
	h := &s.Stock.Holding
	h.ViseID = id
	if h.SupportHeight == 0 {
		h.SupportHeight = Fixtures().SupportHeight
	}
	p, basis := referencePose(*v)
	_, between := stockSpansInJaw(s.Stock.Size, p.Yaw)
	s.Stock.Pose = Pose{Position: p.Apply(Vec3{h.AlongFace, -between / 2, 0}), Yaw: 0}
	s.Stock.Pose.Position[2] = v.Jaws.Fixed.Pose.Position[2] + h.SupportHeight
	s.Stock.Removed = false
	s.Stock.SupportZ = s.Stock.Pose.Position[2]
	s.Stock.SupportKnown = false
	s.Stock.SeatedOnVise = ""
	if syncOrigin {
		lo, hi := StockBox(s.Stock).Bounds()
		s.WorkOrigin = Pose{Position: Vec3{lo[0], lo[1], hi[2]}, Yaw: 0}
	}
	h.Basis = basis
	h.SeatState = "planned"
	h.ClampState = "unclamped"
	h.CheckKey = ""
	h.Notes = []string{"Estimated placement against the reference; seating and clamping are not physically verified."}
	h.PlacementKey = placementKey(*s, *v)
	return nil
}

type ContactCheck struct {
	FixedOverlap      float64  `json:"fixed_lateral_overlap_mm"`
	AdjustableOverlap float64  `json:"adjustable_lateral_overlap_mm"`
	Valid             bool     `json:"valid"`
	GapMin            float64  `json:"gap_min_mm"`
	GapMax            float64  `json:"gap_max_mm"`
	Problems          []string `json:"problems"`
	Warnings          []string `json:"warnings"`
}

func CheckContact(s Setup) ContactCheck {
	NormalizeStockOrientation(&s)
	r := ContactCheck{Problems: []string{}, Warnings: []string{"Contact uses configured plane assumptions. Insert installation, clamping force, deflection and actual seating are unverified."}}
	h := s.Stock.Holding
	if s.Stock.Removed {
		r.Problems = append(r.Problems, "Stock is excluded from the setup preview; explicitly place it before checking contact.")
	}
	v, e := findVise(&s, h.ViseID)
	if e != nil {
		r.Problems = append(r.Problems, "Place stock against a fixed reference first.")
		return r
	}
	if h.SeatState != "planned" {
		r.Problems = append(r.Problems, "Stock placement/seating needs review.")
	}
	for _, j := range JawStatuses(s) {
		if j.ViseID == v.ID && !j.Valid {
			r.Problems = append(r.Problems, j.Kind+" mounting is not valid.")
		}
	}
	if h.SupportHeight < Fixtures().SupportHeight-.001 {
		r.Problems = append(r.Problems, "Support/parallels height is below the nominal jaw supports.")
	}
	along, between := stockSpansInJaw(s.Stock.Size, v.Jaws.Fixed.Pose.Yaw)
	stockFrame := Pose{Position: s.Stock.Pose.Position, Yaw: v.Jaws.Fixed.Pose.Yaw}
	if math.Abs(s.Stock.Pose.Yaw) > 0.5 {
		along, between = s.Stock.Size[0], s.Stock.Size[1]
		stockFrame = s.Stock.Pose
	}
	a := v.Jaws.Adjustable
	mi, ma := math.Inf(1), math.Inf(-1)
	for _, x := range []float64{-along / 2, along / 2} {
		p := a.Pose.Inverse(stockFrame.Apply(Vec3{x, -between / 2, 0}))
		gap := p[1] + inset(v.Jaws.AdjustableInset)
		mi = math.Min(mi, gap)
		ma = math.Max(ma, gap)
	}
	r.GapMin, r.GapMax = mi, ma
	if mi < -.1 || ma > .1 {
		r.Problems = append(r.Problems, "Adjustable contact gap/interference exceeds the 0.1 mm software comparison tolerance.")
	}
	local := a.Pose.Inverse(s.Stock.Pose.Position)
	halfWidth := (Fixtures().Components[3].Max[0] - Fixtures().Components[3].Min[0]) / 2
	if v.Jaws.Inserts != "" {
		halfWidth = SmoothInsert().Size[0] / 2
	}
	if math.Abs(local[0]) >= halfWidth+along/2 {
		r.Problems = append(r.Problems, "Stock has no lateral overlap with the adjustable jaw.")
	}
	fixedLocal := v.Jaws.Fixed.Pose.Inverse(s.Stock.Pose.Position)
	if math.Abs(fixedLocal[0]) >= halfWidth+along/2 {
		r.Problems = append(r.Problems, "Stock has no lateral overlap with the fixed jaw.")
	}
	overlap := func(x float64) float64 {
		return math.Max(0, math.Min(halfWidth, x+along/2)-math.Max(-halfWidth, x-along/2))
	}
	r.FixedOverlap = overlap(fixedLocal[0])
	r.AdjustableOverlap = overlap(local[0])
	if h.SupportHeight > v.Jaws.Reference.Height || h.SupportHeight+s.Stock.Size[2] < v.Jaws.Reference.Height {
		r.Problems = append(r.Problems, "Configured contact height lies outside the stock side; review parallels/support and contact geometry.")
	}
	if v.Jaws.Inserts != "" {
		r.Warnings = append(r.Warnings, "Smooth insert dimensions and 25.4 mm built-in parallels are nominal vendor geometry; actual seating and clamping remain unverified.")
		if h.SupportHeight >= SmoothInsert().TopHeight {
			r.Problems = append(r.Problems, "Stock support is above the smooth insert clamping face.")
		}
		if between < Fixtures().MinOpening {
			r.Problems = append(r.Problems, "Stock is narrower than the vendor's 5 mm minimum clamping width with built-in parallels.")
		}
	} else {
		r.Warnings = append(r.Warnings, "Lateral engagement uses the CAD jaw body width; actual insert-pad widths/contact areas are unknown.")
	}
	if v.Jaws.Reference.Inset == nil || v.Jaws.AdjustableInset == nil {
		r.Warnings = append(r.Warnings, "Insert offsets are unknown; zero offsets are hypothetical reference planes, not verified jaw engagement or support overlap.")
	} else if *v.Jaws.Reference.Inset <= 0 || *v.Jaws.AdjustableInset <= 0 {
		r.Warnings = append(r.Warnings, "Configured contact planes provide no ledge overlap; independent parallels/support must be established.")
	}
	r.Valid = len(r.Problems) == 0
	return r
}
func PreviewJaws(q JawRequest) (JawPreview, error) {
	old := Migrate(q.Setup)
	NormalizeStockOrientation(&old)
	s := copySetup(old)
	if e := s.validate(false); e != nil {
		return JawPreview{}, e
	}
	if q.Action == "" {
		bindJaws(&s)
		RefreshDependencies(&s)
		return JawPreview{s, JawStatuses(s), CheckContact(s)}, nil
	}
	v, e := findVise(&s, q.ViseID)
	if e != nil {
		return JawPreview{}, e
	}
	c := Fixtures()
	switch q.Action {
	case "smooth-inserts":
		useSmoothInserts(v)
	case "custom-inserts":
		v.Jaws.Inserts = ""
	case "rotate-setup":
		yaw := v.Jaws.Fixed.Pose.Yaw + 90
		if q.Rotation != nil {
			yaw = *q.Rotation
		}
		s, e = RotateSetup(s, v.ID, yaw)
		if e != nil {
			return JawPreview{}, e
		}
	case "mount":
		if q.Kind != "fixed" && q.Kind != "adjustable" {
			return JawPreview{}, errors.New("choose fixed or adjustable jaw")
		}
		j := &v.Jaws.Fixed
		if q.Kind == "adjustable" {
			j = &v.Jaws.Adjustable
		}
		generation := j.MountRevision + 1
		yaw, slot := j.Pose.Yaw, j.SlotOffset
		if q.Rotation != nil {
			yaw = *q.Rotation
		}
		if q.SlotOffset != nil {
			slot = *q.SlotOffset
		}
		anchor := q.Anchor
		if anchor == "" {
			anchor = j.Bolts[0]
		}
		if !finite(yaw) || math.Abs(yaw) > 360 || !finite(slot) {
			return JawPreview{}, errors.New("invalid rotation/slot offset")
		}
		mount, err := mountedJaw(c, s.Plate, q.Kind, anchor, yaw, slot)
		if err != nil {
			return JawPreview{}, err
		}
		mount.MountRevision = generation
		if q.Kind == "fixed" {
			moveJawAssembly(&s, v, mount)
		} else {
			*j = mount
		}
		bindJaws(&s)
	case "fit-adjustable":
		j := &v.Jaws.Adjustable
		generation := j.MountRevision + 1
		anchor := q.Anchor
		if anchor == "" {
			anchor = j.Bolts[0]
		}
		h, ok := holeByID(c, anchor)
		if !ok {
			return JawPreview{}, errors.New("choose an adjustable left bolt hole first")
		}
		_, between := stockSpansInJaw(s.Stock.Size, j.Pose.Yaw)
		desired := (Pose{Position: s.Stock.Pose.Position, Yaw: j.Pose.Yaw}).Apply(Vec3{0, -between / 2, 0})
		desired[2] = s.Plate.Size[2]
		rot := Pose{Position: desired, Yaw: j.Pose.Yaw}
		p := rot.Inverse(h.Position)
		shift := jawLocalShift(c, "adjustable")
		slot := p[1] - (c.SlotEnds[0][1]+c.SlotEnds[1][1])/2 - shift - inset(v.Jaws.AdjustableInset)
		*j, e = mountedJaw(c, s.Plate, "adjustable", anchor, j.Pose.Yaw, slot)
		if e != nil {
			return JawPreview{}, e
		}
		j.MountRevision = generation
		bindJaws(&s)
	case "place-stock":
		if q.SupportHeight != nil {
			s.Stock.Holding.SupportHeight = *q.SupportHeight
		}
		if q.AlongFace != nil {
			s.Stock.Holding.AlongFace = *q.AlongFace
		}
		if e = PlaceStock(&s, v.ID); e != nil {
			return JawPreview{}, e
		}
	case "remove-stock":
		s.Stock.Removed = true
		s.Stock.SeatedOnVise = ""
		s.Stock.Holding.SeatState = "needs-review"
		s.Stock.Holding.ClampState = "unclamped"
		s.Stock.Holding.PlacementKey = ""
		s.Stock.Holding.CheckKey = ""
		s.Stock.Holding.Notes = nil
	case "clear-adjustable-mount":
		j := &v.Jaws.Adjustable
		if j.Mounted {
			j.Mounted = false
			j.Bolts, j.Pins = [2]string{}, [2]string{}
			j.MountRevision++
			j.NeedsReposition = true
		}
	case "simulate-clamp":
		RefreshDependencies(&s)
		check := CheckContact(s)
		if !check.Valid {
			return JawPreview{}, errors.New("contact/seating checks have unresolved problems")
		}
		s.Stock.Holding.ClampState = "simulated"
		s.Stock.Holding.CheckKey = StockKey(s)
	case "report-clamped":
		if !q.OperatorReported {
			return JawPreview{}, errors.New("operator confirmation of an existing physical clamp is required")
		}
		if s.Stock.Removed {
			return JawPreview{}, errors.New("place stock before reporting a physical clamp")
		}
		s.Stock.Holding.ViseID = v.ID
		s.Stock.Holding.ClampState = "operator-reported"
		s.Stock.Holding.Notes = []string{"Operator reports stock physically clamped. Geometry and seating remain unverified; edits are locked until physical release is reported."}
	case "report-released":
		if !q.OperatorReported {
			return JawPreview{}, errors.New("operator confirmation of physical release is required")
		}
		s.Stock.Holding.ClampState = "unclamped"
		s.Stock.Holding.CheckKey = ""
		s.Stock.Holding.SeatState = "needs-review"
	default:
		return JawPreview{}, errors.New("unknown jaw action")
	}
	RefreshDependencies(&s)
	if e = CheckPhysicalLock(old, s, q.Action == "report-clamped" || q.Action == "report-released"); e != nil {
		return JawPreview{}, e
	}
	if e = s.validate(false); e != nil {
		return JawPreview{}, e
	}
	return JawPreview{s, JawStatuses(s), CheckContact(s)}, nil
}

func validFaceRegistration(r FaceRegistration) bool {
	if !validPose(r.Face) || !finite(r.AngleError) || !finite(r.OffsetError) || !finite(r.RMS) {
		return false
	}
	switch r.Source {
	case "simulation":
		return !r.HardwareVerified && (r.State == "simulated" || r.State == "stale")
	case "machine":
		return r.HardwareVerified && (r.State == "indicated" || r.State == "stale")
	default:
		return false
	}
}

func validateJaws(s Setup, mounts bool) error {
	for _, v := range s.Vises {
		if v.Jaws == nil {
			return errors.New("schema 3 requires separate fixed and adjustable jaw components")
		}
		j := v.Jaws
		if e := validateInserts(v); e != nil {
			return e
		}
		if j.MeasuredStepHeightMM != nil && (!finite(*j.MeasuredStepHeightMM) || *j.MeasuredStepHeightMM <= 0 || *j.MeasuredStepHeightMM > 20) {
			return errors.New("measured step height must be greater than 0 and at most 20 mm")
		}
		for _, m := range []JawMount{j.Fixed, j.Adjustable} {
			if m.MountRevision < 0 || !validPose(m.Pose) || !finite(m.SlotOffset) || math.Abs(m.SlotOffset) > 10000 {
				return errors.New("invalid jaw pose or slot offset")
			}
		}
		for _, x := range []*float64{j.Reference.Inset, j.AdjustableInset} {
			if x != nil && (!finite(*x) || *x < 0 || *x > 30) {
				return errors.New("contact inset must be unknown or 0–30 mm, with unverified physical geometry")
			}
		}
		if !finite(j.Reference.Height) || j.Reference.Height <= 0 || j.Reference.Height > 100 || !finite(j.Reference.Span) || j.Reference.Span < 5 || j.Reference.Span > 90 || len(j.Reference.Description) > 200 {
			return errors.New("invalid reference sampling height/span/description")
		}
		if len(j.RegistrationHistory) > 20 {
			return errors.New("at most 20 prior face indications retained in a setup")
		}
		regs := append([]FaceRegistration{}, j.RegistrationHistory...)
		if j.Registration != nil {
			regs = append(regs, *j.Registration)
		}
		for _, r := range regs {
			if !validFaceRegistration(r) {
				return errors.New("face registration must be either a finite simulated/stale record or a hardware-verified machine/stale indication")
			}
		}
	}
	if s.Intended != nil && s.Intended.FixedRegistration != nil {
		if !validFaceRegistration(*s.Intended.FixedRegistration) {
			return errors.New("intended setup fixed registration is invalid")
		}
	}
	h := s.Stock.Holding
	if !finite(h.SupportHeight) || h.SupportHeight < 0 || h.SupportHeight > 500 || !finite(h.AlongFace) || math.Abs(h.AlongFace) > 1000 {
		return errors.New("invalid support height or along-face offset")
	}
	if h.ClampState != "unclamped" && h.ClampState != "simulated" && h.ClampState != "needs-review" && h.ClampState != "operator-reported" {
		return errors.New("invalid clamping state")
	}
	if h.SeatState != "unverified" && h.SeatState != "planned" && h.SeatState != "needs-review" {
		return errors.New("invalid seating state")
	}
	if h.ViseID != "" {
		if _, e := findVise(&s, h.ViseID); e != nil && h.SeatState != "needs-review" {
			return e
		}
	}
	if mounts {
		for _, r := range JawStatuses(s) {
			if !r.Mounted {
				continue
			}
			if !r.Valid {
				return fmt.Errorf("%s %s: %v", r.ViseID, r.Kind, r.Problems)
			}
			v, _ := findVise(&s, r.ViseID)
			j := v.Jaws.Fixed
			if r.Kind == "adjustable" {
				j = v.Jaws.Adjustable
			}
			if j.Bolts != r.Bolts || j.Pins != r.Pins {
				return errors.New("jaw hole identities differ from its mounting pose")
			}
		}
	}
	return nil
}
