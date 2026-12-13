package simulator

import (
	"fmt"
	"math"
	"strings"
)

// ProbeTargets defines geometric surfaces in machine coordinates for G38.2 and
// G38.3 probing simulation. Side contacts trigger when the probe ball center
// reaches BallRadius away from each vertical surface; top and floor Z contacts
// trigger directly at the Z coordinate because probe TLO calibrates the tip.
type ProbeTargets struct {
	BallRadius    float64
	SurfaceZ      *float64
	SurfaceSlopeX float64
	SurfaceSlopeY float64
	SurfaceRef    [2]float64
	Box           *ProbeBox
	Bore          *ProbeBore
	Pocket        *ProbePocket
}

// ProbeBox defines an external rectangular workpiece (corner, boss, or web).
type ProbeBox struct {
	Min [2]float64
	Max [2]float64
	Top float64
}

// ProbeBore defines an internal circular bore.
type ProbeBore struct {
	Center  [2]float64
	Radius  float64
	TopZ    float64
	BottomZ *float64
}

// ProbePocket defines an internal rectangular or slot pocket.
type ProbePocket struct {
	Min  [2]float64
	Max  [2]float64
	TopZ float64
}

func (p *peer) targetProbe(cmd string, targets ProbeTargets) {
	var code string
	var axis byte
	var travel float64
	if _, err := fmt.Sscanf(cmd, "%s %c%f", &code, &axis, &travel); err != nil || travel == 0 {
		p.text("error: invalid probe command\n")
		return
	}
	i := strings.IndexByte("XYZ", axis)
	if i < 0 {
		p.text("error: invalid probe axis\n")
		return
	}
	p.s.mu.Lock()
	start := p.s.position
	end := start
	end[i] += travel

	r := targets.BallRadius
	hit := false
	bestT := 2.0
	consider := func(at float64) {
		t := (at - start[i]) / travel
		if t >= 0 && t <= 1 && t < bestT {
			bestT = t
			hit = true
		}
	}

	if targets.SurfaceZ != nil && i == 2 && travel < 0 {
		z := *targets.SurfaceZ + targets.SurfaceSlopeX*(start[0]-targets.SurfaceRef[0]) + targets.SurfaceSlopeY*(start[1]-targets.SurfaceRef[1])
		consider(z)
	}

	if b := targets.Box; b != nil {
		if i == 2 && travel < 0 {
			if start[0] > b.Min[0]-r && start[0] < b.Max[0]+r && start[1] > b.Min[1]-r && start[1] < b.Max[1]+r {
				cx := (b.Min[0] + b.Max[0]) / 2
				cy := (b.Min[1] + b.Max[1]) / 2
				z := b.Top + targets.SurfaceSlopeX*(start[0]-cx) + targets.SurfaceSlopeY*(start[1]-cy)
				consider(z)
			}
		} else if (i == 0 || i == 1) && start[2] < b.Top {
			if start[1-i] > b.Min[1-i]-r && start[1-i] < b.Max[1-i]+r {
				if travel > 0 {
					consider(b.Min[i] - r)
				} else {
					consider(b.Max[i] + r)
				}
			}
		}
	}

	if bore := targets.Bore; bore != nil {
		re := bore.Radius - r
		if re > 0 {
			dx := start[0] - bore.Center[0]
			dy := start[1] - bore.Center[1]
			insideBore := dx*dx+dy*dy <= re*re+1e-6
			if i == 2 && travel < 0 && bore.BottomZ != nil && insideBore {
				consider(*bore.BottomZ)
			} else if (i == 0 || i == 1) && start[2] < bore.TopZ && insideBore {
				other := start[1-i] - bore.Center[1-i]
				if math.Abs(other) < re {
					halfChord := math.Sqrt(re*re - other*other)
					consider(bore.Center[i] + math.Copysign(halfChord, travel))
				}
			}
		}
	}

	if pk := targets.Pocket; pk != nil {
		if (i == 0 || i == 1) && start[2] < pk.TopZ {
			otherOK := pk.Max[1-i] <= pk.Min[1-i] || (start[1-i] > pk.Min[1-i]+r && start[1-i] < pk.Max[1-i]-r)
			if otherOK {
				if travel < 0 {
					consider(pk.Min[i] + r)
				} else {
					consider(pk.Max[i] - r)
				}
			}
		}
	}

	if hit {
		end[i] = start[i] + bestT*travel
	}
	p.s.position = end
	p.s.mu.Unlock()
	p.text(fmt.Sprintf("[PRB:%.3f,%.3f,%.3f:%d]\n", end[0], end[1], end[2], boolInt(hit)))
}

