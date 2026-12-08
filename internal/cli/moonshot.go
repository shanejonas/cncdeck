package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cncdeck/carvera"
	"cncdeck/internal/appconfig"
	"cncdeck/workspace"
)

func (a *cli) apiRequestRawWithToken(base, token, method, endpoint string, body any, key string) ([]byte, http.Header, error) {
	var raw []byte
	if body != nil {
		switch v := body.(type) {
		case []byte:
			raw = v
		default:
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				return nil, nil, err
			}
		}
	}
	req, err := http.NewRequest(method, strings.TrimRight(base, "/")+endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	tok := strings.TrimSpace(token)
	if tok == "" {
		tok = appconfig.APIToken()
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	httpClient := &http.Client{Timeout: 3 * time.Minute}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, connectionError(base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		return nil, nil, apiError(resp.StatusCode, b)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPillarsResponseBytes))
	if err != nil {
		return nil, nil, err
	}
	return data, resp.Header, nil
}

func sanitizeFixtureFilename(name string) string {
	cleaned := strings.TrimSpace(name)
	cleaned = strings.ReplaceAll(cleaned, "\\", "/")
	base := filepath.Base(cleaned)
	if base == "" || base == "." || base == ".." || base == "/" {
		return "fixtures.stl"
	}
	return base
}

func filenameFromContentDisposition(headerVal string) string {
	if strings.TrimSpace(headerVal) == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(headerVal)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(params["filename"])
}

func formatContextJSON(raw json.RawMessage, fallback carvera.CamCraftContext) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var buf bytes.Buffer
		if err := json.Indent(&buf, trimmed, "", "  "); err != nil {
			return nil, fmt.Errorf("invalid context JSON from daemon: %w", err)
		}
		buf.WriteByte('\n')
		return buf.Bytes(), nil
	}
	b, err := json.MarshalIndent(fallback, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

type camcraftExportSummary struct {
	OutDir            string                     `json:"out_dir"`
	WorkspaceRevision int                        `json:"workspace_revision"`
	WCS               string                     `json:"wcs,omitempty"`
	ToolCount         int                        `json:"tool_count"`
	FixtureFilename   string                     `json:"fixture_filename"`
	FixtureTriangles  uint32                     `json:"fixture_triangles"`
	FixtureBytes      int                        `json:"fixture_bytes"`
	Files             []string                   `json:"files"`
	Context           carvera.CamCraftContext    `json:"context"`
	FixtureSummary    workspace.STLExportSummary `json:"fixture_summary"`
}

func (a *cli) camcraftCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("camcraft")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "export":
		f := a.flags("camcraft export")
		outDir := f.String("out-dir", "", "output directory for CamCraft bundle files (required)")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
		f.Usage = func() {
			fmt.Fprintln(a.Err, "Usage: cncdeck camcraft export --out-dir DIR [--url URL] [--token TOKEN] [--json]")
			f.PrintDefaults()
		}
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		dir := strings.TrimSpace(*outDir)
		if dir == "" {
			return errors.New("camcraft export requires --out-dir DIR")
		}

		exportRaw, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodGet, "/camcraft/export", nil, "")
		if err != nil {
			return err
		}
		var meta struct {
			Context          json.RawMessage            `json:"context"`
			FixtureFilename  string                     `json:"fixture_filename"`
			FixtureSummary   workspace.STLExportSummary `json:"fixture_summary"`
			FixturesSTLBytes int                        `json:"fixtures_stl_bytes"`
		}
		if err := json.Unmarshal(exportRaw, &meta); err != nil {
			return fmt.Errorf("invalid camcraft export response: %w", err)
		}
		var ctxObj carvera.CamCraftContext
		if len(bytes.TrimSpace(meta.Context)) > 0 && !bytes.Equal(bytes.TrimSpace(meta.Context), []byte("null")) {
			if err := json.Unmarshal(meta.Context, &ctxObj); err != nil {
				return fmt.Errorf("invalid camcraft context metadata: %w", err)
			}
		}

		machineBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodGet, "/camcraft/machine.mch", nil, "")
		if err != nil {
			return err
		}
		toolsBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodGet, "/camcraft/tools.camtools", nil, "")
		if err != nil {
			return err
		}
		stlBytes, stlHeader, err := a.apiRequestRawWithToken(*base, *token, http.MethodGet, "/camcraft/fixtures.stl", nil, "")
		if err != nil {
			return err
		}

		rawFixtureName := strings.TrimSpace(meta.FixtureFilename)
		if rawFixtureName == "" {
			rawFixtureName = strings.TrimSpace(ctxObj.FixtureFilename)
		}
		if rawFixtureName == "" {
			rawFixtureName = filenameFromContentDisposition(stlHeader.Get("Content-Disposition"))
		}
		fixtureName := sanitizeFixtureFilename(rawFixtureName)
		if ctxObj.FixtureFilename == "" {
			ctxObj.FixtureFilename = fixtureName
		}

		contextBytes, err := formatContextJSON(meta.Context, ctxObj)
		if err != nil {
			return err
		}

		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		machinePath := filepath.Join(dir, "machine.mch")
		toolsPath := filepath.Join(dir, "tools.camtools")
		fixturePath := filepath.Join(dir, fixtureName)
		contextPath := filepath.Join(dir, "context.json")

		writes := []struct {
			path string
			data []byte
		}{
			{machinePath, machineBytes},
			{toolsPath, toolsBytes},
			{fixturePath, stlBytes},
			{contextPath, contextBytes},
		}
		for _, item := range writes {
			if err := os.WriteFile(item.path, item.data, 0644); err != nil {
				return err
			}
		}

		summary := camcraftExportSummary{
			OutDir:            dir,
			WorkspaceRevision: ctxObj.WorkspaceRevision,
			WCS:               ctxObj.WCS,
			ToolCount:         ctxObj.ToolCount,
			FixtureFilename:   fixtureName,
			FixtureTriangles:  meta.FixtureSummary.TriangleCount,
			FixtureBytes:      len(stlBytes),
			Files:             []string{machinePath, toolsPath, fixturePath, contextPath},
			Context:           ctxObj,
			FixtureSummary:    meta.FixtureSummary,
		}
		return a.print("camcraft-export", summary)

	default:
		return fmt.Errorf("unknown camcraft subcommand %q; use 'cncdeck camcraft --help'", sub)
	}
}

