package carvera

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"cncdeck/simulator"
)

func buildTestZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImportFusion360ZipAndGeometryMapping(t *testing.T) {
	c := machine(t, simulator.Faults{})

	longDesc := strings.Repeat("A", 95)
	fusionJSON := `{
		"data": [
			{
				"description": "1/8 in 2F Flat End Mill",
				"product-id": "MKR-EM-3175",
				"vendor": "Makera",
				"type": "flat end mill",
				"unit": "inches",
				"BMC": "tungsten carbide",
				"geometry": { "DC": 0.125, "LCF": 0.5, "LB": 0.875, "NOF": 2 },
				"holder": { "segments": [{ "lower-diameter": 0.625, "upper-diameter": 0.625, "height": 1.0 }] },
				"post-process": { "number": 1, "comment": "Aluminum" }
			},
			{
				"description": "4mm Ball End Mill",
				"type": "ball end mill",
				"unit": "millimeters",
				"BMC": "carbide",
				"geometry": { "DC": 4.0, "LCF": 12.0, "OAL": 40.0, "NOF": 2, "RE": 0 },
				"post-process": { "number": 2 }
			},
			{
				"description": "90 deg Chamfer Mill",
				"type": "chamfer mill",
				"unit": "millimeters",
				"BMC": "carbide",
				"geometry": { "DC": 6.0, "LCF": 4.0, "TA": 45, "NOF": 0 },
				"post-process": { "number": 3 }
			},
			{
				"description": "30 deg V-Bit Engraving",
				"type": "engraving",
				"unit": "millimeters",
				"BMC": "carbide",
				"geometry": { "DC": 3.175, "LCF": 8.0, "TA": 15, "NOF": 1 },
				"post-process": { "number": 4 }
			},
			{
				"description": "3mm Twist Drill",
				"type": "drill",
				"unit": "millimeters",
				"BMC": "hss",
				"geometry": { "DC": 3.0, "LCF": 15.0, "LB": 24.0, "NOF": 2, "SIG": 135 },
				"post-process": { "number": 5 }
			},
			{
				"description": "2mm Default Angle Drill",
				"type": "drill",
				"unit": "millimeters",
				"BMC": "cobalt",
				"geometry": { "DC": 2.0, "LCF": 10.0, "NOF": 2 },
				"post-process": { "number": 6 }
			},
			{
				"description": "M4-M8 Single Form Thread Mill",
				"type": "thread mill",
				"unit": "millimeters",
				"BMC": "carbide",
				"geometry": { "DC": 3.175, "LCF": 10.0, "LB": 22.0, "NOF": 3, "TPN": 0.5, "TPX": 1.25, "NT": 1, "thread-profile-angle": 60 },
				"post-process": { "number": 7 }
			},
			{
				"description": "` + longDesc + `",
				"type": "face mill",
				"unit": "millimeters",
				"BMC": "ceramic",
				"geometry": { "DC": 20.0, "LCF": 8.0, "NOF": 4 },
				"post-process": { "number": 8 }
			},
			{
				"description": "3D Touch Probe",
				"type": "probe",
				"unit": "millimeters",
				"geometry": { "DC": 2.0 },
				"post-process": { "number": 99 }
			},
			{
				"description": "ER11 Collet Holder",
				"type": "holder",
				"unit": "millimeters"
			},
			{
				"description": "5W Diode Laser",
				"type": "laser",
				"unit": "millimeters"
			},
			{
				"description": "Waterjet Nozzle",
				"type": "waterjet",
				"unit": "millimeters"
			},
			{
				"description": "Plasma Torch",
				"type": "plasma",
				"unit": "millimeters"
			}
		]
	}`

	zipBytes := buildTestZip(t, map[string][]byte{
		"tools.json": []byte(fusionJSON),
	})

	res, err := c.ImportTools(ToolImportRequest{
		Data:     zipBytes,
		Filename: "makera.tools",
	})
	if err != nil {
		t.Fatalf("ImportTools(fusion zip) failed: %v", err)
	}
	if res.Format != "fusion360-tools" {
		t.Fatalf("format = %q, want fusion360-tools", res.Format)
	}
	if res.Imported != 8 || res.Created != 8 || res.Skipped != 5 || len(res.Warnings) != 5 {
		t.Fatalf("unexpected summary: %+v", res)
	}

	// Verify imperial conversion on T1.
	t1, err := c.GetTool(1)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(t1.DiameterMM-3.175) > 1e-4 || math.Abs(t1.FluteLengthMM-12.7) > 1e-4 || math.Abs(t1.StickoutMM-22.225) > 1e-4 {
		t.Fatalf("T1 inch conversion mismatch: %+v", t1)
	}
	if math.Abs(t1.HolderDiameterMM-15.875) > 1e-4 || math.Abs(t1.HolderLengthMM-25.4) > 1e-4 {
		t.Fatalf("T1 holder inch conversion mismatch: %+v", t1)
	}
	if t1.Material != "carbide" || !strings.Contains(t1.Notes, "Makera") || !strings.Contains(t1.Notes, "MKR-EM-3175") {
		t.Fatalf("T1 metadata mismatch: %+v", t1)
	}

	// Verify ballnose default CornerRadiusMM = DC/2 and OAL*0.6 stickout fallback on T2.
	t2, err := c.GetTool(2)
	if err != nil {
		t.Fatal(err)
	}
	if t2.Kind != "ballnose" || t2.CornerRadiusMM != 2.0 || t2.StickoutMM != 24.0 {
		t.Fatalf("T2 ballnose mismatch: %+v", t2)
	}

	// Verify chamfer TA*2 = 90 and NOF default 2 on T3.
	t3, err := c.GetTool(3)
	if err != nil {
		t.Fatal(err)
	}
	if t3.Kind != "chamfer" || t3.TipAngleDeg != 90.0 || t3.Flutes != 2 || t3.StickoutMM != 10.0 {
		t.Fatalf("T3 chamfer mismatch: %+v", t3)
	}

	// Verify engraving -> vbit and TA*2 = 30 on T4.
	t4, err := c.GetTool(4)
	if err != nil {
		t.Fatal(err)
	}
	if t4.Kind != "vbit" || t4.TipAngleDeg != 30.0 {
		t.Fatalf("T4 engraving mismatch: %+v", t4)
	}

	// Verify drills SIG=135 and fallback 118 on T5 and T6.
	t5, _ := c.GetTool(5)
	t6, _ := c.GetTool(6)
	if t5.Kind != "drill" || t5.TipAngleDeg != 135.0 || t5.Material != "hss" {
		t.Fatalf("T5 drill mismatch: %+v", t5)
	}
	if t6.Kind != "drill" || t6.TipAngleDeg != 118.0 || t6.Material != "hss" {
		t.Fatalf("T6 drill mismatch: %+v", t6)
	}

	// Verify threadmill TPN/TPX/NT/thread-profile-angle on T7.
	t7, _ := c.GetTool(7)
	if t7.Kind != "threadmill" || t7.PitchMinMM != 0.5 || t7.PitchMM != 1.25 || !t7.SingleForm || t7.TipAngleDeg != 60.0 {
		t.Fatalf("T7 threadmill mismatch: %+v", t7)
	}

	// Verify long name truncation to 80 runes on T8.
	t8, _ := c.GetTool(8)
	if t8.Kind != "facemill" || len(t8.Name) != 80 || t8.Material != "ceramic" {
		t.Fatalf("T8 facemill mismatch: %+v", t8)
	}

	// Built-in probes T0 and T999990 must remain intact.
	if _, err := c.GetTool(0); err != nil {
		t.Fatalf("built-in T0 missing: %v", err)
	}
	if _, err := c.GetTool(999990); err != nil {
		t.Fatalf("built-in T999990 missing: %v", err)
	}
}

