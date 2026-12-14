package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func (s Server) requireSimulator(w http.ResponseWriter) *simulator.Server {
	sim := s.Machine.Simulator()
	if sim == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":  "simulator not attached",
			"result": nil,
		})
		return nil
	}
	return sim
}

func (s Server) registerTwinRoutes(mux *http.ServeMux) {
	// -------------------------------------------------------------------------
	// Simulator Chaos, Fault Injection & Replay Routes (404 on real hardware)
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /simulator/state", func(w http.ResponseWriter, r *http.Request) {
		sim := s.requireSimulator(w)
		if sim == nil {
			return
		}
		respond(w, sim.ChaosSnapshot(), nil)
	})

	mux.HandleFunc("POST /simulator/faults", func(w http.ResponseWriter, r *http.Request) {
		sim := s.requireSimulator(w)
		if sim == nil {
			return
		}
		var q struct {
			Profile        *string  `json:"profile"`
			TimeScale      *float64 `json:"time_scale"`
			CoverOpen      *bool    `json:"cover_open"`
			EmergencyStop  *bool    `json:"emergency_stop"`
			TLOShiftMM     *float64 `json:"tlo_shift_mm"`
			SawCutSlopeX   *float64 `json:"saw_cut_slope_x"`
			SawCutSlopeY   *float64 `json:"saw_cut_slope_y"`
			SawCutRippleMM *float64 `json:"saw_cut_ripple_mm"`
			SkewDeg        *float64 `json:"skew_deg"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}

		if q.Profile != nil {
			switch strings.ToLower(strings.TrimSpace(*q.Profile)) {
			case "", "fast":
				sim.SetProfile(simulator.ProfileFastUnit)
			case "carvera-air", "carvera-air-2.2.0c":
				sim.SetProfile(simulator.ProfileCarveraAir220c)
				s.Machine.SyncSimulatorWorkpiece()
			default:
				respond(w, nil, fmt.Errorf("unsupported simulator profile %q (use fast or carvera-air)", *q.Profile))
				return
			}
		}

		if q.TimeScale != nil {
			ts := *q.TimeScale
			if math.IsNaN(ts) || math.IsInf(ts, 0) || ts <= 0 || ts > 1000 {
				respond(w, nil, errors.New("time_scale must be greater than 0 and at most 1000"))
				return
			}
			sim.SetTimeScale(ts)
		}

		if q.CoverOpen != nil {
			sim.SetCoverOpen(*q.CoverOpen)
		}
		if q.EmergencyStop != nil {
			sim.SetEmergencyStop(*q.EmergencyStop)
		}
		if q.TLOShiftMM != nil {
			d := *q.TLOShiftMM
			if math.IsNaN(d) || math.IsInf(d, 0) || math.Abs(d) > 50 {
				respond(w, nil, errors.New("tlo_shift_mm must be finite and within ±50 mm"))
				return
			}
			sim.InjectTLOShift(d)
		}

		if q.SawCutSlopeX != nil || q.SawCutSlopeY != nil || q.SawCutRippleMM != nil || q.SkewDeg != nil {
			if q.SawCutSlopeX != nil && (math.IsNaN(*q.SawCutSlopeX) || math.IsInf(*q.SawCutSlopeX, 0) || math.Abs(*q.SawCutSlopeX) > 0.5) {
				respond(w, nil, errors.New("saw_cut_slope_x must be finite and within ±0.5"))
				return
			}
			if q.SawCutSlopeY != nil && (math.IsNaN(*q.SawCutSlopeY) || math.IsInf(*q.SawCutSlopeY, 0) || math.Abs(*q.SawCutSlopeY) > 0.5) {
				respond(w, nil, errors.New("saw_cut_slope_y must be finite and within ±0.5"))
				return
			}
			if q.SawCutRippleMM != nil && (math.IsNaN(*q.SawCutRippleMM) || math.IsInf(*q.SawCutRippleMM, 0) || math.Abs(*q.SawCutRippleMM) > 10) {
				respond(w, nil, errors.New("saw_cut_ripple_mm must be finite and within ±10 mm"))
				return
			}
			if q.SkewDeg != nil && (math.IsNaN(*q.SkewDeg) || math.IsInf(*q.SkewDeg, 0) || math.Abs(*q.SkewDeg) > 45) {
				respond(w, nil, errors.New("skew_deg must be finite and within ±45 degrees"))
				return
			}

			snap := sim.ChaosSnapshot()
			wp := snap.Workpiece
			if wp == nil {
				s.Machine.SyncSimulatorWorkpiece()
				snap = sim.ChaosSnapshot()
				wp = snap.Workpiece
			}
			if wp == nil {
				wp = &simulator.VirtualWorkpiece{BallRadius: 1.0}
			}
			if q.SawCutSlopeX != nil {
				wp.SawCutSlopeX = *q.SawCutSlopeX
			}
			if q.SawCutSlopeY != nil {
				wp.SawCutSlopeY = *q.SawCutSlopeY
			}
			if q.SawCutRippleMM != nil {
				wp.SawCutRippleMM = *q.SawCutRippleMM
			}
			if q.SkewDeg != nil {
				wp.SkewDeg = *q.SkewDeg
			}
			sim.SetVirtualWorkpiece(wp)
		}

		respond(w, sim.ChaosSnapshot(), nil)
	})

	mux.HandleFunc("POST /simulator/power-cycle", func(w http.ResponseWriter, r *http.Request) {
		sim := s.requireSimulator(w)
		if sim == nil {
			return
		}
		sim.PowerCycle()
		respond(w, sim.ChaosSnapshot(), nil)
	})

	mux.HandleFunc("POST /simulator/inject", func(w http.ResponseWriter, r *http.Request) {
		sim := s.requireSimulator(w)
		if sim == nil {
			return
		}
		var q struct {
			Kind        string   `json:"kind"`
			DurationSec *float64 `json:"duration_sec"`
			FreqHz      float64  `json:"freq_hz"`
			DeltaMM     float64  `json:"delta_mm"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}

		parseDuration := func(defaultSec float64) (time.Duration, error) {
			if q.DurationSec == nil {
				return time.Duration(defaultSec * float64(time.Second)), nil
			}
			v := *q.DurationSec
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 600 {
				return 0, errors.New("duration_sec must be between 0 and 600 seconds")
			}
			return time.Duration(v * float64(time.Second)), nil
		}

		switch strings.ToLower(strings.TrimSpace(q.Kind)) {
		case "wifi_drop":
			dur, err := parseDuration(5.0)
			if err != nil {
				respond(w, nil, err)
				return
			}
			sim.DropWiFi(dur)
		case "h41_stall":
			sim.InjectHalt(simulator.HaltSpindleAlarm)
		case "bogging":
			dur, err := parseDuration(5.0)
			if err != nil {
				respond(w, nil, err)
				return
			}
			sim.InjectBogging(dur)
		case "chatter":
			dur, err := parseDuration(5.0)
			if err != nil {
				respond(w, nil, err)
				return
			}
			freq := q.FreqHz
			if freq == 0 && dur > 0 {
				freq = 2400.0
			}
			if math.IsNaN(freq) || math.IsInf(freq, 0) || freq < 0 || freq > 12000 {
				respond(w, nil, errors.New("freq_hz must be between 0 and 12000"))
				return
			}
			sim.InjectChatter(freq, dur)
		case "tlo_shift":
			if math.IsNaN(q.DeltaMM) || math.IsInf(q.DeltaMM, 0) || math.Abs(q.DeltaMM) > 50 {
				respond(w, nil, errors.New("delta_mm must be finite and within ±50 mm"))
				return
			}
			sim.InjectTLOShift(q.DeltaMM)
		default:
			respond(w, nil, errors.New("kind must be wifi_drop, h41_stall, bogging, chatter, or tlo_shift"))
			return
		}

		respond(w, sim.ChaosSnapshot(), nil)
	})

	mux.HandleFunc("POST /simulator/replay", func(w http.ResponseWriter, r *http.Request) {
		sim := s.requireSimulator(w)
		if sim == nil {
			return
		}
		var q struct {
			JobID string  `json:"job_id"`
			Speed float64 `json:"speed"`
			Stop  bool    `json:"stop"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		if q.Stop {
			sim.StopReplay()
			respond(w, sim.ChaosSnapshot(), nil)
			return
		}
		jobID := strings.TrimSpace(q.JobID)
		if jobID == "" {
			respond(w, nil, errors.New("job_id is required unless stop is true"))
			return
		}
		rec, err := s.Machine.GetFlightRecording(jobID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		var wavBytes []byte
		if wavPath, _, mediaErr := s.Machine.FlightMediaPath(jobID, "audio"); mediaErr == nil && wavPath != "" {
			if raw, readErr := os.ReadFile(wavPath); readErr == nil {
				wavBytes = raw
			}
		}
		speed := q.Speed
		if math.IsNaN(speed) || math.IsInf(speed, 0) || speed < 0 || speed > 500 {
			respond(w, nil, errors.New("speed must be between 0 and 500"))
			return
		}
		if speed == 0 {
			speed = 1.0
		}
		replayRec := carvera.FlightRecordingToReplay(rec, wavBytes)
		if err := sim.StartReplay(replayRec, speed); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, sim.ChaosSnapshot(), nil)
	})

	// -------------------------------------------------------------------------
	// Digital Twin Dynamics, Gauntlet, Pareto & Live Shadow Routes
	// (available on both real hardware and simulator)
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /twin/fingerprint", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.MachineFingerprint(), nil)
	})

	mux.HandleFunc("POST /twin/fingerprint/calibrate", func(w http.ResponseWriter, r *http.Request) {
		fp, err := s.Machine.CalibrateMachineFingerprint()
		respond(w, fp, err)
	})

	mux.HandleFunc("POST /twin/stability-lobes", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ToolNumber int                `json:"tool_number"`
			Tool       *workspace.CutTool `json:"tool"`
			Material   string             `json:"material"`
			RPMMin     float64            `json:"rpm_min"`
			RPMMax     float64            `json:"rpm_max"`
			StepRPM    float64            `json:"step_rpm"`
		}
		if err := decodeOptional(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}

		var tool workspace.CutTool
		if q.Tool != nil {
			tool = *q.Tool
		} else if q.ToolNumber > 0 {
			td, err := s.Machine.GetTool(q.ToolNumber)
			if err != nil {
				respond(w, nil, err)
				return
			}
			ct, ok := cutToolFromDefinition(td)
			if !ok {
				respond(w, nil, fmt.Errorf("tool T%d is not a cutting tool", q.ToolNumber))
				return
			}
			tool = ct
		} else if libTools, err := s.Machine.ListTools(); err == nil {
			for _, td := range libTools {
				if ct, ok := cutToolFromDefinition(td); ok {
					tool = ct
					break
				}
			}
		}

		material := strings.TrimSpace(q.Material)
		if material == "" {
			if setup, err := s.Machine.Workspace(); err == nil {
				material = resolveTwinMaterial("", setup)
			} else {
				material = "aluminum_6061"
			}
		}

		fp := s.Machine.MachineFingerprint()
		cals, _ := s.Machine.CuttingCalibrations()
		report := workspace.ComputeStabilityLobesWithCalibrations(fp, tool, material, q.RPMMin, q.RPMMax, q.StepRPM, cals)
		respond(w, report, nil)
	})

	mux.HandleFunc("POST /twin/virtual-fai", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Program        string                        `json:"program"`
			ProgramID      string                        `json:"program_id"`
			Material       string                        `json:"material"`
			ResolutionMM   float64                       `json:"resolution_mm"`
			UseToolLibrary *bool                         `json:"use_tool_library"`
			DefaultTool    *workspace.CutTool            `json:"default_tool"`
			Tools          map[int]workspace.CutTool     `json:"tools"`
			Features       []workspace.VirtualFAIFeature `json:"features"`
			Trials         int                           `json:"trials"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}

		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}
		program, err := s.resolveTwinProgram(r, q.Program, q.ProgramID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		tools, err := s.resolveTwinTools(q.UseToolLibrary, q.Tools)
		if err != nil {
			respond(w, nil, err)
			return
		}
		material := resolveTwinMaterial(q.Material, setup)
		cals, _ := s.Machine.CuttingCalibrations()

		simOpts := workspace.CutSimOptions{
			ResolutionMM: q.ResolutionMM,
			Material:     material,
			Tools:        tools,
			Calibrations: cals,
		}
		if q.DefaultTool != nil {
			simOpts.DefaultTool = *q.DefaultTool
		}

		fp := s.Machine.MachineFingerprint()
		rep, err := workspace.PredictVirtualFAI(setup, []byte(program), simOpts, fp, q.Features, q.Trials)
		respond(w, rep, err)
	})

	mux.HandleFunc("POST /twin/gauntlet", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Program        string                    `json:"program"`
			ProgramID      string                    `json:"program_id"`
			Material       string                    `json:"material"`
			ResolutionMM   float64                   `json:"resolution_mm"`
			UseToolLibrary *bool                     `json:"use_tool_library"`
			DefaultTool    *workspace.CutTool        `json:"default_tool"`
			Tools          map[int]workspace.CutTool `json:"tools"`
			RestartSamples int                       `json:"restart_samples"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}

		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}
		program, err := s.resolveTwinProgram(r, q.Program, q.ProgramID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		tools, err := s.resolveTwinTools(q.UseToolLibrary, q.Tools)
		if err != nil {
			respond(w, nil, err)
			return
		}
		material := resolveTwinMaterial(q.Material, setup)
		cals, _ := s.Machine.CuttingCalibrations()
		fp := s.Machine.MachineFingerprint()

		opts := workspace.GauntletOptions{
			Material:       material,
			Tools:          tools,
			ToolEnvelopes:  s.Machine.AllToolEnvelopes(),
			Calibrations:   cals,
			Fingerprint:    &fp,
			ResolutionMM:   q.ResolutionMM,
			RestartSamples: q.RestartSamples,
		}
		if q.DefaultTool != nil {
			opts.DefaultTool = *q.DefaultTool
		}

		scorecard, err := workspace.RunPreFlightGauntlet(setup, []byte(program), opts)
		respond(w, scorecard, err)
	})

	mux.HandleFunc("POST /twin/pareto-optimize", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Program         string                    `json:"program"`
			ProgramID       string                    `json:"program_id"`
			Material        string                    `json:"material"`
			ResolutionMM    float64                   `json:"resolution_mm"`
			UseToolLibrary  *bool                     `json:"use_tool_library"`
			DefaultTool     *workspace.CutTool        `json:"default_tool"`
			Tools           map[int]workspace.CutTool `json:"tools"`
			EnableRPMTuning *bool                     `json:"enable_rpm_tuning"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}

		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}
		program, err := s.resolveTwinProgram(r, q.Program, q.ProgramID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		tools, err := s.resolveTwinTools(q.UseToolLibrary, q.Tools)
		if err != nil {
			respond(w, nil, err)
			return
		}
		material := resolveTwinMaterial(q.Material, setup)
		cals, _ := s.Machine.CuttingCalibrations()
		fp := s.Machine.MachineFingerprint()

		enableRPM := true
		if q.EnableRPMTuning != nil {
			enableRPM = *q.EnableRPMTuning
		}
		opts := workspace.ParetoOptions{
			Material:        material,
			Tools:           tools,
			Calibrations:    cals,
			ResolutionMM:    q.ResolutionMM,
			EnableRPMTuning: enableRPM,
		}
		if q.DefaultTool != nil {
			opts.DefaultTool = *q.DefaultTool
		}

		report, err := workspace.OptimizeProgramPareto(setup, []byte(program), fp, opts)
		respond(w, report, err)
	})

	mux.HandleFunc("GET /twin/shadow", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.ShadowStatus(), nil)
	})
}

