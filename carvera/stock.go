package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"cncdeck/workspace"
)

var stockSeekSyntax = regexp.MustCompile(`^G38\.2 (X|Y-?)[0-9]{1,2}\.[0-9]{3} F30$`)
var stockOriginSyntax = regexp.MustCompile(`^(G54|G10 L2 P1 X-?[0-9]{1,3}\.[0-9]{4} Y-?[0-9]{1,3}\.[0-9]{4} Z-?[0-9]{1,3}\.[0-9]{4} R0)$`)

const (
	stockTop = iota
	stockMinX
	stockMinY
	stockMaxY
	stockStationCount
)

type stockSide struct {
	axis      int
	direction float64 // Direction of travel into the stock.
	label     string
}

var stockSides = [stockStationCount]stockSide{
	stockMinX: {axis: 0, direction: 1, label: "−X"},
	stockMinY: {axis: 1, direction: 1, label: "−Y"},
	stockMaxY: {axis: 1, direction: -1, label: "+Y"},
}

type StockReview struct {
	ID          string                            `json:"id,omitempty"`
	Revision    int                               `json:"revision"`
	Expires     time.Time                         `json:"expires_at"`
	Generation  uint64                            `json:"generation"`
	Start       workspace.Vec3                    `json:"start"`
	RaiseToZ    *float64                          `json:"raise_to_z,omitempty"`
	Stations    [stockStationCount]workspace.Vec3 `json:"stations"`
	ExpectedTop float64                           `json:"expected_top"`
	Uncertainty float64                           `json:"uncertainty"`
	YBuffer     float64                           `json:"y_buffer_mm"`
	Radius      float64                           `json:"radius"`
	ProbeTLO    float64                           `json:"probe_tlo"`
	Plate       workspace.Pose                    `json:"plate_estimate"`
	Session     string                            `json:"session"`
	fixedRight  *stockRightFace
	fixture     workspace.Setup
	check       JawSweep
}

type StockReading struct {
	Plan     StockReview      `json:"plan"`
	Contacts []workspace.Vec3 `json:"contacts"`
	G54      *workspace.Vec3  `json:"g54,omitempty"`
	YSpan    *float64         `json:"y_span_mm,omitempty"`
	XSpan    *float64         `json:"x_span_mm,omitempty"`
	RightX   *float64         `json:"right_x_from_fixed_jaw_mm,omitempty"`
}

type stockRightFace struct {
	midpoint [2]float64
	slope    float64 // Change in machine X per mm of machine Y.
	halfSpan float64
}

func rightStockFace(jaw JawReading) *stockRightFace {
	if jaw.Fit == nil || jaw.Plan.SearchAxis != 0 || jaw.Plan.SearchSign != 1 {
		return nil
	}
	return &stockRightFace{
		midpoint: jaw.Fit.FaceMidXY,
		slope:    math.Tan(jaw.Fit.Angle*math.Pi/180) * jaw.Plan.TraverseSign,
		halfSpan: jaw.Plan.Span / 2,
	}
}

func (face *stockRightFace) xAt(y float64) (float64, bool) {
	if face == nil || math.Abs(y-face.midpoint[1]) > face.halfSpan {
		return 0, false
	}
	return face.midpoint[0] + face.slope*(y-face.midpoint[1]), true
}

type AppliedOrigin struct {
	MeasurementID string         `json:"measurement_id"`
	Revision      int            `json:"revision"`
	G54           workspace.Vec3 `json:"g54"`
}

func (c *Controller) ReviewStock(ctx context.Context, revision int) (StockReview, error) {
	return c.ReviewStockWithBuffer(ctx, revision, 10)
}

func (c *Controller) ReviewStockWithBuffer(ctx context.Context, revision int, yBuffer float64) (StockReview, error) {
	if !finite(yBuffer) || yBuffer < 0 || yBuffer > 47 {
		return StockReview{}, errors.New("Y search buffer must be 0–47 mm")
	}
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return StockReview{}, ErrForbidden
	}
	if err := c.acquire(); err != nil {
		return StockReview{}, err
	}
	defer c.release()
	p, err := c.inspectStock(ctx, revision, yBuffer)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stockPreview = nil
	if err != nil {
		return p, err
	}
	p.ID = newID()
	p.Expires = time.Now().Add(2 * time.Minute)
	c.stockPreview = &p
	return p, nil
}

