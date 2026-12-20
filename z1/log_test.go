package z1

import (
	"encoding/json"
	"strings"
	"testing"
)

// Synthetic Studio records. No program or controller connection is needed.
func entry(clock, msg string) string {
	return `Debug | 2025-06-01 08:00:00 Sun | :0,  | "[INFO]` + clock + " - " + msg + "\"\r\n"
}

const (
	identify   = `Normal info: model = Z1, 0, 0, 0, Idle\n`
	playSample = "Playing file: undisclosed-drawing.nc"
	clearance  = `Normal info: G28 means goto clearance position on CARVERA\n`
)

func TestReadLog(t *testing.T) {
	text := entry("09:19:42.056", identify) +
		entry("09:19:42.080", "Normal info: sn = undisclosed-identifier") +
		entry("09:19:43.100", playSample) +
		entry("09:19:43.200", `Normal info:   File size 789\r\n`) +
		entry("09:19:44.000", "Tool change confirmed by user.") +
		entry("09:19:45.125", `Normal info: Probe completed.\n`) +
		entry("09:19:49.005", `Normal info: Probe completed.\n`) +
		entry("09:19:50.000", "Tool change confirmed by user.") +
		entry("09:20:43.100", clearance) +
		entry("09:20:44.500", clearance) +
		entry("09:21:04.000", "Tool change confirmed by user.")
	report, err := ReadLog(strings.NewReader(text))
	if err != nil || len(report.Plays) != 1 || report.Machine != "Z1" {
		t.Fatal(report, err)
	}
	p := report.Plays[0]
	if p.ProgramBytes != 789 || p.ToolConfirmations != 2 || p.ProbeSeconds == nil || *p.ProbeSeconds != 2.025 || p.ClearanceSeconds == nil || *p.ClearanceSeconds != 60 {
		t.Fatal(p)
	}
	checkLogPrivacy(t, report)
}

func checkLogPrivacy(t *testing.T, report LogReport) {
	t.Helper()
	out, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"undisclosed", "2025-06", "09:19", "CARVERA", "Normal info:"} {
		if strings.Contains(string(out), s) {
			t.Fatal("raw log details in report")
		}
	}
}

func TestReadLogKeepsPartialPlaysSeparate(t *testing.T) {
	start := entry("23:59:40.000", identify) + entry("23:59:50.000", playSample)
	nextDay := strings.Replace(entry("00:00:03.300", clearance), "06-01", "06-02", 1)
	report, err := ReadLog(strings.NewReader(start + entry("23:59:55.300", playSample) + nextDay))
	if err != nil || len(report.Plays) != 2 {
		t.Fatal(report, err)
	}
	first, second := report.Plays[0], report.Plays[1]
	if first.ClearanceSeconds != nil || second.ProbeSeconds != nil || second.ClearanceSeconds == nil || *second.ClearanceSeconds != 8 {
		t.Fatal(report)
	}
	for _, stop := range []string{"Normal info: ALARM:1", "Normal info: error: stopped", "Controller disconnected", "Normal info: model = other, Idle"} {
		r, err := ReadLog(strings.NewReader(start + entry("23:59:51.000", stop) + nextDay))
		if err != nil || len(r.Plays) != 1 || r.Plays[0].ClearanceSeconds != nil {
			t.Errorf("attached a later message after %q: %v %v", stop, r, err)
		}
	}
}

func TestReadLogRequiresEvidence(t *testing.T) {
	model := entry("10:00:00.000", identify)
	play := entry("10:00:01.000", playSample)
	size := entry("10:00:01.100", "Normal info: File size 120")
	for _, log := range []string{
		"", model, play, play + model, strings.Replace(model, "Z1", "Z10", 1) + play,
		model + entry("10:00:00.200", "Disconnected") + play,
		model + entry("bad clock", playSample),
		model + play + entry("09:59:10.000", clearance),
		model + play + entry("10:00:01.300", "Normal info: File size undisclosed"),
		model + play + size + entry("10:00:01.400", "Normal info: File size 123"),
		model + play + strings.Repeat("x", 65537),
		model + strings.Repeat(play, 1001),
	} {
		if _, err := ReadLog(strings.NewReader(log)); err == nil || strings.Contains(err.Error(), "undisclosed") {
			t.Errorf("expected private error for %d bytes, got %v", len(log), err)
		}
	}
}
