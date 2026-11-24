package workspace

import (
	"math"
	"testing"
)

func closeTo(t *testing.T, a, b float64) {
	t.Helper()
	if math.Abs(a-b) > 1e-6 {
		t.Fatalf("got %.9f, want %.9f", a, b)
	}
}
func planFor(t *testing.T, s Setup, kind string) Plan {
	t.Helper()
	p, e := PlanMeasurement(s, PlanRequest{Revision: s.Revision, Kind: kind, Clearance: 10, Search: 8, Feed: 60})
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestPoseRoundTripAndCorners(t *testing.T) {
	p := Pose{Position: Vec3{-197, -144, -47.7}, Yaw: 37}
	v := Vec3{120, 80, 22}
	q := p.Inverse(p.Apply(v))
	for i := range v {
		closeTo(t, q[i], v[i])
	}
	b := Box{Pose: Pose{Yaw: 90}, Min: Vec3{0, 0, 0}, Max: Vec3{10, 20, 3}}
	min, max := b.Bounds()
	closeTo(t, min[0], -20)
	closeTo(t, max[1], 10)
}
func TestMeasurementsDoNotInventUnobservedDimensions(t *testing.T) {
	s := Default()
	for _, kind := range []string{"top", "corner", "rectangle"} {
		t.Run(kind, func(t *testing.T) {
			p := planFor(t, s, kind)
			if !p.SimulationAllowed {
				t.Fatal(p.Problems)
			}
			m, e := Simulate(p, SimulationRequest{Offset: Vec3{.6, -.4, .3}, SizeDelta: Vec3{.4, -.2, .1}})
			if e != nil || m.State != "completed" {
				t.Fatal(m, e)
			}
			closeTo(t, m.Observed["top_z_mm"].(float64), 63.6)
			if _, ok := m.Observed["height_mm"]; ok {
				t.Fatal("unknown support invented a thickness")
			}
			if kind == "rectangle" {
				closeTo(t, m.Observed["length_mm"].(float64), 120.4)
				closeTo(t, m.Observed["width_mm"].(float64), 79.8)
				xy := m.Observed["center_xy_mm"].([]float64)
				closeTo(t, xy[0], 153.6)
				closeTo(t, xy[1], 110.6)
			} else if _, ok := m.Observed["length_mm"]; ok {
				t.Fatal("single-face contacts invented a length")
			}
			if !m.Simulated || p.HardwareExecutable {
				t.Fatal("simulation lost its provenance")
			}
		})
	}
	s.Stock.SupportKnown = true
	p := planFor(t, s, "top")
	m, e := Simulate(p, SimulationRequest{SizeDelta: Vec3{0, 0, .5}})
	if e != nil {
		t.Fatal(e)
	}
	closeTo(t, m.Observed["height_mm"].(float64), 20.5)
}
func TestRotatedStockFitAndFaults(t *testing.T) {
	s := Default()
	s.Vises = nil
	s.Stock.Pose.Yaw = 27
	p := planFor(t, s, "rectangle")
	if !p.SimulationAllowed {
		t.Fatal(p.Problems)
	}
	m, e := Simulate(p, SimulationRequest{YawDelta: 1})
	if e != nil || m.State != "completed" {
		t.Fatal(m, e)
	}
	closeTo(t, m.Observed["yaw_degrees"].(float64), 28)
	closeTo(t, m.Observed["length_mm"].(float64), 120)
	closeTo(t, m.Observed["width_mm"].(float64), 80)
	for _, fault := range []string{"no-contact", "stuck", "disconnect"} {
		m, e := Simulate(p, SimulationRequest{Fault: fault})
		if e != nil || m.State != "failed" || m.PreviewStock != nil {
			t.Fatal(fault, m, e)
		}
	}
}
func TestClearanceIncludesProbeBodyAndFixtures(t *testing.T) {
	s := Default()
	s.Stock.Pose.Position[2] = 20 // Stock sides are obstructed by the nominal independent jaw bodies.
	p := planFor(t, s, "rectangle")
	if p.SimulationAllowed || len(p.Problems) == 0 {
		t.Fatal("search through vise was accepted")
	}
	if _, e := Simulate(p, SimulationRequest{}); e == nil {
		t.Fatal("blocked plan simulated")
	}
	s = Default()
	s.Probe.StemLength = 1
	s.Probe.BodyDiameter = 100
	p = planFor(t, s, "rectangle")
	if p.SimulationAllowed {
		t.Fatal("probe body collision ignored")
	}
}
func TestPreflightDistinguishesProgramAndMachineFrames(t *testing.T) {
	s := Default()
	s.WorkOrigin = Pose{Position: Vec3{100, 80, 90}, Yaw: 90}
	p, e := InspectProgram(s, []byte("G21 G90 G54\nG0 X0 Y0 Z10\nG1 X20 Y30 Z0 F100"))
	if e != nil || p.PlateBounds == nil {
		t.Fatal(p, e)
	}
	closeTo(t, p.PlateBounds.Min[0], 70)
	closeTo(t, p.PlateBounds.Max[1], 100)
	if p.HardwareExecutable {
		t.Fatal("preview granted motion")
	}
	p, e = InspectProgram(s, []byte("G21 G90 G54\nG53 G0 X0 Y0 Z0"))
	if e != nil || p.PlateBounds != nil || p.GeometryComplete {
		t.Fatal("G53 incorrectly mapped into plate coordinates", p, e)
	}
	s = Default()
	s.WorkOrigin = Pose{}
	p, e = InspectProgram(s, []byte("G21 G90 G54\nG0 X10 Y10 Z5\nG1 X20 Y20 Z10 F100"))
	if e != nil || len(p.PossibleOverlaps) == 0 {
		t.Fatal("plate overlap not reported", p, e)
	}
}
func TestRejectInvalidSetup(t *testing.T) {
	s := Default()
	s.Probe.Verified = true
	if s.Validate() == nil {
		t.Fatal("physical verification accepted")
	}
	s = Default()
	s.Stock.Size[0] = math.NaN()
	if s.Validate() == nil {
		t.Fatal("NaN accepted")
	}
	s = Default()
	s.Vises = append(s.Vises, s.Vises[0])
	if s.Validate() == nil {
		t.Fatal("duplicate vise accepted")
	}
}
