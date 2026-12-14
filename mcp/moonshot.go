package mcp

import (
	"context"
	"encoding/json"
	"math"
	"strings"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/workspace"
)

func (s *Server) registerMoonshotTools() {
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
			"tool_material":    map[string]any{"type": "string", "enum": []string{"carbide", "hss"}},
		},
	}

	materialEnum := []string{"aluminum_6061", "aluminum_7075", "brass", "delrin", "acrylic", "fr4", "hardwood"}

	// -------------------------------------------------------------------------
	// Cutting Physics Feed-Rate Optimization
	// -------------------------------------------------------------------------
	s.addTool(
		"optimize_gcode_feeds",
		"Simulate cutting force, deflection, spindle power, and engagement angle for a G-code program, rewrite per-line F words to keep moves within Carvera Air limits, and return before/after simulation metrics.",
		objSchema(map[string]any{
			"gcode": map[string]any{
				"type":        "string",
				"description": "G-code program text to optimize (optional if program_id is given).",
			},
			"program_id": map[string]any{
				"type":        "string",
				"description": "Optional CNCdeck DB program/job ID to load and optimize directly without passing inline G-code.",
			},
			"material": map[string]any{
				"type":        "string",
				"enum":        materialEnum,
				"description": "Stock material for Kienzle force and Carvera Air limits (default aluminum_6061).",
			},
			"max_cutting_force_n": map[string]any{
				"type":        "number",
				"description": "Target maximum tangential cutting force in Newtons.",
			},
			"max_deflection_mm": map[string]any{
				"type":        "number",
				"description": "Target maximum cantilever tool deflection in mm (default 0.025 mm).",
			},
			"max_spindle_power_w": map[string]any{
				"type":        "number",
				"description": "Target maximum spindle cutting power in Watts (default 160 W).",
			},
			"target_engagement_deg": map[string]any{
				"type":        "number",
				"description": "Engagement angle threshold in degrees above which corner deceleration applies (default 105 degrees).",
			},
			"min_feed_scale": map[string]any{
				"type":        "number",
				"description": "Minimum feed-rate scaling multiplier (0.10–1.00, default 0.25).",
			},
			"max_feed_scale": map[string]any{
				"type":        "number",
				"description": "Maximum feed-rate scaling multiplier for light passes (1.00–2.50, default 1.40).",
			},
			"cell_mm": map[string]any{
				"type":        "number",
				"description": "Dexel cell pitch in mm (0.15–2.0 mm, default 0.5 mm).",
			},
			"use_tool_library": map[string]any{
				"type":        "boolean",
				"description": "When true (default), populate cutting tools from the CNCdeck tool library.",
			},
			"use_learned_calibration": map[string]any{
				"type":        "boolean",
				"description": "When true (default), apply persisted empirical cutting calibrations matching material and physical tool geometry.",
			},
			"cutter": cutToolSchema,
			"tools": map[string]any{
				"type":                 "object",
				"description":          "Optional map of tool number strings to CutTool overrides.",
				"additionalProperties": cutToolSchema,
			},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				GCode                 string                    `json:"gcode"`
				Program               string                    `json:"program"`
				ProgramID             string                    `json:"program_id"`
				Material              string                    `json:"material"`
				MaxCuttingForceN      float64                   `json:"max_cutting_force_n"`
				MaxForceN             float64                   `json:"max_force_n"`
				MaxDeflectionMM       float64                   `json:"max_deflection_mm"`
				MaxSpindlePowerW      float64                   `json:"max_spindle_power_w"`
				MaxPowerW             float64                   `json:"max_power_w"`
				TargetEngagementDeg   float64                   `json:"target_engagement_deg"`
				CornerEngagementDeg   float64                   `json:"corner_engagement_deg"`
				MinFeedScale          float64                   `json:"min_feed_scale"`
				MaxFeedScale          float64                   `json:"max_feed_scale"`
				CellMM                float64                   `json:"cell_mm"`
				ResolutionMM          float64                   `json:"resolution_mm"`
				UseToolLibrary        *bool                     `json:"use_tool_library"`
				UseLearnedCalibration *bool                     `json:"use_learned_calibration"`
				Cutter                *workspace.CutTool        `json:"cutter"`
				Tools                 map[int]workspace.CutTool `json:"tools"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			program := args.GCode
			if program == "" {
				program = args.Program
			}
			if program == "" && strings.TrimSpace(args.ProgramID) != "" {
				_, data, err := s.ctrl.JobProgram(ctx, strings.TrimSpace(args.ProgramID))
				if err != nil {
					return toolErrMsg(err.Error())
				}
				program = string(data)
			}
			if program == "" {
				return toolErrMsg("gcode or program_id is required")
			}

			setup, err := s.ctrl.Workspace()
			if err != nil {
				return toolErrMsg(err.Error())
			}

			resMM := args.CellMM
			if resMM == 0 {
				resMM = args.ResolutionMM
			}
			simOpts, err := s.buildMoonshotSimOptions(resMM, args.Material, args.UseToolLibrary, args.Cutter, args.Tools)
			if err != nil {
				return toolErrMsg(err.Error())
			}

			maxForce := args.MaxCuttingForceN
			if maxForce == 0 {
				maxForce = args.MaxForceN
			}
			maxPower := args.MaxSpindlePowerW
			if maxPower == 0 {
				maxPower = args.MaxPowerW
			}
			cornerEng := args.TargetEngagementDeg
			if cornerEng == 0 {
				cornerEng = args.CornerEngagementDeg
			}

			optOpts := workspace.FeedOptimizeOptions{
				Material:            args.Material,
				MaxForceN:           maxForce,
				MaxDeflectionMM:     args.MaxDeflectionMM,
				MaxPowerW:           maxPower,
				CornerEngagementDeg: cornerEng,
				MinFeedScale:        args.MinFeedScale,
				MaxFeedScale:        args.MaxFeedScale,
			}
			if args.UseLearnedCalibration == nil || *args.UseLearnedCalibration {
				if cals, err := s.ctrl.CuttingCalibrations(); err == nil && len(cals) > 0 {
					simOpts.Calibrations = cals
					optOpts.Calibrations = cals
				}
			}

			res, err := workspace.OptimizeGCodeFeeds(setup, []byte(program), simOpts, optOpts)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(res)
		},
	)

	// -------------------------------------------------------------------------
	// Multi-Op In-Process Stock Simulation (Op 1 -> Flip -> Op 2)
	// -------------------------------------------------------------------------
	s.addTool(
		"simulate_op2_flip",
		"Simulate Op 1 material removal, flip the two-sided in-process stock 180 degrees around X or Y, and simulate Op 2 to compute breakthrough cells, remaining part volume, and wall thickness extremes.",
		objSchema(map[string]any{
			"op1_gcode": map[string]any{
				"type":        "string",
				"description": "Op 1 G-code program text.",
			},
			"op2_gcode": map[string]any{
				"type":        "string",
				"description": "Op 2 G-code program text run after flipping the stock.",
			},
			"flip_axis": map[string]any{
				"type":        "string",
				"enum":        []string{"X", "Y"},
				"description": "Stock-local flip axis (\"X\" or \"Y\", default \"X\").",
			},
			"op2_z_offset_mm": map[string]any{
				"type":        "number",
				"description": "Optional Z shift in mm applied to the work origin for Op 2.",
			},
			"material": map[string]any{
				"type":        "string",
				"enum":        materialEnum,
				"description": "Stock material (default aluminum_6061).",
			},
			"cell_mm": map[string]any{
				"type":        "number",
				"description": "Dexel cell pitch in mm (0.15–2.0 mm, default 0.5 mm).",
			},
			"use_tool_library": map[string]any{
				"type":        "boolean",
				"description": "When true (default), populate cutting tools from the CNCdeck tool library.",
			},
			"cutter": cutToolSchema,
			"tools": map[string]any{
				"type":                 "object",
				"description":          "Optional map of tool number strings to CutTool overrides.",
				"additionalProperties": cutToolSchema,
			},
		}, "op1_gcode", "op2_gcode"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Op1GCode       string                    `json:"op1_gcode"`
				Op2GCode       string                    `json:"op2_gcode"`
				FlipAxis       string                    `json:"flip_axis"`
				Op2ZOffsetMM   float64                   `json:"op2_z_offset_mm"`
				Material       string                    `json:"material"`
				CellMM         float64                   `json:"cell_mm"`
				UseToolLibrary *bool                     `json:"use_tool_library"`
				Cutter         *workspace.CutTool        `json:"cutter"`
				Tools          map[int]workspace.CutTool `json:"tools"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Op1GCode == "" {
				return toolErrMsg("op1_gcode is required")
			}
			if args.Op2GCode == "" {
				return toolErrMsg("op2_gcode is required")
			}
			if math.IsNaN(args.Op2ZOffsetMM) || math.IsInf(args.Op2ZOffsetMM, 0) {
				return toolErrMsg("op2_z_offset_mm must be finite")
			}
			flipAxis := strings.TrimSpace(args.FlipAxis)
			if flipAxis == "" {
				flipAxis = "X"
			}

			setup, err := s.ctrl.Workspace()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			simOpts, err := s.buildMoonshotSimOptions(args.CellMM, args.Material, args.UseToolLibrary, args.Cutter, args.Tools)
			if err != nil {
				return toolErrMsg(err.Error())
			}

			op1Res, err := workspace.SimulateCut(setup, []byte(args.Op1GCode), simOpts)
			if err != nil {
				return toolErrMsg(err.Error())
			}

			ips := workspace.NewTwoSidedFromDexel(op1Res.Grid)
			flipped, err := workspace.FlipTwoSidedStock(ips, flipAxis)
			if err != nil {
				return toolErrMsg(err.Error())
			}

			op2Setup := setup
			if args.Op2ZOffsetMM != 0 {
				op2Setup.WorkOrigin.Position[2] += args.Op2ZOffsetMM
			}
			op2Res, err := workspace.SimulateOp2Cut(op2Setup, flipped, []byte(args.Op2GCode), simOpts)
			if err != nil {
				return toolErrMsg(err.Error())
			}

			return toolJSON(map[string]any{
				"op1":     op1Res,
				"flipped": flipped,
				"op2":     op2Res,
			})
		},
	)

	// -------------------------------------------------------------------------
	// G-Code XY Rotation
	// -------------------------------------------------------------------------
	s.addTool(
		"rotate_gcode_xy",
		"Rotate work-coordinate XY linear moves and G17 I/J arc center offsets counter-clockwise around an origin point by angle_degrees to compensate for probed stock skew.",
		objSchema(map[string]any{
			"gcode": map[string]any{
				"type":        "string",
				"description": "G-code program text to rotate.",
			},
			"origin_x": map[string]any{
				"type":        "number",
				"description": "Rotation pivot X coordinate in mm (default 0).",
			},
			"origin_y": map[string]any{
				"type":        "number",
				"description": "Rotation pivot Y coordinate in mm (default 0).",
			},
			"angle_degrees": map[string]any{
				"type":        "number",
				"description": "Counter-clockwise rotation angle in degrees (-360 to 360).",
			},
		}, "gcode", "angle_degrees"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				GCode        string  `json:"gcode"`
				OriginX      float64 `json:"origin_x"`
				OriginY      float64 `json:"origin_y"`
				AngleDegrees float64 `json:"angle_degrees"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.GCode == "" {
				return toolErrMsg("gcode is required")
			}
			rotated, report, err := gcode.RotateGCodeXY([]byte(args.GCode), args.OriginX, args.OriginY, args.AngleDegrees)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{
				"program": string(rotated),
				"report":  report,
			})
		},
	)

	// -------------------------------------------------------------------------
	// CamCraft Export Bundle
	// -------------------------------------------------------------------------
	s.addTool(
		"export_camcraft_context",
		"Export a CamCraft context bundle (machine.mch, tools.camtools, G54 fixture STL, and context.json) from local CNCdeck workspace and tool library state. When out_dir is provided, also writes the bundle files to disk.",
		objSchema(map[string]any{
			"out_dir": map[string]any{
				"type":        "string",
				"description": "Optional local directory path to write machine.mch, tools.camtools, fixtures-rev<N>.stl, and context.json.",
			},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				OutDir string `json:"out_dir"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			outDir := strings.TrimSpace(args.OutDir)
			if outDir != "" {
				pol, err := s.ctrl.Autonomy()
				if err != nil {
					return toolErrMsg(err.Error())
				}
				if pol.Level == carvera.AutonomyObserve {
					return toolErrMsg("export_camcraft_context with out_dir writes files to disk and is not permitted in observe autonomy mode; omit out_dir for read-only JSON export")
				}
			}
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}

			bundle, err := s.ctrl.ExportCamCraft(ctx)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			if outDir != "" {
				paths, err := carvera.WriteCamCraftBundle(outDir, bundle)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				return toolJSON(map[string]any{
					"context":          bundle.Context,
					"fixture_filename": bundle.Context.FixtureFilename,
					"fixture_summary":  bundle.FixtureSummary,
					"tool_count":       bundle.Context.ToolCount,
					"written_paths":    paths,
				})
			}
			return toolJSON(map[string]any{
				"context":            bundle.Context,
				"fixture_filename":   bundle.Context.FixtureFilename,
				"fixture_summary":    bundle.FixtureSummary,
				"tool_count":         bundle.Context.ToolCount,
				"machine_mch":        json.RawMessage(bundle.MachineMCH),
				"tools_camtools":     json.RawMessage(bundle.ToolsCamTools),
				"fixtures_stl_bytes": len(bundle.FixturesSTL),
			})
		},
	)

	// -------------------------------------------------------------------------
	// Visual Checkpoints
	// -------------------------------------------------------------------------
	s.addTool(
		"capture_visual_checkpoint",
		"Capture and persist a camera snapshot checkpoint using the server's configured shop camera URL along with current machine state and coordinates.",
		objSchema(map[string]any{
			"stage": map[string]any{
				"type":        "string",
				"enum":        []string{"pre_probe", "post_tool_change", "pre_start", "mid_cut", "completed", "manual"},
				"description": "Machining milestone stage (default \"manual\").",
			},
			"job_id": map[string]any{
				"type":        "string",
				"description": "Optional machining job ID to associate with this checkpoint.",
			},
			"setup_sheet_id": map[string]any{
				"type":        "string",
				"description": "Optional setup sheet ID to associate with this checkpoint.",
			},
			"operation_id": map[string]any{
				"type":        "string",
				"description": "Optional setup sheet operation ID to associate with this checkpoint.",
			},
			"notes": map[string]any{
				"type":        "string",
				"description": "Optional operator or agent notes (up to 1000 characters).",
			},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var req carvera.CaptureCheckpointRequest
			if err := decodeArgs(raw, &req); err != nil {
				return toolErrMsg(err.Error())
			}
			cameraURL := strings.TrimSpace(s.cameraURL)
			if cameraURL == "" {
				return toolErrMsg("camera snapshot URL is not configured on this server")
			}
			cp, err := s.ctrl.CaptureVisualCheckpoint(ctx, cameraURL, req)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(cp)
		},
	)

	s.addTool(
		"list_visual_checkpoints",
		"List persisted visual checkpoints ordered newest first, optionally filtered by job_id and limited to a maximum count.",
		objSchema(map[string]any{
			"job_id": map[string]any{
				"type":        "string",
				"description": "Optional job ID filter.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"description": "Optional maximum number of checkpoints to return.",
			},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID string `json:"job_id"`
				Limit *int   `json:"limit"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Limit != nil && *args.Limit <= 0 {
				return toolErrMsg("limit must be a positive integer")
			}
			list, err := s.ctrl.ListVisualCheckpoints(args.JobID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Limit != nil && len(list) > *args.Limit {
				list = list[:*args.Limit]
			}
			return toolJSON(list)
		},
	)

	// -------------------------------------------------------------------------
	// Daemon-Side Acoustic Chatter FFT Monitor
	// -------------------------------------------------------------------------
	s.addTool(
		"get_audio_chatter_status",
		"Return the daemon acoustic chatter FFT monitor status, active input source, spindle tooth-passing frequency, live chatter index, peak chatter frequency, auto-nudge count, and detected audio input devices.",
		objSchema(map[string]any{}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct{}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(s.ctrl.AudioStatus(ctx))
		},
	)

	s.addTool(
		"configure_audio_chatter",
		"Configure the daemon acoustic chatter FFT monitor (RPM fallback, flute count, auto-nudge M220 feed override, chatter threshold) and optionally start or stop non-file audio capture.",
		objSchema(map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"configure", "start", "stop"},
				"description": "Action to perform: configure (default), start, or stop.",
			},
			"input": map[string]any{
				"type":        "string",
				"description": "Optional non-file audio input device ID (for example avfoundation::0, alsa:default, or pulse:default). File inputs must be configured on the daemon command line.",
			},
			"rpm": map[string]any{
				"type":        "number",
				"description": "Optional fallback spindle RPM (500–60000) used when live spindle telemetry is idle.",
			},
			"flutes": map[string]any{
				"type":        "integer",
				"description": "Optional fallback cutter flute count (1–12) used when the active tool has no flute count in the tool library.",
			},
			"auto_nudge": map[string]any{
				"type":        "boolean",
				"description": "When true, steps feed override down by 10% via M220 (down to 50%) when sustained chatter exceeds the threshold.",
			},
			"chatter_threshold": map[string]any{
				"type":        "number",
				"description": "Optional chatter index threshold (10–100, default 62).",
			},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Action           string   `json:"action"`
				Input            string   `json:"input"`
				RPM              *float64 `json:"rpm"`
				Flutes           *int     `json:"flutes"`
				AutoNudge        *bool    `json:"auto_nudge"`
				ChatterThreshold *float64 `json:"chatter_threshold"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}

			action := strings.ToLower(strings.TrimSpace(args.Action))
			if action == "" {
				action = "configure"
			}
			if action != "configure" && action != "start" && action != "stop" {
				return toolErrMsg("action must be configure, start, or stop")
			}

			cur := s.ctrl.AudioStatus(ctx)
			cfg := carvera.AudioConfig{
				Input:            strings.TrimSpace(args.Input),
				RPM:              cur.RPM,
				Flutes:           cur.Flutes,
				AutoNudge:        cur.AutoNudge,
				ChatterThreshold: cur.ChatterThreshold,
			}
			if args.RPM != nil {
				cfg.RPM = *args.RPM
			}
			if args.Flutes != nil {
				cfg.Flutes = *args.Flutes
			}
			if args.AutoNudge != nil {
				cfg.AutoNudge = *args.AutoNudge
			}
			if args.ChatterThreshold != nil {
				cfg.ChatterThreshold = *args.ChatterThreshold
			}

			switch action {
			case "stop":
				s.ctrl.StopAudio()
				if args.RPM != nil || args.Flutes != nil || args.AutoNudge != nil || args.ChatterThreshold != nil || cfg.Input != "" {
					if _, err := s.ctrl.UpdateAudioConfig(cfg); err != nil {
						return toolErrMsg(err.Error())
					}
				}
				return toolJSON(s.ctrl.AudioStatus(ctx))
			case "start":
				if args.AutoNudge != nil {
					if _, err := s.ctrl.UpdateAudioConfig(carvera.AudioConfig{
						RPM:              cfg.RPM,
						Flutes:           cfg.Flutes,
						AutoNudge:        *args.AutoNudge,
						ChatterThreshold: cfg.ChatterThreshold,
					}); err != nil {
						return toolErrMsg(err.Error())
					}
				}
				st, err := s.ctrl.StartAudio(ctx, cfg, false)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				return toolJSON(st)
			default:
				st, err := s.ctrl.UpdateAudioConfig(cfg)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				return toolJSON(st)
			}
		},
	)
}

