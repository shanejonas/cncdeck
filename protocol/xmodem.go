package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// Legacy file packets differ from standard XMODEM: SOH has 128 payload bytes,
// STX has 8192, and a length field precedes the padded payload. CRC covers the
// length and the entire padded payload. Sequence numbers wrap after 255.
func EncodeFilePacket(sequence byte, data []byte) ([]byte, error) {
	if len(data) > 8192 {
		return nil, errors.New("legacy file packet exceeds 8192 bytes")
	}
	capacity, header := 128, 4
	if len(data) > 128 {
		capacity, header = 8192, 5
	}
	p := bytes.Repeat([]byte{0x1a}, header+capacity+2)
	p[0] = 1
	if header == 5 {
		p[0] = 2
	}
	p[1] = sequence
	p[2] = ^sequence
	if header == 4 {
		p[3] = byte(len(data))
	} else {
		binary.BigEndian.PutUint16(p[3:5], uint16(len(data)))
	}
	copy(p[header:], data)
	binary.BigEndian.PutUint16(p[len(p)-2:], CRC16(p[3:len(p)-2]))
	return p, nil
}
func FilePacketSize(marker byte) (int, error) {
	switch marker {
	case 1:
		return 134, nil
	case 2:
		return 8199, nil
	}
	return 0, errors.New("invalid legacy file packet marker")
}
func DecodeFilePacket(p []byte) (byte, []byte, error) {
	if len(p) == 0 {
		return 0, nil, errors.New("empty legacy file packet")
	}
	size, e := FilePacketSize(p[0])
	if e != nil || len(p) != size {
		return 0, nil, errors.New("invalid legacy file packet size")
	}
	header, count, capacity := 4, int(p[3]), 128
	if p[0] == 2 {
		header = 5
		capacity = 8192
		count = int(binary.BigEndian.Uint16(p[3:5]))
	}
	if p[1] != ^p[2] || count > capacity || CRC16(p[3:len(p)-2]) != binary.BigEndian.Uint16(p[len(p)-2:]) {
		return 0, nil, errors.New("invalid legacy file packet length, sequence complement or CRC")
	}
	return p[1], bytes.Clone(p[header : header+count]), nil
}
