package workspace

import (
	"errors"
	"fmt"
	"math"
)

type PlanRequest struct {
	Revision  int     `json:"revision"`
	Kind      string  `json:"kind"`
	Clearance float64 `json:"clearance_mm"`
	Search    float64 `json:"search_mm"`
	Feed      float64 `json:"feed_mm_min"`
}
type Contact struct {
	Label    string `json:"label"`
	Face     string `json:"face"`
	Start    Vec3   `json:"start"`
	End      Vec3   `json:"end"`
	Expected Vec3   `json:"expected"`
	Contact  *Vec3  `json:"contact,omitempty"`
}
type PathSegment struct {
	Kind  string `json:"kind"`
	Start Vec3   `json:"start"`
	End   Vec3   `json:"end"`
}
type Plan struct {
	Dependencies       string        `json:"setup_dependency_key"`
	ID                 string        `json:"id"`
	Revision           int           `json:"revision"`
	Spec               PlanRequest   `json:"spec"`
	Setup              Setup         `json:"setup"`
	Frame              string        `json:"frame"`
	HardwareExecutable bool          `json:"hardware_executable"`
	SimulationAllowed  bool          `json:"simulation_allowed"`
	Summary            string        `json:"summary"`
	Warnings           []string      `json:"warnings"`
	Problems           []string      `json:"problems"`
	Contacts           []Contact     `json:"contacts"`
	Paths              []PathSegment `json:"paths"`
}

func PlanMeasurement(s Setup, q PlanRequest) (Plan, error) {
	p := Plan{Dependencies: StockKey(s), Revision: s.Revision, Spec: q, Setup: s, Frame: "plate/mm", Warnings: []string{}, Problems: []string{}, Contacts: []Contact{}, Paths: []PathSegment{}}
	if e := s.Validate(); e != nil {
		return p, e
	}
	if q.Revision != s.Revision {
		return p, errors.New("setup revision changed; create a new plan")
	}
	if q.Kind != "top" && q.Kind != "corner" && q.Kind != "rectangle" {
		return p, errors.New("measurement kind must be top, corner or rectangle")
	}
	if !finite(q.Clearance) || q.Clearance < 1 || q.Clearance > 100 || !finite(q.Search) || q.Search < 1 || q.Search > 50 || !finite(q.Feed) || q.Feed < 1 || q.Feed > 300 {
		return p, errors.New("preview limits: clearance 1–100 mm, search 1–50 mm, feed 1–300 mm/min")
	}
	if q.Search/2 <= s.Stock.Uncertainty {
		p.Problems = append(p.Problems, "Search distance does not cover the estimated stock-position uncertainty.")
	}
	p.Warnings = append(p.Warnings, "Software preview only. No machine commands are generated or sent.", "Fixture dimensions, probe envelope, calibration, machine limits and plate registration are unverified.", "Routes start at a hypothetical clearance position, not the live spindle position. Stopping distance and cable/collet/spindle clearance still require physical qualification.")
	if s.Probe.Kind == "unknown" {
		p.Warnings = append(p.Warnings, "Assuming an XYZ touch probe for simulation; installed hardware is unknown.")
	} else if q.Kind != "top" && s.Probe.Kind != "xyz" {
		p.Warnings = append(p.Warnings, "Selected hardware does not establish side-contact capability. XYZ contacts are hypothetical.")
	}
	if s.Probe.StemDiameter >= s.Probe.TipDiameter {
		p.Warnings = append(p.Warnings, "Stem diameter is at least the tip diameter; side clearance is unverified.")
	}
	if s.Probe.Kind == "corner-block" {
		p.Warnings = append(p.Warnings, "Corner-block geometry and contact offsets are not modeled; this preview assumes a spherical touch-probe tip.")
	}
	if !s.Stock.SupportKnown {
		p.Warnings = append(p.Warnings, "Bottom support is not independently known; thickness cannot be measured from top contacts alone.")
	}
	if s.Stock.Removed {
		p.Problems = append(p.Problems, "Stock is excluded from the setup; place it before stock probing.")
	}
	if h := s.Stock.Holding; h.ViseID != "" {
		if h.SeatState != "planned" {
			p.Problems = append(p.Problems, "Stock seating needs review; explicitly place/seat the stock.")
		}
		if h.ClampState != "simulated" && h.ClampState != "operator-reported" {
			p.Problems = append(p.Problems, "Record simulated clamping or an existing operator-reported physical clamp before planning stock contacts.")
		}
		if h.CheckKey != "" && h.CheckKey != StockKey(s) {
			p.Problems = append(p.Problems, "Clamping/clearance dependencies changed; check again.")
		}
	}
	st := s.Stock
	x, y, z := st.Size[0]/2, st.Size[1]/2, st.Size[2]
	radius := s.Probe.TipDiameter / 2
	safe := st.Pose.Position[2] + z + s.Stock.Uncertainty + q.Clearance + radius
	for _, o := range Obstacles(s) {
		_, max := o.Bounds()
		safe = math.Max(safe, max[2]+q.Clearance+radius)
	}
	addContact := func(face string, point, dir Vec3) {
		expected := st.Pose.Apply(point)
		start, end := st.Pose.Apply(sub(point, mul(dir, q.Search/2))), st.Pose.Apply(add(point, mul(dir, q.Search/2)))
		if face == "top" {
			start[2] = safe
		}
		p.Contacts = append(p.Contacts, Contact{Label: fmt.Sprintf("%02d · %s", len(p.Contacts)+1, face), Face: face, Start: start, End: end, Expected: expected})
	}
	if q.Kind != "top" {
		depth := math.Min(3, z/3)
		sideZ := z - depth
		if q.Kind == "corner" {
			addContact("xmin", Vec3{-x - radius, 0, sideZ}, Vec3{1, 0, 0})
			addContact("ymin", Vec3{0, -y - radius, sideZ}, Vec3{0, 1, 0})
		} else {
			for _, fraction := range []float64{-.35, .35} {
				addContact("xmin", Vec3{-x - radius, y * fraction, sideZ}, Vec3{1, 0, 0})
				addContact("xmax", Vec3{x + radius, y * fraction, sideZ}, Vec3{-1, 0, 0})
				addContact("ymin", Vec3{x * fraction, -y - radius, sideZ}, Vec3{0, 1, 0})
				addContact("ymax", Vec3{x * fraction, y + radius, sideZ}, Vec3{0, -1, 0})
			}
		}
	}
	for _, point := range []Vec3{{-x * .5, -y * .5, z + radius}, {x * .5, -y * .5, z + radius}, {0, y * .5, z + radius}} {
		addContact("top", point, Vec3{0, 0, -1})
	}
	var last *Vec3
	for _, c := range p.Contacts {
		above := c.Start
		above[2] = safe
		if last != nil {
			p.Paths = append(p.Paths, PathSegment{"traverse", *last, above})
		}
		p.Paths = append(p.Paths, PathSegment{"approach", above, c.Start}, PathSegment{"search", c.Start, c.End}, PathSegment{"retract", c.Expected, c.Start}, PathSegment{"lift", c.Start, above})
		v := above
		last = &v
	}
	seen := map[string]bool{}
	for _, path := range p.Paths {
		for _, o := range Obstacles(s) {
			if EnvelopeHits(path.Start, path.End, o, s.Probe, .25) {
				msg := path.Kind + " intersects approximate " + o.Name
				if !seen[msg] {
					p.Problems = append(p.Problems, msg)
					seen[msg] = true
				}
			}
		}
	}
	for _, path := range p.Paths {
		if path.Kind == "traverse" || path.Kind == "approach" || path.Kind == "lift" {
			if EnvelopeHits(path.Start, path.End, StockBox(s.Stock), s.Probe, s.Stock.Uncertainty+.25) {
				msg := path.Kind + " enters the estimated stock envelope"
				if !seen[msg] {
					p.Problems = append(p.Problems, msg)
					seen[msg] = true
				}
			}
		}
	}
	p.SimulationAllowed = len(p.Problems) == 0
	p.Summary = fmt.Sprintf("%d contacts · %s · revision %d · %.0f mm/min (simulation)", len(p.Contacts), q.Kind, s.Revision, q.Feed)
	return p, nil
}