func TestImportFusion360RawJSONAndZipDecompressionLimit(t *testing.T) {
	c := machine(t, simulator.Faults{})

	// Raw Fusion 360 JSON without ZIP wrapper.
	rawJSON := `{"data":[{"description":"6mm Flat","type":"flat end mill","unit":"mm","BMC":"carbide","geometry":{"DC":6,"LCF":16,"LB":28,"NOF":3},"post-process":{"number":10}}]}`
	res, err := c.ImportTools(ToolImportRequest{Content: rawJSON})
	if err != nil {
		t.Fatalf("ImportTools(fusion raw json) failed: %v", err)
	}
	if res.Format != "fusion360-json" || res.Imported != 1 {
		t.Fatalf("unexpected raw fusion result: %+v", res)
	}

	// Oversized decompressed tools.json inside ZIP (> 4 MiB) must be rejected.
	huge := bytes.Repeat([]byte(" "), maxToolImportBytes+1024)
	hugeZip := buildTestZip(t, map[string][]byte{"tools.json": huge})
	if _, err := c.ImportTools(ToolImportRequest{Data: hugeZip}); err == nil {
		t.Fatal("expected error for oversized decompressed tools.json in ZIP")
	}

	// ZIP without tools.json must be rejected.
	noToolsZip := buildTestZip(t, map[string][]byte{"readme.txt": []byte("hello")})
	if _, err := c.ImportTools(ToolImportRequest{Data: noToolsZip}); err == nil {
		t.Fatal("expected error for ZIP without tools.json")
	}
}

