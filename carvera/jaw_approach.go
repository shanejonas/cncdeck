package carvera

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"cncdeck/workspace"
)

var jawApproachMoveSyntax = regexp.MustCompile(`^G53 G1 (X-?[0-9]{1,3}\.[0-9]{3} Y-?[0-9]{1,3}\.[0-9]{3} F(?:300|600|900)|Z-?[0-9]{1,3}\.[0-9]{3} F(?:120|600))$`)
var jawApproachProbeSyntax = regexp.MustCompile(`^G38\.(2 Z-[0-9]{1,2}\.[0-9]{3} F(?:90|180|240)|3 Z-[0-9]{1,2}\.[0-9]{3} F(?:90|180|240)|2 [XY]-?6\.000 F30)$`)

type JawPosition struct {
	Start      workspace.Vec3 `json:"start_machine_mm"`
	Overhead   workspace.Vec3 `json:"overhead_machine_mm"`
	AtOverhead bool           `json:"at_overhead"`
	XYBasis    string         `json:"xy_basis"`
}

type JawApproach struct {
	JawPosition
	TopSearch  float64        `json:"top_search_mm"`
	MinContact float64        `json:"min_top_contact_mm"`
	Outside    workspace.Vec3 `json:"first_search_xy_at_clearance_mm"`
	Gap        float64        `json:"estimated_gap_mm"`
	SideDrop   float64        `json:"side_center_below_top_trigger_mm"`
}

// Earlier profiles omitted the anchor settings from their public summary.
// Read only the matching, checksum-verified local backup.
func (c *Controller) anchorSettings(p MachineProfile) (map[string]string, error) {
	if p.Settings["coordinate.anchor1_x"] != "" && p.Settings["coordinate.anchor1_y"] != "" && p.Settings["coordinate.anchor_width"] != "" {
		return p.Settings, nil
	}
	cfg, err := c.Configuration(p.ConfigurationID)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(cfg.Directory, "config.txt"))
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(b)) != p.ConfigurationSHA256 {
		return nil, errors.New("saved plate anchor configuration checksum changed")
	}
	return configSettings(b)
}
func jawSetting(settings map[string]string, key string) (float64, error) {
	x, e := strconv.ParseFloat(settings[key], 64)
	if e != nil || !finite(x) {
		return 0, fmt.Errorf("missing or invalid %s in the machine profile", key)
	}
	return x, nil
}

func (c *Controller) jawPosition(s workspace.Setup, v workspace.Vise, profile MachineProfile, start workspace.Vec3) (JawPosition, workspace.Pose, error) {
	position := JawPosition{Start: start}
	plate := workspace.Pose{}
	if s.MachineFromPlate != nil {
		plate = *s.MachineFromPlate
		position.XYBasis = "Saved plate-to-machine XY"
	} else {
		settings, err := c.anchorSettings(profile)
		if err != nil {
			return position, plate, err
		}
		x, err := jawSetting(settings, "coordinate.anchor1_x")
		if err != nil {
			return position, plate, err
		}
		y, err := jawSetting(settings, "coordinate.anchor1_y")
		if err != nil {
			return position, plate, err
		}
		w, err := jawSetting(settings, "coordinate.anchor_width")
		if err != nil {
			return position, plate, err
		}
		if math.Abs(w-15) > .001 || s.Plate.HoleMapID != workspace.Fixtures().ID {
			return position, plate, errors.New("automatic XY needs the Rev 2 SMW Air plate and the 15 mm Makera anchor or a saved plate map")
		}
		// SMW STEP cylinders #12665 and #12579 are on the two stock dowel
		// centerlines at X=7.5 and Y=7.5. Estimate the inside corner of the
		// bracket half a bracket width from each line. This is an aiming point.
		plate.Position = workspace.Vec3{x - 7.5 - w/2, y - 7.5 - w/2, 0}
		position.XYBasis = "Nominal XY from Makera Anchor 1 and the SMW Rev 2 dowel centerlines"
	}
	clearance, err := jawSetting(profile.Settings, "coordinate.clearance_z")
	if err != nil {
		return position, plate, err
	}
	transitZ := clearance
	if start[2] > clearance && start[2] <= 0 {
		transitZ = start[2]
	}
	position.Overhead = plate.Apply(v.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, workspace.SmoothInsert().FixedOffset[1], 0}))
	position.Overhead[2] = transitZ
	position.AtOverhead = true
	for axis, want := range position.Overhead {
		if math.Abs(start[axis]-want) > jawPositionTolerance {
			position.AtOverhead = false
		}
	}
	return position, plate, nil
}

