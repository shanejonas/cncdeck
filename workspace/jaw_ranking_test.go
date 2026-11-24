package workspace

import (
	"math"
	"reflect"
	"testing"
)

func TestAlignedJawsRankBeforeLessMovementAtEveryOrientation(t *testing.T) {
	for _, test := range []struct {
		yaw    float64
		anchor string
	}{
		{0, "M6-X073-Y171"}, {90, "M6-X073-Y051"}, {180, "M6-X213-Y051"}, {270, "M6-X253-Y171"},
	} {
		s := Default()
		s.Stock.Size = Vec3{120, 60, 20}
		p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: test.anchor, Rotation: &test.yaw})
		if e != nil {
			t.Fatal(e)
		}
		s = jawAction(t, p.Setup, "place-stock", "", "")
		q := JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size}
		plans, e := SearchJaws(q)
		if e != nil || len(plans.Candidates) == 0 || *plans.Candidates[0].JawOffset != 0 {
			t.Fatal(test.yaw, e, plans.Problems)
		}
		offsetFound := false
		for _, c := range plans.Candidates {
			if math.Abs(*c.JawOffset) >= 20 {
				s.Vises[0].Jaws.Adjustable = c.Adjustable
				offsetFound = true
				break
			}
		}
		if !offsetFound {
			t.Fatal("test needs a valid offset mount", test.yaw)
		}
		q.Setup = s
		before := copySetup(s)
		plans, e = SearchJaws(q)
		if e != nil {
			t.Fatal(e)
		}
		best := plans.Candidates[0]
		if *best.JawOffset != 0 || best.Score <= 0 || best.FixedMoved || best.Fixed != s.Vises[0].Jaws.Fixed {
			t.Fatal("movement beat alignment", test.yaw, best)
		}
		// Global Y must match in side-by-side layouts; X in top-and-bottom layouts.
		coordinate := 0
		if test.yaw == 90 || test.yaw == 270 {
			coordinate = 1
		}
		closeTo(t, best.Adjustable.Pose.Position[coordinate], best.Fixed.Pose.Position[coordinate])
		unchangedOffset := false
		for _, c := range plans.Candidates {
			if c.Score == 0 && math.Abs(*c.JawOffset) >= 20 {
				unchangedOffset = true
			}
		}
		if !unchangedOffset {
			t.Fatal("offset alternative lost instead of ranked later")
		}
		if !reflect.DeepEqual(s, before) {
			t.Fatal("search changed installed setup")
		}
		q.Mode = "both"
		plans, e = SearchJaws(q)
		if e != nil || len(plans.Candidates) == 0 || *plans.Candidates[0].JawOffset != 0 || plans.Candidates[0].FixedMoved {
			t.Fatal("both-jaw planning lost aligned unchanged reference", test.yaw, e)
		}
	}
}

func TestReportedThirtyVersusFiftyEightMovement(t *testing.T) {
	s := Default()
	s.Stock.Size = Vec3{120, 100, 20}
	yaw, slot := 90.0, -8.653365
	p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X083-Y041", Rotation: &yaw})
	if e != nil {
		t.Fatal(e)
	}
	s = jawAction(t, p.Setup, "place-stock", "", "")
	p, e = PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "adjustable", Anchor: "M6-X273-Y091", Rotation: &yaw, SlotOffset: &slot})
	if e != nil {
		t.Fatal(e)
	}
	plans, e := SearchJaws(JawSearch{Setup: p.Setup, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if e != nil || len(plans.Candidates) == 0 {
		t.Fatal(e)
	}
	best := plans.Candidates[0]
	closeTo(t, *best.JawOffset, 0)
	closeTo(t, best.Score, math.Hypot(30, 50))
	found := false
	for _, c := range plans.Candidates {
		if math.Abs(c.Score-30) < .001 && math.Abs(*c.JawOffset-50) < .001 {
			found = true
		}
	}
	if !found {
		t.Fatal("reported shorter offset move was not reproduced")
	}
}

func TestSearchReportsWhenActualHolesPreventAlignment(t *testing.T) {
	s := Default()
	s.Stock.Size = Vec3{120, 60, 20}
	yaw := 270.0
	p, e := PreviewJaws(JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X233-Y171", Rotation: &yaw})
	if e != nil {
		t.Fatal(e)
	}
	s = jawAction(t, p.Setup, "place-stock", "", "")
	plans, e := SearchJaws(JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
	if e != nil || len(plans.Candidates) == 0 {
		t.Fatal(e, plans.Problems)
	}
	for _, c := range plans.Candidates {
		if c.JawOffset == nil || *c.JawOffset == 0 {
			t.Fatal("offset mount labeled aligned")
		}
	}
	found := false
	for _, w := range plans.Warnings {
		if w == "No aligned mount fits the checked geometry. These alternatives have a lateral offset." {
			found = true
		}
	}
	if !found {
		t.Fatal("missing alignment explanation")
	}
}