type optimizeFeedRequest struct {
	GCode               string  `json:"gcode"`
	Material            string  `json:"material,omitempty"`
	CellMM              float64 `json:"cell_mm,omitempty"`
	MaxCuttingForceN    float64 `json:"max_cutting_force_n,omitempty"`
	MaxDeflectionMM     float64 `json:"max_deflection_mm,omitempty"`
	MaxSpindlePowerW    float64 `json:"max_spindle_power_w,omitempty"`
	TargetEngagementDeg float64 `json:"target_engagement_deg,omitempty"`
	MinFeedScale        float64 `json:"min_feed_scale,omitempty"`
	MaxFeedScale        float64 `json:"max_feed_scale,omitempty"`
	UseToolLibrary      bool    `json:"use_tool_library"`
}

func writeOptimizedProgramFromResponse(respBytes []byte, outPath string) error {
	var resp struct {
		OptimizedGCode   *string `json:"optimized_gcode"`
		OptimizedProgram *string `json:"optimized_program"`
		Program          *string `json:"program"`
	}
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		return fmt.Errorf("invalid daemon response: %w", err)
	}
	var prog string
	switch {
	case resp.OptimizedGCode != nil && *resp.OptimizedGCode != "":
		prog = *resp.OptimizedGCode
	case resp.OptimizedProgram != nil && *resp.OptimizedProgram != "":
		prog = *resp.OptimizedProgram
	case resp.Program != nil && *resp.Program != "":
		prog = *resp.Program
	default:
		return errors.New("daemon response did not include an optimized G-code program")
	}
	return os.WriteFile(outPath, []byte(prog), 0644)
}