func (c *Controller) inspectStock(ctx context.Context, revision int, yBuffer float64) (StockReview, error) {
	p := StockReview{Revision: revision, YBuffer: yBuffer}
	s, err := c.Workspace()
	if err != nil {
		return p, err
	}
	if s.Revision != revision {
		return p, errors.New("setup changed; reload before probing")
	}
	if s.Stock.Removed || s.Stock.Holding.SeatState != "planned" || !workspace.CheckContact(s).Valid {
		return p, errors.New("place stock and fit the adjustable jaw first")
	}
	v, err := jawVise(s, s.Stock.Holding.ViseID)
	if err != nil {
		return p, err
	}
	latest, err := c.LatestJawReading(v.ID)
	if err != nil {
		return p, err
	}
	record, _ := latest["record"].(*Record)
	if record == nil || latest["matches_fixed_setup"] != true {
		return p, errors.New("measure the fixed jaw before locating stock")
	}
	var jaw JawReading
	if err = json.Unmarshal(record.Result, &jaw); err != nil {
		return p, err
	}
	if jaw.TopContact == nil || jaw.Fit == nil {
		return p, errors.New("measure the top and face of the fixed jaw before locating stock")
	}
	t, profile, err := c.machiningState(ctx)
	if err != nil {
		return p, err
	}
	if jaw.Plan.Profile != profile.Fingerprint || t.StatusTLO == nil || *t.StatusTLO == 0 ||
		t.ActiveTool == nil || *t.ActiveTool != 999990 || t.TargetTool == nil || (*t.TargetTool != -1 && *t.TargetTool != 999990) ||
		s.Probe.Kind != "xyz" || v.Jaws.Inserts != workspace.SmoothInsert().ID {
		return p, errors.New("use the registered fixed insert and calibrated XYZ probe")
	}
	r := t.Status.Report
	p.Generation = t.Status.Generation
	p.Session = c.machiningSession
	p.Start = workspace.Vec3(r.Machine[:3])
	p.ProbeTLO = *t.CoordinateTLO
	p.Radius = s.Probe.TipDiameter / 2
	p.Uncertainty = math.Max(1, s.Stock.Uncertainty)
	if p.Uncertainty > 4 || p.Radius > 2 || s.Probe.StemDiameter > s.Probe.TipDiameter {
		return p, errors.New("stock XY uncertainty must be at most 4 mm and the probe stem must fit behind the ball")
	}
	p.check = JawSweep{Generation: p.Generation, Epoch: c.haltEpoch.Load(), TLO: *t.StatusTLO}
	position, plate, err := c.jawPosition(s, v, profile, p.Start)
	if err != nil {
		return p, err
	}
	yaw := plate.Yaw + s.Stock.Pose.Yaw
	if math.Abs(yaw-math.Round(yaw/90)*90) > .0001 {
		return p, errors.New("stock locating requires a rectangle aligned with machine X and Y")
	}
	// The measured face fixes translation normal to the jaw. Its midpoint
	// along the jaw still comes from the saved holes. Preserve nominal yaw.
	face := plate.Apply(v.Jaws.Fixed.Pose.Apply(workspace.Vec3{0, workspace.SmoothInsert().Inset, 0}))
	faceYaw := (plate.Yaw + v.Jaws.Fixed.Pose.Yaw) * math.Pi / 180
	nx, ny := -math.Sin(faceYaw), math.Cos(faceYaw)
	shift := (jaw.Fit.FaceMidXY[0]-face[0])*nx + (jaw.Fit.FaceMidXY[1]-face[1])*ny
	if math.Abs(shift) > 2 {
		return p, errors.New("fixed face is more than 2 mm from the saved mount")
	}
	plate.Position[0] += shift * nx
	plate.Position[1] += shift * ny
	plate.Position[2] = (*jaw.TopContact)[2] + (p.ProbeTLO - jaw.Plan.TLO) - p.Radius - v.Jaws.Fixed.Pose.Position[2] - workspace.SmoothInsert().TopHeight
	p.Plate = plate
	p.fixture = s
	p.fixedRight = rightStockFace(jaw)
	box := workspace.StockBox(s.Stock)
	box.Pose = workspace.Pose{Position: plate.Apply(box.Pose.Position), Yaw: yaw}
	lo, hi := box.Bounds()
	p.ExpectedTop = hi[2] + p.Radius
	zTolerance := p.Uncertainty + 1
	clearanceZ := p.Start[2]
	if clearanceZ < position.Overhead[2]-jawPositionTolerance {
		clearanceZ = position.Overhead[2]
		p.RaiseToZ = &clearanceZ
		if err := p.checkRetract(lo, hi); err != nil {
			return p, err
		}
	}
	mid := workspace.Vec3{(lo[0] + hi[0]) / 2, (lo[1] + hi[1]) / 2, clearanceZ}
	p.Stations[stockTop] = mid
	for i := stockMinX; i < stockStationCount; i++ {
		side := stockSides[i]
		edge := lo[side.axis]
		if side.direction < 0 {
			edge = hi[side.axis]
		}
		point := mid
		point[side.axis] = edge - side.direction*(p.Radius+p.sideBuffer(side.axis)+2)
		p.Stations[i] = point
	}
	for i := 0; i < 2; i++ {
		if hi[i]-lo[i] < 2*(p.sideBuffer(i)+p.Radius+1) {
			return p, errors.New("stock is too narrow for these probe contacts")
		}
	}
	zBottom := p.ExpectedTop - zTolerance
	if clearanceZ-(zBottom-p.Radius-stockSideDepth) >= 90 ||
		clearanceZ-p.ExpectedTop-zTolerance < 2 || t.CurrentMeasurement == nil || zBottom-p.Radius-stockSideDepth < *t.CurrentMeasurement {
		return p, errors.New("stock search falls outside the probe's Z travel window")
	}
	for i, station := range p.Stations {
		bottom, end := p.stationPath(i, zBottom)
		for _, point := range []workspace.Vec3{station, bottom, end, p.Start} {
			for axis, name := range []string{"X", "Y", "Z"} {
				lim := profile.Axes[name]
				hiLimit := 0.0
				if lim.Maximum != nil {
					hiLimit = *lim.Maximum
				}
				if lim.Minimum == nil || point[axis] < *lim.Minimum+1 || point[axis] > hiLimit {
					return p, fmt.Errorf("%s stock probe path exceeds %s travel", stockStationLabel(i), name)
				}
			}
		}
		top := p.ExpectedTop
		if i == stockTop {
			top = zBottom
		}
		if err := p.checkStation(i, top); err != nil {
			return p, err
		}
	}
	return p, nil
}

