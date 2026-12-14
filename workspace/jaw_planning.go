package workspace

import (
	"errors"
	"math"
	"sort"
)

type JawSearch struct {
	Setup     Setup  `json:"setup"`
	ViseID    string `json:"vise_id"`
	Mode      string `json:"mode"`
	StockSize Vec3   `json:"stock_size"`
}
type JawCandidate struct {
	ID              string       `json:"id"`
	SourceKey       string       `json:"source_key"`
	ViseID          string       `json:"vise_id"`
	Mode            string       `json:"mode"`
	Fixed           JawMount     `json:"fixed"`
	Adjustable      JawMount     `json:"adjustable"`
	Stock           Stock        `json:"stock"`
	Score           float64      `json:"reposition_score"`
	JawOffset       *float64     `json:"jaw_offset_mm,omitempty"`
	FixedMoved      bool         `json:"fixed_moved"`
	AdjustableMoved bool         `json:"adjustable_moved"`
	Warnings        []string     `json:"warnings"`
	Contact         ContactCheck `json:"contact_check"`
}
type JawAlternatives struct {
	SourceKey  string         `json:"source_key"`
	Candidates []JawCandidate `json:"candidates"`
	Rejected   map[string]int `json:"rejected"`
	Problems   []string       `json:"problems"`
	Warnings   []string       `json:"warnings"`
}
type IntendedSetup struct {
	Dependencies      string            `json:"installed_dependencies"`
	Candidate         JawCandidate      `json:"candidate"`
	State             string            `json:"state"`
	MovedJaws         []string          `json:"moved_jaws"`
	FixedRegistration *FaceRegistration `json:"fixed_registration,omitempty"`
	Requirements      []string          `json:"requirements"`
}

func jawSame(a, b JawMount) bool {
	a.NeedsReposition = false
	b.NeedsReposition = false
	a.MountRevision = 0
	b.MountRevision = 0
	return a == b
}
func jawDistance(a, b JawMount) float64 {
	angle := math.Abs(a.Pose.Yaw - b.Pose.Yaw)
	angle = math.Mod(angle, 360)
	angle = math.Min(angle, 360-angle)
	return norm(sub(a.Pose.Position, b.Pose.Position)) + angle*2
}

// Offset along the fixed face: zero means the jaws are directly opposite each
// other. Using the jaw frame makes this independent of the plate XY rotation.
func jawLateralOffset(fixed, adjustable JawMount) float64 {
	offset := fixed.Pose.Inverse(adjustable.Pose.Position)[0]
	if math.Abs(offset) < .001 {
		return 0
	}
	return math.Round(offset*1e6) / 1e6
}

