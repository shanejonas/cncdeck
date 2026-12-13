package workspace

import (
	"math"
	"reflect"
	"testing"
)

func TestSmoothInsertsSeatStockOnBuiltInParallels(t *testing.T) {
	c := SmoothInsert()
	closeTo(t, c.Size[0], 95.504)
	closeTo(t, c.Size[1], 12.7)
	closeTo(t, c.Size[2], 8.6995)
	closeTo(t, c.Inset, 1.905)
	closeTo(t, c.TopHeight, 29.5275)
	closeTo(t, c.ContactHeight, 4.1275)
	s := mountedPair(t)
	v := s.Vises[0]
	closeTo(t, s.Stock.Pose.Position[2]-s.Plate.Size[2], 25.4)
	face := v.Jaws.Fixed.Pose.Inverse(s.Stock.Pose.Apply(Vec3{0, s.Stock.Size[1] / 2, 0}))
	closeTo(t, face[1], 1.905)
	fixed, adjustable := insertBox(v, "fixed"), insertBox(v, "adjustable")
	closeTo(t, fixed.Min[1], 1.905)
	closeTo(t, adjustable.Max[1], -1.905)
	if len(MountedComponents(v)) != 6 || !CheckContact(s).Valid {
		t.Fatal("insert assembly/contact missing", CheckContact(s))
	}
	closeTo(t, CheckContact(s).FixedOverlap, c.Size[0])
	closeTo(t, CheckContact(s).AdjustableOverlap, c.Size[0])
	offset := copySetup(s)
	offset.Vises[0].Jaws.Adjustable.Pose.Position[0] += 20
	closeTo(t, CheckContact(offset).AdjustableOverlap, 87.752)
	p, e := PlanFace(FaceRequest{Setup: func() Setup { next := s; next.Stock.Removed = true; return next }(), ViseID: v.ID, Search: 8, Clearance: 10})
	if e != nil || !p.SimulationAllowed {
		t.Fatal(e, p.Problems)
	}
	for _, change := range []func(*ReferenceFace){
		func(r *ReferenceFace) { r.Span = 100 },
		func(r *ReferenceFace) { r.Height = 30 },
	} {
		next := copySetup(s)
		next.Stock.Removed = true
		change(&next.Vises[0].Jaws.Reference)
		p, e := PlanFace(FaceRequest{Setup: next, ViseID: v.ID, Search: 8, Clearance: 10})
		if e == nil && p.SimulationAllowed {
			t.Fatal("indication outside insert face accepted", e, p.Problems)
		}
	}
	s.Stock.Holding.SupportHeight = 30
	s = jawAction(t, s, "place-stock", "", "")
	if CheckContact(s).Valid {
		t.Fatal("stock above insert face treated as clampable")
	}
}
func TestSmoothInsertSelectionPreservesOldDataAndInvalidatesReference(t *testing.T) {
	s := Default()
	s.Vises[0].Jaws.Inserts = ""
	s.Vises[0].Jaws.Reference.Inset = nil
	s.Vises[0].Jaws.AdjustableInset = nil
	s = jawAction(t, s, "mount", "fixed", "M6-X073-Y171")
	s = indicate(t, s, 0)
	v := s.Vises[0]
	j := v.Jaws.Fixed
	j.NeedsReposition = false
	if FixedKey(s, v) != fingerprint([]any{s.Plate.Size, s.Plate.HoleMapID, s.MachineFromPlate, j, v.Jaws.Reference}) {
		t.Fatal("legacy reference key changed")
	}
	old := copySetup(s)
	s = jawAction(t, s, "smooth-inserts", "", "")
	if s.Stock.Pose != old.Stock.Pose || s.Vises[0].Jaws.Registration.State != "stale" {
		t.Fatal("profile change moved stock or retained old reference")
	}
	if old.Vises[0].Jaws.Inserts != "" || old.Vises[0].Jaws.Registration.State != "simulated" {
		t.Fatal("source mutated")
	}
}
func TestRotateSetupMovesJawsAndStockTogether(t *testing.T) {
	s := mountedPair(t)
	s = indicate(t, s, .01)
	s = jawAction(t, s, "place-stock", "", "")
	original := copySetup(s)
	origSize := original.Stock.Size
	for _, yaw := range []float64{90, 180, 270, 0} {
		before := copySetup(s)
		s0 := s.Vises[0].Jaws.Fixed.Pose
		stock := s0.Inverse(s.Stock.Pose.Position)
		adj := s0.Inverse(s.Vises[0].Jaws.Adjustable.Pose.Position)
		p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "rotate-setup", Rotation: &yaw})
		if e != nil {
			t.Fatal(yaw, e)
		}
		s = p.Setup
		f := s.Vises[0].Jaws.Fixed.Pose
		for i, x := range f.Inverse(s.Stock.Pose.Position) {
			closeTo(t, x, stock[i])
		}
		for i, x := range f.Inverse(s.Vises[0].Jaws.Adjustable.Pose.Position) {
			closeTo(t, x, adj[i])
		}
		// Stock always remains plate-aligned (Yaw == 0) with Size in Plate [X, Y, Z].
		closeTo(t, s.Stock.Pose.Yaw, 0)
		wantSize := origSize
		if yaw == 90 || yaw == 270 {
			wantSize = Vec3{origSize[1], origSize[0], origSize[2]}
		}
		for i := 0; i < 3; i++ {
			closeTo(t, s.Stock.Size[i], wantSize[i])
		}
		if s.Vises[0].Jaws.Registration.State != "stale" || s.Stock.Holding.SeatState != "needs-review" || s.Stock.Holding.ClampState != "needs-review" {
			t.Fatal("rotation reused dependent results")
		}
		if e = s.Validate(); e != nil {
			t.Fatal(e)
		}
		if reflect.DeepEqual(before.Vises, s.Vises) {
			t.Fatal("rotation did not move jaws")
		}
	}
	if original.Vises[0].Jaws.Registration.State != "simulated" {
		t.Fatal("preview mutated source")
	}
	s.Stock.Holding.ClampState = "operator-reported"
	if _, e := RotateSetup(s, "vise-1", 90); e == nil {
		t.Fatal("rotated physical clamp")
	}
	s = original
	s.Stock.Size = Vec3{400, 400, 20}
	if _, e := RotateSetup(s, "vise-1", 90); e == nil {
		t.Fatal("oversized rotated stock accepted")
	}
	if _, e := RotateSetup(original, "vise-1", math.NaN()); e == nil {
		t.Fatal("nonfinite angle")
	}
}