// workpieceProbe evaluates G38.2/G38.3 probing against a VirtualWorkpiece with
// skewed rectangular stock, saw-cut slope + ripple, vise step Z, and multiple
// bores and pockets.
func (p *peer) workpieceProbe(cmd string, wp VirtualWorkpiece) {
	var code string
	var axis byte
	var travel float64
	if _, err := fmt.Sscanf(cmd, "%s %c%f", &code, &axis, &travel); err != nil || travel == 0 {
		p.text("error: invalid probe command\n")
		return
	}
	i := strings.IndexByte("XYZ", axis)
	if i < 0 {
		p.text("error: invalid probe axis\n")
		return
	}

	p.s.mu.Lock()
	start := p.s.position
	end := start
	end[i] += travel

	r := wp.BallRadius
	hit := false
	bestT := 2.0
	considerT := func(t float64) {
		if t >= 0 && t <= 1 && t < bestT {
			bestT = t
			hit = true
		}
	}
	considerAt := func(at float64) {
		considerT((at - start[i]) / travel)
	}

	// Transform machine XY to local skewed box coordinates around box center.
	var boxCenter [2]float64
	cosSkew, sinSkew := 1.0, 0.0
	if wp.Box != nil {
		boxCenter = [2]float64{(wp.Box.Min[0] + wp.Box.Max[0]) / 2, (wp.Box.Min[1] + wp.Box.Max[1]) / 2}
		if wp.SkewDeg != 0 {
			rad := wp.SkewDeg * math.Pi / 180.0
			cosSkew, sinSkew = math.Cos(rad), math.Sin(rad)
		}
	}
	toLocalXY := func(mx, my float64) (float64, float64) {
		dx, dy := mx-boxCenter[0], my-boxCenter[1]
		return cosSkew*dx + sinSkew*dy, -sinSkew*dx + cosSkew*dy
	}

	insideBoxXY := false
	if b := wp.Box; b != nil {
		halfW := (b.Max[0] - b.Min[0]) / 2
		halfH := (b.Max[1] - b.Min[1]) / 2
		lx, ly := toLocalXY(start[0], start[1])
		insideBoxXY = lx > -halfW-r && lx < halfW+r && ly > -halfH-r && ly < halfH+r

		if i == 2 && travel < 0 && insideBoxXY {
			ripple := 0.0
			if wp.SawCutRippleMM != 0 {
				ripple = wp.SawCutRippleMM * math.Sin(lx*0.65) * math.Cos(ly*0.45)
			}
			z := b.Top + wp.SawCutSlopeX*lx + wp.SawCutSlopeY*ly + ripple
			considerAt(z)
		} else if (i == 0 || i == 1) && start[2] < b.Top {
			// Ray-vs-AABB intersection in local skewed box coordinates.
			p0x, p0y := toLocalXY(start[0], start[1])
			p1x, p1y := toLocalXY(end[0], end[1])
			dx, dy := p1x-p0x, p1y-p0y
			minX, maxX := -halfW-r, halfW+r
			minY, maxY := -halfH-r, halfH+r
			tMin, tMax := 0.0, 1.0
			valid := true

			clipAxis := func(o, d, lo, hi float64) bool {
				if math.Abs(d) < 1e-12 {
					return o >= lo && o <= hi
				}
				t1 := (lo - o) / d
				t2 := (hi - o) / d
				if t1 > t2 {
					t1, t2 = t2, t1
				}
				if t1 > tMin {
					tMin = t1
				}
				if t2 < tMax {
					tMax = t2
				}
				return tMin <= tMax
			}
			if !clipAxis(p0x, dx, minX, maxX) || !clipAxis(p0y, dy, minY, maxY) {
				valid = false
			}
			if valid && tMin >= 0 && tMin <= 1 {
				// Only count entering from outside the expanded box.
				if !(p0x > minX && p0x < maxX && p0y > minY && p0y < maxY) {
					considerT(tMin)
				}
			}
		}
	}

	// Vise step Z surface (probing downward outside the stock footprint, or below stock).
	if wp.ViseStepZ != nil && i == 2 && travel < 0 && !insideBoxXY {
		considerAt(*wp.ViseStepZ)
	}

	// Multiple circular bores.
	for _, bore := range wp.Bores {
		re := bore.Radius - r
		if re <= 0 {
			continue
		}
		dx := start[0] - bore.Center[0]
		dy := start[1] - bore.Center[1]
		insideBore := dx*dx+dy*dy <= re*re+1e-6
		if i == 2 && travel < 0 && bore.BottomZ != nil && insideBore {
			considerAt(*bore.BottomZ)
		} else if (i == 0 || i == 1) && start[2] < bore.TopZ && insideBore {
			other := start[1-i] - bore.Center[1-i]
			if math.Abs(other) < re {
				halfChord := math.Sqrt(re*re - other*other)
				considerAt(bore.Center[i] + math.Copysign(halfChord, travel))
			}
		}
	}

	// Multiple rectangular pockets.
	for _, pk := range wp.Pockets {
		if (i == 0 || i == 1) && start[2] < pk.TopZ {
			otherOK := pk.Max[1-i] <= pk.Min[1-i] || (start[1-i] > pk.Min[1-i]+r && start[1-i] < pk.Max[1-i]-r)
			if otherOK {
				if travel < 0 {
					considerAt(pk.Min[i] + r)
				} else {
					considerAt(pk.Max[i] - r)
				}
			}
		}
	}

	if hit {
		end[i] = start[i] + bestT*travel
	}
	p.s.position = end
	p.s.mu.Unlock()
	p.text(fmt.Sprintf("[PRB:%.3f,%.3f,%.3f:%d]\n", end[0], end[1], end[2], boolInt(hit)))
}
