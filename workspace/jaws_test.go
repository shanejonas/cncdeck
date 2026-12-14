package workspace

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
)

func jawAction(t *testing.T, s Setup, action, kind, anchor string) Setup {
	t.Helper()
	p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: action, Kind: kind, Anchor: anchor})
	if e != nil {
		t.Fatal(e)
	}
	return p.Setup
}
func mountedPair(t *testing.T) Setup {
	t.Helper()
	s := jawAction(t, Default(), "mount", "fixed", "M6-X073-Y171")
	s = jawAction(t, s, "place-stock", "", "")
	a, e := SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if e != nil || len(a.Candidates) == 0 {
		t.Fatal(e, a.Problems, a.Rejected)
	}
	s.Vises[0].Jaws.Adjustable = a.Candidates[0].Adjustable
	return s
}
func indicate(t *testing.T, s Setup, angle float64) Setup {
	t.Helper()
	s.Stock.Removed = true
	r, e := SimulateFace(FaceRequest{Setup: s, ViseID: "vise-1", Search: 8, Clearance: 10, Offset: .15, Angle: angle})
	if e != nil || r.State != "simulated" {
		t.Fatal(e, r.Plan.Problems, r.Plan.Warnings)
	}
	return r.Setup
}
func TestIndependentJawTransformsAndSlots(t *testing.T) {
	s := mountedPair(t)
	if e := s.Validate(); e != nil {
		t.Fatal(e)
	}
	fixed := s.Vises[0].Jaws.Fixed
	stock := s.Stock.Pose
	offset := s.Vises[0].Jaws.Adjustable.SlotOffset + 1
	p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "adjustable", SlotOffset: &offset})
	if e != nil {
		t.Fatal(e)
	}
	if p.Setup.Vises[0].Jaws.Fixed != fixed || p.Setup.Stock.Pose != stock {
		t.Fatal("adjustable movement changed fixed jaw/stock")
	}
	closeTo(t, p.Setup.Vises[0].Jaws.Adjustable.Pose.Position[1], s.Vises[0].Jaws.Adjustable.Pose.Position[1]-1)
	offset = 10.01
	p, e = PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "adjustable", SlotOffset: &offset})
	if e != nil {
		t.Fatal(e)
	}
	if p.Jaws[1].Valid || p.Setup.Validate() == nil {
		t.Fatal("slot travel exceeded")
	}
	for _, yaw := range []float64{0, 90, 180, 270} {
		c := Fixtures()
		anchor := map[float64]string{0: "M6-X073-Y171", 90: "M6-X073-Y051", 180: "M6-X213-Y051", 270: "M6-X233-Y171"}[yaw]
		j, e := mountedJaw(c, s.Plate, "fixed", anchor, yaw, 0)
		if e != nil {
			t.Fatal(e)
		}
		r := checkJaw(c, s, "test", "fixed", j)
		if !r.Valid {
			t.Fatal(yaw, r.Problems)
		}
		p := j.Pose.Apply(Vec3{c.FixedBolts[0][0], c.FixedBolts[0][1] + jawLocalShift(c, "fixed"), 0})
		h, _ := holeByID(c, anchor)
		closeTo(t, p[0], h.Position[0])
		closeTo(t, p[1], h.Position[1])
	}
}
func TestFaceIndicationAndDependencyInvalidation(t *testing.T) {
	s := mountedPair(t)
	fixed := s.Vises[0].Jaws.Fixed
	s = indicate(t, s, .12)
	r := s.Vises[0].Jaws.Registration
	closeTo(t, r.AngleError, .12)
	closeTo(t, r.OffsetError, .15)
	if r.RMS > 1e-8 || r.WithinTolerance || r.HardwareVerified || s.Vises[0].Jaws.Fixed != fixed {
		t.Fatal(r)
	}
	s = indicate(t, s, .01)
	r = s.Vises[0].Jaws.Registration
	if !r.WithinTolerance || len(s.Vises[0].Jaws.RegistrationHistory) != 1 {
		t.Fatal(r)
	}
	s = jawAction(t, s, "place-stock", "", "")
	before := *r
	s.Stock.Size[0] += 5
	RefreshDependencies(&s)
	if !reflect.DeepEqual(*s.Vises[0].Jaws.Registration, before) || s.Stock.Holding.SeatState != "needs-review" {
		t.Fatal("stock change invalidated fixed reference or retained seating")
	}
	s = jawAction(t, s, "place-stock", "", "")
	originalStock := s.Stock.Pose
	s = jawAction(t, s, "mount", "adjustable", "M6-X073-Y031")
	if s.Vises[0].Jaws.Registration.State != "simulated" || s.Stock.Pose != originalStock {
		t.Fatal("adjustable move invalidated fixed reference or moved stock")
	}
	s = jawAction(t, s, "mount", "fixed", "M6-X093-Y171")
	if s.Vises[0].Jaws.Registration.State != "stale" || s.Stock.Pose == originalStock || s.Stock.Holding.SeatState != "needs-review" {
		t.Fatal("fixed move did not relocate stock and stale dependencies")
	}
}
func TestFaceOcclusionFailureAndReferenceChanges(t *testing.T) {
	s := mountedPair(t)
	p, e := PlanFace(FaceRequest{Setup: s, ViseID: "vise-1", Search: 8, Clearance: 10})
	if e != nil {
		t.Fatal(e)
	}
	if p.SimulationAllowed {
		t.Fatal("stock obstructing reference ignored")
	}
	s = indicate(t, s, 0)
	s.Vises[0].Jaws.Reference.Height += 1
	RefreshDependencies(&s)
	if s.Vises[0].Jaws.Registration.State != "stale" {
		t.Fatal("reference edit retained registration")
	}
	r, e := SimulateFace(FaceRequest{Setup: s, ViseID: "vise-1", Search: 8, Clearance: 10, Fault: "no-contact"})
	if e != nil || r.State != "failed" || r.Setup.Vises[0].Jaws.Registration.State != "stale" {
		t.Fatal(e, r)
	}
	s.Vises[0].Jaws.Registration.HardwareVerified = true
	if s.Validate() == nil {
		t.Fatal("simulated hardware verification accepted")
	}
}
func TestJawSearchIsolationCommitAndNoFit(t *testing.T) {
	s := indicate(t, mountedPair(t), 0)
	s = jawAction(t, s, "place-stock", "", "")
	before, _ := json.Marshal(s)
	a, e := SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "both", StockSize: Vec3{110, 60, 20}})
	if e != nil || len(a.Candidates) == 0 {
		t.Fatal(e, a)
	}
	after, _ := json.Marshal(s)
	if string(before) != string(after) {
		t.Fatal("search mutated installed setup")
	}
	for i, c := range a.Candidates {
		if i > 0 {
			previous := a.Candidates[i-1]
			x, y := math.Abs(*previous.JawOffset), math.Abs(*c.JawOffset)
			if y < x || (x == y && previous.FixedMoved && !c.FixedMoved) || (x == y && previous.FixedMoved == c.FixedMoved && c.Score < previous.Score) {
				t.Fatal("alignment/movement ranking not sorted")
			}
		}
		if math.Abs(c.Adjustable.SlotOffset) > 10 {
			t.Fatal("candidate exceeds travel")
		}
	}
	committed, e := CommitCandidate(s, a.Candidates[0])
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(committed.Vises, s.Vises) || !reflect.DeepEqual(committed.Stock, s.Stock) || committed.Intended == nil || committed.Intended.Candidate.Stock.Holding.ClampState != "needs-review" {
		t.Fatal("commit changed installed geometry or reused clamping")
	}
	bad := a.Candidates[0]
	bad.Adjustable.Pose.Position[0] += 1
	if _, e = CommitCandidate(s, bad); e == nil {
		t.Fatal("forged candidate accepted")
	}
	changed := copySetup(s)
	changed.Stock.Size[1]++
	if _, e = CommitCandidate(changed, a.Candidates[0]); e == nil {
		t.Fatal("stale candidate accepted")
	}
	a, e = SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "both", StockSize: Vec3{900, 900, 20}})
	if e != nil || len(a.Candidates) != 0 || len(a.Problems) == 0 {
		t.Fatal("no-fit explanation missing", e, a)
	}
	a, e = SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if e != nil || len(a.Candidates) == 0 {
		t.Fatal(e, a)
	}
	for _, c := range a.Candidates {
		if c.FixedMoved || !jawSame(c.Fixed, s.Vises[0].Jaws.Fixed) {
			t.Fatal("normal search moved fixed reference")
		}
	}
}
func TestPhysicalClampConstraintAndMigration(t *testing.T) {
	s := mountedPair(t)
	p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "report-clamped", OperatorReported: true})
	if e != nil {
		t.Fatal(e)
	}
	s = p.Setup
	if _, e = PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X093-Y171"}); e == nil || !strings.Contains(e.Error(), "physically clamped") {
		t.Fatal("physical clamp did not constrain motion", e)
	}
	if _, e = PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "remove-stock"}); e == nil {
		t.Fatal("stock removal bypassed the recorded physical clamp")
	}
	p, e = PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "report-released", OperatorReported: true})
	if e != nil || p.Setup.Stock.Holding.ClampState != "unclamped" {
		t.Fatal(e)
	}
	removed, e := PreviewJaws(JawRequest{Setup: p.Setup, ViseID: "vise-1", Action: "remove-stock"})
	if e != nil || !removed.Setup.Stock.Removed || removed.Setup.Stock.Holding.SeatState != "needs-review" ||
		removed.Setup.Stock.Holding.PlacementKey != "" || removed.Setup.Stock.Holding.CheckKey != "" {
		t.Fatal("stock removal retained placement or checks", removed.Setup.Stock, e)
	}
	if _, e = PreviewJaws(JawRequest{Setup: removed.Setup, ViseID: "vise-1", Action: "report-clamped", OperatorReported: true}); e == nil {
		t.Fatal("reported clamp with stock marked removed")
	}
	old := Default()
	old.Schema = 2
	old.Vises[0].Jaws = nil
	old.Vises[0].Mounting = &Mounting{CatalogID: Fixtures().ID, FixedBolts: [2]string{"M6-X073-Y171", "M6-X193-Y171"}, Pins: [2]string{"M6-X073-Y191", "M6-X193-Y191"}, AdjustableBolts: [2]string{"M6-X073-Y031", "M6-X193-Y031"}}
	old.Stock.SeatedOnVise = "vise-1"
	old.Stock.Holding = StockHolding{}
	migrated := Migrate(old)
	if migrated.Schema != 3 || migrated.Vises[0].Pose != old.Vises[0].Pose || migrated.Stock.Pose != old.Stock.Pose || migrated.Vises[0].Jaws.Registration != nil || migrated.Stock.Holding.ClampState != "unclamped" || migrated.Stock.Holding.SeatState != "unverified" {
		t.Fatal("migration moved or promoted certainty")
	}
	closeTo(t, migrated.Vises[0].Jaws.Fixed.Pose.Position[1], old.Vises[0].Pose.Position[1]+old.Vises[0].Opening/2)
	if old.Vises[0].Jaws != nil {
		t.Fatal("migration mutated input")
	}
}

