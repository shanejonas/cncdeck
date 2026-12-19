package workspace

import (
	"cncdeck/gcode"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
)

const (
	defaultDexelResolutionMM     = 0.5
	minDexelResolutionMM         = 0.15
	maxDexelResolutionMM         = 2.0
	maxDexelCells                = 120000
	maxMoveCutStats              = 5000
	maxPhysicsWarnings           = 2000
	maxPhysicsWarningsPerCode    = 250
	maxDexelSnapshots            = 100
	rapidStockMarginMM           = 0.05
	rapidSkimFloorClearanceMM    = 0.15
	rapidSkimLateralClearanceMM  = 0.15
	rapidSkimWallHeightMM        = 0.25
	rapidSkimMinXYMM             = 1.0
	defaultCADToleranceMM        = 0.05
	assumedRapidFeedMMMin        = 2000.0
	throughCutEpsilonMM          = 1e-6
	dexelCutEpsilonMM            = 1e-4 // 0.1 um; exceeds float32 rounding so already-cut Z levels do not re-cut
	dexelDepthEpsilonMM          = 1e-3 // 1 um tolerance on float32 axial depth limit comparisons
	cornerSpikeMinDepthMM        = 0.25
	cornerSpikeMinPowerW         = 25.0
	defaultToolStickoutMM        = 20.0
	defaultFallbackChipLoadMM    = 0.02
	carbideYoungsModulusMPa      = 600000.0 // 600 GPa in N/mm^2
	hssYoungsModulusMPa          = 210000.0 // 210 GPa in N/mm^2
	radialToTangentialForceRatio = 0.45
	fluteCoreDiameterRatio       = 0.8
	engagementSectorCount        = 16
	cornerEngagementSpikeDeg     = 110.0
	fullSlotEngagementDeg        = 165.0
	lowEngagementBaselineDeg     = 90.0
	maxDeflectionWarningMM       = 0.04
	maxSpindlePowerWarningW      = 180.0
	carveraAirMaxSpindleRPM      = 13000.0
	maxThreadmillRadialStepMM    = 0.13
)

// CutTool describes cutter geometry used for material removal and engagement physics.
type CutTool struct {
	Number         int     `json:"number"`
	Kind           string  `json:"kind"` // "endmill", "ballnose", "chamfer", "vbit", "drill", "facemill", "threadmill"
	DiameterMM     float64 `json:"diameter_mm"`
	FluteLengthMM  float64 `json:"flute_length_mm,omitempty"`
	StickoutMM     float64 `json:"stickout_mm,omitempty"`
	Flutes         int     `json:"flutes,omitempty"`
	CornerRadiusMM float64 `json:"corner_radius_mm,omitempty"`
	TipAngleDeg    float64 `json:"tip_angle_deg,omitempty"`   // default 90° for chamfer/vbit, 118° for drill
	ToolMaterial   string  `json:"tool_material,omitempty"` // "carbide" (default, E=600 GPa) or "hss" (E=210 GPa)
}

// MaterialLimits defines conservative Carvera Air (200 W spindle) cutting limits and Kienzle energy parameters for a material.
type MaterialLimits struct {
	Name            string  `json:"name"`
	MaxDepthMM      float64 `json:"max_depth_mm"`
	MaxChipLoadMM   float64 `json:"max_chip_load_mm"`
	MaxMRRMM3PerSec float64 `json:"max_mrr_mm3_per_sec"`
	MaxPlungeMMMin  float64 `json:"max_plunge_mm_min"`
	Kc11MPa         float64 `json:"kc11_mpa"`
	Mc              float64 `json:"mc"`
}

var carveraAirMaterialLimits = map[string]MaterialLimits{
	"aluminum_6061": {
		Name:            "aluminum_6061",
		MaxDepthMM:      1.5,
		MaxChipLoadMM:   0.05,
		MaxMRRMM3PerSec: 40.0,
		MaxPlungeMMMin:  150.0,
		Kc11MPa:         700.0,
		Mc:              0.25,
	},
	"aluminum_7075": {
		Name:            "aluminum_7075",
		MaxDepthMM:      1.2,
		MaxChipLoadMM:   0.045,
		MaxMRRMM3PerSec: 32.0,
		MaxPlungeMMMin:  120.0,
		Kc11MPa:         850.0,
		Mc:              0.25,
	},
	"brass": {
		Name:            "brass",
		MaxDepthMM:      1.2,
		MaxChipLoadMM:   0.04,
		MaxMRRMM3PerSec: 30.0,
		MaxPlungeMMMin:  120.0,
		Kc11MPa:         750.0,
		Mc:              0.25,
	},
	"delrin": {
		Name:            "delrin",
		MaxDepthMM:      4.0,
		MaxChipLoadMM:   0.12,
		MaxMRRMM3PerSec: 160.0,
		MaxPlungeMMMin:  400.0,
		Kc11MPa:         220.0,
		Mc:              0.20,
	},
	"acrylic": {
		Name:            "acrylic",
		MaxDepthMM:      3.0,
		MaxChipLoadMM:   0.10,
		MaxMRRMM3PerSec: 120.0,
		MaxPlungeMMMin:  300.0,
		Kc11MPa:         260.0,
		Mc:              0.20,
	},
	"fr4": {
		Name:            "fr4",
		MaxDepthMM:      1.5,
		MaxChipLoadMM:   0.04,
		MaxMRRMM3PerSec: 35.0,
		MaxPlungeMMMin:  150.0,
		Kc11MPa:         450.0,
		Mc:              0.22,
	},
	"hardwood": {
		Name:            "hardwood",
		MaxDepthMM:      5.0,
		MaxChipLoadMM:   0.15,
		MaxMRRMM3PerSec: 200.0,
		MaxPlungeMMMin:  450.0,
		Kc11MPa:         140.0,
		Mc:              0.20,
	},
}

// CutSimOptions configures 2.5D dexel material removal simulation.
type CutSimOptions struct {
	ResolutionMM float64              `json:"resolution_mm,omitempty"`
	Material     string               `json:"material,omitempty"`
	DefaultTool  CutTool              `json:"default_tool,omitempty"`
	Tools        map[int]CutTool      `json:"tools,omitempty"`
	Calibrations []CuttingCalibration `json:"calibrations,omitempty"`
	MaxSnapshots int                  `json:"max_snapshots,omitempty"`
	TargetPart   *Mesh                `json:"target_part,omitempty"`
	TargetPose   *Pose                `json:"target_pose,omitempty"`
	ToleranceMM  float64              `json:"tolerance_mm,omitempty"`
	// AllMoveStats keeps every move in MoveStats without capping at maxMoveCutStats.
	// Used internally by feed optimization so large 3D programs are optimized end-to-end.
	AllMoveStats bool `json:"-"`
	// InitialGrid optionally seeds the dexel height field from a prior simulation grid.
	InitialGrid *DexelGrid `json:"-"`
	// PriorPrograms optionally pre-carves earlier operations into the stock grid before simulating program.
	PriorPrograms [][]byte `json:"-"`
}

// DexelGrid stores a 2.5D height field over the stock footprint in stock-local coordinates.
// Heights are indexed row-major as iy*NX + ix, covering [-StockSize[0]/2, +StockSize[0]/2]
// along X and [-StockSize[1]/2, +StockSize[1]/2] along Y, from floor 0 to StockSize[2].
type DexelGrid struct {
	NX        int       `json:"nx"`
	NY        int       `json:"ny"`
	StockSize Vec3      `json:"stock_size_mm"`
	StockPose Pose      `json:"stock_pose"`
	DX        float64   `json:"dx_mm"`
	DY        float64   `json:"dy_mm"`
	Heights   []float32 `json:"heights_mm"`
}

// CellCenterLocal returns the stock-local XY center of cell (ix, iy).
func (g DexelGrid) CellCenterLocal(ix, iy int) (float64, float64) {
	cx := -g.StockSize[0]/2 + (float64(ix)+0.5)*g.DX
	cy := -g.StockSize[1]/2 + (float64(iy)+0.5)*g.DY
	return cx, cy
}

// CellCenterPlate returns the plate-frame coordinates for cell (ix, iy) at stock-local height z.
func (g DexelGrid) CellCenterPlate(ix, iy int, z float64) Vec3 {
	cx, cy := g.CellCenterLocal(ix, iy)
	return g.StockPose.Apply(Vec3{cx, cy, z})
}

