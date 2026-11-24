package protocol

import (
	"bytes"
	"testing"
)

func TestLegacyFilePacketLengthsAndBinaryContents(t *testing.T) {
	for _, n := range []int{0, 1, 32, 128, 129, 8192} {
		data := make([]byte, n)
		for i := range data {
			data[i] = byte(i)
		}
		p, e := EncodeFilePacket(255, data)
		if e != nil {
			t.Fatal(e)
		}
		seq, got, e := DecodeFilePacket(p)
		if e != nil || seq != 255 || !bytes.Equal(got, data) {
			t.Fatal(n, seq, e)
		}
		p[len(p)-1] ^= 1
		if _, _, e = DecodeFilePacket(p); e == nil {
			t.Fatal("CRC error accepted")
		}
	}
}
func TestLegacyPacketChecksDeclaredLength(t *testing.T) {
	p, _ := EncodeFilePacket(1, []byte("a"))
	p[3] = 129
	if _, _, e := DecodeFilePacket(p); e == nil {
		t.Fatal("invalid length accepted")
	}
	if _, e := EncodeFilePacket(1, make([]byte, 8193)); e == nil {
		t.Fatal("oversized packet accepted")
	}
}
