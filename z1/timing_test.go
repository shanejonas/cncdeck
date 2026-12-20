package z1

import (
	"math"
	"strings"
	"testing"
)

const header = `;@MKR|BEGIN
;@MKR|SCHEMA|v=1.0.0
;@MKR|MACHINE|id=Z1|name=Makera Z1
;@MKR|UNIT|value=mm
;@MKR|CAM|id=MakeraStudio|v=0.1.2.0
;@MKR|TIME|seconds=3.5
;@MKR|END
`

// Synthetic input for the offline interpreter. The initial rapid establishes
// a position. A 3-4-5 diagonal at 60 mm/min takes 5 seconds.
func TestCompare(t *testing.T) {
	program := header + "G90 G21\nG0 X0 Y0 Z1\nG1 X3 Y4 F60\nG0 Z4\nG1 Z2 F120\n"
	r, err := Compare([]byte(strings.ReplaceAll(program, "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if r.StudioSeconds != 3.5 || math.Abs(r.LinearSeconds-6) > 1e-9 || r.LinearMoves != 2 || len(r.Warnings) != 1 ||
		!strings.Contains(r.Warnings[0], "exceed") {
		t.Fatalf("unexpected check: %+v", r)
	}
}

func TestNoInventedTime(t *testing.T) {
	r, err := Compare([]byte(header + "G90 G21\nG1 X1 F60\n;@MKR|TIME|seconds=999\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r.LinearMoves != 0 || r.LinearSeconds != 0 || len(r.Warnings) == 0 || r.StudioSeconds != 3.5 {
		t.Fatal(r)
	}
}
func TestRejectsAmbiguousHeader(t *testing.T) {
	for _, test := range [][2]string{
		{";@MKR|BEGIN", "; later"}, {";@MKR|END", ""}, {"Z1", "other"}, {"mm", "inch"},
		{"v=1.0.0", "v=2.0.0"}, {"id=MakeraStudio", "id=other"},
		{"seconds=3.5", "seconds=0"}, {"seconds=3.5", "seconds=NaN"}, {"seconds=3.5", "seconds=Inf"},
		{"seconds=3.5", "seconds=3.5|seconds=10"},
		{";@MKR|END", ";@MKR|MACHINE|id=Z1\n;@MKR|END"},
	} {
		if _, err := Compare([]byte(strings.Replace(header, test[0], test[1], 1))); err == nil {
			t.Errorf("accepted change %q", test)
		}
	}
}
