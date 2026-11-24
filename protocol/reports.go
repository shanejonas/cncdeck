package protocol

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

type Report struct {
	State    string            `json:"state"`
	Machine  []float64         `json:"machine_position"`
	Work     []float64         `json:"work_position"`
	Feed     []float64         `json:"feed"`
	Spindle  []float64         `json:"spindle"`
	Tool     []float64         `json:"tool"`
	Progress []float64         `json:"progress"`
	Fields   map[string]string `json:"fields"`
	Raw      string            `json:"raw"`
	// Homing is deliberately unknown: positions are not evidence of homing.
	Homed *bool `json:"homed"`
}

func numbers(s string) []float64 {
	if s == "" {
		return nil
	}
	var out []float64
	for _, p := range strings.Split(s, ",") {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		out = append(out, v)
	}
	return out
}

func ParseReport(raw string) (Report, error) {
	s := strings.TrimSpace(strings.TrimRight(raw, "\x00"))
	if !strings.HasPrefix(s, "<") || !strings.HasSuffix(s, ">") {
		return Report{}, fmt.Errorf("malformed status report")
	}
	parts := strings.Split(s[1:len(s)-1], "|")
	if parts[0] == "" {
		return Report{}, fmt.Errorf("missing state")
	}
	r := Report{State: parts[0], Fields: map[string]string{}, Raw: raw}
	for _, p := range parts[1:] {
		k, v, ok := strings.Cut(p, ":")
		if ok {
			r.Fields[k] = v
		}
	}
	r.Machine = numbers(r.Fields["MPos"])
	r.Work = numbers(r.Fields["WPos"])
	r.Feed = numbers(r.Fields["F"])
	r.Spindle = numbers(r.Fields["S"])
	r.Tool = numbers(r.Fields["T"])
	r.Progress = numbers(r.Fields["P"])
	return r, nil
}

type ProbeResult struct {
	Position []float64 `json:"machine_position"`
	Contact  bool      `json:"contact"`
	Raw      string    `json:"raw"`
}

func ParseProbe(raw string) (ProbeResult, error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "[PRB:") || !strings.HasSuffix(s, "]") {
		return ProbeResult{}, fmt.Errorf("malformed probe result")
	}
	pos, flag, ok := strings.Cut(s[5:len(s)-1], ":")
	v := numbers(pos)
	if !ok || len(v) != 3 || (flag != "0" && flag != "1") {
		return ProbeResult{}, fmt.Errorf("malformed probe result")
	}
	return ProbeResult{v, flag == "1", raw}, nil
}
