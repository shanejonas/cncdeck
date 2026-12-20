// Package studio inspects the saved metadata in Makera Studio Z1 projects.
// It never decodes machine instructions or connects to a controller.
package studio

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxBytes is the largest .mks file Inspect accepts.
	MaxBytes    = 32 << 20
	maxMetadata = 1 << 20
)

// Report describes a single setup. StudioSeconds is the sum of saved estimates.
type Report struct {
	Machine       string      `json:"machine"`
	Stock         Stock       `json:"stock"`
	Operations    []Operation `json:"operations"`
	StudioSeconds float64     `json:"studio_seconds"`
	Warnings      []string    `json:"warnings"`
}

// Stock gives the uncut blank dimensions in millimetres.
type Stock struct {
	Material string  `json:"material"`
	X        float64 `json:"x_mm"`
	Y        float64 `json:"y_mm"`
	Z        float64 `json:"z_mm"`
}

// Operation describes a saved toolpath. All distances are in millimetres.
type Operation struct {
	Kind          string  `json:"kind"`
	Tool          int     `json:"tool"`
	ToolName      string  `json:"tool_name"`
	Diameter      float64 `json:"diameter_mm"`
	Feed          float64 `json:"feed_mm_min"`
	Plunge        float64 `json:"plunge_mm_min"`
	StepDown      float64 `json:"step_down_mm"`
	RPM           float64 `json:"rpm"`
	StartDepth    float64 `json:"start_depth_mm"`
	EndDepth      float64 `json:"end_depth_mm"`
	Objects       int     `json:"objects"`
	Tabs          int     `json:"tabs"`
	StudioSeconds float64 `json:"studio_seconds"`
}

// Pointers distinguish a missing field from an explicit zero in this format.
type project struct {
	Machine struct {
		ID string `json:"g_ID"`
	}
	Unit   *int  `json:"emUnit"`
	Rotary *bool `json:"b4DType"`
	Scheme int   `json:"emSchemeType"`
	Stock  struct {
		StockShape            int
		Length, Width, Height float64
		MaterialObj           struct{ MaterialSubcategoryName string }
	} `json:"stStockInfo"`
	Setups map[string]struct {
		Name   string
		Active bool
		Path   []path
	} `json:"lstCoordinate"`
}

type path struct {
	Type, ContourPosition *int
	State                 int `json:"emPathState"`
	Depth                 struct{ StartDepth, EndDepth *float64 }
	Tools                 []struct {
		ToolName                                         string
		ToolNumber                                       int
		Diameter                                         float64
		Feedrate, PlungeFeedrate, StepDown, SpindleSpeed float64
	}
	Count          int `json:"nSelectObjCount"`
	SelectedMeshes []string
	Paths          map[string][]string               `json:"gcodemeshuuidmap"`
	Tabs           []struct{ Length, Width float64 } `json:"support_tab_list"`
	ProcessingTime float64
}

// Inspect reads only makera.prj. The binary member must exist, but its geometry
// and correspondence to the saved paths cannot be verified from the metadata.
func Inspect(data []byte) (Report, error) {
	if len(data) == 0 || len(data) > MaxBytes {
		return Report{}, errors.New("expected a Studio project up to 32 MiB")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Report{}, fmt.Errorf("open Studio project: %w", err)
	}
	raw, err := readMetadata(archive)
	if err != nil {
		return Report{}, err
	}
	var doc struct{ Project project }
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Report{}, fmt.Errorf("read makera.prj: %w", err)
	}
	return doc.Project.inspect()
}

func readMetadata(archive *zip.Reader) ([]byte, error) {
	var meta, bin *zip.File
	for _, f := range archive.File {
		switch f.Name {
		case "makera.prj":
			if meta != nil {
				return nil, errors.New("duplicate makera.prj")
			}
			meta = f
		case "makera.bin":
			if bin != nil {
				return nil, errors.New("duplicate makera.bin")
			}
			bin = f
		}
	}
	if meta == nil || bin == nil || bin.UncompressedSize64 == 0 {
		return nil, errors.New("expected makera.prj and a nonempty makera.bin")
	}
	if meta.UncompressedSize64 > maxMetadata {
		return nil, errors.New("makera.prj exceeds 1 MiB")
	}
	f, err := meta.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxMetadata+1))
	if err != nil {
		return nil, fmt.Errorf("read makera.prj: %w", err)
	}
	if len(data) > maxMetadata || !utf8.Valid(data) {
		return nil, errors.New("expected UTF-8 makera.prj up to 1 MiB")
	}
	return data, nil
}

func validText(v string) bool {
	return len(v) <= 256 && strings.TrimSpace(v) != "" && strings.IndexFunc(v, unicode.IsControl) < 0
}