func (c *Controller) planJawApproach(s workspace.Setup, v workspace.Vise, profile MachineProfile, p *JawSweep, start workspace.Vec3, gap float64, setterZ *float64) (*JawApproach, error) {
	position, plate, err := c.jawPosition(s, v, profile, start)
	if err != nil {
		return nil, err
	}
	a := &JawApproach{JawPosition: position, Gap: gap}
	if start[2] < a.Overhead[2]-jawPositionTolerance || start[2] > 0 {
		p.Problems = append(p.Problems, fmt.Sprintf("Raise Z to at least the machine's configured clearance Z (%.1f mm) before approaching the jaw.", a.Overhead[2]))
	}
	insert := workspace.SmoothInsert()
	radius := s.Probe.TipDiameter / 2
	a.SideDrop = insert.TopHeight + radius - v.Jaws.Reference.Height
	if p.Mode == "find" {
		a.MinContact = 2
		if setterZ == nil || !finite(*setterZ) || *setterZ >= start[2]-2 {
			p.Problems = append(p.Problems, "A current tool-setter Z measurement is needed for the top search.")
		} else {
			a.TopSearch = math.Min(85, start[2]-*setterZ)
		}
		if gap != 0 {
			a.MinContact = gap - 1
			a.TopSearch = math.Min(a.TopSearch, gap+1)
			if a.TopSearch < a.MinContact {
				p.Problems = append(p.Problems, "The gap exceeds the tool-setter search limit.")
			}
		}
	}
	if v.Jaws.Reference.Height-radius <= insert.SupportHeight || v.Jaws.Reference.Height >= insert.TopHeight || radius <= 0 || a.SideDrop <= 0 {
		p.Problems = append(p.Problems, "The ball must clear the built-in parallel at the chosen face height.")
	}
	// Start 4 mm before the nominal trigger center. The initial 6 mm seek
	// accepts a contact in the middle 3 mm and measures the subsequent starts.
	outLocal := workspace.Vec3{-p.Span / 2, insert.Inset - radius - 4, v.Jaws.Reference.Height}
	a.Outside = plate.Apply(v.Jaws.Fixed.Pose.Apply(outLocal))
	a.Outside[2] = a.Overhead[2]
	if p.Mode == "find" && !a.AtOverhead {
		p.Problems = append(p.Problems, "Position above the center of the fixed insert before finding the face.")
	}
	first := v.Jaws.Fixed.Pose.Apply(outLocal)
	lastLocal := outLocal
	lastLocal[0] += p.Span
	lastLocal[1] += 6
	last := v.Jaws.Fixed.Pose.Apply(lastLocal)
	for _, box := range workspace.Obstacles(s) {
		if box.Name == v.ID+" fixed-insert" || box.Name == v.ID+" fixed-jaw" {
			continue
		} // intended face; PlanFace checks this jaw at the contact height.
		// Cover the entire strip in the jaw frame, including variation in the
		// first contact. Check each extreme normal line plus the connecting band.
		midLocal := outLocal
		midLocal[1] += 3
		endLocal := midLocal
		endLocal[0] += p.Span
		probe := s.Probe
		probe.TipDiameter += 6
		probe.StemDiameter += 6
		probe.BodyDiameter += 6
		pathStart := v.Jaws.Fixed.Pose.Apply(midLocal)
		pathEnd := v.Jaws.Fixed.Pose.Apply(endLocal)
		if workspace.EnvelopeHits(first, last, box, s.Probe, .25) || workspace.EnvelopeHits(pathStart, pathEnd, box, probe, .25) {
			p.Problems = append(p.Problems, "The search strip overlaps the modeled "+box.Name+".")
		}
	}
	axis := p.SearchAxis
	extent := a.Outside
	extent[axis] += 6 * p.SearchSign
	extent[1-axis] += p.TraverseSign * p.Span
	for i, key := range []string{"X", "Y", "Z"} {
		lim := profile.Axes[key]
		minVal := math.Min(a.Outside[i], math.Min(extent[i], a.Overhead[i]))
		maxVal := math.Max(a.Outside[i], math.Max(extent[i], a.Overhead[i]))
		if i == 2 && p.Mode == "find" {
			minVal = start[2] - a.TopSearch - a.SideDrop
		}
		hi := -5.
		if i == 2 {
			hi = 0
		}
		if lim.Maximum != nil {
			hi = math.Min(hi, *lim.Maximum)
		}
		if lim.Minimum == nil || minVal < *lim.Minimum+1 || maxVal > hi || start[i] < *lim.Minimum || start[i] > 0 || (lim.Maximum != nil && start[i] > *lim.Maximum) {
			p.Problems = append(p.Problems, "The planned "+key+" path exceeds machine travel for indication.")
		}
	}
	return a, nil
}

