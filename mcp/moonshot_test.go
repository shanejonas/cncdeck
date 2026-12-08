package mcp_test

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cncdeck/carvera"
	"cncdeck/mcp"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func TestMCPMoonshotRegistrationAndResources(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	srv := mcp.NewServer(c, "")

	resps := callStdio(t, srv,
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"},
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "resources/list"},
	)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}

	var toolList struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resps[0].Result, &toolList); err != nil {
		t.Fatal(err)
	}
	toolNames := make(map[string]bool, len(toolList.Tools))
	for _, td := range toolList.Tools {
		toolNames[td.Name] = true
		if td.InputSchema["type"] != "object" {
			t.Fatalf("tool %s missing object inputSchema", td.Name)
		}
	}

	wantTools := []string{
		"optimize_gcode_feeds",
		"simulate_op2_flip",
		"rotate_gcode_xy",
		"export_camcraft_context",
		"capture_visual_checkpoint",
		"list_visual_checkpoints",
	}
	for _, want := range wantTools {
		if !toolNames[want] {
			t.Fatalf("missing moonshot MCP tool %q", want)
		}
	}

	var resList struct {
		Resources []struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(resps[1].Result, &resList); err != nil {
		t.Fatal(err)
	}
	resURIs := make(map[string]string, len(resList.Resources))
	for _, rd := range resList.Resources {
		resURIs[rd.URI] = rd.MimeType
	}
	for _, uri := range []string{"cncdeck://camcraft/context", "cncdeck://vision/checkpoints"} {
		if resURIs[uri] != "application/json" {
			t.Fatalf("missing or wrong mimeType for resource %q: %q", uri, resURIs[uri])
		}
		readResps := callStdio(t, srv, map[string]any{
			"jsonrpc": "2.0",
			"id":      10,
			"method":  "resources/read",
			"params":  map[string]any{"uri": uri},
		})
		if len(readResps) != 1 || readResps[0].Error != nil {
			t.Fatalf("resources/read %s failed: %+v", uri, readResps)
		}
		var content struct {
			Contents []struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"contents"`
		}
		if err := json.Unmarshal(readResps[0].Result, &content); err != nil {
			t.Fatal(err)
		}
		if len(content.Contents) != 1 || content.Contents[0].MimeType != "application/json" {
			t.Fatalf("unexpected resource content for %s: %+v", uri, content)
		}
		var parsed any
		if err := json.Unmarshal([]byte(content.Contents[0].Text), &parsed); err != nil {
			t.Fatalf("resource %s did not return valid JSON: %v", uri, err)
		}
	}
}

func TestMCPMoonshotOptimizeFeedAndOp2Flip(t *testing.T) {
	c := openSim(t, simulator.Faults{})
	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           1,
		Name:             "6mm 2F Carbide Endmill",
		Kind:             "endmill",
		DiameterMM:       6.0,
		FluteLengthMM:    18.0,
		StickoutMM:       25.0,
		Flutes:           2,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   30.0,
		Material:         "carbide",
	}); err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(c, "")

	aggressiveProg := strings.Join([]string{
		"G21 G90 G54",
		"T1 M6",
		"M3 S12000",
		"G0 Z10",
		"G0 X20 Y20",
		"G1 Z-2.0 F150",
		"G1 X70 Y20 F1200",
		"G0 Z10",
		"M5",
	}, "\n") + "\n"

	tr, _ := callTool(t, srv, "optimize_gcode_feeds", map[string]any{
		"gcode":               aggressiveProg,
		"material":            "aluminum_6061",
		"max_cutting_force_n": 18.0,
		"cell_mm":             1.0,
	})
	if tr.IsError {
		t.Fatalf("optimize_gcode_feeds failed: %s", tr.Content[0].Text)
	}
	var optRes workspace.FeedOptimizeResult
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &optRes); err != nil {
		t.Fatal(err)
	}
	if optRes.SlowedLines == 0 || !(optRes.OptimizedPeakForceN < optRes.OriginalPeakForceN) {
		t.Fatalf("expected optimize_gcode_feeds to reduce peak force: before=%.2f after=%.2f slowed=%d",
			optRes.OriginalPeakForceN, optRes.OptimizedPeakForceN, optRes.SlowedLines)
	}

	setup, err := c.Workspace()
	if err != nil {
		t.Fatal(err)
	}
	halfDepth := math.Round((setup.Stock.Size[2]*0.5+1.5)*1000) / 1000
	flippedY := math.Round((setup.Stock.Size[1]-30.0)*1000) / 1000
	depthBytes, _ := json.Marshal(halfDepth)
	yBytes, _ := json.Marshal(flippedY)

	op1 := "G21 G90 G54\nT1 M6\nM3 S12000\nG0 Z10\nG0 X30 Y30\nG1 Z-" + string(depthBytes) + " F120\nG1 X55 Y30 F400\nG0 Z10\nM5\n"
	op2 := "G21 G90 G54\nT1 M6\nM3 S12000\nG0 Z10\nG0 X30 Y" + string(yBytes) + "\nG1 Z-" + string(depthBytes) + " F120\nG1 X55 Y" + string(yBytes) + " F400\nG0 Z10\nM5\n"

	tr, _ = callTool(t, srv, "simulate_op2_flip", map[string]any{
		"op1_gcode": op1,
		"op2_gcode": op2,
		"flip_axis": "X",
		"material":  "aluminum_6061",
		"cell_mm":   1.5,
	})
	if tr.IsError {
		t.Fatalf("simulate_op2_flip failed: %s", tr.Content[0].Text)
	}
	var op2Resp struct {
		Op1     workspace.CutSimResult  `json:"op1"`
		Flipped workspace.TwoSidedStock `json:"flipped"`
		Op2     workspace.Op2SimResult  `json:"op2"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &op2Resp); err != nil {
		t.Fatal(err)
	}
	if op2Resp.Flipped.FlippedAxis != "X" || op2Resp.Op2.ThroughCutCells <= 0 {
		t.Fatalf("expected flipped X axis and breakthrough cells > 0, got axis=%q through=%d",
			op2Resp.Flipped.FlippedAxis, op2Resp.Op2.ThroughCutCells)
	}
}

func TestMCPMoonshotRotateCamCraftAndVision(t *testing.T) {
	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0xFF, 0xD9}
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(fakeJPEG)
	}))
	defer camSrv.Close()

	c := openSim(t, simulator.Faults{})
	if _, err := c.UpsertTool(carvera.ToolDefinition{
		Number:           1,
		Name:             "3.175mm 2F Endmill",
		Kind:             "endmill",
		DiameterMM:       3.175,
		FluteLengthMM:    12.0,
		StickoutMM:       22.0,
		Flutes:           2,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   28.0,
		Material:         "carbide",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. rotate_gcode_xy
	srv := mcp.NewServer(c, camSrv.URL)
	tr, payload := callTool(t, srv, "rotate_gcode_xy", map[string]any{
		"gcode":         "G21 G90 G17\nG0 X10 Y0\nG1 X20 Y0 F500\n",
		"origin_x":      0.0,
		"origin_y":      0.0,
		"angle_degrees": 90.0,
	})
	if tr.IsError {
		t.Fatalf("rotate_gcode_xy failed: %s", tr.Content[0].Text)
	}
	prog, _ := payload["program"].(string)
	if !strings.Contains(prog, "X0.0000 Y10.0000") || !strings.Contains(prog, "X0.0000 Y20.0000") {
		t.Fatalf("unexpected rotated program:\n%s", prog)
	}

	// 2. export_camcraft_context (read-only)
	tr, payload = callTool(t, srv, "export_camcraft_context", map[string]any{})
	if tr.IsError {
		t.Fatalf("export_camcraft_context (read-only) failed: %s", tr.Content[0].Text)
	}
	if payload["machine_mch"] == nil || payload["tools_camtools"] == nil {
		t.Fatalf("expected machine_mch and tools_camtools in read-only export: %+v", payload)
	}
	if stlBytes, ok := payload["fixtures_stl_bytes"].(float64); !ok || stlBytes < 84 {
		t.Fatalf("expected fixtures_stl_bytes >= 84, got %v", payload["fixtures_stl_bytes"])
	}

	// 3. export_camcraft_context (write bundle to out_dir)
	outDir := filepath.Join(t.TempDir(), "camcraft-bundle")
	tr, payload = callTool(t, srv, "export_camcraft_context", map[string]any{
		"out_dir": outDir,
	})
	if tr.IsError {
		t.Fatalf("export_camcraft_context (out_dir) failed: %s", tr.Content[0].Text)
	}
	written, ok := payload["written_paths"].([]any)
	if !ok || len(written) != 4 {
		t.Fatalf("expected 4 written bundle files, got %v", payload["written_paths"])
	}
	for _, rawPath := range written {
		p, _ := rawPath.(string)
		if info, err := os.Stat(p); err != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty exported file %q: err=%v", p, err)
		}
	}

	// 4. capture_visual_checkpoint without camera configured returns error
	srvNoCam := mcp.NewServer(c, "")
	tr, _ = callTool(t, srvNoCam, "capture_visual_checkpoint", map[string]any{"stage": "pre_start"})
	if !tr.IsError {
		t.Fatalf("expected error when camera URL is not configured")
	}

	// 5. capture_visual_checkpoint and list_visual_checkpoints with camera configured
	tr, _ = callTool(t, srv, "capture_visual_checkpoint", map[string]any{
		"stage":  "pre_start",
		"job_id": "job-mcp-1",
		"notes":  "Captured via MCP",
	})
	if tr.IsError {
		t.Fatalf("capture_visual_checkpoint failed: %s", tr.Content[0].Text)
	}
	var cp carvera.VisualCheckpoint
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &cp); err != nil {
		t.Fatal(err)
	}
	if cp.ID == "" || cp.JobID != "job-mcp-1" || cp.Stage != "pre_start" {
		t.Fatalf("unexpected checkpoint: %+v", cp)
	}

	tr, _ = callTool(t, srv, "list_visual_checkpoints", map[string]any{
		"job_id": "job-mcp-1",
		"limit":  5,
	})
	if tr.IsError {
		t.Fatalf("list_visual_checkpoints failed: %s", tr.Content[0].Text)
	}
	var list []carvera.VisualCheckpoint
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != cp.ID {
		t.Fatalf("expected 1 checkpoint in list_visual_checkpoints, got %+v", list)
	}

	// 6. cncdeck://vision/checkpoints resource now includes the captured checkpoint
	readResps := callStdio(t, srv, map[string]any{
		"jsonrpc": "2.0",
		"id":      20,
		"method":  "resources/read",
		"params":  map[string]any{"uri": "cncdeck://vision/checkpoints"},
	})
	if len(readResps) != 1 || readResps[0].Error != nil {
		t.Fatalf("resources/read cncdeck://vision/checkpoints failed: %+v", readResps)
	}
	var resContent struct {
		Contents []struct {
			Text string `json:"text"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(readResps[0].Result, &resContent); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resContent.Contents[0].Text, cp.ID) {
		t.Fatalf("expected checkpoint ID %s in cncdeck://vision/checkpoints resource", cp.ID)
	}
}