// MoveCutStat summarizes material removal and cutting engagement for one cutting move.
type MoveCutStat struct {
	Line               int     `json:"line"`
	Motion             string  `json:"motion"`
	Tool               int     `json:"tool,omitempty"`
	StartPlate         Vec3    `json:"start_plate_mm"`
	EndPlate           Vec3    `json:"end_plate_mm"`
	FeedMMMin          float64 `json:"feed_mm_min,omitempty"`
	SpindleRPM         float64 `json:"spindle_rpm,omitempty"`
	PathLengthMM       float64 `json:"path_length_mm"`
	DurationSec        float64 `json:"duration_sec"`
	RemovedVolumeMM3   float64 `json:"removed_volume_mm3"`
	MaxDepthMM         float64 `json:"max_depth_mm"`
	EstimatedWidthMM   float64 `json:"estimated_width_mm"`
	MRRMM3PerSec       float64 `json:"mrr_mm3_per_sec"`
	ChipLoadMM         float64 `json:"chip_load_mm,omitempty"`
	EngagementAngleDeg float64 `json:"engagement_angle_deg"`
	CuttingForceN      float64 `json:"cutting_force_n"`
	SpindlePowerW      float64 `json:"spindle_power_w"`
	DeflectionMM       float64 `json:"deflection_mm"`
}

// PhysicsWarning reports a rapid interference, through-cut, or Carvera Air engagement limit exceedance.
type PhysicsWarning struct {
	Line        int     `json:"line"`
	Code        string  `json:"code"`
	Severity    string  `json:"severity"` // "error" or "warning"
	Message     string  `json:"message"`
	Metric      float64 `json:"metric"`
	Limit       float64 `json:"limit"`
	Coordinates Vec3    `json:"coordinates_plate_mm"`
}

// DexelSnapshot captures an intermediate height grid for playback scrubbing.
type DexelSnapshot struct {
	MoveIndex        int       `json:"move_index"`
	Line             int       `json:"line"`
	Tool             int       `json:"tool,omitempty"`
	ToolPlate        *Vec3     `json:"tool_plate_mm,omitempty"`
	ElapsedSeconds   float64   `json:"elapsed_seconds"`
	RemovedVolumeMM3 float64   `json:"removed_volume_mm3"`
	Heights          []float32 `json:"heights_mm"`
}

// CutSimResult holds the final dexel height field, cutting metrics, physics warnings, and optional CAD diff.
type CutSimResult struct {
	SHA256             string           `json:"sha256"`
	Material           string           `json:"material"`
	ResolutionMM       float64          `json:"resolution_mm"`
	InitialVolumeMM3   float64          `json:"initial_volume_mm3"`
	RemovedVolumeMM3   float64          `json:"removed_volume_mm3"`
	RemovedPercent     float64          `json:"removed_percent"`
	PeakMRRMM3PerSec   float64          `json:"peak_mrr_mm3_per_sec"`
	PeakDepthMM        float64          `json:"peak_depth_mm"`
	PeakChipLoadMM     float64          `json:"peak_chip_load_mm"`
	PeakEngagementDeg  float64          `json:"peak_engagement_deg"`
	PeakForceN         float64          `json:"peak_force_n"`
	PeakPowerW         float64          `json:"peak_power_w"`
	PeakDeflectionMM   float64          `json:"peak_deflection_mm"`
	EstimatedSeconds   float64          `json:"estimated_seconds"`
	Grid               DexelGrid        `json:"grid"`
	MoveStats          []MoveCutStat    `json:"move_stats"`
	MoveStatsTruncated bool             `json:"move_stats_truncated,omitempty"`
	Warnings           []PhysicsWarning `json:"warnings"`
	WarningCounts      map[string]int   `json:"warning_counts,omitempty"`
	WarningsTruncated   bool                      `json:"warnings_truncated,omitempty"`
	Snapshots           []DexelSnapshot           `json:"snapshots,omitempty"`
	CADDiff             *CADDiffResult            `json:"cad_diff,omitempty"`
	AppliedCalibrations []ResolvedToolCalibration `json:"applied_calibrations,omitempty"`
}

func defaultFallbackTool() CutTool {
	return CutTool{
		Number:        1,
		Kind:          "endmill",
		DiameterMM:    3.175,
		FluteLengthMM: 12.0,
		StickoutMM:    defaultToolStickoutMM,
		Flutes:        2,
		ToolMaterial:  "carbide",
	}
}

func normalizeCutTool(t CutTool, allowZeroDefault bool) (CutTool, error) {
	if allowZeroDefault && t == (CutTool{}) {
		return defaultFallbackTool(), nil
	}
	if t.Kind == "" {
		t.Kind = "endmill"
	} else {
		t.Kind = strings.ToLower(strings.TrimSpace(t.Kind))
	}
	switch t.Kind {
	case "endmill", "ballnose", "chamfer", "vbit", "drill", "facemill", "threadmill":
	default:
		return CutTool{}, fmt.Errorf("unsupported tool kind %q", t.Kind)
	}
	if t.ToolMaterial == "" {
		t.ToolMaterial = "carbide"
	} else {
		t.ToolMaterial = strings.ToLower(strings.TrimSpace(t.ToolMaterial))
	}
	switch t.ToolMaterial {
	case "carbide", "hss":
	default:
		return CutTool{}, fmt.Errorf("unsupported tool material %q (supported: carbide, hss)", t.ToolMaterial)
	}
	if t.DiameterMM == 0 && allowZeroDefault {
		t.DiameterMM = 3.175
	}
	if !finite(t.DiameterMM) || t.DiameterMM <= 0 || t.DiameterMM > 500 {
		return CutTool{}, errors.New("tool diameter must be positive and at most 500 mm")
	}
	if !finite(t.FluteLengthMM) || t.FluteLengthMM < 0 || t.FluteLengthMM > 500 {
		return CutTool{}, errors.New("tool flute length must be non-negative and at most 500 mm")
	}
	if !finite(t.StickoutMM) || t.StickoutMM < 0 || t.StickoutMM > 500 {
		return CutTool{}, errors.New("tool stickout must be non-negative and at most 500 mm")
	}
	if t.Flutes < 0 || t.Flutes > 32 {
		return CutTool{}, errors.New("tool flutes must be between 0 and 32")
	}
	if !finite(t.CornerRadiusMM) || t.CornerRadiusMM < 0 || t.CornerRadiusMM > t.DiameterMM/2+1e-9 {
		return CutTool{}, errors.New("tool corner radius must be between 0 and diameter/2")
	}
	if t.TipAngleDeg == 0 {
		switch t.Kind {
		case "chamfer", "vbit":
			t.TipAngleDeg = 90.0
		case "drill":
			t.TipAngleDeg = 118.0
		}
	} else if !finite(t.TipAngleDeg) || t.TipAngleDeg <= 0 || t.TipAngleDeg >= 180 {
		return CutTool{}, errors.New("tool tip angle must be strictly between 0 and 180 degrees")
	}
	return t, nil
}

func toolYoungsModulusMPa(tool CutTool) float64 {
	if tool.ToolMaterial == "hss" {
		return hssYoungsModulusMPa
	}
	return carbideYoungsModulusMPa
}

func effectiveToolStickoutMM(tool CutTool) float64 {
	if tool.StickoutMM > 0 {
		return tool.StickoutMM
	}
	if tool.FluteLengthMM > defaultToolStickoutMM {
		return tool.FluteLengthMM
	}
	return defaultToolStickoutMM
}

// binCellEngagementSectors maps a freshly cut cell's lateral span [w - latHalf, w + latHalf]
// on the leading half of the cutter circle (radius R) into 16 angular sectors across [-pi/2, +pi/2].
func binCellEngagementSectors(w, latHalf, radius, r2 float64) uint16 {
	wLo := w - latHalf
	if w-2.0*latHalf < -radius || wLo < -radius {
		wLo = -radius
	}
	wHi := w + latHalf
	if w+2.0*latHalf > radius || wHi > radius {
		wHi = radius
	}
	if wLo > wHi {
		return 0
	}
	uLo := math.Sqrt(math.Max(0, r2-wLo*wLo))
	uHi := math.Sqrt(math.Max(0, r2-wHi*wHi))
	aLo := math.Atan2(wLo, uLo)
	aHi := math.Atan2(wHi, uHi)

	const sectorRad = math.Pi / float64(engagementSectorCount)
	iLo := int(math.Ceil((aLo+math.Pi*0.5)/sectorRad - 0.5))
	iHi := int(math.Floor((aHi+math.Pi*0.5)/sectorRad - 0.5))
	if iLo > iHi {
		aMid := 0.5 * (aLo + aHi)
		s := int(math.Floor((aMid + math.Pi*0.5) / sectorRad))
		if s < 0 {
			s = 0
		} else if s >= engagementSectorCount {
			s = engagementSectorCount - 1
		}
		return uint16(1) << s
	}
	if iLo < 0 {
		iLo = 0
	}
	if iHi >= engagementSectorCount {
		iHi = engagementSectorCount - 1
	}
	if iLo > iHi {
		return 0
	}
	return uint16(((uint32(1) << (iHi - iLo + 1)) - 1) << iLo)
}

