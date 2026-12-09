package carvera

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxToolImportBytes = 4 << 20 // 4 MiB
	maxImportedTools   = 99
)

// ToolImportRequest specifies the input payload and options for bulk importing
// tools into the CNCdeck tool library.
type ToolImportRequest struct {
	Data              []byte           `json:"-"`
	Content           string           `json:"content,omitempty"`
	Filename          string           `json:"filename,omitempty"`
	Tools             []ToolDefinition `json:"tools,omitempty"`
	Mode              string           `json:"mode,omitempty"`
	Numbering         string           `json:"numbering,omitempty"`
	AutoAssignNumbers bool             `json:"auto_assign_numbers,omitempty"`
	StartNumber       int              `json:"start_number,omitempty"`
	DryRun            bool             `json:"dry_run,omitempty"`
}

// ToolImportResult summarizes the outcome of a bulk tool library import or dry-run preview.
type ToolImportResult struct {
	Format    string           `json:"format"`
	Mode      string           `json:"mode"`
	Numbering string           `json:"numbering"`
	DryRun    bool             `json:"dry_run"`
	Imported  int              `json:"imported"`
	Created   int              `json:"created"`
	Updated   int              `json:"updated"`
	Skipped   int              `json:"skipped"`
	Deleted   int              `json:"deleted"`
	Warnings  []string         `json:"warnings,omitempty"`
	Tools     []ToolDefinition `json:"tools"`
}

type cncDeckToolsExport struct {
	Format     string           `json:"format"`
	Version    int              `json:"version"`
	ExportedAt time.Time        `json:"exported_at"`
	Tools      []ToolDefinition `json:"tools"`
}

type parsedToolBatch struct {
	format   string
	tools    []ToolDefinition
	warnings []string
	skipped  int
}

func roundToolDim(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

func normalizeToolMaterial(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case s == "":
		return "carbide"
	case s == "carbide", strings.Contains(s, "carbide"):
		return "carbide"
	case s == "hss", strings.Contains(s, "high speed"), strings.Contains(s, "cobalt"):
		return "hss"
	case s == "ceramic", strings.Contains(s, "ceramic"):
		return "ceramic"
	case s == "diamond", strings.Contains(s, "diamond"), s == "pcd":
		return "diamond"
	case s == "steel", strings.Contains(s, "steel"):
		return "steel"
	default:
		return "carbide"
	}
}

func unitScaleToMM(unit string) float64 {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "in", "inch", "inches":
		return 25.4
	default:
		return 1.0
	}
}

func stripCamCraftNumberPrefix(number int, name string) string {
	trimmed := strings.TrimSpace(name)
	if number <= 0 {
		return trimmed
	}
	prefix := fmt.Sprintf("T%d", number)
	if !strings.HasPrefix(trimmed, prefix) {
		return trimmed
	}
	rest := trimmed[len(prefix):]
	for _, sep := range []string{" · ", "· ", "·", " - ", "- ", " : ", ": "} {
		if strings.HasPrefix(rest, sep) {
			stripped := strings.TrimSpace(strings.TrimPrefix(rest, sep))
			if stripped != "" {
				return stripped
			}
		}
	}
	return trimmed
}

func parseToolImportPayload(req ToolImportRequest) (parsedToolBatch, error) {
	if len(req.Tools) > 0 {
		tools := make([]ToolDefinition, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = applyCNCDeckImportDefaults(cloneToolDefinition(t))
		}
		return parsedToolBatch{
			format: "cncdeck-json",
			tools:  tools,
		}, nil
	}

	raw := req.Data
	if len(raw) == 0 && len(req.Content) > 0 {
		raw = []byte(req.Content)
	}
	if len(raw) == 0 {
		return parsedToolBatch{}, errors.New("tool import payload is empty")
	}
	if len(raw) > maxToolImportBytes {
		return parsedToolBatch{}, fmt.Errorf("tool import payload exceeds %d byte limit", maxToolImportBytes)
	}

	// 1. Fusion 360 .tools ZIP archive (ZIP magic PK\x03\x04).
	if len(raw) >= 4 && raw[0] == 'P' && raw[1] == 'K' && raw[2] == 0x03 && raw[3] == 0x04 {
		return parseFusion360Zip(raw)
	}

	// Strip optional UTF-8 BOM before text detection.
	text := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	trimmed := bytes.TrimSpace(text)
	if len(trimmed) == 0 {
		return parsedToolBatch{}, errors.New("tool import payload is empty")
	}

	// 2. JSON formats (CNCdeck JSON, CamCraft .camtools, Fusion 360 JSON).
	if trimmed[0] == '[' || trimmed[0] == '{' {
		return parseJSONToolLibrary(trimmed)
	}

	// 3. CSV fallback.
	return parseCSVToolLibrary(text)
}

func parseFusion360Zip(raw []byte) (parsedToolBatch, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return parsedToolBatch{}, fmt.Errorf("invalid ZIP archive: %w", err)
	}

	var target *zip.File
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		lower := strings.ToLower(strings.TrimPrefix(name, "./"))
		if lower == "tools.json" {
			target = f
			break
		}
		if target == nil && strings.ToLower(filepath.Base(name)) == "tools.json" {
			target = f
		}
	}
	if target == nil {
		return parsedToolBatch{}, errors.New("ZIP archive does not contain tools.json")
	}
	if target.UncompressedSize64 > maxToolImportBytes {
		return parsedToolBatch{}, fmt.Errorf("tools.json inside archive exceeds %d byte decompressed limit", maxToolImportBytes)
	}

	rc, err := target.Open()
	if err != nil {
		return parsedToolBatch{}, fmt.Errorf("open tools.json in archive: %w", err)
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, maxToolImportBytes+1))
	if err != nil {
		return parsedToolBatch{}, fmt.Errorf("read tools.json in archive: %w", err)
	}
	if len(data) > maxToolImportBytes {
		return parsedToolBatch{}, fmt.Errorf("tools.json inside archive exceeds %d byte decompressed limit", maxToolImportBytes)
	}

	batch, err := parseFusion360JSON(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
	if err != nil {
		return parsedToolBatch{}, err
	}
	batch.format = "fusion360-tools"
	return batch, nil
}

