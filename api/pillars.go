package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/workspace"
)

const (
	defaultTelemetryLimit = 300
	maxTelemetryLimit     = 1800
	maxProgramJSONBytes   = 48 << 20
)

type cutSimRequest struct {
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

func (s Server) pillarRoutes(mux *http.ServeMux) {
	// -------------------------------------------------------------------------
	// Pillar 1: Vacuum & Telemetry
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /vacuum", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.VacuumStatus(r.Context())
		respond(w, v, err)
	})
	mux.HandleFunc("PUT /vacuum/policy", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.VacuumPolicy
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.SetVacuumPolicy(q)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /vacuum/ext", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		if q.Enabled == nil {
			respond(w, nil, errors.New("enabled is required"))
			return
		}
		v, err := s.Machine.SetEXTLive(r.Context(), *q.Enabled)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /telemetry", func(w http.ResponseWriter, r *http.Request) {
		limit := defaultTelemetryLimit
		if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
			n, err := strconv.Atoi(rawLimit)
			if err != nil || n <= 0 {
				respond(w, nil, errors.New("limit must be a positive integer"))
				return
			}
			if n > maxTelemetryLimit {
				n = maxTelemetryLimit
			}
			limit = n
		}
		policy, err := s.Machine.WatchdogPolicy()
		if err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, map[string]any{
			"samples":  s.Machine.RecentTelemetry(limit),
			"alerts":   s.Machine.RecentWatchdogAlerts(),
			"watchdog": policy,
		}, nil)
	})
	mux.HandleFunc("PUT /telemetry/watchdog", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.WatchdogPolicy
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.SetWatchdogPolicy(q)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /telemetry/recordings", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.ListFlightRecordingSummaries()
		respond(w, v, err)
	})
	mux.HandleFunc("GET /telemetry/recordings/{jobId}", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.GetFlightRecording(r.PathValue("jobId"))
		respond(w, v, err)
	})
	mux.HandleFunc("GET /telemetry/recordings/{jobId}/analysis", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.AnalyzeFlightRecording(r.Context(), r.PathValue("jobId"))
		respond(w, v, err)
	})
	mux.HandleFunc("GET /telemetry/media-policy", func(w http.ResponseWriter, r *http.Request) {
		respond(w, s.Machine.MediaRecorderStatus(), nil)
	})
	handlePutMediaPolicy := func(w http.ResponseWriter, r *http.Request) {
		var q carvera.MediaRecordingPolicy
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		if q.VideoCRF != 0 && (q.VideoCRF < 16 || q.VideoCRF > 35) {
			respond(w, nil, errors.New("video_crf must be between 16 and 35"))
			return
		}
		if q.VideoMaxBitrateKbps != 0 && (q.VideoMaxBitrateKbps < 250 || q.VideoMaxBitrateKbps > 20000) {
			respond(w, nil, errors.New("video_max_bitrate_kbps must be between 250 and 20000"))
			return
		}
		v, err := s.Machine.SetMediaRecordingPolicy(q)
		respond(w, v, err)
	}
	mux.HandleFunc("PUT /telemetry/media-policy", handlePutMediaPolicy)
	mux.HandleFunc("PUT /media/policy", handlePutMediaPolicy)
	mux.HandleFunc("GET /telemetry/recordings/{jobId}/media", func(w http.ResponseWriter, r *http.Request) {
		jobID := r.PathValue("jobId")
		rec, err := s.Machine.GetFlightRecording(jobID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		videoPath, _, videoErr := s.Machine.FlightMediaPath(jobID, "video")
		audioPath, _, audioErr := s.Machine.FlightMediaPath(jobID, "audio")
		respond(w, map[string]any{
			"job_id":     jobID,
			"job_name":   rec.JobName,
			"media":      rec.Media,
			"has_video":  videoErr == nil && videoPath != "",
			"has_audio":  audioErr == nil && audioPath != "",
			"video_url":  fmt.Sprintf("/telemetry/recordings/%s/video", jobID),
			"audio_url":  fmt.Sprintf("/telemetry/recordings/%s/audio", jobID),
			"bundle_url": fmt.Sprintf("/telemetry/recordings/%s/bundle.zip", jobID),
		}, nil)
	})
	mux.HandleFunc("GET /telemetry/recordings/{jobId}/video", func(w http.ResponseWriter, r *http.Request) {
		segIdx := -1
		if raw := strings.TrimSpace(r.URL.Query().Get("seg")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				respond(w, nil, errors.New("seg must be a non-negative integer"))
				return
			}
			segIdx = n
		}
		jobID := r.PathValue("jobId")
		download := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("filter")), "spindle") {
			mp4Path, stats, fallback, err := s.Machine.EnsureSpindleFilteredVideo(r.Context(), jobID, segIdx)
			if err != nil {
				respond(w, nil, err)
				return
			}
			if fallback {
				w.Header().Set("X-CNCdeck-Audio-Filter", "raw-fallback")
			} else {
				w.Header().Set("X-CNCdeck-Audio-Filter", "spindle")
				w.Header().Set("X-CNCdeck-Noise-Reduction-DB", fmt.Sprintf("%.1f", stats.NoiseFloorReductionDB))
				if stats.Method != "" {
					w.Header().Set("X-CNCdeck-Filter-Method", stats.Method)
				}
			}
			serveMediaFileContent(w, r, mp4Path, "video/mp4", download)
			return
		}
		filePath, ct, err := s.Machine.FlightMediaSegmentPath(jobID, segIdx, "video")
		if err != nil {
			respond(w, nil, err)
			return
		}
		serveMediaFileContent(w, r, filePath, ct, download)
	})
	mux.HandleFunc("GET /telemetry/recordings/{jobId}/audio", func(w http.ResponseWriter, r *http.Request) {
		segIdx := -1
		if raw := strings.TrimSpace(r.URL.Query().Get("seg")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				respond(w, nil, errors.New("seg must be a non-negative integer"))
				return
			}
			segIdx = n
		}
		jobID := r.PathValue("jobId")
		download := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("filter")), "spindle") {
			wavPath, stats, err := s.Machine.EnsureSpindleFilteredAudio(jobID, segIdx)
			if err != nil {
				respond(w, nil, err)
				return
			}
			w.Header().Set("X-CNCdeck-Audio-Filter", "spindle")
			w.Header().Set("X-CNCdeck-Noise-Reduction-DB", fmt.Sprintf("%.1f", stats.NoiseFloorReductionDB))
			if stats.Method != "" {
				w.Header().Set("X-CNCdeck-Filter-Method", stats.Method)
			}
			serveMediaFileContent(w, r, wavPath, "audio/wav", download)
			return
		}
		filePath, ct, err := s.Machine.FlightMediaSegmentPath(jobID, segIdx, "audio")
		if err != nil {
			respond(w, nil, err)
			return
		}
		serveMediaFileContent(w, r, filePath, ct, download)
	})
	mux.HandleFunc("GET /telemetry/recordings/{jobId}/bundle.zip", func(w http.ResponseWriter, r *http.Request) {
		jobID := strings.TrimSpace(r.PathValue("jobId"))
		_, recErr := s.Machine.GetFlightRecording(jobID)
		_, _, jobErr := s.Machine.JobProgram(r.Context(), jobID)
		if recErr != nil && jobErr != nil {
			respond(w, nil, recErr)
			return
		}
		safeName := strings.Map(func(ch rune) rune {
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
				return ch
			}
			return '_'
		}, jobID)
		if safeName == "" {
			safeName = "job"
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="cncdeck-debug-%s.zip"`, safeName))
		w.WriteHeader(http.StatusOK)
		_, _ = s.Machine.WriteJobDebugBundle(r.Context(), jobID, w)
	})
	handleGenerateTimelapse := func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			id = strings.TrimSpace(r.PathValue("jobId"))
		}
		var q struct {
			Mode string `json:"mode"`
		}
		if r.Body != nil {
			if err := decodeOptional(w, r, &q); err != nil {
				respond(w, nil, err)
				return
			}
		}
		mode := strings.TrimSpace(q.Mode)
		if mode == "" {
			mode = carvera.TimelapseModeStepdowns
		}
		v, err := s.Machine.GenerateFlightTimelapse(r.Context(), id, mode)
		respond(w, v, err)
	}
	handleServeTimelapse := func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			id = strings.TrimSpace(r.PathValue("jobId"))
		}
		filename := strings.TrimSpace(r.PathValue("filename"))
		if !validTimelapseFilenameParam(filename) {
			respond(w, nil, errors.New("invalid timelapse filename"))
			return
		}
		filePath, err := s.Machine.FlightTimelapseFilePath(id, filename)
		if err != nil {
			respond(w, nil, err)
			return
		}
		download := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")
		w.Header().Set("Content-Type", "video/mp4")
		if download {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(filePath)))
		}
		http.ServeFile(w, r, filePath)
	}
	mux.HandleFunc("POST /flights/{id}/timelapse", handleGenerateTimelapse)
	mux.HandleFunc("GET /flights/{id}/media/timelapse/{filename}", handleServeTimelapse)
	mux.HandleFunc("POST /telemetry/recordings/{jobId}/timelapse", handleGenerateTimelapse)
	mux.HandleFunc("GET /telemetry/recordings/{jobId}/timelapse/{filename}", handleServeTimelapse)

	// -------------------------------------------------------------------------
	// Learned Cutting Physics Calibrations (keyed by material + tool signature)
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /calibrations", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.CuttingCalibrations()
		respond(w, v, err)
	})
	mux.HandleFunc("PUT /calibrations", func(w http.ResponseWriter, r *http.Request) {
		var q workspace.CuttingCalibration
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.UpsertCuttingCalibration(q)
		respond(w, v, err)
	})
	mux.HandleFunc("DELETE /calibrations", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		err := s.Machine.DeleteCuttingCalibration(id)
		respond(w, map[string]any{"deleted": id}, err)
	})
	mux.HandleFunc("DELETE /calibrations/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		err := s.Machine.DeleteCuttingCalibration(id)
		respond(w, map[string]any{"deleted": id}, err)
	})

	// -------------------------------------------------------------------------
	// Pillar 2: 3D Dexel Cut Simulation & CAD-vs-Cut Diff
	// -------------------------------------------------------------------------
	mux.HandleFunc("POST /workspace/simulate-cut", func(w http.ResponseWriter, r *http.Request) {
		var q cutSimRequest
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}
		opts := workspace.CutSimOptions{
			ResolutionMM: q.ResolutionMM,
			Material:     q.Material,
			MaxSnapshots: q.MaxSnapshots,
			TargetPose:   q.TargetPose,
			ToleranceMM:  q.ToleranceMM,
		}
		if q.DefaultTool != nil {
			opts.DefaultTool = *q.DefaultTool
		}

		tools := make(map[int]workspace.CutTool)
		if q.UseToolLibrary == nil || *q.UseToolLibrary {
			libTools, err := s.Machine.ListTools()
			if err != nil {
				respond(w, nil, err)
				return
			}
			for _, td := range libTools {
				if ct, ok := cutToolFromDefinition(td); ok {
					tools[td.Number] = ct
				}
			}
		}
		for num, ct := range q.Tools {
			tools[num] = ct
		}
		if len(tools) > 0 {
			opts.Tools = tools
		}

		if q.TargetMesh != nil {
			opts.TargetPart = q.TargetMesh
		} else if strings.TrimSpace(q.TargetModelID) != "" {
			meshData, err := s.Machine.WorkspaceModels().Mesh(strings.TrimSpace(q.TargetModelID))
			if err != nil {
				respond(w, nil, fmt.Errorf("target model %s: %w", q.TargetModelID, err))
				return
			}
			opts.TargetPart = mergeMeshData(meshData)
		}

		program := q.Program
		if program == "" && strings.TrimSpace(q.ProgramID) != "" {
			_, data, err := s.Machine.JobProgram(r.Context(), strings.TrimSpace(q.ProgramID))
			if err != nil {
				respond(w, nil, err)
				return
			}
			program = string(data)
		}
		if q.UseLearnedCalibration == nil || *q.UseLearnedCalibration {
			if cals, err := s.Machine.CuttingCalibrations(); err == nil && len(cals) > 0 {
				opts.Calibrations = cals
			}
		}

		res, err := workspace.SimulateCut(setup, []byte(program), opts)
		respond(w, res, err)
	})

	// -------------------------------------------------------------------------
	// Pillar 3: Metrology, Calibration, FAI & Auto-Leveling
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /metrology/probe-calibration", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.GetProbeCalibration()
		if errors.Is(err, carvera.ErrProbeCalibrationNotFound) {
			respond(w, map[string]any{"calibrated": false}, nil)
			return
		}
		respond(w, v, err)
	})
	mux.HandleFunc("POST /metrology/probe-calibration/run", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Spec      carvera.ProbeCalibrationSpec `json:"spec"`
			Confirmed bool                         `json:"confirmed"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.CalibrateProbe(r.Context(), q.Spec, q.Confirmed)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /metrology/stock-angle", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.LatestStockAngle()
		respond(w, v, err)
	})
	mux.HandleFunc("POST /metrology/stock-angle", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Spec      carvera.StockAngleSpec `json:"spec"`
			Confirmed bool                   `json:"confirmed"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.ProbeStockAngle(r.Context(), q.Spec, q.Confirmed)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /metrology/fai", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.ListFAIReports()
		respond(w, v, err)
	})
	mux.HandleFunc("GET /metrology/fai/plans", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.ListFAIPlans()
		respond(w, v, err)
	})
	mux.HandleFunc("POST /metrology/fai/plans", func(w http.ResponseWriter, r *http.Request) {
		var plan carvera.FAIPlan
		if err := decodeMax(w, r, &plan, 1<<20); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.SaveFAIPlan(plan)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /metrology/fai/plans/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.GetFAIPlan(r.PathValue("id"))
		respond(w, v, err)
	})
	mux.HandleFunc("DELETE /metrology/fai/plans/{id}", func(w http.ResponseWriter, r *http.Request) {
		err := s.Machine.DeleteFAIPlan(r.PathValue("id"))
		respond(w, map[string]bool{"deleted": err == nil}, err)
	})
	mux.HandleFunc("POST /metrology/fai/plans/{id}/run", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Confirmed bool `json:"confirmed"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		faiCtx, faiCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
		defer faiCancel()
		v, err := s.Machine.RunSavedFAIPlan(faiCtx, r.PathValue("id"), q.Confirmed)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /metrology/fai/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.GetFAIReport(r.PathValue("id"))
		respond(w, v, err)
	})
	mux.HandleFunc("POST /metrology/fai/run", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Plan      carvera.FAIPlan `json:"plan"`
			Confirmed bool            `json:"confirmed"`
		}
		if err := decodeMax(w, r, &q, 1<<20); err != nil {
			respond(w, nil, err)
			return
		}
		faiCtx, faiCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
		defer faiCancel()
		v, err := s.Machine.RunFAIPlan(faiCtx, q.Plan, q.Confirmed)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /metrology/surface-maps", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.ListSurfaceMaps()
		respond(w, v, err)
	})
	mux.HandleFunc("GET /metrology/surface-maps/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Machine.GetSurfaceMap(r.PathValue("id"))
		respond(w, v, err)
	})
	mux.HandleFunc("POST /metrology/surface-maps/review", func(w http.ResponseWriter, r *http.Request) {
		var q carvera.SurfaceMapSpec
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.ReviewSurfaceMap(r.Context(), q)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /metrology/surface-maps/run", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ReviewID  string `json:"review_id"`
			Confirmed bool   `json:"confirmed"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.Machine.RunSurfaceMap(r.Context(), q.ReviewID, q.Confirmed)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /metrology/surface-maps/{id}/warp", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Program      string  `json:"program"`
			MaxSegmentMM float64 `json:"max_segment_mm"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		warped, report, err := s.Machine.WarpProgramWithSurfaceMap(r.PathValue("id"), []byte(q.Program), q.MaxSegmentMM)
		if err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, map[string]any{
			"program": string(warped),
			"report":  report,
		}, nil)
	})
	mux.HandleFunc("POST /metrology/surface-maps/{id}/apply-max-z", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			WCS string `json:"wcs"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := decode(w, r, &q); err != nil {
				respond(w, nil, err)
				return
			}
		}
		v, err := s.Machine.ApplySurfaceMapMaxZ(r.Context(), r.PathValue("id"), q.WCS)
		respond(w, v, err)
	})

	// -------------------------------------------------------------------------
	// Pillar 4: Workholding Presets & BVH Mesh Clearance
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /workspace/workholding/presets", func(w http.ResponseWriter, r *http.Request) {
		respond(w, workspace.WorkholdingPresets(), nil)
	})
	mux.HandleFunc("POST /workspace/workholding/mesh-clearance", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Program string                  `json:"program"`
			Tool    *workspace.ToolEnvelope `json:"tool"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		if q.Tool != nil {
			if err := validateToolEnvelopeInput(*q.Tool); err != nil {
				respond(w, nil, err)
				return
			}
		}
		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}
		zero := 0.0
		report, err := gcode.Inspect([]byte(q.Program), gcode.Setup{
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
			respond(w, nil, err)
			return
		}

		cache := s.Machine.WorkspaceModels()
		obstacles := make([]workspace.MeshObstacle, 0, len(setup.Fixtures))
		for _, f := range setup.Fixtures {
			if f.ModelID == "" {
				continue
			}
			meshData, err := cache.Mesh(f.ModelID)
			if err != nil {
				respond(w, nil, fmt.Errorf("fixture %q model %s: %w", f.ID, f.ModelID, err))
				return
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

		clearance := workspace.CheckMeshClearance(report.Moves, setup.WorkOrigin, obstacles, q.Tool)
		respond(w, clearance, nil)
	})

	// -------------------------------------------------------------------------
	// Pillar 5: Safe Mid-Job Restart-from-Line
	// -------------------------------------------------------------------------
	mux.HandleFunc("POST /machining/jobs/{id}/restart-plan", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			TargetLine      int     `json:"target_line"`
			ClearanceZMM    float64 `json:"clearance_z_mm"`
			PlungeFeedMMMin float64 `json:"plunge_feed_mm_min"`
		}
		if err := decode(w, r, &q); err != nil {
			respond(w, nil, err)
			return
		}
		_, data, err := s.Machine.JobProgram(r.Context(), r.PathValue("id"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		plan, err := gcode.BuildRestartProgram(data, q.TargetLine, q.ClearanceZMM, q.PlungeFeedMMMin)
		respond(w, plan, err)
	})
	mux.HandleFunc("POST /machining/restart/plan", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Program         string  `json:"program"`
			TargetLine      int     `json:"target_line"`
			ClearanceZMM    float64 `json:"clearance_z_mm"`
			PlungeFeedMMMin float64 `json:"plunge_feed_mm_min"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		plan, err := gcode.BuildRestartProgram([]byte(q.Program), q.TargetLine, q.ClearanceZMM, q.PlungeFeedMMMin)
		respond(w, plan, err)
	})
	mux.HandleFunc("POST /machining/restart/prepare", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Name            string  `json:"name"`
			Program         string  `json:"program"`
			TargetLine      int     `json:"target_line"`
			ClearanceZMM    float64 `json:"clearance_z_mm"`
			PlungeFeedMMMin float64 `json:"plunge_feed_mm_min"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		plan, err := gcode.BuildRestartProgram([]byte(q.Program), q.TargetLine, q.ClearanceZMM, q.PlungeFeedMMMin)
		if err != nil {
			respond(w, nil, err)
			return
		}
		name := strings.TrimSpace(q.Name)
		if name == "" {
			name = fmt.Sprintf("restart-line-%d.nc", q.TargetLine)
		}
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" {
			key = randomKey("restart")
		}
		op, err := s.Machine.Prepare(r.Context(), name, []byte(plan.Program), key)
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/operations/"+op.ID)
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"plan":      plan,
			"operation": op,
		})
	})
}

func validTimelapseFilenameParam(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || filepath.Base(name) != name {
		return false
	}
	low := strings.ToLower(name)
	if !strings.HasPrefix(low, "timelapse_") || !strings.HasSuffix(low, ".mp4") {
		return false
	}
	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func serveMediaFileContent(w http.ResponseWriter, r *http.Request, filePath, contentType string, download bool) {
	f, err := os.Open(filePath)
	if err != nil {
		respond(w, nil, carvera.ErrMediaNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		respond(w, nil, carvera.ErrMediaNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	if download {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(filePath)))
	}
	http.ServeContent(w, r, filepath.Base(filePath), info.ModTime(), f)
}

func cutToolFromDefinition(td carvera.ToolDefinition) (workspace.CutTool, bool) {
	return moonshotCutToolFromDefinition(td)
}

func mergeMeshData(data workspace.MeshData) *workspace.Mesh {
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

func validateToolEnvelopeInput(t workspace.ToolEnvelope) error {
	for _, v := range []float64{t.Diameter, t.Stickout, t.HolderDiameter, t.HolderLength} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 500 {
			return errors.New("tool envelope dimensions must be positive and at most 500 mm")
		}
	}
	return nil
}

func randomKey(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}