// computeStepPhysics evaluates Kienzle tangential cutting force (N), spindle cutting power (W),
// and cantilever cutter deflection (mm) for a single cutting step.
func computeStepPhysics(engDeg, depthMM, feedMMMin, rpm float64, tool CutTool, mat MaterialLimits) (forceN, powerW, deflectionMM float64) {
	if engDeg <= 0 || depthMM <= 0 || tool.DiameterMM <= 0 {
		return 0, 0, 0
	}
	engRad := engDeg * math.Pi / 180.0
	aeRatio := 0.5 * (1.0 - math.Cos(engRad))
	if aeRatio <= 0 {
		return 0, 0, 0
	}
	if aeRatio > 1.0 {
		aeRatio = 1.0
	}

	fz := defaultFallbackChipLoadMM
	if feedMMMin > 0 && rpm > 0 && tool.Flutes > 0 {
		fz = feedMMMin / (rpm * float64(tool.Flutes))
	}
	hm := fz * math.Sqrt(aeRatio)
	if hm <= 0 {
		return 0, 0, 0
	}

	// Kienzle tangential force: Fc = kc1.1 * ap * hm^(1 - mc) [N].
	forceN = mat.Kc11MPa * depthMM * math.Pow(hm, 1.0-mat.Mc)

	// Required spindle cutting power: P = Fc * vc [W], with vc = pi * D * RPM / 60000 [m/s].
	if rpm > 0 {
		vcMS := math.Pi * tool.DiameterMM * rpm / 60000.0
		powerW = forceN * vcMS
	}

	// Cantilever beam deflection: delta = Fr * L^3 / (3 * E * I) [mm],
	// where Fr = 0.45 * Fc, I = pi * (0.8 * D)^4 / 64, and E is in N/mm^2 (MPa).
	fr := radialToTangentialForceRatio * forceN
	stickout := effectiveToolStickoutMM(tool)
	coreDia := fluteCoreDiameterRatio * tool.DiameterMM
	inertia := math.Pi * coreDia * coreDia * coreDia * coreDia / 64.0
	modulus := toolYoungsModulusMPa(tool)
	denom := 3.0 * modulus * inertia
	if denom > 0 {
		deflectionMM = (fr * stickout * stickout * stickout) / denom
	}
	return forceN, powerW, deflectionMM
}

var materialAliases = map[string]string{
	"6061":                "aluminum_6061",
	"6061-t6":             "aluminum_6061",
	"6061_t6":             "aluminum_6061",
	"al6061":              "aluminum_6061",
	"aluminum":            "aluminum_6061",
	"aluminium":           "aluminum_6061",
	"aluminum 6061":       "aluminum_6061",
	"aluminum 6061-t6":    "aluminum_6061",
	"aluminium_6061":      "aluminum_6061",
	"aluminium 6061":      "aluminum_6061",
	"aluminium 6061-t6":   "aluminum_6061",
	"7075":                "aluminum_7075",
	"7075-t6":             "aluminum_7075",
	"7075_t6":             "aluminum_7075",
	"al7075":              "aluminum_7075",
	"aluminum 7075":       "aluminum_7075",
	"aluminium_7075":      "aluminum_7075",
	"pom":                 "delrin",
	"acetal":              "delrin",
	"plastics_pom":        "delrin",
	"pmma":                "acrylic",
	"fr-4":                "fr4",
	"pcb":                 "fr4",
	"wood":                "hardwood",
	"softwood":            "hardwood",
	"mdf":                 "hardwood",
	"plywood":             "hardwood",
}

func resolveMaterial(name string) (MaterialLimits, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = "aluminum_6061"
	}
	if canonical, ok := materialAliases[key]; ok {
		key = canonical
	}
	lim, ok := carveraAirMaterialLimits[key]
	if !ok {
		return MaterialLimits{}, fmt.Errorf("unsupported material %q (supported: aluminum_6061, aluminum_7075, brass, delrin, acrylic, fr4, hardwood)", name)
	}
	return lim, nil
}

// toolBottomZ computes the cutter bottom Z height at radial distance d from the tool centerline.
func toolBottomZ(kind string, radialDist, tipZ float64, tool CutTool) float64 {
	r := tool.DiameterMM * 0.5
	switch kind {
	case "ballnose":
		rem := r*r - radialDist*radialDist
		if rem < 0 {
			rem = 0
		}
		return tipZ + r - math.Sqrt(rem)
	case "chamfer", "vbit", "drill":
		tipAngle := tool.TipAngleDeg
		if tipAngle <= 0 {
			if kind == "drill" {
				tipAngle = 118.0
			} else {
				tipAngle = 90.0
			}
		}
		halfRad := (tipAngle * 0.5) * math.Pi / 180.0
		return tipZ + radialDist/math.Tan(halfRad)
	default: // "endmill", "facemill", "threadmill"
		if tool.CornerRadiusMM > 0 {
			rc := math.Min(tool.CornerRadiusMM, r)
			flatR := r - rc
			if radialDist > flatR {
				dr := radialDist - flatR
				rem := rc*rc - dr*dr
				if rem < 0 {
					rem = 0
				}
				return tipZ + rc - math.Sqrt(rem)
			}
		}
		return tipZ
	}
}

func buildDexelGrid(stock Stock, requestedResMM float64) (DexelGrid, float64, error) {
	if stock.Removed {
		return DexelGrid{}, 0, errors.New("cannot simulate material removal when stock is removed")
	}
	if !validVec(stock.Size, true) || !validPose(stock.Pose) {
		return DexelGrid{}, 0, errors.New("invalid stock dimensions or pose")
	}
	res := requestedResMM
	if res == 0 {
		res = defaultDexelResolutionMM
	}
	if !finite(res) || res < minDexelResolutionMM || res > maxDexelResolutionMM {
		return DexelGrid{}, 0, fmt.Errorf("resolution_mm must be between %.2f and %.2f mm", minDexelResolutionMM, maxDexelResolutionMM)
	}

	sx, sy, sz := stock.Size[0], stock.Size[1], stock.Size[2]
	nx := int(math.Ceil(sx / res))
	ny := int(math.Ceil(sy / res))
	if nx < 1 {
		nx = 1
	}
	if ny < 1 {
		ny = 1
	}
	if nx*ny > maxDexelCells {
		res = math.Sqrt((sx * sy) / float64(maxDexelCells))
		nx = int(math.Ceil(sx / res))
		ny = int(math.Ceil(sy / res))
		for nx*ny > maxDexelCells {
			res *= 1.02
			nx = int(math.Ceil(sx / res))
			ny = int(math.Ceil(sy / res))
		}
	}
	if nx < 1 {
		nx = 1
	}
	if ny < 1 {
		ny = 1
	}
	dx := sx / float64(nx)
	dy := sy / float64(ny)
	heights := make([]float32, nx*ny)
	initH := float32(sz)
	for i := range heights {
		heights[i] = initH
	}
	return DexelGrid{
		NX:        nx,
		NY:        ny,
		StockSize: stock.Size,
		StockPose: stock.Pose,
		DX:        dx,
		DY:        dy,
		Heights:   heights,
	}, res, nil
}