func parseJSONToolLibrary(raw []byte) (parsedToolBatch, error) {
	if raw[0] == '[' {
		var list []ToolDefinition
		if err := json.Unmarshal(raw, &list); err != nil {
			return parsedToolBatch{}, fmt.Errorf("invalid CNCdeck JSON tool array: %w", err)
		}
		for i := range list {
			list[i] = applyCNCDeckImportDefaults(list[i])
		}
		return parsedToolBatch{
			format: "cncdeck-json",
			tools:  list,
		}, nil
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return parsedToolBatch{}, fmt.Errorf("invalid JSON tool library: %w", err)
	}

	var formatTag string
	if rawFmt, ok := top["format"]; ok {
		_ = json.Unmarshal(rawFmt, &formatTag)
		formatTag = strings.ToLower(strings.TrimSpace(formatTag))
	}

	if formatTag == "camcraft-tools" {
		return parseCamCraftToolsJSON(raw)
	}
	if formatTag == "cncdeck-tools" {
		return parseCNCDeckToolsObject(top["tools"])
	}
	if _, hasData := top["data"]; hasData {
		return parseFusion360JSON(raw)
	}
	if rawTools, hasTools := top["tools"]; hasTools {
		if looksLikeCamCraftTools(rawTools) {
			return parseCamCraftToolsJSON(raw)
		}
		return parseCNCDeckToolsObject(rawTools)
	}

	return parsedToolBatch{}, errors.New("unrecognized JSON tool library structure; expected Fusion 360, CamCraft .camtools, or CNCdeck JSON")
}

func looksLikeCamCraftTools(rawTools json.RawMessage) bool {
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(rawTools, &items); err != nil || len(items) == 0 {
		return false
	}
	_, hasDef := items[0]["definition"]
	return hasDef
}

func parseCNCDeckToolsObject(rawTools json.RawMessage) (parsedToolBatch, error) {
	if len(bytes.TrimSpace(rawTools)) == 0 {
		return parsedToolBatch{}, errors.New("CNCdeck JSON missing tools array")
	}
	var list []ToolDefinition
	if err := json.Unmarshal(rawTools, &list); err != nil {
		return parsedToolBatch{}, fmt.Errorf("invalid CNCdeck tools array: %w", err)
	}
	for i := range list {
		list[i] = applyCNCDeckImportDefaults(list[i])
	}
	return parsedToolBatch{
		format: "cncdeck-json",
		tools:  list,
	}, nil
}

func applyCNCDeckImportDefaults(t ToolDefinition) ToolDefinition {
	t.Name = truncateRunes(t.Name, 80)
	t.Kind = strings.ToLower(strings.TrimSpace(t.Kind))
	t.Notes = truncateRunes(t.Notes, 500)
	if t.HolderDiameterMM == 0 {
		t.HolderDiameterMM = 16
	}
	if t.HolderLengthMM == 0 {
		t.HolderLengthMM = 25
	}
	if t.StickoutMM == 0 {
		t.StickoutMM = math.Max(t.FluteLengthMM+6, 20)
	}
	return t
}

// Fusion 360 JSON structures.
type fusion360Library struct {
	Data []fusion360Tool `json:"data"`
}

type fusion360Tool struct {
	Description string                `json:"description"`
	ProductID   string                `json:"product-id"`
	Vendor      string                `json:"vendor"`
	Type        string                `json:"type"`
	Unit        string                `json:"unit"`
	BMC         string                `json:"BMC"`
	Geometry    fusion360Geometry     `json:"geometry"`
	Holder      *fusion360Holder      `json:"holder,omitempty"`
	PostProcess *fusion360PostProcess `json:"post-process,omitempty"`
}

type fusion360Geometry struct {
	DC                 float64 `json:"DC"`
	LCF                float64 `json:"LCF"`
	LB                 float64 `json:"LB"`
	OAL                float64 `json:"OAL"`
	NOF                float64 `json:"NOF"`
	RE                 float64 `json:"RE"`
	TA                 float64 `json:"TA"`
	SIG                float64 `json:"SIG"`
	TP                 float64 `json:"TP"`
	TPN                float64 `json:"TPN"`
	TPX                float64 `json:"TPX"`
	NT                 float64 `json:"NT"`
	ThreadProfileAngle float64 `json:"thread-profile-angle"`
}

type fusion360Holder struct {
	Unit     string                   `json:"unit"`
	Segments []fusion360HolderSegment `json:"segments"`
}

type fusion360HolderSegment struct {
	LowerDiameter float64 `json:"lower-diameter"`
	UpperDiameter float64 `json:"upper-diameter"`
	Height        float64 `json:"height"`
}

type fusion360PostProcess struct {
	Number  float64 `json:"number"`
	Comment string  `json:"comment"`
}

