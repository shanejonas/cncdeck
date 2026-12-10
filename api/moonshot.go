package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"cncdeck/carvera"
	"cncdeck/gcode"
	"cncdeck/schemas"
	"cncdeck/workspace"
)

type optimizeFeedRequest struct {
	GCode               string                    `json:"gcode"`
	Program             string                    `json:"program"`
	Material            string                    `json:"material"`
	CellMM              float64                   `json:"cell_mm"`
	ResolutionMM        float64                   `json:"resolution_mm"`
	MaxCuttingForceN    float64                   `json:"max_cutting_force_n"`
	MaxForceN           float64                   `json:"max_force_n"`
	MaxDeflectionMM     float64                   `json:"max_deflection_mm"`
	MaxSpindlePowerW    float64                   `json:"max_spindle_power_w"`
	MaxPowerW           float64                   `json:"max_power_w"`
	TargetEngagementDeg float64                   `json:"target_engagement_deg"`
	CornerEngagementDeg float64                   `json:"corner_engagement_deg"`
	MinFeedScale        float64                   `json:"min_feed_scale"`
	MaxFeedScale        float64                   `json:"max_feed_scale"`
	MinFeedMMMin        float64                   `json:"min_feed_mm_min"`
	MaxFeedMMMin        float64                   `json:"max_feed_mm_min"`
	UseToolLibrary      *bool                     `json:"use_tool_library"`
	Cutter              *workspace.CutTool        `json:"cutter"`
	DefaultTool         *workspace.CutTool        `json:"default_tool"`
	Tools               map[int]workspace.CutTool `json:"tools"`
}

type simulateOp2Request struct {
	Op1GCode       string                    `json:"op1_gcode"`
	Op2GCode       string                    `json:"op2_gcode"`
	FlipAxis       string                    `json:"flip_axis"`
	Op2ZOffsetMM   float64                   `json:"op2_z_offset_mm"`
	Material       string                    `json:"material"`
	CellMM         float64                   `json:"cell_mm"`
	ResolutionMM   float64                   `json:"resolution_mm"`
	UseToolLibrary *bool                     `json:"use_tool_library"`
	Cutter         *workspace.CutTool        `json:"cutter"`
	DefaultTool    *workspace.CutTool        `json:"default_tool"`
	Tools          map[int]workspace.CutTool `json:"tools"`
}

type dexelExportRequest struct {
	Program        string                    `json:"program"`
	GCode          string                    `json:"gcode"`
	Material       string                    `json:"material"`
	ResolutionMM   float64                   `json:"resolution_mm"`
	CellMM         float64                   `json:"cell_mm"`
	UseToolLibrary *bool                     `json:"use_tool_library"`
	DefaultTool    *workspace.CutTool        `json:"default_tool"`
	Cutter         *workspace.CutTool        `json:"cutter"`
	Tools          map[int]workspace.CutTool `json:"tools"`
}

