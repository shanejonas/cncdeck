package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/workspace"
)

const (
	defaultMCPTelemetryLimit = 300
	maxMCPTelemetryLimit     = 1800
)

func (s *Server) registerPillarTools() {
	// -------------------------------------------------------------------------
	// Pillar 1: Vacuum & Telemetry (Read)
	// -------------------------------------------------------------------------

	s.addTool(
		"get_vacuum_status",
		"Read live Carvera EXT dust-collector output state, firmware auto_ext_out setting, CNCdeck vacuum policy, and post-job cooldown status.",
		nil,
		func(ctx context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.VacuumStatus(ctx)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_telemetry",
		"Read recent machine telemetry samples (up to 1,800), recent watchdog alerts, and the active spindle stall/overtemperature watchdog policy.",
		objSchema(map[string]any{
			"limit": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"maximum":     maxMCPTelemetryLimit,
				"description": "Maximum number of recent telemetry samples to return (default 300, max 1800).",
			},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Limit *int `json:"limit"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			limit := defaultMCPTelemetryLimit
			if args.Limit != nil {
				if *args.Limit <= 0 {
					return toolErrMsg("limit must be a positive integer")
				}
				limit = *args.Limit
				if limit > maxMCPTelemetryLimit {
					limit = maxMCPTelemetryLimit
				}
			}
			policy, err := s.ctrl.WatchdogPolicy()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{
				"samples":  s.ctrl.RecentTelemetry(limit),
				"alerts":   s.ctrl.RecentWatchdogAlerts(),
				"watchdog": policy,
			})
		},
	)

	s.addTool(
		"list_flight_recordings",
		"List persisted per-job telemetry flight recordings with summary RPM, temperature, and watchdog alert counts.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.ListFlightRecordings()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_flight_recording",
		"Retrieve the full decimated telemetry flight recording (up to 1,800 samples) and alerts for a completed job ID.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Job record ID."},
		}, "job_id"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID string `json:"job_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.JobID) == "" {
				return toolErrMsg("job_id is required")
			}
			v, err := s.ctrl.GetFlightRecording(args.JobID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"analyze_flight_recording",
		"Correlate a saved flight recording's spindle load, PWM headroom, RPM droop, and acoustic chatter against CutSim physics predictions line-by-line, returning per-operation scorecards, hotspots, and conservatively damped CuttingCalibration proposals keyed by physical tool signature.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Job record ID."},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID string `json:"job_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.JobID) == "" {
				return toolErrMsg("job_id is required")
			}
			v, err := s.ctrl.AnalyzeFlightRecording(ctx, args.JobID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"get_media_recording_status",
		"Read the per-job webcam MP4 and microphone WAV recording policy and live recorder status.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			return toolJSON(s.ctrl.MediaRecorderStatus())
		},
	)

	s.addTool(
		"set_media_recording_policy",
		"Configure automatic per-job webcam MP4 and microphone WAV capture (including spindle-active-only gating, video FPS, CRF, bitrate cap, and retention cap).",
		objSchema(map[string]any{
			"enabled":                map[string]any{"type": "boolean", "description": "Enable automatic per-job A/V recording."},
			"record_video":           map[string]any{"type": "boolean", "description": "Record H.264 MP4 from the configured shop camera."},
			"record_audio":           map[string]any{"type": "boolean", "description": "Record 16 kHz mono WAV from the configured microphone."},
			"spindle_active_only":    map[string]any{"type": "boolean", "description": "Record only while the spindle is running (pauses during tool changes and holds)."},
			"split_by_operation":     map[string]any{"type": "boolean", "description": "Split multi-operation jobs into separate per-operation MP4 and WAV files under ops/ (default true)."},
			"video_fps":              map[string]any{"type": "integer", "minimum": 1, "maximum": 30, "description": "Target webcam recording framerate (default 12 fps)."},
			"video_crf":              map[string]any{"type": "integer", "minimum": 16, "maximum": 35, "description": "H.264 Constant Rate Factor quality target (16–35; lower is higher quality, default 26)."},
			"video_max_bitrate_kbps": map[string]any{"type": "integer", "minimum": 250, "maximum": 20000, "description": "Maximum H.264 video bitrate cap in kbps (250–20000, default 2500)."},
			"max_storage_mb":         map[string]any{"type": "integer", "minimum": 100, "maximum": 512000, "description": "Disk cap in MiB before pruning oldest job media directories (default 10240 MiB)."},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			cur, err := s.ctrl.MediaRecordingPolicy()
			if err != nil {
				cur = carvera.DefaultMediaRecordingPolicy()
			}
			var patch struct {
				Enabled             *bool `json:"enabled"`
				RecordVideo         *bool `json:"record_video"`
				RecordAudio         *bool `json:"record_audio"`
				SpindleActiveOnly   *bool `json:"spindle_active_only"`
				SplitByOperation    *bool `json:"split_by_operation"`
				VideoFPS            *int  `json:"video_fps"`
				VideoCRF            *int  `json:"video_crf"`
				VideoMaxBitrateKbps *int  `json:"video_max_bitrate_kbps"`
				MaxStorageMB        *int  `json:"max_storage_mb"`
			}
			if err := decodeArgs(raw, &patch); err != nil {
				return toolErrMsg(err.Error())
			}
			if patch.Enabled != nil {
				cur.Enabled = *patch.Enabled
			}
			if patch.RecordVideo != nil {
				cur.RecordVideo = *patch.RecordVideo
			}
			if patch.RecordAudio != nil {
				cur.RecordAudio = *patch.RecordAudio
			}
			if patch.SpindleActiveOnly != nil {
				cur.SpindleActiveOnly = *patch.SpindleActiveOnly
			}
			if patch.SplitByOperation != nil {
				cur.SplitByOperation = *patch.SplitByOperation
			}
			if patch.VideoFPS != nil {
				cur.VideoFPS = *patch.VideoFPS
			}
			if patch.VideoCRF != nil {
				if *patch.VideoCRF < 16 || *patch.VideoCRF > 35 {
					return toolErrMsg("video_crf must be between 16 and 35")
				}
				cur.VideoCRF = *patch.VideoCRF
			}
			if patch.VideoMaxBitrateKbps != nil {
				if *patch.VideoMaxBitrateKbps < 250 || *patch.VideoMaxBitrateKbps > 20000 {
					return toolErrMsg("video_max_bitrate_kbps must be between 250 and 20000")
				}
				cur.VideoMaxBitrateKbps = *patch.VideoMaxBitrateKbps
			}
			if patch.MaxStorageMB != nil {
				cur.MaxStorageMB = *patch.MaxStorageMB
			}
			saved, err := s.ctrl.SetMediaRecordingPolicy(cur)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(saved)
		},
	)

	s.addTool(
		"get_flight_media",
		"Inspect recorded webcam video (video.mp4), microphone audio (audio.wav), cutting-segment timestamps, and HTTP/local paths for a completed job.",
		objSchema(map[string]any{
			"job_id": map[string]any{"type": "string", "description": "Job record ID."},
		}, "job_id"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID string `json:"job_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			jobID := strings.TrimSpace(args.JobID)
			if jobID == "" {
				return toolErrMsg("job_id is required")
			}
			rec, err := s.ctrl.GetFlightRecording(jobID)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			videoPath, _, vErr := s.ctrl.FlightMediaPath(jobID, "video")
			audioPath, _, aErr := s.ctrl.FlightMediaPath(jobID, "audio")
			out := map[string]any{
				"job_id":             jobID,
				"job_name":           rec.JobName,
				"media":              rec.Media,
				"has_video":          vErr == nil,
				"has_audio":          aErr == nil,
				"video_url":          fmt.Sprintf("/telemetry/recordings/%s/video", jobID),
				"filtered_video_url": fmt.Sprintf("/telemetry/recordings/%s/video?filter=spindle", jobID),
				"audio_url":          fmt.Sprintf("/telemetry/recordings/%s/audio", jobID),
				"filtered_audio_url": fmt.Sprintf("/telemetry/recordings/%s/audio?filter=spindle", jobID),
				"bundle_url":         fmt.Sprintf("/telemetry/recordings/%s/bundle.zip", jobID),
			}
			if vErr == nil {
				out["video_path"] = videoPath
			}
			if aErr == nil {
				out["audio_path"] = audioPath
			}
			return toolJSON(out)
		},
	)

	s.addTool(
		"generate_flight_timelapse",
		"Generate a telemetry-synced H.264 MP4 timelapse from a completed flight recording's recorded video segments (mode: stepdowns or passes).",
		objSchema(map[string]any{
			"flight_id": map[string]any{
				"type":        "string",
				"description": "Completed flight recording / job ID.",
			},
			"mode": map[string]any{
				"type":        "string",
				"enum":        []string{"stepdowns", "passes"},
				"description": "Keyframe selection mode: stepdowns (default) or passes.",
			},
		}, "flight_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				FlightID string `json:"flight_id"`
				Mode     string `json:"mode"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			flightID := strings.TrimSpace(args.FlightID)
			if flightID == "" {
				return toolErrMsg("flight_id is required")
			}
			mode := strings.TrimSpace(args.Mode)
			if mode == "" {
				mode = carvera.TimelapseModeStepdowns
			}
			tl, err := s.ctrl.GenerateFlightTimelapse(ctx, flightID, mode)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(tl)
		},
	)

	s.addTool(
		"export_job_debug_bundle",
		"Package a job's G-code, flight telemetry/FFT JSON, post-run physics analysis, workspace & tool snapshots, visual checkpoints, video.mp4, and audio.wav into a single debug bundle .zip file on disk.",
		objSchema(map[string]any{
			"job_id":      map[string]any{"type": "string", "description": "Job record ID."},
			"output_path": map[string]any{"type": "string", "description": "Optional destination path for the .zip archive (defaults inside the job media directory)."},
		}, "job_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID      string `json:"job_id"`
				OutputPath string `json:"output_path"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			manifest, writtenPath, err := s.ctrl.ExportJobDebugBundle(ctx, args.JobID, args.OutputPath)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{
				"path":     writtenPath,
				"manifest": manifest,
			})
		},
	)

	// -------------------------------------------------------------------------
	// Learned Cutting Physics Calibrations (keyed by material + physical tool)
	// -------------------------------------------------------------------------

	s.addTool(
		"list_cutting_calibrations",
		"List empirical cutting physics calibrations learned from real runs, keyed by workpiece material and physical tool geometry signature (independent of tool slot number).",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.CuttingCalibrations()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"upsert_cutting_calibration",
		"Save or update an empirical cutting calibration keyed by workpiece material and physical tool_signature (e.g. endmill:d6.35:f3:carbide), used automatically by CutSim and OptiPath.",
		objSchema(map[string]any{
			"material":              map[string]any{"type": "string", "description": "Workpiece material (e.g. aluminum_6061, brass, delrin)."},
			"tool_signature":        map[string]any{"type": "string", "description": "Physical tool fingerprint (<kind>:d<diam2dp>:f<flutes>:<tool_material>[:r<cr>][:a<angle>])."},
			"tool_family":           map[string]any{"type": "string", "description": "Optional broader family signature (<kind>:f<flutes>:<tool_material>); auto-derived if omitted."},
			"tool_label":            map[string]any{"type": "string", "description": "Human-readable tool description for UI display."},
			"reference_stickout_mm": map[string]any{"type": "number", "description": "Stickout length in mm when this calibration was measured (used for L^3 cantilever scaling)."},
			"kc11_scale":            map[string]any{"type": "number", "description": "Empirical multiplier on nominal Kienzle specific cutting force kc1.1 (0.25–2.50)."},
			"max_power_w":           map[string]any{"type": "number", "description": "Calibrated spindle cutting power ceiling in Watts (0 = default)."},
			"max_force_n":           map[string]any{"type": "number", "description": "Calibrated cutting force ceiling in Newtons at reference_stickout_mm (0 = default)."},
			"max_deflection_mm":     map[string]any{"type": "number", "description": "Calibrated cantilever deflection ceiling in mm (0 = default)."},
			"avoid_chatter_hz":      map[string]any{"type": "array", "items": map[string]any{"type": "number"}, "description": "Observed chatter frequencies in Hz whose tooth-passing harmonics should be avoided."},
			"sample_count":          map[string]any{"type": "integer", "description": "Number of matched cutting telemetry samples supporting this calibration."},
			"confidence":            map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
			"source_job_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"notes":                 map[string]any{"type": "string", "description": "Rationale and run notes."},
		}, "material", "tool_signature"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var cal workspace.CuttingCalibration
			if err := decodeArgs(raw, &cal); err != nil {
				return toolErrMsg(err.Error())
			}
			saved, err := s.ctrl.UpsertCuttingCalibration(cal)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(saved)
		},
	)

	s.addTool(
		"delete_cutting_calibration",
		"Delete a learned cutting physics calibration by its canonical ID (\"<material>|<tool_signature>\").",
		objSchema(map[string]any{
			"id": map[string]any{"type": "string", "description": "Canonical calibration ID, e.g. aluminum_6061|endmill:d6.35:f3:carbide."},
		}, "id"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				ID string `json:"id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if err := s.ctrl.DeleteCuttingCalibration(args.ID); err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{"deleted": true, "id": args.ID})
		},
	)

	// -------------------------------------------------------------------------
	// Offline DB Program Library (System of Record in SQLite)
	// -------------------------------------------------------------------------

	s.addTool(
		"list_programs",
		"List all G-code programs stored in CNCdeck's SQLite database (works offline and while cutting; mill SD is staged just-in-time on job start).",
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
		"get_program",
		"Read the canonical G-code program text and metadata for a program_id from CNCdeck's SQLite database (works offline).",
		objSchema(map[string]any{
			"program_id": map[string]any{"type": "string", "description": "Program / job ID."},
			"start_line": map[string]any{"type": "integer", "minimum": 1, "description": "Optional 1-based start line for slicing large programs."},
			"max_lines":  map[string]any{"type": "integer", "minimum": 1, "description": "Optional maximum lines to return (omit to return full program)."},
		}, "program_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				ProgramID string `json:"program_id"`
				StartLine int    `json:"start_line"`
				MaxLines  int    `json:"max_lines"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			job, data, err := s.ctrl.JobProgram(ctx, strings.TrimSpace(args.ProgramID))
			if err != nil {
				return toolErrMsg(err.Error())
			}
			text := string(data)
			truncated := false
			lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
			totalLines := len(lines)
			if args.StartLine > 1 || args.MaxLines > 0 {
				startIdx := 0
				if args.StartLine > 1 {
					startIdx = args.StartLine - 1
				}
				if startIdx > len(lines) {
					startIdx = len(lines)
				}
				endIdx := len(lines)
				if args.MaxLines > 0 && startIdx+args.MaxLines < endIdx {
					endIdx = startIdx + args.MaxLines
					truncated = true
				}
				text = strings.Join(lines[startIdx:endIdx], "\n")
			}
			return toolJSON(map[string]any{
				"program_id":  job.ID,
				"name":        job.Name,
				"state":       job.State,
				"sha256":      job.SHA256,
				"bytes":       len(data),
				"total_lines": totalLines,
				"truncated":   truncated,
				"program":     text,
			})
		},
	)

	s.addTool(
		"save_program",
		"Store a new or revised G-code program directly into CNCdeck's SQLite program library (zero mill SD I/O; works offline and while cutting).",
		objSchema(map[string]any{
			"name":            map[string]any{"type": "string", "description": "Filename (e.g. part1_op1_tuned.nc)."},
			"program":         map[string]any{"type": "string", "description": "G-code program text."},
			"idempotency_key": map[string]any{"type": "string", "description": "Optional idempotency key."},
		}, "name", "program"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Name           string `json:"name"`
				Program        string `json:"program"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			key := strings.TrimSpace(args.IdempotencyKey)
			if key == "" {
				key = fmt.Sprintf("mcp-save-%d", time.Now().UnixNano())
			}
			op, err := s.ctrl.Prepare(ctx, args.Name, []byte(args.Program), key)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			job, _ := s.ctrl.Record(op.JobID)
			return toolJSON(map[string]any{
				"program_id": op.JobID,
				"operation":  op,
				"job":        job,
			})
		},
	)

	s.addTool(
		"delete_program",
		"Remove a non-active program/job record from CNCdeck's library.",
		objSchema(map[string]any{
			"program_id": map[string]any{"type": "string", "description": "Program / job ID to delete."},
		}, "program_id"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				ProgramID string `json:"program_id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if err := s.ctrl.DeleteJob(ctx, strings.TrimSpace(args.ProgramID)); err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{"deleted": true, "program_id": args.ProgramID})
		},
	)

	// -------------------------------------------------------------------------
	// Pillar 2: 3D Dexel Cut Simulation & CAD-vs-Cut Diff (Plan)
	// -------------------------------------------------------------------------

	cutToolSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"number":           map[string]any{"type": "integer"},
			"kind":             map[string]any{"type": "string", "enum": []string{"endmill", "ballnose", "chamfer", "vbit", "drill", "facemill"}},
			"diameter_mm":      map[string]any{"type": "number"},
			"flute_length_mm":  map[string]any{"type": "number"},
			"stickout_mm":      map[string]any{"type": "number"},
			"flutes":           map[string]any{"type": "integer"},
			"corner_radius_mm": map[string]any{"type": "number"},
			"tip_angle_deg":    map[string]any{"type": "number"},
		},
	}

	poseSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"position": map[string]any{
				"type":     "array",
				"items":    map[string]any{"type": "number"},
				"minItems": 3,
				"maxItems": 3,
			},
			"yaw_degrees": map[string]any{"type": "number"},
		},
	}

	meshSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":      map[string]any{"type": "string"},
			"positions": map[string]any{"type": "array", "items": map[string]any{"type": "number"}},
			"indices":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
		},
		"required": []string{"positions", "indices"},
	}

	s.addTool(
		"simulate_cut",
		"Simulate 2.5D dexel material removal of a G-code program against the workspace stock, check Carvera Air cutting engagement limits (MRR, chip load, depth of cut, rapid/through-cut faults), and optionally diff the resulting cut surface against a target CAD mesh.",
		objSchema(map[string]any{
			"program": map[string]any{
				"type":        "string",
				"description": "G-code program text to simulate (optional if program_id is given).",
			},
			"program_id": map[string]any{
				"type":        "string",
				"description": "Optional CNCdeck DB program/job ID to load and simulate directly without passing inline G-code.",
			},
			"material": map[string]any{
				"type":        "string",
				"enum":        []string{"aluminum_6061", "aluminum_7075", "brass", "delrin", "acrylic", "fr4", "hardwood"},
				"description": "Stock material for Carvera Air cutting engagement limits (default aluminum_6061).",
			},
			"resolution_mm": map[string]any{
				"type":        "number",
				"description": "Dexel cell pitch in mm (0.15–2.0 mm, default 0.5 mm).",
			},
			"use_tool_library": map[string]any{
				"type":        "boolean",
				"description": "When true (default), populate cutting tools from the CNCdeck tool library before applying explicit tools overrides.",
			},
			"use_learned_calibration": map[string]any{
				"type":        "boolean",
				"description": "When true (default), apply persisted empirical cutting calibrations matching material and physical tool geometry.",
			},
			"default_tool": cutToolSchema,
			"tools": map[string]any{
				"type":                 "object",
				"description":          "Optional map of tool number strings (e.g. \"1\") to CutTool overrides.",
				"additionalProperties": cutToolSchema,
			},
			"max_snapshots": map[string]any{
				"type":        "integer",
				"description": "Number of intermediate height-grid snapshots to capture (0–100).",
			},
			"target_model_id": map[string]any{
				"type":        "string",
				"description": "Optional cached workspace model SHA-256 ID to diff the cut surface against.",
			},
			"target_mesh":  meshSchema,
			"target_pose":  poseSchema,
			"tolerance_mm": map[string]any{"type": "number", "description": "CAD-vs-cut deviation tolerance in mm (default 0.05 mm)."},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Program               string                    `json:"program"`
				ProgramID             string                    `json:"program_id"`
				Material              string                    `json:"material"`
				ResolutionMM          float64                   `json:"resolution_mm"`
				UseToolLibrary        *bool                     `json:"use_tool_library"`
				UseLearnedCalibration *bool                     `json:"use_learned_calibration"`
				DefaultTool           *workspace.CutTool        `json:"default_tool"`
				Tools                 map[int]workspace.CutTool `json:"tools"`
				MaxSnapshots          int                       `json:"max_snapshots"`
				TargetModelID         string                    `json:"target_model_id"`
				TargetMesh            *workspace.Mesh           `json:"target_mesh"`
				TargetPose            *workspace.Pose           `json:"target_pose"`
				ToleranceMM           float64                   `json:"tolerance_mm"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			program := args.Program
			if program == "" && strings.TrimSpace(args.ProgramID) != "" {
				_, data, err := s.ctrl.JobProgram(ctx, strings.TrimSpace(args.ProgramID))
				if err != nil {
					return toolErrMsg(err.Error())
				}
				program = string(data)
			}
			if program == "" {
				return toolErrMsg("program or program_id is required")
			}
			setup, err := s.ctrl.Workspace()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			opts := workspace.CutSimOptions{
				ResolutionMM: args.ResolutionMM,
				Material:     args.Material,
				MaxSnapshots: args.MaxSnapshots,
				TargetPose:   args.TargetPose,
				ToleranceMM:  args.ToleranceMM,
			}
			if args.DefaultTool != nil {
				opts.DefaultTool = *args.DefaultTool
			}

			tools := make(map[int]workspace.CutTool)
			if args.UseToolLibrary == nil || *args.UseToolLibrary {
				libTools, err := s.ctrl.ListTools()
				if err != nil {
					return toolErrMsg(err.Error())
				}
				for _, td := range libTools {
					if ct, ok := cutToolFromLibrary(td); ok {
						tools[td.Number] = ct
					}
				}
			}
			for num, ct := range args.Tools {
				tools[num] = ct
			}
			if len(tools) > 0 {
				opts.Tools = tools
			}

			if args.TargetMesh != nil {
				opts.TargetPart = args.TargetMesh
			} else if strings.TrimSpace(args.TargetModelID) != "" {
				meshData, err := s.ctrl.WorkspaceModels().Mesh(strings.TrimSpace(args.TargetModelID))
				if err != nil {
					return toolErrMsg(fmt.Sprintf("target model %s: %v", args.TargetModelID, err))
				}
				opts.TargetPart = mergeCachedMeshData(meshData)
			}

			if args.UseLearnedCalibration == nil || *args.UseLearnedCalibration {
				if cals, err := s.ctrl.CuttingCalibrations(); err == nil && len(cals) > 0 {
					opts.Calibrations = cals
				}
			}

			res, err := workspace.SimulateCut(setup, []byte(program), opts)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(res)
		},
	)

	// -------------------------------------------------------------------------
	// Pillar 3: Metrology, Calibration, FAI & Auto-Leveling (Read / Plan)
	// -------------------------------------------------------------------------

	s.addTool(
		"get_probe_calibration",
		"Read the persisted 3D probe effective ball diameter and X/Y runout calibration.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.GetProbeCalibration()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"list_fai_reports",
		"List all persisted first-article inspection (FAI) reports ordered newest first.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.ListFAIReports()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"list_fai_plans",
		"List all staged first-article inspection (FAI) plans ordered newest first.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.ListFAIPlans()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"save_fai_plan",
		"Stage or update a CAD-derived first-article inspection (FAI) plan with nominal dimensions, tolerances, probe specs, and optional Virtual FAI predictions so it appears ready to run in Inspect & ops.",
		objSchema(map[string]any{
			"id":                map[string]any{"type": "string"},
			"name":              map[string]any{"type": "string"},
			"part_number":       map[string]any{"type": "string"},
			"setup_sheet_id":    map[string]any{"type": "string"},
			"job_id":            map[string]any{"type": "string"},
			"source":            map[string]any{"type": "string", "description": "Origin tag such as solidcraft, camcraft, agent, or manual."},
			"notes":             map[string]any{"type": "string"},
			"virtual_yield_pct": map[string]any{"type": "number", "description": "Optional overall predicted in-tolerance yield percentage (0-100) from Virtual FAI."},
			"features": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":                     map[string]any{"type": "string"},
						"name":                   map[string]any{"type": "string"},
						"kind":                   map[string]any{"type": "string", "enum": []string{"bore_diameter", "boss_width", "web_width", "pocket_width", "surface_z"}},
						"nominal_mm":             map[string]any{"type": "number"},
						"tolerance_plus_mm":      map[string]any{"type": "number"},
						"tolerance_minus_mm":     map[string]any{"type": "number"},
						"probe_spec":             map[string]any{"type": "object"},
						"source":                 map[string]any{"type": "string"},
						"notes":                  map[string]any{"type": "string"},
						"predicted_deviation_mm": map[string]any{"type": "number"},
						"predicted_yield_pct":    map[string]any{"type": "number"},
					},
					"required": []string{"name", "kind", "nominal_mm"},
				},
			},
		}, "name", "features"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			var plan carvera.FAIPlan
			if err := decodeArgs(raw, &plan); err != nil {
				return toolErrMsg(err.Error())
			}
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.SaveFAIPlan(plan)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"delete_fai_plan",
		"Delete a staged first-article inspection (FAI) plan by ID.",
		objSchema(map[string]any{
			"id": map[string]any{"type": "string"},
		}, "id"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			var args struct {
				ID string `json:"id"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			if err := s.ctrl.DeleteFAIPlan(strings.TrimSpace(args.ID)); err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{"deleted": true, "id": strings.TrimSpace(args.ID)})
		},
	)

	s.addTool(
		"list_surface_maps",
		"List all completed Z auto-leveling surface probe maps ordered newest first.",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			v, err := s.ctrl.ListSurfaceMaps()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"review_surface_map",
		"Validate machine readiness and travel limits for an auto-leveling Z surface probe grid and issue a 2-minute expiring review_id for run_surface_map.",
		objSchema(map[string]any{
			"wcs":              map[string]any{"type": "string", "enum": []string{"G54", "G55", "G56", "G57", "G58", "G59"}},
			"origin_x_mm":      map[string]any{"type": "number"},
			"origin_y_mm":      map[string]any{"type": "number"},
			"width_x_mm":       map[string]any{"type": "number"},
			"height_y_mm":      map[string]any{"type": "number"},
			"nx":               map[string]any{"type": "integer", "minimum": 2, "maximum": 25},
			"ny":               map[string]any{"type": "integer", "minimum": 2, "maximum": 25},
			"clearance_z_mm":   map[string]any{"type": "number"},
			"search_depth_mm":  map[string]any{"type": "number"},
			"feed_mm_min":      map[string]any{"type": "number"},
			"reference_z_mode": map[string]any{"type": "string", "enum": []string{"origin", "mean", "zero"}},
		}, "width_x_mm", "height_y_mm", "nx", "ny"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var spec carvera.SurfaceMapSpec
			if err := decodeArgs(raw, &spec); err != nil {
				return toolErrMsg(err.Error())
			}
			v, err := s.ctrl.ReviewSurfaceMap(ctx, spec)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"warp_gcode_with_surface_map",
		"Apply bilinear Z auto-leveling from a persisted surface map to a G-code program without modifying controller files.",
		objSchema(map[string]any{
			"surface_map_id": map[string]any{"type": "string", "description": "Persisted surface map ID."},
			"program":        map[string]any{"type": "string", "description": "G-code program text to warp."},
			"max_segment_mm": map[string]any{"type": "number", "description": "Maximum subdivided XY segment length in mm (0.25–20 mm, default 2.0 mm)."},
		}, "surface_map_id", "program"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				SurfaceMapID string  `json:"surface_map_id"`
				Program      string  `json:"program"`
				MaxSegmentMM float64 `json:"max_segment_mm"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if strings.TrimSpace(args.SurfaceMapID) == "" || args.Program == "" {
				return toolErrMsg("surface_map_id and program are required")
			}
			warped, report, err := s.ctrl.WarpProgramWithSurfaceMap(args.SurfaceMapID, []byte(args.Program), args.MaxSegmentMM)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(map[string]any{
				"program": string(warped),
				"report":  report,
			})
		},
	)

	// -------------------------------------------------------------------------
	// Pillar 4: Workholding Presets & BVH Mesh Clearance (Read / Plan)
	// -------------------------------------------------------------------------

	s.addTool(
		"list_workholding_presets",
		"List standard Carvera Air and SMW workholding hardware presets (toe clamps, step clamps, locating pins, spoilboard, tape bed, soft jaws).",
		nil,
		func(_ context.Context, _ json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionRead, "", "", "", nil, nil); !ok {
				return res
			}
			return toolJSON(workspace.WorkholdingPresets())
		},
	)

	s.addTool(
		"check_mesh_clearance",
		"Check G-code moves against exact triangle meshes attached to workspace fixtures using AABB BVH clearance tests.",
		objSchema(map[string]any{
			"program": map[string]any{"type": "string", "description": "G-code program text."},
			"tool": map[string]any{
				"type":        "object",
				"description": "Optional explicit cylindrical cutter and holder envelope.",
				"properties": map[string]any{
					"diameter_mm":        map[string]any{"type": "number"},
					"stickout_mm":        map[string]any{"type": "number"},
					"holder_diameter_mm": map[string]any{"type": "number"},
					"holder_length_mm":   map[string]any{"type": "number"},
				},
			},
			"tool_number": map[string]any{
				"type":        "integer",
				"description": "Optional tool library number to populate the cylindrical envelope when tool is omitted.",
			},
		}, "program"),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				Program    string                  `json:"program"`
				Tool       *workspace.ToolEnvelope `json:"tool"`
				ToolNumber *int                    `json:"tool_number"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			if args.Program == "" {
				return toolErrMsg("program is required")
			}
			toolEnv := args.Tool
			if toolEnv == nil && args.ToolNumber != nil {
				toolEnv = s.ctrl.ToolEnvelopeFor(*args.ToolNumber)
			}
			if toolEnv != nil {
				if err := validateToolEnvelope(*toolEnv); err != nil {
					return toolErrMsg(err.Error())
				}
			}
			setup, err := s.ctrl.Workspace()
			if err != nil {
				return toolErrMsg(err.Error())
			}
			zero := 0.0
			report, err := gcode.Inspect([]byte(args.Program), gcode.Setup{
				IncludeMoves:   true,
				AllowMultiTool: true,
				TLO:            &zero,
				G92:            []float64{0, 0, 0},
				WorkOffsets:    map[string][]float64{"G54": {0, 0, 0}},
			})
			if err != nil {
				return toolErrMsg(err.Error())
			}
			cache := s.ctrl.WorkspaceModels()
			obstacles := make([]workspace.MeshObstacle, 0, len(setup.Fixtures))
			for _, f := range setup.Fixtures {
				if f.ModelID == "" {
					continue
				}
				meshData, err := cache.Mesh(f.ModelID)
				if err != nil {
					return toolErrMsg(fmt.Sprintf("fixture %q model %s: %v", f.ID, f.ModelID, err))
				}
				md := meshData
				obstacles = append(obstacles, workspace.MeshObstacle{
					ID:   f.ID,
					Name: f.Name,
					Pose: f.Pose,
					Data: &md,
					BVH:  workspace.BuildBVHFromMeshData(md, f.Pose),
				})
			}
			res := workspace.CheckMeshClearance(report.Moves, setup.WorkOrigin, obstacles, toolEnv)
			return toolJSON(res)
		},
	)

	// -------------------------------------------------------------------------
	// Pillar 5: Safe Mid-Job Restart-from-Line (Plan)
	// -------------------------------------------------------------------------

	s.addTool(
		"plan_job_restart",
		"Reconstruct modal G-code state before a target line and synthesize a self-contained restart program from either a stored job_id or inline program text.",
		objSchema(map[string]any{
			"job_id":             map[string]any{"type": "string", "description": "Optional stored machining job ID to download from the controller."},
			"program":            map[string]any{"type": "string", "description": "Optional inline G-code program text (used when job_id is omitted)."},
			"target_line":        map[string]any{"type": "integer", "minimum": 1, "description": "1-based source line number to resume from."},
			"clearance_z_mm":     map[string]any{"type": "number", "description": "Safe work-coordinate Z height for initial retract and XY reposition (default 5 mm)."},
			"plunge_feed_mm_min": map[string]any{"type": "number", "description": "Controlled plunge feed rate in mm/min to return to resume Z (default 100 mm/min)."},
		}, "target_line"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			if ok, res := s.gateAction(carvera.ActionPlan, "", "", "", nil, nil); !ok {
				return res
			}
			var args struct {
				JobID           string   `json:"job_id"`
				Program         string   `json:"program"`
				TargetLine      int      `json:"target_line"`
				ClearanceZMM    *float64 `json:"clearance_z_mm"`
				PlungeFeedMMMin *float64 `json:"plunge_feed_mm_min"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return toolErrMsg(err.Error())
			}
			var data []byte
			if strings.TrimSpace(args.JobID) != "" {
				_, programData, err := s.ctrl.JobProgram(ctx, strings.TrimSpace(args.JobID))
				if err != nil {
					return toolErrMsg(err.Error())
				}
				data = programData
			} else if args.Program != "" {
				data = []byte(args.Program)
			} else {
				return toolErrMsg("either job_id or program is required")
			}

			clearanceZ := 5.0
			if args.ClearanceZMM != nil {
				clearanceZ = *args.ClearanceZMM
			}
			plungeFeed := 100.0
			if args.PlungeFeedMMMin != nil {
				plungeFeed = *args.PlungeFeedMMMin
			}
			plan, err := gcode.BuildRestartProgram(data, args.TargetLine, clearanceZ, plungeFeed)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(plan)
		},
	)

	// -------------------------------------------------------------------------
	// Act / Configure Tools (Autonomy Policy + Automatic Proposal Creation)
	// -------------------------------------------------------------------------

	s.addTool(
		"set_vacuum_policy",
		"Update CNCdeck's automatic EXT dust-collector vacuum policy (auto_ext, cooldown_seconds, pause_during_tool_change, power_percent).",
		objSchema(map[string]any{
			"auto_ext":                 map[string]any{"type": "boolean"},
			"cooldown_seconds":         map[string]any{"type": "integer", "minimum": 0, "maximum": 120},
			"pause_during_tool_change": map[string]any{"type": "boolean"},
			"power_percent":            map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			var policy carvera.VacuumPolicy
			if err := decodeArgs(raw, &policy); err != nil {
				return toolErrMsg(err.Error())
			}
			if ok, res := s.gateAction(
				carvera.ActionOverride,
				"set_vacuum_policy",
				"Update EXT vacuum policy",
				fmt.Sprintf("Set auto_ext=%v, cooldown=%ds, pause_during_tool_change=%v", policy.AutoEXT, policy.CooldownSeconds, policy.PauseDuringToolChange),
				policy,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.SetVacuumPolicy(policy)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"set_ext_vacuum",
		"Toggle the Carvera EXT dust-collector accessory output live (M851 S100 / M852) during Idle, Run, Pause, or Hold.",
		objSchema(map[string]any{
			"enabled": map[string]any{"type": "boolean", "description": "True to turn EXT vacuum output on, false to turn it off."},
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
			if ok, res := s.gateAction(
				carvera.ActionOverride,
				"set_ext_vacuum",
				"Turn EXT vacuum "+stateLabel,
				"Toggle Carvera EXT dust-collector output live: "+stateLabel,
				map[string]any{"enabled": *args.Enabled},
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.SetEXTLive(ctx, *args.Enabled)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"set_watchdog_policy",
		"Update the spindle RPM droop and overtemperature telemetry watchdog policy.",
		objSchema(map[string]any{
			"enabled":             map[string]any{"type": "boolean"},
			"rpm_droop_percent":   map[string]any{"type": "number", "minimum": 10, "maximum": 80},
			"min_target_rpm":      map[string]any{"type": "number", "minimum": 1000, "maximum": 24000},
			"consecutive_samples": map[string]any{"type": "integer", "minimum": 2, "maximum": 20},
			"max_spindle_temp_c":  map[string]any{"type": "number", "minimum": 40, "maximum": 100},
			"action":              map[string]any{"type": "string", "enum": []string{"alert", "feed_drop_50", "hold"}},
		}),
		func(_ context.Context, raw json.RawMessage) toolCallResult {
			var policy carvera.WatchdogPolicy
			if err := decodeArgs(raw, &policy); err != nil {
				return toolErrMsg(err.Error())
			}
			if ok, res := s.gateAction(
				carvera.ActionOverride,
				"set_watchdog_policy",
				"Update telemetry watchdog policy",
				fmt.Sprintf("Set watchdog enabled=%v, action=%s, rpm_droop=%.1f%%, max_temp=%.1fC", policy.Enabled, policy.Action, policy.RPMDroopPercent, policy.MaxSpindleTempC),
				policy,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.SetWatchdogPolicy(policy)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"calibrate_probe",
		"Run a 4-point 3D probe effective ball diameter and X/Y runout calibration cycle against a known ring bore or gauge block.",
		objSchema(map[string]any{
			"reference_kind":           map[string]any{"type": "string", "enum": []string{"ring", "block"}},
			"known_x_mm":               map[string]any{"type": "number"},
			"known_y_mm":               map[string]any{"type": "number"},
			"nominal_ball_diameter_mm": map[string]any{"type": "number"},
			"probe_depth_mm":           map[string]any{"type": "number"},
			"search_mm":                map[string]any{"type": "number"},
			"clearance_mm":             map[string]any{"type": "number"},
			"feed_mm_min":              map[string]any{"type": "number"},
		}, "reference_kind", "known_x_mm"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var spec carvera.ProbeCalibrationSpec
			if err := decodeArgs(raw, &spec); err != nil {
				return toolErrMsg(err.Error())
			}
			if ok, res := s.gateAction(
				carvera.ActionProbe,
				"calibrate_probe",
				fmt.Sprintf("Calibrate 3D probe (%s)", spec.ReferenceKind),
				fmt.Sprintf("Run 4-point 3D probe calibration against %s reference (X=%.3f mm, Y=%.3f mm)", spec.ReferenceKind, spec.KnownXMM, spec.KnownYMM),
				spec,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.CalibrateProbe(ctx, spec, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"probe_stock_angle",
		"Probe two points along a stock edge to measure CCW skew angle and optionally apply WCS rotation.",
		objSchema(map[string]any{
			"wcs":            map[string]any{"type": "string", "enum": []string{"G54", "G55", "G56", "G57", "G58", "G59"}},
			"edge":           map[string]any{"type": "string", "enum": []string{"front_y", "back_y", "left_x", "right_x"}},
			"span_mm":        map[string]any{"type": "number"},
			"search_mm":      map[string]any{"type": "number"},
			"feed_mm_min":    map[string]any{"type": "number"},
			"apply_rotation": map[string]any{"type": "boolean"},
			"auto_stage": map[string]any{
				"type":        "boolean",
				"description": "Automatically transit at safe clearance Z to the stock edge start position before probing (zero-jog workflow).",
			},
		}, "edge", "span_mm"),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var spec carvera.StockAngleSpec
			if err := decodeArgs(raw, &spec); err != nil {
				return toolErrMsg(err.Error())
			}
			if ok, res := s.gateAction(
				carvera.ActionProbe,
				"probe_stock_angle",
				fmt.Sprintf("Probe stock angle (%s)", spec.Edge),
				fmt.Sprintf("Probe 2 points spaced %.2f mm along %s edge in %s", spec.SpanMM, spec.Edge, spec.WCS),
				spec,
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.ProbeStockAngle(ctx, spec, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"run_fai_plan",
		"Execute a multi-feature first-article inspection (FAI) probing plan and persist the tolerance report.",
		objSchema(map[string]any{
			"plan_id":        map[string]any{"type": "string", "description": "Optional staged FAI plan ID from save_fai_plan / list_fai_plans (runs that plan directly without repeating features)."},
			"id":             map[string]any{"type": "string"},
			"name":           map[string]any{"type": "string"},
			"part_number":    map[string]any{"type": "string"},
			"setup_sheet_id": map[string]any{"type": "string"},
			"job_id":         map[string]any{"type": "string"},
			"features": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":                     map[string]any{"type": "string"},
						"name":                   map[string]any{"type": "string"},
						"kind":                   map[string]any{"type": "string", "enum": []string{"bore_diameter", "boss_width", "web_width", "pocket_width", "surface_z"}},
						"nominal_mm":             map[string]any{"type": "number"},
						"tolerance_plus_mm":      map[string]any{"type": "number"},
						"tolerance_minus_mm":     map[string]any{"type": "number"},
						"probe_spec":             map[string]any{"type": "object"},
						"predicted_deviation_mm": map[string]any{"type": "number"},
						"predicted_yield_pct":    map[string]any{"type": "number"},
					},
					"required": []string{"name", "kind", "nominal_mm"},
				},
			},
		}),
		func(ctx context.Context, raw json.RawMessage) toolCallResult {
			var req struct {
				PlanID string `json:"plan_id"`
				carvera.FAIPlan
			}
			if err := decodeArgs(raw, &req); err != nil {
				return toolErrMsg(err.Error())
			}
			plan := req.FAIPlan
			if pid := strings.TrimSpace(req.PlanID); pid != "" {
				loaded, err := s.ctrl.GetFAIPlan(pid)
				if err != nil {
					return toolErrMsg(err.Error())
				}
				plan = loaded
			}
			if ok, res := s.gateAction(
				carvera.ActionProbe,
				"run_fai_plan",
				"Run FAI plan: "+plan.Name,
				fmt.Sprintf("Execute first-article inspection plan %q with %d feature(s)", plan.Name, len(plan.Features)),
				plan,
				nil,
			); !ok {
				return res
			}
			// Detach from short MCP transport timeouts so a multi-feature probing plan
			// finishes cleanly, persists its full report, and parks safely while still
			// honoring HALT / E-stop and a 15-minute ceiling.
			faiCtx, faiCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
			defer faiCancel()
			v, err := s.ctrl.RunFAIPlan(faiCtx, plan, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)

	s.addTool(
		"run_surface_map",
		"Execute a previously reviewed auto-leveling Z surface probing grid and persist the resulting surface map.",
		objSchema(map[string]any{
			"review_id": map[string]any{"type": "string", "description": "Expiring review ID from review_surface_map."},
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
			if ok, res := s.gateAction(
				carvera.ActionProbe,
				"run_surface_map",
				"Run Z surface map",
				fmt.Sprintf("Execute reviewed auto-leveling surface map %s", args.ReviewID),
				map[string]any{"review_id": args.ReviewID},
				nil,
			); !ok {
				return res
			}
			v, err := s.ctrl.RunSurfaceMap(ctx, args.ReviewID, true)
			if err != nil {
				return toolErrMsg(err.Error())
			}
			return toolJSON(v)
		},
	)
}

func cutToolFromLibrary(td carvera.ToolDefinition) (workspace.CutTool, bool) {
	kind := strings.ToLower(strings.TrimSpace(td.Kind))
	switch kind {
	case "endmill", "ballnose", "chamfer", "vbit", "drill", "facemill":
	case "engraver":
		kind = "vbit"
	default:
		return workspace.CutTool{}, false
	}
	return workspace.CutTool{
		Number:         td.Number,
		Kind:           kind,
		DiameterMM:     td.DiameterMM,
		FluteLengthMM:  td.FluteLengthMM,
		StickoutMM:     td.StickoutMM,
		Flutes:         td.Flutes,
		CornerRadiusMM: td.CornerRadiusMM,
	}, true
}

func mergeCachedMeshData(data workspace.MeshData) *workspace.Mesh {
	if len(data.Meshes) == 0 {
		return nil
	}
	if len(data.Meshes) == 1 {
		m := data.Meshes[0]
		return &m
	}
	merged := workspace.Mesh{Name: data.Meshes[0].Name}
	for _, m := range data.Meshes {
		base := uint32(len(merged.Positions) / 3)
		merged.Positions = append(merged.Positions, m.Positions...)
		for _, idx := range m.Indices {
			merged.Indices = append(merged.Indices, idx+base)
		}
	}
	return &merged
}

func validateToolEnvelope(t workspace.ToolEnvelope) error {
	for _, v := range []float64{t.Diameter, t.Stickout, t.HolderDiameter, t.HolderLength} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 500 {
			return errors.New("tool envelope dimensions must be positive and at most 500 mm")
		}
	}
	return nil
}