type SimulationRequest struct {
	PlanID    string  `json:"plan_id"`
	Offset    Vec3    `json:"offset_mm"`
	SizeDelta Vec3    `json:"size_delta_mm"`
	YawDelta  float64 `json:"yaw_delta_degrees"`
	Fault     string  `json:"fault"`
}
type Measurement struct {
	ID             string         `json:"id"`
	PlanID         string         `json:"plan_id"`
	Revision       int            `json:"revision"`
	Simulated      bool           `json:"simulated"`
	State          string         `json:"state"`
	Contacts       []Contact      `json:"contacts"`
	Observed       map[string]any `json:"observed"`
	MeasuredFields []string       `json:"measured_fields"`
	InferredFields []string       `json:"inferred_fields"`
	Notes          []string       `json:"notes"`
	PreviewStock   *Stock         `json:"preview_stock,omitempty"`
}

func Simulate(p Plan, q SimulationRequest) (Measurement, error) {
	m := Measurement{PlanID: p.ID, Revision: p.Revision, Simulated: true, State: "failed", Contacts: []Contact{}, Observed: map[string]any{}, MeasuredFields: []string{}, InferredFields: []string{}, Notes: []string{"Synthetic geometry contacts, not physical measurements. No work offsets are changed."}}
	if !p.SimulationAllowed {
		return m, errors.New("plan has unresolved geometric problems")
	}
	if !validVec(q.Offset, false) || !validVec(q.SizeDelta, false) || !finite(q.YawDelta) || math.Abs(q.YawDelta) > 10 {
		return m, errors.New("invalid simulated geometry or angle (maximum ±10°)")
	}
	if q.Fault != "" && q.Fault != "no-contact" && q.Fault != "stuck" && q.Fault != "disconnect" {
		return m, errors.New("unknown simulation fault")
	}
	truth := p.Setup.Stock
	truth.Pose.Position = add(truth.Pose.Position, q.Offset)
	truth.Size = add(truth.Size, q.SizeDelta)
	truth.Pose.Yaw += q.YawDelta
	if !validVec(truth.Size, true) {
		return m, errors.New("simulated stock dimensions must be positive")
	}
	if q.Fault == "stuck" {
		m.Notes = append(m.Notes, "Probe was already triggered; no contacts accepted.")
		return m, nil
	}
	r := p.Setup.Probe.TipDiameter / 2
	groups := map[string][]Vec3{}
	for i, c := range p.Contacts {
		if q.Fault == "disconnect" && i == 1 {
			m.Notes = append(m.Notes, "Simulated disconnect; partial observations retained, fit discarded.")
			return m, nil
		}
		point, hit := SegmentBox(c.Start, c.End, StockBox(truth), r)
		if q.Fault == "no-contact" || !hit {
			m.Notes = append(m.Notes, "No contact within planned search; no stock update proposed.")
			return m, nil
		}
		if _, inside := SegmentBox(c.Start, c.Start, StockBox(truth), r); inside {
			m.Notes = append(m.Notes, "Search starts in simulated stock; no stock update proposed.")
			return m, nil
		}
		c.Contact = &point
		m.Contacts = append(m.Contacts, c)
		groups[c.Face] = append(groups[c.Face], point)
	}
	// Three top contacts determine a plane. Report its slope as well as elevation;
	// the current truth model is a box with XY rotation, so its top is planar.
	top := groups["top"]
	topZ := 0.0
	for _, v := range top {
		topZ += v[2] - r
	}
	topZ /= float64(len(top))
	m.Observed["top_z_mm"] = topZ
	m.MeasuredFields = append(m.MeasuredFields, "top_z_mm")
	preview := p.Setup.Stock
	preview.Pose.Position[2] = topZ - preview.Size[2]
	m.InferredFields = append(m.InferredFields, "bottom Z inferred from estimated thickness")
	if p.Setup.Stock.SupportKnown {
		height := topZ - p.Setup.Stock.SupportZ
		if height <= 0 {
			m.Notes = append(m.Notes, "Measured top is below the declared support; fit discarded.")
			return m, nil
		}
		m.Observed["height_mm"] = height
		m.MeasuredFields = append(m.MeasuredFields, "height_mm")
		preview.Pose.Position[2] = p.Setup.Stock.SupportZ
		preview.Size[2] = height
		m.InferredFields = []string{"bottom Z uses declared support plane and seating assumption"}
	}
	if p.Spec.Kind == "rectangle" {
		a, b := groups["xmin"][0], groups["xmin"][1]
		t := sub(b, a)
		length := math.Hypot(t[0], t[1])
		if length < .1 {
			return m, errors.New("contacts do not establish an edge direction")
		}
		nx := Vec3{t[1] / length, -t[0] / length, 0}
		ny := Vec3{-nx[1], nx[0], 0}
		average := func(face string, axis Vec3) float64 {
			sum := 0.0
			for _, v := range groups[face] {
				sum += dot(v, axis)
			}
			return sum / float64(len(groups[face]))
		}
		xmin, xmax := average("xmin", nx)+r, average("xmax", nx)-r
		ymin, ymax := average("ymin", ny)+r, average("ymax", ny)-r
		if xmax <= xmin || ymax <= ymin {
			return m, errors.New("contacts do not describe a positive rectangular stock size")
		}
		center := add(mul(nx, (xmin+xmax)/2), mul(ny, (ymin+ymax)/2))
		yaw := math.Atan2(nx[1], nx[0]) * 180 / math.Pi
		m.Observed["center_xy_mm"] = []float64{center[0], center[1]}
		m.Observed["length_mm"] = xmax - xmin
		m.Observed["width_mm"] = ymax - ymin
		m.Observed["yaw_degrees"] = yaw
		m.MeasuredFields = append(m.MeasuredFields, "center_xy_mm", "length_mm", "width_mm", "yaw_degrees")
		preview.Pose.Position[0], preview.Pose.Position[1] = center[0], center[1]
		preview.Pose.Yaw = yaw
		preview.Size[0], preview.Size[1] = xmax-xmin, ymax-ymin
	} else if p.Spec.Kind == "corner" {
		angle := p.Setup.Stock.Pose.Yaw * math.Pi / 180
		nx, ny := Vec3{math.Cos(angle), math.Sin(angle), 0}, Vec3{-math.Sin(angle), math.Cos(angle), 0}
		corner := add(mul(nx, dot(groups["xmin"][0], nx)+r), mul(ny, dot(groups["ymin"][0], ny)+r))
		m.Observed["corner_xy_mm"] = []float64{corner[0], corner[1]}
		m.MeasuredFields = append(m.MeasuredFields, "corner_xy_mm")
		m.InferredFields = append(m.InferredFields, "XY angle and dimensions assumed from setup")
		center := add(corner, add(mul(nx, preview.Size[0]/2), mul(ny, preview.Size[1]/2)))
		preview.Pose.Position[0], preview.Pose.Position[1] = center[0], center[1]
	} else {
		m.InferredFields = append(m.InferredFields, "XY placement, angle, length and width remain estimated")
	}
	m.State = "completed"
	m.PreviewStock = &preview
	return m, nil
}
