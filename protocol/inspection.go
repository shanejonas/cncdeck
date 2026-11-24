package protocol

import (
	"errors"
	"strings"
)

// Diagnostic names only fields defined by community 2.2.0c. Endstop ordering
// depends on machine configuration; the reported levels are not axis names.
type DiagnosticReport struct {
	Raw                  string            `json:"raw"`
	Fields               map[string]string `json:"fields"`
	SpindleOn            *bool             `json:"spindle_on"`
	LaserOn              *bool             `json:"laser_on"`
	ProbeTriggered       *bool             `json:"probe_triggered"`
	CalibrationTriggered *bool             `json:"calibration_triggered"`
	EmergencyStop        *bool             `json:"emergency_stop"`
	CoverInput           *bool             `json:"cover_input"`
	EXT                  *bool             `json:"ext_on"`
	EndstopLevels        []*bool           `json:"endstop_levels"`
}

func bit(s string) *bool {
	s = strings.TrimSpace(s)
	if s != "0" && s != "1" {
		return nil
	}
	b := s == "1"
	return &b
}

func ParseDiagnostic(raw string) (DiagnosticReport, error) {
	d := DiagnosticReport{Raw: raw, Fields: map[string]string{}}
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return d, errors.New("malformed diagnostic report")
	}
	for _, field := range strings.Split(s[1:len(s)-1], "|") {
		k, v, ok := strings.Cut(field, ":")
		if !ok || k == "" {
			return d, errors.New("malformed diagnostic field")
		}
		if _, exists := d.Fields[k]; exists {
			return d, errors.New("duplicate diagnostic field")
		}
		d.Fields[k] = v
	}
	at := func(key string, index int) *bool {
		values := strings.Split(d.Fields[key], ",")
		if index >= len(values) {
			return nil
		}
		return bit(values[index])
	}
	d.SpindleOn = at("S", 0)
	d.LaserOn = at("L", 0)
	d.ProbeTriggered = at("P", 0)
	d.CalibrationTriggered = at("P", 1)
	d.EmergencyStop = at("I", 0)
	d.CoverInput = at("E", 5)
	d.EXT = at("G", 3)
	if v, ok := d.Fields["E"]; ok {
		for _, level := range strings.Split(v, ",") {
			d.EndstopLevels = append(d.EndstopLevels, bit(level))
		}
	}
	return d, nil
}

// ParseHoming accepts the G28.6 report. Missing axes stay absent, never false.
func ParseHoming(raw string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, field := range strings.Fields(raw) {
		axis, value, ok := strings.Cut(field, ":")
		if !ok || len(axis) != 1 || !strings.Contains("XYZABC", axis) || bit(value) == nil {
			return nil, errors.New("malformed homing report")
		}
		if _, ok := out[axis]; ok {
			return nil, errors.New("duplicate homing axis")
		}
		out[axis] = *bit(value)
	}
	if len(out) == 0 {
		return nil, errors.New("empty homing report")
	}
	return out, nil
}