const stockSideDepth = 1.5

func stockStationLabel(i int) string {
	if i == stockTop {
		return "top"
	}
	return stockSides[i].label
}

func (p StockReview) sideBuffer(axis int) float64 {
	if axis == 1 {
		return p.YBuffer
	}
	return p.Uncertainty
}

func (p StockReview) sideTravel(side stockSide) float64 {
	return side.direction * (2*p.sideBuffer(side.axis) + 4)
}

func (p StockReview) stationPath(i int, top float64) (bottom, end workspace.Vec3) {
	bottom = p.Stations[i]
	bottom[2] = top
	if i == stockTop {
		return bottom, bottom
	}
	side := stockSides[i]
	bottom[2] -= p.Radius + stockSideDepth
	end = bottom
	end[side.axis] += p.sideTravel(side)
	return bottom, end
}

func (p StockReview) retracted() workspace.Vec3 {
	end := p.Start
	end[2] = *p.RaiseToZ
	return end
}

func (p StockReview) checkRetract(lo, hi workspace.Vec3) error {
	for i := 0; i < 2; i++ {
		lo[i] -= p.sideBuffer(i)
		hi[i] += p.sideBuffer(i)
	}
	hi[2] += p.Uncertainty + 1
	stock := workspace.Box{Min: lo, Max: hi}
	if workspace.EnvelopeHits(p.Start, p.retracted(), stock, p.fixture.Probe, .25) {
		return errors.New("straight-up retract may touch stock; inspect the probe and raise it to clearance using the machine controls")
	}
	start, end := p.Plate.Inverse(p.Start), p.Plate.Inverse(p.retracted())
	for _, obstacle := range workspace.Obstacles(p.fixture) {
		if workspace.EnvelopeHits(start, end, obstacle, p.fixture.Probe, .25) {
			return fmt.Errorf("straight-up retract may touch %s; inspect the probe and raise it to clearance using the machine controls", obstacle.Name)
		}
	}
	return nil
}