func TestJawDependencyRefreshAndUnchangedPlanning(t *testing.T) {
	s := mountedPair(t)
	s = jawAction(t, s, "simulate-clamp", "", "")
	s = jawAction(t, s, "mount", "adjustable", s.Vises[0].Jaws.Adjustable.Bolts[0])
	RefreshDependencies(&s)
	before, _ := json.Marshal(s)
	RefreshDependencies(&s)
	after, _ := json.Marshal(s)
	if string(before) != string(after) {
		t.Fatal("reconciliation changed repeated read/search dependencies")
	}
	s.Stock.Removed = true
	if CheckContact(s).Valid {
		t.Fatal("excluded stock considered clampable")
	}
	s = indicate(t, s, 0)
	s = jawAction(t, s, "place-stock", "", "")
	// Repeated mounting history must not prevent the planner recognizing the
	// same physical pose and preserving its reference.
	s.Vises[0].Jaws.Fixed.MountRevision = 7
	s = indicate(t, s, 0)
	s = jawAction(t, s, "place-stock", "", "")
	plans, e := SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "both", StockSize: s.Stock.Size})
	if e != nil || len(plans.Candidates) == 0 {
		t.Fatal(e, plans.Problems)
	}
	first := plans.Candidates[0]
	if first.FixedMoved || first.Fixed.MountRevision != 7 {
		t.Fatal("unchanged fixed mount not preferred/preserved", first)
	}
	intended, e := CommitCandidate(s, first)
	if e != nil || !reflect.DeepEqual(intended.Intended.FixedRegistration, s.Vises[0].Jaws.Registration) {
		t.Fatal("unchanged reference lost", e)
	}
}

