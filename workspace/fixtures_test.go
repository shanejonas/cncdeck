package workspace

import (
	"math"
	"strings"
	"testing"
)

func TestSMWNominalHoleCatalog(t *testing.T) {
	c := Fixtures()
	if len(c.Holes) != 281 {
		t.Fatal(len(c.Holes))
	}
	if c.PlateSource.SHA256 != "9448b912e058de43393bc18d8e6a522a7f52fc23689038ec575fef0245a1aa37" {
		t.Fatal("wrong vendor revision")
	}
	if _, ok := holeByID(c, "M6-X013-Y011"); ok {
		t.Fatal("filled a hole removed for a mounting feature")
	}
	h, ok := holeByID(c, "M6-X153-Y111")
	if !ok || h.Position != (Vec3{153, 111, 0}) {
		t.Fatal(h)
	}
	if c.FixedBolts[1][0]-c.FixedBolts[0][0] != 120 || c.FixedPins[0][1]-c.FixedBolts[0][1] != 20 {
		t.Fatal("fixed mounting dimensions")
	}
	if math.Abs(c.SlotEnds[1][1]-c.SlotEnds[0][1]-20) > 1e-6 {
		t.Fatal("slot center travel")
	}
}
func TestJawBindingAndOccupancy(t *testing.T) {
	s := mountedPair(t)
	s.Vises[0].Jaws.Fixed.Bolts[0] = "M6-X153-Y111"
	if s.Validate() == nil {
		t.Fatal("forged fixed binding accepted")
	}
	s = mountedPair(t)
	v := s.Vises[0]
	v.ID = "vise-2"
	s.Vises = append(s.Vises, v)
	if s.Validate() == nil {
		t.Fatal("shared mounting holes accepted")
	}
	found := false
	for _, r := range JawStatuses(s) {
		for _, p := range r.Problems {
			found = found || strings.Contains(p, "overlap") || strings.Contains(p, "shared")
		}
	}
	if !found {
		t.Fatal("missing occupancy explanation")
	}
}
func TestCoupledEndpointRequiresMigration(t *testing.T) {
	if _, e := PreviewFixture(FixtureRequest{Setup: Default(), ViseID: "vise-1", Anchor: "M6-X073-Y171"}); e == nil {
		t.Fatal("obsolete coupled movement accepted")
	}
}
