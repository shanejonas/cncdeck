package gcode

import "testing"

func TestSingleToolProgram(t *testing.T) {
	for _, tc := range []struct {
		program string
		want    string
	}{
		{"(M6 T4)\nT3 M6\nG0 Z10\nM5\nM30\n%", "(M6 T4)\nT3\nG0 Z10\nM5\nM30\n%"},
		{"G21 G90 G54\nG0 Z10\nM30", "G21 G90 G54\nG0 Z10\nM30"},
		{"M6 T3 G0 Z10", ""},
		{"M6", ""},
		{"S1200 M3 M5", ""},
		{"M30\nG91\nG0 Z-100", ""},
	} {
		out, err := SingleToolProgram([]byte(tc.program))
		if tc.want == "" {
			if err == nil {
				t.Errorf("expected rejection of %q", tc.program)
			}
		} else if err != nil || string(out) != tc.want {
			t.Errorf("%q: got %q (%v), want %q", tc.program, out, err, tc.want)
		}
	}
}