func TestJawSearchExplainsSupportAndContactNoFit(t *testing.T) {
	s := mountedPair(t)
	for _, height := range []float64{20, 40} {
		s.Stock.Holding.SupportHeight = height
		plans, e := SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "both", StockSize: Vec3{110, 60, 20}})
		if e != nil || len(plans.Candidates) != 0 || plans.Rejected["stock contact/support"] == 0 || len(plans.Problems) == 0 {
			t.Fatal(height, e, plans)
		}
	}
}

func TestJawChangeInvalidatesStockPlanAndClearance(t *testing.T) {
	s := mountedPair(t)
	s = jawAction(t, s, "simulate-clamp", "", "")
	q := PlanRequest{Revision: s.Revision, Kind: "top", Search: 8, Clearance: 10, Feed: 60}
	before, e := PlanMeasurement(s, q)
	if e != nil || !before.SimulationAllowed {
		t.Fatal(e, before.Problems)
	}
	program := []byte("G21 G90 G54\nG0 X0 Y0 Z80\nG1 X20 Y0 Z80 F100\n")
	clearance, e := InspectProgram(s, program)
	if e != nil {
		t.Fatal(e)
	}
	slot := s.Vises[0].Jaws.Adjustable.SlotOffset + 1
	moved, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "adjustable", SlotOffset: &slot})
	if e != nil {
		t.Fatal(e)
	}
	after, e := PlanMeasurement(moved.Setup, q)
	if e != nil || after.SimulationAllowed || after.Dependencies == before.Dependencies || !strings.Contains(strings.Join(after.Problems, " "), "clamping") {
		t.Fatal(e, after.Problems)
	}
	next, e := InspectProgram(moved.Setup, program)
	if e != nil || next.Dependencies == clearance.Dependencies || next.Holding.ClampState != "needs-review" {
		t.Fatal(e, next)
	}
}

