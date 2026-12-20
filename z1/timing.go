// Package z1 checks timing in saved Makera Studio exports and logs.
// It has no machine transport or control operations.
package z1

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"cncdeck/gcode"
)

// Timing is an offline cross-check. Neither time is a measured cycle.
type Timing struct {
	StudioSeconds float64  `json:"studio_seconds"`
	LinearSeconds float64  `json:"linear_feed_seconds"`
	LinearMoves   int      `json:"linear_feed_moves"`
	Notes         []string `json:"notes"`
	Warnings      []string `json:"warnings"`
}

// Compare runs a separate interpretation of the unmodified file. The ordinary
// inspector still runs with the caller's setup and retains all original issues.
func Compare(data []byte) (Timing, error) {
	seconds, err := savedTime(data)
	if err != nil {
		return Timing{}, err
	}
	report, err := gcode.Inspect(data, gcode.Setup{
		CoordinateSystem: "G54", Plane: "G17", AllowMultiTool: true, IncludeMoves: true,
	})
	if err != nil {
		return Timing{}, err
	}
	total, count, incomplete := linearSubtotal(report)
	if math.IsInf(total, 1) {
		return Timing{}, errors.New("linear time exceeds numeric range")
	}
	t := Timing{
		StudioSeconds: seconds, LinearSeconds: total, LinearMoves: count, Warnings: []string{},
		Notes: []string{
			"Separate timing pass assumes G54 and G17 and resumes after tool changes.",
			"Excludes rapids, arcs, unknown positions, acceleration and tool changes.",
		},
	}
	if len(report.Units) != 1 || report.Units[0] != "mm" {
		t.Warnings = append(t.Warnings, "Program units do not confirm the metric header.")
	}
	if incomplete || count == 0 {
		t.Warnings = append(t.Warnings, "Some moves could not be timed. Use this subtotal only to check for missing time.")
	}
	if total > seconds {
		t.Warnings = append(t.Warnings, "Linear moves alone exceed the saved time. Review toolpaths before quoting.")
	}
	return t, nil
}

func linearSubtotal(report gcode.Report) (seconds float64, count int, incomplete bool) {
	incomplete = report.MovesTruncated || len(report.Moves) != report.MotionBlocks
	for _, m := range report.Moves {
		if m.Motion == "G0" {
			continue
		}
		duration, ok := linearTime(m)
		if !ok {
			incomplete = true
			continue
		}
		count++
		seconds += duration
	}
	return seconds, count, incomplete
}

func linearTime(m gcode.Move) (float64, bool) {
	if m.Motion != "G1" || m.Feed == nil || *m.Feed <= 0 {
		return 0, false
	}
	distance := 0.0
	for axis, start := range m.Start {
		if start == nil || m.End[axis] == nil {
			return 0, false
		}
		distance = math.Hypot(distance, *m.End[axis]-*start)
	}
	seconds := 60 * distance / *m.Feed
	return seconds, !math.IsInf(seconds, 0) && !math.IsNaN(seconds)
}

// Only the initial header is metadata. Text elsewhere (including a large
// trailing thumbnail) cannot supply or override any of these records.
func savedTime(data []byte) (float64, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	if !scanner.Scan() || scanner.Text() != ";@MKR|BEGIN" {
		return 0, errors.New("expected a Makera Studio export header")
	}
	fields := map[string]string{"SCHEMA": "v", "CAM": "id", "MACHINE": "id", "UNIT": "value", "TIME": "seconds"}
	values := make(map[string]string)
	for scanner.Scan() {
		line := scanner.Text()
		if line == ";@MKR|END" {
			return checkHeader(values)
		}
		record, ok := strings.CutPrefix(line, ";@MKR|")
		if !ok || line == ";@MKR|BEGIN" {
			break
		}
		kind, rest, _ := strings.Cut(record, "|")
		if err := saveField(values, kind, fields[kind], rest); err != nil {
			return 0, err
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("read Studio header: %w", err)
	}
	return 0, errors.New("incomplete Studio export header")
}

func saveField(values map[string]string, kind, name, fields string) error {
	if name == "" {
		return nil
	}
	value, valid := headerField(fields, name)
	if !valid || values[kind] != "" {
		return fmt.Errorf("invalid or duplicate Studio %s field", kind)
	}
	values[kind] = value
	return nil
}

func headerField(fields, name string) (string, bool) {
	var found string
	for pair := range strings.SplitSeq(fields, "|") {
		key, value, valid := strings.Cut(pair, "=")
		if key != name {
			continue
		}
		if !valid || value == "" || found != "" {
			return "", false
		}
		found = value
	}
	return found, found != ""
}

func checkHeader(values map[string]string) (float64, error) {
	if values["SCHEMA"] != "1.0.0" || values["CAM"] != "MakeraStudio" || values["MACHINE"] != "Z1" || values["UNIT"] != "mm" {
		return 0, errors.New("expected a metric Makera Studio Z1 export with header version 1.0.0")
	}
	seconds, err := strconv.ParseFloat(values["TIME"], 64)
	if err != nil || seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, errors.New("expected positive Studio time in seconds")
	}
	return seconds, nil
}
