package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestReadOnlyTextEncoding(t *testing.T) {
	for _, f := range []Frame{{Realtime, []byte("?")}, {Command, []byte("model")}, {Command, []byte("version")}, {Command, []byte("diagnose")}, {Command, []byte("$G")}, {Command, []byte("$#")}, {Command, []byte("M493.4")}} {
		b, e := EncodeInspection(f)
		if e != nil || len(b) == 0 {
			t.Fatal(f, e)
		}
	}
	for _, f := range []Frame{{Realtime, []byte{0x18}}, {Command, []byte("version\nM3")}, {Command, []byte("M3")}, {Command, []byte("M493.3 Z0")}, {Command, []byte("M493.4\nM3")}, {Command, []byte("$#\nG0 X1")}, {FileStart, []byte("upload /sd/config.txt")}} {
		if _, e := EncodeInspection(f); e == nil {
			t.Fatal("non-inspection bytes allowed", f)
		}
	}
}

func TestCommunityFirmwareHardwareFixture(t *testing.T) {
	b, e := os.ReadFile("testdata/community-2.0.0c.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture struct{ Status, Model, Version, Diagnostic string }
	if e = json.Unmarshal(b, &fixture); e != nil {
		t.Fatal(e)
	}
	var d TextDecoder
	frames, e := d.Feed([]byte(fixture.Status + fixture.Model + fixture.Version + fixture.Diagnostic))
	if e != nil || len(frames) != 4 {
		t.Fatal(frames, e)
	}
	r, e := ParseReport(string(frames[0].Data))
	if e != nil || r.State != "Idle" || len(r.Machine) != 5 || r.Spindle[0] != 0 || r.Spindle[1] != 10000 || r.Homed != nil || r.Fields["C"] != "2,1,0,1" {
		t.Fatal(r, e)
	}
	if frames[3].Type != Diagnostic {
		t.Fatal("diagnostic report not recognized")
	}
}
func TestTextReportsAcrossReads(t *testing.T) {
	var d TextDecoder
	if f, e := d.Feed([]byte("version = 1.")); e != nil || len(f) != 0 {
		t.Fatal(f, e)
	}
	f, e := d.Feed([]byte("0.6\r\n<Idle|MPos:1,2,3>\n{P:0,0}\n"))
	if e != nil || len(f) != 3 || f[0].Type != Text || string(f[0].Data) != "version = 1.0.6\r\n" || f[1].Type != Status || f[2].Type != Diagnostic {
		t.Fatal(f, e)
	}
	if _, e = d.Feed(bytes.Repeat([]byte("x"), 65537)); e == nil {
		t.Fatal("text size limit not enforced")
	}
}