func TestChooseOrientationBeforeFixedMount(t *testing.T) {
	s := Default()
	original := copySetup(s)
	for _, yaw := range []float64{90, 180, 270, 0} {
		before := copySetup(s)
		from := s.Vises[0].Jaws.Fixed.Pose
		p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "rotate-setup", Rotation: &yaw})
		if e != nil {
			t.Fatal(yaw, e)
		}
		s = p.Setup
		fixed := s.Vises[0].Jaws.Fixed
		if fixed.Mounted || fixed.Bolts != [2]string{} || fixed.Pins != [2]string{} {
			t.Fatal("orientation picked a mount", fixed)
		}
		closeTo(t, fixed.Pose.Yaw, yaw)
		lo, hi := jawExtents(t, s)
		for axis := range 2 {
			closeTo(t, lo[axis], s.Plate.Size[axis]-hi[axis])
		}
		for i, want := range from.Inverse(before.Stock.Pose.Position) {
			closeTo(t, fixed.Pose.Inverse(s.Stock.Pose.Position)[i], want)
		}
		for i, want := range from.Inverse(before.Vises[0].Jaws.Adjustable.Pose.Position) {
			closeTo(t, fixed.Pose.Inverse(s.Vises[0].Jaws.Adjustable.Pose.Position)[i], want)
		}
		if s.Vises[0].Jaws.Adjustable.Mounted || s.Vises[0].Jaws.Registration != nil || s.Stock.Holding.ClampState != "needs-review" {
			t.Fatal("orientation inferred mounting, registration or clamping")
		}
		if e = s.Validate(); e != nil {
			t.Fatal("unmounted orientation cannot be saved", e)
		}
		// Choosing a real anchor must retain the orientation selected first.
		found := false
		for _, hole := range Fixtures().Holes {
			m, err := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: hole.ID})
			if err == nil && m.Jaws[0].Valid {
				closeTo(t, m.Setup.Vises[0].Jaws.Fixed.Pose.Yaw, yaw)
				if m.Setup.Vises[0].Jaws.Fixed.Bolts[0] != hole.ID {
					t.Fatal("mount changed the selected anchor")
				}
				found = true
				break
			}
		}
		if !found {
			t.Fatal("no mount found for orientation", yaw)
		}
	}
	if original.Vises[0].Jaws.Fixed.Pose.Yaw != 0 || original.Stock.Holding.ClampState != "unclamped" {
		t.Fatal("rotation mutated original")
	}
	locked := copySetup(original)
	locked.Stock.Holding.ClampState = "operator-reported"
	if _, e := RotateSetup(locked, "vise-1", 90); e == nil {
		t.Fatal("unmounted rotation bypassed physical clamp")
	}
	for _, invalid := range []float64{45, math.NaN(), math.Inf(1)} {
		if _, e := RotateSetup(original, "vise-1", invalid); e == nil {
			t.Fatal("invalid orientation accepted", invalid)
		}
	}
}