func (s Server) moonshotRoutes(mux *http.ServeMux) {
	// -------------------------------------------------------------------------
	// Cutting Physics Feed-Rate Optimization
	// -------------------------------------------------------------------------
	mux.HandleFunc("POST /workspace/optimize-feed", func(w http.ResponseWriter, r *http.Request) {
		var q optimizeFeedRequest
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		program := q.GCode
		if program == "" {
			program = q.Program
		}
		if program == "" {
			respond(w, nil, errors.New("gcode is required"))
			return
		}

		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}

		resMM := q.CellMM
		if resMM == 0 {
			resMM = q.ResolutionMM
		}
		defaultTool := q.Cutter
		if defaultTool == nil {
			defaultTool = q.DefaultTool
		}

		simOpts, err := s.buildMoonshotCutSimOptions(resMM, q.Material, q.UseToolLibrary, defaultTool, q.Tools)
		if err != nil {
			respond(w, nil, err)
			return
		}

		maxForce := q.MaxCuttingForceN
		if maxForce == 0 {
			maxForce = q.MaxForceN
		}
		maxPower := q.MaxSpindlePowerW
		if maxPower == 0 {
			maxPower = q.MaxPowerW
		}
		cornerEng := q.TargetEngagementDeg
		if cornerEng == 0 {
			cornerEng = q.CornerEngagementDeg
		}

		optOpts := workspace.FeedOptimizeOptions{
			Material:            q.Material,
			MaxForceN:           maxForce,
			MaxDeflectionMM:     q.MaxDeflectionMM,
			MaxPowerW:           maxPower,
			CornerEngagementDeg: cornerEng,
			MinFeedScale:        q.MinFeedScale,
			MaxFeedScale:        q.MaxFeedScale,
			MinFeedMMMin:        q.MinFeedMMMin,
			MaxFeedMMMin:        q.MaxFeedMMMin,
		}

		res, err := workspace.OptimizeGCodeFeeds(setup, []byte(program), simOpts, optOpts)
		respond(w, res, err)
	})

	// -------------------------------------------------------------------------
	// Multi-Op In-Process Stock (Op 1 -> Flip -> Op 2)
	// -------------------------------------------------------------------------
	mux.HandleFunc("POST /workspace/simulate-op2", func(w http.ResponseWriter, r *http.Request) {
		var q simulateOp2Request
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		if q.Op1GCode == "" {
			respond(w, nil, errors.New("op1_gcode is required"))
			return
		}
		if q.Op2GCode == "" {
			respond(w, nil, errors.New("op2_gcode is required"))
			return
		}
		if math.IsNaN(q.Op2ZOffsetMM) || math.IsInf(q.Op2ZOffsetMM, 0) {
			respond(w, nil, errors.New("op2_z_offset_mm must be finite"))
			return
		}

		flipAxis := strings.TrimSpace(q.FlipAxis)
		if flipAxis == "" {
			flipAxis = "X"
		}

		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}

		resMM := q.CellMM
		if resMM == 0 {
			resMM = q.ResolutionMM
		}
		defaultTool := q.Cutter
		if defaultTool == nil {
			defaultTool = q.DefaultTool
		}

		simOpts, err := s.buildMoonshotCutSimOptions(resMM, q.Material, q.UseToolLibrary, defaultTool, q.Tools)
		if err != nil {
			respond(w, nil, err)
			return
		}

		op1Res, err := workspace.SimulateCut(setup, []byte(q.Op1GCode), simOpts)
		if err != nil {
			respond(w, nil, err)
			return
		}

		ips := workspace.NewTwoSidedFromDexel(op1Res.Grid)
		flipped, err := workspace.FlipTwoSidedStock(ips, flipAxis)
		if err != nil {
			respond(w, nil, err)
			return
		}

		op2Setup := setup
		if q.Op2ZOffsetMM != 0 {
			op2Setup.WorkOrigin.Position[2] += q.Op2ZOffsetMM
		}
		op2Res, err := workspace.SimulateOp2Cut(op2Setup, flipped, []byte(q.Op2GCode), simOpts)
		if err != nil {
			respond(w, nil, err)
			return
		}

		respond(w, map[string]any{
			"op1":     op1Res,
			"flipped": flipped,
			"op2":     op2Res,
		}, nil)
	})

	// -------------------------------------------------------------------------
	// G-Code XY Rotation
	// -------------------------------------------------------------------------
	mux.HandleFunc("POST /gcode/rotate", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			GCode        string  `json:"gcode"`
			Program      string  `json:"program"`
			OriginX      float64 `json:"origin_x"`
			OriginY      float64 `json:"origin_y"`
			PivotX       float64 `json:"pivot_x"`
			PivotY       float64 `json:"pivot_y"`
			AngleDegrees float64 `json:"angle_degrees"`
			AngleDeg     float64 `json:"angle_deg"`
		}
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		src := q.GCode
		if src == "" {
			src = q.Program
		}
		if src == "" {
			respond(w, nil, errors.New("gcode is required"))
			return
		}
		originX := q.OriginX
		if originX == 0 && q.PivotX != 0 {
			originX = q.PivotX
		}
		originY := q.OriginY
		if originY == 0 && q.PivotY != 0 {
			originY = q.PivotY
		}
		angle := q.AngleDegrees
		if angle == 0 && q.AngleDeg != 0 {
			angle = q.AngleDeg
		}

		rotated, report, err := gcode.RotateGCodeXY([]byte(src), originX, originY, angle)
		if err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, map[string]any{
			"program": string(rotated),
			"report":  report,
		}, nil)
	})

	// -------------------------------------------------------------------------
	// CamCraft Export & Binary STL Exports
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /camcraft/export", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.Machine.ExportCamCraft(r.Context())
		if err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, map[string]any{
			"context":            b.Context,
			"fixture_filename":   b.Context.FixtureFilename,
			"fixture_summary":    b.FixtureSummary,
			"machine_mch":        json.RawMessage(b.MachineMCH),
			"tools_camtools":     json.RawMessage(b.ToolsCamTools),
			"fixtures_stl_bytes": len(b.FixturesSTL),
		}, nil)
	})

	mux.HandleFunc("GET /camcraft/machine.mch", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.Machine.ExportCamCraft(r.Context())
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="machine.mch"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b.MachineMCH)
	})

	mux.HandleFunc("GET /camcraft/tools.camtools", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.Machine.ExportCamCraft(r.Context())
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="tools.camtools"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b.ToolsCamTools)
	})

	mux.HandleFunc("GET /camcraft/fixtures.stl", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.Machine.ExportCamCraft(r.Context())
		if err != nil {
			respond(w, nil, err)
			return
		}
		writeSTLAttachment(w, b.Context.FixtureFilename, b.FixturesSTL)
	})

	mux.HandleFunc("GET /workspace/fixtures/export.stl", func(w http.ResponseWriter, r *http.Request) {
		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}
		data, _, err := s.Machine.ExportWorkspaceFixturesSTL()
		if err != nil {
			respond(w, nil, err)
			return
		}
		filename := fmt.Sprintf("fixtures-rev%d.stl", setup.Revision)
		writeSTLAttachment(w, filename, data)
	})

	mux.HandleFunc("POST /workspace/dexel/export.stl", func(w http.ResponseWriter, r *http.Request) {
		var q dexelExportRequest
		if err := decodeMax(w, r, &q, maxProgramJSONBytes); err != nil {
			respond(w, nil, err)
			return
		}
		program := q.Program
		if program == "" {
			program = q.GCode
		}
		if program == "" {
			respond(w, nil, errors.New("program is required"))
			return
		}

		setup, err := s.Machine.WorkspaceForSimulation()
		if err != nil {
			respond(w, nil, err)
			return
		}

		resMM := q.ResolutionMM
		if resMM == 0 {
			resMM = q.CellMM
		}
		defaultTool := q.DefaultTool
		if defaultTool == nil {
			defaultTool = q.Cutter
		}

		simOpts, err := s.buildMoonshotCutSimOptions(resMM, q.Material, q.UseToolLibrary, defaultTool, q.Tools)
		if err != nil {
			respond(w, nil, err)
			return
		}

		simRes, err := workspace.SimulateCut(setup, []byte(program), simOpts)
		if err != nil {
			respond(w, nil, err)
			return
		}

		stlBytes, _, err := workspace.ExportDexelSTL(simRes.Grid)
		if err != nil {
			respond(w, nil, err)
			return
		}
		writeSTLAttachment(w, "machined-stock.stl", stlBytes)
	})

	// -------------------------------------------------------------------------
	// Visual Checkpoints
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /vision/checkpoints", func(w http.ResponseWriter, r *http.Request) {
		jobID := strings.TrimSpace(r.URL.Query().Get("job_id"))
		var limit int
		if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
			n, err := strconv.Atoi(rawLimit)
			if err != nil || n <= 0 {
				respond(w, nil, errors.New("limit must be a positive integer"))
				return
			}
			limit = n
		}
		list, err := s.Machine.ListVisualCheckpoints(jobID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if limit > 0 && len(list) > limit {
			list = list[:limit]
		}
		respond(w, list, nil)
	})

	captureCheckpointHandler := func(w http.ResponseWriter, r *http.Request) {
		var req carvera.CaptureCheckpointRequest
		if err := decodeOptional(w, r, &req); err != nil {
			respond(w, nil, err)
			return
		}
		cameraURL := strings.TrimSpace(s.CameraSnapshotURL)
		if cameraURL == "" {
			respond(w, nil, errors.New("camera snapshot URL is not configured on this server"))
			return
		}
		cp, err := s.Machine.CaptureVisualCheckpoint(r.Context(), cameraURL, req)
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(cp)
	}
	mux.HandleFunc("POST /vision/checkpoints", captureCheckpointHandler)
	mux.HandleFunc("POST /vision/checkpoints/capture", captureCheckpointHandler)

	mux.HandleFunc("GET /vision/checkpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		cp, err := s.Machine.GetVisualCheckpoint(r.PathValue("id"))
		respond(w, cp, err)
	})

	mux.HandleFunc("GET /vision/checkpoints/{id}/image", func(w http.ResponseWriter, r *http.Request) {
		data, contentType, err := s.Machine.ReadVisualCheckpointImage(r.PathValue("id"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})

	// -------------------------------------------------------------------------
	// OpenAPI 3.1.0 Discovery
	// -------------------------------------------------------------------------
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
		data, err := schemas.OpenAPIJSON()
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
}

func (s Server) buildMoonshotCutSimOptions(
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
		libTools, err := s.Machine.ListTools()
		if err != nil {
			return workspace.CutSimOptions{}, err
		}
		for _, td := range libTools {
			if ct, ok := moonshotCutToolFromDefinition(td); ok {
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

func moonshotCutToolFromDefinition(td carvera.ToolDefinition) (workspace.CutTool, bool) {
	kind := strings.ToLower(strings.TrimSpace(td.Kind))
	switch kind {
	case "endmill", "ballnose", "chamfer", "vbit", "drill", "facemill", "threadmill":
	case "engraver":
		kind = "vbit"
	default:
		// Skip non-cutting probe entries (probe_3d, probe_z).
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

func writeSTLAttachment(w http.ResponseWriter, filename string, data []byte) {
	if strings.TrimSpace(filename) == "" {
		filename = "export.stl"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
