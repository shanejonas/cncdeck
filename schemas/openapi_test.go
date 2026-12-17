package schemas

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestOpenAPIJSONValidAndVersion31(t *testing.T) {
	raw, err := OpenAPIJSON()
	if err != nil {
		t.Fatalf("OpenAPIJSON failed: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("OpenAPIJSON returned empty payload")
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("OpenAPIJSON is not valid JSON: %v", err)
	}

	if got, _ := doc["openapi"].(string); got != "3.1.0" {
		t.Fatalf("expected openapi 3.1.0, got %q", got)
	}
	info, ok := doc["info"].(map[string]any)
	if !ok {
		t.Fatal("missing info object")
	}
	if title, _ := info["title"].(string); title != "CNCdeck API" {
		t.Fatalf("expected info.title %q, got %q", "CNCdeck API", title)
	}
	if ver, _ := info["version"].(string); strings.TrimSpace(ver) == "" {
		t.Fatal("missing info.version")
	}
}

func TestOpenAPIRequiredPathsAndMethods(t *testing.T) {
	raw, err := OpenAPIJSON()
	if err != nil {
		t.Fatalf("OpenAPIJSON failed: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal OpenAPIJSON: %v", err)
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatal("missing paths map")
	}

	required := map[string][]string{
		// Core
		"/status":       {"get"},
		"/readiness":    {"get"},
		"/identity":     {"get"},
		"/diagnostic":   {"get"},
		"/events":       {"get"},
		"/openapi.json": {"get"},
		"/files":        {"get", "post", "delete"},
		"/jobs":         {"get", "post"},

		// Workspace & Simulation
		"/workspace":                             {"get", "put"},
		"/workspace/fixtures":                    {"get"},
		"/workspace/workholding/presets":         {"get"},
		"/workspace/workholding/mesh-clearance":  {"post"},
		"/workspace/simulate-cut":                {"post"},
		"/workspace/optimize-feed":               {"post"},
		"/workspace/simulate-op2":                {"post"},
		"/workspace/fixtures/export.stl":         {"get"},
		"/workspace/dexel/export.stl":            {"post"},

		// Tool Library, Autonomy, Approvals, Setup Sheets
		"/tool-library":                       {"get"},
		"/tool-library/export":                {"get"},
		"/tool-library/import":                {"post"},
		"/tool-library/{number}":              {"get", "put", "delete"},
		"/autonomy":                           {"get", "put"},
		"/autonomy/evaluate":                  {"post"},
		"/approvals":                          {"get", "post"},
		"/approvals/{id}":                     {"get"},
		"/approvals/{id}/approve":             {"post"},
		"/approvals/{id}/reject":              {"post"},
		"/setup-sheets":                       {"get", "post"},
		"/setup-sheets/{id}":                  {"get", "put", "delete"},
		"/setup-sheets/{id}/operations/{opId}": {"post"},

		// Live Machining
		"/machining/manual/{action}":        {"post"},
		"/machining/manual/jog/stream":      {"get", "post"},
		"/machining/manual/jog/stop":        {"post"},
		"/machining/stock/probe":            {"post"},
		"/machining/probe-routines/review":  {"post"},
		"/machining/probe-routines/run":     {"post"},
		"/machining/overrides/feed":         {"post"},
		"/machining/overrides/spindle":      {"post"},
		"/machining/mdi":                    {"post"},
		"/machining/jobs/{id}/review":       {"post"},
		"/machining/jobs/{id}/start":        {"post"},
		"/machining/jobs/{id}/restart-plan": {"post"},
		"/machining/restart/plan":           {"post"},
		"/machining/restart/prepare":        {"post"},
		"/machining/audio/status":           {"get"},
		"/machining/audio/devices":          {"get"},
		"/machining/audio/start":            {"post"},
		"/machining/audio/stop":             {"post"},
		"/machining/audio/config":           {"put"},
		"/machining/audio/stream":           {"get"},

		// Vacuum & Telemetry
		"/vacuum":                       {"get"},
		"/vacuum/policy":                {"put"},
		"/vacuum/ext":                   {"post"},
		"/telemetry":                    {"get"},
		"/telemetry/watchdog":           {"put"},
		"/telemetry/recordings":         {"get"},
		"/telemetry/recordings/{jobId}": {"get"},

		// Metrology
		"/metrology/probe-calibration":     {"get"},
		"/metrology/probe-calibration/run": {"post"},
		"/metrology/stock-angle":           {"post"},
		"/metrology/fai":                   {"get"},
		"/metrology/fai/plans":             {"get", "post"},
		"/metrology/fai/plans/{id}":        {"get", "delete"},
		"/metrology/fai/plans/{id}/run":    {"post"},
		"/metrology/fai/{id}":              {"get"},
		"/metrology/fai/run":               {"post"},
		"/metrology/surface-maps":          {"get"},
		"/metrology/surface-maps/{id}":     {"get"},
		"/metrology/surface-maps/{id}/warp": {"post"},
		"/gcode/rotate":                     {"post"},

		// CamCraft
		"/camcraft/export":         {"get"},
		"/camcraft/machine.mch":    {"get"},
		"/camcraft/tools.camtools": {"get"},
		"/camcraft/fixtures.stl":   {"get"},

		// Vision & Camera
		"/vision/checkpoints":            {"get", "post"},
		"/vision/checkpoints/capture":    {"post"},
		"/vision/checkpoints/{id}":       {"get"},
		"/vision/checkpoints/{id}/image": {"get"},
		"/camera/status":                 {"get"},
		"/camera/snapshot":               {"get"},
		"/camera/stream":                 {"get"},

		// Streamable HTTP MCP
		"/mcp": {"post"},
	}

	for path, methods := range required {
		item, ok := paths[path].(map[string]any)
		if !ok {
			t.Errorf("missing required path %q", path)
			continue
		}
		for _, method := range methods {
			if _, ok := item[method].(map[string]any); !ok {
				t.Errorf("path %q missing HTTP method %q", path, method)
			}
		}
	}
}

func TestOpenAPIRequiredComponentsRefsAndUniqueOperationIDs(t *testing.T) {
	raw, err := OpenAPIJSON()
	if err != nil {
		t.Fatalf("OpenAPIJSON failed: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal OpenAPIJSON: %v", err)
	}

	components, ok := doc["components"].(map[string]any)
	if !ok {
		t.Fatal("missing components")
	}
	schemasMap, ok := components["schemas"].(map[string]any)
	if !ok {
		t.Fatal("missing components.schemas")
	}

	requiredSchemas := []string{
		"ToolDefinition",
		"ToolImportResult",
		"AutonomyPolicy",
		"Proposal",
		"CutSimResult",
		"FeedOptimizeResult",
		"CamCraftContext",
		"FAIReport",
		"VisualCheckpoint",
	}
	for _, name := range requiredSchemas {
		if _, ok := schemasMap[name].(map[string]any); !ok {
			t.Errorf("missing required component schema %q", name)
		}
	}

	// Verify ToolDefinition includes threadmill.
	toolProps := schemasMap["ToolDefinition"].(map[string]any)["properties"].(map[string]any)
	toolKinds := toStringSlice(toolProps["kind"].(map[string]any)["enum"])
	if !slices.Contains(toolKinds, "threadmill") {
		t.Fatalf("ToolDefinition.kind enum missing threadmill: %v", toolKinds)
	}

	// Verify AutonomyPolicy includes all 5 levels.
	autonomyProps := schemasMap["AutonomyPolicy"].(map[string]any)["properties"].(map[string]any)
	levels := toStringSlice(autonomyProps["level"].(map[string]any)["enum"])
	for _, want := range []string{"observe", "propose", "supervised_probe", "supervised_run", "autonomous"} {
		if !slices.Contains(levels, want) {
			t.Fatalf("AutonomyPolicy.level enum missing %q: %v", want, levels)
		}
	}

	// Verify VisualCheckpoint includes all 6 stages.
	visionProps := schemasMap["VisualCheckpoint"].(map[string]any)["properties"].(map[string]any)
	stages := toStringSlice(visionProps["stage"].(map[string]any)["enum"])
	for _, want := range []string{"pre_probe", "post_tool_change", "pre_start", "mid_cut", "completed", "manual"} {
		if !slices.Contains(stages, want) {
			t.Fatalf("VisualCheckpoint.stage enum missing %q: %v", want, stages)
		}
	}

	// Verify every $ref across the entire document resolves to components.schemas.
	var walkRefs func(node any)
	walkRefs = func(node any) {
		switch v := node.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				const prefix = "#/components/schemas/"
				if !strings.HasPrefix(ref, prefix) {
					t.Errorf("unexpected $ref format %q", ref)
				} else {
					target := strings.TrimPrefix(ref, prefix)
					if _, exists := schemasMap[target]; !exists {
						t.Errorf("broken $ref target %q", ref)
					}
				}
			}
			for _, child := range v {
				walkRefs(child)
			}
		case []any:
			for _, child := range v {
				walkRefs(child)
			}
		}
	}
	walkRefs(doc)

	// Verify all operationIds are non-empty and unique.
	seenOpIDs := map[string]string{}
	paths := doc["paths"].(map[string]any)
	for path, rawItem := range paths {
		item := rawItem.(map[string]any)
		for method, rawOp := range item {
			opObj, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			opID, _ := opObj["operationId"].(string)
			if opID == "" {
				t.Errorf("%s %s missing operationId", strings.ToUpper(method), path)
				continue
			}
			if prev, dup := seenOpIDs[opID]; dup {
				t.Errorf("duplicate operationId %q on %s %s (previously %s)", opID, strings.ToUpper(method), path, prev)
			}
			seenOpIDs[opID] = strings.ToUpper(method) + " " + path
		}
	}

	// Verify OpenAPISpec returns a fresh map on each call.
	a := OpenAPISpec()
	a["openapi"] = "mutated"
	b := OpenAPISpec()
	if got, _ := b["openapi"].(string); got != "3.1.0" {
		t.Fatalf("OpenAPISpec returned shared mutable state: got %q", got)
	}
}

func toStringSlice(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
