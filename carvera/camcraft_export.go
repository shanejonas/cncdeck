package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cncdeck/workspace"
)

const (
	defaultCarveraAirTravelXMM    = 302.0
	defaultCarveraAirTravelYMM    = 212.0
	defaultCarveraAirTravelZMM    = 121.0
	defaultCarveraAirFeedXYMMMin  = 3000.0
	defaultCarveraAirFeedZMMMin   = 2000.0
	defaultCarveraAirSpindleRPM   = 13000.0
	defaultCarveraAirSpindleKW    = 0.2
	defaultCamCraftToolRPM        = 12000.0
	defaultCamCraftToolFeedMMMin  = 600.0
)

// CamCraftContext describes the workspace revision, WCS origin, stock
// dimensions, measured spans, fixture STL file, and exported tool count stored
// in context.json inside a CamCraft context bundle.
type CamCraftContext struct {
	WorkspaceRevision  int            `json:"workspace_revision"`
	WCS                string         `json:"wcs"`
	StockSizeMM        workspace.Vec3 `json:"stock_size_mm"`
	MeasuredXSpanMM    *float64       `json:"measured_x_span_mm,omitempty"`
	MeasuredYSpanMM    *float64       `json:"measured_y_span_mm,omitempty"`
	G54PlateOriginMM   workspace.Vec3 `json:"g54_plate_origin_mm"`
	FixtureFilename    string         `json:"fixture_filename"`
	ToolCount          int            `json:"tool_count"`
	ProfileFingerprint string         `json:"profile_fingerprint,omitempty"`
	ExportedAt         time.Time      `json:"exported_at"`
}

// CamCraftBundle holds the serialized files for a CamCraft v0.30.0 context bundle:
// machine.mch, tools.camtools, fixtures-rev<N>.stl, and context.json.
type CamCraftBundle struct {
	Context        CamCraftContext            `json:"context"`
	FixtureSummary workspace.STLExportSummary `json:"fixture_summary"`
	MachineMCH     []byte                     `json:"-"`
	ToolsCamTools  []byte                     `json:"-"`
	FixturesSTL    []byte                     `json:"-"`
	ContextJSON    []byte                     `json:"-"`
}

type camCraftMachineFile struct {
	General    camCraftMachineGeneral    `json:"general"`
	Kinematics camCraftMachineKinematics `json:"kinematics"`
	Controller camCraftMachineController `json:"controller"`
}

type camCraftMachineGeneral struct {
	Model  string `json:"model"`
	Vendor string `json:"vendor"`
	Kind   string `json:"kind"`
}

type camCraftMachineKinematics struct {
	Default camCraftKinematicsDefault `json:"default"`
}

type camCraftKinematicsDefault struct {
	Units camCraftUnits `json:"units"`
	Parts []camCraftPart `json:"parts"`
}

type camCraftUnits struct {
	Length string `json:"length"`
	Angle  string `json:"angle"`
}

type camCraftTravel struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

type camCraftSpindle struct {
	MaxSpeed float64 `json:"max_speed"`
	Power    float64 `json:"power"`
}

type camCraftToolStation struct {
	Coolants []string `json:"coolants"`
}

type camCraftPart struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Type        string               `json:"type"`
	Travel      *camCraftTravel      `json:"travel,omitempty"`
	Spindle     *camCraftSpindle     `json:"spindle,omitempty"`
	ToolStation *camCraftToolStation `json:"tool_station,omitempty"`
	Parts       []camCraftPart       `json:"parts,omitempty"`
}

type camCraftMachineController struct {
	Post                string                       `json:"post"`
	SyncedConfiguration camCraftSyncedConfiguration `json:"synced_configuration"`
}

type camCraftSyncedConfiguration struct {
	Parts map[string]camCraftAxisSpeed `json:"parts"`
}

type camCraftAxisSpeed struct {
	Coordinate     int     `json:"coordinate"`
	MaxNormalSpeed float64 `json:"max_normal_speed"`
	MaxRapidSpeed  float64 `json:"max_rapid_speed"`
}

type camCraftToolsFile struct {
	Format  string              `json:"format"`
	Version int                 `json:"version"`
	Units   string              `json:"units"`
	Tools   []camCraftToolEntry `json:"tools"`
}

type camCraftToolEntry struct {
	Name       string                   `json:"name"`
	Number     int                      `json:"number"`
	Definition camCraftToolDefinition   `json:"definition"`
}