func mapFusion360Kind(rawType string) (kind string, skip bool) {
	t := strings.ToLower(strings.TrimSpace(rawType))
	switch t {
	case "flat end mill", "bull nose end mill", "slot mill", "tapered mill":
		return "endmill", false
	case "ball end mill", "lollipop mill":
		return "ballnose", false
	case "chamfer mill", "counter sink", "spot drill":
		return "chamfer", false
	case "drill", "center drill", "reamer", "boring bar":
		return "drill", false
	case "face mill":
		return "facemill", false
	case "engraving":
		return "vbit", false
	case "thread mill":
		return "threadmill", false
	case "probe", "holder", "laser", "waterjet", "plasma":
		return "", true
	}
	if strings.Contains(t, "probe") || strings.Contains(t, "holder") ||
		strings.Contains(t, "laser") || strings.Contains(t, "waterjet") || strings.Contains(t, "plasma") {
		return "", true
	}
	return "", true
}

func parseFusion360JSON(raw []byte) (parsedToolBatch, error) {
	var lib fusion360Library
	if err := json.Unmarshal(raw, &lib); err != nil {
		return parsedToolBatch{}, fmt.Errorf("invalid Fusion 360 tool library JSON: %w", err)
	}

	batch := parsedToolBatch{
		format: "fusion360-json",
		tools:  make([]ToolDefinition, 0, len(lib.Data)),
	}

	for idx, ft := range lib.Data {
		rawType := strings.ToLower(strings.TrimSpace(ft.Type))
		kind, skip := mapFusion360Kind(rawType)
		label := strings.TrimSpace(ft.Description)
		if label == "" {
			label = strings.TrimSpace(ft.ProductID)
		}
		if label == "" {
			label = fmt.Sprintf("entry #%d", idx+1)
		}
		if skip {
			batch.skipped++
			batch.warnings = append(batch.warnings, fmt.Sprintf("skipped unsupported Fusion 360 tool %q (type %q)", label, ft.Type))
			continue
		}

		scale := unitScaleToMM(ft.Unit)
		g := ft.Geometry

		diameter := roundToolDim(g.DC * scale)
		fluteLen := roundToolDim(g.LCF * scale)
		if fluteLen < 0 {
			fluteLen = 0
		}

		var stickout float64
		switch {
		case g.LB > 0:
			stickout = roundToolDim(g.LB * scale)
		case g.OAL > 0:
			stickout = roundToolDim(g.OAL * scale * 0.6)
		case fluteLen > 0:
			stickout = roundToolDim(fluteLen + 6)
		default:
			stickout = 20
		}
		if stickout < 0.5 {
			stickout = 0.5
		}

		flutes := int(math.Round(g.NOF))
		if flutes <= 0 {
			flutes = 2
		}
		if flutes > 12 {
			batch.warnings = append(batch.warnings, fmt.Sprintf("clamped flute count for %q from %d to 12", label, flutes))
			flutes = 12
		}

		cornerRadius := roundToolDim(g.RE * scale)
		if cornerRadius < 0 {
			cornerRadius = 0
		}
		if kind == "ballnose" && cornerRadius == 0 && diameter > 0 {
			cornerRadius = roundToolDim(diameter / 2)
		}

		var tipAngle float64
		switch rawType {
		case "chamfer mill", "engraving":
			// Fusion 360 stores TA as half-angle for chamfer mill and engraving tools.
			if g.TA > 0 {
				tipAngle = roundToolDim(math.Min(g.TA*2, 180))
			} else if g.SIG > 0 {
				tipAngle = roundToolDim(math.Min(g.SIG, 180))
			}
		case "counter sink", "spot drill":
			if g.SIG > 0 {
				tipAngle = roundToolDim(math.Min(g.SIG, 180))
			} else if g.TA > 0 {
				tipAngle = roundToolDim(math.Min(g.TA*2, 180))
			}
		case "drill", "center drill", "reamer", "boring bar":
			if g.SIG > 0 {
				tipAngle = roundToolDim(math.Min(g.SIG, 180))
			} else if rawType == "drill" || rawType == "center drill" {
				tipAngle = 118
			}
		case "thread mill":
			if g.ThreadProfileAngle > 0 {
				tipAngle = roundToolDim(math.Min(g.ThreadProfileAngle, 180))
			} else if g.TA > 0 {
				tipAngle = roundToolDim(math.Min(g.TA, 180))
			}
		default:
			if g.TA > 0 {
				tipAngle = roundToolDim(math.Min(g.TA, 180))
			}
		}

		var pitchMM, pitchMinMM float64
		var singleForm bool
		if rawType == "thread mill" {
			if g.TPN > 0 {
				pitchMinMM = roundToolDim(g.TPN * scale)
			}
			if g.TPX > 0 {
				pitchMM = roundToolDim(g.TPX * scale)
			} else if g.TP > 0 {
				pitchMM = roundToolDim(g.TP * scale)
			}
			if pitchMinMM > 0 && pitchMM == 0 {
				pitchMM = pitchMinMM
			}
			if pitchMinMM > 0 && pitchMM > 0 && pitchMinMM > pitchMM {
				pitchMinMM, pitchMM = pitchMM, pitchMinMM
			}
			if int(math.Round(g.NT)) == 1 {
				singleForm = true
			}
		} else if g.TP > 0 {
			pitchMM = roundToolDim(g.TP * scale)
		}

		holderD := 16.0
		holderLen := 25.0
		if ft.Holder != nil && len(ft.Holder.Segments) > 0 {
			hScale := scale
			if strings.TrimSpace(ft.Holder.Unit) != "" {
				hScale = unitScaleToMM(ft.Holder.Unit)
			}
			var maxD, sumH float64
			for _, seg := range ft.Holder.Segments {
				if seg.LowerDiameter > maxD {
					maxD = seg.LowerDiameter
				}
				if seg.UpperDiameter > maxD {
					maxD = seg.UpperDiameter
				}
				if seg.Height > 0 {
					sumH += seg.Height
				}
			}
			if maxD*hScale >= 1 {
				holderD = roundToolDim(math.Min(maxD*hScale, 80))
			}
			if sumH*hScale >= 1 {
				holderLen = roundToolDim(math.Min(sumH*hScale, 150))
			}
		}

		number := 0
		var comment string
		if ft.PostProcess != nil {
			number = int(math.Round(ft.PostProcess.Number))
			comment = strings.TrimSpace(ft.PostProcess.Comment)
		}

		name := strings.TrimSpace(ft.Description)
		usedProductAsName := false
		if name == "" {
			name = strings.TrimSpace(ft.ProductID)
			usedProductAsName = name != ""
		}
		if name == "" {
			name = fmt.Sprintf("%.2fmm %s", diameter, kind)
		}
		name = truncateRunes(name, 80)

		var noteParts []string
		if v := strings.TrimSpace(ft.Vendor); v != "" {
			noteParts = append(noteParts, v)
		}
		if pid := strings.TrimSpace(ft.ProductID); pid != "" && !usedProductAsName {
			noteParts = append(noteParts, pid)
		}
		if comment != "" {
			noteParts = append(noteParts, comment)
		}
		notes := truncateRunes(strings.Join(noteParts, " · "), 500)

		batch.tools = append(batch.tools, ToolDefinition{
			Number:           number,
			Name:             name,
			Kind:             kind,
			DiameterMM:       diameter,
			FluteLengthMM:    fluteLen,
			StickoutMM:       stickout,
			Flutes:           flutes,
			CornerRadiusMM:   cornerRadius,
			PitchMM:          pitchMM,
			PitchMinMM:       pitchMinMM,
			TipAngleDeg:      tipAngle,
			SingleForm:       singleForm,
			HolderDiameterMM: holderD,
			HolderLengthMM:   holderLen,
			Material:         normalizeToolMaterial(ft.BMC),
			Notes:            notes,
		})
	}

	return batch, nil
}