// SimulateCut runs a pure-Go 2.5D dexel material removal simulation over setup.Stock,
// evaluates per-move cutting engagement against Carvera Air material limits, and
// optionally compares the finished dexel surface against a target CAD mesh.
func SimulateCut(setup Setup, program []byte, opts CutSimOptions) (CutSimResult, error) {
	NormalizeStockOrientation(&setup)
	if !validPose(setup.WorkOrigin) {
		return CutSimResult{}, errors.New("invalid work origin pose")
	}
	matLimits, err := resolveMaterial(opts.Material)
	if err != nil {
		return CutSimResult{}, err
	}
	defaultTool, err := normalizeCutTool(opts.DefaultTool, true)
	if err != nil {
		return CutSimResult{}, fmt.Errorf("default tool: %w", err)
	}
	tools := make(map[int]CutTool, len(opts.Tools))
	for num, t := range opts.Tools {
		if num < 0 {
			return CutSimResult{}, errors.New("tool number must be non-negative")
		}
		normTool, err := normalizeCutTool(t, false)
		if err != nil {
			return CutSimResult{}, fmt.Errorf("tool T%d: %w", num, err)
		}
		if normTool.Number == 0 {
			normTool.Number = num
		}
		tools[num] = normTool
	}
	if opts.MaxSnapshots < 0 {
		return CutSimResult{}, errors.New("max_snapshots must be non-negative")
	}
	maxSnapshots := opts.MaxSnapshots
	if maxSnapshots > maxDexelSnapshots {
		maxSnapshots = maxDexelSnapshots
	}
	tolMM := opts.ToleranceMM
	if tolMM == 0 {
		tolMM = defaultCADToleranceMM
	}
	if !finite(tolMM) || tolMM < 0 {
		return CutSimResult{}, errors.New("tolerance_mm must be finite and non-negative")
	}
	if opts.TargetPose != nil && !validPose(*opts.TargetPose) {
		return CutSimResult{}, errors.New("invalid target_pose")
	}

	grid, actualRes, err := buildDexelGrid(setup.Stock, opts.ResolutionMM)
	if err != nil {
		return CutSimResult{}, err
	}
	if opts.InitialGrid != nil && opts.InitialGrid.NX == grid.NX && opts.InitialGrid.NY == grid.NY && len(opts.InitialGrid.Heights) == len(grid.Heights) {
		copy(grid.Heights, opts.InitialGrid.Heights)
	}
	if len(opts.PriorPrograms) > 0 {
		preOpts := opts
		preOpts.ResolutionMM = actualRes
		preOpts.MaxSnapshots = 0
		preOpts.TargetPart = nil
		preOpts.AllMoveStats = false
		preOpts.PriorPrograms = nil
		for _, priorProg := range opts.PriorPrograms {
			if len(priorProg) == 0 {
				continue
			}
			curGrid := grid
			curGrid.Heights = append([]float32(nil), grid.Heights...)
			preOpts.InitialGrid = &curGrid
			preRes, preErr := SimulateCut(setup, priorProg, preOpts)
			if preErr != nil {
				return CutSimResult{}, fmt.Errorf("prior program pre-carve: %w", preErr)
			}
			if len(preRes.Grid.Heights) == len(grid.Heights) {
				copy(grid.Heights, preRes.Grid.Heights)
			}
		}
	}

	zero := 0.0
	report, err := gcode.Inspect(program, gcode.Setup{
		CoordinateSystem: "G54",
		IncludeMoves:     true,
		MaxMoves:         500000,
		AllowMultiTool:   true,
		TLO:              &zero,
		G92:              []float64{0, 0, 0},
		WorkOffsets: map[string][]float64{
			"G54": {0, 0, 0},
			"G55": {0, 0, 0},
			"G56": {0, 0, 0},
			"G57": {0, 0, 0},
			"G58": {0, 0, 0},
			"G59": {0, 0, 0},
		},
	})
	if err != nil {
		return CutSimResult{}, err
	}

	nx, ny := grid.NX, grid.NY
	dx, dy := grid.DX, grid.DY
	sx, sy, sz := grid.StockSize[0], grid.StockSize[1], grid.StockSize[2]
	halfSX, halfSY := sx*0.5, sy*0.5
	invDX, invDY := 1.0/dx, 1.0/dy
	cellArea := dx * dy
	maxStep := math.Min(dx, dy) * 0.5
	heights := grid.Heights

	// Per-move cell depth tracking without per-move heap allocations.
	moveStamp := make([]uint32, nx*ny)
	cellBefore := make([]float32, nx*ny)
	var moveSeq uint32

	type engWindowEntry struct {
		dist  float64
		mask  uint16
		depth float64
	}
	engWin := make([]engWindowEntry, 0, 64)
	engWindowDist := 1.25 * math.Max(dx, dy)
	cellHalfMax := 0.5 * math.Max(dx, dy)

	// Count total simulated cutting moves up front for even snapshot spacing.
	totalCutMoves := 0
	if maxSnapshots > 0 {
		for _, m := range report.Moves {
			if isSimulatableMove(m) && m.Motion != "G0" {
				totalCutMoves++
			}
		}
	}
	snapshotInterval := 0
	if maxSnapshots > 0 && totalCutMoves > 0 {
		snapshotInterval = int(math.Ceil(float64(totalCutMoves) / float64(maxSnapshots)))
		if snapshotInterval < 1 {
			snapshotInterval = 1
		}
	}

	res := CutSimResult{
		SHA256:           report.SHA256,
		Material:         matLimits.Name,
		ResolutionMM:     actualRes,
		InitialVolumeMM3: sx * sy * sz,
		EstimatedSeconds: report.EstimatedSeconds,
		MoveStats:        []MoveCutStat{},
		Warnings:         []PhysicsWarning{},
	}

	warningCounts := map[string]int{}
	keptByCode := map[string]int{}
	addWarning := func(w PhysicsWarning) {
		warningCounts[w.Code]++
		if keptByCode[w.Code] < maxPhysicsWarningsPerCode && len(res.Warnings) < maxPhysicsWarnings {
			keptByCode[w.Code]++
			res.Warnings = append(res.Warnings, w)
		} else {
			res.WarningsTruncated = true
		}
	}

	var totalRemovedVol float64
	var elapsedSec float64
	cutMoveCount := 0
	lastSnapshotCutMove := -1
	hasLowEngagementPass := false
	lastToolNum := -1
	var lastCutTool int
	var lastCutPlate *Vec3

	// Resolve empirical cutting calibrations once per physical tool signature.
	toolCalCache := make(map[string]ResolvedToolCalibration)
	toolCalMatched := make(map[string]bool)
	appliedCalSeen := make(map[string]bool)
	resolveSimCal := func(t CutTool) (MaterialLimits, ResolvedToolCalibration, bool) {
		if len(opts.Calibrations) == 0 {
			return matLimits, ResolvedToolCalibration{}, false
		}
		sig := ToolSignature(t)
		cal, cached := toolCalCache[sig]
		matched := toolCalMatched[sig]
		if !cached {
			cal, matched = ResolveToolCalibration(matLimits.Name, t, opts.Calibrations)
			toolCalCache[sig] = cal
			toolCalMatched[sig] = matched
		}
		if !matched {
			return matLimits, ResolvedToolCalibration{}, false
		}
		if !appliedCalSeen[cal.CalibrationID] {
			appliedCalSeen[cal.CalibrationID] = true
			res.AppliedCalibrations = append(res.AppliedCalibrations, cal)
		}
		eff := matLimits
		if cal.Kc11Scale > 0 {
			eff.Kc11MPa *= cal.Kc11Scale
		}
		return eff, cal, true
	}

	var helixActive bool
	var helixCenterX, helixCenterY, helixStartZ float64
	var helixWarned bool

	type threadHoleState struct {
		committedMaxOrbit float64
		activePassOrbit   float64
		activePassWarned  bool
	}
	threadHoles := make(map[[2]int]*threadHoleState)
	var prevThreadCenterX, prevThreadCenterY, prevThreadRadius float64
	var prevThreadValid bool
	rpmLimitWarned := make(map[[2]int]bool)

	for moveIdx, m := range report.Moves {
		if !isSimulatableMove(m) {
			helixActive = false
			helixWarned = false
			continue
		}

		startG54 := Vec3{*m.Start[0], *m.Start[1], *m.Start[2]}
		endG54 := Vec3{*m.End[0], *m.End[1], *m.End[2]}
		startPlate := setup.WorkOrigin.Apply(startG54)
		endPlate := setup.WorkOrigin.Apply(endG54)

		var stockPts []Vec3
		var pathLen, xyLen float64
		if m.Arc != nil {
			g54Pts := sampleArcG54(startG54, endG54, m.Arc)
			stockPts = make([]Vec3, len(g54Pts))
			for i, pt := range g54Pts {
				stockPts[i] = setup.Stock.Pose.Inverse(setup.WorkOrigin.Apply(pt))
			}
			wAxis := 2
			switch m.Arc.Plane {
			case "G18":
				wAxis = 1
			case "G19":
				wAxis = 0
			}
			dw := endG54[wAxis] - startG54[wAxis]
			arcLen := m.Arc.Radius * m.Arc.Sweep
			pathLen = math.Hypot(arcLen, dw)
			if m.Arc.Plane == "G18" || m.Arc.Plane == "G19" {
				for i := 0; i < len(stockPts)-1; i++ {
					xyLen += math.Hypot(stockPts[i+1][0]-stockPts[i][0], stockPts[i+1][1]-stockPts[i][1])
				}
			} else {
				xyLen = arcLen
			}
		} else {
			a := setup.Stock.Pose.Inverse(startPlate)
			b := setup.Stock.Pose.Inverse(endPlate)
			stockPts = []Vec3{a, b}
			d := sub(b, a)
			xyLen = math.Hypot(d[0], d[1])
			pathLen = norm(d)
		}

		tool := defaultTool
		toolNum := tool.Number
		if m.Tool != nil {
			toolNum = *m.Tool
			if mapped, ok := tools[*m.Tool]; ok {
				tool = mapped
			}
		}
		if lastToolNum >= 0 && toolNum != lastToolNum {
			hasLowEngagementPass = false
		}
		lastToolNum = toolNum
		stepMatLimits, stepCal, hasStepCal := resolveSimCal(tool)

		var moveDurSec float64
		if pathLen > 0 {
			if m.Motion == "G0" {
				moveDurSec = (pathLen / assumedRapidFeedMMMin) * 60.0
			} else if m.Feed != nil && *m.Feed > 0 {
				moveDurSec = (pathLen / *m.Feed) * 60.0
			}
		}
		elapsedSec += moveDurSec

		radius := tool.DiameterMM * 0.5
		r2 := radius * radius
		isFlat := (tool.Kind == "endmill" || tool.Kind == "facemill" || tool.Kind == "threadmill") && tool.CornerRadiusMM == 0

		if m.Motion == "G0" {
			hasLowEngagementPass = false
			var worstInterference float64
			var worstStockPt Vec3
			hitRapid := false
			checkSkim := xyLen > rapidSkimMinXYMM
			var worstSkimClearance float64
			var worstSkimPt Vec3
			var worstSkimKind string
			hitSkim := false
			lateralMargin := math.Max(rapidSkimLateralClearanceMM, 0.55*math.Max(dx, dy))
			rWall := radius + lateralMargin
			rWall2 := rWall * rWall
			searchRadius := radius
			if checkSkim {
				searchRadius = rWall
			}

			for s := 0; s < len(stockPts)-1; s++ {
				a, b := stockPts[s], stockPts[s+1]
				// Tool tip well above stock top throughout segment cannot hit or skim stock.
				if a[2] > sz+rapidSkimFloorClearanceMM && b[2] > sz+rapidSkimFloorClearanceMM {
					continue
				}
				ca, cb, ok := clipSegmentXY(a, b, -halfSX-searchRadius, halfSX+searchRadius, -halfSY-searchRadius, halfSY+searchRadius)
				if !ok {
					continue
				}
				a, b = ca, cb
				segXY := math.Hypot(b[0]-a[0], b[1]-a[1])
				steps := 1
				if segXY > 0 {
					steps = int(math.Ceil(segXY / maxStep))
					if steps < 1 {
						steps = 1
					}
					if steps > 100000 {
						steps = 100000
					}
				}
				movingUp := b[2] > a[2]+0.1
				for k := 0; k <= steps; k++ {
					t := float64(k) / float64(steps)
					px := a[0] + (b[0]-a[0])*t
					py := a[1] + (b[1]-a[1])*t
					pz := a[2] + (b[2]-a[2])*t
					if pz > sz+rapidSkimFloorClearanceMM {
						continue
					}
					ixMin, ixMax, iyMin, iyMax := footprintBounds(px, py, searchRadius, halfSX, halfSY, invDX, invDY, nx, ny)
					if ixMin > ixMax || iyMin > iyMax {
						continue
					}
					allowSkimSample := checkSkim && !(k == 0 && movingUp)
					for iy := iyMin; iy <= iyMax; iy++ {
						cy := -halfSY + (float64(iy)+0.5)*dy
						dyc := cy - py
						dy2 := dyc * dyc
						rowOff := iy * nx
						for ix := ixMin; ix <= ixMax; ix++ {
							cx := -halfSX + (float64(ix)+0.5)*dx
							dxc := cx - px
							d2 := dxc*dxc + dy2
							if d2 > rWall2 {
								continue
							}
							h := float64(heights[rowOff+ix])
							if d2 <= r2 {
								toolZ := pz
								if !isFlat {
									toolZ = toolBottomZ(tool.Kind, math.Sqrt(d2), pz, tool)
								}
								if h > toolZ+rapidStockMarginMM {
									interference := h - toolZ
									if !hitRapid || interference > worstInterference {
										hitRapid = true
										worstInterference = interference
										worstStockPt = Vec3{cx, cy, toolZ}
									}
								} else if allowSkimSample && h >= toolZ-rapidSkimFloorClearanceMM {
									clearance := toolZ - h
									if clearance < 0 {
										clearance = 0
									}
									if !hitSkim || clearance < worstSkimClearance {
										hitSkim = true
										worstSkimClearance = clearance
										worstSkimPt = Vec3{cx, cy, toolZ}
										worstSkimKind = "floor"
									}
								}
							} else if allowSkimSample && h > pz+rapidSkimWallHeightMM {
								// Lateral wall skim: a vertical step/wall rises above the cutter tip
								// within lateral clearance of the cutter edge during a horizontal rapid.
								gap := math.Sqrt(d2) - radius
								if gap < 0 {
									gap = 0
								}
								if !hitSkim || gap < worstSkimClearance {
									hitSkim = true
									worstSkimClearance = gap
									worstSkimPt = Vec3{cx, cy, pz}
									worstSkimKind = "wall"
								}
							}
						}
					}
				}
			}
			if hitRapid {
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "rapid_into_uncut_stock",
					Severity:    "error",
					Message:     fmt.Sprintf("Line %d (G0): rapid move enters uncut stock by %.3f mm", m.Line, worstInterference),
					Metric:      worstInterference,
					Limit:       rapidStockMarginMM,
					Coordinates: setup.Stock.Pose.Apply(worstStockPt),
				})
			} else if hitSkim {
				skimMsg := fmt.Sprintf("Line %d (G0): horizontal rapid skims cut floor with %.3f mm Z clearance (retract Z before rapid)", m.Line, worstSkimClearance)
				skimLimit := rapidSkimFloorClearanceMM
				if worstSkimKind == "wall" {
					skimMsg = fmt.Sprintf("Line %d (G0): horizontal rapid skims adjacent step wall with %.3f mm lateral clearance (retract above wall or step clear)", m.Line, worstSkimClearance)
					skimLimit = rapidSkimLateralClearanceMM
				}
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "rapid_skims_stock",
					Severity:    "warning",
					Message:     skimMsg,
					Metric:      worstSkimClearance,
					Limit:       skimLimit,
					Coordinates: setup.Stock.Pose.Apply(worstSkimPt),
				})
			}
			if m.Motion == "G0" {
				if stockPts[len(stockPts)-1][2]-stockPts[0][2] > 0.5 || xyLen > tool.DiameterMM {
					helixActive = false
					helixWarned = false
				}
			}
			continue
		}

		var feedVal float64
		if m.Feed != nil {
			feedVal = *m.Feed
		}
		var rpmVal float64
		if m.SpindleRPM != nil {
			rpmVal = *m.SpindleRPM
		}
		if rpmVal > carveraAirMaxSpindleRPM+1.0 {
			rk := [2]int{toolNum, int(math.Round(rpmVal))}
			if !rpmLimitWarned[rk] {
				rpmLimitWarned[rk] = true
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "spindle_rpm_exceeds_limit",
					Severity:    "warning",
					Message:     fmt.Sprintf("Line %d (%s): commanded S%.0f exceeds Carvera Air %.0f RPM firmware ceiling and will be clamped (risking unintended chatter resonance)", m.Line, m.Motion, rpmVal, carveraAirMaxSpindleRPM),
					Metric:      rpmVal,
					Limit:       carveraAirMaxSpindleRPM,
					Coordinates: endPlate,
				})
			}
		}
		if tool.Kind == "threadmill" {
			if m.Arc != nil && m.Arc.Plane == "G17" && m.Arc.Radius > 0.02 {
				zMin := math.Min(stockPts[0][2], stockPts[len(stockPts)-1][2])
				dzAbs := math.Abs(stockPts[len(stockPts)-1][2] - stockPts[0][2])
				if zMin < sz-0.05 && dzAbs < 0.01 {
					addWarning(PhysicsWarning{
						Line:        m.Line,
						Code:        "threadmill_flat_leadin",
						Severity:    "warning",
						Message:     fmt.Sprintf("Line %d (%s): flat threadmill arc inside stock with zero Z pitch (use helical Z-ramped lead-in/out to avoid slamming the V-tooth into the wall)", m.Line, m.Motion),
						Metric:      dzAbs,
						Limit:       0.01,
						Coordinates: endPlate,
					})
					prevThreadValid = false
				} else if zMin < sz-0.05 && dzAbs > 0.05 && m.Arc.Sweep >= math.Pi-0.05 {
					pitchEst := dzAbs * (2.0 * math.Pi / m.Arc.Sweep)
					if pitchEst >= 0.35 && pitchEst <= 3.0 {
						cx, cy := m.Arc.Center[0], m.Arc.Center[1]
						if prevThreadValid && math.Hypot(cx-prevThreadCenterX, cy-prevThreadCenterY) < 0.02 && math.Abs(m.Arc.Radius-prevThreadRadius) < 0.01 {
							key := [2]int{int(math.Round(cx * 2)), int(math.Round(cy * 2))}
							st, ok := threadHoles[key]
							if !ok {
								st = &threadHoleState{committedMaxOrbit: tool.DiameterMM * 0.025}
								threadHoles[key] = st
							}
							if m.Arc.Radius > st.activePassOrbit+0.015 {
								if st.activePassOrbit > st.committedMaxOrbit {
									st.committedMaxOrbit = st.activePassOrbit
								}
								st.activePassOrbit = m.Arc.Radius
								st.activePassWarned = false
							}
							radialStep := st.activePassOrbit - st.committedMaxOrbit
							if matLimits.Kc11MPa >= 600 && !st.activePassWarned && radialStep > maxThreadmillRadialStepMM {
								st.activePassWarned = true
								addWarning(PhysicsWarning{
									Line:        m.Line,
									Code:        "threadmill_excessive_radial_step",
									Severity:    "warning",
									Message:     fmt.Sprintf("Line %d (%s): threadmill radial stepover %.3f mm exceeds safe %s limit %.2f mm (split into 5+ progressive passes <= 0.09 mm/pass with orbit-scaled feed)", m.Line, m.Motion, radialStep, matLimits.Name, maxThreadmillRadialStepMM),
									Metric:      radialStep,
									Limit:       maxThreadmillRadialStepMM,
									Coordinates: endPlate,
								})
							}
						}
						prevThreadCenterX, prevThreadCenterY, prevThreadRadius, prevThreadValid = cx, cy, m.Arc.Radius, true
					} else {
						prevThreadValid = false
					}
				} else {
					prevThreadValid = false
				}
			} else {
				prevThreadValid = false
			}
		} else {
			prevThreadValid = false
		}

		// Cutting move: G1, G2, or G3.
		moveSeq++
		var moveRemovedVol float64
		var maxDepth float64
		var maxDepthPt Vec3
		var throughCutDepth float64
		var throughCutPt Vec3
		hitThroughCut := false

		engWin = engWin[:0]
		winHead := 0
		moveXYTraveled := 0.0
		firstCutXY := -1.0
		var moveMaxEngDeg float64
		var moveMaxEngPt Vec3
		var moveMaxForceN float64
		var moveMaxPowerW float64
		var moveMaxPowerPt Vec3
		var moveMaxDeflectionMM float64
		var moveMaxDeflectionPt Vec3
		hasLowEngWithinMove := false
		spikedWithinMove := false

		for s := 0; s < len(stockPts)-1; s++ {
			a, b := stockPts[s], stockPts[s+1]
			segXY := math.Hypot(b[0]-a[0], b[1]-a[1])
			if a[2] >= sz && b[2] >= sz {
				moveXYTraveled += segXY
				continue
			}
			ca, cb, ok := clipSegmentXY(a, b, -halfSX-radius, halfSX+radius, -halfSY-radius, halfSY+radius)
			if !ok {
				moveXYTraveled += segXY
				continue
			}
			preClipDist := math.Hypot(ca[0]-a[0], ca[1]-a[1])
			postClipDist := math.Hypot(b[0]-cb[0], b[1]-cb[1])
			moveXYTraveled += preClipDist
			a, b = ca, cb
			clippedXY := math.Hypot(b[0]-a[0], b[1]-a[1])
			hasLateral := clippedXY > 1e-9
			var fx, fy, latHalf, stepDist float64
			if hasLateral {
				fx = (b[0] - a[0]) / clippedXY
				fy = (b[1] - a[1]) / clippedXY
				latHalf = 0.5 * (dx*math.Abs(fy) + dy*math.Abs(fx))
			}
			steps := 1
			if clippedXY > 0 {
				steps = int(math.Ceil(clippedXY / maxStep))
				if steps < 1 {
					steps = 1
				}
				if steps > 100000 {
					steps = 100000
				}
				stepDist = clippedXY / float64(steps)
			}
			kStart := 0
			if s > 0 {
				kStart = 1
			}
			for k := kStart; k <= steps; k++ {
				if k > 0 {
					moveXYTraveled += stepDist
				}
				t := float64(k) / float64(steps)
				px := a[0] + (b[0]-a[0])*t
				py := a[1] + (b[1]-a[1])*t
				pz := a[2] + (b[2]-a[2])*t
				if pz >= sz {
					continue
				}
				ixMin, ixMax, iyMin, iyMax := footprintBounds(px, py, radius, halfSX, halfSY, invDX, invDY, nx, ny)
				if ixMin > ixMax || iyMin > iyMax {
					continue
				}
				var stepMask uint16
				var stepMaxDepth float64
				stepCutCells := 0
				for iy := iyMin; iy <= iyMax; iy++ {
					cy := -halfSY + (float64(iy)+0.5)*dy
					dyc := cy - py
					dy2 := dyc * dyc
					rowOff := iy * nx
					for ix := ixMin; ix <= ixMax; ix++ {
						cx := -halfSX + (float64(ix)+0.5)*dx
						dxc := cx - px
						d2 := dxc*dxc + dy2
						if d2 > r2 {
							continue
						}
						toolZ := pz
						if !isFlat {
							toolZ = toolBottomZ(tool.Kind, math.Sqrt(d2), pz, tool)
						}
						if toolZ < -throughCutEpsilonMM {
							pen := -toolZ
							if !hitThroughCut || pen > throughCutDepth {
								hitThroughCut = true
								throughCutDepth = pen
								throughCutPt = Vec3{cx, cy, toolZ}
							}
						}
						clampedZ := toolZ
						if clampedZ < 0 {
							clampedZ = 0
						}
						idx := rowOff + ix
						oldZ := float64(heights[idx])
						if clampedZ < oldZ-dexelCutEpsilonMM {
							if moveStamp[idx] != moveSeq {
								moveStamp[idx] = moveSeq
								cellBefore[idx] = heights[idx]
							}
							heights[idx] = float32(clampedZ)
							moveRemovedVol += (oldZ - clampedZ) * cellArea
							cellDepth := float64(cellBefore[idx]) - clampedZ
							if cellDepth > maxDepth {
								maxDepth = cellDepth
								maxDepthPt = Vec3{cx, cy, clampedZ}
							}
							if cellDepth > stepMaxDepth {
								stepMaxDepth = cellDepth
							}
							stepCutCells++
							if hasLateral {
								u := dxc*fx + dyc*fy
								if u >= -cellHalfMax {
									w := -dxc*fy + dyc*fx
									stepMask |= binCellEngagementSectors(w, latHalf, radius, r2)
								}
							}
						}
					}
				}
				if hasLateral && stepCutCells > 0 && stepMask != 0 {
					if firstCutXY < 0 {
						firstCutXY = moveXYTraveled
					}
					engWin = append(engWin, engWindowEntry{
						dist:  moveXYTraveled,
						mask:  stepMask,
						depth: stepMaxDepth,
					})
					for winHead < len(engWin) && moveXYTraveled-engWin[winHead].dist > engWindowDist {
						winHead++
					}
					var combinedMask uint16
					var winDepth float64
					for wi := winHead; wi < len(engWin); wi++ {
						combinedMask |= engWin[wi].mask
						if engWin[wi].depth > winDepth {
							winDepth = engWin[wi].depth
						}
					}
					stepEngDeg := float64(bits.OnesCount16(combinedMask)) * (180.0 / float64(engagementSectorCount))
					lowEngMinTravel := engWindowDist
					if 1.5*radius > lowEngMinTravel {
						lowEngMinTravel = 1.5 * radius
					}
					if hasLowEngWithinMove && stepEngDeg > cornerEngagementSpikeDeg {
						spikedWithinMove = true
					}
					if moveXYTraveled-firstCutXY >= lowEngMinTravel && stepEngDeg > 0 && stepEngDeg <= lowEngagementBaselineDeg {
						hasLowEngWithinMove = true
					}
					stepPt := Vec3{px, py, math.Max(0, pz)}
					if stepEngDeg > moveMaxEngDeg {
						moveMaxEngDeg = stepEngDeg
						moveMaxEngPt = stepPt
					}
					effectiveWinDepth := winDepth
					if tool.Kind == "threadmill" && m.Arc != nil && m.Arc.Sweep > 1e-6 {
						dzArc := math.Abs(stockPts[len(stockPts)-1][2] - stockPts[0][2])
						pitchEst := dzArc * (2.0 * math.Pi / m.Arc.Sweep)
						if pitchEst < 0.5 {
							pitchEst = 0.5
						}
						if pitchEst > 2.0 {
							pitchEst = 2.0
						}
						if effectiveWinDepth > pitchEst {
							effectiveWinDepth = pitchEst
						}
					}
					forceN, powerW, deflMM := computeStepPhysics(stepEngDeg, effectiveWinDepth, feedVal, rpmVal, tool, stepMatLimits)
					if forceN > moveMaxForceN {
						moveMaxForceN = forceN
					}
					if powerW > moveMaxPowerW {
						moveMaxPowerW = powerW
						moveMaxPowerPt = stepPt
					}
					if deflMM > moveMaxDeflectionMM {
						moveMaxDeflectionMM = deflMM
						moveMaxDeflectionPt = stepPt
					}
				}
			}
			moveXYTraveled += postClipDist
		}

		totalRemovedVol += moveRemovedVol

		var estWidth float64
		if moveRemovedVol > 0 && maxDepth > 1e-9 {
			if xyLen > 1e-6 {
				estWidth = moveRemovedVol / (xyLen * maxDepth)
				if estWidth > tool.DiameterMM {
					estWidth = tool.DiameterMM
				}
			} else {
				estWidth = tool.DiameterMM
			}
		}

		var mrr float64
		if moveDurSec > 0 && moveRemovedVol > 0 {
			mrr = moveRemovedVol / moveDurSec
			if feedVal > 0 && pathLen > 1e-9 {
				feedMMPerSec := feedVal / 60.0
				dzMove := stockPts[len(stockPts)-1][2] - stockPts[0][2]
				physMRR := tool.DiameterMM * maxDepth * feedMMPerSec * (xyLen / pathLen)
				if dzMove < 0 {
					physMRR += math.Pi * r2 * feedMMPerSec * (-dzMove / pathLen)
				}
				if physMRR > 0 && mrr > physMRR {
					mrr = physMRR
				}
			}
		}

		var chipLoad float64
		if moveRemovedVol > 0 && feedVal > 0 && rpmVal > 0 && tool.Flutes > 0 {
			chipLoad = feedVal / (rpmVal * float64(tool.Flutes))
		}

		if mrr > res.PeakMRRMM3PerSec {
			res.PeakMRRMM3PerSec = mrr
		}
		if maxDepth > res.PeakDepthMM {
			res.PeakDepthMM = maxDepth
		}
		if chipLoad > res.PeakChipLoadMM {
			res.PeakChipLoadMM = chipLoad
		}
		if moveMaxEngDeg > res.PeakEngagementDeg {
			res.PeakEngagementDeg = moveMaxEngDeg
		}
		if moveMaxForceN > res.PeakForceN {
			res.PeakForceN = moveMaxForceN
		}
		if moveMaxPowerW > res.PeakPowerW {
			res.PeakPowerW = moveMaxPowerW
		}
		if moveMaxDeflectionMM > res.PeakDeflectionMM {
			res.PeakDeflectionMM = moveMaxDeflectionMM
		}

		stat := MoveCutStat{
			Line:               m.Line,
			Motion:             m.Motion,
			Tool:               toolNum,
			StartPlate:         startPlate,
			EndPlate:           endPlate,
			FeedMMMin:          feedVal,
			SpindleRPM:         rpmVal,
			PathLengthMM:       pathLen,
			DurationSec:        moveDurSec,
			RemovedVolumeMM3:   moveRemovedVol,
			MaxDepthMM:         maxDepth,
			EstimatedWidthMM:   estWidth,
			MRRMM3PerSec:       mrr,
			ChipLoadMM:         chipLoad,
			EngagementAngleDeg: moveMaxEngDeg,
			CuttingForceN:      moveMaxForceN,
			SpindlePowerW:      moveMaxPowerW,
			DeflectionMM:       moveMaxDeflectionMM,
		}
		if opts.AllMoveStats || len(res.MoveStats) < maxMoveCutStats {
			res.MoveStats = append(res.MoveStats, stat)
		} else {
			res.MoveStatsTruncated = true
		}

		// Emit structured physics warnings for this move.
		if hitThroughCut {
			addWarning(PhysicsWarning{
				Line:        m.Line,
				Code:        "through_cut_into_parallels",
				Severity:    "error",
				Message:     fmt.Sprintf("Line %d (%s): cutter extends %.3f mm below stock bottom into parallels or fixture", m.Line, m.Motion, throughCutDepth),
				Metric:      throughCutDepth,
				Limit:       0,
				Coordinates: setup.Stock.Pose.Apply(throughCutPt),
			})
		}
		if moveRemovedVol > 0 {
			warnPlatePt := setup.Stock.Pose.Apply(maxDepthPt)
			depthLimitMM := matLimits.MaxDepthMM
			if tool.Kind == "drill" && xyLen <= 1e-6 && tool.DiameterMM > 0 {
				// Peck drilling removes material axially; allow pecks up to 1.5x drill diameter.
				drillPeckLimit := tool.DiameterMM * 1.5
				if drillPeckLimit > depthLimitMM {
					depthLimitMM = drillPeckLimit
				}
			}
			effectiveDepthForLimit := maxDepth
			if tool.Kind == "threadmill" && (m.Arc != nil || xyLen <= 1e-6) {
				// Threadmills enter pre-drilled pilot holes and engage one pitch per pass, not a full solid wall.
				if m.Arc != nil && m.Arc.Sweep > 1e-6 {
					dzArc := math.Abs(stockPts[len(stockPts)-1][2] - stockPts[0][2])
					pitchEst := dzArc * (2.0 * math.Pi / m.Arc.Sweep)
					if pitchEst < 0.5 {
						pitchEst = 0.5
					}
					if pitchEst > 2.0 {
						pitchEst = 2.0
					}
					if effectiveDepthForLimit > pitchEst {
						effectiveDepthForLimit = pitchEst
					}
				} else if xyLen <= 1e-6 {
					effectiveDepthForLimit = 0
				}
			}
			if effectiveDepthForLimit > depthLimitMM+dexelDepthEpsilonMM {
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "excessive_depth_of_cut",
					Severity:    "warning",
					Message:     fmt.Sprintf("Line %d (%s): axial depth %.2f mm exceeds Carvera Air %s limit %.2f mm", m.Line, m.Motion, effectiveDepthForLimit, matLimits.Name, depthLimitMM),
					Metric:      effectiveDepthForLimit,
					Limit:       depthLimitMM,
					Coordinates: warnPlatePt,
				})
			}
			if tool.FluteLengthMM > 0 && maxDepth > tool.FluteLengthMM+dexelDepthEpsilonMM {
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "depth_exceeds_flute_length",
					Severity:    "warning",
					Message:     fmt.Sprintf("Line %d (%s): axial depth %.2f mm exceeds tool flute length %.2f mm", m.Line, m.Motion, maxDepth, tool.FluteLengthMM),
					Metric:      maxDepth,
					Limit:       tool.FluteLengthMM,
					Coordinates: warnPlatePt,
				})
			}
			if mrr > matLimits.MaxMRRMM3PerSec {
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "excessive_mrr",
					Severity:    "warning",
					Message:     fmt.Sprintf("Line %d (%s): MRR %.1f mm³/s exceeds Carvera Air %s limit %.1f mm³/s", m.Line, m.Motion, mrr, matLimits.Name, matLimits.MaxMRRMM3PerSec),
					Metric:      mrr,
					Limit:       matLimits.MaxMRRMM3PerSec,
					Coordinates: warnPlatePt,
				})
			}
			if chipLoad > matLimits.MaxChipLoadMM {
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "excessive_chip_load",
					Severity:    "warning",
					Message:     fmt.Sprintf("Line %d (%s): chip load %.4f mm/tooth exceeds Carvera Air %s limit %.4f mm/tooth", m.Line, m.Motion, chipLoad, matLimits.Name, matLimits.MaxChipLoadMM),
					Metric:      chipLoad,
					Limit:       matLimits.MaxChipLoadMM,
					Coordinates: warnPlatePt,
				})
			}
			dz := stockPts[len(stockPts)-1][2] - stockPts[0][2]
			if dz > 0.5 {
				helixActive = false
				helixWarned = false
			} else if m.Arc != nil && m.Arc.Plane == "G17" && dz < -1e-4 && xyLen > 1e-6 && tool.Kind != "threadmill" && tool.DiameterMM > 0 {
				rampDeg := math.Atan2(-dz, xyLen) * 180.0 / math.Pi
				cx, cy := m.Arc.Center[0], m.Arc.Center[1]
				if !helixActive || math.Hypot(cx-helixCenterX, cy-helixCenterY) > tool.DiameterMM*0.5 {
					helixActive = true
					helixCenterX, helixCenterY = cx, cy
					helixStartZ = stockPts[0][2]
					helixWarned = false
				}
				continuousDepth := helixStartZ - stockPts[len(stockPts)-1][2]
				tightGap := m.Arc.Radius < tool.DiameterMM*0.15
				steepRamp := rampDeg > 6.0
				if !helixWarned && continuousDepth > tool.DiameterMM*2.0 && (tightGap || steepRamp) {
					helixWarned = true
					addWarning(PhysicsWarning{
						Line:        m.Line,
						Code:        "steep_tight_helix",
						Severity:    "warning",
						Message:     fmt.Sprintf("Line %d (%s): continuous helical bore descends %.1f mm without a chip-clearing peck retract (orbit radius %.3f mm, %.1f° ramp) — pilot-drill or add peck retracts every ~2 mm to prevent chip packing", m.Line, m.Motion, continuousDepth, m.Arc.Radius, rampDeg),
						Metric:      continuousDepth,
						Limit:       tool.DiameterMM * 2.0,
						Coordinates: warnPlatePt,
					})
				}
			} else if xyLen > tool.DiameterMM {
				helixActive = false
				helixWarned = false
			}
			if dz < -1e-6 && feedVal > 0 && pathLen > 1e-9 {
				plungeRate := feedVal * (-dz / pathLen)
				if plungeRate > matLimits.MaxPlungeMMMin {
					addWarning(PhysicsWarning{
						Line:        m.Line,
						Code:        "excessive_plunge_rate",
						Severity:    "warning",
						Message:     fmt.Sprintf("Line %d (%s): plunge rate %.1f mm/min exceeds Carvera Air %s limit %.1f mm/min", m.Line, m.Motion, plungeRate, matLimits.Name, matLimits.MaxPlungeMMMin),
						Metric:      plungeRate,
						Limit:       matLimits.MaxPlungeMMMin,
						Coordinates: warnPlatePt,
					})
				}
			}
			if dz < -1e-4 {
				hasLowEngagementPass = false
			}
			minCornerMoveMM := tool.DiameterMM * 0.25
			if xyLen >= minCornerMoveMM && dz >= -1e-4 && tool.Kind != "threadmill" {
				safeSlotDepth := matLimits.MaxDepthMM * 0.5
				if (hasLowEngagementPass || spikedWithinMove) && moveMaxEngDeg > cornerEngagementSpikeDeg && maxDepth >= cornerSpikeMinDepthMM && moveMaxPowerW >= cornerSpikeMinPowerW {
					addWarning(PhysicsWarning{
						Line:        m.Line,
						Code:        "corner_engagement_spike",
						Severity:    "warning",
						Message:     fmt.Sprintf("Line %d (%s): radial engagement spikes to %.1f° (limit %.1f° after low-engagement passes)", m.Line, m.Motion, moveMaxEngDeg, cornerEngagementSpikeDeg),
						Metric:      moveMaxEngDeg,
						Limit:       cornerEngagementSpikeDeg,
						Coordinates: setup.Stock.Pose.Apply(moveMaxEngPt),
					})
				} else if moveMaxEngDeg >= fullSlotEngagementDeg && maxDepth > safeSlotDepth {
					addWarning(PhysicsWarning{
						Line:        m.Line,
						Code:        "corner_engagement_spike",
						Severity:    "warning",
						Message:     fmt.Sprintf("Line %d (%s): full-slot engagement %.1f° at %.2f mm depth exceeds safe %s slot depth %.2f mm", m.Line, m.Motion, moveMaxEngDeg, maxDepth, matLimits.Name, safeSlotDepth),
						Metric:      moveMaxEngDeg,
						Limit:       cornerEngagementSpikeDeg,
						Coordinates: setup.Stock.Pose.Apply(moveMaxEngPt),
					})
				}
				if moveMaxEngDeg > 0 && moveMaxEngDeg <= lowEngagementBaselineDeg && xyLen >= engWindowDist {
					hasLowEngagementPass = true
				}
			}
			deflWarnLimit := maxDeflectionWarningMM
			if hasStepCal && stepCal.MaxDeflection > 0 && stepCal.MaxDeflection < deflWarnLimit {
				deflWarnLimit = stepCal.MaxDeflection
			}
			if moveMaxDeflectionMM > deflWarnLimit {
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "excessive_deflection",
					Severity:    "warning",
					Message:     fmt.Sprintf("Line %d (%s): cantilever tool deflection %.4f mm exceeds %.3f mm limit", m.Line, m.Motion, moveMaxDeflectionMM, deflWarnLimit),
					Metric:      moveMaxDeflectionMM,
					Limit:       deflWarnLimit,
					Coordinates: setup.Stock.Pose.Apply(moveMaxDeflectionPt),
				})
			}
			powerWarnLimit := maxSpindlePowerWarningW
			if hasStepCal && stepCal.MaxPowerW > 0 {
				powerWarnLimit = stepCal.MaxPowerW
			}
			if moveMaxPowerW > powerWarnLimit {
				addWarning(PhysicsWarning{
					Line:        m.Line,
					Code:        "spindle_power_limit",
					Severity:    "warning",
					Message:     fmt.Sprintf("Line %d (%s): cutting power %.1f W exceeds Carvera Air %.0f W limit (200 W spindle envelope)", m.Line, m.Motion, moveMaxPowerW, powerWarnLimit),
					Metric:      moveMaxPowerW,
					Limit:       powerWarnLimit,
					Coordinates: setup.Stock.Pose.Apply(moveMaxPowerPt),
				})
			}
		}

		cutMoveCount++
		ptCopy := endPlate
		lastCutTool = toolNum
		lastCutPlate = &ptCopy
		if snapshotInterval > 0 && (cutMoveCount%snapshotInterval == 0 || cutMoveCount == totalCutMoves) && len(res.Snapshots) < maxSnapshots {
			snapHeights := make([]float32, len(heights))
			copy(snapHeights, heights)
			snapPt := endPlate
			res.Snapshots = append(res.Snapshots, DexelSnapshot{
				MoveIndex:        moveIdx,
				Line:             m.Line,
				Tool:             toolNum,
				ToolPlate:        &snapPt,
				ElapsedSeconds:   elapsedSec,
				RemovedVolumeMM3: totalRemovedVol,
				Heights:          snapHeights,
			})
			lastSnapshotCutMove = cutMoveCount
		}
	}

	// Ensure final state is captured if snapshots were requested and the last cut move didn't align on the interval.
	if maxSnapshots > 0 && totalCutMoves > 0 && lastSnapshotCutMove != totalCutMoves && len(res.Snapshots) < maxSnapshots {
		snapHeights := make([]float32, len(heights))
		copy(snapHeights, heights)
		res.Snapshots = append(res.Snapshots, DexelSnapshot{
			MoveIndex:        len(report.Moves) - 1,
			Line:             report.Lines,
			Tool:             lastCutTool,
			ToolPlate:        lastCutPlate,
			ElapsedSeconds:   elapsedSec,
			RemovedVolumeMM3: totalRemovedVol,
			Heights:          snapHeights,
		})
	}

	res.RemovedVolumeMM3 = totalRemovedVol
	if res.InitialVolumeMM3 > 0 {
		res.RemovedPercent = (totalRemovedVol / res.InitialVolumeMM3) * 100.0
	}
	if len(warningCounts) > 0 {
		res.WarningCounts = warningCounts
	}
	res.Grid = grid

	if opts.TargetPart != nil {
		targetPose := Pose{Position: setup.Stock.Pose.Position, Yaw: 0}
		if opts.TargetPose != nil {
			targetPose = *opts.TargetPose
		}
		diff, err := DiffCutAgainstCAD(grid, *opts.TargetPart, targetPose, tolMM)
		if err != nil {
			return CutSimResult{}, fmt.Errorf("cad diff: %w", err)
		}
		res.CADDiff = &diff
	}

	return res, nil
}