// Collect the visible jaw geometry, including jaws that have no selected holes.
func jawExtents(t *testing.T, s Setup) (Vec3, Vec3) {
	t.Helper()
	components := MountedComponents(s.Vises[0])
	lo, hi := components[0].Bounds()
	for _, box := range components[1:] {
		a, b := box.Bounds()
		for i := range 2 {
			lo[i], hi[i] = min(lo[i], a[i]), max(hi[i], b[i])
		}
	}
	for i := range 2 {
		if lo[i] < -1e-7 || hi[i] > s.Plate.Size[i]+1e-7 {
			t.Fatalf("jaws overhang the plate: %v to %v", lo, hi)
		}
	}
	return lo, hi
}

func TestRotationCentersMountedPairRegardlessOfStartingHoles(t *testing.T) {
	s := mountedPair(t)
	offCenter := jawAction(t, s, "mount", "fixed", "M6-X093-Y171")
	for _, mounted := range [][2]bool{{true, true}, {true, false}, {false, true}} {
		for _, start := range []Setup{copySetup(s), copySetup(offCenter)} {
			pair := start.Vises[0].Jaws
			pair.Fixed.Mounted, pair.Adjustable.Mounted = mounted[0], mounted[1]
			bindJaws(&start)
			for _, yaw := range []float64{0, 90, 180, 270} {
				next, err := RotateSetup(start, "vise-1", yaw)
				if err != nil {
					t.Fatal(mounted, yaw, err)
				}
				lo, hi := jawExtents(t, next)
				for axis := range 2 {
					centerError := (lo[axis] + hi[axis] - next.Plate.Size[axis]) / 2
					if math.Abs(centerError) > 10.001 {
						t.Fatalf("mount %v yaw %v axis %v missed center by %.2f mm", mounted, yaw, axis, centerError)
					}
				}
				for i, status := range JawStatuses(next) {
					if status.Mounted != mounted[i] || (status.Mounted && !status.Valid) {
						t.Fatal(mounted, yaw, status)
					}
				}
			}
		}
	}
}

