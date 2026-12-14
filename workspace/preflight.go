package workspace

import (
	"cncdeck/gcode"
	"errors"
)

type Extents struct {
	Min Vec3 `json:"min"`
	Max Vec3 `json:"max"`
}
type Preflight struct {
	Dependencies       string        `json:"setup_dependency_key"`
	Holding            StockHolding  `json:"stock_holding"`
	Revision           int           `json:"revision"`
	SHA256             string        `json:"sha256"`
	Frame              string        `json:"frame"`
	HardwareExecutable bool          `json:"hardware_executable"`
	GeometryComplete   bool          `json:"geometry_complete"`
	PlateBounds        *Extents      `json:"plate_bounds,omitempty"`
	PossibleOverlaps   []string      `json:"possible_fixture_overlaps"`
	Issues             []gcode.Issue `json:"program_issues"`
	Warnings           []string      `json:"warnings"`
	MoveClearance      MoveClearance `json:"move_clearance"`
}

func InspectProgram(s Setup, program []byte) (Preflight, error) {
	return InspectProgramWithClearance(s, program, ClearanceOptions{})
}
func InspectProgramWithClearance(s Setup, program []byte, options ClearanceOptions) (Preflight, error) {
	p := Preflight{Dependencies: StockKey(s), Holding: s.Stock.Holding, Revision: s.Revision, Frame: "plate/mm", PossibleOverlaps: []string{}, Warnings: []string{"Setup preview only; no physical clearance or machine travel approval.", "Only the planned G54 work frame is mapped. Live G92/TLO and other work offsets are not assumed.", "Whole-program extents can over-report fixture overlaps. See move_clearance for supported individual G0/G1/G2/G3 checks and their limitations."}}
	if e := options.validate(); e != nil {
		return p, e
	}
	if e := s.Validate(); e != nil {
		return p, e
	}
	if s.Stock.Holding.SeatState != "planned" || (s.Stock.Holding.ClampState != "simulated" && s.Stock.Holding.ClampState != "operator-reported") {
		p.Warnings = append(p.Warnings, "Stock seating/clamping is not verified; review the explicit holding state and its dependencies.")
	}
	if len(program) == 0 {
		return p, errors.New("enter a program first")
	}
	zero := 0.0
	inspection := gcode.Setup{IncludeMoves: true, MaxMoves: 500000, AllowMultiTool: true, TLO: &zero, G92: []float64{0, 0, 0}, WorkOffsets: map[string][]float64{"G54": {0, 0, 0}}}
	if options.InitialPosition != nil {
		inspection.MachinePosition = options.InitialPosition[:]
	}
	r, e := gcode.Inspect(program, inspection)
	if e != nil {
		return p, e
	}
	p.SHA256 = r.SHA256
	p.Issues = r.Issues
	p.GeometryComplete = r.GeometryComplete
	p.MoveClearance = inspectMoves(s, r, options)
	if r.UsesMachineCoordinates {
		p.GeometryComplete = false
		p.Warnings = append(p.Warnings, "G53 machine-coordinate moves cannot be placed in this unregistered setup.")
		return p, nil
	}
	for _, wcs := range r.CoordinateSystems {
		if wcs != "G54" {
			p.GeometryComplete = false
			p.Warnings = append(p.Warnings, "Only G54 is mapped; program uses "+wcs)
			return p, nil
		}
	}
	work := r.WorkBounds["G54"]
	box := Box{Pose: s.WorkOrigin}
	for i, axis := range []string{"X", "Y", "Z"} {
		v, ok := work[axis]
		if !ok {
			p.GeometryComplete = false
			p.Warnings = append(p.Warnings, "Program does not establish all XYZ extents.")
			return p, nil
		}
		box.Min[i], box.Max[i] = v.Min, v.Max
	}
	min, max := box.Bounds()
	p.PlateBounds = &Extents{min, max}
	for _, o := range Obstacles(s) {
		a, b := o.Bounds()
		hit := true
		for i := range min {
			if max[i] < a[i] || min[i] > b[i] {
				hit = false
			}
		}
		if hit {
			p.PossibleOverlaps = append(p.PossibleOverlaps, o.Name)
		}
	}
	if min[0] < 0 || min[1] < 0 || max[0] > s.Plate.Size[0] || max[1] > s.Plate.Size[1] {
		p.Warnings = append(p.Warnings, "Program extents extend outside the nominal fixture plate. Plate size is not machine travel.")
	}
	if !p.GeometryComplete {
		p.Warnings = append(p.Warnings, "Geometry is incomplete; displayed extents may omit motions.")
	}
	return p, nil
}
