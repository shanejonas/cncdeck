package workspace

import (
	"errors"
	"fmt"
	"math"
	"time"
)

type FaceRegistration struct {
	ID               string    `json:"id"`
	Key              string    `json:"fixed_reference_key"`
	State            string    `json:"state"`
	Source           string    `json:"source"`
	HardwareVerified bool      `json:"hardware_verified"`
	Face             Pose      `json:"face"`
	AngleError       float64   `json:"alignment_error_degrees"`
	OffsetError      float64   `json:"normal_offset_mm"`
	AcrossSpan       float64   `json:"error_across_span_mm"`
	RMS              float64   `json:"fit_rms_mm"`
	WithinTolerance  bool      `json:"within_alignment_tolerance"`
	Contacts         []Vec3    `json:"surface_contacts"`
	Reason           string    `json:"reason"`
	MeasuredAt       time.Time `json:"measured_at"`
}
type FaceRequest struct {
	Setup     Setup   `json:"setup"`
	ViseID    string  `json:"vise_id"`
	Search    float64 `json:"search_mm"`
	Clearance float64 `json:"clearance_mm"`
	Offset    float64 `json:"simulated_offset_mm"`
	Angle     float64 `json:"simulated_angle_degrees"`
	Fault     string  `json:"fault"`
}
type FacePlan struct {
	Key                string        `json:"key"`
	HardwareExecutable bool          `json:"hardware_executable"`
	SimulationAllowed  bool          `json:"simulation_allowed"`
	Contacts           []Contact     `json:"contacts"`
	Paths              []PathSegment `json:"paths"`
	Problems           []string      `json:"problems"`
	Warnings           []string      `json:"warnings"`
}
type FaceResult struct {
	Setup        Setup             `json:"setup"`
	Plan         FacePlan          `json:"plan"`
	Registration *FaceRegistration `json:"registration,omitempty"`
	State        string            `json:"state"`
}

