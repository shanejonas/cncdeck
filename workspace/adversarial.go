package workspace

import (
	"cncdeck/gcode"
	"errors"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	defaultCarveraAirTravelLimits = [3]float64{300.0, 200.0, 130.0}
	spindleSpeedWordRe            = regexp.MustCompile(`(?i)\bS([0-9]+(?:\.[0-9]+)?)\b`)
	toolSelectWordRe              = regexp.MustCompile(`(?i)\bT([0-9]+)\b`)
)

// GauntletOptions configures the adversarial pre-flight dress rehearsal gauntlet.
type GauntletOptions struct {
	Material       string               `json:"material,omitempty"`
	Tools          map[int]CutTool      `json:"tools,omitempty"`
	DefaultTool    CutTool              `json:"default_tool,omitempty"`
	ToolEnvelopes  map[int]ToolEnvelope `json:"tool_envelopes,omitempty"`
	Calibrations   []CuttingCalibration `json:"calibrations,omitempty"`
	Fingerprint    *MachineFingerprint  `json:"fingerprint,omitempty"`
	ResolutionMM   float64              `json:"resolution_mm,omitempty"`
	RestartSamples int                  `json:"restart_samples,omitempty"`
	TravelLimits   [3]float64           `json:"travel_limits_mm,omitempty"`
	MaxWorkers     int                  `json:"max_workers,omitempty"`
}

// GauntletScenarioResult holds the outcome of one perturbed pre-flight stress scenario.
type GauntletScenarioResult struct {
	Name             string   `json:"name"`
	Perturbation     string   `json:"perturbation"`
	Passed           bool     `json:"passed"`
	PeakPowerW       float64  `json:"peak_power_w"`
	PeakForceN       float64  `json:"peak_force_n"`
	DeflectionMM     float64  `json:"deflection_mm"`
	ChatterRisk      float64  `json:"chatter_risk"`
	CriticalWarnings []string `json:"critical_warnings"`
	Summary          string   `json:"summary"`
}

// PreFlightSurvivalScorecard aggregates survival rate, worst-case physics, restartability,
// and top risks across all adversarial pre-flight gauntlet scenarios.
type PreFlightSurvivalScorecard struct {
	TotalScenarios     int                      `json:"total_scenarios"`
	PassedScenarios    int                      `json:"passed_scenarios"`
	SurvivalRatePct    float64                  `json:"survival_rate_pct"`
	Verdict            string                   `json:"verdict"` // "ready" | "review_warnings" | "blocked"
	WorstPeakPowerW    float64                  `json:"worst_peak_power_w"`
	WorstPeakForceN    float64                  `json:"worst_peak_force_n"`
	WorstDeflectionMM  float64                  `json:"worst_deflection_mm"`
	WorstChatterRisk   float64                  `json:"worst_chatter_risk"`
	RestartableCount   int                      `json:"restartable_count"`
	RestartTestedCount int                      `json:"restart_tested_count"`
	Scenarios          []GauntletScenarioResult `json:"scenarios"`
	TopRisks           []string                 `json:"top_risks"`
	DurationMS         int64                    `json:"duration_ms"`
}

func cloneSetupForPerturbation(s Setup) Setup {
	cp := s
	if s.Intended != nil {
		ind := *s.Intended
		cp.Intended = &ind
	}
	if s.MachineFromPlate != nil {
		mp := *s.MachineFromPlate
		cp.MachineFromPlate = &mp
	}
	if len(s.Vises) > 0 {
		cp.Vises = make([]Vise, len(s.Vises))
		for i, v := range s.Vises {
			vc := v
			if v.Jaws != nil {
				jp := *v.Jaws
				vc.Jaws = &jp
			}
			if v.Mounting != nil {
				mt := *v.Mounting
				vc.Mounting = &mt
			}
			cp.Vises[i] = vc
		}
	}
	if len(s.Fixtures) > 0 {
		cp.Fixtures = append([]FixtureItem(nil), s.Fixtures...)
	}
	return cp
}