func (p StockReview) checkStation(i int, top float64) error {
	station := p.Stations[i]
	bottom, end := p.stationPath(i, top)
	for _, obstacle := range workspace.Obstacles(p.fixture) {
		if workspace.EnvelopeHits(p.Plate.Inverse(station), p.Plate.Inverse(bottom), obstacle, p.fixture.Probe, .25) ||
			workspace.EnvelopeHits(p.Plate.Inverse(bottom), p.Plate.Inverse(end), obstacle, p.fixture.Probe, .25) {
			return fmt.Errorf("%s stock probe path crosses %s; check clearance above the jaws", stockStationLabel(i), obstacle.Name)
		}
	}
	return nil
}

func (c *Controller) MeasureStock(ctx context.Context, id string, confirmed bool) (Record, error) {
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return Record{}, ErrForbidden
	}
	if !confirmed {
		return Record{}, errors.New("confirm the stock is clamped and the probe path is clear")
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()
	c.mu.Lock()
	p := c.stockPreview
	c.stockPreview = nil
	if p == nil || p.ID != id || time.Now().After(p.Expires) {
		c.mu.Unlock()
		return Record{}, errors.New("review the stock probe cycle again")
	}
	c.jawRunning = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.jawRunning = false; c.mu.Unlock() }()
	current, err := c.inspectStock(ctx, p.Revision, p.YBuffer)
	if err != nil {
		return Record{}, err
	}
	current.ID, current.Expires = p.ID, p.Expires
	if !reflect.DeepEqual(*p, current) {
		return Record{}, errors.New("machine or setup changed; review again")
	}
	m := StockReading{Plan: *p, Contacts: []workspace.Vec3{}}
	rec, err := c.beginMachiningRecord(id, "stock-reading", "locate stock", m)
	if err != nil {
		return Record{}, err
	}
	run, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	err = c.session.transaction(run, func(t *transaction) error {
		c.trackHalt(t)
		t.pollWhileWaiting = func() error { return c.dispatch(t.ctx, t, queryStatus, "") }
		if t.generation != p.Generation || t.haltEpoch != p.check.Epoch {
			return ErrDisconnected
		}
		if err := c.jawAt(t, p.check, p.Start, false); err != nil {
			return err
		}
		if p.RaiseToZ != nil {
			if err := c.approachMove(t, p.check, p.retracted(), false); err != nil {
				return fmt.Errorf("raising to clearance: %w", err)
			}
		}
		if err := c.approachMove(t, p.check, p.Stations[stockTop], true); err != nil {
			return err
		}
		tolerance := p.Uncertainty + 1
		gap := p.Stations[stockTop][2] - p.ExpectedTop
		top, err := c.approachProbe(t, p.check, p.Stations[stockTop], 2, -(gap + tolerance), true, gap-tolerance, gap+tolerance)
		if err != nil {
			return err
		}
		m.Contacts = append(m.Contacts, top)
		if err = c.approachMove(t, p.check, p.Stations[stockTop], false); err != nil {
			return err
		}
		for i := stockMinX; i < stockStationCount; i++ {
			if err := p.checkStation(i, top[2]); err != nil {
				return err
			}
		}
		var faces [stockStationCount]float64
		for i := stockMinX; i < stockStationCount; i++ {
			station := p.Stations[i]
			side := stockSides[i]
			if err = c.approachMove(t, p.check, station, true); err != nil {
				return err
			}
			bottom, _ := p.stationPath(i, top[2])
			drop := station[2] - bottom[2]
			start, err := c.approachProbe(t, p.check, station, 2, -drop, false, drop, drop)
			if err != nil {
				return fmt.Errorf("%s face: %w", side.label, err)
			}
			hit, err := c.stockSideContact(t, *p, start, side)
			if err != nil {
				return fmt.Errorf("%s face: %w", side.label, err)
			}
			m.Contacts = append(m.Contacts, hit)
			faces[i] = hit[side.axis] + side.direction*p.Radius
			if err = c.ack(t, jawPosition, fmt.Sprintf("G53 G1 %c%.3f F120", "XY"[side.axis], start[side.axis])); err != nil {
				return err
			}
			if err = c.ack(t, jawWait, ""); err != nil {
				return err
			}
			if err = c.jawAt(t, p.check, start, false); err != nil {
				return err
			}
			if err = c.approachMove(t, p.check, station, false); err != nil {
				return err
			}
		}
		span := faces[stockMaxY] - faces[stockMinY]
		if span <= 0 {
			return errors.New("the Y faces do not enclose the stock")
		}
		origin := workspace.Vec3{faces[stockMinX], faces[stockMinY], top[2] - p.ProbeTLO}
		if right, ok := p.fixedRight.xAt(m.Contacts[stockMinX][1]); ok {
			width := right - origin[0]
			if width <= 0 {
				return errors.New("the left edge is beyond the registered fixed jaw")
			}
			m.RightX, m.XSpan = &right, &width
		}
		m.G54, m.YSpan = &origin, &span
		return nil
	})
	return c.finishMachiningRecord(rec, err, m)
}

