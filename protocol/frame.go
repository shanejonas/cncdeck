// Package protocol implements the Makera framed TCP wire format independently.
package protocol

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

const (
	Status     byte = 0x81
	Diagnostic byte = 0x82
	ListData   byte = 0x83
	ListEnd    byte = 0x84
	ListError  byte = 0x85
	Text       byte = 0x90
	Realtime   byte = 0xa1
	Command    byte = 0xa2
	FileStart  byte = 0xb0
	FileMD5    byte = 0xb1
	FileView   byte = 0xb2
	FileData   byte = 0xb3
	FileEnd    byte = 0xb4
	FileCancel byte = 0xb5
	FileRetry  byte = 0xb6
	MaxPayload      = 8196 // four sequence bytes plus 8192 file bytes
)

type Frame struct {
	Type byte
	Data []byte
}

// CRC16 is CRC-16/XMODEM: polynomial 0x1021, initial value zero.
func CRC16(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func Encode(f Frame) ([]byte, error) {
	if len(f.Data) > MaxPayload {
		return nil, fmt.Errorf("payload exceeds %d bytes", MaxPayload)
	}
	p := make([]byte, len(f.Data)+9)
	p[0], p[1] = 0x86, 0x68
	binary.BigEndian.PutUint16(p[2:4], uint16(len(f.Data)+3))
	p[4] = f.Type
	copy(p[5:], f.Data)
	binary.BigEndian.PutUint16(p[len(p)-4:len(p)-2], CRC16(p[2:len(p)-4]))
	p[len(p)-2], p[len(p)-1] = 0x55, 0xaa
	return p, nil
}

// Decoder bounds buffered input, validates CRC/footer and resynchronizes after
// corruption. A plausible incomplete length waits for more bytes or the session
// timeout: file bytes can themselves contain entire valid-looking frames.
type Decoder struct {
	buf       []byte
	Discarded uint64
}

func valid(p []byte) bool {
	return len(p) >= 9 && p[len(p)-2] == 0x55 && p[len(p)-1] == 0xaa &&
		CRC16(p[2:len(p)-4]) == binary.BigEndian.Uint16(p[len(p)-4:len(p)-2])
}

func (d *Decoder) Feed(input []byte) []Frame {
	var out []Frame
	// Process at most 8192 input bytes at a time even if the caller provides arbitrarily large input.
	for len(input) > 0 {
		n := min(len(input), 8192)
		d.buf = append(d.buf, input[:n]...)
		input = input[n:]
		for {
			i := bytes.Index(d.buf, []byte{0x86, 0x68})
			if i < 0 {
				keep := 0
				if len(d.buf) > 0 && d.buf[len(d.buf)-1] == 0x86 {
					keep = 1
				}
				d.Discarded += uint64(len(d.buf) - keep)
				d.buf = append([]byte(nil), d.buf[len(d.buf)-keep:]...)
				break
			}
			d.Discarded += uint64(i)
			d.buf = d.buf[i:]
			if len(d.buf) < 4 {
				break
			}
			length := int(binary.BigEndian.Uint16(d.buf[2:4]))
			if length < 3 || length > MaxPayload+3 {
				d.buf = d.buf[1:]
				d.Discarded++
				continue
			}
			total := length + 6
			if len(d.buf) < total {
				break
			}
			if !valid(d.buf[:total]) {
				d.buf = d.buf[1:]
				d.Discarded++
				continue
			}
			out = append(out, Frame{d.buf[4], bytes.Clone(d.buf[5 : total-4])})
			d.buf = d.buf[total:]
		}
	}
	return out
}