func cloneToolMap(m map[int]CutTool) map[int]CutTool {
	if len(m) == 0 {
		return map[int]CutTool{}
	}
	out := make(map[int]CutTool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneToolEnvelopes(m map[int]ToolEnvelope) map[int]ToolEnvelope {
	if len(m) == 0 {
		return nil
	}
	out := make(map[int]ToolEnvelope, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func buildStabilityLookup(fp MachineFingerprint, tools map[int]CutTool, defaultTool CutTool, material string, cals []CuttingCalibration) map[int]StabilityLobeReport {
	out := make(map[int]StabilityLobeReport, len(tools)+1)
	normDef, err := normalizeCutTool(defaultTool, true)
	if err != nil {
		normDef = defaultFallbackTool()
	}
	out[0] = ComputeStabilityLobesWithCalibrations(fp, normDef, material, defaultLobeRPMMin, defaultLobeRPMMax, defaultLobeStepRPM, cals)
	for num, ct := range tools {
		out[num] = ComputeStabilityLobesWithCalibrations(fp, ct, material, defaultLobeRPMMin, defaultLobeRPMMax, defaultLobeStepRPM, cals)
	}
	return out
}

func stableDOCAtRPM(rep StabilityLobeReport, rpm float64) float64 {
	if len(rep.Points) == 0 {
		return 1.5
	}
	if rpm <= 0 {
		rpm = 12000.0
	}
	best := rep.Points[0].MaxStableDOCMM
	bestDist := math.Abs(rep.Points[0].RPM - rpm)
	for _, pt := range rep.Points[1:] {
		if d := math.Abs(pt.RPM - rpm); d < bestDist {
			bestDist = d
			best = pt.MaxStableDOCMM
		}
	}
	if best <= 0 {
		return 0.1
	}
	return best
}

func evaluateChatterRisk(sim CutSimResult, lobeMap map[int]StabilityLobeReport) (worstRisk float64, minMargin float64) {
	minMargin = math.Inf(1)
	hasCutting := false
	for _, st := range sim.MoveStats {
		if st.Motion == "G0" || st.RemovedVolumeMM3 <= 0 || st.MaxDepthMM <= 0.05 {
			continue
		}
		hasCutting = true
		rep, ok := lobeMap[st.Tool]
		if !ok {
			rep = lobeMap[0]
		}
		stableDOC := stableDOCAtRPM(rep, st.SpindleRPM)
		risk := st.MaxDepthMM / math.Max(stableDOC, 0.05)
		margin := stableDOC / math.Max(st.MaxDepthMM, 0.05)
		if risk > worstRisk {
			worstRisk = risk
		}
		if margin < minMargin {
			minMargin = margin
		}
	}
	if !hasCutting {
		return 0, 5.0
	}
	return math.Round(worstRisk*100) / 100, math.Round(minMargin*100) / 100
}

func checkTravelExceedance(setup Setup, report gcode.Report, limits [3]float64) (bool, string) {
	work := report.WorkBounds["G54"]
	axes := [3]string{"X", "Y", "Z"}
	for i, ax := range axes {
		ext, ok := work[ax]
		if !ok {
			continue
		}
		span := ext.Max - ext.Min
		if limits[i] > 0 && span > limits[i] {
			return true, fmt.Sprintf("travel_limit: %s span %.1f mm exceeds %.1f mm limit", ax, span, limits[i])
		}
	}
	// Check plate footprint bounds if work origin places the path outside plate XY.
	if xExt, okX := work["X"]; okX {
		if yExt, okY := work["Y"]; okY {
			box := Box{Pose: setup.WorkOrigin, Min: Vec3{xExt.Min, yExt.Min, 0}, Max: Vec3{xExt.Max, yExt.Max, 0}}
			bMin, bMax := box.Bounds()
			if setup.Plate.Size[0] > 0 && setup.Plate.Size[1] > 0 {
				if bMin[0] < -2.0 || bMin[1] < -2.0 || bMax[0] > setup.Plate.Size[0]+2.0 || bMax[1] > setup.Plate.Size[1]+2.0 {
					return true, fmt.Sprintf("travel_limit: toolpath plate XY [%.1f..%.1f, %.1f..%.1f] extends outside plate %.0fx%.0f mm",
						bMin[0], bMax[0], bMin[1], bMax[1], setup.Plate.Size[0], setup.Plate.Size[1])
				}
			}
		}
	}
	return false, ""
}

func selectRestartTestLines(report gcode.Report, maxSamples int) []int {
	if maxSamples <= 0 {
		maxSamples = 5
	}
	if maxSamples > 12 {
		maxSamples = 12
	}
	var cuttingLines []int
	var postM6Lines []int
	var arcLines []int
	deepestLine := 0
	deepestZ := math.Inf(1)
	seenLine := map[int]bool{}
	lastTool := -1

	for _, m := range report.Moves {
		if m.Line <= 0 || m.MachineCoordinates || m.Motion == "G0" {
			if m.Tool != nil {
				lastTool = *m.Tool
			}
			continue
		}
		if !seenLine[m.Line] {
			seenLine[m.Line] = true
			cuttingLines = append(cuttingLines, m.Line)
		}
		if m.Tool != nil && lastTool >= 0 && *m.Tool != lastTool {
			postM6Lines = append(postM6Lines, m.Line)
		}
		if m.Tool != nil {
			lastTool = *m.Tool
		}
		if m.Motion == "G2" || m.Motion == "G3" {
			arcLines = append(arcLines, m.Line)
		}
		if m.End[2] != nil && *m.End[2] < deepestZ {
			deepestZ = *m.End[2]
			deepestLine = m.Line
		}
	}
	if len(cuttingLines) == 0 {
		return nil
	}

	selected := make([]int, 0, maxSamples)
	used := map[int]bool{}
	add := func(line int) {
		if line > 0 && !used[line] && len(selected) < maxSamples {
			used[line] = true
			selected = append(selected, line)
		}
	}
	// Prioritize post-M6, mid-arc, deepest Z, then evenly spread across the job.
	if len(postM6Lines) > 0 {
		add(postM6Lines[0])
	}
	if len(arcLines) > 0 {
		add(arcLines[len(arcLines)/2])
	}
	if deepestLine > 0 {
		add(deepestLine)
	}
	fractions := []float64{0.20, 0.50, 0.80, 0.10, 0.35, 0.65, 0.90}
	for _, frac := range fractions {
		if len(selected) >= maxSamples {
			break
		}
		idx := int(math.Round(frac * float64(len(cuttingLines)-1)))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cuttingLines) {
			idx = len(cuttingLines) - 1
		}
		add(cuttingLines[idx])
	}
	for _, ln := range cuttingLines {
		if len(selected) >= maxSamples {
			break
		}
		add(ln)
	}
	sort.Ints(selected)
	return selected
}

func isBlockingHazardCode(code string) bool {
	switch code {
	case "rapid_into_uncut_stock",
		"rapid_into_stock",
		"through_cut_into_parallels",
		"fixture_overlap",
		"holder_stock_overlap",
		"travel_limit",
		"spindle_power_limit",
		"restart_failed":
		return true
	default:
		return false
	}
}

// RunPreFlightGauntlet executes a parallel suite of adversarial physical perturbations
// (stock height/skew, tool runout, TLO shift, chip-packing/chatter stress, and random
// mid-job restartability checks) to produce a PreFlightSurvivalScorecard.
func RunPreFlightGauntlet(setup Setup, program []byte, opts GauntletOptions) (PreFlightSurvivalScorecard, error) {
	start := time.Now()
	if len(program) == 0 {
		return PreFlightSurvivalScorecard{}, errors.New("program is required for pre-flight gauntlet")
	}
	matLimits, err := resolveMaterial(opts.Material)
	if err != nil {
		return PreFlightSurvivalScorecard{}, err
	}

	var fp MachineFingerprint
	if opts.Fingerprint != nil {
		fp = normalizeMachineFingerprint(*opts.Fingerprint)
	} else {
		fp = DefaultMachineFingerprint()
	}

	resMM := opts.ResolutionMM
	if resMM <= 0 {
		resMM = 0.75
	}
	travelLimits := opts.TravelLimits
	for i := 0; i < 3; i++ {
		if !finite(travelLimits[i]) || travelLimits[i] <= 0 {
			travelLimits[i] = defaultCarveraAirTravelLimits[i]
		}
	}
	restartSamples := opts.RestartSamples
	if restartSamples <= 0 {
		restartSamples = 5
	}
	if restartSamples > 12 {
		restartSamples = 12
	}

	zero := 0.0
	baseInspectSetup := gcode.Setup{
		CoordinateSystem: "G54",
		IncludeMoves:     true,
		MaxMoves:         500000,
		AllowMultiTool:   true,
		TLO:              &zero,
		G92:              []float64{0, 0, 0},
		WorkOffsets:      map[string][]float64{"G54": {0, 0, 0}},
	}
	baseReport, err := gcode.Inspect(program, baseInspectSetup)
	if err != nil {
		return PreFlightSurvivalScorecard{}, fmt.Errorf("gcode inspect failed: %w", err)
	}

	// Precompute nominal stability lobe tables once (read-only across worker goroutines).
	lobeMap := buildStabilityLookup(fp, opts.Tools, opts.DefaultTool, matLimits.Name, opts.Calibrations)

	type scenarioSpec struct {
		index        int
		name         string
		perturbation string
		run          func() (GauntletScenarioResult, int, int, bool) // result, restartOK, restartTested, hasHardBlocker
	}

	runSimScenario := func(name, perturbation string, modSetup Setup, modTools map[int]CutTool, modDefTool CutTool, modCals []CuttingCalibration, checkStress bool) (GauntletScenarioResult, int, int, bool) {
		res := GauntletScenarioResult{
			Name:             name,
			Perturbation:     perturbation,
			CriticalWarnings: []string{},
		}
		simOpts := CutSimOptions{
			ResolutionMM: resMM,
			Material:     matLimits.Name,
			DefaultTool:  modDefTool,
			Tools:        modTools,
			Calibrations: modCals,
			MaxSnapshots: 0,
			AllMoveStats: true,
		}
		sim, simErr := SimulateCut(modSetup, program, simOpts)
		if simErr != nil {
			res.Passed = false
			res.CriticalWarnings = append(res.CriticalWarnings, "simulation_error: "+simErr.Error())
			res.Summary = fmt.Sprintf("Simulation failed: %v", simErr)
			return res, 0, 0, true
		}

		res.PeakPowerW = math.Round(sim.PeakPowerW*10) / 10
		res.PeakForceN = math.Round(sim.PeakForceN*10) / 10
		res.DeflectionMM = math.Round(sim.PeakDeflectionMM*10000) / 10000

		chatterRisk, _ := evaluateChatterRisk(sim, lobeMap)
		res.ChatterRisk = chatterRisk

		// Check untruncated WarningCounts for critical physics hazards.
		criticalCodes := []string{
			"rapid_into_uncut_stock",
			"through_cut_into_parallels",
			"spindle_power_limit",
			"steep_tight_helix",
			"excessive_plunge_rate",
			"depth_exceeds_flute_length",
		}
		hasHardBlocker := false
		for _, code := range criticalCodes {
			if cnt := sim.WarningCounts[code]; cnt > 0 {
				res.CriticalWarnings = append(res.CriticalWarnings, fmt.Sprintf("%s (%dx)", code, cnt))
				if isBlockingHazardCode(code) {
					hasHardBlocker = true
				}
			}
		}

		// Fixture / holder / rapid clearance check when setup passes full validation.
		clrOpts := ClearanceOptions{
			ToolEnvelopes:        cloneToolEnvelopes(opts.ToolEnvelopes),
			CutTools:             modTools,
			SimulateStockRemoval: true,
		}
		if pf, pfErr := InspectProgramWithClearance(modSetup, program, clrOpts); pfErr == nil {
			codeCounts := map[string]int{}
			for _, iss := range pf.MoveClearance.Issues {
				if iss.Code == "fixture_overlap" || iss.Code == "holder_stock_overlap" || iss.Code == "rapid_into_stock" {
					codeCounts[iss.Code]++
				}
			}
			for _, code := range []string{"fixture_overlap", "holder_stock_overlap", "rapid_into_stock"} {
				if cnt := codeCounts[code]; cnt > 0 {
					res.CriticalWarnings = append(res.CriticalWarnings, fmt.Sprintf("%s (%dx)", code, cnt))
					hasHardBlocker = true
				}
			}
		}

		// Machine travel envelope check.
		if exceeded, msg := checkTravelExceedance(modSetup, baseReport, travelLimits); exceeded {
			res.CriticalWarnings = append(res.CriticalWarnings, msg)
			hasHardBlocker = true
		}

		// Stability-lobe chatter risk check (strictly evaluated on stress scenario and flagged if severe >= 2.0x anywhere).
		chatterThreshold := 2.00
		if checkStress {
			chatterThreshold = 1.65
		}
		if chatterRisk >= chatterThreshold {
			res.CriticalWarnings = append(res.CriticalWarnings, fmt.Sprintf("stability_lobe_chatter_risk (%.2fx stable DOC)", chatterRisk))
		}

		res.Passed = len(res.CriticalWarnings) == 0
		if res.Passed {
			res.Summary = fmt.Sprintf("Passed (peak %.1f W, %.1f N, %.4f mm defl, %.2fx chatter ratio).",
				res.PeakPowerW, res.PeakForceN, res.DeflectionMM, res.ChatterRisk)
		} else {
			res.Summary = fmt.Sprintf("Flagged %d critical issue(s): %s.",
				len(res.CriticalWarnings), strings.Join(res.CriticalWarnings, "; "))
		}
		return res, 0, 0, hasHardBlocker
	}

	// Build the 7 adversarial scenarios.
	baseDefTool, err := normalizeCutTool(opts.DefaultTool, true)
	if err != nil {
		baseDefTool = defaultFallbackTool()
	}
	baseTools := cloneToolMap(opts.Tools)

	// Scenario 2: Saw-cut tall stock (+0.40 mm Z).
	tallSetup := cloneSetupForPerturbation(setup)
	tallSetup.Stock.Size[2] += 0.40

	// Scenario 3: Uneven skewed stock (+0.30 mm Z, 0.35° XY relative skew via WorkOrigin.Yaw so NormalizeStockOrientation preserves it).
	skewSetup := cloneSetupForPerturbation(setup)
	skewSetup.Stock.Size[2] += 0.30
	skewSetup.WorkOrigin.Yaw -= 0.35

	// Scenario 4: Oversized cutter / radial runout (+0.05 mm diameter).
	runoutTools := cloneToolMap(baseTools)
	for num, ct := range runoutTools {
		ct.DiameterMM += 0.05
		runoutTools[num] = ct
	}
	runoutDefTool := baseDefTool
	runoutDefTool.DiameterMM += 0.05

	// Scenario 5: Proud collar TLO (-0.25 mm Z shift: cutter cuts 0.25 mm deeper).
	tloSetup := cloneSetupForPerturbation(setup)
	tloSetup.WorkOrigin.Position[2] -= 0.25

	// Scenario 6: Steep-helix, chip-packing (1.25x cutting load) & chatter stress.
	stressCals := make([]CuttingCalibration, 0, len(opts.Calibrations)+len(baseTools)+1)
	stressCals = append(stressCals, opts.Calibrations...)
	seenStressSig := map[string]bool{}
	addStressCal := func(ct CutTool) {
		normCT, normErr := normalizeCutTool(ct, true)
		if normErr != nil {
			return
		}
		sig := ToolSignature(normCT)
		if seenStressSig[sig] {
			return
		}
		seenStressSig[sig] = true
		scale := 1.25
		// Scale existing calibration if one already matches.
		for i := range stressCals {
			if strings.EqualFold(stressCals[i].Material, matLimits.Name) && strings.EqualFold(stressCals[i].ToolSignature, sig) {
				if stressCals[i].Kc11Scale > 0 {
					stressCals[i].Kc11Scale = clampFloat(stressCals[i].Kc11Scale*1.25, minCalibrationKc11Scale, maxCalibrationKc11Scale)
				} else {
					stressCals[i].Kc11Scale = scale
				}
				return
			}
		}
		stressCals = append(stressCals, CuttingCalibration{
			ID:            CalibrationKey(matLimits.Name, sig),
			Material:      matLimits.Name,
			ToolSignature: sig,
			ToolFamily:    ToolFamilySignature(normCT),
			Kc11Scale:     scale,
		})
	}
	addStressCal(baseDefTool)
	for _, ct := range baseTools {
		addStressCal(ct)
	}

	specs := []scenarioSpec{
		{
			index:        0,
			name:         "nominal_baseline",
			perturbation: "Nominal setup, stock, and tool dimensions",
			run: func() (GauntletScenarioResult, int, int, bool) {
				return runSimScenario("nominal_baseline", "Nominal setup, stock, and tool dimensions",
					cloneSetupForPerturbation(setup), cloneToolMap(baseTools), baseDefTool, opts.Calibrations, false)
			},
		},
		{
			index:        1,
			name:         "saw_cut_tall_stock",
			perturbation: "Stock Z +0.40 mm above nominal",
			run: func() (GauntletScenarioResult, int, int, bool) {
				return runSimScenario("saw_cut_tall_stock", "Stock Z +0.40 mm above nominal",
					tallSetup, cloneToolMap(baseTools), baseDefTool, opts.Calibrations, false)
			},
		},
		{
			index:        2,
			name:         "uneven_skewed_stock",
			perturbation: "Stock Z +0.30 mm with 0.35° XY skew",
			run: func() (GauntletScenarioResult, int, int, bool) {
				return runSimScenario("uneven_skewed_stock", "Stock Z +0.30 mm with 0.35° XY skew",
					skewSetup, cloneToolMap(baseTools), baseDefTool, opts.Calibrations, false)
			},
		},
		{
			index:        3,
			name:         "oversized_cutter_runout",
			perturbation: "Cutter diameter +0.05 mm radial runout",
			run: func() (GauntletScenarioResult, int, int, bool) {
				return runSimScenario("oversized_cutter_runout", "Cutter diameter +0.05 mm radial runout",
					cloneSetupForPerturbation(setup), runoutTools, runoutDefTool, opts.Calibrations, false)
			},
		},
		{
			index:        4,
			name:         "proud_collar_tlo",
			perturbation: "Tool length offset -0.25 mm deeper into stock",
			run: func() (GauntletScenarioResult, int, int, bool) {
				return runSimScenario("proud_collar_tlo", "Tool length offset -0.25 mm deeper into stock",
					tloSetup, cloneToolMap(baseTools), baseDefTool, opts.Calibrations, false)
			},
		},
		{
			index:        5,
			name:         "helix_chip_packing_stress",
			perturbation: "+25% chip-packing cutting load with helix, plunge & stability-lobe audit",
			run: func() (GauntletScenarioResult, int, int, bool) {
				return runSimScenario("helix_chip_packing_stress", "+25% chip-packing cutting load with helix, plunge & stability-lobe audit",
					cloneSetupForPerturbation(setup), cloneToolMap(baseTools), baseDefTool, stressCals, true)
			},
		},
		{
			index:        6,
			name:         "mid_job_restart_gauntlet",
			perturbation: fmt.Sprintf("Mid-job Restart-from-Line verification across up to %d cutting lines", restartSamples),
			run: func() (GauntletScenarioResult, int, int, bool) {
				res := GauntletScenarioResult{
					Name:             "mid_job_restart_gauntlet",
					Perturbation:     fmt.Sprintf("Mid-job Restart-from-Line verification across up to %d cutting lines", restartSamples),
					CriticalWarnings: []string{},
				}
				lines := selectRestartTestLines(baseReport, restartSamples)
				if len(lines) == 0 {
					res.Passed = true
					res.Summary = "No cutting lines present to test mid-job restart."
					return res, 0, 0, false
				}
				clearanceZ := 5.0
				for _, axes := range baseReport.WorkBounds {
					if zExt, ok := axes["Z"]; ok && zExt.Max+2.0 > clearanceZ {
						clearanceZ = math.Ceil(zExt.Max + 2.0)
					}
				}
				tested := len(lines)
				passed := 0
				for _, ln := range lines {
					plan, rErr := gcode.BuildRestartProgram(program, ln, clearanceZ, 100.0)
					if rErr != nil {
						res.CriticalWarnings = append(res.CriticalWarnings, fmt.Sprintf("restart_failed: line %d build error (%v)", ln, rErr))
						continue
					}
					rep, iErr := gcode.Inspect([]byte(plan.Program), gcode.Setup{
						Units:            "mm",
						DistanceMode:     "G90",
						Plane:            "G17",
						CoordinateSystem: "G54",
						AllowMultiTool:   true,
						MachinePosition:  []float64{0, 0, clearanceZ},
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
					if iErr != nil {
						res.CriticalWarnings = append(res.CriticalWarnings, fmt.Sprintf("restart_failed: line %d inspect error (%v)", ln, iErr))
						continue
					}
					blockingIssues := 0
					for _, iss := range rep.Issues {
						if iss.Code != "tool_change" && iss.Code != "unknown_limits" {
							blockingIssues++
						}
					}
					if !rep.GeometryComplete || blockingIssues > 0 {
						res.CriticalWarnings = append(res.CriticalWarnings, fmt.Sprintf("restart_failed: line %d incomplete geometry or %d blocking issue(s)", ln, blockingIssues))
						continue
					}
					passed++
				}
				res.Passed = passed == tested
				if res.Passed {
					res.Summary = fmt.Sprintf("All %d/%d mid-job restart points generated valid self-contained programs.", passed, tested)
				} else {
					res.Summary = fmt.Sprintf("Only %d/%d mid-job restart points passed verification.", passed, tested)
				}
				return res, passed, tested, !res.Passed
			},
		},
	}

	maxWorkers := opts.MaxWorkers
	if maxWorkers <= 0 {
		maxWorkers = runtime.GOMAXPROCS(0)
	}
	if maxWorkers < 1 {
		maxWorkers = 1
	}
	if maxWorkers > len(specs) {
		maxWorkers = len(specs)
	}

	type scenarioOutcome struct {
		result        GauntletScenarioResult
		restartOK     int
		restartTested int
		hardBlocker   bool
	}
	outcomes := make([]scenarioOutcome, len(specs))
	jobs := make(chan scenarioSpec, len(specs))
	var wg sync.WaitGroup
	for w := 0; w < maxWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for sp := range jobs {
				res, rOK, rTest, blocker := sp.run()
				outcomes[sp.index] = scenarioOutcome{
					result:        res,
					restartOK:     rOK,
					restartTested: rTest,
					hardBlocker:   blocker,
				}
			}
		}()
	}
	for _, sp := range specs {
		jobs <- sp
	}
	close(jobs)
	wg.Wait()

	scorecard := PreFlightSurvivalScorecard{
		TotalScenarios: len(outcomes),
		Scenarios:      make([]GauntletScenarioResult, len(outcomes)),
		TopRisks:       []string{},
	}
	riskSeen := map[string]bool{}
	baselineHardBlock := false
	restartFailed := false

	for i, out := range outcomes {
		r := out.result
		scorecard.Scenarios[i] = r
		if r.Passed {
			scorecard.PassedScenarios++
		}
		if r.PeakPowerW > scorecard.WorstPeakPowerW {
			scorecard.WorstPeakPowerW = r.PeakPowerW
		}
		if r.PeakForceN > scorecard.WorstPeakForceN {
			scorecard.WorstPeakForceN = r.PeakForceN
		}
		if r.DeflectionMM > scorecard.WorstDeflectionMM {
			scorecard.WorstDeflectionMM = r.DeflectionMM
		}
		if r.ChatterRisk > scorecard.WorstChatterRisk {
			scorecard.WorstChatterRisk = r.ChatterRisk
		}
		scorecard.RestartableCount += out.restartOK
		scorecard.RestartTestedCount += out.restartTested
		if i == 0 && out.hardBlocker {
			baselineHardBlock = true
		}
		if out.restartTested > 0 && out.restartOK < out.restartTested {
			restartFailed = true
		}
		for _, warn := range r.CriticalWarnings {
			label := fmt.Sprintf("[%s] %s", r.Name, warn)
			if !riskSeen[label] && len(scorecard.TopRisks) < 8 {
				riskSeen[label] = true
				scorecard.TopRisks = append(scorecard.TopRisks, label)
			}
		}
	}

	if scorecard.TotalScenarios > 0 {
		scorecard.SurvivalRatePct = math.Round((float64(scorecard.PassedScenarios)/float64(scorecard.TotalScenarios))*1000) / 10
	}

	switch {
	case baselineHardBlock || restartFailed || scorecard.SurvivalRatePct < 60.0:
		scorecard.Verdict = "blocked"
	case scorecard.PassedScenarios == scorecard.TotalScenarios && len(scorecard.TopRisks) == 0:
		scorecard.Verdict = "ready"
	default:
		scorecard.Verdict = "review_warnings"
	}

	scorecard.DurationMS = time.Since(start).Milliseconds()
	return scorecard, nil
}

// ParetoOptions configures autonomous multi-objective CAM optimization.
type ParetoOptions struct {
	Material        string               `json:"material,omitempty"`
	Tools           map[int]CutTool      `json:"tools,omitempty"`
	DefaultTool     CutTool              `json:"default_tool,omitempty"`
	Calibrations    []CuttingCalibration `json:"calibrations,omitempty"`
	ResolutionMM    float64              `json:"resolution_mm,omitempty"`
	EnableRPMTuning bool                 `json:"enable_rpm_tuning,omitempty"`
	MaxWorkers      int                  `json:"max_workers,omitempty"`
}

// ParetoCandidate represents one evaluated CAM optimization strategy on the speed/finish/chatter frontier.
type ParetoCandidate struct {
	ID                   string         `json:"id"`
	Label                string         `json:"label"`
	Description          string         `json:"description"`
	CycleTimeSec         float64        `json:"cycle_time_sec"`
	TimeSavingsPct       float64        `json:"time_savings_pct"`
	PeakForceN           float64        `json:"peak_force_n"`
	PeakPowerW           float64        `json:"peak_power_w"`
	PeakDeflectionMM     float64        `json:"peak_deflection_mm"`
	WarningCount         int            `json:"warning_count"`
	CriticalWarningCount int            `json:"critical_warning_count"`
	StabilityMargin      float64        `json:"stability_margin"`
	ParetoOptimal        bool           `json:"pareto_optimal"`
	TunedRPMs            map[int]int    `json:"tuned_rpms,omitempty"`
	OptimizedProgram     string         `json:"optimized_program,omitempty"`
	TradeoffSummary      string         `json:"tradeoff_summary"`
}

// ParetoOptimizationReport holds all evaluated Pareto candidates and the recommended program.
type ParetoOptimizationReport struct {
	Material                 string            `json:"material"`
	BaselineCycleTimeSec     float64           `json:"baseline_cycle_time_sec"`
	BaselinePeakForceN       float64           `json:"baseline_peak_force_n"`
	BaselinePeakPowerW       float64           `json:"baseline_peak_power_w"`
	BaselinePeakDeflectionMM float64           `json:"baseline_peak_deflection_mm"`
	BaselineWarningCount     int               `json:"baseline_warning_count"`
	Candidates               []ParetoCandidate `json:"candidates"`
	RecommendedID            string            `json:"recommended_id"`
	Summary                  string            `json:"summary"`
	DurationMS               int64             `json:"duration_ms"`
}

// rewriteProgramRPMsForStability rewrites spindle S-words outside comments to the
// stability-lobe sweet-spot RPM for the active tool whenever doing so increases
// stable axial depth by at least 10%. Geometry words are never altered.
func rewriteProgramRPMsForStability(program []byte, lobeMap map[int]StabilityLobeReport) ([]byte, map[int]int) {
	lines := strings.Split(string(program), "\n")
	activeTool := 0
	tuned := map[int]int{}
	changed := false

	for i, raw := range lines {
		lineNoCR := strings.TrimSuffix(raw, "\r")
		hasCR := len(lineNoCR) < len(raw)

		// Split code from trailing semicolon comment.
		codePart := lineNoCR
		commentPart := ""
		if idx := strings.IndexByte(codePart, ';'); idx >= 0 {
			commentPart = codePart[idx:]
			codePart = codePart[:idx]
		}
		// Avoid editing parenthesized comments by stripping them temporarily for tool detection.
		stripped := stripParenComments(codePart)
		if m := toolSelectWordRe.FindStringSubmatch(stripped); len(m) == 2 {
			if tNum, err := strconv.Atoi(m[1]); err == nil && tNum > 0 {
				activeTool = tNum
			}
		}
		// Only adjust S-words when a spindle speed command is present outside comments.
		if !spindleSpeedWordRe.MatchString(stripped) {
			continue
		}
		rep, ok := lobeMap[activeTool]
		if !ok {
			rep = lobeMap[0]
		}
		if rep.RecommendedRPM < 6000 {
			continue
		}

		// Replace S-word only outside parenthesized comments.
		newCode := replaceSWordOutsideParens(codePart, func(curRPM float64) (float64, bool) {
			if curRPM < 5000 {
				return curRPM, false
			}
			curDOC := stableDOCAtRPM(rep, curRPM)
			bestDOC := stableDOCAtRPM(rep, rep.RecommendedRPM)
			if bestDOC >= curDOC*1.10 && math.Abs(rep.RecommendedRPM-curRPM) >= 150 {
				tuned[activeTool] = int(math.Round(rep.RecommendedRPM))
				changed = true
				return rep.RecommendedRPM, true
			}
			return curRPM, false
		})
		if hasCR {
			lines[i] = newCode + commentPart + "\r"
		} else {
			lines[i] = newCode + commentPart
		}
	}
	if !changed {
		return program, nil
	}
	return []byte(strings.Join(lines, "\n")), tuned
}

func stripParenComments(s string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				b.WriteByte(s[i])
			}
		}
	}
	return b.String()
}

