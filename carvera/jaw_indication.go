package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cncdeck/protocol"
	"cncdeck/workspace"
)

// The five fine contacts share one height and search up to 2 mm each.
const jawSearch = 2.0
const jawPositionTolerance = 0.03

var jawSeekSyntax = regexp.MustCompile(`^G38\.2 [XY]-?2\.000 F30$`)
var jawPositionSyntax = regexp.MustCompile(`^G53 G1 [XY]-?[0-9]{1,3}\.[0-9]{3} F120$`)

type JawSweep struct {
	Mode              string                 `json:"mode,omitempty"`
	Approach          *JawApproach           `json:"approach,omitempty"`
	ID                string                 `json:"id,omitempty"`
	Expires           time.Time              `json:"expires_at"`
	Revision          int                    `json:"revision"`
	Vise              string                 `json:"vise_id"`
	Key               string                 `json:"fixed_reference_key"`
	Generation        uint64                 `json:"generation"`
	Epoch             uint64                 `json:"-"`
	Profile           string                 `json:"profile_fingerprint"`
	Source            string                 `json:"source"`
	Holes             [2]string              `json:"holes"`
	Probe             workspace.ProbeProfile `json:"probe"`
	TLO               float64                `json:"tlo_mm"`
	SearchDirection   string                 `json:"search_direction"`
	TraverseDirection string                 `json:"traverse_direction"`
	SearchAxis        int                    `json:"search_axis"`
	SearchSign        float64                `json:"search_sign"`
	TraverseSign      float64                `json:"traverse_sign"`
	Span              float64                `json:"span_mm"`
	Starts            []workspace.Vec3       `json:"machine_starts_mm"`
	Problems          []string               `json:"problems"`
}
type JawReading struct {
	TopContact  *workspace.Vec3  `json:"top_contact_machine_mm,omitempty"`
	FirstSide   *workspace.Vec3  `json:"first_side_machine_mm,omitempty"`
	SweepStarts []workspace.Vec3 `json:"measured_sweep_starts_mm,omitempty"`
	Plan        JawSweep         `json:"plan"`
	Centers     []workspace.Vec3 `json:"machine_trigger_centers_mm"`
	Fit         *JawLine         `json:"fit,omitempty"`
}
type JawLine struct {
	Angle     float64    `json:"alignment_degrees"`
	Across    float64    `json:"error_across_span_mm"`
	RMS       float64    `json:"rms_mm"`
	FaceMidXY [2]float64 `json:"estimated_face_midpoint_machine_xy_mm"`
}

func jawVise(s workspace.Setup, id string) (workspace.Vise, error) {
	for _, v := range s.Vises {
		if v.ID == id && v.Jaws != nil {
			return v, nil
		}
	}
	return workspace.Vise{}, errors.New("unknown fixed jaw")
}
func (c *Controller) PreviewJawSweep(ctx context.Context, revision int, id string) (JawSweep, error) {
	return c.ReviewJaw(ctx, revision, id, "", 0)
}

// InspectJawPosition compares the saved insert target with a fresh position
// report without issuing or replacing a motion review.
func (c *Controller) InspectJawPosition(revision int, id string) (JawPosition, error) {
	if !c.canIndicate() && c.cfg.Capability != Simulation {
		return JawPosition{}, ErrForbidden
	}
	if err := c.acquire(); err != nil {
		return JawPosition{}, err
	}
	defer c.release()
	s, err := c.Workspace()
	if err != nil {
		return JawPosition{}, err
	}
	if s.Revision != revision {
		return JawPosition{}, errors.New("saved workspace changed; reload the setup")
	}
	v, err := jawVise(s, id)
	if err != nil {
		return JawPosition{}, err
	}
	if !v.Jaws.Fixed.Mounted {
		return JawPosition{}, errors.New("choose the fixed mounting holes first")
	}
	profile, err := c.Profile()
	if err != nil {
		return JawPosition{}, err
	}
	// Let this single status query finish if the browser navigates away.
	status, err := c.Refresh(c.ctx)
	if err != nil {
		return JawPosition{}, err
	}
	if !status.Connected || status.Stale || status.Report == nil || status.Report.State != "Idle" || len(status.Report.Machine) < 3 {
		return JawPosition{}, ErrBusy
	}
	position, _, err := c.jawPosition(s, v, profile, workspace.Vec3(status.Report.Machine[:3]))
	return position, err
}