type camCraftToolDefinition struct {
	Kind          string  `json:"kind"`
	Diameter      float64 `json:"diameter"`
	FluteLen      float64 `json:"flute_len"`
	Flutes        int     `json:"flutes"`
	CornerR       float64 `json:"corner_r"`
	HolderD       float64 `json:"holder_d"`
	HolderLen     float64 `json:"holder_len"`
	ShankD        float64 `json:"shank_d"`
	ShankLen      float64 `json:"shank_len"`
	Pitch         float64 `json:"pitch"`
	TipAngle      float64 `json:"tip_angle"`
	NoseRadius    float64 `json:"nose_radius"`
	Width         float64 `json:"width"`
	RPM           float64 `json:"rpm"`
	Feed          float64 `json:"feed"`
	ToolMaterial  string  `json:"tool_material"`
	MaterialGroup string  `json:"material_group"`
}

func axisTravelSpan(profile *MachineProfile, axis string, fallback float64) float64 {
	if profile == nil {
		return fallback
	}
	lim, ok := profile.Axes[axis]
	if !ok {
		return fallback
	}
	if lim.Minimum != nil && lim.Maximum != nil && finite(*lim.Minimum) && finite(*lim.Maximum) && *lim.Maximum > *lim.Minimum {
		return *lim.Maximum - *lim.Minimum
	}
	if lim.Minimum != nil && finite(*lim.Minimum) && *lim.Minimum < 0 {
		return -*lim.Minimum
	}
	if lim.Maximum != nil && finite(*lim.Maximum) && *lim.Maximum > 0 {
		return *lim.Maximum
	}
	return fallback
}

func axisMaxFeed(profile *MachineProfile, axis string, fallback float64) float64 {
	if profile == nil {
		return fallback
	}
	lim, ok := profile.Axes[axis]
	if !ok || lim.MaxFeed == nil || !finite(*lim.MaxFeed) || *lim.MaxFeed <= 0 {
		return fallback
	}
	return *lim.MaxFeed
}

func buildCamCraftMachineMCH(profile *MachineProfile) ([]byte, error) {
	spanX := axisTravelSpan(profile, "X", defaultCarveraAirTravelXMM)
	spanY := axisTravelSpan(profile, "Y", defaultCarveraAirTravelYMM)
	spanZ := axisTravelSpan(profile, "Z", defaultCarveraAirTravelZMM)

	feedX := axisMaxFeed(profile, "X", defaultCarveraAirFeedXYMMMin)
	feedY := axisMaxFeed(profile, "Y", defaultCarveraAirFeedXYMMMin)
	feedZ := axisMaxFeed(profile, "Z", defaultCarveraAirFeedZMMMin)

	doc := camCraftMachineFile{
		General: camCraftMachineGeneral{
			Model:  "Makera Carvera Air (CNCdeck)",
			Vendor: "Makera",
			Kind:   "mill",
		},
		Kinematics: camCraftMachineKinematics{
			Default: camCraftKinematicsDefault{
				Units: camCraftUnits{
					Length: "mm",
					Angle:  "degrees",
				},
				Parts: []camCraftPart{
					{
						ID:   "base",
						Name: "table",
						Type: "table",
						Parts: []camCraftPart{
							{
								ID:     "col",
								Name:   "Z",
								Type:   "linear",
								Travel: &camCraftTravel{Min: -spanZ, Max: spanZ},
								Parts: []camCraftPart{
									{
										ID:     "ram",
										Name:   "Y",
										Type:   "linear",
										Travel: &camCraftTravel{Min: -spanY, Max: spanY},
										Parts: []camCraftPart{
											{
												ID:     "sld",
												Name:   "X",
												Type:   "linear",
												Travel: &camCraftTravel{Min: -spanX, Max: spanX},
											},
										},
									},
								},
							},
							{
								ID:          "head",
								Name:        "head",
								Type:        "head",
								Spindle:     &camCraftSpindle{MaxSpeed: defaultCarveraAirSpindleRPM, Power: defaultCarveraAirSpindleKW},
								ToolStation: &camCraftToolStation{Coolants: []string{}},
							},
						},
					},
				},
			},
		},
		Controller: camCraftMachineController{
			Post: "Makera Carvera",
			SyncedConfiguration: camCraftSyncedConfiguration{
				Parts: map[string]camCraftAxisSpeed{
					"X": {Coordinate: 0, MaxNormalSpeed: feedX, MaxRapidSpeed: feedX},
					"Y": {Coordinate: 1, MaxNormalSpeed: feedY, MaxRapidSpeed: feedY},
					"Z": {Coordinate: 2, MaxNormalSpeed: feedZ, MaxRapidSpeed: feedZ},
				},
			},
		},
	}

	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func mapCamCraftToolKind(kind string, singleForm bool) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "endmill", "facemill":
		return "end_mill"
	case "ballnose":
		return "ball_nose"
	case "chamfer", "vbit", "engraver":
		return "taper"
	case "drill":
		return "drill"
	case "threadmill":
		if singleForm {
			return "thread_mill_single"
		}
		return "thread_mill"
	default:
		return "end_mill"
	}
}

