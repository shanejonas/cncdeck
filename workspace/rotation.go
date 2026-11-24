package workspace

import (
	"errors"
	"math"
)

func normalizedAngle(a float64) float64 {
	a = math.Mod(a, 360)
	if a < 0 {
		a += 360
	}
	return a
}

// moveJawAssembly carries the adjustable jaw and associated stock with a new
// fixed mount in the draft. It does not carry registration or clamping claims.
func moveJawAssembly(s *Setup, v *Vise, fixed JawMount) {
	from, to := v.Jaws.Fixed.Pose, fixed.Pose
	v.Jaws.Fixed = fixed
	if from == to {
		return
	}
	move := func(p Pose) Pose {
		return Pose{Position: to.Apply(from.Inverse(p.Position)), Yaw: normalizedAngle(p.Yaw + to.Yaw - from.Yaw)}
	}
	v.Jaws.Adjustable.Pose = move(v.Jaws.Adjustable.Pose)
	v.Jaws.Adjustable.MountRevision++
	v.Jaws.Adjustable.NeedsReposition = true
	if s.Stock.Holding.ViseID == v.ID || s.Stock.Holding.ViseID == "" {
		s.Stock.Pose = move(s.Stock.Pose)
		s.Stock.SupportZ += to.Position[2] - from.Position[2]
		s.Stock.Holding.SeatState = "needs-review"
		s.Stock.Holding.ClampState = "needs-review"
		s.Stock.Holding.PlacementKey = ""
		s.Stock.Holding.CheckKey = ""
		s.Stock.Holding.Notes = []string{"Relocated draft: reposition jaws and stock, indicate the fixed face again, then check seating and clamping."}
	}
}

// xyBounds is the rectangular footprint of one or more components in plate coordinates.
type xyBounds struct {
	min, max [2]float64
}

func (b *xyBounds) include(box Box) {
	lo, hi := box.Bounds()
	for i := range 2 {
		b.min[i] = min(b.min[i], lo[i])
		b.max[i] = max(b.max[i], hi[i])
	}
}

// RotateSetup preserves the jaw spacing and stock placement while bringing the
// center of the two jaw bodies and bases as close as possible to the plate center.
func RotateSetup(s Setup, id string, yaw float64) (Setup, error) {
	rotated := copySetup(s)
	v, err := findVise(&rotated, id)
	if err != nil {
		return s, err
	}
	if !finite(yaw) || math.Abs(yaw/90-math.Round(yaw/90)) > 1e-7 {
		return s, errors.New("setup rotation must use 90-degree increments")
	}

	fixed := v.Jaws.Fixed
	fixed.Pose.Yaw = normalizedAngle(yaw)
	fixed.MountRevision++
	moveJawAssembly(&rotated, v, fixed)

	jaws := xyBounds{min: [2]float64{math.Inf(1), math.Inf(1)}, max: [2]float64{math.Inf(-1), math.Inf(-1)}}
	for _, component := range MountedComponents(*v) {
		jaws.include(component)
	}
	assembly := jaws
	if !s.Stock.Removed && (s.Stock.Holding.ViseID == id || s.Stock.Holding.ViseID == "") {
		assembly.include(StockBox(rotated.Stock))
	}

	var target, shiftMin, shiftMax Vec3
	const epsilon = 1e-8 // millimeters, for roundoff at plate edges
	for i := range 2 {
		target[i] = (s.Plate.Size[i] - jaws.min[i] - jaws.max[i]) / 2
		shiftMin[i], shiftMax[i] = -assembly.min[i], s.Plate.Size[i]-assembly.max[i]
		if shiftMin[i] > shiftMax[i]+epsilon {
			return s, errors.New("the rotated jaws and stock do not fit within the fixture plate")
		}
	}

	// Derive each draft from the saved input so the rotation and translation
	// count as a single placement change.
	place := func(shift Vec3) Setup {
		next := copySetup(s)
		pair, _ := findVise(&next, id)
		mount := fixed
		mount.Pose.Position = add(mount.Pose.Position, shift)
		if mount.Mounted {
			mount.NeedsReposition = true
		}
		moveJawAssembly(&next, pair, mount)
		bindJaws(&next)
		RefreshDependencies(&next)
		return next
	}

	var result Setup
	if !fixed.Mounted && !v.Jaws.Adjustable.Mounted {
		// Offset stock can limit how closely the jaws can be centered.
		shift := target
		for i := range 2 {
			shift[i] = max(shiftMin[i], min(shiftMax[i], target[i]))
		}
		result = place(shift)
	} else {
		kind, anchor := "fixed", fixed
		if !fixed.Mounted {
			kind, anchor = "adjustable", v.Jaws.Adjustable
		}
		catalog := Fixtures()
		best := math.Inf(1)
		for _, hole := range catalog.Holes {
			mount, err := mountedJaw(catalog, s.Plate, kind, hole.ID, anchor.Pose.Yaw, anchor.SlotOffset)
			if err != nil {
				return s, err
			}
			shift := sub(mount.Pose.Position, anchor.Pose.Position)
			if shift[0] < shiftMin[0]-epsilon || shift[0] > shiftMax[0]+epsilon ||
				shift[1] < shiftMin[1]-epsilon || shift[1] > shiftMax[1]+epsilon {
				continue
			}
			distance := math.Hypot(shift[0]-target[0], shift[1]-target[1])
			if distance >= best-epsilon {
				continue
			}
			next := place(shift)
			valid := true
			for _, status := range JawStatuses(next) {
				if status.Mounted && !status.Valid {
					valid = false
					break
				}
			}
			if valid {
				best, result = distance, next
			}
		}
		if math.IsInf(best, 1) {
			return s, errors.New("no mounting arrangement fits this rotation; change the stock dimensions or use Plan both jaws")
		}
	}
	if err = CheckPhysicalLock(s, result, false); err != nil {
		return s, err
	}
	return result, nil
}