func TestExportAndImportCamToolsRoundTrip(t *testing.T) {
	src := machine(t, simulator.Faults{})

	seed := []ToolDefinition{
		{Number: 1, Name: "3.175mm 2F Flat", Kind: "endmill", DiameterMM: 3.175, FluteLengthMM: 12, StickoutMM: 22, Flutes: 2, HolderDiameterMM: 16, HolderLengthMM: 25, Material: "carbide"},
		{Number: 2, Name: "4mm Ballnose", Kind: "ballnose", DiameterMM: 4.0, FluteLengthMM: 10, StickoutMM: 20, Flutes: 2, CornerRadiusMM: 2.0, HolderDiameterMM: 16, HolderLengthMM: 25, Material: "carbide"},
		{Number: 3, Name: "90deg Chamfer", Kind: "chamfer", DiameterMM: 6.0, FluteLengthMM: 4, StickoutMM: 18, Flutes: 2, TipAngleDeg: 90, HolderDiameterMM: 16, HolderLengthMM: 25, Material: "carbide"},
		{Number: 4, Name: "3mm Drill", Kind: "drill", DiameterMM: 3.0, FluteLengthMM: 16, StickoutMM: 26, Flutes: 2, TipAngleDeg: 118, HolderDiameterMM: 16, HolderLengthMM: 25, Material: "hss"},
		{Number: 5, Name: "M5 Single Threadmill", Kind: "threadmill", DiameterMM: 3.5, FluteLengthMM: 10, StickoutMM: 22, Flutes: 3, PitchMM: 0.8, TipAngleDeg: 60, SingleForm: true, HolderDiameterMM: 16, HolderLengthMM: 25, Material: "carbide"},
	}
	for _, tool := range seed {
		if _, err := src.UpsertTool(tool); err != nil {
			t.Fatal(err)
		}
	}

	data, ct, fname, err := src.ExportTools("camtools")
	if err != nil {
		t.Fatalf("ExportTools(camtools) failed: %v", err)
	}
	if ct != "application/json" || fname != "cncdeck-tools.camtools" {
		t.Fatalf("unexpected export headers: ct=%q fname=%q", ct, fname)
	}

	dst := machine(t, simulator.Faults{})
	res, err := dst.ImportTools(ToolImportRequest{Data: data, Filename: fname})
	if err != nil {
		t.Fatalf("ImportTools(camtools) failed: %v", err)
	}
	if res.Format != "camcraft-tools" || res.Imported != len(seed) || res.Skipped != 0 {
		t.Fatalf("unexpected camtools import result: %+v", res)
	}

	for _, want := range seed {
		got, err := dst.GetTool(want.Number)
		if err != nil {
			t.Fatalf("missing T%d after camtools round-trip: %v", want.Number, err)
		}
		if got.Name != want.Name || got.Kind != want.Kind || got.DiameterMM != want.DiameterMM ||
			got.FluteLengthMM != want.FluteLengthMM || got.StickoutMM != want.StickoutMM ||
			got.Flutes != want.Flutes || got.CornerRadiusMM != want.CornerRadiusMM ||
			got.PitchMM != want.PitchMM || got.TipAngleDeg != want.TipAngleDeg ||
			got.SingleForm != want.SingleForm || got.Material != want.Material {
			t.Fatalf("T%d round-trip mismatch:\ngot:  %+v\nwant: %+v", want.Number, got, want)
		}
	}

	// Also verify inch-unit .camtools and "T<num> - " prefix stripping + single_form_threadmill alias.
	inchCamTools := `{
		"format": "camcraft-tools",
		"version": 1,
		"units": "in",
		"tools": [
			{
				"name": "T12 - 1/4 Single Threadmill",
				"number": 12,
				"definition": {
					"kind": "single_form_threadmill",
					"diameter": 0.25,
					"flute_len": 0.5,
					"shank_len": 0.5,
					"flutes": 3,
					"pitch": 0.05,
					"tip_angle": 60,
					"holder_d": 0.75,
					"holder_len": 1.0,
					"tool_material": "carbide"
				}
			}
		]
	}`
	resInch, err := dst.ImportTools(ToolImportRequest{Content: inchCamTools})
	if err != nil {
		t.Fatalf("ImportTools(inch camtools) failed: %v", err)
	}
	if resInch.Imported != 1 {
		t.Fatalf("expected 1 imported inch camtool, got %+v", resInch)
	}
	t12, _ := dst.GetTool(12)
	if t12.Name != "1/4 Single Threadmill" || t12.Kind != "threadmill" || !t12.SingleForm || math.Abs(t12.DiameterMM-6.35) > 1e-4 || math.Abs(t12.StickoutMM-25.4) > 1e-4 {
		t.Fatalf("T12 inch camtools mismatch: %+v", t12)
	}
}

