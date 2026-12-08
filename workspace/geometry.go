package workspace

import "math"

// Box is an obstacle in its own XY-rotated coordinate frame. These deliberately
// simple shapes remain independent of decorative CAD meshes.
type Box struct {
	Name string `json:"name"`
	Pose Pose   `json:"pose"`
	Min  Vec3   `json:"min"`
	Max  Vec3   `json:"max"`
}

func Obstacles(s Setup) []Box {
	out := []Box{{Name: "fixture plate", Min: Vec3{}, Max: s.Plate.Size}}
	for _, v := range s.Vises {
		if v.Jaws != nil {
			out = append(out, MountedComponents(v)...)
			continue
		}
		for _, side := range []float64{-1, 1} {
			y := side * (v.Opening/2 + v.BaseDepth/2)
			out = append(out, Box{Name: v.ID + " jaw/base", Pose: v.Pose, Min: Vec3{-v.Width / 2, y - v.BaseDepth/2, 0}, Max: Vec3{v.Width / 2, y + v.BaseDepth/2, v.SupportHeight + v.JawHeight}})
		}
	}
	for _, f := range s.Fixtures {
		out = append(out, FixtureBox(f))
	}
	return out
}
func StockBox(s Stock) Box {
	return Box{Name: "stock", Pose: s.Pose, Min: Vec3{-s.Size[0] / 2, -s.Size[1] / 2, 0}, Max: Vec3{s.Size[0] / 2, s.Size[1] / 2, s.Size[2]}}
}
func add(a, b Vec3) Vec3         { return Vec3{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }
func sub(a, b Vec3) Vec3         { return Vec3{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func mul(a Vec3, t float64) Vec3 { return Vec3{a[0] * t, a[1] * t, a[2] * t} }
func dot(a, b Vec3) float64      { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func norm(a Vec3) float64        { return math.Sqrt(dot(a, a)) }

// SegmentBox returns the first intersection of a segment with a box expanded
// by a sphere radius. Corner contacts are approximate; our routines touch the
// middle of flat faces, never corners.
func SegmentBox(a, b Vec3, box Box, radius float64) (Vec3, bool) {
	a, b = box.Pose.Inverse(a), box.Pose.Inverse(b)
	delta := sub(b, a)
	lo, hi := 0.0, 1.0
	for i := 0; i < 3; i++ {
		min, max := box.Min[i]-radius, box.Max[i]+radius
		if math.Abs(delta[i]) < 1e-10 {
			if a[i] < min || a[i] > max {
				return Vec3{}, false
			}
			continue
		}
		u, v := (min-a[i])/delta[i], (max-a[i])/delta[i]
		if u > v {
			u, v = v, u
		}
		lo = math.Max(lo, u)
		hi = math.Min(hi, v)
		if lo > hi {
			return Vec3{}, false
		}
	}
	return box.Pose.Apply(add(a, mul(delta, lo))), true
}
func sweptHits(a, b Vec3, obstacle Box, radius, zmin, zmax float64) bool {
	// Transform the assembly's vertical extent into the expanded obstacle.
	obstacle.Min[0] -= radius
	obstacle.Min[1] -= radius
	obstacle.Max[0] += radius
	obstacle.Max[1] += radius
	obstacle.Min[2] -= zmax
	obstacle.Max[2] -= zmin
	_, ok := SegmentBox(a, b, obstacle, 0)
	return ok
}
func EnvelopeHits(a, b Vec3, obstacle Box, p ProbeProfile, margin float64) bool {
	r := p.TipDiameter / 2
	return sweptHits(a, b, obstacle, r+margin, -r-margin, r+margin) || sweptHits(a, b, obstacle, p.StemDiameter/2+margin, 0, p.StemLength+margin) || sweptHits(a, b, obstacle, p.BodyDiameter/2+margin, p.StemLength-margin, p.StemLength+p.BodyLength+margin)
}
func (b Box) Bounds() (Vec3, Vec3) {
	min, max := Vec3{math.Inf(1), math.Inf(1), math.Inf(1)}, Vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
	for _, x := range []float64{b.Min[0], b.Max[0]} {
		for _, y := range []float64{b.Min[1], b.Max[1]} {
			for _, z := range []float64{b.Min[2], b.Max[2]} {
				v := b.Pose.Apply(Vec3{x, y, z})
				for i := range v {
					min[i] = math.Min(min[i], v[i])
					max[i] = math.Max(max[i], v[i])
				}
			}
		}
	}
	return min, max
}