func candidateBefore(a, b JawCandidate) bool {
	x, y := math.Abs(jawLateralOffset(a.Fixed, a.Adjustable)), math.Abs(jawLateralOffset(b.Fixed, b.Adjustable))
	if x != y {
		return x < y
	}
	if a.FixedMoved != b.FixedMoved {
		return !a.FixedMoved
	}
	if a.Score != b.Score {
		return a.Score < b.Score
	}
	return a.ID < b.ID
}
func SearchJaws(q JawSearch) (JawAlternatives, error) {
	s := copySetup(Migrate(q.Setup))
	NormalizeStockOrientation(&s)
	out := JawAlternatives{SourceKey: fingerprint(s), Candidates: []JawCandidate{}, Rejected: map[string]int{}, Problems: []string{}, Warnings: []string{
		"Candidates are separate intended configurations; searching changes neither installed jaw positions nor fixed-jaw registration.",
		"Ranking favors aligned jaws, then the smallest lateral offset. Among equally aligned mounts it favors keeping the fixed jaw, then less repositioning. Contact and support use nominal geometry; physical seating and clamping remain unverified.",
		"Known hole patterns, slot travel, rectangular plate boundary and component envelopes are checked. Fasteners, plate cutout support and machine enclosure are incomplete. Insert envelopes do not establish physical seating.",
	}}
	if e := s.validate(false); e != nil {
		return out, e
	}
	v, e := findVise(&s, q.ViseID)
	if e != nil {
		return out, e
	}
	if q.Mode != "both" && q.Mode != "adjustable" {
		return out, errors.New("search mode must be both or adjustable")
	}
	if !validVec(q.StockSize, true) {
		return out, errors.New("positive finite stock XYZ required")
	}
	if q.StockSize[0] > s.Plate.Size[0] || q.StockSize[1] > s.Plate.Size[1] {
		out.Problems = append(out.Problems, "Stock dimensions exceed the fixture plate outline; this planner requires stock inside the plate outline.")
		return out, nil
	}
	c := Fixtures()
	original := *v.Jaws
	s.Stock.Size = q.StockSize
	s.Stock.Pose.Yaw = 0
	s.Stock.Removed = false
	s.Stock.Holding.ViseID = v.ID
	if s.Stock.Holding.SupportHeight == 0 {
		s.Stock.Holding.SupportHeight = c.SupportHeight
	}
	fixed := []JawMount{}
	contactProblems := map[string]bool{}
	if q.Mode == "adjustable" {
		r := checkJaw(c, s, v.ID, "fixed", original.Fixed)
		if !r.Valid {
			out.Problems = append(out.Problems, "Normal setup requires a valid unchanged fixed-jaw mount.")
			return out, nil
		}
		fixed = append(fixed, original.Fixed)
	} else {
		for _, yaw := range []float64{original.Fixed.Pose.Yaw, math.Mod(original.Fixed.Pose.Yaw+90, 360), math.Mod(original.Fixed.Pose.Yaw+180, 360), math.Mod(original.Fixed.Pose.Yaw+270, 360)} {
			for _, h := range c.Holes {
				f, _ := mountedJaw(c, s.Plate, "fixed", h.ID, yaw, 0)
				r := checkJaw(c, s, v.ID, "fixed", f)
				if !r.Valid {
					out.Rejected["fixed mount/pins/boundary"]++
					continue
				}
				f.Bolts, f.Pins = r.Bolts, r.Pins
				fixed = append(fixed, f)
			}
		}
	}
	for _, f := range fixed {
		if jawSame(f, original.Fixed) {
			f = original.Fixed
		} else {
			f.MountRevision = original.Fixed.MountRevision + 1
		}
		v.Jaws.Fixed = f
		v.Jaws.Registration = original.Registration
		if !jawSame(f, original.Fixed) {
			v.Jaws.Registration = nil
		}
		if e = PlaceStock(&s, v.ID); e != nil {
			return out, e
		}
		stockBounds := StockBox(s.Stock)
		mi, ma := stockBounds.Bounds()
		if mi[0] < 0 || mi[1] < 0 || ma[0] > s.Plate.Size[0] || ma[1] > s.Plate.Size[1] {
			out.Rejected["stock outside plate outline"]++
			continue
		}
		// Desired adjustable contact is the opposite stock edge. Choose real bolt
		// pairs whose centers can reach it through the actual 20 mm slots.
		_, between := stockSpansInJaw(s.Stock.Size, f.Pose.Yaw)
		face := (Pose{Position: s.Stock.Pose.Position, Yaw: f.Pose.Yaw}).Apply(Vec3{0, -between / 2, 0})
		face[2] = s.Plate.Size[2]
		desired := Pose{Position: face, Yaw: f.Pose.Yaw}
		d := (Pose{Yaw: f.Pose.Yaw}).Apply(Vec3{0, inset(v.Jaws.AdjustableInset), 0})
		desired.Position = add(desired.Position, d)
		for _, h := range c.Holes {
			p := desired.Inverse(h.Position)
			slot := p[1] - (c.SlotEnds[0][1]+c.SlotEnds[1][1])/2 - jawLocalShift(c, "adjustable")
			if math.Abs(slot) > 10+.00001 {
				out.Rejected["adjustable slot travel"]++
				continue
			}
			a, _ := mountedJaw(c, s.Plate, "adjustable", h.ID, f.Pose.Yaw, slot)
			r := checkJaw(c, s, v.ID, "adjustable", a)
			if !r.Valid {
				out.Rejected["adjustable bolt pattern/boundary"]++
				continue
			}
			a.Bolts, a.Pins = r.Bolts, r.Pins
			if jawSame(a, original.Adjustable) {
				a = original.Adjustable
			} else {
				a.MountRevision = original.Adjustable.MountRevision + 1
			}
			v.Jaws.Adjustable = a
			valid := true
			for _, status := range JawStatuses(s) {
				if status.Mounted && !status.Valid {
					valid = false
				}
			}
			if !valid {
				out.Rejected["shared holes/component clearance"]++
				continue
			}
			for _, other := range s.Vises {
				if other.ID == v.ID {
					continue
				}
				for _, box := range MountedComponents(other) {
					if boxesOverlap(StockBox(s.Stock), box) {
						valid = false
					}
				}
			}
			if !valid {
				out.Rejected["stock versus other fixtures"]++
				continue
			}
			contact := CheckContact(s)
			if !contact.Valid {
				out.Rejected["stock contact/support"]++
				for _, problem := range contact.Problems {
					contactProblems[problem] = true
				}
				continue
			}
			candidate := JawCandidate{SourceKey: out.SourceKey, ViseID: v.ID, Mode: q.Mode, Fixed: f, Adjustable: a, Stock: s.Stock, FixedMoved: !jawSame(f, original.Fixed), AdjustableMoved: !jawSame(a, original.Adjustable), Warnings: contact.Warnings, Contact: contact}
			offset := jawLateralOffset(f, a)
			candidate.JawOffset = &offset
			// Retain the movement metric for JSON clients; alignment takes priority
			// over it when ordering candidates.
			candidate.Score = jawDistance(f, original.Fixed)*4 + jawDistance(a, original.Adjustable)
			if candidate.FixedMoved {
				candidate.Score += 1000
			}
			candidate.ID = fingerprint(candidate)
			out.Candidates = append(out.Candidates, candidate)
		}
	}
	sort.SliceStable(out.Candidates, func(i, j int) bool {
		return candidateBefore(out.Candidates[i], out.Candidates[j])
	})
	if len(out.Candidates) > 0 && jawLateralOffset(out.Candidates[0].Fixed, out.Candidates[0].Adjustable) != 0 {
		out.Warnings = append(out.Warnings, "No aligned mount fits the checked geometry. These alternatives have a lateral offset.")
	}
	if len(out.Candidates) > 24 {
		out.Candidates = out.Candidates[:24]
	}
	if len(out.Candidates) == 0 {
		out.Problems = append(out.Problems, "No nominal pair satisfies the checked hole, travel, stock/contact and clearance constraints. See rejection counts; unknown geometry was not invented.")
		details := []string{}
		for problem := range contactProblems {
			details = append(details, problem)
		}
		sort.Strings(details)
		out.Problems = append(out.Problems, details...)
	}
	return out, nil
}