func (a *cli) optimizeFeedCommand(args []string) error {
	f := a.flags("optimize-feed")
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
	material := f.String("material", "aluminum_6061", "material preset: aluminum_6061, aluminum_7075, brass, delrin, acrylic, fr4, hardwood")
	maxForce := f.Float64("max-force", 0, "maximum cutting force limit in Newtons (omit for material default)")
	maxDeflection := f.Float64("max-deflection", 0, "maximum tool deflection limit in mm (omit for default)")
	maxPower := f.Float64("max-power", 0, "maximum spindle cutting power in Watts (omit for default)")
	targetEngagement := f.Float64("target-engagement", 0, "target cutter engagement angle in degrees (0–180)")
	minScale := f.Float64("min-scale", 0.35, "minimum feed rate scale multiplier (0.10–1.00)")
	maxScale := f.Float64("max-scale", 1.35, "maximum feed rate scale multiplier (1.00–2.50)")
	cell := f.Float64("cell", 1.0, "dexel cell size in mm (0.15–2.0)")
	useToolLibrary := f.Bool("use-tool-library", true, "use saved Tool Library cutter geometry")
	out := f.String("out", "", "write optimized G-code program to FILE")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck optimize-feed FILE.nc [--material aluminum_6061] [--max-force N] [--max-deflection MM] [--max-power W] [--target-engagement DEG] [--min-scale 0.35] [--max-scale 1.35] [--cell 1.0] [--out OUT.nc] [--url URL] [--json]")
		f.PrintDefaults()
	}
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("optimize-feed requires FILE.nc")
	}
	visited := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })
	if *cell <= 0 {
		return errors.New("--cell must be positive")
	}
	if visited["max-force"] && *maxForce <= 0 {
		return errors.New("--max-force must be positive")
	}
	if visited["max-deflection"] && *maxDeflection <= 0 {
		return errors.New("--max-deflection must be positive")
	}
	if visited["max-power"] && *maxPower <= 0 {
		return errors.New("--max-power must be positive")
	}
	if visited["target-engagement"] && (*targetEngagement <= 0 || *targetEngagement > 180) {
		return errors.New("--target-engagement must be greater than 0 and at most 180")
	}
	if *minScale <= 0 || *minScale > 1.0 {
		return errors.New("--min-scale must be between 0 and 1.0")
	}
	if *maxScale < 1.0 || *maxScale < *minScale {
		return errors.New("--max-scale must be at least 1.0 and at least --min-scale")
	}

	programBytes, err := readProgram(f.Arg(0))
	if err != nil {
		return err
	}
	payload := optimizeFeedRequest{
		GCode:               string(programBytes),
		Material:            strings.TrimSpace(*material),
		CellMM:              *cell,
		MaxCuttingForceN:    *maxForce,
		MaxDeflectionMM:     *maxDeflection,
		MaxSpindlePowerW:    *maxPower,
		TargetEngagementDeg: *targetEngagement,
		MinFeedScale:        *minScale,
		MaxFeedScale:        *maxScale,
		UseToolLibrary:      *useToolLibrary,
	}
	respBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodPost, "/workspace/optimize-feed", payload, "")
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeOptimizedProgramFromResponse(respBytes, *out); err != nil {
			return err
		}
	}
	if err := a.printBytes("optimize-feed", respBytes); err != nil {
		return err
	}
	if *out != "" && !a.JSON {
		_, err = fmt.Fprintln(a.Out, "\nSaved optimized G-code to", *out)
		return err
	}
	return nil
}

type rotateGCodeRequest struct {
	GCode        string  `json:"gcode"`
	OriginX      float64 `json:"origin_x"`
	OriginY      float64 `json:"origin_y"`
	AngleDegrees float64 `json:"angle_degrees"`
}