func TestDefaultSMWStackupAndMeasuredStepValidation(t *testing.T) {
	s := Default()
	closeTo(t, s.Plate.Size[2], 17.78)
	closeTo(t, s.Vises[0].Pose.Position[2], 17.78)
	closeTo(t, s.Vises[0].JawHeight, SmoothInsert().ContactHeight)

	// Editing JawHeight to a stale value and re-selecting smooth-inserts must re-sync JawHeight.
	s.Vises[0].JawHeight = 4.57
	p, err := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "smooth-inserts"})
	if err != nil {
		t.Fatal(err)
	}
	closeTo(t, p.Setup.Vises[0].JawHeight, SmoothInsert().ContactHeight)

	// MeasuredStepHeightMM validation: valid (0, 20], rejects <= 0, > 20, NaN.
	validStep := 3.81
	s.Vises[0].Jaws.MeasuredStepHeightMM = &validStep
	if err := s.Validate(); err != nil {
		t.Fatalf("expected 3.81 mm measured step to validate, got %v", err)
	}
	for _, bad := range []float64{0, -0.5, 20.01, math.NaN()} {
		v := bad
		s.Vises[0].Jaws.MeasuredStepHeightMM = &v
		if err := s.Validate(); err == nil {
			t.Fatalf("expected measured step %v to fail validation", bad)
		}
	}
}

