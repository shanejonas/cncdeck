package mcp

import (
	"encoding/json"
	"fmt"
	"strings"

	"cncdeck/carvera"
)

type toolActivityMeta struct {
	phase       string              // physical | handoff | background | read
	targetRoute string
	summary     string
	actionClass carvera.ActionClass // optional: used to avoid Follow double-jump when approval will be required
}

// classifyMCPTool maps an MCP tool invocation into a concise plain-English
// summary, execution phase (used by UI Follow mode to ignore background/read
// calls), canonical UI route per docs/UX_TENETS.md, and autonomy action class.
func classifyMCPTool(name string, rawArgs json.RawMessage) toolActivityMeta {
	var args map[string]any
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	strArg := func(k string) string {
		if v, ok := args[k]; ok && v != nil {
			return strings.TrimSpace(fmt.Sprint(v))
		}
		return ""
	}
	intArg := func(k string) (int, bool) {
		if v, ok := args[k].(float64); ok {
			return int(v), true
		}
		return 0, false
	}

	switch name {
	// Physical probing & stock setup -> #setup
	case "run_jaw_sweep":
		return toolActivityMeta{phase: "physical", targetRoute: "#setup", summary: "Indicating fixed vise jaw", actionClass: carvera.ActionProbe}
	case "probe_stock":
		return toolActivityMeta{phase: "physical", targetRoute: "#setup?tab=probe", summary: "Probing stock origin", actionClass: carvera.ActionProbe}
	case "probe_stock_angle":
		return toolActivityMeta{phase: "physical", targetRoute: "#setup?tab=probe", summary: "Probing stock angle", actionClass: carvera.ActionProbe}
	case "run_general_probe":
		return toolActivityMeta{phase: "physical", targetRoute: "#setup?tab=probe", summary: "Running 3D probe routine", actionClass: carvera.ActionProbe}
	case "run_surface_map":
		return toolActivityMeta{phase: "physical", targetRoute: "#setup?tab=probe", summary: "Probing Z surface map", actionClass: carvera.ActionProbe}
	case "set_g54":
		return toolActivityMeta{phase: "physical", targetRoute: "#setup?tab=probe", summary: "Updating G54 work offset", actionClass: carvera.ActionSetWCS}

	// Probe calibration -> #tools
	case "calibrate_probe":
		return toolActivityMeta{phase: "physical", targetRoute: "#tools", summary: "Calibrating 3D touch probe (T999990)", actionClass: carvera.ActionProbe}

	// Tool swaps & live job execution -> #run
	case "prepare_tool":
		if t, ok := intArg("tool"); ok {
			return toolActivityMeta{phase: "handoff", targetRoute: "#run", summary: fmt.Sprintf("Preparing tool T%d", t), actionClass: carvera.ActionToolChange}
		}
		return toolActivityMeta{phase: "handoff", targetRoute: "#run", summary: "Preparing tool change", actionClass: carvera.ActionToolChange}
	case "calibrate_tool":
		return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Measuring TLO (M491)", actionClass: carvera.ActionToolChange}
	case "start_job":
		jid := strArg("job_id")
		if len(jid) > 10 {
			jid = jid[:10] + "…"
		}
		if jid != "" {
			return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Starting job " + jid, actionClass: carvera.ActionJobStart}
		}
		return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Starting machining job", actionClass: carvera.ActionJobStart}
	case "pause_job":
		return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Pausing active job", actionClass: carvera.ActionManualMove}
	case "resume_job":
		return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Resuming paused job", actionClass: carvera.ActionManualMove}
	case "cancel_job":
		return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Cancelling active job", actionClass: carvera.ActionManualMove}
	case "halt_machine":
		return toolActivityMeta{phase: "handoff", targetRoute: "#run", summary: "Issuing emergency halt"}
	case "set_feed_override":
		if pct, ok := intArg("percent"); ok {
			return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: fmt.Sprintf("Setting feed override to %d%%", pct), actionClass: carvera.ActionOverride}
		}
		return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Adjusting feed override", actionClass: carvera.ActionOverride}
	case "set_spindle_override":
		if pct, ok := intArg("percent"); ok {
			return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: fmt.Sprintf("Setting spindle override to %d%%", pct), actionClass: carvera.ActionOverride}
		}
		return toolActivityMeta{phase: "physical", targetRoute: "#run", summary: "Adjusting spindle override", actionClass: carvera.ActionOverride}
	case "capture_visual_checkpoint":
		return toolActivityMeta{phase: "background", targetRoute: "#run", summary: "Capturing visual checkpoint"}

	// Manual pendant controls -> #pendant
	case "manual_jog":
		return toolActivityMeta{phase: "physical", targetRoute: "#pendant", summary: "Jogging machine", actionClass: carvera.ActionManualMove}
	case "manual_home":
		return toolActivityMeta{phase: "physical", targetRoute: "#pendant", summary: "Homing machine axes", actionClass: carvera.ActionManualMove}
	case "manual_clear_alarm":
		return toolActivityMeta{phase: "physical", targetRoute: "#pendant", summary: "Clearing controller alarm", actionClass: carvera.ActionManualMove}
	case "run_mdi":
		cmd := strArg("command")
		if len(cmd) > 32 {
			cmd = cmd[:32] + "…"
		}
		if cmd != "" {
			return toolActivityMeta{phase: "physical", targetRoute: "#pendant", summary: "Sending MDI: " + cmd, actionClass: carvera.ActionMDI}
		}
		return toolActivityMeta{phase: "physical", targetRoute: "#pendant", summary: "Sending MDI command", actionClass: carvera.ActionMDI}
	case "manual_ext":
		return toolActivityMeta{phase: "physical", targetRoute: "#pendant", summary: "Toggling EXT vacuum relay", actionClass: carvera.ActionManualMove}
	case "set_ext_vacuum":
		return toolActivityMeta{phase: "physical", targetRoute: "#pendant", summary: "Toggling EXT vacuum relay", actionClass: carvera.ActionOverride}
	case "update_workspace_stock":
		return toolActivityMeta{phase: "background", targetRoute: "#setup", summary: "Updating workspace stock"}

	// Inspection -> #inspect
	case "run_fai_plan":
		return toolActivityMeta{phase: "physical", targetRoute: "#inspect?tab=metrology", summary: "Running First-Article Inspection", actionClass: carvera.ActionProbe}
	case "save_fai_plan":
		nm := strArg("name")
		if nm != "" {
			return toolActivityMeta{phase: "background", targetRoute: "#inspect?tab=metrology", summary: "Staging FAI plan " + nm}
		}
		return toolActivityMeta{phase: "background", targetRoute: "#inspect?tab=metrology", summary: "Staging FAI inspection plan"}
	case "delete_fai_plan":
		return toolActivityMeta{phase: "background", targetRoute: "#inspect?tab=metrology", summary: "Deleting staged FAI plan"}
	case "save_setup_sheet", "update_setup_operation":
		return toolActivityMeta{phase: "background", targetRoute: "#inspect", summary: "Updating setup sheet"}

	// Background CAM prep, simulation, & optimization -> #prepare?tab=sim
	case "prepare_job", "save_program":
		nm := strArg("name")
		if nm != "" {
			return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Staging program " + nm}
		}
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Staging G-code program"}
	case "delete_program":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Deleting program"}
	case "simulate_cut":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Running 3D CutSim"}
	case "simulate_op2_flip":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Simulating Op 1 -> Op 2 flip"}
	case "run_adversarial_gauntlet":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Running 7-scenario Adversarial Gauntlet"}
	case "run_virtual_fai":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Running Monte Carlo Virtual FAI"}
	case "optimize_pareto_gcode":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Running Pareto G-code optimization"}
	case "optimize_gcode_feeds":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Optimizing G-code feeds (OptiPath)"}
	case "warp_gcode_with_surface_map":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Warping G-code with Z surface map"}
	case "rotate_gcode_xy":
		return toolActivityMeta{phase: "background", targetRoute: "#prepare?tab=sim", summary: "Rotating G-code XY"}
	case "review_job":
		return toolActivityMeta{phase: "background", targetRoute: "#run", summary: "Reviewing job preflight"}

	// Tool crib, calibrations, simulator fault lab, & policies -> #tools / #system / #run
	case "upsert_tool", "delete_tool", "import_tool_library":
		return toolActivityMeta{phase: "background", targetRoute: "#tools", summary: "Updating tool library"}
	case "calibrate_machine_fingerprint":
		return toolActivityMeta{phase: "background", targetRoute: "#system", summary: "Calibrating Machine Twin Fingerprint"}
	case "upsert_cutting_calibration", "delete_cutting_calibration":
		return toolActivityMeta{phase: "background", targetRoute: "#system", summary: "Updating cutting calibration"}
	case "configure_simulator_faults", "inject_simulator_fault", "power_cycle_simulator", "replay_flight_recording":
		return toolActivityMeta{phase: "background", targetRoute: "#system", summary: "Running simulator action (" + name + ")"}
	case "set_vacuum_policy", "set_watchdog_policy", "set_media_recording_policy", "configure_audio_chatter":
		return toolActivityMeta{phase: "background", targetRoute: "#run", summary: "Updating controller policy (" + name + ")"}

	// Pure read-only queries stay silent so they never clutter the activity strip or trigger Follow.
	default:
		return toolActivityMeta{phase: "read"}
	}
}