func (c *Controller) approachMove(t *transaction, p JawSweep, to workspace.Vec3, xy bool) error {
	cmd := fmt.Sprintf("G53 G1 Z%.3f F600", to[2])
	if xy {
		cmd = fmt.Sprintf("G53 G1 X%.3f Y%.3f F600", to[0], to[1])
	}
	if err := c.ack(t, jawApproachMove, cmd); err != nil {
		return err
	}
	if err := c.ack(t, jawWait, ""); err != nil {
		return err
	}
	return c.jawAt(t, p, to, false)
}
func (c *Controller) moveOverJaw(t *transaction, p JawSweep) error {
	return c.approachMove(t, p, p.Approach.Overhead, true)
}

// A contact must belong to the commanded straight segment. For the empty
// descent firmware must report no contact and the full commanded endpoint.
func (c *Controller) approachProbe(t *transaction, p JawSweep, start workspace.Vec3, axis int, travel float64, contact bool, near, far float64) (workspace.Vec3, error) {
	command := "G38.2"
	if !contact {
		command = "G38.3"
	}
	feed := 30
	if axis == 2 {
		feed = 180
	}
	cmd := fmt.Sprintf("%s %c%.3f F%d", command, "XYZ"[axis], travel, feed)
	if err := c.dispatch(t.ctx, t, jawApproachProbe, cmd); err != nil {
		return start, err
	}
	report, err := readJawProbe(t)
	if err != nil {
		return start, err
	}
	pt := workspace.Vec3(report.Position)
	if report.Contact != contact {
		if contact {
			return pt, errors.New("the probe did not find the surface within the search distance")
		}
		return pt, errors.New("the probe made contact while descending beside the part")
	}
	dist := (pt[axis] - start[axis]) * math.Copysign(1, travel)
	if dist < near-jawPositionTolerance || dist > far+jawPositionTolerance {
		return pt, errors.New("probe report outside the reviewed search window")
	}
	for i := range pt {
		if i != axis && math.Abs(pt[i]-start[i]) > jawPositionTolerance {
			return pt, errors.New("probe report left the commanded axis")
		}
	}
	return pt, c.jawAt(t, p, pt, contact)
}
func (c *Controller) findJaw(t *transaction, r *JawReading) error {
	p := r.Plan
	a := p.Approach
	top, err := c.approachProbe(t, p, a.Start, 2, -a.TopSearch, true, a.MinContact, a.TopSearch)
	if err != nil {
		return err
	}
	r.TopContact = &top
	// Retract only 5 mm above the measured top face before stepping outside the
	// jaw, avoiding a full slow round-trip back up to machine top Z.
	clearTopZ := math.Min(a.Start[2], top[2]+5.0)
	retractTop := workspace.Vec3{a.Start[0], a.Start[1], clearTopZ}
	if err = c.approachMove(t, p, retractTop, false); err != nil {
		return err
	}
	outside := workspace.Vec3{a.Outside[0], a.Outside[1], clearTopZ}
	if err = c.approachMove(t, p, outside, true); err != nil {
		return err
	}
	drop := clearTopZ - top[2] + a.SideDrop
	first, err := c.approachProbe(t, p, outside, 2, -drop, false, drop, drop)
	if err != nil {
		return err
	}
	hit, err := c.approachProbe(t, p, first, p.SearchAxis, 6*p.SearchSign, true, 2.5, 5.5)
	if err != nil {
		return err
	}
	r.FirstSide = &hit
	first[p.SearchAxis] = hit[p.SearchAxis] - p.SearchSign
	cmd := fmt.Sprintf("G53 G1 %c%.3f F120", "XY"[p.SearchAxis], first[p.SearchAxis])
	if err = c.ack(t, jawPosition, cmd); err != nil {
		return err
	}
	if err = c.ack(t, jawWait, ""); err != nil {
		return err
	}
	if err = c.jawAt(t, p, first, false); err != nil {
		return err
	}
	for i := 0; i < 5; i++ {
		pt := first
		pt[1-p.SearchAxis] += float64(i) * p.TraverseSign * p.Span / 4
		r.SweepStarts = append(r.SweepStarts, pt)
	}
	return nil
}
