package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type resourceDefinition struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
}

type resourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
}

func resourceDefinitions() []resourceDefinition {
	return []resourceDefinition{
		{
			URI:         "cncdeck://status",
			Name:        "Machine Status",
			Description: "Current CNCdeck machine status, connection state, machine coordinates, and active autonomy level.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://readiness",
			Name:        "Machine Readiness",
			Description: "Live machine readiness inspection including homing, inputs, blockers, and structured diagnostics.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://workspace",
			Name:        "Workspace Setup",
			Description: "Saved fixture plate, vise jaws, stock geometry, and work origin configuration.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://tool-library",
			Name:        "Tool Library",
			Description: "Persisted CNCdeck tool definitions including cutter dimensions, holder geometry, and calibration history.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://autonomy",
			Name:        "Autonomy Policy",
			Description: "Current agent autonomy policy level, maximum autonomous jog distance, and override/MDI settings.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://approvals",
			Name:        "Approval Proposals",
			Description: "Agent-submitted machine action proposals awaiting or completed with human operator approval.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://setup-sheets",
			Name:        "Setup Sheets",
			Description: "Multi-operation machining setup sheets with per-operation WCS, tool requirements, and completion status.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://jobs",
			Name:        "Machining Jobs",
			Description: "Prepared, active, and historical machining job records.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://vacuum",
			Name:        "Vacuum Status",
			Description: "Live Carvera EXT dust-collector output state, firmware auto-EXT configuration, CNCdeck vacuum policy, and post-job cooldown status.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://telemetry",
			Name:        "Telemetry & Watchdog",
			Description: "Recent machine telemetry samples, watchdog alerts, and active spindle stall/overtemperature watchdog policy.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://fai-plans",
			Name:        "Staged First-Article Inspection Plans",
			Description: "Staged CAD-derived and custom first-article inspection (FAI) plans ready to execute on the machine.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://fai-reports",
			Name:        "First-Article Inspection Reports",
			Description: "Persisted first-article inspection (FAI) reports with feature measurements, tolerance verdicts, and suggested radial compensations.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://surface-maps",
			Name:        "Surface Maps",
			Description: "Persisted Z auto-leveling surface probe grids in work coordinates.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://camcraft/context",
			Name:        "CamCraft Context",
			Description: "CamCraft export context describing active Carvera Air workspace revision, G54 origin, stock size, measured spans, fixture STL filename, and tool count.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://vision/checkpoints",
			Name:        "Visual Checkpoints",
			Description: "Recent captured camera visual checkpoints with timestamps, stage, machine state, and image metadata.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://calibrations",
			Name:        "Learned Cutting Calibrations",
			Description: "Empirical Kienzle cutting force, spindle load, and chatter-envelope calibrations learned from real runs, keyed by workpiece material and physical tool geometry signature.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://twin/fingerprint",
			Name:        "Machine Twin Fingerprint",
			Description: "Self-calibrating Carvera Air physical dynamics fingerprint including empirical no-load PWM curve, max_pwm ceiling, structural resonance modes, stiffness, and spindle thermal rate.",
			MimeType:    "application/json",
		},
		{
			URI:         "cncdeck://twin/shadow",
			Name:        "Live Shadow Twin",
			Description: "Real-time expected-vs-actual divergence status comparing active spindle load and RPM against the calibrated physical twin.",
			MimeType:    "application/json",
		},
	}
}

func (s *Server) handleResourcesRead(ctx context.Context, req rpcRequest) *rpcResponse {
	var params struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.URI) == "" {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrInvalidParams, Message: "resources/read requires a resource uri"},
		}
	}

	var (
		data any
		err  error
	)
	switch params.URI {
	case "cncdeck://status":
		data = s.ctrl.Status()
	case "cncdeck://readiness":
		data, err = s.ctrl.Readiness(ctx)
	case "cncdeck://workspace":
		data, err = s.ctrl.Workspace()
	case "cncdeck://tool-library":
		data, err = s.ctrl.ListTools()
	case "cncdeck://autonomy":
		data, err = s.ctrl.Autonomy()
	case "cncdeck://approvals":
		data, err = s.ctrl.ListProposals("")
	case "cncdeck://setup-sheets":
		data, err = s.ctrl.ListSetupSheets()
	case "cncdeck://jobs":
		data, err = s.ctrl.Jobs()
	case "cncdeck://vacuum":
		data, err = s.ctrl.VacuumStatus(ctx)
	case "cncdeck://telemetry":
		var policy any
		policy, err = s.ctrl.WatchdogPolicy()
		if err == nil {
			data = map[string]any{
				"samples":  s.ctrl.RecentTelemetry(defaultMCPTelemetryLimit),
				"alerts":   s.ctrl.RecentWatchdogAlerts(),
				"watchdog": policy,
			}
		}
	case "cncdeck://fai-plans":
		data, err = s.ctrl.ListFAIPlans()
	case "cncdeck://fai-reports":
		data, err = s.ctrl.ListFAIReports()
	case "cncdeck://surface-maps":
		data, err = s.ctrl.ListSurfaceMaps()
	case "cncdeck://camcraft/context":
		bundle, bErr := s.ctrl.ExportCamCraft(ctx)
		if bErr != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: rpcErrInternal, Message: bErr.Error()},
			}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []resourceContent{
					{
						URI:      params.URI,
						MimeType: "application/json",
						Text:     string(bundle.ContextJSON),
					},
				},
			},
		}
	case "cncdeck://vision/checkpoints":
		data, err = s.ctrl.ListVisualCheckpoints("")
	case "cncdeck://calibrations":
		data, err = s.ctrl.CuttingCalibrations()
	case "cncdeck://twin/fingerprint":
		data = s.ctrl.MachineFingerprint()
	case "cncdeck://twin/shadow":
		data = s.ctrl.ShadowStatus()
	default:
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrInvalidParams, Message: fmt.Sprintf("unknown resource uri %q", params.URI)},
		}
	}
	if err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrInternal, Message: err.Error()},
		}
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: rpcErrInternal, Message: err.Error()},
		}
	}
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"contents": []resourceContent{
				{
					URI:      params.URI,
					MimeType: "application/json",
					Text:     string(raw),
				},
			},
		},
	}
}