func TestRotationKeepsOffsetStockOnPlate(t *testing.T) {
	s := Default()
	s.Stock.Pose.Position[0] = 280
	next, err := RotateSetup(s, "vise-1", 180)
	if err != nil {
		t.Fatal(err)
	}
	jawExtents(t, next)
	lo, _ := StockBox(next.Stock).Bounds()
	closeTo(t, lo[0], 0) // Nearest allowed position to the centered jaw pair.
	s.Stock.Size[0] = 400
	before := copySetup(s)
	if result, err := RotateSetup(s, "vise-1", 180); err == nil || !reflect.DeepEqual(result, before) {
		t.Fatal("accepted or changed an oversized setup")
	}
	s.Stock.Removed = true
	s.Vises[0].Jaws.Adjustable.Pose.Position[0] += 400
	if _, err := RotateSetup(s, "vise-1", 90); err == nil {
		t.Fatal("accepted a jaw pair wider than the plate")
	}
}

func TestFixedMountCarriesDraftAssembly(t *testing.T) {
	original := mountedPair(t)
	original = indicate(t, original, 0)
	original = jawAction(t, original, "place-stock", "", "")
	original = jawAction(t, original, "fit-adjustable", "", "")
	original = jawAction(t, original, "simulate-clamp", "", "")
	for _, yaw := range []float64{0, 90, 180, 270} {
		s := copySetup(original)
		if yaw != 0 {
			var e error
			s, e = RotateSetup(s, "vise-1", yaw)
			if e != nil {
				t.Fatal(e)
			}
		}
		before := copySetup(s)
		var moved *Setup
		for _, hole := range Fixtures().Holes {
			p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: hole.ID})
			if e != nil {
				t.Fatal(e)
			}
			if !p.Jaws[0].Valid || !p.Jaws[1].Valid || p.Setup.Vises[0].Jaws.Fixed.Pose == s.Vises[0].Jaws.Fixed.Pose {
				continue
			}
			moved = &p.Setup
			break
		}
		if moved == nil {
			t.Fatal("missing relocation", yaw)
		}
		from, to := s.Vises[0].Jaws.Fixed.Pose, moved.Vises[0].Jaws.Fixed.Pose
		for i, want := range to.Apply(from.Inverse(s.Stock.Pose.Position)) {
			closeTo(t, moved.Stock.Pose.Position[i], want)
		}
		for i, want := range to.Apply(from.Inverse(s.Vises[0].Jaws.Adjustable.Pose.Position)) {
			closeTo(t, moved.Vises[0].Jaws.Adjustable.Pose.Position[i], want)
		}
		closeTo(t, moved.Vises[0].Jaws.Adjustable.SlotOffset, s.Vises[0].Jaws.Adjustable.SlotOffset)
		if moved.Vises[0].Jaws.Registration.State != "stale" || moved.Stock.Holding.SeatState != "needs-review" || moved.Stock.Holding.ClampState != "needs-review" || moved.Stock.Holding.CheckKey != "" || !moved.Vises[0].Jaws.Adjustable.NeedsReposition {
			t.Fatal("relocation retained dependent state")
		}
		if moved.Vises[0].Jaws.Adjustable.Bolts == s.Vises[0].Jaws.Adjustable.Bolts {
			t.Fatal("relocated adjustable retained old hole IDs")
		}
		if !reflect.DeepEqual(s, before) {
			t.Fatal("preview mutated input")
		}
		locked := copySetup(s)
		locked.Stock.Holding.ClampState = "operator-reported"
		if _, e := PreviewJaws(JawRequest{Setup: locked, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: moved.Vises[0].Jaws.Fixed.Bolts[0]}); e == nil {
			t.Fatal("relocation bypassed physical clamp")
		}
	}
	// Other jaw pairs do not own the stock attached to vise-1.
	s := copySetup(original)
	other := copySetup(original).Vises[0]
	other.ID = "vise-2"
	s.Vises = append(s.Vises, other)
	p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-2", Action: "mount", Kind: "fixed", Anchor: "M6-X093-Y171"})
	if e != nil || p.Setup.Stock.Pose != s.Stock.Pose || p.Setup.Stock.Holding.SeatState != s.Stock.Holding.SeatState {
		t.Fatal("unrelated stock moved", e)
	}
}