func isSimulatableMove(m gcode.Move) bool {
	if m.MachineCoordinates {
		return false
	}
	switch m.CoordinateSystem {
	case "G54", "G55", "G56", "G57", "G58", "G59":
	default:
		return false
	}
	if m.Motion != "G0" && m.Motion != "G1" && m.Motion != "G2" && m.Motion != "G3" {
		return false
	}
	if (m.Motion == "G2" || m.Motion == "G3") && m.Arc == nil {
		return false
	}
	for i := 0; i < 3; i++ {
		if m.Start[i] == nil || m.End[i] == nil {
			return false
		}
	}
	return true
}

func footprintBounds(px, py, radius, halfSX, halfSY, invDX, invDY float64, nx, ny int) (int, int, int, int) {
	ixMin := int(math.Floor((px - radius + halfSX) * invDX))
	ixMax := int(math.Floor((px + radius + halfSX) * invDX))
	iyMin := int(math.Floor((py - radius + halfSY) * invDY))
	iyMax := int(math.Floor((py + radius + halfSY) * invDY))
	if ixMin < 0 {
		ixMin = 0
	}
	if iyMin < 0 {
		iyMin = 0
	}
	if ixMax >= nx {
		ixMax = nx - 1
	}
	if iyMax >= ny {
		iyMax = ny - 1
	}
	return ixMin, ixMax, iyMin, iyMax
}