func (c *Controller) stockSideContact(t *transaction, p StockReview, start workspace.Vec3, side stockSide) (workspace.Vec3, error) {
	axis := side.axis
	travel := p.sideTravel(side)
	if err := c.dispatch(t.ctx, t, stockSeek, fmt.Sprintf("G38.2 %c%.3f F30", "XY"[axis], travel)); err != nil {
		return start, err
	}
	raw, err := readJawProbe(t)
	if err != nil {
		return start, err
	}
	pt := workspace.Vec3(raw.Position)
	distance := (pt[axis] - start[axis]) * side.direction
	if !raw.Contact || distance < 2-jawPositionTolerance || distance > math.Abs(travel)-2+jawPositionTolerance ||
		math.Abs(pt[1-axis]-start[1-axis]) > jawPositionTolerance || math.Abs(pt[2]-start[2]) > jawPositionTolerance {
		return pt, errors.New("side contact fell outside the reviewed window")
	}
	return pt, c.jawAt(t, p.check, pt, true)
}

func (c *Controller) ApplyStockOrigin(ctx context.Context, id string, confirmed bool) (Record, error) {
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return Record{}, ErrForbidden
	}
	if !confirmed {
		return Record{}, errors.New("confirm setting G54")
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()
	c.mu.Lock()
	c.jawRunning = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.jawRunning = false; c.mu.Unlock() }()
	s, err := c.Workspace()
	if err != nil {
		return Record{}, err
	}
	m, err := c.Record(id)
	if err != nil {
		return Record{}, err
	}
	records, err := c.StockRecords()
	if err != nil {
		return Record{}, err
	}
	var reading StockReading
	if records["measurement"] == nil || records["measurement"].ID != id || m.Kind != "stock-reading" || m.State != "completed" || json.Unmarshal(m.Result, &reading) != nil ||
		reading.Plan.Revision != s.Revision || reading.G54 == nil {
		return Record{}, errors.New("measure stock in the current setup before setting G54")
	}
	t, _, err := c.machiningState(ctx)
	if err != nil {
		return Record{}, err
	}
	// A disconnect invalidates this un-applied measurement. Applied offsets
	// are verified against the machine again when reviewing a job.
	if !c.stockReadingSessionMatches(reading, t.Status.Generation) {
		return Record{}, errors.New("probe stock again after reconnecting")
	}
	origin := AppliedOrigin{MeasurementID: id, Revision: s.Revision, G54: *reading.G54}
	rec, err := c.beginMachiningRecord(newID(), "stock-origin", "set G54", origin)
	if err != nil {
		return Record{}, err
	}
	run, cancel := c.timeout(ctx)
	defer cancel()
	epoch := c.haltEpoch.Load()
	err = c.session.transaction(run, func(tx *transaction) error {
		c.trackHalt(tx)
		if tx.generation != t.Status.Generation || tx.haltEpoch != epoch {
			return ErrDisconnected
		}
		if err := c.fresh(tx); err != nil {
			return err
		}
		o := origin.G54
		if err := c.ack(tx, setStockOrigin, fmt.Sprintf("G10 L2 P1 X%.4f Y%.4f Z%.4f R0", o[0], o[1], o[2])); err != nil {
			return err
		}
		return c.ack(tx, setStockOrigin, "G54")
	})
	if err == nil {
		check, e := c.inspectTools(ctx)
		switch {
		case e != nil:
			err = e
		case check.Status.Generation != reading.Plan.Generation:
			err = ErrDisconnected
		case check.CoordinateSystem != "G54":
			err = errors.New("the mill did not select G54")
		default:
			err = verifyG54(check, origin.G54)
		}
		if err == nil {
			c.setActiveWCS("G54")
		}
	}
	return c.finishMachiningRecord(rec, err, origin)
}

