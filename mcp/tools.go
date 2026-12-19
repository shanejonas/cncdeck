package mcp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/workspace"
)

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolHandler func(ctx context.Context, args json.RawMessage) toolCallResult

type toolEntry struct {
	def     toolDefinition
	handler toolHandler
}

func (s *Server) addTool(name, description string, schema map[string]any, handler toolHandler) {
	if schema == nil {
		schema = map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		}
	}
	def := toolDefinition{
		Name:        name,
		Description: description,
		InputSchema: schema,
	}
	s.tools[name] = toolEntry{def: def, handler: handler}
	s.toolList = append(s.toolList, def)
}

func objSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	out := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func toolJSON(v any) toolCallResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return toolErrMsg("failed to serialize response: " + err.Error())
	}
	return toolCallResult{
		Content: []contentBlock{{Type: "text", Text: string(b)}},
	}
}

func toolErrJSON(v any) toolCallResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return toolErrMsg("failed to serialize error: " + err.Error())
	}
	return toolCallResult{
		Content: []contentBlock{{Type: "text", Text: string(b)}},
		IsError: true,
	}
}

func toolErrMsg(msg string) toolCallResult {
	return toolErrJSON(map[string]any{"error": msg})
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func randomIdempotencyKey(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

// gateAction evaluates the active autonomy policy for an MCP tool call.
// If the action is blocked or needs human approval, it returns (false, result)
// and automatically creates a pending proposal when approval is required.
func (s *Server) gateAction(action carvera.ActionClass, kind, title, summary string, payload any, jogDistanceMM *float64) (bool, toolCallResult) {
	decision, err := s.ctrl.EvaluateAutonomy(action, "mcp")
	if err != nil {
		return false, toolErrMsg(err.Error())
	}

	if jogDistanceMM != nil && decision.Allowed && !decision.RequiresApproval {
		policy, pErr := s.ctrl.Autonomy()
		if pErr != nil {
			return false, toolErrMsg(pErr.Error())
		}
		if math.Abs(*jogDistanceMM) > policy.MaxAgentJogMM {
			decision.Allowed = false
			decision.RequiresApproval = true
			decision.Code = carvera.DiagApprovalRequired
			decision.Reason = fmt.Sprintf("jog distance %.3f mm exceeds max_agent_jog_mm (%.3f mm); human operator approval required", math.Abs(*jogDistanceMM), policy.MaxAgentJogMM)
		}
	}

	if decision.RequiresApproval {
		var rawPayload json.RawMessage
		if payload != nil {
			b, mErr := json.Marshal(payload)
			if mErr != nil {
				return false, toolErrMsg("failed to serialize proposal payload: " + mErr.Error())
			}
			rawPayload = b
		}
		prop, cErr := s.ctrl.CreateProposal(carvera.ProposalRequest{
			Actor:   "mcp",
			Action:  action,
			Kind:    kind,
			Title:   title,
			Summary: summary,
			Payload: rawPayload,
		})
		if cErr != nil {
			return false, toolErrMsg(cErr.Error())
		}
		return false, toolJSON(map[string]any{
			"status":   "approval_required",
			"code":     decision.Code,
			"reason":   decision.Reason,
			"level":    decision.Level,
			"proposal": prop,
			"message":  "Pending human operator approval in CNCdeck UI or CLI",
		})
	}

	if !decision.Allowed {
		return false, toolErrJSON(map[string]any{
			"status": "autonomy_blocked",
			"code":   decision.Code,
			"reason": decision.Reason,
			"level":  decision.Level,
		})
	}

	return true, toolCallResult{}
}

func (s *Server) registerTools() {
	s.tools = make(map[string]toolEntry)
	s.toolList = nil

	// -------------------------------------------------------------------------
	// Observe / Read tools (ActionRead)
	// -------------------------------------------------------------------------

	s.addTool(
		"get_status",
		"Read current CNCdeck machine status, connection state, coordinates, and autonomy level.",
		objSchema(map[string]any{
			"refresh": map[string]any{
				"type":        "boolean",
				"description": "When true, queries the controller for a fresh live status report first.",
			},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Refresh bool `json:"refresh"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Refresh {
				v, err := s.ctrl.Refresh(ctx)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				return toolJSON(v)
			}
			return toolJSON(s.ctrl.Status())
		},
	)

	s.addTool(
		"get_readiness",
		"Inspect live machine readiness including homing, enclosure lid, spindle, E-stop, blockers, and structured diagnostics.",
		nil,
		func(ctx context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.Readiness(ctx)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_tools_state",
		"Inspect live controller tool number, TLO consistency, modal state, coordinate offsets, and diagnostic inputs.",
		nil,
		func(ctx context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.InspectTools(ctx)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_workspace",
		"Read the saved CNCdeck workspace setup (fixture plate, vises, stock geometry, work origin, and revision).",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.Workspace()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"list_tool_library",
		"List all persisted tools in the CNCdeck tool library (cutters and probes).",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.ListTools()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_autonomy",
		"Read the current agent autonomy policy level, maximum autonomous jog distance, and override/MDI permissions.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.Autonomy()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"list_approvals",
		"List approval proposals, optionally filtered by state (pending, completed, rejected, expired, failed).",
		objSchema(map[string]any{
			"state": map[string]any{
				"type":        "string",
				"enum":        []string{"pending", "approved", "executing", "completed", "rejected", "expired", "failed"},
				"description": "Optional proposal state filter.",
			},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				State string `json:"state"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.ListProposals(args.State)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"list_setup_sheets",
		"List all saved multi-operation machining setup sheets.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.ListSetupSheets()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"list_jobs",
		"List all prepared, active, and historical machining job records.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.Jobs()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_job",
		"Retrieve a single machining job record by ID.",
		objSchema(map[string]any{
			"id": map[string]any{"type": "string", "description": "Job record ID."},
		}, "id"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				ID string `json:"id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.Record(args.ID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			if v.Kind != "job" {
				return toolErrMsg("record is not a job")
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_operation",
		"Retrieve a single controller operation record by ID.",
		objSchema(map[string]any{
			"id": map[string]any{"type": "string", "description": "Operation record ID."},
		}, "id"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				ID string `json:"id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.Record(args.ID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			if v.Kind != "operation" {
				return toolErrMsg("record is not an operation")
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_camera_snapshot",
		"Fetch a live image snapshot from the configured shop camera.",
		nil,
		func(ctx context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			data, mediaType, err := s.ctrl.LiveCameraSnapshot(ctx, s.cameraURL)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolCallResult{
				Content: []contentBlock{
					{
						Type:     "image",
						Data:     base64.StdEncoding.EncodeToString(data),
						MimeType: mediaType,
					},
				},
			}
		},
	)

	// -------------------------------------------------------------------------
	// Plan / Analyze tools (ActionPlan)
	// -------------------------------------------------------------------------

	s.addTool(
		"inspect_gcode",
		"Parse and inspect a G-code program for syntax issues, motion bounds, spindle speeds, tools, and estimated cycle time.",
		objSchema(map[string]any{
			"program": map[string]any{
				"type":        "string",
				"description": "G-code program text.",
			},
			"allow_multi_tool": map[string]any{
				"type":        "boolean",
				"description": "Allow multiple M6 tool changes without flagging tool_change issues.",
			},
		}, "program"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Program        string `json:"program"`
				AllowMultiTool bool   `json:"allow_multi_tool"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Program == "" {
				return toolErrMsg("program is required")
			}
			report, err := gcode.Inspect([]byte(args.Program), gcode.Setup{
				AllowMultiTool: args.AllowMultiTool,
			})
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(report)
		},
	)

	s.addTool(
		"preflight_workspace",
		"Check a G-code program against the saved workspace setup (fixture, jaws, stock, rapid clearance, and cutter/holder envelopes from the tool library).",
		objSchema(map[string]any{
			"program": map[string]any{
				"type":        "string",
				"description": "G-code program text.",
			},
			"use_tool_library": map[string]any{
				"type":        "boolean",
				"description": "When true (default), populate swept cutter and holder envelopes from the CNCdeck tool library.",
			},
			"tool_number": map[string]any{
				"type":        "integer",
				"description": "Optional default tool number to select from the tool library when the program omits M6.",
			},
		}, "program"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Program        string `json:"program"`
				UseToolLibrary *bool  `json:"use_tool_library"`
				ToolNumber     *int   `json:"tool_number"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			ws, err := s.ctrl.Workspace()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			useLib := true
			if args.UseToolLibrary != nil {
				useLib = *args.UseToolLibrary
			}
			opts := workspace.ClearanceOptions{}
			if useLib {
				opts.ToolEnvelopes = s.ctrl.AllToolEnvelopes()
				if args.ToolNumber != nil {
					opts.Tool = s.ctrl.ToolEnvelopeFor(*args.ToolNumber)
				}
			}
			v, err := workspace.InspectProgramWithClearance(ws, []byte(args.Program), opts)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"preflight_machine",
		"Run a live machine preflight of a G-code program against active controller offsets, TLO, modal state, inputs, and saved travel limits.",
		objSchema(map[string]any{
			"program": map[string]any{
				"type":        "string",
				"description": "G-code program text.",
			},
		}, "program"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Program string `json:"program"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.Preflight(ctx, []byte(args.Program))
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"search_jaw_placements",
		"Search valid vise jaw mounting placements for a target stock size in the current workspace setup.",
		objSchema(map[string]any{
			"vise_id": map[string]any{
				"type":        "string",
				"description": "Identifier of the vise in the workspace setup.",
			},
			"mode": map[string]any{
				"type":        "string",
				"enum":        []string{"both", "adjustable"},
				"description": "Whether to reposition both jaws or only the adjustable jaw.",
			},
			"stock_size_mm": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "number"},
				"minItems":    3,
				"maxItems":    3,
				"description": "Stock dimensions [X, Y, Z] in millimeters.",
			},
		}, "vise_id", "mode", "stock_size_mm"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				ViseID    string         `json:"vise_id"`
				Mode      string         `json:"mode"`
				StockSize workspace.Vec3 `json:"stock_size_mm"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			ws, err := s.ctrl.Workspace()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := workspace.SearchJaws(workspace.JawSearch{
				Setup:     ws,
				ViseID:    args.ViseID,
				Mode:      args.Mode,
				StockSize: args.StockSize,
			})
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"review_jaw_sweep",
		"Review a fixed-jaw indication probe sweep and issue an expiring review_id for run_jaw_sweep.",
		objSchema(map[string]any{
			"revision": map[string]any{
				"type":        "integer",
				"description": "Workspace revision (defaults to the current saved revision when omitted).",
			},
			"vise_id": map[string]any{
				"type":        "string",
				"description": "Vise identifier to indicate.",
			},
			"mode": map[string]any{
				"type":        "string",
				"enum":        []string{"", "overhead", "find"},
				"description": "Indication approach mode.",
			},
			"estimated_gap_mm": map[string]any{
				"type":        "number",
				"description": "Estimated Z gap in mm (2–85 mm, only used when mode is find).",
			},
		}, "vise_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Revision int     `json:"revision"`
				ViseID   string  `json:"vise_id"`
				Mode     string  `json:"mode"`
				Gap      float64 `json:"estimated_gap_mm"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Revision == 0 {
				if ws, err := s.ctrl.Workspace(); err == nil {
					args.Revision = ws.Revision
				}
			}
			v, err := s.ctrl.ReviewJaw(ctx, args.Revision, args.ViseID, args.Mode, args.Gap)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"review_stock_probe",
		"Review a stock measurement probe plan and issue an expiring review_id for probe_stock.",
		objSchema(map[string]any{
			"revision": map[string]any{
				"type":        "integer",
				"description": "Workspace revision (defaults to current saved revision when omitted).",
			},
			"y_buffer_mm": map[string]any{
				"type":        "number",
				"description": "Optional Y search buffer in millimeters (0–47 mm).",
			},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Revision int      `json:"revision"`
				YBuffer  *float64 `json:"y_buffer_mm"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Revision == 0 {
				if ws, err := s.ctrl.Workspace(); err == nil {
					args.Revision = ws.Revision
				}
			}
			var (
				v   carvera.StockReview
				err error
			)
			if args.YBuffer != nil {
				v, err = s.ctrl.ReviewStockWithBuffer(ctx, args.Revision, *args.YBuffer)
			} else {
				v, err = s.ctrl.ReviewStock(ctx, args.Revision)
			}
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"review_general_probe",
		"Validate machine state and travel limits for a general probing routine (z_surface, xy_corner, bore_center, boss_center, web_pocket) and issue an expiring review_id.",
		objSchema(map[string]any{
			"routine": map[string]any{
				"type": "string",
				"enum": []string{"z_surface", "xy_corner", "bore_center", "boss_center", "web_pocket"},
			},
			"wcs":        map[string]any{"type": "string", "enum": []string{"G54", "G55", "G56", "G57", "G58", "G59"}},
			"set_origin": map[string]any{"type": "boolean"},
			"auto_stage": map[string]any{
				"type":        "boolean",
				"description": "Automatically transit at safe clearance Z to the planned stage position before probing (zero-jog workflow).",
			},
			"stage_target": map[string]any{
				"type":        "string",
				"enum":        []string{"stock_top", "fixed_jaw_top", "vise_deck", "wcs_xyz"},
				"description": "Target surface or coordinate frame for auto_stage positioning.",
			},
			"target_wcs_xyz_mm": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "number"},
				"minItems":    3,
				"maxItems":    3,
				"description": "Target [X, Y, Z] coordinates in active WCS millimeters when stage_target is wcs_xyz.",
			},
			"park_after": map[string]any{
				"type":        "boolean",
				"description": "Retract to safe Z clearance (G53 G0 Z-2) after the probing routine completes.",
			},
			"corner":               map[string]any{"type": "string", "enum": []string{"front_left", "front_right", "back_left", "back_right"}},
			"axis":                 map[string]any{"type": "string", "enum": []string{"X", "Y"}},
			"feature":              map[string]any{"type": "string", "enum": []string{"web", "pocket"}},
			"expected_diameter_mm": map[string]any{"type": "number"},
			"expected_width_mm":    map[string]any{"type": "number"},
			"expected_length_mm":   map[string]any{"type": "number"},
			"probe_depth_mm":       map[string]any{"type": "number"},
			"clearance_mm":         map[string]any{"type": "number"},
			"search_distance_mm":   map[string]any{"type": "number"},
			"feed_mm_min":          map[string]any{"type": "number"},
			"ball_diameter_mm":     map[string]any{"type": "number"},
			"plate_thickness_mm":   map[string]any{"type": "number"},
		}, "routine"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var spec carvera.GeneralProbeSpec
			if err := decodeArgs(raw, &spec); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.ReviewGeneralProbe(ctx, spec)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"review_job",
		"Review a prepared job against live machine state, active tool, G54 origin, and workspace clearance before starting.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Prepared job record ID."},
			"allow_stock_rapid_override": map[string]any{
				"type":        "boolean",
				"description": "Allow rapid moves over stock already cleared by an earlier operation when verified safe.",
			},
			"prior_job_ids": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional prior completed job IDs whose material removal is applied to the stock model before clearance checking.",
			},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID                   string   `json:"job_id"`
				AllowStockRapidOverride bool     `json:"allow_stock_rapid_override"`
				PriorJobIDs             []string `json:"prior_job_ids"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.ReviewJob(ctx, args.JobID, carvera.JobReviewOptions{
				AllowStockRapidOverride: args.AllowStockRapidOverride,
				PriorJobIDs:             args.PriorJobIDs,
			})
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"update_workspace_stock",
		"Update workspace stock dimensions, optional parallel/support height, and optional measured vise jaw step height without moving the machine.",
		objSchema(map[string]any{
			"size_mm": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "number"},
				"minItems":    3,
				"maxItems":    3,
				"description": "Stock dimensions [X, Y, Z] in millimeters (each > 0 and <= 1000).",
			},
			"support_height_mm": map[string]any{
				"type":        "number",
				"minimum":     0,
				"maximum":     500,
				"description": "Optional parallel or support height in millimeters (0–500).",
			},
			"measured_step_height_mm": map[string]any{
				"type":             "number",
				"exclusiveMinimum": 0,
				"maximum":          20,
				"description":      "Optional physically measured vise jaw step height in millimeters (> 0 and <= 20).",
			},
			"reseat": map[string]any{
				"type":        "boolean",
				"description": "When true, re-seat stock against the active mounted fixed jaw; when false and only Z changes on clamped stock, seating and clamp state are preserved.",
			},
		}, "size_mm"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				SizeMM               []float64 `json:"size_mm"`
				SupportHeightMM      *float64  `json:"support_height_mm"`
				MeasuredStepHeightMM *float64  `json:"measured_step_height_mm"`
				Reseat               bool      `json:"reseat"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if len(args.SizeMM) != 3 {
				return toolErrMsg("size_mm must be an array of 3 numbers [x, y, z]")
			}
			size := workspace.Vec3{args.SizeMM[0], args.SizeMM[1], args.SizeMM[2]}
			v, err := s.ctrl.UpdateWorkspaceStock(size, args.SupportHeightMM, args.MeasuredStepHeightMM, args.Reseat)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	// -------------------------------------------------------------------------
	// Stage / Policy-Controlled Planning & Upload Tools
	// -------------------------------------------------------------------------

	s.addTool(
		"upsert_tool",
		"Create or update a tool definition in the CNCdeck tool library.",
		objSchema(map[string]any{
			"number":             map[string]any{"type": "integer", "description": "Tool number: 0 (Z probe), 1–99 (cutters), or 999990 (3D probe)."},
			"name":               map[string]any{"type": "string"},
			"kind":               map[string]any{"type": "string", "enum": []string{"endmill", "ballnose", "chamfer", "drill", "facemill", "vbit", "engraver", "probe_3d", "probe_z"}},
			"diameter_mm":        map[string]any{"type": "number"},
			"flute_length_mm":    map[string]any{"type": "number"},
			"stickout_mm":        map[string]any{"type": "number"},
			"flutes":             map[string]any{"type": "integer"},
			"corner_radius_mm":   map[string]any{"type": "number"},
			"holder_diameter_mm": map[string]any{"type": "number"},
			"holder_length_mm":   map[string]any{"type": "number"},
			"material":           map[string]any{"type": "string", "enum": []string{"", "carbide", "hss", "diamond", "steel", "ceramic"}},
			"notes":              map[string]any{"type": "string"},
		}, "number", "name", "kind", "diameter_mm", "stickout_mm", "holder_diameter_mm", "holder_length_mm"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var def carvera.ToolDefinition
			if err := decodeArgs(raw, &def); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.UpsertTool(def)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"delete_tool",
		"Delete a cutter from the CNCdeck tool library (built-in probes 0 and 999990 cannot be deleted).",
		objSchema(map[string]any{
			"number": map[string]any{"type": "integer", "description": "Tool number (1–99)."},
		}, "number"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Number *int `json:"number"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Number == nil {
				return toolErrMsg("number is required")
			}
			if err := s.ctrl.DeleteTool(*args.Number); err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{"deleted": true, "number": *args.Number})
		},
	)

	s.addTool(
		"import_tool_library",
		"Bulk import tools into the CNCdeck tool library from Fusion 360 JSON, CamCraft .camtools JSON, CNCdeck JSON, or CSV text. Supports dry-run preview and leaves built-in probes T0 and T999990 untouched.",
		objSchema(map[string]any{
			"content": map[string]any{
				"type":        "string",
				"description": "Tool library file content (Fusion 360 JSON, CamCraft .camtools JSON, CNCdeck JSON, or CSV).",
			},
			"filename": map[string]any{
				"type":        "string",
				"description": "Optional source filename hint (for example tools.json, shop.camtools, or cutters.csv).",
			},
			"mode": map[string]any{
				"type":        "string",
				"enum":        []string{"merge", "replace", "skip_existing"},
				"description": "Import mode: merge (default), replace, or skip_existing.",
			},
			"numbering": map[string]any{
				"type":        "string",
				"enum":        []string{"preserve", "by_kind", "sequential"},
				"description": "Slot numbering strategy: preserve (default), by_kind, or sequential.",
			},
			"auto_assign_numbers": map[string]any{
				"type":        "boolean",
				"description": "When true in preserve mode, assign free 1–99 slots to missing, out-of-range, or duplicate tool numbers.",
			},
			"start_number": map[string]any{
				"type":        "integer",
				"description": "Starting slot number (1–99) for sequential or auto-assigned numbering.",
			},
			"dry_run": map[string]any{
				"type":        "boolean",
				"description": "When true, validate and preview imported tools without modifying the persisted library.",
			},
		}, "content"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var req carvera.ToolImportRequest
			if err := decodeArgs(raw, &req); err != nil {
				return toolErrMsg(err.Error())
			}
			res, err := s.ctrl.ImportTools(req)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(res)
		},
	)

	s.addTool(
		"save_setup_sheet",
		"Create or update a multi-operation machining setup sheet.",
		objSchema(map[string]any{
			"id":          map[string]any{"type": "string"},
			"name":        map[string]any{"type": "string"},
			"part_number": map[string]any{"type": "string"},
			"material":    map[string]any{"type": "string"},
			"notes":       map[string]any{"type": "string"},
			"operations": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":             map[string]any{"type": "string"},
						"order":          map[string]any{"type": "integer"},
						"name":           map[string]any{"type": "string"},
						"workholding":    map[string]any{"type": "string"},
						"wcs":            map[string]any{"type": "string"},
						"stock_size_mm":  map[string]any{"type": "array", "items": map[string]any{"type": "number"}, "minItems": 3, "maxItems": 3},
						"required_tools": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
						"probe_notes":    map[string]any{"type": "string"},
						"job_id":         map[string]any{"type": "string"},
						"program_name":   map[string]any{"type": "string"},
						"status":         map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed", "skipped"}},
						"notes":          map[string]any{"type": "string"},
					},
					"required": []string{"name"},
				},
			},
		}, "name"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var sheet carvera.SetupSheet
			if err := decodeArgs(raw, &sheet); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.SaveSetupSheet(sheet)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"update_setup_operation",
		"Update the status, linked job ID, or notes for a single operation in a setup sheet.",
		objSchema(map[string]any{
			"sheet_id":     map[string]any{"type": "string", "description": "Setup sheet ID."},
			"operation_id": map[string]any{"type": "string", "description": "Operation ID within the setup sheet."},
			"status":       map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed", "skipped"}},
			"job_id":       map[string]any{"type": "string"},
			"notes":        map[string]any{"type": "string"},
		}, "sheet_id", "operation_id", "status"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				SheetID     string `json:"sheet_id"`
				OperationID string `json:"operation_id"`
				Status      string `json:"status"`
				JobID       string `json:"job_id"`
				Notes       string `json:"notes"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.UpdateSetupOperation(args.SheetID, args.OperationID, args.Status, args.JobID, args.Notes)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"prepare_job",
		"Upload and stage a G-code program on the controller as a prepared job without starting playback.",
		objSchema(map[string]any{
			"name":            map[string]any{"type": "string", "description": "Program filename (e.g. part.nc)."},
			"program":         map[string]any{"type": "string", "description": "G-code program text."},
			"idempotency_key": map[string]any{"type": "string", "description": "Optional idempotency key (auto-generated if omitted)."},
		}, "name", "program"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Name           string `json:"name"`
				Program        string `json:"program"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.Name) == "" || len(args.Program) == 0 {
				return toolErrMsg("name and program are required")
			}
			if ok, res := s.gateAction(
				carvera.ActionUpload,
				"prepare_job",
				"Upload program "+args.Name,
				fmt.Sprintf("Stage %s (%d bytes) onto controller storage", args.Name, len(args.Program)),
				map[string]any{"name": args.Name, "bytes": len(args.Program)},
				nil,
			); !ok {
				return res
			}
			key := strings.TrimSpace(args.IdempotencyKey)
			if key == "" {
				key = randomIdempotencyKey("mcp-prepare")
			}
			v, err := s.ctrl.Prepare(ctx, args.Name, []byte(args.Program), key)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	// -------------------------------------------------------------------------
	// Motion / Actuation Tools (Autonomy Policy + Automatic Proposal Creation)
	// -------------------------------------------------------------------------

	s.addTool(
		"manual_jog",
		"Jog a single axis (X, Y, or Z) by a relative distance in millimeters. Distances exceeding max_agent_jog_mm require human operator approval.",
		objSchema(map[string]any{
			"axis":        map[string]any{"type": "string", "enum": []string{"X", "Y", "Z"}},
			"distance_mm": map[string]any{"type": "number", "description": "Signed relative jog distance in millimeters."},
			"feed_mm_min": map[string]any{"type": "number", "description": "Optional feed rate in mm/min (simulator only; hardware uses safe defaults)."},
		}, "axis", "distance_mm"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Axis     string  `json:"axis"`
				Distance float64 `json:"distance_mm"`
				Feed     float64 `json:"feed_mm_min"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			args.Axis = strings.ToUpper(strings.TrimSpace(args.Axis))
			if args.Axis != "X" && args.Axis != "Y" && args.Axis != "Z" {
				return toolErrMsg("axis must be X, Y, or Z")
			}
			if math.IsNaN(args.Distance) || math.IsInf(args.Distance, 0) || args.Distance == 0 {
				return toolErrMsg("distance_mm must be a non-zero finite number")
			}
			payload := carvera.ManualRequest{
				Axis:      args.Axis,
				Distance:  args.Distance,
				Confirmed: true,
			}
			if ok, res := s.gateAction(
				carvera.ActionManualMove,
				"manual_jog",
				fmt.Sprintf("Jog %s by %+.3f mm", args.Axis, args.Distance),
				fmt.Sprintf("Move axis %s by %+.3f mm in machine coordinates", args.Axis, args.Distance),
				payload,
				&args.Distance,
			); !ok {
				return res
			}
			key := randomIdempotencyKey("mcp-jog")
			if s.ctrl.Status().Capability == carvera.Simulation {
				if _, err := s.ctrl.ArmMotion(ctx); err != nil {
					return toolErrMsg(err.Error())
				}
				feed := args.Feed
				if feed <= 0 {
					feed = 300
					if args.Axis == "Z" {
						feed = 120
					}
				}
				lo, hi := s.simAxisLimits(args.Axis)
				rec, err := s.ctrl.Move(ctx, carvera.MoveSpec{
					Axis:            args.Axis,
					Distance:        args.Distance,
					Feed:            feed,
					Units:           "mm",
					CoordinateFrame: "machine",
					Minimum:         &lo,
					Maximum:         &hi,
				}, key)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				return toolJSON(rec)
			}
			rec, err := s.ctrl.Manual(ctx, "jog", payload, key)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	s.addTool(
		"manual_home",
		"Home the machine XYZ axes ($H).",
		nil,
		func(ctx context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(
				carvera.ActionManualMove,
				"manual_home",
				"Home XYZ axes",
				"Run full XYZ homing cycle ($H)",
				map[string]any{},
				nil,
			); !ok {
				return res
			}
			key := randomIdempotencyKey("mcp-home")
			if s.ctrl.Status().Capability == carvera.Simulation {
				if _, err := s.ctrl.ArmMotion(ctx); err != nil {
					return toolErrMsg(err.Error())
				}
				rec, err := s.ctrl.Home(ctx, key)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				return toolJSON(rec)
			}
			rec, err := s.ctrl.Manual(ctx, "home", carvera.ManualRequest{Confirmed: true}, key)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	s.addTool(
		"manual_clear_alarm",
		"Clear a controller alarm state ($X).",
		nil,
		func(ctx context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(
				carvera.ActionManualMove,
				"manual_clear_alarm",
				"Clear machine alarm",
				"Send $X to clear controller alarm state",
				map[string]any{},
				nil,
			); !ok {
				return res
			}
			rec, err := s.ctrl.Manual(ctx, "clear-alarm", carvera.ManualRequest{Confirmed: true}, randomIdempotencyKey("mcp-clear-alarm"))
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	s.addTool(
		"manual_ext",
		"Toggle the Carvera EXT accessory output (M851 S100 / M852).",
		objSchema(map[string]any{
			"enabled": map[string]any{"type": "boolean", "description": "True to turn EXT on, false to turn EXT off."},
		}, "enabled"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Enabled *bool `json:"enabled"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Enabled == nil {
				return toolErrMsg("enabled is required")
			}
			stateLabel := "off"
			if *args.Enabled {
				stateLabel = "on"
			}
			payload := carvera.ManualRequest{Enabled: args.Enabled, Confirmed: true}
			if ok, res := s.gateAction(
				carvera.ActionManualMove,
				"manual_ext",
				"Turn EXT output "+stateLabel,
				"Set Carvera EXT accessory output "+stateLabel,
				payload,
				nil,
			); !ok {
				return res
			}
			rec, err := s.ctrl.Manual(ctx, "ext", payload, randomIdempotencyKey("mcp-ext"))
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	s.addTool(
		"prepare_tool",
		"Prepare and measure a tool (T0 wired Z probe, T1–T99 cutter, or T999990 3D probe).",
		objSchema(map[string]any{
			"tool": map[string]any{"type": "integer", "description": "Tool number (0, 1–99, or 999990)."},
		}, "tool"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Tool *int `json:"tool"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Tool == nil {
				return toolErrMsg("tool is required")
			}
			payload := map[string]any{"tool": *args.Tool}
			if ok, res := s.gateAction(
				carvera.ActionToolChange,
				"prepare_tool",
				fmt.Sprintf("Prepare tool T%d", *args.Tool),
				fmt.Sprintf("Load and measure tool length offset for T%d", *args.Tool),
				payload,
				nil,
			); !ok {
				return res
			}
			rec, err := s.ctrl.PrepareTool(ctx, *args.Tool, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	s.addTool(
		"calibrate_tool",
		"Calibrate the currently active tool on the tool setter (M491).",
		objSchema(map[string]any{
			"tool": map[string]any{"type": "integer", "description": "Expected active tool number (0, 1–99, or 999990)."},
		}, "tool"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Tool *int `json:"tool"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Tool == nil {
				return toolErrMsg("tool is required")
			}
			payload := map[string]any{"tool": *args.Tool}
			if ok, res := s.gateAction(
				carvera.ActionToolChange,
				"calibrate_tool",
				fmt.Sprintf("Calibrate active tool T%d", *args.Tool),
				fmt.Sprintf("Measure tool length offset on tool setter for active tool T%d", *args.Tool),
				payload,
				nil,
			); !ok {
				return res
			}
			rec, err := s.ctrl.CalibrateTool(ctx, *args.Tool, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	s.addTool(
		"run_jaw_sweep",
		"Execute a previously reviewed fixed-jaw indication probe sweep.",
		objSchema(map[string]any{
			"review_id": map[string]any{"type": "string", "description": "Expiring review ID from review_jaw_sweep."},
		}, "review_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				ReviewID string `json:"review_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.ReviewID) == "" {
				return toolErrMsg("review_id is required")
			}
			payload := map[string]any{"review_id": args.ReviewID}
			if ok, res := s.gateAction(
				carvera.ActionProbe,
				"jaw_indication",
				"Run fixed-jaw indication sweep",
				fmt.Sprintf("Execute reviewed jaw indication sweep %s", args.ReviewID),
				payload,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.RunJawSweep(ctx, args.ReviewID, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"probe_stock",
		"Execute a previously reviewed stock probing cycle.",
		objSchema(map[string]any{
			"review_id": map[string]any{"type": "string", "description": "Expiring review ID from review_stock_probe."},
		}, "review_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				ReviewID string `json:"review_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.ReviewID) == "" {
				return toolErrMsg("review_id is required")
			}
			payload := map[string]any{"review_id": args.ReviewID}
			if ok, res := s.gateAction(
				carvera.ActionProbe,
				"stock_probe",
				"Run stock probe measurement",
				fmt.Sprintf("Execute reviewed stock probe cycle %s", args.ReviewID),
				payload,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.MeasureStock(ctx, args.ReviewID, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"set_g54",
		"Apply the measured stock origin from a completed stock probe measurement to G54.",
		objSchema(map[string]any{
			"measurement_id": map[string]any{"type": "string", "description": "Completed stock measurement record ID."},
		}, "measurement_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				MeasurementID string `json:"measurement_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.MeasurementID) == "" {
				return toolErrMsg("measurement_id is required")
			}
			payload := map[string]any{"measurement_id": args.MeasurementID}
			if ok, res := s.gateAction(
				carvera.ActionSetWCS,
				"set_g54",
				"Apply measured stock origin to G54",
				fmt.Sprintf("Set G54 work coordinate origin from stock measurement %s", args.MeasurementID),
				payload,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.ApplyStockOrigin(ctx, args.MeasurementID, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"run_general_probe",
		"Execute a previously reviewed general probing routine (z_surface, xy_corner, bore_center, boss_center, or web_pocket).",
		objSchema(map[string]any{
			"review_id": map[string]any{"type": "string", "description": "Expiring review ID from review_general_probe."},
		}, "review_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				ReviewID string `json:"review_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.ReviewID) == "" {
				return toolErrMsg("review_id is required")
			}
			payload := map[string]any{"review_id": args.ReviewID}
			if ok, res := s.gateAction(
				carvera.ActionProbe,
				"general_probe",
				"Run general probing routine",
				fmt.Sprintf("Execute reviewed general probe routine %s", args.ReviewID),
				payload,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.RunGeneralProbe(ctx, args.ReviewID, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"start_job",
		"Start execution of a prepared machining job (requires review_id on live hardware).",
		objSchema(map[string]any{
			"job_id":    map[string]any{"type": "string", "description": "Prepared job record ID."},
			"review_id": map[string]any{"type": "string", "description": "Expiring review ID from review_job (required on hardware)."},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				JobID    string `json:"job_id"`
				ReviewID string `json:"review_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.JobID) == "" {
				return toolErrMsg("job_id is required")
			}
			payload := map[string]any{"job_id": args.JobID, "review_id": args.ReviewID}
			if ok, res := s.gateAction(
				carvera.ActionJobStart,
				"start_job",
				"Start job "+args.JobID,
				fmt.Sprintf("Start prepared machining job %s", args.JobID),
				payload,
				nil,
			); !ok {
				return res
			}
			key := randomIdempotencyKey("mcp-start")
			if s.ctrl.Status().Capability == carvera.Machining {
				pol, pErr := s.ctrl.Autonomy()
				if pErr != nil {
					return toolErrJSON(map[string]any{
						"error":  fmt.Sprintf("start_job failed closed: unable to read autonomy policy (%v)", pErr),
						"job_id": args.JobID,
					})
				}
				if pol.Level == carvera.AutonomyFull {
					_, progBytes, pErr := s.ctrl.JobProgram(ctx, args.JobID)
					if pErr != nil || len(progBytes) == 0 {
						return toolErrJSON(map[string]any{
							"error":  fmt.Sprintf("autonomous start_job failed closed: unable to load program for pre-cut safety gate (%v)", pErr),
							"job_id": args.JobID,
						})
					}
					setup, wErr := s.ctrl.Workspace()
					if wErr != nil {
						return toolErrJSON(map[string]any{
							"error":  fmt.Sprintf("autonomous start_job failed closed: unable to read workspace for pre-cut safety gate (%v)", wErr),
							"job_id": args.JobID,
						})
					}
					opts := workspace.CutSimOptions{
						Material:     setup.Stock.Material,
						ResolutionMM: 0.5,
					}
					if libTools, tErr := s.ctrl.ListTools(); tErr == nil {
						tools := make(map[int]workspace.CutTool, len(libTools))
						for _, td := range libTools {
							if ct, ok := cutToolFromLibrary(td); ok {
								tools[td.Number] = ct
							}
						}
						if len(tools) > 0 {
							opts.Tools = tools
						}
					}
					if cals, cErr := s.ctrl.CuttingCalibrations(); cErr == nil && len(cals) > 0 {
						opts.Calibrations = cals
					}
					if priorIDs := s.ctrl.ReviewPriorJobIDs(args.ReviewID); len(priorIDs) > 0 {
						for _, pid := range priorIDs {
							if _, priorBytes, pbErr := s.ctrl.JobProgram(ctx, pid); pbErr == nil && len(priorBytes) > 0 {
								opts.PriorPrograms = append(opts.PriorPrograms, priorBytes)
							}
						}
					}
					simRes, sErr := workspace.SimulateCut(setup, progBytes, opts)
					if sErr != nil {
						return toolErrJSON(map[string]any{
							"error":  fmt.Sprintf("autonomous start_job failed closed: pre-cut CutSim failed (%v)", sErr),
							"job_id": args.JobID,
						})
					}
					var blockers []string
					for _, code := range []string{
						"rapid_into_uncut_stock",
						"through_cut_into_parallels",
						"steep_tight_helix",
					} {
						if cnt := simRes.WarningCounts[code]; cnt > 0 {
							blockers = append(blockers, fmt.Sprintf("%s (%dx)", code, cnt))
						}
					}
					clrRes, clrErr := workspace.InspectProgramWithClearance(setup, progBytes, workspace.ClearanceOptions{
						ToolEnvelopes: s.ctrl.AllToolEnvelopes(),
					})
					if clrErr != nil {
						return toolErrJSON(map[string]any{
							"error":  fmt.Sprintf("autonomous start_job failed closed: pre-cut clearance check failed (%v)", clrErr),
							"job_id": args.JobID,
						})
					}
					clrCounts := map[string]int{}
					for _, iss := range clrRes.MoveClearance.Issues {
						if iss.Code == "fixture_overlap" || iss.Code == "holder_stock_overlap" {
							clrCounts[iss.Code]++
						}
					}
					for _, code := range []string{"fixture_overlap", "holder_stock_overlap"} {
						if cnt := clrCounts[code]; cnt > 0 {
							blockers = append(blockers, fmt.Sprintf("%s (%dx)", code, cnt))
						}
					}
					if len(blockers) > 0 {
						return toolErrJSON(map[string]any{
							"error":    "autonomous start_job blocked by pre-cut Digital Twin safety gate: " + strings.Join(blockers, ", "),
							"blockers": blockers,
							"job_id":   args.JobID,
						})
					}
				}
				rec, err := s.ctrl.StartReviewedJob(args.JobID, key, args.ReviewID, true)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				return toolJSON(rec)
			}
			rec, err := s.ctrl.StartJob(ctx, args.JobID, key)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	s.addTool(
		"set_feed_override",
		"Adjust the live feed rate override percentage (10–200%) via M220.",
		objSchema(map[string]any{
			"percent": map[string]any{"type": "integer", "minimum": 10, "maximum": 200},
		}, "percent"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Percent int `json:"percent"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			payload := map[string]any{"kind": "feed", "percent": args.Percent}
			if ok, res := s.gateAction(
				carvera.ActionOverride,
				"set_override",
				fmt.Sprintf("Set feed override to %d%%", args.Percent),
				fmt.Sprintf("Send M220 S%d to set feed rate override", args.Percent),
				payload,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.SetFeedOverride(ctx, args.Percent)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"set_spindle_override",
		"Adjust the live spindle speed override percentage (50–150%) via M223.",
		objSchema(map[string]any{
			"percent": map[string]any{"type": "integer", "minimum": 50, "maximum": 150},
		}, "percent"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Percent int `json:"percent"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			payload := map[string]any{"kind": "spindle", "percent": args.Percent}
			if ok, res := s.gateAction(
				carvera.ActionOverride,
				"set_override",
				fmt.Sprintf("Set spindle override to %d%%", args.Percent),
				fmt.Sprintf("Send M223 S%d to set spindle speed override", args.Percent),
				payload,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.SetSpindleOverride(ctx, args.Percent)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"run_mdi",
		"Validate and execute a single-line manual data input (MDI) G-code command.",
		objSchema(map[string]any{
			"command":       map[string]any{"type": "string", "description": "Single-line G-code command."},
			"allow_spindle": map[string]any{"type": "boolean", "description": "Required to allow M3/M4 spindle start commands."},
		}, "command"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				Command      string `json:"command"`
				AllowSpindle bool   `json:"allow_spindle"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			req := carvera.MDIRequest{
				Command:      strings.TrimSpace(args.Command),
				AllowSpindle: args.AllowSpindle,
				Confirmed:    true,
			}
			if req.Command == "" {
				return toolErrMsg("command is required")
			}
			if ok, res := s.gateAction(
				carvera.ActionMDI,
				"mdi_command",
				"Run MDI: "+req.Command,
				"Execute single-line MDI G-code command: "+req.Command,
				req,
				nil,
			); !ok {
				return res
			}
			rec, err := s.ctrl.RunMDI(ctx, req)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(rec)
		},
	)

	// -------------------------------------------------------------------------
	// Always-Available Safety & Job Controls
	// -------------------------------------------------------------------------

	s.addTool(
		"halt_machine",
		"Immediately send a realtime halt (0x18) to stop machine motion. Always available regardless of autonomy level.",
		nil,
		func(ctx context.Context, _ json.RawMessage) toolCallResult {
			v, err := s.ctrl.Control(ctx, "halt")
			if err != nil {
				return toolErrJSON(map[string]any{"error": err.Error(), "result": v})
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"pause_job",
		"Pause a running machining job.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Active job record ID."},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				JobID string `json:"job_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.JobAction(ctx, args.JobID, "pause")
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"resume_job",
		"Resume a paused or tool-change-waiting machining job.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Paused job record ID."},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				JobID string `json:"job_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.JobAction(ctx, args.JobID, "resume")
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"cancel_job",
		"Abort an active or paused machining job.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Active or paused job record ID."},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				JobID string `json:"job_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.JobAction(ctx, args.JobID, "cancel")
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.registerPillarTools()
	s.registerMoonshotTools()
	s.registerTwinTools()
}

func (s *Server) simAxisLimits(axis string) (float64, float64) {
	if profile, err := s.ctrl.Profile(); err == nil {
		if lim, ok := profile.Axes[axis]; ok && lim.Minimum != nil {
			hi := 0.0
			if lim.Maximum != nil {
				hi = *lim.Maximum
			}
			if *lim.Minimum < hi {
				return *lim.Minimum, hi
			}
		}
	}
	if axis == "Z" {
		return -130.0, 10.0
	}
	return -300.0, 300.0
}