func (s Server) resolveTwinProgram(r *http.Request, inline, programID string) (string, error) {
	if strings.TrimSpace(inline) != "" {
		return inline, nil
	}
	if id := strings.TrimSpace(programID); id != "" {
		_, data, err := s.Machine.JobProgram(r.Context(), id)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	return "", errors.New("program or program_id is required")
}

func (s Server) resolveTwinTools(useToolLibrary *bool, overrides map[int]workspace.CutTool) (map[int]workspace.CutTool, error) {
	tools := make(map[int]workspace.CutTool)
	if useToolLibrary == nil || *useToolLibrary {
		libTools, err := s.Machine.ListTools()
		if err != nil {
			return nil, err
		}
		for _, td := range libTools {
			if ct, ok := cutToolFromDefinition(td); ok {
				tools[td.Number] = ct
			}
		}
	}
	for num, ct := range overrides {
		tools[num] = ct
	}
	return tools, nil
}

func resolveTwinMaterial(explicit string, setup workspace.Setup) string {
	mat := strings.TrimSpace(explicit)
	if mat != "" {
		return mat
	}
	s := strings.ToLower(strings.TrimSpace(setup.Stock.Material))
	switch {
	case s == "aluminum_6061" || s == "aluminum_7075" || s == "brass" || s == "delrin" || s == "acrylic" || s == "fr4" || s == "hardwood":
		return s
	case strings.Contains(s, "7075"):
		return "aluminum_7075"
	case strings.Contains(s, "brass") || strings.Contains(s, "bronze"):
		return "brass"
	case strings.Contains(s, "delrin") || strings.Contains(s, "acetal"):
		return "delrin"
	case strings.Contains(s, "acrylic") || strings.Contains(s, "pmma"):
		return "acrylic"
	case strings.Contains(s, "fr4") || strings.Contains(s, "fr-4"):
		return "fr4"
	case strings.Contains(s, "wood") || strings.Contains(s, "mdf"):
		return "hardwood"
	default:
		return "aluminum_6061"
	}
}