func mapCamCraftImportedKind(rawKind, name string) (kind string, singleForm bool, skip bool) {
	k := strings.ToLower(strings.TrimSpace(rawKind))
	switch k {
	case "endmill", "end_mill", "flat_end_mill":
		return "endmill", false, false
	case "ballnose", "ball_nose", "ball_end_mill":
		return "ballnose", false, false
	case "chamfer", "chamfer_mill":
		return "chamfer", false, false
	case "taper":
		lowerName := strings.ToLower(name)
		switch {
		case strings.Contains(lowerName, "engrav"):
			return "engraver", false, false
		case strings.Contains(lowerName, "vbit"), strings.Contains(lowerName, "v-bit"), strings.Contains(lowerName, "v bit"):
			return "vbit", false, false
		default:
			return "chamfer", false, false
		}
	case "drill":
		return "drill", false, false
	case "facemill", "face_mill":
		return "facemill", false, false
	case "vbit", "v_bit":
		return "vbit", false, false
	case "engraver", "engraving":
		return "engraver", false, false
	case "threadmill", "thread_mill":
		return "threadmill", false, false
	case "single_form_threadmill", "thread_mill_single":
		return "threadmill", true, false
	case "probe", "probe_3d", "probe_z":
		return "", false, true
	default:
		return "", false, true
	}
}

func parseCamCraftToolsJSON(raw []byte) (parsedToolBatch, error) {
	var doc camCraftToolsFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return parsedToolBatch{}, fmt.Errorf("invalid CamCraft .camtools JSON: %w", err)
	}

	scale := unitScaleToMM(doc.Units)
	batch := parsedToolBatch{
		format: "camcraft-tools",
		tools:  make([]ToolDefinition, 0, len(doc.Tools)),
	}

	for idx, entry := range doc.Tools {
		cleanName := stripCamCraftNumberPrefix(entry.Number, entry.Name)
		if cleanName == "" {
			cleanName = fmt.Sprintf("Tool %d", idx+1)
		}
		cleanName = truncateRunes(cleanName, 80)

		kind, singleForm, skip := mapCamCraftImportedKind(entry.Definition.Kind, cleanName)
		if skip {
			batch.skipped++
			batch.warnings = append(batch.warnings, fmt.Sprintf("skipped unsupported CamCraft tool %q (kind %q)", cleanName, entry.Definition.Kind))
			continue
		}

		def := entry.Definition
		diameter := roundToolDim(def.Diameter * scale)
		fluteLen := roundToolDim(def.FluteLen * scale)
		if fluteLen < 0 {
			fluteLen = 0
		}
		shankLen := roundToolDim(def.ShankLen * scale)
		if shankLen < 0 {
			shankLen = 0
		}
		stickout := roundToolDim(fluteLen + shankLen)
		if stickout <= 0 {
			stickout = 20
		}
		if minStickout := math.Max(fluteLen, 0.5); stickout < minStickout {
			stickout = roundToolDim(minStickout)
		}

		cornerRadius := roundToolDim(def.CornerR * scale)
		if cornerRadius < 0 {
			cornerRadius = 0
		}
		if kind == "ballnose" && cornerRadius == 0 {
			if def.NoseRadius > 0 {
				cornerRadius = roundToolDim(def.NoseRadius * scale)
			} else if diameter > 0 {
				cornerRadius = roundToolDim(diameter / 2)
			}
		}

		holderD := roundToolDim(def.HolderD * scale)
		if holderD <= 0 {
			holderD = 16
		}
		holderLen := roundToolDim(def.HolderLen * scale)
		if holderLen <= 0 {
			holderLen = 25
		}

		pitchMM := roundToolDim(def.Pitch * scale)
		if pitchMM < 0 {
			pitchMM = 0
		}

		batch.tools = append(batch.tools, ToolDefinition{
			Number:           entry.Number,
			Name:             cleanName,
			Kind:             kind,
			DiameterMM:       diameter,
			FluteLengthMM:    fluteLen,
			StickoutMM:       stickout,
			Flutes:           def.Flutes,
			CornerRadiusMM:   cornerRadius,
			PitchMM:          pitchMM,
			TipAngleDeg:      def.TipAngle,
			SingleForm:       singleForm,
			HolderDiameterMM: holderD,
			HolderLengthMM:   holderLen,
			Material:         normalizeToolMaterial(def.ToolMaterial),
		})
	}

	return batch, nil
}