// inferThreadMillPitchMM returns a positive ISO metric thread pitch (mm) when a
// threadmill in the tool library has PitchMM == 0. CamCraft refuses .camtools
// libraries containing a thread mill with pitch <= 0.
func inferThreadMillPitchMM(name string, diameterMM float64) float64 {
	upper := strings.ToUpper(name)
	// Check explicit ISO metric designation tokens (longest first so M12/M10 beat M1).
	metricPitches := []struct {
		token string
		pitch float64
	}{
		{"M12", 1.75},
		{"M10", 1.5},
		{"M8", 1.25},
		{"M6", 1.0},
		{"M5", 0.8},
		{"M4", 0.7},
		{"M3", 0.5},
		{"M2.5", 0.45},
		{"M2", 0.4},
	}
	for _, mp := range metricPitches {
		idx := strings.Index(upper, mp.token)
		if idx < 0 {
			continue
		}
		beforeOK := idx == 0 || !isAlphaNum(upper[idx-1])
		afterIdx := idx + len(mp.token)
		afterOK := afterIdx == len(upper) || !isDigit(upper[afterIdx])
		if beforeOK && afterOK {
			return mp.pitch
		}
	}
	switch {
	case diameterMM > 0 && diameterMM <= 2.6:
		return 0.5
	case diameterMM > 0 && diameterMM <= 3.4:
		return 0.7
	case diameterMM > 0 && diameterMM <= 4.5:
		return 0.8
	case diameterMM > 0 && diameterMM <= 5.5:
		return 1.0
	default:
		return 1.25
	}
}

func isAlphaNum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func camCraftMaterialGroup(stockMaterial string) string {
	m := strings.ToLower(strings.TrimSpace(stockMaterial))
	switch {
	case strings.Contains(m, "brass"), strings.Contains(m, "bronze"), strings.Contains(m, "copper"):
		return "brass"
	case strings.Contains(m, "delrin"), strings.Contains(m, "acetal"), strings.Contains(m, "acrylic"), strings.Contains(m, "hdpe"), strings.Contains(m, "plastic"):
		return "plastic"
	case strings.Contains(m, "wood"), strings.Contains(m, "mdf"), strings.Contains(m, "plywood"):
		return "wood"
	case strings.Contains(m, "steel"), strings.Contains(m, "stainless"):
		return "steel"
	default:
		return "aluminum"
	}
}

func formatCamCraftToolName(number int, name string) string {
	trimmed := strings.TrimSpace(name)
	prefix := fmt.Sprintf("T%d", number)
	if strings.HasPrefix(trimmed, prefix+" ") || strings.HasPrefix(trimmed, prefix+"·") || strings.HasPrefix(trimmed, prefix+" ·") {
		return trimmed
	}
	return fmt.Sprintf("T%d · %s", number, trimmed)
}

