package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func (s *Server) registerTwinTools() {
	cutToolSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"number":           map[string]any{"type": "integer"},
			"kind":             map[string]any{"type": "string", "enum": []string{"endmill", "ballnose", "chamfer", "vbit", "drill", "facemill", "threadmill"}},
			"diameter_mm":      map[string]any{"type": "number"},
			"flute_length_mm":  map[string]any{"type": "number"},
			"stickout_mm":      map[string]any{"type": "number"},
			"flutes":           map[string]any{"type": "integer"},
			"corner_radius_mm": map[string]any{"type": "number"},
			"tip_angle_deg":    map[string]any{"type": "number"},
			"tool_material":    map[string]any{"type": "string"},
		},
	}

	materialProp := map[string]any{
		"type":        "string",
		"enum":        []string{"aluminum_6061", "aluminum_7075", "brass", "delrin", "acrylic", "fr4", "hardwood"},
		"description": "Workpiece material preset (defaults to workspace stock material or aluminum_6061).",
	}

	// -------------------------------------------------------------------------
	// Digital Twin Dynamics, Stability Lobes, Virtual FAI, Gauntlet, Pareto & Shadow
	// (available on both real hardware and simulator)
	// -------------------------------------------------------------------------

	s.addTool(
		"get_machine_fingerprint",
		"Read the self-calibrating Carvera Air physical dynamics fingerprint (empirical no-load PWM curve, max_pwm ceiling, spindle thermal rate, structural resonance modes, and stiffness).",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			return toolJSON(s.ctrl.MachineFingerprint())
		},
	)

	s.addTool(
		"calibrate_machine_fingerprint",
		"Recalibrate and persist the Carvera Air physical dynamics fingerprint from all stored flight recordings and post-run analyses.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			fp, err := s.ctrl.CalibrateMachineFingerprint()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(fp)
		},
	)

	s.addTool(
		"predict_stability_lobes",
		"Compute chatter stability lobes and recommended chatter-free spindle RPM / axial DOC windows for a tool, stickout, and material using the calibrated Carvera Air structural modes.",
		objSchema(map[string]any{
			"tool_number": map[string]any{"type": "integer", "description": "Tool library number (e.g. 1 or 11). Ignored when explicit tool is provided."},
			"tool":        cutToolSchema,
			"material":    materialProp,
			"rpm_min":     map[string]any{"type": "number", "description": "Minimum RPM to evaluate (default 5000)."},
			"rpm_max":     map[string]any{"type": "number", "description": "Maximum RPM to evaluate (default 13000, Carvera Air firmware ceiling)."},
			"step_rpm":    map[string]any{"type": "number", "description": "RPM sweep step size (default 250)."},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				ToolNumber int                `json:"tool_number"`
				Tool       *workspace.CutTool `json:"tool"`
				Material   string             `json:"material"`
				RPMMin     float64            `json:"rpm_min"`
				RPMMax     float64            `json:"rpm_max"`
				StepRPM    float64            `json:"step_rpm"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}

			var tool workspace.CutTool
			if args.Tool != nil {
				tool = *args.Tool
			} else if args.ToolNumber > 0 {
				td, err := s.ctrl.GetTool(args.ToolNumber)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				ct, ok := carvera.CutToolFromDefinition(td)
				if !ok {
					return toolErrMsg(fmt.Sprintf("tool T%d is not a cutting tool", args.ToolNumber))
				}
				tool = ct
			} else if libTools, err := s.ctrl.ListTools(); err == nil {
				for _, td := range libTools {
					if ct, ok := carvera.CutToolFromDefinition(td); ok {
						tool = ct
						break
					}
				}
			}

			material := strings.TrimSpace(args.Material)
			if material == "" {
				if setup, err := s.ctrl.Workspace(); err == nil {
					material = resolveMCPTwinMaterial("", setup)
				} else {
					material = "aluminum_6061"
				}
			}

			fp := s.ctrl.MachineFingerprint()
			cals, _ := s.ctrl.CuttingCalibrations()
			report := workspace.ComputeStabilityLobesWithCalibrations(fp, tool, material, args.RPMMin, args.RPMMax, args.StepRPM, cals)
			return toolJSON(report)
		},
	)

	s.addTool(
		"run_virtual_fai",
		"Run a Monte Carlo Virtual First-Article Inspection (Virtual FAI) before cutting to predict feature dimensions, 95% confidence intervals, Cpk/pass probability, and dominant error contributors (deflection, thermal drift, probe/TLO stackup).",
		objSchema(map[string]any{
			"program":          map[string]any{"type": "string", "description": "Inline G-code program text (optional when program_id is supplied)."},
			"program_id":       map[string]any{"type": "string", "description": "CNCdeck DB program/job ID to evaluate."},
			"material":         materialProp,
			"resolution_mm":    map[string]any{"type": "number", "description": "Dexel simulation grid resolution in mm (default 0.5)."},
			"use_tool_library": map[string]any{"type": "boolean", "description": "Load tools from CNCdeck tool library before applying explicit tools overrides (default true)."},
			"default_tool":     cutToolSchema,
			"tools": map[string]any{
				"type":                 "object",
				"description":          "Optional map of tool number strings to CutTool overrides.",
				"additionalProperties": cutToolSchema,
			},
			"features": map[string]any{
				"type":        "array",
				"description": "Features to inspect virtually against tolerance bands.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":               map[string]any{"type": "string"},
						"kind":               map[string]any{"type": "string", "enum": []string{"bore", "boss", "slot", "height", "wall"}},
						"nominal_mm":         map[string]any{"type": "number"},
						"tolerance_plus_mm":  map[string]any{"type": "number"},
						"tolerance_minus_mm": map[string]any{"type": "number"},
						"position_mm": map[string]any{
							"type":     "array",
							"items":    map[string]any{"type": "number"},
							"minItems": 3,
							"maxItems": 3,
						},
						"op2_flip": map[string]any{"type": "boolean"},
					},
					"required": []string{"name", "kind", "nominal_mm"},
				},
			},
			"trials": map[string]any{"type": "integer", "minimum": 10, "maximum": 2000, "description": "Monte Carlo trial count (default 200)."},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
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
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}

			setup, err := s.ctrl.WorkspaceForSimulation()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			program, err := s.resolveMCPTwinProgram(ctx, args.Program, args.ProgramID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			tools, err := s.resolveMCPTwinTools(args.UseToolLibrary, args.Tools)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			material := resolveMCPTwinMaterial(args.Material, setup)
			cals, _ := s.ctrl.CuttingCalibrations()

			simOpts := workspace.CutSimOptions{
				ResolutionMM: args.ResolutionMM,
				Material:     material,
				Tools:        tools,
				Calibrations: cals,
			}
			if args.DefaultTool != nil {
				simOpts.DefaultTool = *args.DefaultTool
			}

			fp := s.ctrl.MachineFingerprint()
			rep, err := workspace.PredictVirtualFAI(setup, []byte(program), simOpts, fp, args.Features, args.Trials)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rep)
		},
	)

	s.addTool(
		"run_adversarial_gauntlet",
		"Run the 7-scenario Adversarial Pre-Flight Gauntlet (nominal baseline, saw-cut tall stock, uneven/skewed stock, oversized cutter runout, proud-collar TLO drift, helix chip-packing stress, and mid-job Restart-from-Line audit) against a G-code program.",
		objSchema(map[string]any{
			"program":          map[string]any{"type": "string", "description": "Inline G-code program text (optional when program_id is supplied)."},
			"program_id":       map[string]any{"type": "string", "description": "CNCdeck DB program/job ID to stress-test."},
			"material":         materialProp,
			"resolution_mm":    map[string]any{"type": "number", "description": "Dexel grid resolution in mm (default 0.5)."},
			"use_tool_library": map[string]any{"type": "boolean", "description": "Populate tools from CNCdeck tool library (default true)."},
			"default_tool":     cutToolSchema,
			"tools": map[string]any{
				"type":                 "object",
				"description":          "Optional map of tool number strings to CutTool overrides.",
				"additionalProperties": cutToolSchema,
			},
			"restart_samples": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Number of mid-program restart lines to audit (default 3)."},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Program        string                    `json:"program"`
				ProgramID      string                    `json:"program_id"`
				Material       string                    `json:"material"`
				ResolutionMM   float64                   `json:"resolution_mm"`
				UseToolLibrary *bool                     `json:"use_tool_library"`
				DefaultTool    *workspace.CutTool        `json:"default_tool"`
				Tools          map[int]workspace.CutTool `json:"tools"`
				RestartSamples int                       `json:"restart_samples"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}

			setup, err := s.ctrl.WorkspaceForSimulation()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			program, err := s.resolveMCPTwinProgram(ctx, args.Program, args.ProgramID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			tools, err := s.resolveMCPTwinTools(args.UseToolLibrary, args.Tools)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			material := resolveMCPTwinMaterial(args.Material, setup)
			cals, _ := s.ctrl.CuttingCalibrations()
			fp := s.ctrl.MachineFingerprint()

			opts := workspace.GauntletOptions{
				Material:       material,
				Tools:          tools,
				ToolEnvelopes:  s.ctrl.AllToolEnvelopes(),
				Calibrations:   cals,
				Fingerprint:    &fp,
				ResolutionMM:   args.ResolutionMM,
				RestartSamples: args.RestartSamples,
			}
			if args.DefaultTool != nil {
				opts.DefaultTool = *args.DefaultTool
			}

			scorecard, err := workspace.RunPreFlightGauntlet(setup, []byte(program), opts)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(scorecard)
		},
	)

	s.addTool(
		"optimize_pareto_gcode",
		"Generate Fastest Safe, Balanced, Mirror Quiet, and Chatter Tuned Pareto-optimal G-code candidates using stability-lobe RPM tuning and OptiPath feed-rate shaping against the calibrated Carvera Air fingerprint. Use save_program to persist a chosen candidate.",
		objSchema(map[string]any{
			"program":           map[string]any{"type": "string", "description": "Inline G-code program text (optional when program_id is supplied)."},
			"program_id":        map[string]any{"type": "string", "description": "CNCdeck DB program/job ID to optimize."},
			"material":          materialProp,
			"resolution_mm":     map[string]any{"type": "number", "description": "Dexel simulation resolution in mm (default 0.5)."},
			"use_tool_library":  map[string]any{"type": "boolean", "description": "Populate tools from CNCdeck tool library (default true)."},
			"default_tool":      cutToolSchema,
			"tools":             map[string]any{"type": "object", "additionalProperties": cutToolSchema},
			"enable_rpm_tuning": map[string]any{"type": "boolean", "description": "Shift spindle S-words onto chatter-free stability lobes when beneficial (default true)."},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Program         string                    `json:"program"`
				ProgramID       string                    `json:"program_id"`
				Material        string                    `json:"material"`
				ResolutionMM    float64                   `json:"resolution_mm"`
				UseToolLibrary  *bool                     `json:"use_tool_library"`
				DefaultTool     *workspace.CutTool        `json:"default_tool"`
				Tools           map[int]workspace.CutTool `json:"tools"`
				EnableRPMTuning *bool                     `json:"enable_rpm_tuning"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}

			setup, err := s.ctrl.WorkspaceForSimulation()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			program, err := s.resolveMCPTwinProgram(ctx, args.Program, args.ProgramID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			tools, err := s.resolveMCPTwinTools(args.UseToolLibrary, args.Tools)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			material := resolveMCPTwinMaterial(args.Material, setup)
			cals, _ := s.ctrl.CuttingCalibrations()
			fp := s.ctrl.MachineFingerprint()

			enableRPM := true
			if args.EnableRPMTuning != nil {
				enableRPM = *args.EnableRPMTuning
			}
			opts := workspace.ParetoOptions{
				Material:        material,
				Tools:           tools,
				Calibrations:    cals,
				ResolutionMM:    args.ResolutionMM,
				EnableRPMTuning: enableRPM,
			}
			if args.DefaultTool != nil {
				opts.DefaultTool = *args.DefaultTool
			}

			report, err := workspace.OptimizeProgramPareto(setup, []byte(program), fp, opts)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(report)
		},
	)

	s.addTool(
		"get_shadow_twin",
		"Read the live Shadow Twin expected-vs-actual divergence monitor for the currently running job (status: idle, in_sync, minor_drift, or diverging, plus sigma divergence and predicted vs measured load/RPM).",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			return toolJSON(s.ctrl.ShadowStatus())
		},
	)

	// -------------------------------------------------------------------------
	// Vacuum-Filtered Spindle Audio (post-run audio & video denoise)
	// -------------------------------------------------------------------------

	s.addTool(
		"filter_flight_audio",
		"Generate (or return cached) vacuum-filtered spindle audio WAV (and optionally remuxed MP4 video) for a recorded job segment using harmonic-protected spectral subtraction, returning file paths, HTTP URLs, and measured vacuum attenuation in dB.",
		objSchema(map[string]any{
			"job_id":        map[string]any{"type": "string", "description": "Completed job record ID."},
			"segment":       map[string]any{"type": "integer", "minimum": 0, "description": "Optional 0-based media segment index (omit for primary/default segment)."},
			"include_video": map[string]any{"type": "boolean", "description": "When true, also remux the recorded MP4 video with the vacuum-filtered spindle audio track."},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID        string `json:"job_id"`
				Segment      *int   `json:"segment"`
				IncludeVideo bool   `json:"include_video"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			jobID := strings.TrimSpace(args.JobID)
			if jobID == "" {
				return toolErrMsg("job_id is required")
			}
			segIdx := -1
			if args.Segment != nil {
				if *args.Segment < 0 {
					return toolErrMsg("segment must be a non-negative integer")
				}
				segIdx = *args.Segment
			}

			wavPath, stats, err := s.ctrl.EnsureSpindleFilteredAudio(jobID, segIdx)
			if err != nil {
				return toolErrMsg(err.Error())
			}

			segQuery := ""
			if segIdx >= 0 {
				segQuery = fmt.Sprintf("&seg=%d", segIdx)
			}
			out := map[string]any{
				"job_id":                   jobID,
				"segment":                  segIdx,
				"audio_path":               wavPath,
				"audio_url":                fmt.Sprintf("/telemetry/recordings/%s/audio?filter=spindle%s", jobID, segQuery),
				"noise_floor_reduction_db": stats.NoiseFloorReductionDB,
				"method":                   stats.Method,
				"stats":                    stats,
			}

			if args.IncludeVideo {
				mp4Path, vStats, fallback, vErr := s.ctrl.EnsureSpindleFilteredVideo(ctx, jobID, segIdx)
				if vErr != nil {
					out["video_error"] = vErr.Error()
				} else {
					out["video_path"] = mp4Path
					out["video_url"] = fmt.Sprintf("/telemetry/recordings/%s/video?filter=spindle%s", jobID, segQuery)
					out["video_fallback"] = fallback
					if !fallback {
						out["video_noise_floor_reduction_db"] = vStats.NoiseFloorReductionDB
					}
				}
			}
			return toolJSON(out)
		},
	)

	// -------------------------------------------------------------------------
	// Simulator Digital Twin & Chaos Lab Tools (simulator-only)
	// -------------------------------------------------------------------------

	s.addTool(
		"get_simulator_state",
		"Inspect the attached Carvera Air Digital Twin simulator state (profile, time scale, interlocks, active faults, virtual workpiece geometry, spindle physics, and flight replay status). Returns an error on real hardware.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			sim := s.ctrl.Simulator()
			if sim == nil {
				return toolErrMsg("simulator not attached")
			}
			return toolJSON(sim.ChaosSnapshot())
		},
	)

	s.addTool(
		"configure_simulator_faults",
		"Configure simulator Digital Twin profile (fast or carvera-air), time scale, physical interlocks (cover_open, emergency_stop), TLO shift, or uneven/skewed virtual workpiece geometry for agent-driven rehearsals. Simulator-only.",
		objSchema(map[string]any{
			"profile":           map[string]any{"type": "string", "enum": []string{"fast", "carvera-air", "carvera-air-2.2.0c"}},
			"time_scale":        map[string]any{"type": "number", "description": "Simulation speed multiplier (>0 to 1000)."},
			"cover_open":        map[string]any{"type": "boolean"},
			"emergency_stop":    map[string]any{"type": "boolean"},
			"tlo_shift_mm":      map[string]any{"type": "number", "description": "Persistent TLO shift in mm (±50 mm)."},
			"saw_cut_slope_x":   map[string]any{"type": "number", "description": "Virtual stock top slope along X (mm/mm, ±0.5)."},
			"saw_cut_slope_y":   map[string]any{"type": "number", "description": "Virtual stock top slope along Y (mm/mm, ±0.5)."},
			"saw_cut_ripple_mm": map[string]any{"type": "number", "description": "Virtual saw-cut surface ripple amplitude in mm (±10 mm)."},
			"skew_deg":          map[string]any{"type": "number", "description": "Virtual workpiece XY clamping skew in degrees (±45°)."},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			sim := s.ctrl.Simulator()
			if sim == nil {
				return toolErrMsg("simulator not attached")
			}
			if ok, res := s.gateAction(carvera.ActionUpload, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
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
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}

			if args.Profile != nil {
				switch strings.ToLower(strings.TrimSpace(*args.Profile)) {
				case "", "fast":
					sim.SetProfile(simulator.ProfileFastUnit)
				case "carvera-air", "carvera-air-2.2.0c":
					sim.SetProfile(simulator.ProfileCarveraAir220c)
					s.ctrl.SyncSimulatorWorkpiece()
				default:
					return toolErrMsg(fmt.Sprintf("unsupported simulator profile %q (use fast or carvera-air)", *args.Profile))
				}
			}
			if args.TimeScale != nil {
				ts := *args.TimeScale
				if math.IsNaN(ts) || math.IsInf(ts, 0) || ts <= 0 || ts > 1000 {
					return toolErrMsg("time_scale must be greater than 0 and at most 1000")
				}
				sim.SetTimeScale(ts)
			}
			if args.CoverOpen != nil {
				sim.SetCoverOpen(*args.CoverOpen)
			}
			if args.EmergencyStop != nil {
				sim.SetEmergencyStop(*args.EmergencyStop)
			}
			if args.TLOShiftMM != nil {
				d := *args.TLOShiftMM
				if math.IsNaN(d) || math.IsInf(d, 0) || math.Abs(d) > 50 {
					return toolErrMsg("tlo_shift_mm must be finite and within ±50 mm")
				}
				sim.InjectTLOShift(d)
			}
			if args.SawCutSlopeX != nil || args.SawCutSlopeY != nil || args.SawCutRippleMM != nil || args.SkewDeg != nil {
				if args.SawCutSlopeX != nil && (math.IsNaN(*args.SawCutSlopeX) || math.IsInf(*args.SawCutSlopeX, 0) || math.Abs(*args.SawCutSlopeX) > 0.5) {
					return toolErrMsg("saw_cut_slope_x must be finite and within ±0.5")
				}
				if args.SawCutSlopeY != nil && (math.IsNaN(*args.SawCutSlopeY) || math.IsInf(*args.SawCutSlopeY, 0) || math.Abs(*args.SawCutSlopeY) > 0.5) {
					return toolErrMsg("saw_cut_slope_y must be finite and within ±0.5")
				}
				if args.SawCutRippleMM != nil && (math.IsNaN(*args.SawCutRippleMM) || math.IsInf(*args.SawCutRippleMM, 0) || math.Abs(*args.SawCutRippleMM) > 10) {
					return toolErrMsg("saw_cut_ripple_mm must be finite and within ±10 mm")
				}
				if args.SkewDeg != nil && (math.IsNaN(*args.SkewDeg) || math.IsInf(*args.SkewDeg, 0) || math.Abs(*args.SkewDeg) > 45) {
					return toolErrMsg("skew_deg must be finite and within ±45 degrees")
				}
				snap := sim.ChaosSnapshot()
				wp := snap.Workpiece
				if wp == nil {
					s.ctrl.SyncSimulatorWorkpiece()
					snap = sim.ChaosSnapshot()
					wp = snap.Workpiece
				}
				if wp == nil {
					wp = &simulator.VirtualWorkpiece{BallRadius: 1.0}
				}
				if args.SawCutSlopeX != nil {
					wp.SawCutSlopeX = *args.SawCutSlopeX
				}
				if args.SawCutSlopeY != nil {
					wp.SawCutSlopeY = *args.SawCutSlopeY
				}
				if args.SawCutRippleMM != nil {
					wp.SawCutRippleMM = *args.SawCutRippleMM
				}
				if args.SkewDeg != nil {
					wp.SkewDeg = *args.SkewDeg
				}
				sim.SetVirtualWorkpiece(wp)
			}
			return toolJSON(sim.ChaosSnapshot())
		},
	)

	s.addTool(
		"inject_simulator_fault",
		"Inject a transient or latched Carvera Air fault into the simulator (wifi_drop, h41_stall, bogging, chatter, or tlo_shift) to test alarm recovery, watchdog responses, and reconnect paths. Simulator-only.",
		objSchema(map[string]any{
			"kind":         map[string]any{"type": "string", "enum": []string{"wifi_drop", "h41_stall", "bogging", "chatter", "tlo_shift"}},
			"duration_sec": map[string]any{"type": "number", "description": "Fault duration in seconds for wifi_drop, bogging, or chatter (0 to 600, default 5)."},
			"freq_hz":      map[string]any{"type": "number", "description": "Chatter resonance frequency in Hz (default 2400 Hz when kind=chatter)."},
			"delta_mm":     map[string]any{"type": "number", "description": "TLO offset shift in mm when kind=tlo_shift (±50 mm)."},
		}, "kind"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			sim := s.ctrl.Simulator()
			if sim == nil {
				return toolErrMsg("simulator not attached")
			}
			if ok, res := s.gateAction(carvera.ActionUpload, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Kind        string   `json:"kind"`
				DurationSec *float64 `json:"duration_sec"`
				FreqHz      float64  `json:"freq_hz"`
				DeltaMM     float64  `json:"delta_mm"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}

			parseDuration := func(defaultSec float64) (time.Duration, error) {
				if args.DurationSec == nil {
					return time.Duration(defaultSec * float64(time.Second)), nil
				}
				v := *args.DurationSec
				if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 600 {
					return 0, errors.New("duration_sec must be between 0 and 600 seconds")
				}
				return time.Duration(v * float64(time.Second)), nil
			}

			switch strings.ToLower(strings.TrimSpace(args.Kind)) {
			case "wifi_drop":
				dur, err := parseDuration(5.0)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				sim.DropWiFi(dur)
			case "h41_stall":
				sim.InjectHalt(simulator.HaltSpindleAlarm)
			case "bogging":
				dur, err := parseDuration(5.0)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				sim.InjectBogging(dur)
			case "chatter":
				dur, err := parseDuration(5.0)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				freq := args.FreqHz
				if freq == 0 && dur > 0 {
					freq = 2400.0
				}
				if math.IsNaN(freq) || math.IsInf(freq, 0) || freq < 0 || freq > 12000 {
					return toolErrMsg("freq_hz must be between 0 and 12000")
				}
				sim.InjectChatter(freq, dur)
			case "tlo_shift":
				if math.IsNaN(args.DeltaMM) || math.IsInf(args.DeltaMM, 0) || math.Abs(args.DeltaMM) > 50 {
					return toolErrMsg("delta_mm must be finite and within ±50 mm")
				}
				sim.InjectTLOShift(args.DeltaMM)
			default:
				return toolErrMsg("kind must be wifi_drop, h41_stall, bogging, chatter, or tlo_shift")
			}

			return toolJSON(sim.ChaosSnapshot())
		},
	)

	s.addTool(
		"power_cycle_simulator",
		"Simulate a physical power-cycle of the Carvera Air controller, clearing latched hardware alarms such as H:41 and resetting unhomed/volatile state. Simulator-only.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			sim := s.ctrl.Simulator()
			if sim == nil {
				return toolErrMsg("simulator not attached")
			}
			if ok, res := s.gateAction(carvera.ActionUpload, "", "", "", nil, nil); !ok {
				return res
			}
			sim.PowerCycle()
			return toolJSON(sim.ChaosSnapshot())
		},
	)

	s.addTool(
		"replay_flight_recording",
		"Replay a previously captured flight recording (telemetry + audio) through the Carvera Air simulator for deterministic watchdog and shadow-twin regression testing, or stop an active replay. Simulator-only.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Recorded job ID to replay (required unless stop=true)."},
			"speed":  map[string]any{"type": "number", "description": "Replay speed multiplier (0 to 500, default 1.0)."},
			"stop":   map[string]any{"type": "boolean", "description": "When true, stop any active flight replay."},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			sim := s.ctrl.Simulator()
			if sim == nil {
				return toolErrMsg("simulator not attached")
			}
			if ok, res := s.gateAction(carvera.ActionUpload, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID string  `json:"job_id"`
				Speed float64 `json:"speed"`
				Stop  bool    `json:"stop"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Stop {
				sim.StopReplay()
				return toolJSON(sim.ChaosSnapshot())
			}
			jobID := strings.TrimSpace(args.JobID)
			if jobID == "" {
				return toolErrMsg("job_id is required unless stop is true")
			}
			rec, err := s.ctrl.GetFlightRecording(jobID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			var wavBytes []byte
			if wavPath, _, mediaErr := s.ctrl.FlightMediaPath(jobID, "audio"); mediaErr == nil && wavPath != "" {
				if rawWAV, readErr := os.ReadFile(wavPath); readErr == nil {
					wavBytes = rawWAV
				}
			}
			speed := args.Speed
			if math.IsNaN(speed) || math.IsInf(speed, 0) || speed < 0 || speed > 500 {
				return toolErrMsg("speed must be between 0 and 500")
			}
			if speed == 0 {
				speed = 1.0
			}
			replayRec := carvera.FlightRecordingToReplay(rec, wavBytes)
			if err := sim.StartReplay(replayRec, speed); err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(sim.ChaosSnapshot())
		},
	)
}

func (s *Server) resolveMCPTwinProgram(ctx context.Context, inline, programID string) (string, error) {
	if strings.TrimSpace(inline) != "" {
		return inline, nil
	}
	if id := strings.TrimSpace(programID); id != "" {
		_, data, err := s.ctrl.JobProgram(ctx, id)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	return "", errors.New("program or program_id is required")
}

func (s *Server) resolveMCPTwinTools(useToolLibrary *bool, overrides map[int]workspace.CutTool) (map[int]workspace.CutTool, error) {
	tools := make(map[int]workspace.CutTool)
	if useToolLibrary == nil || *useToolLibrary {
		libTools, err := s.ctrl.ListTools()
		if err != nil {
			return nil, err
		}
		for _, td := range libTools {
			if ct, ok := carvera.CutToolFromDefinition(td); ok {
				tools[td.Number] = ct
			}
		}
	}
	for num, ct := range overrides {
		tools[num] = ct
	}
	return tools, nil
}

func resolveMCPTwinMaterial(explicit string, setup workspace.Setup) string {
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
