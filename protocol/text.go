package protocol

import (
	"bytes"
	"errors"
)

// TextDecoder recognizes reports from older, newline-delimited firmware.
// Directory operations also use EOT and CAN markers. Binary file packets are
// handled separately while the session owns a file transfer.
type TextDecoder struct{ buf []byte }

func (d *TextDecoder) Feed(p []byte) ([]Frame, error) {
	if len(d.buf)+len(p) > 65536 {
		return nil, errors.New("text response exceeds 64 KiB")
	}
	d.buf = append(d.buf, p...)
	var frames []Frame
	for {
		end := bytes.IndexAny(d.buf, "\n\x04\x16")
		if end < 0 {
			break
		}
		marker := d.buf[end]
		line := bytes.Clone(d.buf[:end+1])
		d.buf = d.buf[end+1:]
		if marker == 0x04 || marker == 0x16 {
			if len(line) > 1 {
				frames = append(frames, Frame{Type: Text, Data: line[:len(line)-1]})
			}
			typ := ListEnd
			if marker == 0x16 {
				typ = ListError
			}
			frames = append(frames, Frame{Type: typ})
			continue
		}
		typ := Text
		trimmed := bytes.TrimSpace(line)
		if bytes.HasPrefix(trimmed, []byte("<")) && bytes.HasSuffix(trimmed, []byte(">")) {
			typ = Status
		}
		if bytes.HasPrefix(trimmed, []byte("{")) && bytes.HasSuffix(trimmed, []byte("}")) {
			typ = Diagnostic
		}
		frames = append(frames, Frame{Type: typ, Data: line})
	}
	return frames, nil
}

// EncodeInspection permits only the implemented read-only queries.
func EncodeInspection(f Frame) ([]byte, error) {
	if f.Type == Realtime && bytes.Equal(f.Data, []byte("?")) {
		return []byte("?"), nil
	}
	if f.Type == Command {
		switch string(f.Data) {
		case "model", "version", "diagnose", "G28.6", "$G", "$#", "M493.4":
			return append(bytes.Clone(f.Data), '\n'), nil
		}
	}
	return nil, errors.New("text inspection supports only the fixed read-only inspection queries")
}

// EncodeText encodes commands already authorized by the controller dispatcher.
// File transfers use their separate packet encoder.
func EncodeText(f Frame) ([]byte, error) {
	if f.Type == Realtime && len(f.Data) == 1 && bytes.ContainsRune([]byte("?!~\x18"), rune(f.Data[0])) {
		return bytes.Clone(f.Data), nil
	}
	if f.Type != Command || len(f.Data) == 0 || len(f.Data) > 480 {
		return nil, errors.New("invalid text command")
	}
	for _, b := range f.Data {
		if b < 32 || b > 126 {
			return nil, errors.New("text command contains control characters")
		}
	}
	return append(bytes.Clone(f.Data), '\n'), nil
}