func (c *Controller) stockReadingSessionMatches(reading StockReading, generation uint64) bool {
	return reading.Plan.Session == c.machiningSession && reading.Plan.Generation == generation
}

// CanApplyStockOrigin reports whether the measurement belongs to this
// connection. Applying it still checks the current setup and machine.
func (c *Controller) CanApplyStockOrigin(record *Record) bool {
	if record == nil || record.State != "completed" {
		return false
	}
	var reading StockReading
	status := c.session.snapshot()
	return status.Connected && !status.Stale && json.Unmarshal(record.Result, &reading) == nil &&
		reading.G54 != nil && c.stockReadingSessionMatches(reading, status.Generation)
}

func verifyG54(t ToolInspection, want workspace.Vec3) error {
	got := t.Offsets["G54"]
	rotation, hasRotation := t.Rotations["G54"]
	if len(got) < 3 || !hasRotation || rotation != 0 {
		return errors.New("G54 offset or rotation is unavailable")
	}
	for i, x := range want {
		if math.Abs(got[i]-x) > .001 {
			return errors.New("machine G54 differs from the measured origin")
		}
	}
	return nil
}

// ReplaceStock retires measurements even when the new blank has the
// same dimensions and the saved fixture revision does not change.
func (c *Controller) ReplaceStock(revision int) (Record, error) {
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return Record{}, ErrForbidden
	}
	if err := c.acquire(); err != nil {
		return Record{}, err
	}
	defer c.release()
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.workspace()
	if err != nil {
		return Record{}, err
	}
	if s.Revision != revision {
		return Record{}, errors.New("setup changed; reload before replacing stock")
	}
	c.stockPreview = nil
	c.jobPreview = nil
	record := Record{ID: newID(), Kind: "stock-reading", RequestedAction: "replace stock", State: "superseded"}
	err = c.persist(&record)
	return record, err
}

func (c *Controller) StockRecords() (map[string]*Record, error) {
	out := map[string]*Record{"measurement": nil, "origin": nil, "cutter": nil}
	for label, kind := range map[string]string{"measurement": "stock-reading", "origin": "stock-origin", "cutter": "tool-change"} {
		rows, err := c.store.list(kind)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if out[label] == nil || row.CreatedAt.After(out[label].CreatedAt) {
				record := row
				out[label] = &record
			}
		}
	}
	return out, nil
}