func (p project) validate() error {
	if p.Machine.ID != "Z1" || p.Unit == nil || *p.Unit != 0 || p.Rotary == nil || *p.Rotary || p.Scheme != 30 {
		return errors.New("expected a metric Makera Z1 Custom 3-Axis project")
	}
	s := p.Stock
	if s.StockShape != 1 || s.Length <= 0 || s.Width <= 0 || s.Height <= 0 || !validText(s.MaterialObj.MaterialSubcategoryName) {
		return errors.New("expected rectangular stock with material and positive X, Y and Z dimensions")
	}
	top := p.Setups["0"]
	if len(p.Setups) != 1 || !top.Active || top.Name != "TOP" || len(top.Path) == 0 {
		return errors.New("expected a single active top setup with saved operations")
	}
	return nil
}

func (p project) inspect() (Report, error) {
	if err := p.validate(); err != nil {
		return Report{}, err
	}
	s := p.Stock
	r := Report{
		Machine:  p.Machine.ID,
		Stock:    Stock{s.MaterialObj.MaterialSubcategoryName, s.Length, s.Width, s.Height},
		Warnings: []string{},
	}
	selected, generated := map[string]bool{}, map[string]bool{}
	for index, item := range p.Setups["0"].Path {
		op, err := item.operation()
		if err != nil {
			return Report{}, fmt.Errorf("operation %d: %w", index+1, err)
		}
		if op.Objects > 1 || len(item.Paths["0"]) > 1 {
			r.Warnings = append(r.Warnings, fmt.Sprintf("Operation %d groups multiple features. Studio can undercount their time.", index+1))
		}
		duplicateSelection := repeated(selected, item.SelectedMeshes)
		if repeated(generated, item.Paths["0"]) || duplicateSelection {
			r.Warnings = append(r.Warnings, fmt.Sprintf("Operation %d repeats a feature or path. Check the selection.", index+1))
		}
		if op.EndDepth > s.Height {
			r.Warnings = append(r.Warnings, fmt.Sprintf("Operation %d extends below the stock. Check the backing and clearance.", index+1))
		}
		r.Operations = append(r.Operations, op)
		r.StudioSeconds += op.StudioSeconds
	}
	if math.IsInf(r.StudioSeconds, 1) {
		return Report{}, errors.New("total Studio time exceeds numeric range")
	}
	return r, nil
}

func repeated(seen map[string]bool, ids []string) bool {
	duplicate := false
	for _, id := range ids {
		if seen[id] {
			duplicate = true
		}
		seen[id] = true
	}
	return duplicate
}

func (p path) kind() string {
	switch {
	case p.Type == nil:
		return ""
	case *p.Type == 0:
		return "pocket"
	case *p.Type != 1 || p.ContourPosition == nil:
		return ""
	case *p.ContourPosition == 0:
		return "outside contour"
	case *p.ContourPosition == 1:
		return "inside contour"
	}
	return ""
}

func (p path) validateGeometry() error {
	if p.Count <= 0 || p.Count != len(p.SelectedMeshes) || len(p.Paths) != 1 || len(p.Paths["0"]) == 0 {
		return errors.New("missing or inconsistent geometry references")
	}
	for _, ids := range [][]string{p.SelectedMeshes, p.Paths["0"]} {
		for _, id := range ids {
			if !validText(id) {
				return errors.New("invalid geometry reference")
			}
		}
	}
	for _, tab := range p.Tabs {
		if tab.Length <= 0 || tab.Width <= 0 {
			return errors.New("invalid support tab dimensions")
		}
	}
	return nil
}

func (p path) operation() (Operation, error) {
	if p.State != 1 || p.ProcessingTime <= 0 {
		return Operation{}, errors.New("regenerate the path and save its time")
	}
	if err := p.validateGeometry(); err != nil {
		return Operation{}, err
	}
	start, end := p.Depth.StartDepth, p.Depth.EndDepth
	if start == nil || end == nil || *start < 0 || *end <= *start {
		return Operation{}, errors.New("missing or invalid depth")
	}
	if p.kind() == "" {
		return Operation{}, errors.New("expected a pocket or an inside or outside contour")
	}
	if len(p.Tools) != 1 {
		return Operation{}, errors.New("expected one tool")
	}
	tool := p.Tools[0]
	if !validText(tool.ToolName) || tool.Diameter <= 0 || tool.ToolNumber < 1 {
		return Operation{}, errors.New("incomplete tool data")
	}
	if tool.Feedrate <= 0 || tool.PlungeFeedrate <= 0 || tool.StepDown <= 0 || tool.SpindleSpeed <= 0 {
		return Operation{}, errors.New("missing or invalid cutting parameters")
	}
	return Operation{
		Kind: p.kind(), Tool: tool.ToolNumber, ToolName: tool.ToolName, Diameter: tool.Diameter,
		Feed: tool.Feedrate, Plunge: tool.PlungeFeedrate, StepDown: tool.StepDown, RPM: tool.SpindleSpeed,
		StartDepth: *start, EndDepth: *end, Objects: p.Count, Tabs: len(p.Tabs),
		StudioSeconds: p.ProcessingTime,
	}, nil
}