func (a *cli) rotateGCodeCommand(args []string) error {
	f := a.flags("rotate-gcode")
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
	angle := f.Float64("angle", 0, "counter-clockwise XY rotation angle in degrees (required)")
	originX := f.Float64("origin-x", 0, "rotation center X coordinate in mm")
	originY := f.Float64("origin-y", 0, "rotation center Y coordinate in mm")
	out := f.String("out", "", "write rotated G-code program to FILE (defaults to stdout when not --json)")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck rotate-gcode FILE.nc --angle DEG [--origin-x 0] [--origin-y 0] [--out OUT.nc] [--url URL] [--json]")
		f.PrintDefaults()
	}
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("rotate-gcode requires FILE.nc")
	}
	visited := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })
	if !visited["angle"] {
		return errors.New("rotate-gcode requires --angle DEG")
	}

	programBytes, err := readProgram(f.Arg(0))
	if err != nil {
		return err
	}
	payload := rotateGCodeRequest{
		GCode:        string(programBytes),
		OriginX:      *originX,
		OriginY:      *originY,
		AngleDegrees: *angle,
	}
	respBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodPost, "/gcode/rotate", payload, "")
	if err != nil {
		return err
	}

	var parsed struct {
		Program *string `json:"program"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return fmt.Errorf("invalid daemon response: %w", err)
	}
	if parsed.Program == nil {
		return errors.New("daemon response did not include a rotated G-code program")
	}

	if *out != "" {
		if err := os.WriteFile(*out, []byte(*parsed.Program), 0644); err != nil {
			return err
		}
		if err := a.printBytes("rotate-gcode", respBytes); err != nil {
			return err
		}
		if !a.JSON {
			_, err = fmt.Fprintln(a.Out, "\nSaved rotated G-code to", *out)
			return err
		}
		return nil
	}

	if a.JSON {
		return a.printBytes("rotate-gcode", respBytes)
	}

	if _, err := io.WriteString(a.Out, *parsed.Program); err != nil {
		return err
	}
	var genericVal any
	dec := json.NewDecoder(bytes.NewReader(respBytes))
	dec.UseNumber()
	if err := dec.Decode(&genericVal); err == nil {
		_, _ = io.WriteString(a.Err, humanOutput("rotate-gcode", genericVal))
	}
	return nil
}

type simulateOp2Request struct {
	Op1GCode       string  `json:"op1_gcode"`
	Op2GCode       string  `json:"op2_gcode"`
	FlipAxis       string  `json:"flip_axis"`
	Op2ZOffsetMM   float64 `json:"op2_z_offset_mm"`
	Material       string  `json:"material,omitempty"`
	CellMM         float64 `json:"cell_mm,omitempty"`
	UseToolLibrary bool    `json:"use_tool_library"`
}

func (a *cli) simulateOp2Command(args []string) error {
	f := a.flags("simulate-op2")
	base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
	token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
	op1Path := f.String("op1", "", "Op 1 G-code file path (required)")
	op2Path := f.String("op2", "", "Op 2 G-code file path (required)")
	flipAxis := f.String("flip", "X", "180-degree flip axis between Op 1 and Op 2: X or Y")
	zOffset := f.Float64("z-offset", 0, "Op 2 Z origin offset in mm")
	material := f.String("material", "aluminum_6061", "material preset: aluminum_6061, aluminum_7075, brass, delrin, acrylic, fr4, hardwood")
	cell := f.Float64("cell", 1.0, "dexel cell size in mm (0.15–2.0)")
	useToolLibrary := f.Bool("use-tool-library", true, "use saved Tool Library cutter geometry")
	f.Usage = func() {
		fmt.Fprintln(a.Err, "Usage: cncdeck simulate-op2 --op1 OP1.nc --op2 OP2.nc [--flip X|Y] [--z-offset MM] [--material aluminum_6061] [--cell 1.0] [--url URL] [--json]")
		f.PrintDefaults()
	}
	if err := parseFlags(f, args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if strings.TrimSpace(*op1Path) == "" {
		return errors.New("simulate-op2 requires --op1 OP1.nc")
	}
	if strings.TrimSpace(*op2Path) == "" {
		return errors.New("simulate-op2 requires --op2 OP2.nc")
	}
	axis := strings.ToUpper(strings.TrimSpace(*flipAxis))
	if axis != "X" && axis != "Y" {
		return errors.New("--flip must be X or Y")
	}
	if *cell <= 0 {
		return errors.New("--cell must be positive")
	}

	op1Bytes, err := readProgram(*op1Path)
	if err != nil {
		return err
	}
	op2Bytes, err := readProgram(*op2Path)
	if err != nil {
		return err
	}
	payload := simulateOp2Request{
		Op1GCode:       string(op1Bytes),
		Op2GCode:       string(op2Bytes),
		FlipAxis:       axis,
		Op2ZOffsetMM:   *zOffset,
		Material:       strings.TrimSpace(*material),
		CellMM:         *cell,
		UseToolLibrary: *useToolLibrary,
	}
	respBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodPost, "/workspace/simulate-op2", payload, "")
	if err != nil {
		return err
	}
	return a.printBytes("simulate-op2", respBytes)
}

func (a *cli) visionCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return a.help("vision")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		f := a.flags("vision list")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
		jobID := f.String("job", "", "optional job ID filter")
		limit := f.Int("limit", 0, "maximum number of checkpoints to return")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		visited := map[string]bool{}
		f.Visit(func(fl *flag.Flag) { visited[fl.Name] = true })
		query := url.Values{}
		if strings.TrimSpace(*jobID) != "" {
			query.Set("job_id", strings.TrimSpace(*jobID))
		}
		if visited["limit"] {
			if *limit <= 0 {
				return errors.New("--limit must be a positive integer")
			}
			query.Set("limit", strconv.Itoa(*limit))
		}
		endpoint := "/vision/checkpoints"
		if encoded := query.Encode(); encoded != "" {
			endpoint += "?" + encoded
		}
		respBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodGet, endpoint, nil, "")
		if err != nil {
			return err
		}
		return a.printBytes("vision-list", respBytes)

	case "capture":
		f := a.flags("vision capture")
		base := f.String("url", "http://127.0.0.1:8080", "daemon URL")
		token := f.String("token", "", "optional API bearer token (overrides CNCDECK_API_TOKEN)")
		stage := f.String("stage", "manual", "checkpoint stage: pre_probe, post_tool_change, pre_start, mid_cut, completed, manual")
		jobID := f.String("job", "", "optional linked job ID")
		notes := f.String("notes", "", "optional operator notes")
		out := f.String("out", "", "download captured checkpoint image to FILE")
		if err := parseFlags(f, rest); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		stageVal := strings.TrimSpace(*stage)
		if stageVal == "" {
			return errors.New("--stage must not be empty")
		}
		payload := struct {
			Stage string `json:"stage"`
			JobID string `json:"job_id"`
			Notes string `json:"notes"`
		}{
			Stage: stageVal,
			JobID: strings.TrimSpace(*jobID),
			Notes: *notes,
		}
		respBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodPost, "/vision/checkpoints", payload, "")
		if err != nil {
			return err
		}
		if *out != "" {
			var cp struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(respBytes, &cp); err != nil {
				return fmt.Errorf("invalid checkpoint response: %w", err)
			}
			if strings.TrimSpace(cp.ID) == "" {
				return errors.New("daemon response did not include a checkpoint id")
			}
			imgBytes, _, err := a.apiRequestRawWithToken(*base, *token, http.MethodGet, "/vision/checkpoints/"+url.PathEscape(cp.ID)+"/image", nil, "")
			if err != nil {
				return err
			}
			if err := os.WriteFile(*out, imgBytes, 0644); err != nil {
				return err
			}
		}
		if err := a.printBytes("vision-capture", respBytes); err != nil {
			return err
		}
		if *out != "" && !a.JSON {
			_, err = fmt.Fprintln(a.Out, "\nSaved checkpoint image to", *out)
			return err
		}
		return nil

	default:
		return fmt.Errorf("unknown vision subcommand %q; use 'cncdeck vision --help'", sub)
	}
}