// WorkspaceForSimulation returns the saved workspace with WorkOrigin resolved
// from the latest completed stock-origin (or stock-reading) for the current
// setup revision so 3D cut simulation, feed optimization, and mesh clearance
// stay aligned with the probed origin without bumping the setup revision.
func (c *Controller) WorkspaceForSimulation() (workspace.Setup, error) {
	setup, err := c.Workspace()
	if err != nil {
		return workspace.Setup{}, err
	}
	records, err := c.StockRecords()
	if err != nil {
		return setup, err
	}
	if origRec, measRec := records["origin"], records["measurement"]; origRec != nil && origRec.State == "completed" && measRec != nil && measRec.State == "completed" {
		var applied AppliedOrigin
		var reading StockReading
		if json.Unmarshal(origRec.Result, &applied) == nil && applied.Revision == setup.Revision &&
			measRec.ID == applied.MeasurementID && json.Unmarshal(measRec.Result, &reading) == nil && reading.G54 != nil {
			zero := applied.G54
			zero[2] += reading.Plan.ProbeTLO
			setup.WorkOrigin = workspace.Pose{
				Position: reading.Plan.Plate.Inverse(zero),
				Yaw:      -reading.Plan.Plate.Yaw,
			}
			return setup, nil
		}
	}
	if measRec := records["measurement"]; measRec != nil && measRec.State == "completed" {
		var reading StockReading
		if json.Unmarshal(measRec.Result, &reading) == nil && reading.Plan.Revision == setup.Revision && reading.G54 != nil {
			zero := *reading.G54
			zero[2] += reading.Plan.ProbeTLO
			setup.WorkOrigin = workspace.Pose{
				Position: reading.Plan.Plate.Inverse(zero),
				Yaw:      -reading.Plan.Plate.Yaw,
			}
			return setup, nil
		}
	}
	if probed, err := c.ProbedOrigins(); err == nil {
		wcs := c.ActiveWCS()
		if wcs == "" {
			wcs = "G54"
		}
		if po, ok := probed[wcs]; ok {
			if pt, ok := c.ResolvedPlateTransform(); ok {
				var zero workspace.Vec3
				useProbed := false
				if po.CurrentSession {
					zero = po.Origin
					zero[2] += pt.ReferenceTLOMM
					useProbed = true
				} else if snap := c.session.snapshot(); snap.Connected && !snap.Stale && snap.Report != nil && len(snap.Report.Machine) >= 3 && len(snap.Report.Work) >= 3 {
					liveZero := workspace.Vec3{
						snap.Report.Machine[0] - snap.Report.Work[0],
						snap.Report.Machine[1] - snap.Report.Work[1],
						snap.Report.Machine[2] - snap.Report.Work[2],
					}
					if math.Abs(liveZero[0]-po.Origin[0]) <= 1.0 && math.Abs(liveZero[1]-po.Origin[1]) <= 1.0 {
						zero = liveZero
						useProbed = true
					}
				}
				if useProbed {
					yaw := -pt.Pose.Yaw
					if ang, err := c.LatestStockAngle(); err == nil && ang != nil && ang.Applied && ang.WCS == wcs {
						yaw += ang.AngleDegrees
					}
					setup.WorkOrigin = workspace.Pose{
						Position: pt.Pose.Inverse(zero),
						Yaw:      yaw,
					}
					return setup, nil
				}
			}
		}
	}
	if setup.WorkOrigin == (workspace.Pose{}) {
		if origin, e := workspace.DefaultWorkOriginInPlate(setup); e == nil {
			setup.WorkOrigin = origin
		}
	}
	return setup, nil
}

func (c *Controller) beginMachiningRecord(id, kind, action string, data any) (Record, error) {
	result, err := json.Marshal(data)
	if err != nil {
		return Record{}, err
	}
	record := Record{ID: id, Kind: kind, RequestedAction: action, State: "running", Result: result}
	c.mu.Lock()
	defer c.mu.Unlock()
	err = c.persist(&record)
	return record, err
}