func buildCamCraftTools(tools []ToolDefinition, stockMaterial string, profile *MachineProfile) ([]byte, int, error) {
	defaultRPM := defaultCamCraftToolRPM
	if profile != nil {
		if raw := strings.TrimSpace(profile.Settings["spindle.default_rpm"]); raw != "" {
			if parsed, err := strconv.ParseFloat(raw, 64); err == nil && finite(parsed) && parsed > 0 && parsed <= defaultCarveraAirSpindleRPM {
				defaultRPM = parsed
			}
		}
	}

	matGroup := camCraftMaterialGroup(stockMaterial)
	entries := make([]camCraftToolEntry, 0, len(tools))

	for _, t := range tools {
		// Export only cutters T1–T99, skipping wired Z probe (0) and 3D probe (999990).
		if t.Number < 1 || t.Number > 99 {
			continue
		}
		lowerKind := strings.ToLower(strings.TrimSpace(t.Kind))
		if lowerKind == "probe_3d" || lowerKind == "probe_z" {
			continue
		}

		shankLen := t.StickoutMM - t.FluteLengthMM
		if shankLen < 0 {
			shankLen = 0
		}

		tipAngle := t.TipAngleDeg
		if tipAngle <= 0 {
			switch lowerKind {
			case "drill":
				tipAngle = 118.0
			case "chamfer", "vbit", "engraver":
				tipAngle = 90.0
			case "threadmill":
				tipAngle = 60.0
			}
		}

		pitch := t.PitchMM
		if lowerKind == "threadmill" && pitch <= 0 {
			pitch = inferThreadMillPitchMM(t.Name, t.DiameterMM)
		}

		var noseRadius float64
		if lowerKind == "ballnose" {
			if t.CornerRadiusMM > 0 {
				noseRadius = t.CornerRadiusMM
			} else {
				noseRadius = t.DiameterMM * 0.5
			}
		}

		toolMat := strings.TrimSpace(t.Material)
		if toolMat == "" {
			toolMat = "carbide"
		}

		entries = append(entries, camCraftToolEntry{
			Name:   formatCamCraftToolName(t.Number, t.Name),
			Number: t.Number,
			Definition: camCraftToolDefinition{
				Kind:          mapCamCraftToolKind(t.Kind, t.SingleForm),
				Diameter:      t.DiameterMM,
				FluteLen:      t.FluteLengthMM,
				Flutes:        t.Flutes,
				CornerR:       t.CornerRadiusMM,
				HolderD:       t.HolderDiameterMM,
				HolderLen:     t.HolderLengthMM,
				ShankD:        t.DiameterMM,
				ShankLen:      math.Round(shankLen*1e6) / 1e6,
				Pitch:         pitch,
				TipAngle:      tipAngle,
				NoseRadius:    noseRadius,
				Width:         0.0,
				RPM:           defaultRPM,
				Feed:          defaultCamCraftToolFeedMMMin,
				ToolMaterial:  toolMat,
				MaterialGroup: matGroup,
			},
		})
	}

	doc := camCraftToolsFile{
		Format:  "camcraft-tools",
		Version: 1,
		Units:   "mm",
		Tools:   entries,
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, 0, err
	}
	return append(b, '\n'), len(entries), nil
}

// resolveExportOriginAndSpans determines the G54 origin in plate coordinates
// and any measured stock spans from the latest completed StockReading for
// setup.Revision. It reads local records only and never contacts the machine.
func (c *Controller) resolveExportOriginAndSpans(setup workspace.Setup) (workspace.Pose, *float64, *float64, error) {
	records, err := c.StockRecords()
	if err != nil {
		return workspace.Pose{}, nil, nil, err
	}
	if rec := records["measurement"]; rec != nil && rec.State == "completed" {
		var reading StockReading
		if json.Unmarshal(rec.Result, &reading) == nil && reading.Plan.Revision == setup.Revision && reading.G54 != nil {
			zero := *reading.G54
			zero[2] += reading.Plan.ProbeTLO
			origin := workspace.Pose{
				Position: reading.Plan.Plate.Inverse(zero),
				Yaw:      -reading.Plan.Plate.Yaw,
			}
			var xSpan, ySpan *float64
			if reading.XSpan != nil && finite(*reading.XSpan) {
				v := *reading.XSpan
				xSpan = &v
			}
			if reading.YSpan != nil && finite(*reading.YSpan) {
				v := *reading.YSpan
				ySpan = &v
			}
			return origin, xSpan, ySpan, nil
		}
	}

	origin, err := workspace.DefaultWorkOriginInPlate(setup)
	if err != nil {
		return workspace.Pose{}, nil, nil, err
	}
	return origin, nil, nil, nil
}

// ExportWorkspaceFixturesSTL exports all obstacles in the current workspace
// (fixture plate, vises, inserts, and non-vise fixtures) as a binary STL in
// G54 work coordinates. This operation is read-only and sends no machine commands.
func (c *Controller) ExportWorkspaceFixturesSTL() ([]byte, workspace.STLExportSummary, error) {
	setup, err := c.Workspace()
	if err != nil {
		return nil, workspace.STLExportSummary{}, err
	}
	workspace.NormalizeStockOrientation(&setup)
	origin, _, _, err := c.resolveExportOriginAndSpans(setup)
	if err != nil {
		return nil, workspace.STLExportSummary{}, err
	}
	return workspace.ExportObstaclesSTL(setup, &origin)
}