func TestExportAndImportCNCDeckJSONAndCSV(t *testing.T) {
	src := machine(t, simulator.Faults{})
	t1 := ToolDefinition{
		Number: 1, Name: "3mm Rougher", Kind: "endmill",
		DiameterMM: 3.0, FluteLengthMM: 10, StickoutMM: 22, Flutes: 3,
		CornerRadiusMM: 0.2, HolderDiameterMM: 16, HolderLengthMM: 25,
		Material: "carbide", Notes: "Alu, 6061",
	}
	if _, err := src.UpsertTool(t1); err != nil {
		t.Fatal(err)
	}

	// CNCdeck JSON round-trip.
	jsonBytes, ct, fname, err := src.ExportTools("json")
	if err != nil {
		t.Fatal(err)
	}
	if ct != "application/json" || fname != "cncdeck-tools.json" {
		t.Fatalf("unexpected json export headers: %q %q", ct, fname)
	}
	var env map[string]any
	if err := json.Unmarshal(jsonBytes, &env); err != nil || env["format"] != "cncdeck-tools" {
		t.Fatalf("unexpected exported json envelope: %s", string(jsonBytes))
	}

	dstJSON := machine(t, simulator.Faults{})
	resJSON, err := dstJSON.ImportTools(ToolImportRequest{Data: jsonBytes})
	if err != nil {
		t.Fatalf("ImportTools(cncdeck json) failed: %v", err)
	}
	// T0 and T999990 are skipped with warnings; T1 is imported.
	if resJSON.Format != "cncdeck-json" || resJSON.Imported != 1 || resJSON.Skipped != 2 {
		t.Fatalf("unexpected cncdeck json import result: %+v", resJSON)
	}
	gotJSON, _ := dstJSON.GetTool(1)
	if gotJSON.Name != t1.Name || gotJSON.Notes != t1.Notes || gotJSON.CornerRadiusMM != 0.2 {
		t.Fatalf("CNCdeck JSON round-trip mismatch: %+v", gotJSON)
	}

	// Raw []ToolDefinition array import.
	arrBytes, _ := json.Marshal([]ToolDefinition{t1})
	dstArr := machine(t, simulator.Faults{})
	if resArr, err := dstArr.ImportTools(ToolImportRequest{Data: arrBytes}); err != nil || resArr.Imported != 1 {
		t.Fatalf("raw JSON array import failed: res=%+v err=%v", resArr, err)
	}

	// CSV round-trip.
	csvBytes, csvCT, csvName, err := src.ExportTools("csv")
	if err != nil {
		t.Fatal(err)
	}
	if csvCT != "text/csv; charset=utf-8" || csvName != "cncdeck-tools.csv" {
		t.Fatalf("unexpected csv export headers: %q %q", csvCT, csvName)
	}
	dstCSV := machine(t, simulator.Faults{})
	resCSV, err := dstCSV.ImportTools(ToolImportRequest{Data: csvBytes})
	if err != nil {
		t.Fatalf("ImportTools(csv) failed: %v", err)
	}
	if resCSV.Format != "csv" || resCSV.Imported != 1 || resCSV.Skipped != 0 {
		t.Fatalf("unexpected csv round-trip result: %+v", resCSV)
	}
	gotCSV, _ := dstCSV.GetTool(1)
	if gotCSV.Name != t1.Name || gotCSV.Notes != t1.Notes || gotCSV.DiameterMM != 3.0 {
		t.Fatalf("CSV round-trip mismatch: %+v", gotCSV)
	}

	// Flexible CSV headers with defaults filled.
	flexCSV := "tool_number,description,type,diameter,loc,comment\n" +
		"T9,Custom Bit,ballnose,4.0,12,Fine finish\n"
	resFlex, err := dstCSV.ImportTools(ToolImportRequest{Content: flexCSV})
	if err != nil {
		t.Fatalf("ImportTools(flex csv) failed: %v", err)
	}
	if resFlex.Imported != 1 {
		t.Fatalf("expected 1 flex csv tool, got %+v", resFlex)
	}
	t9, _ := dstCSV.GetTool(9)
	if t9.HolderDiameterMM != 16 || t9.HolderLengthMM != 25 || t9.StickoutMM != 20 || t9.Material != "carbide" || t9.Notes != "Fine finish" {
		t.Fatalf("flex CSV defaults mismatch: %+v", t9)
	}

	// Unsupported export format rejected.
	if _, _, _, err := src.ExportTools("xml"); err == nil {
		t.Fatal("expected error for unsupported export format")
	}
}