func TestSearchExplainsContactNoFit(t *testing.T) {
	s := mountedPair(t)
	s.Stock.Holding.SupportHeight = 30
	q, e := SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if e != nil || len(q.Candidates) != 0 {
		t.Fatal("unexpected fit", e)
	}
	found := false
	for _, problem := range q.Problems {
		if problem == "Stock support is above the smooth insert clamping face." {
			found = true
		}
	}
	if !found {
		t.Fatal("specific no-fit reason missing", q.Problems)
	}
}

func TestNormalizeStockOrientationPreservesFootprintAndSeating(t *testing.T) {
	// Build a valid 270-degree vise setup with Plate-aligned 64 x 76.5 x 28.15 stock.
	s := Default()
	s.Stock.Size = Vec3{64.0, 76.5, 28.15}
	yaw := 270.0
	p, err := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X223-Y181", Rotation: &yaw})
	if err != nil {
		t.Fatal(err)
	}
	// Restore Plate-aligned stock size after fixed jaw mount rotated the default stock.
	p.Setup.Stock.Size = Vec3{64.0, 76.5, 28.15}
	s = jawAction(t, p.Setup, "place-stock", "", "")
	plans, err := SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if err != nil || len(plans.Candidates) == 0 {
		t.Fatalf("SearchJaws 270° failed: %v %v", err, plans.Problems)
	}
	s.Vises[0].Jaws.Adjustable = plans.Candidates[0].Adjustable
	if !CheckContact(s).Valid {
		t.Fatalf("expected valid 270° contact, got %+v", CheckContact(s))
	}
	wantLo, wantHi := StockBox(s.Stock).Bounds()

	// Construct a legacy persisted setup with swapped Size + Yaw=270 and legacy PlacementKey.
	legacy := copySetup(s)
	legacy.Stock.Size = Vec3{76.5, 64.0, 28.15}
	legacy.Stock.Pose.Yaw = 270.0
	legacy.Stock.Holding.PlacementKey = placementKey(legacy, legacy.Vises[0])
	legacyLo, legacyHi := StockBox(legacy.Stock).Bounds()
	for i := 0; i < 3; i++ {
		closeTo(t, legacyLo[i], wantLo[i])
		closeTo(t, legacyHi[i], wantHi[i])
	}

	NormalizeStockOrientation(&legacy)
	RefreshDependencies(&legacy)
	closeTo(t, legacy.Stock.Pose.Yaw, 0)
	closeTo(t, legacy.Stock.Size[0], 64.0)
	closeTo(t, legacy.Stock.Size[1], 76.5)
	closeTo(t, legacy.Stock.Size[2], 28.15)
	gotLo, gotHi := StockBox(legacy.Stock).Bounds()
	for i := 0; i < 3; i++ {
		closeTo(t, gotLo[i], wantLo[i])
		closeTo(t, gotHi[i], wantHi[i])
	}
	if legacy.Stock.Holding.SeatState != "planned" {
		t.Fatalf("expected SeatState preserved across normalization, got %q", legacy.Stock.Holding.SeatState)
	}
	if !CheckContact(legacy).Valid {
		t.Fatalf("expected normalized legacy setup to pass CheckContact, got %+v", CheckContact(legacy))
	}

	// 180° normalizes to Yaw=0 without swapping X and Y.
	s180 := Default()
	s180.Stock.Size = Vec3{120, 80, 20}
	s180.Stock.Pose.Yaw = 180.0
	NormalizeStockOrientation(&s180)
	closeTo(t, s180.Stock.Pose.Yaw, 0)
	closeTo(t, s180.Stock.Size[0], 120)
	closeTo(t, s180.Stock.Size[1], 80)

	// Non-orthogonal 30° is left unchanged.
	s30 := Default()
	s30.Stock.Size = Vec3{120, 80, 20}
	s30.Stock.Pose.Yaw = 30.0
	NormalizeStockOrientation(&s30)
	closeTo(t, s30.Stock.Pose.Yaw, 30.0)
	closeTo(t, s30.Stock.Size[0], 120)
	closeTo(t, s30.Stock.Size[1], 80)
}
