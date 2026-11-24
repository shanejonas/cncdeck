package protocol

import "testing"

func TestCommunityInspectionFields(t *testing.T) {
	// Hand-built from the 2.2.0c report format, not a hardware capture.
	d, err := ParseDiagnostic("{S:0,10000|L:0,0|E:0,0,0,0,0,1,1,1|P:0,1|I:0|RSSI:-42}\n")
	if err != nil || d.SpindleOn == nil || *d.SpindleOn || d.ProbeTriggered == nil || *d.ProbeTriggered || !*d.CalibrationTriggered || !*d.CoverInput || len(d.EndstopLevels) != 8 {
		t.Fatal(d, err)
	}
	d, err = ParseDiagnostic("{P:2,0}")
	if err != nil || d.ProbeTriggered != nil || d.SpindleOn != nil || d.EmergencyStop != nil {
		t.Fatal(d, err)
	}
	for _, raw := range []string{"{I:0|I:1}", "{garbage}", "P:0,0"} {
		if _, err := ParseDiagnostic(raw); err == nil {
			t.Fatal(raw)
		}
	}
	h, err := ParseHoming("X:1 Y:0 Z:1 A:0 ")
	if err != nil || !h["X"] || h["Y"] {
		t.Fatal(h, err)
	}
	for _, raw := range []string{"", "X:2", "X:1 X:0", "X:1 garbage"} {
		if _, err := ParseHoming(raw); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestTextCommandAndControlEncoding(t *testing.T) {
	for _, command := range []string{"$H", "G28.6", "G53 G1 X-1.0000 F60.0000", "suspend", "resume", "abort", "M400"} {
		data, err := EncodeText(Frame{Type: Command, Data: []byte(command)})
		if err != nil || string(data) != command+"\n" {
			t.Fatal(command, err)
		}
	}
	for _, b := range []byte{'?', '!', '~', 0x18} {
		p, err := EncodeText(Frame{Type: Realtime, Data: []byte{b}})
		if err != nil || len(p) != 1 || p[0] != b {
			t.Fatal(p, err)
		}
	}
	for _, command := range []string{"G1 X1\nM3", "G1\x18", ""} {
		if _, err := EncodeText(Frame{Type: Command, Data: []byte(command)}); err == nil {
			t.Fatal(command)
		}
	}
}