func TestImportNumberingModesAndByKindDecades(t *testing.T) {
	t.Run("preserve_and_auto_assign", func(t *testing.T) {
		c := machine(t, simulator.Faults{})

		// Missing/invalid number rejected when AutoAssignNumbers=false.
		_, err := c.ImportTools(ToolImportRequest{
			Tools: []ToolDefinition{
				{Number: 0, Name: "Unnumbered Endmill", Kind: "endmill", DiameterMM: 3, StickoutMM: 20},
			},
			Numbering:         "preserve",
			AutoAssignNumbers: false,
		})
		if err == nil {
			t.Fatal("expected error for unnumbered tool with AutoAssignNumbers=false")
		}

		// Duplicate number rejected when AutoAssignNumbers=false.
		_, err = c.ImportTools(ToolImportRequest{
			Tools: []ToolDefinition{
				{Number: 5, Name: "First T5", Kind: "endmill", DiameterMM: 3, StickoutMM: 20},
				{Number: 5, Name: "Dup T5", Kind: "endmill", DiameterMM: 4, StickoutMM: 20},
			},
			Numbering:         "preserve",
			AutoAssignNumbers: false,
		})
		if err == nil {
			t.Fatal("expected error for duplicate tool number with AutoAssignNumbers=false")
		}

		// AutoAssignNumbers=true assigns free slots without stealing explicit batch numbers.
		res, err := c.ImportTools(ToolImportRequest{
			Tools: []ToolDefinition{
				{Number: 0, Name: "Unnumbered", Kind: "endmill", DiameterMM: 3, StickoutMM: 20},
				{Number: 5, Name: "Explicit T5", Kind: "endmill", DiameterMM: 4, StickoutMM: 20},
				{Number: 5, Name: "Duplicate T5", Kind: "endmill", DiameterMM: 6, StickoutMM: 20},
			},
			Numbering:         "preserve",
			AutoAssignNumbers: true,
			StartNumber:       5,
		})
		if err != nil {
			t.Fatalf("preserve+auto-assign failed: %v", err)
		}
		if res.Imported != 3 || len(res.Warnings) != 2 {
			t.Fatalf("unexpected auto-assign result: %+v", res)
		}
		// Explicit T5 keeps 5; Unnumbered gets 6; Duplicate gets 7.
		got5, _ := c.GetTool(5)
		got6, _ := c.GetTool(6)
		got7, _ := c.GetTool(7)
		if got5.Name != "Explicit T5" || got6.Name != "Unnumbered" || got7.Name != "Duplicate T5" {
			t.Fatalf("unexpected slot assignments: T5=%q T6=%q T7=%q", got5.Name, got6.Name, got7.Name)
		}
	})

	t.Run("sequential_skip_existing", func(t *testing.T) {
		c := machine(t, simulator.Faults{})
		_, _ = c.UpsertTool(ToolDefinition{Number: 10, Name: "Occupied 10", Kind: "endmill", DiameterMM: 3, StickoutMM: 20, HolderDiameterMM: 16, HolderLengthMM: 25})
		_, _ = c.UpsertTool(ToolDefinition{Number: 11, Name: "Occupied 11", Kind: "endmill", DiameterMM: 3, StickoutMM: 20, HolderDiameterMM: 16, HolderLengthMM: 25})

		res, err := c.ImportTools(ToolImportRequest{
			Tools: []ToolDefinition{
				{Name: "Seq A", Kind: "endmill", DiameterMM: 3, StickoutMM: 20},
				{Name: "Seq B", Kind: "endmill", DiameterMM: 4, StickoutMM: 20},
			},
			Mode:        "skip_existing",
			Numbering:   "sequential",
			StartNumber: 10,
		})
		if err != nil {
			t.Fatalf("sequential skip_existing failed: %v", err)
		}
		if res.Created != 2 || res.Tools[0].Number != 12 || res.Tools[1].Number != 13 {
			t.Fatalf("expected T12 & T13, got: %+v", res.Tools)
		}
	})

	t.Run("by_kind_decades_and_overflow", func(t *testing.T) {
		c := machine(t, simulator.Faults{})
		tools := []ToolDefinition{
			{Name: "3.175mm Flat", Kind: "endmill", DiameterMM: 3.175, StickoutMM: 20},         // 1
			{Name: "6mm Flat", Kind: "endmill", DiameterMM: 6.0, StickoutMM: 24},               // 10
			{Name: "20mm Facemill", Kind: "facemill", DiameterMM: 20.0, StickoutMM: 25},        // 11
			{Name: "4mm Ballnose", Kind: "ballnose", DiameterMM: 4.0, StickoutMM: 20},          // 20
			{Name: "90deg Chamfer", Kind: "chamfer", DiameterMM: 6.0, StickoutMM: 20},          // 30
			{Name: "60deg V-Bit", Kind: "vbit", DiameterMM: 3.175, StickoutMM: 20},             // 31
			{Name: "3mm Drill", Kind: "drill", DiameterMM: 3.0, StickoutMM: 24},                // 40
			{Name: "M5 Threadmill", Kind: "threadmill", DiameterMM: 3.5, StickoutMM: 22},       // 50
			{Name: "PCB Isolation V-Bit", Kind: "vbit", DiameterMM: 0.2, StickoutMM: 18},       // 60
			{Name: "FR4 Corn Mill", Kind: "endmill", DiameterMM: 1.5, StickoutMM: 18},          // 62
			{Name: "Micro Endmill 0.8mm", Kind: "endmill", DiameterMM: 0.8, StickoutMM: 16},    // 63
			{Name: "PCB Drill 0.9mm", Kind: "drill", DiameterMM: 0.9, StickoutMM: 16},          // 70
		}
		res, err := c.ImportTools(ToolImportRequest{
			Tools:     tools,
			Numbering: "by_kind",
		})
		if err != nil {
			t.Fatalf("by_kind import failed: %v", err)
		}
		gotByName := map[string]int{}
		for _, td := range res.Tools {
			gotByName[td.Name] = td.Number
		}
		want := map[string]int{
			"3.175mm Flat":        1,
			"6mm Flat":            10,
			"20mm Facemill":       11,
			"4mm Ballnose":        20,
			"90deg Chamfer":       30,
			"60deg V-Bit":         31,
			"3mm Drill":           40,
			"M5 Threadmill":       50,
			"PCB Isolation V-Bit": 60,
			"FR4 Corn Mill":       62,
			"Micro Endmill 0.8mm": 63,
			"PCB Drill 0.9mm":     70,
		}
		for name, wantNum := range want {
			if gotByName[name] != wantNum {
				t.Errorf("%q got T%d, want T%d", name, gotByName[name], wantNum)
			}
		}

		// Overflow test: import 11 primary endmills into fresh controller -> 1..9 then 80, 81.
		c2 := machine(t, simulator.Faults{})
		var many []ToolDefinition
		for i := 0; i < 11; i++ {
			many = append(many, ToolDefinition{
				Name:       "Endmill",
				Kind:       "endmill",
				DiameterMM: 3.0,
				StickoutMM: 20,
			})
		}
		res2, err := c2.ImportTools(ToolImportRequest{Tools: many, Numbering: "by_kind"})
		if err != nil {
			t.Fatal(err)
		}
		if res2.Tools[8].Number != 9 || res2.Tools[9].Number != 80 || res2.Tools[10].Number != 81 {
			t.Fatalf("expected overflow into 80..81, got %d, %d, %d", res2.Tools[8].Number, res2.Tools[9].Number, res2.Tools[10].Number)
		}
	})
}