func summarizeToolResultStatus(res toolCallResult) (status string, routeOverride string, errMsg string, asyncRecordID string) {
	text := ""
	for _, c := range res.Content {
		if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
			text = c.Text
			break
		}
	}
	lower := strings.ToLower(text)
	if strings.Contains(lower, `"approval_required"`) || strings.Contains(lower, `"requires_approval": true`) {
		return "waiting_human", "#agent", "", ""
	}
	if res.IsError {
		var obj map[string]any
		if json.Unmarshal([]byte(text), &obj) == nil {
			for _, key := range []string{"error", "reason", "message"} {
				if e, ok := obj[key].(string); ok && strings.TrimSpace(e) != "" {
					return "error", "", strings.TrimSpace(e), ""
				}
			}
		}
		if len(text) > 160 {
			text = text[:160] + "…"
		}
		return "error", "", strings.TrimSpace(text), ""
	}
	var obj map[string]any
	if json.Unmarshal([]byte(text), &obj) == nil {
		recID, _ := obj["id"].(string)
		recState, _ := obj["state"].(string)
		recID = strings.TrimSpace(recID)
		switch strings.ToLower(strings.TrimSpace(recState)) {
		case "accepted", "running", "preparing", "uploading", "probing":
			if recID != "" {
				return "running", "", "", recID
			}
		case "tool_change_wait", "waiting_for_cutter":
			return "waiting_human", "#run", "", recID
		}
	}
	if strings.Contains(lower, `"waiting_for_cutter"`) || strings.Contains(lower, `"tool_change_wait"`) || strings.Contains(lower, "confirm the cutter") {
		return "waiting_human", "#run", "", ""
	}
	return "done", "", "", ""
}