func PlanFace(q FaceRequest) (FacePlan, error) {
	s := Migrate(q.Setup)
	p := FacePlan{Contacts: []Contact{}, Paths: []PathSegment{}, Problems: []string{}, Warnings: []string{
		"This plate-coordinate preview uses the configured XYZ probe dimensions. The staged machine sweep has its own path review.",
		"Five contacts fit normal face position and XY angle. Along-face origin, support height and machine registration remain assumed.",
		"Probing measures alignment error. Physical adjustment aligns the jaw; then re-measure. This plan never aligns or moves the jaw.",
		"Reference installation, probe pretravel, stopping distance, spindle and cables remain unverified.",
	}}
	if e := s.Validate(); e != nil {
		return p, e
	}
	v, e := findVise(&s, q.ViseID)
	if e != nil {
		return p, e
	}
	if !finite(q.Search) || q.Search < 1 || q.Search > 30 || !finite(q.Clearance) || q.Clearance < 1 || q.Clearance > 100 {
		return p, errors.New("face plan requires search 1–30 mm and clearance 1–100 mm")
	}
	for _, j := range JawStatuses(s) {
		if j.ViseID == v.ID && j.Kind == "fixed" && !j.Valid {
			p.Problems = append(p.Problems, "Mount the fixed jaw on valid holes before indication.")
		}
	}
	if v.Jaws.Reference.Inset == nil {
		p.Warnings = append(p.Warnings, "Insert inset is unknown. The zero-inset plane is a simulation assumption, not an identified contact surface.")
	}
	if s.Probe.Kind != "xyz" {
		p.Warnings = append(p.Warnings, "Installed side-contact capability is unverified; XYZ contacts are hypothetical.")
	}
	pose := v.Jaws.Fixed.Pose
	radius := s.Probe.TipDiameter / 2
	ref := v.Jaws.Reference
	if v.Jaws.Inserts != "" {
		insert := SmoothInsert()
		if ref.Span > insert.Size[0] || ref.Height < insert.SupportHeight || ref.Height >= insert.TopHeight {
			p.Problems = append(p.Problems, "Indication contacts must lie on the exposed smooth insert face; review sample span and contact height.")
		}
	}
	safe := pose.Position[2] + ref.Height + q.Clearance + radius
	obstacles := Obstacles(s)
	if !s.Stock.Removed {
		obstacles = append(obstacles, StockBox(s.Stock))
	}
	for _, b := range obstacles {
		_, max := b.Bounds()
		safe = math.Max(safe, max[2]+q.Clearance+radius)
	}
	var last *Vec3
	for i := 0; i < 5; i++ {
		x := ref.Span * (float64(i)/4 - .5)
		y := inset(ref.Inset) - radius
		expected := pose.Apply(Vec3{x, y, ref.Height})
		start := pose.Apply(Vec3{x, y - q.Search/2, ref.Height})
		end := pose.Apply(Vec3{x, y + q.Search/2, ref.Height})
		above := start
		above[2] = safe
		p.Contacts = append(p.Contacts, Contact{Label: fmt.Sprintf("Face %d", i+1), Face: "fixed-reference", Start: start, End: end, Expected: expected})
		if last != nil {
			p.Paths = append(p.Paths, PathSegment{"traverse", *last, above})
		}
		p.Paths = append(p.Paths, PathSegment{"approach", above, start}, PathSegment{"search", start, end}, PathSegment{"retract", expected, start}, PathSegment{"lift", start, above})
		last = &above
	}
	seen := map[string]bool{}
	for _, path := range p.Paths {
		for _, o := range obstacles {
			hit := EnvelopeHits(path.Start, path.End, o, s.Probe, .25)
			// Contact with the declared reference is intentional. Stem/body still must
			// clear the fixed jaw; no other fixture or stock is excluded.
			if o.Name == v.ID+" fixed-jaw" && (path.Kind == "search" || path.Kind == "retract") {
				hit = sweptHits(path.Start, path.End, o, s.Probe.StemDiameter/2+.25, 0, s.Probe.StemLength+.25) || sweptHits(path.Start, path.End, o, s.Probe.BodyDiameter/2+.25, s.Probe.StemLength-.25, s.Probe.StemLength+s.Probe.BodyLength+.25)
			}
			if o.Name == v.ID+" fixed-insert" && (path.Kind == "search" || path.Kind == "retract") {
				// The nominal target is an intentional tip contact. Check the stem
				// and body only up to that contact, allowing tangency at the tip.
				start, end := path.Start, path.End
				if path.Kind == "search" {
					local := pose.Inverse(end)
					local[1] = inset(ref.Inset) - radius
					end = pose.Apply(local)
				}
				hit = sweptHits(start, end, o, math.Max(0, s.Probe.StemDiameter/2-.001), 0, s.Probe.StemLength) || sweptHits(start, end, o, s.Probe.BodyDiameter/2+.25, s.Probe.StemLength-.25, s.Probe.StemLength+s.Probe.BodyLength+.25)
			}
			if hit {
				msg := path.Kind + " intersects " + o.Name + " envelope"
				if !seen[msg] {
					p.Problems = append(p.Problems, msg)
					seen[msg] = true
				}
			}
		}
	}
	p.Key = fingerprint([]any{FixedKey(s, *v), s.Probe, q.Search, q.Clearance, obstacles})
	if v.Jaws.Inserts != "" {
		p.Warnings = append(p.Warnings, "Target insert clearance is checked up to nominal contact; no-contact stopping/overtravel clearance requires commissioning.")
	}
	p.SimulationAllowed = len(p.Problems) == 0
	return p, nil
}
func SimulateFace(q FaceRequest) (FaceResult, error) {
	s := copySetup(Migrate(q.Setup))
	plan, e := PlanFace(q)
	r := FaceResult{Setup: s, Plan: plan, State: "failed"}
	if e != nil {
		return r, e
	}
	if !plan.SimulationAllowed {
		return r, errors.New("face plan has unresolved clearance/mounting problems")
	}
	if !finite(q.Offset) || math.Abs(q.Offset) > 5 || !finite(q.Angle) || math.Abs(q.Angle) > 2 {
		return r, errors.New("simulated face error must be within ±5 mm and ±2 degrees")
	}
	if q.Fault != "" {
		if q.Fault != "no-contact" && q.Fault != "stuck" && q.Fault != "disconnect" {
			return r, errors.New("unknown indication fault")
		}
		r.Plan.Warnings = append(r.Plan.Warnings, "Simulated "+q.Fault+"; no new registration was accepted.")
		return r, nil
	}
	v, _ := findVise(&s, q.ViseID)
	ref := v.Jaws.Reference
	m := math.Tan(q.Angle * math.Pi / 180)
	b := inset(ref.Inset) + q.Offset
	radius := s.Probe.TipDiameter / 2
	xs, ys := []float64{}, []float64{}
	for i, c := range plan.Contacts {
		start, end := v.Jaws.Fixed.Pose.Inverse(c.Start), v.Jaws.Fixed.Pose.Inverse(c.End)
		y := b + m*start[0] - radius*math.Sqrt(1+m*m)
		if y <= start[1] || y > end[1] {
			r.Plan.Warnings = append(r.Plan.Warnings, "No valid contact within the planned search; previous registration retained.")
			return r, nil
		}
		center := v.Jaws.Fixed.Pose.Apply(Vec3{start[0], y, ref.Height})
		plan.Contacts[i].Contact = &center
		xs = append(xs, start[0])
		ys = append(ys, y)
	}
	meanX, meanY := 0., 0.
	for i := range xs {
		meanX += xs[i] / 5
		meanY += ys[i] / 5
	}
	num, den := 0., 0.
	for i := range xs {
		num += (xs[i] - meanX) * (ys[i] - meanY)
		den += (xs[i] - meanX) * (xs[i] - meanX)
	}
	slope := num / den
	intercept := meanY - slope*meanX + radius*math.Sqrt(1+slope*slope)
	rms := 0.
	contacts := []Vec3{}
	for i := range xs {
		delta := ys[i] - (meanY + slope*(xs[i]-meanX))
		rms += delta * delta
		normal := Vec3{-slope / math.Sqrt(1+slope*slope), 1 / math.Sqrt(1+slope*slope), 0}
		surface := add(Vec3{xs[i], ys[i], ref.Height}, mul(normal, radius))
		contacts = append(contacts, v.Jaws.Fixed.Pose.Apply(surface))
	}
	angle := math.Atan(slope) * 180 / math.Pi
	pose := v.Jaws.Fixed.Pose
	pose.Position = pose.Apply(Vec3{0, intercept, 0})
	pose.Yaw += angle
	registration := FaceRegistration{ID: fingerprint([]any{plan.Key, q.Offset, q.Angle, time.Now().UTC()}), Key: FixedKey(s, *v), State: "simulated", Source: "simulation", Face: pose, AngleError: angle, OffsetError: intercept - inset(ref.Inset), AcrossSpan: slope * ref.Span, RMS: math.Sqrt(rms / 5), WithinTolerance: math.Abs(angle) <= .02, Contacts: contacts, MeasuredAt: time.Now().UTC(), Reason: "Simulated face fit only; along-face origin and Z remain nominal. Alignment target ±0.02° is a software review threshold."}
	if v.Jaws.Registration != nil {
		v.Jaws.RegistrationHistory = append(v.Jaws.RegistrationHistory, *v.Jaws.Registration)
		if len(v.Jaws.RegistrationHistory) > 20 {
			v.Jaws.RegistrationHistory = v.Jaws.RegistrationHistory[len(v.Jaws.RegistrationHistory)-20:]
		}
	}
	v.Jaws.Registration = &registration
	RefreshDependencies(&s)
	r.Setup = s
	r.Plan = plan
	r.Registration = &registration
	r.State = "simulated"
	return r, nil
}