func replaceSWordOutsideParens(code string, fn func(curRPM float64) (float64, bool)) string {
	var out strings.Builder
	depth := 0
	i := 0
	for i < len(code) {
		ch := code[i]
		if ch == '(' {
			depth++
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			out.WriteByte(ch)
			i++
			continue
		}
		if depth == 0 && (ch == 'S' || ch == 's') {
			// Ensure word boundary before S.
			prevOK := i == 0 || code[i-1] == ' ' || code[i-1] == '\t' || (code[i-1] >= '0' && code[i-1] <= '9')
			j := i + 1
			for j < len(code) && ((code[j] >= '0' && code[j] <= '9') || code[j] == '.') {
				j++
			}
			if prevOK && j > i+1 {
				if val, err := strconv.ParseFloat(code[i+1:j], 64); err == nil {
					if repl, ok := fn(val); ok {
						out.WriteString(fmt.Sprintf("S%.0f", repl))
						i = j
						continue
					}
				}
			}
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func countWarnings(wc map[string]int) (total int, critical int) {
	for code, cnt := range wc {
		total += cnt
		if isBlockingHazardCode(code) || code == "steep_tight_helix" || code == "excessive_plunge_rate" || code == "depth_exceeds_flute_length" {
			critical += cnt
		}
	}
	return total, critical
}

// OptimizeProgramPareto evaluates multiple distinct CAM optimization strategies
// (fastest_safe, balanced, mirror_quiet, chatter_tuned) in parallel using OptimizeGCodeFeeds,
// SimulateCut, and ComputeStabilityLobes, returning the full Pareto tradeoff frontier.
func OptimizeProgramPareto(setup Setup, program []byte, fp MachineFingerprint, opts ParetoOptions) (ParetoOptimizationReport, error) {
	start := time.Now()
	if len(program) == 0 {
		return ParetoOptimizationReport{}, errors.New("program is required for Pareto optimization")
	}
	matLimits, err := resolveMaterial(opts.Material)
	if err != nil {
		return ParetoOptimizationReport{}, err
	}
	normFP := normalizeMachineFingerprint(fp)

	resMM := opts.ResolutionMM
	if resMM <= 0 {
		resMM = 0.75
	}

	baseSimOpts := CutSimOptions{
		ResolutionMM: resMM,
		Material:     matLimits.Name,
		DefaultTool:  opts.DefaultTool,
		Tools:        cloneToolMap(opts.Tools),
		Calibrations: opts.Calibrations,
		MaxSnapshots: 0,
		AllMoveStats: true,
	}
	baseSim, err := SimulateCut(setup, program, baseSimOpts)
	if err != nil {
		return ParetoOptimizationReport{}, err
	}
	baseWarnings, _ := countWarnings(baseSim.WarningCounts)

	lobeMap := buildStabilityLookup(normFP, opts.Tools, opts.DefaultTool, matLimits.Name, opts.Calibrations)
	rpmTunedProg, tunedRPMs := rewriteProgramRPMsForStability(program, lobeMap)

	baseMaxForce := defaultMaterialMaxForceN[matLimits.Name]
	if baseMaxForce <= 0 {
		baseMaxForce = 28.0
	}

	type strategy struct {
		id          string
		label       string
		description string
		tuneRPM     bool
		opt         FeedOptimizeOptions
	}
	strategies := []strategy{
		{
			id:          "fastest_safe",
			label:       "Fastest Safe",
			description: "Maximizes MRR and cycle-time savings within Carvera Air force/power limits with stability-lobe RPM tuning.",
			tuneRPM:     true,
			opt: FeedOptimizeOptions{
				Material:            matLimits.Name,
				MaxForceN:           math.Round(baseMaxForce*1.25*10) / 10,
				MaxDeflectionMM:     0.032,
				MaxPowerW:           172.0,
				CornerEngagementDeg: 115.0,
				MinFeedScale:        0.30,
				MaxFeedScale:        1.75,
				Calibrations:        opts.Calibrations,
			},
		},
		{
			id:          "balanced",
			label:       "Balanced",
			description: "Standard Carvera Air limits balancing cycle speed, dimensional accuracy, and tool life.",
			tuneRPM:     opts.EnableRPMTuning,
			opt: FeedOptimizeOptions{
				Material:            matLimits.Name,
				MaxForceN:           baseMaxForce,
				MaxDeflectionMM:     0.025,
				MaxPowerW:           155.0,
				CornerEngagementDeg: 105.0,
				MinFeedScale:        0.25,
				MaxFeedScale:        1.35,
				Calibrations:        opts.Calibrations,
			},
		},
		{
			id:          "mirror_quiet",
			label:       "Mirror Quiet",
			description: "Tight force and deflection ceilings for low-chatter acoustics and mirror surface finish.",
			tuneRPM:     opts.EnableRPMTuning,
			opt: FeedOptimizeOptions{
				Material:            matLimits.Name,
				MaxForceN:           math.Round(baseMaxForce*0.64*10) / 10,
				MaxDeflectionMM:     0.014,
				MaxPowerW:           120.0,
				CornerEngagementDeg: 95.0,
				MinFeedScale:        0.20,
				MaxFeedScale:        1.10,
				Calibrations:        opts.Calibrations,
			},
		},
		{
			id:          "chatter_tuned",
			label:       "Chatter Tuned",
			description: "Shifts spindle RPM into analytical stability-lobe sweet spots with controlled deflection.",
			tuneRPM:     true,
			opt: FeedOptimizeOptions{
				Material:            matLimits.Name,
				MaxForceN:           math.Round(baseMaxForce*0.86*10) / 10,
				MaxDeflectionMM:     0.020,
				MaxPowerW:           145.0,
				CornerEngagementDeg: 100.0,
				MinFeedScale:        0.25,
				MaxFeedScale:        1.30,
				Calibrations:        opts.Calibrations,
			},
		},
	}

	maxWorkers := opts.MaxWorkers
	if maxWorkers <= 0 {
		maxWorkers = runtime.GOMAXPROCS(0)
	}
	if maxWorkers < 1 {
		maxWorkers = 1
	}
	if maxWorkers > len(strategies) {
		maxWorkers = len(strategies)
	}

	type candOut struct {
		cand ParetoCandidate
		err  error
	}
	outs := make([]candOut, len(strategies))
	type task struct {
		idx int
		st  strategy
	}
	ch := make(chan task, len(strategies))
	var wg sync.WaitGroup
	for w := 0; w < maxWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tk := range ch {
				st := tk.st
				srcProg := program
				var usedRPMs map[int]int
				if st.tuneRPM && len(tunedRPMs) > 0 {
					srcProg = rpmTunedProg
					usedRPMs = make(map[int]int, len(tunedRPMs))
					for k, v := range tunedRPMs {
						usedRPMs[k] = v
					}
				}
				simOpts := CutSimOptions{
					ResolutionMM: resMM,
					Material:     matLimits.Name,
					DefaultTool:  opts.DefaultTool,
					Tools:        cloneToolMap(opts.Tools),
					Calibrations: opts.Calibrations,
					MaxSnapshots: 0,
					AllMoveStats: true,
				}
				optRes, optErr := OptimizeGCodeFeeds(cloneSetupForPerturbation(setup), srcProg, simOpts, st.opt)
				if optErr != nil {
					outs[tk.idx] = candOut{err: optErr}
					continue
				}

				// Run full MoveStats simulation on optimized output for exact stability margin evaluation.
				afterSim := optRes.AfterSim
				if len(afterSim.MoveStats) == 0 {
					if fullSim, sErr := SimulateCut(cloneSetupForPerturbation(setup), []byte(optRes.OptimizedProgram), simOpts); sErr == nil {
						afterSim = fullSim
					}
				}
				warnCount, critCount := countWarnings(afterSim.WarningCounts)
				_, stabMargin := evaluateChatterRisk(afterSim, lobeMap)

				savingsPct := 0.0
				if baseSim.EstimatedSeconds > 0 {
					savingsPct = ((baseSim.EstimatedSeconds - afterSim.EstimatedSeconds) / baseSim.EstimatedSeconds) * 100.0
				}

				cand := ParetoCandidate{
					ID:                   st.id,
					Label:                st.label,
					Description:          st.description,
					CycleTimeSec:         math.Round(afterSim.EstimatedSeconds*10) / 10,
					TimeSavingsPct:       math.Round(savingsPct*10) / 10,
					PeakForceN:           math.Round(afterSim.PeakForceN*10) / 10,
					PeakPowerW:           math.Round(afterSim.PeakPowerW*10) / 10,
					PeakDeflectionMM:     math.Round(afterSim.PeakDeflectionMM*10000) / 10000,
					WarningCount:         warnCount,
					CriticalWarningCount: critCount,
					StabilityMargin:      stabMargin,
					TunedRPMs:            usedRPMs,
					OptimizedProgram:     optRes.OptimizedProgram,
				}
				timeDesc := fmt.Sprintf("%.1f%% faster", cand.TimeSavingsPct)
				if cand.TimeSavingsPct < 0 {
					timeDesc = fmt.Sprintf("%.1f%% slower for safety/finish", -cand.TimeSavingsPct)
				}
				cand.TradeoffSummary = fmt.Sprintf("%s: %.1fs (%s), peak %.1f N / %.1f W / %.4f mm defl, stability margin %.2fx, %d warning(s) (%d critical).",
					cand.Label, cand.CycleTimeSec, timeDesc, cand.PeakForceN, cand.PeakPowerW, cand.PeakDeflectionMM, cand.StabilityMargin, cand.WarningCount, cand.CriticalWarningCount)
				outs[tk.idx] = candOut{cand: cand}
			}
		}()
	}
	for i, st := range strategies {
		ch <- task{idx: i, st: st}
	}
	close(ch)
	wg.Wait()

	candidates := make([]ParetoCandidate, 0, len(outs))
	for _, o := range outs {
		if o.err != nil {
			return ParetoOptimizationReport{}, o.err
		}
		candidates = append(candidates, o.cand)
	}

	// Mark Pareto-optimal candidates across (min CycleTimeSec, min PeakForceN, min PeakDeflectionMM, max StabilityMargin, min CriticalWarningCount).
	for i := range candidates {
		dominated := false
		ci := candidates[i]
		for j, cj := range candidates {
			if i == j {
				continue
			}
			noWorse := cj.CycleTimeSec <= ci.CycleTimeSec+0.05 &&
				cj.PeakForceN <= ci.PeakForceN+0.05 &&
				cj.PeakDeflectionMM <= ci.PeakDeflectionMM+0.0002 &&
				cj.StabilityMargin >= ci.StabilityMargin-0.02 &&
				cj.CriticalWarningCount <= ci.CriticalWarningCount
			strictlyBetter := cj.CycleTimeSec < ci.CycleTimeSec-0.05 ||
				cj.PeakForceN < ci.PeakForceN-0.05 ||
				cj.PeakDeflectionMM < ci.PeakDeflectionMM-0.0002 ||
				cj.StabilityMargin > ci.StabilityMargin+0.02 ||
				cj.CriticalWarningCount < ci.CriticalWarningCount
			if noWorse && strictlyBetter {
				dominated = true
				break
			}
		}
		candidates[i].ParetoOptimal = !dominated
	}

	// Choose RecommendedID: prioritize zero critical warnings, solid stability margin, low deflection, and speed.
	bestIdx := 0
	bestScore := math.Inf(-1)
	for i, c := range candidates {
		score := 0.0
		score -= float64(c.CriticalWarningCount) * 100.0
		score -= float64(c.WarningCount) * 3.0
		score += math.Min(c.TimeSavingsPct, 40.0) * 0.8
		score += math.Min(c.StabilityMargin, 3.0) * 12.0
		score -= c.PeakDeflectionMM * 400.0
		if c.ID == "balanced" || c.ID == "chatter_tuned" {
			score += 2.0
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	rec := candidates[bestIdx]
	summary := fmt.Sprintf("Evaluated %d Pareto CAM strategies for %s; recommended %q (%.1fs vs %.1fs baseline, peak %.1f N, %.4f mm deflection, %.2fx stability margin).",
		len(candidates), matLimits.Name, rec.ID, rec.CycleTimeSec, baseSim.EstimatedSeconds, rec.PeakForceN, rec.PeakDeflectionMM, rec.StabilityMargin)

	return ParetoOptimizationReport{
		Material:                 matLimits.Name,
		BaselineCycleTimeSec:     math.Round(baseSim.EstimatedSeconds*10) / 10,
		BaselinePeakForceN:       math.Round(baseSim.PeakForceN*10) / 10,
		BaselinePeakPowerW:       math.Round(baseSim.PeakPowerW*10) / 10,
		BaselinePeakDeflectionMM: math.Round(baseSim.PeakDeflectionMM*10000) / 10000,
		BaselineWarningCount:     baseWarnings,
		Candidates:               candidates,
		RecommendedID:            rec.ID,
		Summary:                  summary,
		DurationMS:               time.Since(start).Milliseconds(),
	}, nil
}
