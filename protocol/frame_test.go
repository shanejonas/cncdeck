package protocol

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestCRCAndKnownFrame(t *testing.T) {
	if CRC16([]byte("123456789")) != 0x31c3 {
		t.Fatal("CRC reference vector")
	}
	wire, err := Encode(Frame{Realtime, []byte("?")})
	if err != nil {
		t.Fatal(err)
	}
	// Independent hand-calculated fixture; see docs/PROTOCOL.md.
	if hex.EncodeToString(wire) != "86680004a13f353355aa" {
		t.Fatalf("wire fixture mismatch: %x", wire)
	}
	var d Decoder
	frames := d.Feed(wire)
	if len(frames) != 1 || frames[0].Type != Realtime || string(frames[0].Data) != "?" {
		t.Fatalf("%+v", frames)
	}
}
func TestFragmentedCombinedAndCorrupt(t *testing.T) {
	one, _ := Encode(Frame{Text, []byte("version = 1.0.8\n")})
	two, _ := Encode(Frame{Status, []byte("<Idle|MPos:1,2,3>")})
	bad := append([]byte(nil), one...)
	bad[len(bad)-3] ^= 1
	footer := append([]byte(nil), one...)
	footer[len(footer)-1] ^= 1
	input := append([]byte("noise\x86\x68\xff\xff"), bad...)
	input = append(input, footer...)
	input = append(input, one...)
	input = append(input, two...)
	var d Decoder
	var got []Frame
	for _, b := range input {
		got = append(got, d.Feed([]byte{b})...)
	}
	if len(got) != 2 || got[0].Type != Text || got[1].Type != Status {
		t.Fatalf("%+v", got)
	}
	if d.Discarded == 0 {
		t.Fatal("discard counter")
	}
}
func TestMaximumPayload(t *testing.T) {
	p := bytes.Repeat([]byte{0x42}, MaxPayload)
	b, err := Encode(Frame{FileData, p})
	if err != nil {
		t.Fatal(err)
	}
	var d Decoder
	f := d.Feed(b)
	if len(f) != 1 || !bytes.Equal(f[0].Data, p) {
		t.Fatal("max frame")
	}
	if _, err = Encode(Frame{FileData, append(p, 0)}); err == nil {
		t.Fatal("oversized frame allowed")
	}
}

func TestFrameBytesInsideFilePayload(t *testing.T) {
	inner, _ := Encode(Frame{Status, []byte("<Alarm>")})
	payload := append([]byte{0, 0, 0, 1}, inner...)
	payload = append(payload, bytes.Repeat([]byte("x"), 100)...)
	wire, _ := Encode(Frame{FileData, payload})
	var d Decoder
	cut := 9 + len(inner)
	if got := d.Feed(wire[:cut]); len(got) != 0 {
		t.Fatal("decoded a frame embedded in file data", got)
	}
	got := d.Feed(wire[cut:])
	if len(got) != 1 || !bytes.Equal(got[0].Data, payload) {
		t.Fatal("lost file data", got)
	}
}
func TestReports(t *testing.T) {
	r, e := ParseReport("<Idle|MPos:1,2,3,4,5|WPos:0,1,2|F:0,100,100|T:1,2,3|Future:foo>")
	if e != nil || r.Machine[3] != 4 || r.Fields["Future"] != "foo" || r.Homed != nil {
		t.Fatalf("%+v %v", r, e)
	}
	p, e := ParseProbe("[PRB:1,2,3:0]")
	if e != nil || p.Contact {
		t.Fatal(p, e)
	}
	for _, s := range []string{"[PRB:0,0:1]", "[PRB:NaN,0,0:1]", "[PRB:0,0,0:2]"} {
		if _, e := ParseProbe(s); e == nil {
			t.Fatal(s)
		}
	}
}
func FuzzDecoder(f *testing.F) {
	f.Add([]byte{0x86, 0x68, 0, 4, 0xa1, 0x3f})
	f.Add([]byte("garbage"))
	f.Fuzz(func(t *testing.T, p []byte) {
		var d Decoder
		for _, v := range d.Feed(p) {
			b, e := Encode(v)
			if e != nil {
				t.Fatal(e)
			}
			var check Decoder
			if len(check.Feed(b)) != 1 {
				t.Fatal("invalid decoded frame")
			}
		}
		if len(d.buf) > MaxPayload+9 {
			t.Fatalf("buffer exceeded its size limit: %d", len(d.buf))
		}
	})
}