// ExportCamCraft builds a complete CamCraft v0.30.0 context bundle
// (machine.mch, tools.camtools, fixtures-rev<N>.stl, and context.json) from
// local CNCdeck state. It is strictly read-only and never sends commands or
// moves the machine.
func (c *Controller) ExportCamCraft(ctx context.Context) (CamCraftBundle, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return CamCraftBundle{}, err
		}
	}

	setup, err := c.Workspace()
	if err != nil {
		return CamCraftBundle{}, err
	}
	workspace.NormalizeStockOrientation(&setup)
	tools, err := c.ListTools()
	if err != nil {
		return CamCraftBundle{}, err
	}

	var profilePtr *MachineProfile
	profile, err := c.Profile()
	if err == nil {
		profilePtr = &profile
	} else if !errors.Is(err, sql.ErrNoRows) {
		return CamCraftBundle{}, err
	}

	origin, xSpan, ySpan, err := c.resolveExportOriginAndSpans(setup)
	if err != nil {
		return CamCraftBundle{}, err
	}

	stlBytes, stlSummary, err := workspace.ExportObstaclesSTL(setup, &origin)
	if err != nil {
		return CamCraftBundle{}, err
	}

	machineBytes, err := buildCamCraftMachineMCH(profilePtr)
	if err != nil {
		return CamCraftBundle{}, err
	}

	toolsBytes, toolCount, err := buildCamCraftTools(tools, setup.Stock.Material, profilePtr)
	if err != nil {
		return CamCraftBundle{}, err
	}

	fixtureName := fmt.Sprintf("fixtures-rev%d.stl", setup.Revision)
	fingerprint := ""
	if profilePtr != nil {
		fingerprint = profilePtr.Fingerprint
	}

	exportCtx := CamCraftContext{
		WorkspaceRevision:  setup.Revision,
		WCS:                "G54",
		StockSizeMM:        setup.Stock.Size,
		MeasuredXSpanMM:    xSpan,
		MeasuredYSpanMM:    ySpan,
		G54PlateOriginMM:   origin.Position,
		FixtureFilename:    fixtureName,
		ToolCount:          toolCount,
		ProfileFingerprint: fingerprint,
		ExportedAt:         time.Now().UTC(),
	}

	ctxBytes, err := json.MarshalIndent(exportCtx, "", "  ")
	if err != nil {
		return CamCraftBundle{}, err
	}
	ctxBytes = append(ctxBytes, '\n')

	return CamCraftBundle{
		Context:        exportCtx,
		FixtureSummary: stlSummary,
		MachineMCH:     machineBytes,
		ToolsCamTools:  toolsBytes,
		FixturesSTL:    stlBytes,
		ContextJSON:    ctxBytes,
	}, nil
}

// WriteCamCraftBundle writes machine.mch, tools.camtools, the fixture STL file,
// and context.json into dir (creating dir if needed) and returns the written
// file paths.
func WriteCamCraftBundle(dir string, b CamCraftBundle) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("output directory must not be empty")
	}
	fixtureName := b.Context.FixtureFilename
	if fixtureName == "" {
		fixtureName = fmt.Sprintf("fixtures-rev%d.stl", b.Context.WorkspaceRevision)
	}
	if filepath.Base(fixtureName) != fixtureName || strings.Contains(fixtureName, "..") || strings.ContainsAny(fixtureName, `/\`) {
		return nil, fmt.Errorf("invalid fixture filename %q", fixtureName)
	}
	if len(b.MachineMCH) == 0 || len(b.ToolsCamTools) == 0 || len(b.FixturesSTL) == 0 {
		return nil, errors.New("CamCraft bundle is missing required file content")
	}

	ctxBytes := b.ContextJSON
	if len(ctxBytes) == 0 {
		var err error
		ctxBytes, err = json.MarshalIndent(b.Context, "", "  ")
		if err != nil {
			return nil, err
		}
		ctxBytes = append(ctxBytes, '\n')
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	files := []struct {
		name string
		data []byte
	}{
		{"machine.mch", b.MachineMCH},
		{"tools.camtools", b.ToolsCamTools},
		{fixtureName, b.FixturesSTL},
		{"context.json", ctxBytes},
	}

	written := make([]string, 0, len(files))
	for _, f := range files {
		p := filepath.Join(dir, f.name)
		if err := os.WriteFile(p, f.data, 0o644); err != nil {
			return written, err
		}
		written = append(written, p)
	}
	return written, nil
}