func (s *Server) buildMoonshotSimOptions(
	resolutionMM float64,
	material string,
	useToolLibrary *bool,
	defaultTool *workspace.CutTool,
	explicitTools map[int]workspace.CutTool,
) (workspace.CutSimOptions, error) {
	opts := workspace.CutSimOptions{
		ResolutionMM: resolutionMM,
		Material:     material,
	}
	if defaultTool != nil {
		opts.DefaultTool = *defaultTool
	}
	tools := make(map[int]workspace.CutTool)
	if useToolLibrary == nil || *useToolLibrary {
		libTools, err := s.ctrl.ListTools()
		if err != nil {
			return workspace.CutSimOptions{}, err
		}
		for _, td := range libTools {
			if ct, ok := moonshotCutToolFromLibrary(td); ok {
				tools[td.Number] = ct
			}
		}
	}
	for num, ct := range explicitTools {
		tools[num] = ct
	}
	if len(tools) > 0 {
		opts.Tools = tools
	}
	return opts, nil
}

func moonshotCutToolFromLibrary(td carvera.ToolDefinition) (workspace.CutTool, bool) {
	kind := strings.ToLower(strings.TrimSpace(td.Kind))
	switch kind {
	case "endmill", "ballnose", "chamfer", "vbit", "drill", "facemill", "threadmill":
	case "engraver":
		kind = "vbit"
	default:
		return workspace.CutTool{}, false
	}
	toolMat := "carbide"
	switch strings.ToLower(strings.TrimSpace(td.Material)) {
	case "hss", "steel":
		toolMat = "hss"
	}
	return workspace.CutTool{
		Number:         td.Number,
		Kind:           kind,
		DiameterMM:     td.DiameterMM,
		FluteLengthMM:  td.FluteLengthMM,
		StickoutMM:     td.StickoutMM,
		Flutes:         td.Flutes,
		CornerRadiusMM: td.CornerRadiusMM,
		TipAngleDeg:    td.TipAngleDeg,
		ToolMaterial:   toolMat,
	}, true
}