func normalizeCSVHeader(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, " ", "_")
	return s
}

func canonicalCSVColumn(header string) string {
	switch normalizeCSVHeader(header) {
	case "number", "tool", "tool_number", "tool_no", "t":
		return "number"
	case "name", "description", "tool_name":
		return "name"
	case "kind", "type", "tool_type":
		return "kind"
	case "diameter_mm", "diameter", "dc", "dia":
		return "diameter_mm"
	case "flute_length_mm", "flute_length", "loc", "lcf", "flute_len":
		return "flute_length_mm"
	case "stickout_mm", "stickout", "lb":
		return "stickout_mm"
	case "flutes", "nof", "flute_count":
		return "flutes"
	case "corner_radius_mm", "corner_radius", "re", "corner_r":
		return "corner_radius_mm"
	case "pitch_mm", "pitch", "tp":
		return "pitch_mm"
	case "pitch_min_mm", "pitch_min", "tpn":
		return "pitch_min_mm"
	case "tip_angle_deg", "tip_angle", "angle", "point_angle":
		return "tip_angle_deg"
	case "single_form", "singleform":
		return "single_form"
	case "material", "bmc", "tool_material":
		return "material"
	case "holder_diameter_mm", "holder_diameter", "holder_d":
		return "holder_diameter_mm"
	case "holder_length_mm", "holder_length", "holder_len":
		return "holder_length_mm"
	case "notes", "comment", "comments":
		return "notes"
	case "units", "unit":
		return "units"
	default:
		return ""
	}
}

func normalizeCSVKind(raw string) (string, bool) {
	k := strings.ToLower(strings.TrimSpace(raw))
	if k == "" {
		return "endmill", false
	}
	if validToolKind(k) {
		return k, false
	}
	if mapped, sf, skip := mapCamCraftImportedKind(k, ""); !skip {
		return mapped, sf
	}
	if mapped, skip := mapFusion360Kind(k); !skip {
		return mapped, false
	}
	return k, false
}

func parseCSVBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false", "no", "n":
		return false, nil
	case "1", "true", "yes", "y":
		return true, nil
	default:
		return false, fmt.Errorf("invalid boolean value %q", raw)
	}
}