func TestImportModesCalibrationPreservationDryRunAndAtomicity(t *testing.T) {
	c := machine(t, simulator.Faults{})

	// Seed T1 and T2, record calibration and usage on T1.
	_, err := c.UpsertTool(ToolDefinition{Number: 1, Name: "Old T1", Kind: "endmill", DiameterMM: 3, StickoutMM: 20, HolderDiameterMM: 16, HolderLengthMM: 25})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.UpsertTool(ToolDefinition{Number: 2, Name: "Old T2", Kind: "endmill", DiameterMM: 4, StickoutMM: 20, HolderDiameterMM: 16, HolderLengthMM: 25})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RecordToolCalibration(1, -18.25); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordToolUsage(1, 320.5); err != nil {
		t.Fatal(err)
	}

	events, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	// 1. Dry run must not persist or publish an event.
	dry, err := c.ImportTools(ToolImportRequest{
		Tools: []ToolDefinition{
			{Number: 1, Name: "Updated T1", Kind: "endmill", DiameterMM: 3.175, StickoutMM: 22},
			{Number: 3, Name: "New T3", Kind: "ballnose", DiameterMM: 4, StickoutMM: 20},
		},
		Mode:   "merge",
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry run failed: %v", err)
	}
	if !dry.DryRun || dry.Created != 1 || dry.Updated != 1 || dry.Imported != 2 {
		t.Fatalf("unexpected dry run result: %+v", dry)
	}
	if _, err := c.GetTool(3); err == nil {
		t.Fatal("dry run should not have created T3")
	}
	select {
	case ev := <-events:
		t.Fatalf("dry run should not publish event, got %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}

	// 2. Merge mode updates T1 preserving TLO/calibration/usage, creates T3, keeps T2, emits event.
	merged, err := c.ImportTools(ToolImportRequest{
		Tools: []ToolDefinition{
			{Number: 1, Name: "Updated T1", Kind: "endmill", DiameterMM: 3.175, StickoutMM: 22},
			{Number: 3, Name: "New T3", Kind: "ballnose", DiameterMM: 4, StickoutMM: 20},
		},
		Mode: "merge",
	})
	if err != nil {
		t.Fatalf("merge import failed: %v", err)
	}
	if merged.Created != 1 || merged.Updated != 1 || merged.Deleted != 0 {
		t.Fatalf("unexpected merge result: %+v", merged)
	}
	t1, _ := c.GetTool(1)
	if t1.Name != "Updated T1" || t1.LastMeasuredTLO == nil || *t1.LastMeasuredTLO != -18.25 || t1.LastCalibratedAt == nil || t1.UsageSeconds != 320.5 || t1.JobCount != 1 {
		t.Fatalf("merge failed to preserve T1 calibration/usage: %+v", t1)
	}
	select {
	case ev := <-events:
		if ev.Kind != "tool_library" {
			t.Fatalf("expected tool_library event, got %q", ev.Kind)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for tool_library event")
	}

	// 3. skip_existing skips T1 and creates T4.
	skipped, err := c.ImportTools(ToolImportRequest{
		Tools: []ToolDefinition{
			{Number: 1, Name: "Ignored T1", Kind: "endmill", DiameterMM: 6, StickoutMM: 24},
			{Number: 4, Name: "New T4", Kind: "drill", DiameterMM: 3, StickoutMM: 24},
		},
		Mode: "skip_existing",
	})
	if err != nil {
		t.Fatalf("skip_existing failed: %v", err)
	}
	if skipped.Created != 1 || skipped.Skipped != 1 || skipped.Updated != 0 {
		t.Fatalf("unexpected skip_existing result: %+v", skipped)
	}
	t1AfterSkip, _ := c.GetTool(1)
	if t1AfterSkip.Name != "Updated T1" {
		t.Fatalf("skip_existing overwrote T1: %+v", t1AfterSkip)
	}

	// 4. Atomic failure: invalid tool #2 prevents tool #1 from persisting.
	_, err = c.ImportTools(ToolImportRequest{
		Tools: []ToolDefinition{
			{Number: 20, Name: "Valid T20", Kind: "endmill", DiameterMM: 3, StickoutMM: 20},
			{Number: 21, Name: "Bad T21", Kind: "endmill", DiameterMM: 0.001, StickoutMM: 20},
		},
		Mode: "merge",
	})
	if err == nil {
		t.Fatal("expected validation error for Bad T21")
	}
	if _, err := c.GetTool(20); err == nil {
		t.Fatal("T20 should not have persisted when T21 failed validation")
	}

	// 5. Replace mode deletes old cutters (T1, T2, T3, T4 -> 3 deleted, T1 updated, T9 created) and keeps T0 & T999990.
	replaced, err := c.ImportTools(ToolImportRequest{
		Tools: []ToolDefinition{
			{Number: 1, Name: "Fresh T1", Kind: "endmill", DiameterMM: 3, StickoutMM: 20},
			{Number: 9, Name: "Fresh T9", Kind: "drill", DiameterMM: 2, StickoutMM: 18},
		},
		Mode: "replace",
	})
	if err != nil {
		t.Fatalf("replace failed: %v", err)
	}
	if replaced.Created != 1 || replaced.Updated != 1 || replaced.Deleted != 3 {
		t.Fatalf("unexpected replace counts: %+v", replaced)
	}
	all, _ := c.ListTools()
	if len(all) != 4 || all[0].Number != 0 || all[1].Number != 1 || all[2].Number != 9 || all[3].Number != 999990 {
		t.Fatalf("unexpected library after replace: %+v", all)
	}
	if all[1].LastMeasuredTLO != nil {
		t.Fatalf("replace mode should not carry over previous T1 TLO: %+v", all[1])
	}

	// 6. Reject >99 cutters and >4 MiB payload.
	tooMany := make([]ToolDefinition, 100)
	for i := range tooMany {
		tooMany[i] = ToolDefinition{Name: "Tool", Kind: "endmill", DiameterMM: 3, StickoutMM: 20}
	}
	if _, err := c.ImportTools(ToolImportRequest{Tools: tooMany, Numbering: "sequential"}); err == nil {
		t.Fatal("expected error importing 100 cutters")
	}
	if _, err := c.ImportTools(ToolImportRequest{Data: make([]byte, maxToolImportBytes+1)}); err == nil {
		t.Fatal("expected error for payload > 4 MiB")
	}
}