func (c *Controller) finishMachiningRecord(record Record, failure error, result any) (Record, error) {
	state, detail := "completed", "verified"
	if failure != nil {
		state, detail = outcome(failure), failure.Error()
	}
	if err := c.transition(record.ID, state, detail, result); err != nil {
		return record, err
	}
	return c.Record(record.ID)
}

// machiningState is used while the caller owns the controller.
func defaultSimulatorProfile(identity map[string]string) MachineProfile {
	xMin, xMax := -300.0, 0.0
	yMin, yMax := -200.0, 0.0
	zMin, zMax := -120.0, 20.0
	feedXY, feedZ := 3000.0, 2000.0
	return MachineProfile{
		Target:   "simulator",
		Protocol: "framed",
		Model:    identity["model"],
		Firmware: identity["version"],
		Axes: map[string]AxisLimits{
			"X": {Minimum: &xMin, Maximum: &xMax, MaxFeed: &feedXY},
			"Y": {Minimum: &yMin, Maximum: &yMax, MaxFeed: &feedXY},
			"Z": {Minimum: &zMin, Maximum: &zMax, MaxFeed: &feedZ},
		},
		Settings: map[string]string{
			"coordinate.clearance_z":  "-3.0",
			"coordinate.anchor1_x":    "-287.765",
			"coordinate.anchor1_y":    "-202.14",
			"coordinate.anchor_width": "15.0",
			"soft_endstop.x_min":      "-300",
			"soft_endstop.x_max":      "0",
			"soft_endstop.y_min":      "-200",
			"soft_endstop.y_max":      "0",
			"soft_endstop.z_min":      "-120",
			"soft_endstop.z_max":      "20",
		},
	}
}

func (c *Controller) machiningState(ctx context.Context) (ToolInspection, MachineProfile, error) {
	t, err := c.inspectTools(ctx)
	if err != nil {
		return t, MachineProfile{}, err
	}
	profile, err := c.profileFor(t.Identity)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if c.cfg.Capability == Simulation {
				profile = defaultSimulatorProfile(t.Identity)
			} else {
				return t, profile, errors.New("save a machine profile in System before running machining operations")
			}
		} else {
			return t, profile, err
		}
	}
	r := t.Status.Report
	if r == nil || t.Status.Stale || r.State != "Idle" || len(r.Machine) < 3 || len(r.Spindle) == 0 || r.Spindle[0] != 0 ||
		len(r.Feed) < 3 || r.Feed[2] != 100 || t.Units != "mm" || !slices.Contains(t.Modal, "G90") || !slices.Contains(t.Modal, "G94") ||
		t.TLOConsistent == nil || !*t.TLOConsistent || t.CoordinateTLO == nil {
		return t, profile, errors.New("wait for Idle with spindle stopped, mm, absolute mode and a valid TLO")
	}
	if err = jawModes(r); err != nil {
		return t, profile, err
	}
	for _, value := range t.Offsets["G92"] {
		if value != 0 {
			return t, profile, errors.New("clear the active G92 offset before machining")
		}
	}
	if err = jawInputs(t.Diagnostic, false); err != nil {
		return t, profile, err
	}
	homed, err := c.homing(ctx)
	if err != nil {
		return t, profile, err
	}
	if !homed["X"] || !homed["Y"] || !homed["Z"] {
		return t, profile, errors.New("home XYZ first")
	}
	end, err := c.Refresh(ctx)
	if err != nil {
		return t, profile, err
	}
	if end.Generation != t.Status.Generation || end.Report == nil || end.Report.State != "Idle" ||
		!slices.Equal(end.Report.Machine, r.Machine) || !slices.Equal(end.Report.Tool, r.Tool) ||
		strings.TrimSpace(end.Report.Fields["R"]) != strings.TrimSpace(r.Fields["R"]) {
		return t, profile, errors.New("machine changed during the check")
	}
	return t, profile, nil
}