func parseCSVToolLibrary(raw []byte) (parsedToolBatch, error) {
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true

	records, err := r.ReadAll()
	if err != nil {
		return parsedToolBatch{}, fmt.Errorf("could not parse tool library as JSON, ZIP, or CSV: %w", err)
	}
	if len(records) == 0 {
		return parsedToolBatch{}, errors.New("CSV tool library is empty")
	}

	colIndex := make(map[string]int)
	for i, h := range records[0] {
		if canon := canonicalCSVColumn(h); canon != "" {
			if _, exists := colIndex[canon]; !exists {
				colIndex[canon] = i
			}
		}
	}
	if _, hasName := colIndex["name"]; !hasName {
		if _, hasDia := colIndex["diameter_mm"]; !hasDia {
			return parsedToolBatch{}, errors.New("could not detect tool library format; CSV header must include name or diameter_mm columns")
		}
	}

	field := func(row []string, key string) string {
		idx, ok := colIndex[key]
		if !ok || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}

	parseFloatField := func(row []string, rowNum int, key string) (float64, bool, error) {
		s := field(row, key)
		if s == "" {
			return 0, false, nil
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false, fmt.Errorf("CSV row %d column %s: invalid number %q", rowNum, key, s)
		}
		return v, true, nil
	}

	batch := parsedToolBatch{
		format: "csv",
		tools:  make([]ToolDefinition, 0, max(0, len(records)-1)),
	}

	for i := 1; i < len(records); i++ {
		row := records[i]
		rowNum := i + 1
		blank := true
		for _, cell := range row {
			if strings.TrimSpace(cell) != "" {
				blank = false
				break
			}
		}
		if blank {
			continue
		}

		scale := unitScaleToMM(field(row, "units"))

		var number int
		if s := field(row, "number"); s != "" {
			cleaned := strings.TrimPrefix(strings.ToUpper(s), "T")
			n, err := strconv.Atoi(cleaned)
			if err != nil {
				return parsedToolBatch{}, fmt.Errorf("CSV row %d column number: invalid integer %q", rowNum, s)
			}
			number = n
		}

		kind, singleFormFromKind := normalizeCSVKind(field(row, "kind"))
		diameter, _, err := parseFloatField(row, rowNum, "diameter_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		diameter = roundToolDim(diameter * scale)

		fluteLen, _, err := parseFloatField(row, rowNum, "flute_length_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		fluteLen = roundToolDim(fluteLen * scale)

		stickout, hasStickout, err := parseFloatField(row, rowNum, "stickout_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		if hasStickout {
			stickout = roundToolDim(stickout * scale)
		} else {
			stickout = roundToolDim(math.Max(fluteLen+6, 20))
		}

		var flutes int
		if s := field(row, "flutes"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil {
				return parsedToolBatch{}, fmt.Errorf("CSV row %d column flutes: invalid integer %q", rowNum, s)
			}
			flutes = n
		}

		cornerR, _, err := parseFloatField(row, rowNum, "corner_radius_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		cornerR = roundToolDim(cornerR * scale)

		pitchMM, _, err := parseFloatField(row, rowNum, "pitch_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		pitchMM = roundToolDim(pitchMM * scale)

		pitchMinMM, _, err := parseFloatField(row, rowNum, "pitch_min_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		pitchMinMM = roundToolDim(pitchMinMM * scale)

		tipAngle, _, err := parseFloatField(row, rowNum, "tip_angle_deg")
		if err != nil {
			return parsedToolBatch{}, err
		}

		singleForm := singleFormFromKind
		if s := field(row, "single_form"); s != "" {
			b, err := parseCSVBool(s)
			if err != nil {
				return parsedToolBatch{}, fmt.Errorf("CSV row %d column single_form: %w", rowNum, err)
			}
			singleForm = b
		}

		holderD, hasHolderD, err := parseFloatField(row, rowNum, "holder_diameter_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		if hasHolderD {
			holderD = roundToolDim(holderD * scale)
		} else {
			holderD = 16
		}

		holderLen, hasHolderLen, err := parseFloatField(row, rowNum, "holder_length_mm")
		if err != nil {
			return parsedToolBatch{}, err
		}
		if hasHolderLen {
			holderLen = roundToolDim(holderLen * scale)
		} else {
			holderLen = 25
		}

		material := field(row, "material")
		if material == "" {
			material = "carbide"
		} else {
			lower := strings.ToLower(material)
			if validToolMaterial(lower) {
				material = lower
			}
		}

		name := truncateRunes(field(row, "name"), 80)
		notes := truncateRunes(field(row, "notes"), 500)

		batch.tools = append(batch.tools, ToolDefinition{
			Number:           number,
			Name:             name,
			Kind:             kind,
			DiameterMM:       diameter,
			FluteLengthMM:    fluteLen,
			StickoutMM:       stickout,
			Flutes:           flutes,
			CornerRadiusMM:   cornerR,
			PitchMM:          pitchMM,
			PitchMinMM:       pitchMinMM,
			TipAngleDeg:      tipAngle,
			SingleForm:       singleForm,
			HolderDiameterMM: holderD,
			HolderLengthMM:   holderLen,
			Material:         material,
			Notes:            notes,
		})
	}

	return batch, nil
}

func isBuiltInProbeTool(t ToolDefinition) bool {
	if t.Number == 999990 || t.Kind == "probe_3d" || t.Kind == "probe_z" {
		return true
	}
	if t.Number == 0 && strings.Contains(strings.ToLower(t.Name), "probe") {
		return true
	}
	return false
}

func isPCBMicroTool(t ToolDefinition) bool {
	haystack := strings.ToLower(t.Name + " " + t.Notes)
	for _, kw := range []string{"pcb", "corn", "fr4", "isolation", "solder mask"} {
		if strings.Contains(haystack, kw) {
			return true
		}
	}
	if (t.Kind == "drill" || t.Kind == "endmill") && t.DiameterMM <= 1.2 {
		return true
	}
	return false
}

func byKindRanges(t ToolDefinition) [][2]int {
	if isPCBMicroTool(t) {
		switch t.Kind {
		case "vbit", "engraver":
			return [][2]int{{60, 61}, {62, 79}, {80, 99}, {1, 99}}
		case "drill":
			return [][2]int{{70, 79}, {80, 99}, {1, 99}}
		default:
			return [][2]int{{62, 69}, {70, 79}, {80, 99}, {1, 99}}
		}
	}
	switch t.Kind {
	case "endmill":
		if t.DiameterMM <= 4.0 {
			return [][2]int{{1, 9}, {80, 99}, {1, 99}}
		}
		return [][2]int{{10, 19}, {80, 99}, {1, 99}}
	case "facemill":
		return [][2]int{{10, 19}, {80, 99}, {1, 99}}
	case "ballnose":
		return [][2]int{{20, 29}, {80, 99}, {1, 99}}
	case "chamfer", "vbit", "engraver":
		return [][2]int{{30, 39}, {80, 99}, {1, 99}}
	case "drill":
		return [][2]int{{40, 49}, {80, 99}, {1, 99}}
	case "threadmill":
		return [][2]int{{50, 59}, {80, 99}, {1, 99}}
	default:
		return [][2]int{{80, 99}, {1, 99}}
	}
}

func allocSlotFromRanges(used map[int]bool, ranges [][2]int) (int, bool) {
	for _, r := range ranges {
		for n := r[0]; n <= r[1]; n++ {
			if n >= 1 && n <= 99 && !used[n] {
				used[n] = true
				return n, true
			}
		}
	}
	return 0, false
}

func allocNextFreeSlot(used map[int]bool, start int) (int, bool) {
	if start < 1 || start > 99 {
		start = 1
	}
	for n := start; n <= 99; n++ {
		if !used[n] {
			used[n] = true
			return n, true
		}
	}
	for n := 1; n < start; n++ {
		if !used[n] {
			used[n] = true
			return n, true
		}
	}
	return 0, false
}

// ImportTools parses, validates, numbers, and persists a bulk tool library
// import (or returns a preview when req.DryRun is true). Built-in probes T0 and
// T999990 are never deleted or overwritten.
func (c *Controller) ImportTools(req ToolImportRequest) (ToolImportResult, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "merge"
	}
	switch mode {
	case "merge", "replace", "skip_existing":
	default:
		return ToolImportResult{}, fmt.Errorf("unsupported import mode %q; use merge, replace, or skip_existing", req.Mode)
	}

	numbering := strings.ToLower(strings.TrimSpace(req.Numbering))
	if numbering == "" {
		numbering = "preserve"
	}
	switch numbering {
	case "preserve", "by_kind", "sequential":
	default:
		return ToolImportResult{}, fmt.Errorf("unsupported numbering mode %q; use preserve, by_kind, or sequential", req.Numbering)
	}

	startNumber := req.StartNumber
	if startNumber == 0 {
		startNumber = 1
	}
	if startNumber < 1 || startNumber > 99 {
		return ToolImportResult{}, errors.New("start_number must be between 1 and 99")
	}

	batch, err := parseToolImportPayload(req)
	if err != nil {
		return ToolImportResult{}, err
	}

	warnings := append([]string(nil), batch.warnings...)
	skipped := batch.skipped

	// Filter out built-in probes before numbering and persistence.
	cutters := make([]ToolDefinition, 0, len(batch.tools))
	for _, t := range batch.tools {
		if isBuiltInProbeTool(t) {
			skipped++
			warnings = append(warnings, fmt.Sprintf("skipped built-in probe tool T%d (%s); probes are managed separately", t.Number, t.Name))
			continue
		}
		cutters = append(cutters, cloneToolDefinition(t))
	}

	if len(cutters) > maxImportedTools {
		return ToolImportResult{}, fmt.Errorf("import contains %d cutters, exceeding the maximum of %d cutter slots (1–99)", len(cutters), maxImportedTools)
	}

	c.mu.Lock()
	existingLib, err := c.loadToolLibraryLocked()
	if err != nil {
		c.mu.Unlock()
		return ToolImportResult{}, err
	}

	// Assign tool numbers according to the requested numbering strategy.
	switch numbering {
	case "preserve":
		used := make(map[int]bool)
		if mode != "replace" {
			for num := range existingLib {
				if num >= 1 && num <= 99 {
					used[num] = true
				}
			}
		}
		batchClaimed := make(map[int]bool)
		needsAssign := make([]int, 0)

		for i := range cutters {
			num := cutters[i].Number
			if num < 1 || num > 99 {
				if !req.AutoAssignNumbers {
					c.mu.Unlock()
					return ToolImportResult{}, fmt.Errorf("tool %q has invalid cutter number %d (valid range 1–99); enable auto_assign_numbers or choose sequential/by_kind numbering", cutters[i].Name, num)
				}
				needsAssign = append(needsAssign, i)
				continue
			}
			if batchClaimed[num] {
				if !req.AutoAssignNumbers {
					c.mu.Unlock()
					return ToolImportResult{}, fmt.Errorf("duplicate tool number T%d in import batch for %q; enable auto_assign_numbers or choose sequential/by_kind numbering", num, cutters[i].Name)
				}
				needsAssign = append(needsAssign, i)
				continue
			}
			batchClaimed[num] = true
			used[num] = true
		}

		for _, idx := range needsAssign {
			origNum := cutters[idx].Number
			slot, ok := allocNextFreeSlot(used, startNumber)
			if !ok {
				c.mu.Unlock()
				return ToolImportResult{}, errors.New("no free cutter slot available in range 1–99")
			}
			cutters[idx].Number = slot
			if origNum >= 1 && origNum <= 99 {
				warnings = append(warnings, fmt.Sprintf("reassigned duplicate T%d (%s) to T%d", origNum, cutters[idx].Name, slot))
			} else {
				warnings = append(warnings, fmt.Sprintf("assigned T%d to %q", slot, cutters[idx].Name))
			}
		}

	case "sequential":
		used := make(map[int]bool)
		if mode == "skip_existing" {
			for num := range existingLib {
				if num >= 1 && num <= 99 {
					used[num] = true
				}
			}
		}
		cursor := startNumber
		for i := range cutters {
			slot, ok := allocNextFreeSlot(used, cursor)
			if !ok {
				c.mu.Unlock()
				return ToolImportResult{}, errors.New("no free cutter slot available in range 1–99")
			}
			cutters[i].Number = slot
			cursor = slot + 1
			if cursor > 99 {
				cursor = 1
			}
		}

	case "by_kind":
		used := make(map[int]bool)
		if mode != "replace" {
			for num := range existingLib {
				if num >= 1 && num <= 99 {
					used[num] = true
				}
			}
		}
		for i := range cutters {
			slot, ok := allocSlotFromRanges(used, byKindRanges(cutters[i]))
			if !ok {
				c.mu.Unlock()
				return ToolImportResult{}, errors.New("no free cutter slot available in range 1–99")
			}
			cutters[i].Number = slot
		}
	}

	// Build working library while protecting built-in probes T0 and T999990.
	workingLib := make(map[int]ToolDefinition, len(existingLib)+len(cutters))
	for num, t := range existingLib {
		if mode == "replace" && num >= 1 && num <= 99 {
			continue
		}
		workingLib[num] = cloneToolDefinition(t)
	}

	now := time.Now().UTC()
	applied := make([]ToolDefinition, 0, len(cutters))
	created := 0
	updated := 0

	for i, t := range cutters {
		if mode == "skip_existing" {
			if _, exists := existingLib[t.Number]; exists {
				skipped++
				warnings = append(warnings, fmt.Sprintf("skipped T%d (%s): tool number already exists", t.Number, t.Name))
				continue
			}
		}

		// Preserve existing calibration and usage metrics when updating in merge mode.
		if mode == "merge" {
			if existing, exists := existingLib[t.Number]; exists {
				if t.LastMeasuredTLO == nil && existing.LastMeasuredTLO != nil {
					v := *existing.LastMeasuredTLO
					t.LastMeasuredTLO = &v
				}
				if t.LastCalibratedAt == nil && existing.LastCalibratedAt != nil {
					ts := *existing.LastCalibratedAt
					t.LastCalibratedAt = &ts
				}
				if t.UsageSeconds == 0 && existing.UsageSeconds > 0 {
					t.UsageSeconds = existing.UsageSeconds
				}
				if t.JobCount == 0 && existing.JobCount > 0 {
					t.JobCount = existing.JobCount
				}
			}
		}

		if err := validateToolDefinition(&t); err != nil {
			c.mu.Unlock()
			return ToolImportResult{}, fmt.Errorf("tool #%d (T%d %q): %w", i+1, t.Number, t.Name, err)
		}

		t.UpdatedAt = now
		if _, existed := existingLib[t.Number]; existed {
			updated++
		} else {
			created++
		}
		workingLib[t.Number] = cloneToolDefinition(t)
		applied = append(applied, cloneToolDefinition(t))
	}

	deleted := 0
	if mode == "replace" {
		for num := range existingLib {
			if num >= 1 && num <= 99 {
				if _, stillPresent := workingLib[num]; !stillPresent {
					deleted++
				}
			}
		}
	}

	slices.SortFunc(applied, func(a, b ToolDefinition) int {
		return a.Number - b.Number
	})

	finalList := sortedTools(workingLib)
	if !req.DryRun {
		if err := c.store.setSetting(toolLibrarySettingKey, finalList); err != nil {
			c.mu.Unlock()
			return ToolImportResult{}, err
		}
	}
	c.mu.Unlock()

	if !req.DryRun {
		c.Events.Publish("tool_library", finalList)
	}

	return ToolImportResult{
		Format:    batch.format,
		Mode:      mode,
		Numbering: numbering,
		DryRun:    req.DryRun,
		Imported:  created + updated,
		Created:   created,
		Updated:   updated,
		Skipped:   skipped,
		Deleted:   deleted,
		Warnings:  warnings,
		Tools:     applied,
	}, nil
}

// ExportTools serializes the CNCdeck tool library in "json" (default),
// "camtools", or "csv" format.
func (c *Controller) ExportTools(format string) (data []byte, contentType string, filename string, err error) {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		f = "json"
	}

	tools, err := c.ListTools()
	if err != nil {
		return nil, "", "", err
	}

	switch f {
	case "json", "cncdeck":
		doc := cncDeckToolsExport{
			Format:     "cncdeck-tools",
			Version:    1,
			ExportedAt: time.Now().UTC(),
			Tools:      tools,
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return nil, "", "", err
		}
		return append(b, '\n'), "application/json", "cncdeck-tools.json", nil

	case "camtools", "camcraft":
		stockMaterial := ""
		if ws, wsErr := c.Workspace(); wsErr == nil {
			stockMaterial = ws.Stock.Material
		}
		var profilePtr *MachineProfile
		if profile, pErr := c.Profile(); pErr == nil {
			profilePtr = &profile
		} else if !errors.Is(pErr, sql.ErrNoRows) {
			return nil, "", "", pErr
		}
		b, _, err := buildCamCraftTools(tools, stockMaterial, profilePtr)
		if err != nil {
			return nil, "", "", err
		}
		return b, "application/json", "cncdeck-tools.camtools", nil

	case "csv":
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		header := []string{
			"number",
			"name",
			"kind",
			"diameter_mm",
			"flute_length_mm",
			"stickout_mm",
			"flutes",
			"corner_radius_mm",
			"pitch_mm",
			"pitch_min_mm",
			"tip_angle_deg",
			"single_form",
			"holder_diameter_mm",
			"holder_length_mm",
			"material",
			"notes",
		}
		if err := w.Write(header); err != nil {
			return nil, "", "", err
		}
		for _, t := range tools {
			// Export cutters 1–99; built-in probes 0 and 999990 are omitted from CSV tables.
			if t.Number < 1 || t.Number > 99 || t.Kind == "probe_3d" || t.Kind == "probe_z" {
				continue
			}
			row := []string{
				strconv.Itoa(t.Number),
				t.Name,
				t.Kind,
				strconv.FormatFloat(t.DiameterMM, 'f', -1, 64),
				strconv.FormatFloat(t.FluteLengthMM, 'f', -1, 64),
				strconv.FormatFloat(t.StickoutMM, 'f', -1, 64),
				strconv.Itoa(t.Flutes),
				strconv.FormatFloat(t.CornerRadiusMM, 'f', -1, 64),
				strconv.FormatFloat(t.PitchMM, 'f', -1, 64),
				strconv.FormatFloat(t.PitchMinMM, 'f', -1, 64),
				strconv.FormatFloat(t.TipAngleDeg, 'f', -1, 64),
				strconv.FormatBool(t.SingleForm),
				strconv.FormatFloat(t.HolderDiameterMM, 'f', -1, 64),
				strconv.FormatFloat(t.HolderLengthMM, 'f', -1, 64),
				t.Material,
				t.Notes,
			}
			if err := w.Write(row); err != nil {
				return nil, "", "", err
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return nil, "", "", err
		}
		return buf.Bytes(), "text/csv; charset=utf-8", "cncdeck-tools.csv", nil

	default:
		return nil, "", "", fmt.Errorf("unsupported export format %q; use json, camtools, or csv", format)
	}
}