// clipSegmentXY clips 3D segment (a, b) in XY against [minX, maxX] x [minY, maxY]
// using Liang-Barsky, interpolating Z linearly so out-of-stock moves do not loop.
func clipSegmentXY(a, b Vec3, minX, maxX, minY, maxY float64) (Vec3, Vec3, bool) {
	dx := b[0] - a[0]
	dy := b[1] - a[1]
	t0, t1 := 0.0, 1.0
	clipEdge := func(p, q float64) bool {
		if math.Abs(p) < 1e-12 {
			return q >= 0
		}
		r := q / p
		if p < 0 {
			if r > t1 {
				return false
			}
			if r > t0 {
				t0 = r
			}
		} else {
			if r < t0 {
				return false
			}
			if r < t1 {
				t1 = r
			}
		}
		return true
	}
	if !clipEdge(-dx, a[0]-minX) || !clipEdge(dx, maxX-a[0]) ||
		!clipEdge(-dy, a[1]-minY) || !clipEdge(dy, maxY-a[1]) {
		return Vec3{}, Vec3{}, false
	}
	lerp := func(t float64) Vec3 {
		return Vec3{
			a[0] + dx*t,
			a[1] + dy*t,
			a[2] + (b[2]-a[2])*t,
		}
	}
	return lerp(t0), lerp(t1), true
}
