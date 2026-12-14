package carvera

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"cncdeck/workspace"
)

const toolLibrarySettingKey = "tool_library"

// ErrToolNotFound is returned when a requested tool number is not in the library.
var ErrToolNotFound = errors.New("tool not found in library")

// ToolDefinition describes a physical cutter or probe stored in the CNCdeck tool library.
type ToolDefinition struct {
	Number           int        `json:"number"`
	Name             string     `json:"name"`
	Kind             string     `json:"kind"`
	DiameterMM       float64    `json:"diameter_mm"`
	FluteLengthMM    float64    `json:"flute_length_mm"`
	StickoutMM       float64    `json:"stickout_mm"`
	Flutes           int        `json:"flutes"`
	CornerRadiusMM   float64    `json:"corner_radius_mm"`
	PitchMM          float64    `json:"pitch_mm,omitempty"`
	PitchMinMM       float64    `json:"pitch_min_mm,omitempty"`
	TipAngleDeg      float64    `json:"tip_angle_deg,omitempty"`
	SingleForm       bool       `json:"single_form,omitempty"`
	HolderDiameterMM float64    `json:"holder_diameter_mm"`
	HolderLengthMM   float64    `json:"holder_length_mm"`
	Material         string     `json:"material,omitempty"`
	Notes            string     `json:"notes,omitempty"`
	LastMeasuredTLO  *float64   `json:"last_measured_tlo_mm,omitempty"`
	LastCalibratedAt *time.Time `json:"last_calibrated_at,omitempty"`
	UsageSeconds     float64    `json:"usage_seconds"`
	JobCount         int        `json:"job_count"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

func validToolNumber(number int) bool {
	return number == 0 || (number >= 1 && number <= 99) || number == 999990
}

func validToolKind(kind string) bool {
	switch kind {
	case "endmill", "ballnose", "chamfer", "drill", "facemill", "vbit", "engraver", "threadmill", "probe_3d", "probe_z":
		return true
	}
	return false
}

func validToolMaterial(material string) bool {
	switch material {
	case "", "carbide", "hss", "diamond", "steel", "ceramic":
		return true
	}
	return false
}

func validateToolDefinition(def *ToolDefinition) error {
	if !validToolNumber(def.Number) {
		return errors.New("tool number must be 0 (wired Z probe), 1–99 (cutters), or 999990 (3D probe)")
	}
	def.Name = strings.TrimSpace(def.Name)
	nameLen := utf8.RuneCountInString(def.Name)
	if nameLen < 1 || nameLen > 80 {
		return errors.New("tool name must contain 1–80 characters")
	}
	if !validToolKind(def.Kind) {
		return fmt.Errorf("unsupported tool kind %q", def.Kind)
	}
	if !finite(def.DiameterMM) || def.DiameterMM < 0.05 || def.DiameterMM > 50 {
		return errors.New("diameter_mm must be between 0.05 and 50 mm")
	}
	if !finite(def.FluteLengthMM) || def.FluteLengthMM < 0 || def.FluteLengthMM > 100 {
		return errors.New("flute_length_mm must be between 0 and 100 mm")
	}
	if !finite(def.StickoutMM) || def.StickoutMM < 0.5 || def.StickoutMM > 150 {
		return errors.New("stickout_mm must be between 0.5 and 150 mm")
	}
	if def.Flutes < 0 || def.Flutes > 12 {
		return errors.New("flutes must be between 0 and 12")
	}
	if !finite(def.CornerRadiusMM) || def.CornerRadiusMM < 0 || def.CornerRadiusMM > 25 {
		return errors.New("corner_radius_mm must be between 0 and 25 mm")
	}
	if !finite(def.PitchMM) || def.PitchMM < 0 || def.PitchMM > 25 {
		return errors.New("pitch_mm must be between 0 and 25 mm")
	}
	if !finite(def.PitchMinMM) || def.PitchMinMM < 0 || def.PitchMinMM > 25 {
		return errors.New("pitch_min_mm must be between 0 and 25 mm")
	}
	if def.PitchMinMM > 0 && def.PitchMM > 0 && def.PitchMinMM > def.PitchMM {
		return errors.New("pitch_min_mm must not exceed pitch_mm")
	}
	if !finite(def.TipAngleDeg) || def.TipAngleDeg < 0 || def.TipAngleDeg > 180 {
		return errors.New("tip_angle_deg must be between 0 and 180 degrees")
	}
	if !finite(def.HolderDiameterMM) || def.HolderDiameterMM < 1 || def.HolderDiameterMM > 80 {
		return errors.New("holder_diameter_mm must be between 1 and 80 mm")
	}
	if !finite(def.HolderLengthMM) || def.HolderLengthMM < 1 || def.HolderLengthMM > 150 {
		return errors.New("holder_length_mm must be between 1 and 150 mm")
	}
	if !validToolMaterial(def.Material) {
		return fmt.Errorf("unsupported tool material %q", def.Material)
	}
	if utf8.RuneCountInString(def.Notes) > 500 {
		return errors.New("tool notes must be at most 500 characters")
	}
	if def.LastMeasuredTLO != nil && !finite(*def.LastMeasuredTLO) {
		return errors.New("last_measured_tlo_mm must be finite")
	}
	if !finite(def.UsageSeconds) || def.UsageSeconds < 0 {
		return errors.New("usage_seconds must be finite and non-negative")
	}
	if def.JobCount < 0 {
		return errors.New("job_count must be non-negative")
	}
	return nil
}

func cloneToolDefinition(def ToolDefinition) ToolDefinition {
	if def.LastMeasuredTLO != nil {
		v := *def.LastMeasuredTLO
		def.LastMeasuredTLO = &v
	}
	if def.LastCalibratedAt != nil {
		ts := *def.LastCalibratedAt
		def.LastCalibratedAt = &ts
	}
	return def
}

func defaultToolLibrary() map[int]ToolDefinition {
	return map[int]ToolDefinition{
		0: {
			Number:           0,
			Name:             "Wired Z Probe",
			Kind:             "probe_z",
			DiameterMM:       3.175,
			FluteLengthMM:    0,
			StickoutMM:       25,
			Flutes:           0,
			CornerRadiusMM:   0,
			HolderDiameterMM: 16,
			HolderLengthMM:   25,
			Material:         "steel",
			Notes:            "Default wired Z touch probe",
		},
		999990: {
			Number:           999990,
			Name:             "3D XYZ Probe",
			Kind:             "probe_3d",
			DiameterMM:       2.0,
			FluteLengthMM:    0,
			StickoutMM:       35,
			Flutes:           0,
			CornerRadiusMM:   1.0,
			HolderDiameterMM: 25,
			HolderLengthMM:   45,
			Material:         "steel",
			Notes:            "Default 3D XYZ probe with 2 mm ruby stylus tip",
		},
	}
}

func (c *Controller) loadToolLibraryLocked() (map[int]ToolDefinition, error) {
	var list []ToolDefinition
	err := c.store.setting(toolLibrarySettingKey, &list)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultToolLibrary(), nil
	}
	if err != nil {
		return nil, err
	}
	out := make(map[int]ToolDefinition, len(list))
	for _, t := range list {
		out[t.Number] = cloneToolDefinition(t)
	}
	return out, nil
}

func sortedTools(lib map[int]ToolDefinition) []ToolDefinition {
	out := make([]ToolDefinition, 0, len(lib))
	for _, t := range lib {
		out = append(out, cloneToolDefinition(t))
	}
	slices.SortFunc(out, func(a, b ToolDefinition) int {
		return a.Number - b.Number
	})
	return out
}

// ListTools returns all tools in the library sorted by tool number.
// If no library has been persisted yet, the default seed is returned without writing to storage.
func (c *Controller) ListTools() ([]ToolDefinition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lib, err := c.loadToolLibraryLocked()
	if err != nil {
		return nil, err
	}
	return sortedTools(lib), nil
}

// GetTool returns the definition for a single tool number.
func (c *Controller) GetTool(number int) (ToolDefinition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lib, err := c.loadToolLibraryLocked()
	if err != nil {
		return ToolDefinition{}, err
	}
	t, ok := lib[number]
	if !ok {
		return ToolDefinition{}, ErrToolNotFound
	}
	return cloneToolDefinition(t), nil
}

// UpsertTool validates and saves a tool definition, publishing a "tool_library" event.
func (c *Controller) UpsertTool(def ToolDefinition) (ToolDefinition, error) {
	def = cloneToolDefinition(def)
	if err := validateToolDefinition(&def); err != nil {
		return ToolDefinition{}, err
	}
	c.mu.Lock()
	lib, err := c.loadToolLibraryLocked()
	if err != nil {
		c.mu.Unlock()
		return ToolDefinition{}, err
	}
	if existing, ok := lib[def.Number]; ok {
		if def.LastMeasuredTLO == nil && existing.LastMeasuredTLO != nil {
			v := *existing.LastMeasuredTLO
			def.LastMeasuredTLO = &v
		}
		if def.LastCalibratedAt == nil && existing.LastCalibratedAt != nil {
			ts := *existing.LastCalibratedAt
			def.LastCalibratedAt = &ts
		}
		if def.UsageSeconds == 0 && existing.UsageSeconds > 0 {
			def.UsageSeconds = existing.UsageSeconds
		}
		if def.JobCount == 0 && existing.JobCount > 0 {
			def.JobCount = existing.JobCount
		}
	}
	def.UpdatedAt = time.Now().UTC()
	lib[def.Number] = cloneToolDefinition(def)
	list := sortedTools(lib)
	err = c.store.setSetting(toolLibrarySettingKey, list)
	c.mu.Unlock()
	if err != nil {
		return ToolDefinition{}, err
	}
	c.Events.Publish("tool_library", list)
	return cloneToolDefinition(def), nil
}

// DeleteTool removes a cutter from the library. Built-in probe entries 0 and 999990 cannot be deleted.
func (c *Controller) DeleteTool(number int) error {
	if number == 0 || number == 999990 {
		return errors.New("cannot delete built-in probe tool 0 or 999990")
	}
	c.mu.Lock()
	lib, err := c.loadToolLibraryLocked()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	if _, ok := lib[number]; !ok {
		c.mu.Unlock()
		return ErrToolNotFound
	}
	delete(lib, number)
	list := sortedTools(lib)
	err = c.store.setSetting(toolLibrarySettingKey, list)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.Events.Publish("tool_library", list)
	return nil
}

// RecordToolCalibration updates the last measured TLO and calibration timestamp if the tool exists in the library.
// Returns nil without writing if the tool number is absent.
func (c *Controller) RecordToolCalibration(number int, tlo float64) error {
	if !finite(tlo) {
		return errors.New("measured TLO must be finite")
	}
	c.mu.Lock()
	lib, err := c.loadToolLibraryLocked()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	t, ok := lib[number]
	if !ok {
		c.mu.Unlock()
		return nil
	}
	now := time.Now().UTC()
	val := tlo
	t.LastMeasuredTLO = &val
	t.LastCalibratedAt = &now
	t.UpdatedAt = now
	lib[number] = t
	list := sortedTools(lib)
	err = c.store.setSetting(toolLibrarySettingKey, list)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.Events.Publish("tool_library", list)
	return nil
}

// RecordToolUsage adds runtime seconds and increments the job count if the tool exists in the library.
// Returns nil without writing if the tool number is absent.
func (c *Controller) RecordToolUsage(number int, seconds float64) error {
	if !finite(seconds) || seconds < 0 {
		return errors.New("usage seconds must be finite and non-negative")
	}
	c.mu.Lock()
	lib, err := c.loadToolLibraryLocked()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	t, ok := lib[number]
	if !ok {
		c.mu.Unlock()
		return nil
	}
	t.UsageSeconds += seconds
	t.JobCount++
	t.UpdatedAt = time.Now().UTC()
	lib[number] = t
	list := sortedTools(lib)
	err = c.store.setSetting(toolLibrarySettingKey, list)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.Events.Publish("tool_library", list)
	return nil
}

func toolEnvelopeFromDefinition(t ToolDefinition) workspace.ToolEnvelope {
	return workspace.ToolEnvelope{
		Diameter:       t.DiameterMM,
		Stickout:       t.StickoutMM,
		HolderDiameter: t.HolderDiameterMM,
		HolderLength:   t.HolderLengthMM,
	}
}

// ToolEnvelopeFor returns the swept clearance envelope for a tool number, or nil if absent.
func (c *Controller) ToolEnvelopeFor(number int) *workspace.ToolEnvelope {
	t, err := c.GetTool(number)
	if err != nil {
		return nil
	}
	env := toolEnvelopeFromDefinition(t)
	return &env
}

// AllToolEnvelopes returns swept clearance envelopes for every tool in the library.
func (c *Controller) AllToolEnvelopes() map[int]workspace.ToolEnvelope {
	tools, err := c.ListTools()
	if err != nil {
		return map[int]workspace.ToolEnvelope{}
	}
	out := make(map[int]workspace.ToolEnvelope, len(tools))
	for _, t := range tools {
		out[t.Number] = toolEnvelopeFromDefinition(t)
	}
	return out
}

// CutToolFromDefinition converts a tool library entry into a dexel simulation cutter.
// Non-cutting probe entries return ok=false.
func CutToolFromDefinition(td ToolDefinition) (workspace.CutTool, bool) {
	kind := strings.ToLower(strings.TrimSpace(td.Kind))
	switch kind {
	case "endmill", "ballnose", "chamfer", "vbit", "drill", "facemill", "threadmill":
	case "engraver":
		kind = "vbit"
	default:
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

// AllCutTools returns dexel cutting tool geometry for every cutting tool in the library.
func (c *Controller) AllCutTools() map[int]workspace.CutTool {
	tools, err := c.ListTools()
	if err != nil {
		return map[int]workspace.CutTool{}
	}
	out := make(map[int]workspace.CutTool, len(tools))
	for _, t := range tools {
		if ct, ok := CutToolFromDefinition(t); ok {
			out[t.Number] = ct
		}
	}
	return out
}