func TestHardwareFaceRegistrationHeightOnlySeatingAndOperatorClampPreflight(t *testing.T) {
	s := mountedPair(t)
	v := &s.Vises[0]
	v.Jaws.Fixed.NeedsReposition = false
	facePose := v.Jaws.Fixed.Pose
	facePose.Position = facePose.Apply(Vec3{0, SmoothInsert().Inset + 0.05, 0})
	v.Jaws.Registration = &FaceRegistration{
		ID:               "hw-ind-1",
		Key:              FixedKey(s, *v),
		State:            "indicated",
		Source:           "machine",
		HardwareVerified: true,
		Face:             facePose,
		AngleError:       0.01,
		OffsetError:      0.05,
		RMS:              0.002,
		WithinTolerance:  true,
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("hardware-indicated FaceRegistration failed validation: %v", err)
	}
	if _, basis := referencePose(*v); basis != "measured-registration" {
		t.Fatalf("referencePose basis = %q, want measured-registration", basis)
	}
	if err := PlaceStock(&s, "vise-1"); err != nil {
		t.Fatal(err)
	}
	if s.Stock.Holding.Basis != "measured-registration" || s.Stock.Holding.SeatState != "planned" {
		t.Fatalf("PlaceStock holding = %+v, want measured-registration/planned", s.Stock.Holding)
	}

	// Changing ONLY Stock.Size[2] (height) keeps SeatState == "planned".
	s.Stock.Size[2] = 14.25
	RefreshDependencies(&s)
	if s.Stock.Holding.SeatState != "planned" {
		t.Fatalf("height-only Stock.Size[2] edit demoted SeatState to %q", s.Stock.Holding.SeatState)
	}
	// Legacy 3D PlacementKey is upgraded seamlessly on RefreshDependencies.
	s.Stock.Holding.PlacementKey = legacyPlacementKey(s, s.Vises[0])
	RefreshDependencies(&s)
	if s.Stock.Holding.SeatState != "planned" || s.Stock.Holding.PlacementKey != placementKey(s, s.Vises[0]) {
		t.Fatalf("legacy PlacementKey did not upgrade cleanly: %+v", s.Stock.Holding)
	}
	// Changing XY footprint still demotes SeatState to "needs-review".
	xyChanged := copySetup(s)
	xyChanged.Stock.Size[1] += 2
	RefreshDependencies(&xyChanged)
	if xyChanged.Stock.Holding.SeatState != "needs-review" {
		t.Fatalf("XY edit retained SeatState %q", xyChanged.Stock.Holding.SeatState)
	}

	// Reject inconsistent machine registration with HardwareVerified=false.
	bad := copySetup(s)
	bad.Vises[0].Jaws.Registration.HardwareVerified = false
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted machine FaceRegistration with HardwareVerified=false")
	}

	// Preflight accepts ClampState == "operator-reported" without the seating/clamping warning.
	clamped, err := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "report-clamped", OperatorReported: true})
	if err != nil {
		t.Fatal(err)
	}
	program := []byte("G21 G90 G54\nG0 X0 Y0 Z30\nG1 X10 Y0 Z30 F200\n")
	pref, err := InspectProgram(clamped.Setup, program)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range pref.Warnings {
		if strings.Contains(w, "Stock seating/clamping is not verified") {
			t.Fatalf("unexpected clamping warning for operator-reported clamp: %q", w)
		}
	}
}
