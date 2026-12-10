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