func (c *Controller) ReviewJaw(ctx context.Context, revision int, id, mode string, gap float64) (JawSweep, error) {
	if mode != "" && mode != "overhead" && mode != "find" {
		return JawSweep{}, errors.New("unknown indication mode")
	}
	if !finite(gap) || (mode == "find" && gap != 0 && (gap < 2 || gap > 85)) || (mode != "find" && gap != 0) {
		return JawSweep{}, errors.New("enter a 2–85 mm estimated gap only for the top touch")
	}
	if !c.canIndicate() && c.cfg.Capability != Simulation {
		return JawSweep{}, ErrForbidden
	}
	if err := c.acquire(); err != nil {
		return JawSweep{}, err
	}
	defer c.release()
	p, err := c.inspectJawSweep(ctx, revision, id, mode, gap)
	if err != nil {
		return p, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jawPreview = nil
	if len(p.Problems) == 0 {
		p.ID = newID()
		p.Expires = time.Now().Add(2 * time.Minute)
		saved := p
		saved.Starts = slices.Clone(p.Starts)
		if p.Approach != nil {
			a := *p.Approach
			saved.Approach = &a
		}
		c.jawPreview = &saved
	}
	return p, nil
}
func (c *Controller) inspectJawSweep(ctx context.Context, revision int, id, mode string, gap float64) (JawSweep, error) {
	s, err := c.Workspace()
	if err != nil {
		return JawSweep{}, err
	}
	if s.Revision != revision {
		return JawSweep{}, errors.New("saved workspace changed; reload before reviewing the sweep")
	}
	v, err := jawVise(s, id)
	if err != nil {
		return JawSweep{}, err
	}
	p := JawSweep{Mode: mode, Revision: revision, Vise: id, Key: workspace.FixedKey(s, v), Span: v.Jaws.Reference.Span, Holes: v.Jaws.Fixed.Bolts, Probe: s.Probe, Epoch: c.haltEpoch.Load(), Source: "machine", Problems: []string{}}
	if c.cfg.Capability == Simulation {
		p.Source = "simulator"
	}
	if c.wireProtocol() != "framed" {
		return p, errors.New("fixed-jaw sweep requires the framed protocol")
	}
	plan, err := workspace.PlanFace(workspace.FaceRequest{Setup: s, ViseID: id, Search: jawSearch, Clearance: 10})
	if err != nil {
		return p, err
	}
	p.Problems = append(p.Problems, plan.Problems...)
	if len(plan.Contacts) == 5 {
		for _, box := range workspace.Obstacles(s) {
			if workspace.EnvelopeHits(plan.Contacts[0].Start, plan.Contacts[4].Start, box, s.Probe, .25) {
				p.Problems = append(p.Problems, "The lateral sweep crosses the modeled "+box.Name+" envelope.")
			}
		}
	}
	if !s.Stock.Removed || s.Stock.Holding.ClampState == "operator-reported" {
		p.Problems = append(p.Problems, "Remove stock before indicating the fixed jaw.")
	}
	if s.Probe.Kind != "xyz" || v.Jaws.Inserts == "" || v.Jaws.Reference.Inset == nil || p.Span < 10 || p.Span > 65 {
		p.Problems = append(p.Problems, "Use an XYZ probe and a smooth insert with a 10–65 mm sampling span.")
	}
	yaw := v.Jaws.Fixed.Pose.Yaw
	if s.MachineFromPlate != nil {
		yaw += s.MachineFromPlate.Yaw
	}
	quarter := math.Round(yaw / 90)
	if math.Abs(yaw-quarter*90) > 0.00001 {
		return p, errors.New("live indication supports jaws parallel to a machine X or Y axis")
	}
	switch (int(quarter)%4 + 4) % 4 {
	case 0:
		p.SearchAxis, p.SearchSign, p.TraverseSign = 1, 1, 1
	case 1:
		p.SearchAxis, p.SearchSign, p.TraverseSign = 0, -1, 1
	case 2:
		p.SearchAxis, p.SearchSign, p.TraverseSign = 1, -1, -1
	case 3:
		p.SearchAxis, p.SearchSign, p.TraverseSign = 0, 1, -1
	}
	direction := func(axis int, sign float64) string {
		if sign < 0 {
			return "-" + string("XY"[axis])
		}
		return "+" + string("XY"[axis])
	}
	p.SearchDirection = direction(p.SearchAxis, p.SearchSign)
	p.TraverseDirection = direction(1-p.SearchAxis, p.TraverseSign)
	t, err := c.inspectTools(ctx)
	if err != nil {
		return p, err
	}
	if p.Source == "machine" && (t.Identity["version"] != "2.2.0c" || t.Identity["model"] != c.cfg.ExpectedModel) {
		return p, errors.New("machine identity changed")
	}
	profile, err := c.profileFor(t.Identity)
	if err != nil {
		return p, err
	}
	p.Profile = profile.Fingerprint
	h, err := c.homing(ctx)
	if err != nil {
		return p, err
	}
	for _, axis := range []string{"X", "Y", "Z"} {
		if !h[axis] {
			p.Problems = append(p.Problems, "Home "+axis+" before staging the probe.")
		}
	}
	rotation, known := t.Rotations[t.CoordinateSystem]
	if t.Units != "mm" || !slices.Contains(t.Modal, "G90") || !slices.Contains(t.Modal, "G94") || !known || rotation != 0 {
		p.Problems = append(p.Problems, "Use millimetres, absolute positioning, feed per minute and zero active work rotation.")
	}
	if t.ActiveTool == nil || *t.ActiveTool != 999990 || t.TargetTool == nil || (*t.TargetTool != -1 && *t.TargetTool != 999990) || t.TLOConsistent == nil || !*t.TLOConsistent || t.StatusTLO == nil || *t.StatusTLO == 0 {
		p.Problems = append(p.Problems, "Select probe tool 999990 with a measured TLO that agrees in both reports.")
	} else {
		p.TLO = *t.StatusTLO
	}
	if err := jawInputs(t.Diagnostic, false); err != nil {
		p.Problems = append(p.Problems, sentenceCaseProblem(err.Error()))
	}

	status := t.Status
	p.Generation = status.Generation
	if status.Report == nil || len(status.Report.Machine) < 3 {
		return p, errors.New("missing machine XYZ")
	}
	if status.Stale || status.Report.State != "Idle" || len(status.Report.Spindle) == 0 || status.Report.Spindle[0] != 0 {
		p.Problems = append(p.Problems, "Wait for fresh Idle status and zero spindle speed.")
	}
	if len(status.Report.Feed) < 3 || status.Report.Feed[2] != 100 {
		p.Problems = append(p.Problems, "Set the machine feed override to 100%.")
	}
	if err := jawModes(status.Report); err != nil {
		p.Problems = append(p.Problems, sentenceCaseProblem(err.Error()))
	}
	start := workspace.Vec3(status.Report.Machine[:3])
	if mode != "" {
		p.Approach, err = c.planJawApproach(s, v, profile, &p, start, gap, t.CurrentMeasurement)
		if err != nil {
			return p, err
		}
		if c.session.snapshot().Generation != p.Generation {
			return p, ErrDisconnected
		}
		return p, nil
	}
	for i := 0; i < 5; i++ {
		point := start
		point[1-p.SearchAxis] += float64(i) * p.TraverseSign * p.Span / 4
		p.Starts = append(p.Starts, point)
	}
	// Restrict this first implementation to the interior of negative machine space.
	// -5 is a software cut-off, not a manufactured positive travel limit.
	for axis, name := range []string{"X", "Y", "Z"} {
		limit := profile.Axes[name]
		hi := -5.0
		if limit.Maximum != nil {
			hi = math.Min(hi, *limit.Maximum-1)
		}
		for _, pt := range p.Starts {
			end := pt[axis]
			if axis == p.SearchAxis {
				end += jawSearch * p.SearchSign
			}
			if limit.Minimum == nil || math.Min(end, pt[axis]) < *limit.Minimum+1 || math.Max(end, pt[axis]) > hi {
				p.Problems = append(p.Problems, fmt.Sprintf("Stage at the first face contact. The %s path is outside the indication area.", name))
				break
			}
		}
	}
	if c.session.snapshot().Generation != p.Generation {
		return p, ErrDisconnected
	}
	return p, nil
}

// Firmware 2.2.0c reports O when a height compensation transform is installed.
func jawModes(r *protocol.Report) error {
	if err := machiningModes(r); err != nil {
		return err
	}
	rotation, err := strconv.ParseFloat(r.Fields["R"], 64)
	if err != nil || rotation != 0 {
		return errors.New("the sweep requires metric absolute mode, zero work rotation, no height compensation and no active tool change or halt")
	}
	return nil
}

// machiningModes verifies metric absolute mode with no height compensation, active tool change, or halt,
// while allowing finite WCS work rotation (G10 L2 R) handled explicitly by job review and tool changes.
func machiningModes(r *protocol.Report) error {
	flags := strings.Split(r.Fields["C"], ",")
	rotation, err := strconv.ParseFloat(r.Fields["R"], 64)
	_, comp := r.Fields["O"]
	_, atc := r.Fields["A"]
	_, halt := r.Fields["H"]
	if comp || atc || halt || len(flags) != 4 || flags[2] != "0" || flags[3] != "1" || err != nil || !finite(rotation) {
		return errors.New("machining requires metric absolute mode, no height compensation and no active tool change or halt")
	}
	return nil
}
func sentenceCaseProblem(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return msg
	}
	if msg[0] >= 'a' && msg[0] <= 'z' {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	if !strings.HasSuffix(msg, ".") && !strings.HasSuffix(msg, "!") && !strings.HasSuffix(msg, "?") {
		msg += "."
	}
	return msg
}

func jawInputs(d protocol.DiagnosticReport, permitContact bool) error {
	for _, pin := range []*bool{d.SpindleOn, d.LaserOn, d.EmergencyStop, d.CalibrationTriggered} {
		if pin == nil || *pin {
			return errors.New("spindle, laser, E-Stop and setter inputs must be known and inactive")
		}
	}
	if d.ProbeTriggered == nil || (!permitContact && *d.ProbeTriggered) {
		return errors.New("probe input must be known and released before moving")
	}
	return nil
}

func (c *Controller) RunJawSweep(ctx context.Context, id string, confirmed bool) (Record, error) {
	if !c.canIndicate() && c.cfg.Capability != Simulation {
		return Record{}, ErrForbidden
	}
	if !confirmed || id == "" {
		return Record{}, errors.New("review and confirm the jaw move first")
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()
	c.mu.Lock()
	p := c.jawPreview
	if p == nil || p.ID != id || time.Now().After(p.Expires) {
		c.mu.Unlock()
		return Record{}, errors.New("review a fresh sweep before measuring")
	}
	c.jawPreview = nil
	c.jawRunning = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.jawRunning = false; c.mu.Unlock() }()
	gap := 0.
	if p.Approach != nil {
		gap = p.Approach.Gap
	}
	current, err := c.inspectJawSweep(ctx, p.Revision, p.Vise, p.Mode, gap)
	if err != nil {
		return Record{}, err
	}
	if len(current.Problems) > 0 {
		return Record{}, errors.New(strings.Join(current.Problems, " "))
	}
	if p.Generation != current.Generation || p.Epoch != current.Epoch || p.Profile != current.Profile || p.TLO != current.TLO || p.Key != current.Key || !slices.Equal(p.Starts, current.Starts) || !reflect.DeepEqual(p.Approach, current.Approach) || time.Now().After(p.Expires) {
		return Record{}, errors.New("machine or setup changed; review the sweep again")
	}
	result := JawReading{Plan: *p, Centers: []workspace.Vec3{}}
	rec := Record{ID: id, Kind: "jaw-indication", State: "running", RequestedAction: "indicate fixed jaw"}
	if p.Mode == "overhead" {
		rec.Kind = "jaw-position"
		rec.RequestedAction = "position above fixed insert"
	}
	rec.Result, err = json.Marshal(result)
	if err != nil {
		return Record{}, err
	}
	c.mu.Lock()
	err = c.persist(&rec)
	c.mu.Unlock()
	if err != nil {
		return Record{}, err
	}
	// Each request owns its run. A canceled request stops issuing commands.
	duration := 120 * time.Second
	if p.Approach != nil {
		duration = 6 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	err = c.session.transaction(runCtx, func(t *transaction) error {
		c.trackHalt(t)
		t.pollWhileWaiting = func() error { return c.dispatch(t.ctx, t, queryStatus, "") }
		if t.generation != p.Generation || t.haltEpoch != p.Epoch {
			return ErrDisconnected
		}
		if p.Approach != nil {
			if err := c.jawAt(t, *p, p.Approach.Start, false); err != nil {
				return err
			}
			if p.Mode == "overhead" {
				return c.moveOverJaw(t, *p)
			}
			if err := c.findJaw(t, &result); err != nil {
				return err
			}
		}
		if err := c.measureJaw(t, &result); err != nil {
			return err
		}
		if p.Mode == "find" {
			last := result.SweepStarts[len(result.SweepStarts)-1]
			last[2] = p.Approach.Start[2]
			return c.approachMove(t, *p, last, false)
		}
		return nil
	})
	if err != nil {
		if e := c.transition(id, outcome(err), err.Error(), result); e != nil {
			return rec, e
		}
	} else if p.Mode == "overhead" {
		if err = c.transition(id, "completed", "Overhead XY position confirmed. Z stayed at clearance.", result); err != nil {
			return rec, err
		}
	} else {
		result.Fit = fitJawLine(result)
		if err = c.transition(id, "completed", "Five fresh contacts measured and final retract confirmed.", result); err != nil {
			return rec, err
		}
		if p.Source == "machine" && result.Fit != nil {
			c.recordHardwareJawIndication(id, *p, result)
		}
	}
	return c.Record(id)
}

// recordHardwareJawIndication persists a completed live-hardware 5-point jaw
// indication into the saved workspace (clearing fixed.NeedsReposition and
// recording a hardware-verified FaceRegistration) without bumping Revision.
func (c *Controller) recordHardwareJawIndication(id string, p JawSweep, result JawReading) {
	if result.Fit == nil {
		return
	}
	offsetErr := 0.0
	if prof, err := c.Profile(); err == nil && len(result.Centers) > 0 {
		if snapSetup, err := c.Workspace(); err == nil {
			if snapVise, err := jawVise(snapSetup, p.Vise); err == nil && workspace.FixedKey(snapSetup, snapVise) == p.Key {
				if _, plate, err := c.jawPosition(snapSetup, snapVise, prof, result.Centers[0]); err == nil {
					insetVal := workspace.SmoothInsert().Inset
					if snapVise.Jaws.Reference.Inset != nil {
						insetVal = *snapVise.Jaws.Reference.Inset
					}
					nominalMach := plate.Apply(snapVise.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, insetVal, 0}))
					faceYawRad := (plate.Yaw + snapVise.Jaws.Fixed.Pose.Yaw) * math.Pi / 180.0
					nx, ny := -math.Sin(faceYawRad), math.Cos(faceYawRad)
					delta := (result.Fit.FaceMidXY[0]-nominalMach[0])*nx + (result.Fit.FaceMidXY[1]-nominalMach[1])*ny
					if finite(delta) && math.Abs(delta) <= 5 {
						offsetErr = delta
					}
				}
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.workspace()
	if err != nil {
		return
	}
	var vise *workspace.Vise
	for i := range s.Vises {
		if s.Vises[i].ID == p.Vise && s.Vises[i].Jaws != nil {
			vise = &s.Vises[i]
			break
		}
	}
	if vise == nil || workspace.FixedKey(s, *vise) != p.Key {
		return
	}
	insetVal := workspace.SmoothInsert().Inset
	if vise.Jaws.Reference.Inset != nil {
		insetVal = *vise.Jaws.Reference.Inset
	}
	facePose := vise.Jaws.Fixed.Pose
	facePose.Position = facePose.Apply(workspace.Vec3{0, insetVal + offsetErr, 0})
	facePose.Yaw += result.Fit.Angle

	reg := workspace.FaceRegistration{
		ID:               id,
		Key:              p.Key,
		State:            "indicated",
		Source:           "machine",
		HardwareVerified: true,
		Face:             facePose,
		AngleError:       result.Fit.Angle,
		OffsetError:      offsetErr,
		AcrossSpan:       result.Fit.Across,
		RMS:              result.Fit.RMS,
		WithinTolerance:  math.Abs(result.Fit.Angle) <= 0.02,
		Contacts:         slices.Clone(result.Centers),
		Reason:           "Measured fixed jaw face via 5-point hardware indication sweep.",
		MeasuredAt:       time.Now().UTC(),
	}
	if vise.Jaws.Registration != nil {
		vise.Jaws.RegistrationHistory = append(vise.Jaws.RegistrationHistory, *vise.Jaws.Registration)
		if len(vise.Jaws.RegistrationHistory) > 20 {
			vise.Jaws.RegistrationHistory = vise.Jaws.RegistrationHistory[len(vise.Jaws.RegistrationHistory)-20:]
		}
	}
	vise.Jaws.Fixed.NeedsReposition = false
	vise.Jaws.Registration = &reg
	workspace.RefreshDependencies(&s)
	if err := s.Validate(); err != nil {
		return
	}
	_ = c.store.setSetting("workspace", s)
}

func (c *Controller) jawAt(t *transaction, p JawSweep, want workspace.Vec3, permitContact bool) error {
	if err := c.fresh(t); err != nil {
		return err
	}
	r := c.session.snapshot().Report
	if r == nil || len(r.Tool) < 3 || r.Tool[0] != 999990 || (r.Tool[2] != -1 && r.Tool[2] != 999990) || r.Tool[1] != p.TLO || len(r.Spindle) == 0 || r.Spindle[0] != 0 || len(r.Machine) < 3 || len(r.Feed) < 3 || r.Feed[2] != 100 {
		return errors.New("tool, TLO, spindle or feed override changed")
	}
	if err := jawModes(r); err != nil {
		return err
	}
	for i, x := range want {
		if math.Abs(r.Machine[i]-x) > jawPositionTolerance {
			return errors.New("machine did not reach the reviewed XYZ position")
		}
	}
	if err := c.dispatch(t.ctx, t, queryDiagnostic, ""); err != nil {
		return err
	}
	for {
		f, e := t.next()
		if e != nil {
			return e
		}
		if f.Type == protocol.Status {
			r, e := protocol.ParseReport(string(f.Data))
			if e != nil || r.State != "Idle" {
				return errors.New("machine left Idle during input check")
			}
		}
		if f.Type != protocol.Diagnostic {
			continue
		}
		d, e := protocol.ParseDiagnostic(string(f.Data))
		if e != nil {
			return e
		}
		if e = jawInputs(d, permitContact); e != nil {
			return e
		}
		return nil
	}
}

func (c *Controller) measureJaw(t *transaction, r *JawReading) error {
	p := r.Plan
	move := func(axis int, point workspace.Vec3) error {
		if err := c.ack(t, jawPosition, fmt.Sprintf("G53 G1 %c%.3f F120", "XY"[axis], point[axis])); err != nil {
			return err
		}
		if err := c.ack(t, jawWait, ""); err != nil {
			return err
		}
		return c.jawAt(t, p, point, false)
	}
	starts := p.Starts
	if r.SweepStarts != nil {
		starts = r.SweepStarts
	}
	for i, start := range starts {
		if i > 0 {
			if err := move(1-p.SearchAxis, start); err != nil {
				return err
			}
		}
		if err := c.jawAt(t, p, start, false); err != nil {
			return err
		}
		if err := c.dispatch(t.ctx, t, jawSeek, fmt.Sprintf("G38.2 %c%.3f F30", "XY"[p.SearchAxis], jawSearch*p.SearchSign)); err != nil {
			return err
		}
		contact, err := readJawProbe(t)
		if err != nil {
			return err
		}
		if !contact.Contact {
			return errors.New("probe search ended without contact")
		}
		point := workspace.Vec3(contact.Position)
		distance := (point[p.SearchAxis] - start[p.SearchAxis]) * p.SearchSign
		if distance < 0.25 || distance > 1.75 || math.Abs(point[1-p.SearchAxis]-start[1-p.SearchAxis]) > jawPositionTolerance || math.Abs(point[2]-start[2]) > jawPositionTolerance {
			return errors.New("trigger outside the reviewed contact window; inspect the machine before recovery")
		}
		r.Centers = append(r.Centers, point)
		if err = c.jawAt(t, p, point, true); err != nil {
			return err
		}
		if err = move(p.SearchAxis, start); err != nil {
			return err
		}
		if err = c.transition(p.ID, "running", fmt.Sprintf("Contact %d measured and retracted.", i+1), r); err != nil {
			return err
		}
	}
	return nil
}

func fitJawLine(r JawReading) *JawLine {
	p := r.Plan
	a, b := 1-p.SearchAxis, p.SearchAxis
	var x, y float64
	for _, pt := range r.Centers {
		x += pt[a] / 5
		y += pt[b] / 5
	}
	var xy, xx float64
	for _, pt := range r.Centers {
		dx := pt[a] - x
		xy += dx * (pt[b] - y)
		xx += dx * dx
	}
	slope := xy / xx
	variance := 0.0
	for _, pt := range r.Centers {
		residual := pt[b] - y - slope*(pt[a]-x)
		variance += residual * residual
	}
	radius := p.Probe.TipDiameter / 2
	normal := p.SearchSign / math.Hypot(1, slope)
	localSlope := slope * p.SearchSign * p.TraverseSign
	f := JawLine{Angle: math.Atan(localSlope) * 180 / math.Pi, Across: localSlope * p.Span, RMS: math.Sqrt(variance / 5)}
	f.FaceMidXY[a] = x - radius*slope*normal
	f.FaceMidXY[b] = y + radius*normal
	return &f
}

// Records remain in machine coordinates. A subsequent mount revision retires
// the reading even if the operator later returns to the same holes.
func (c *Controller) LatestJawReading(id string) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.workspace()
	if err != nil {
		return nil, err
	}
	v, err := jawVise(s, id)
	if err != nil {
		return nil, err
	}
	rows, err := c.store.list("jaw-indication")
	if err != nil {
		return nil, err
	}
	var latest *Record
	var current bool
	for _, row := range rows {
		var reading JawReading
		if err = json.Unmarshal(row.Result, &reading); err != nil {
			return nil, err
		}
		if reading.Plan.Vise != id || (latest != nil && !row.CreatedAt.After(latest.CreatedAt)) {
			continue
		}
		rec := row
		latest = &rec
		current = row.State == "completed" &&
			reading.Plan.Key == workspace.FixedKey(s, v) &&
			reading.Plan.Probe.Kind == s.Probe.Kind &&
			math.Abs(reading.Plan.Probe.TipDiameter-s.Probe.TipDiameter) <= 1e-6
	}
	return map[string]any{"record": latest, "matches_fixed_setup": current}, nil
}

// JawJogConnection lets the Makera controller own the connection while the operator stages the probe.
func (c *Controller) JawJogConnection(ctx context.Context, action string) (Status, error) {
	if !c.canIndicate() {
		return c.Status(), ErrForbidden
	}
	if err := c.acquire(); err != nil {
		return c.Status(), err
	}
	defer c.release()
	c.mu.Lock()
	c.jawPreview = nil
	c.mu.Unlock()
	switch action {
	case "release":
		if c.session.snapshot().JogHandoff {
			return c.Status(), nil
		}
		state, err := c.Refresh(ctx)
		if err != nil {
			return state, err
		}
		if state.Stale || state.Report == nil || state.Report.State != "Idle" || len(state.Report.Spindle) == 0 || state.Report.Spindle[0] != 0 {
			return state, ErrBusy
		}
		c.session.mu.Lock()
		conn := c.session.conn
		if conn == nil || c.session.generation != state.Generation {
			c.session.mu.Unlock()
			return c.Status(), ErrDisconnected
		}
		c.session.jogHandoff = true
		c.session.mu.Unlock()
		c.session.drop(conn, errors.New("released for operator jogging"))
		return c.Status(), nil
	case "reconnect":
		c.session.mu.Lock()
		c.session.jogHandoff = false
		c.session.mu.Unlock()
		ctx, cancel := c.timeout(ctx)
		defer cancel()
		for !c.session.snapshot().Connected {
			select {
			case <-ctx.Done():
				return c.Status(), errors.New("waiting for the Makera controller to disconnect")
			case <-time.After(50 * time.Millisecond):
			}
		}
		id, err := c.Identity(ctx)
		if err != nil {
			return c.Status(), err
		}
		if id["model"] != c.cfg.ExpectedModel || id["version"] != c.cfg.ExpectedFirmware {
			return c.Status(), errors.New("reconnected machine differs from the saved profile")
		}
		return c.Refresh(ctx)
	default:
		return c.Status(), errors.New("jog connection action must be release or reconnect")
	}
}
func readJawProbe(t *transaction) (protocol.ProbeResult, error) {
	var contact *protocol.ProbeResult
	var parseErr error
	_, err := readText(t, func(line string) bool {
		if strings.HasPrefix(line, "[PRB:") {
			if contact != nil {
				parseErr = errors.New("duplicate contact report")
				return true
			}
			value, e := protocol.ParseProbe(line)
			if e != nil {
				parseErr = e
				return true
			}
			contact = &value
		}
		return line == "ok"
	})
	if err != nil {
		return protocol.ProbeResult{}, err
	}
	if parseErr != nil {
		return protocol.ProbeResult{}, parseErr
	}
	if contact == nil {
		return protocol.ProbeResult{}, errors.New("missing fresh probe result")
	}
	return *contact, nil
}