// Commit records an intended setup alongside the installed one. It never
// updates installed jaws, registration or physical clamping assertions.
func CommitCandidate(s Setup, candidate JawCandidate) (Setup, error) {
	s = copySetup(Migrate(s))
	NormalizeStockOrientation(&s)
	if candidate.SourceKey != fingerprint(s) {
		return s, errors.New("candidate is stale; search again from the current setup")
	}
	result, e := SearchJaws(JawSearch{Setup: s, ViseID: candidate.ViseID, Mode: candidate.Mode, StockSize: candidate.Stock.Size})
	if e != nil {
		return s, e
	}
	var found *JawCandidate
	for i := range result.Candidates {
		if result.Candidates[i].ID == candidate.ID {
			found = &result.Candidates[i]
			break
		}
	}
	if found == nil || fingerprint(candidate) != fingerprint(*found) {
		return s, errors.New("candidate was not reproduced by the mounting/clearance search")
	}
	intent := &IntendedSetup{Dependencies: StockKey(s), Candidate: *found, State: "awaiting-physical-reposition-and-verification", MovedJaws: []string{}, Requirements: []string{"Release any physical clamp before repositioning. No fixture or machine has moved.", "Re-establish stock seating/clamping and repeat affected stock measurements and clearance checks."}}
	if found.FixedMoved {
		intent.MovedJaws = append(intent.MovedJaws, "fixed")
		intent.Requirements = append(intent.Requirements, "Indicate the remounted fixed jaw again; its previous registration is inapplicable to this intended pose.")
	} else {
		v, _ := findVise(&s, candidate.ViseID)
		intent.FixedRegistration = v.Jaws.Registration
	}
	if found.AdjustableMoved {
		intent.MovedJaws = append(intent.MovedJaws, "adjustable")
	}
	intent.Candidate.Stock.Holding.SeatState = "needs-review"
	intent.Candidate.Stock.Holding.ClampState = "needs-review"
	intent.Candidate.Stock.Holding.CheckKey = ""
	intent.Candidate.Fixed.NeedsReposition = found.FixedMoved
	intent.Candidate.Adjustable.NeedsReposition = found.AdjustableMoved
	s.Intended = intent
	return s, nil
}
