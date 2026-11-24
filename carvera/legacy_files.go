package carvera

import (
	"crypto/md5"
	"errors"
	"fmt"
	"strings"
	"time"

	"cncdeck/protocol"
)

// legacyReader consumes byte chunks supplied by the session's single reader.
// It never reads the socket itself.
type legacyReader struct {
	tx      *transaction
	pending []byte
}

func (r *legacyReader) bytes(n int) ([]byte, error) {
	for len(r.pending) < n {
		f, e := r.tx.nextTransfer()
		if e != nil {
			return nil, e
		}
		if f.Type != 0xff {
			continue
		}
		if len(r.pending)+len(f.Data) > 65536 {
			return nil, errors.New("legacy transfer response exceeds 64 KiB")
		}
		r.pending = append(r.pending, f.Data...)
	}
	p := append([]byte(nil), r.pending[:n]...)
	r.pending = r.pending[n:]
	return p, nil
}
func (r *legacyReader) control(expected byte) error {
	for i := 0; i < 32; i++ {
		b, e := r.bytes(1)
		if e != nil {
			return e
		}
		switch b[0] {
		case expected:
			return nil
		case 'C':
			if expected == 'C' {
				return nil
			}
		case 0x15:
			return errLegacyNAK
		case 0x16, 0x04:
			return errors.New("firmware ended or canceled legacy transfer")
		default:
			return fmt.Errorf("unexpected legacy control byte 0x%02x", b[0])
		}
	}
	return errors.New("too many legacy transfer control bytes")
}

var errLegacyNAK = errors.New("firmware rejected legacy packet")

func (r *legacyReader) success(word string) error {
	var text strings.Builder
	for text.Len() < 16384 {
		b, e := r.bytes(1)
		if e != nil {
			return e
		}
		text.WriteByte(b[0])
		if b[0] == '\n' {
			line := text.String()
			if strings.Contains(line, word+" success") {
				return nil
			}
			if strings.Contains(strings.ToLower(line), "error") {
				return errors.New(strings.TrimSpace(line))
			}
		}
	}
	return errors.New("legacy transfer success response exceeds 16 KiB")
}
func (c *Controller) beginLegacy(t *transaction) {
	c.transferBegin()
	c.session.mu.Lock()
	c.session.legacyTransfer = true
	c.session.mu.Unlock()
}
func (c *Controller) uploadLegacy(t *transaction, name string, data []byte) (err error) {
	c.beginLegacy(t)
	defer c.transferEnd(t, &err)
	if err = c.dispatch(t.ctx, t, uploadFile, name); err != nil {
		return err
	}
	r := legacyReader{tx: t}
	if err = r.control('C'); err != nil {
		return err
	}
	sum := md5.Sum(data)
	sendPacket := func(seq byte, content []byte) error {
		p, e := protocol.EncodeFilePacket(seq, content)
		if e != nil {
			return e
		}
		for retry := 0; retry <= 3; retry++ {
			if e = c.session.writeBytes(t.ctx, t.generation, p); e != nil {
				return e
			}
			e = r.control(6)
			if e == nil {
				return nil
			}
			if !errors.Is(e, errLegacyNAK) {
				return e
			}
		}
		return errors.New("legacy upload retry limit exceeded")
	}
	if err = sendPacket(0, []byte(fmt.Sprintf("%x", sum))); err != nil {
		return err
	}
	seq := byte(1)
	for offset := 0; offset < len(data); offset += 8192 {
		if err = sendPacket(seq, data[offset:min(offset+8192, len(data))]); err != nil {
			return err
		}
		seq++
	}
	if err = c.session.writeBytes(t.ctx, t.generation, []byte{4}); err != nil {
		return err
	}
	if err = r.control(6); err != nil {
		return err
	}
	return r.success("upload")
}
func (c *Controller) downloadLegacy(t *transaction, name string, op intent) (data []byte, err error) {
	c.beginLegacy(t)
	defer c.transferEnd(t, &err)
	if err = c.dispatch(t.ctx, t, op, name); err != nil {
		return nil, err
	}
	// This firmware gives no start acknowledgement. Allow the command handler
	// to enter its receive loop before the initial CRC request.
	select {
	case <-t.ctx.Done():
		return nil, t.ctx.Err()
	case <-time.After(100 * time.Millisecond):
	}
	if err = c.session.writeBytes(t.ctx, t.generation, []byte{'C'}); err != nil {
		return nil, err
	}
	r := legacyReader{tx: t}
	expected := byte(0)
	metadata := false
	retries := 0
	for {
		marker, e := r.bytes(1)
		if e != nil {
			return nil, e
		}
		switch marker[0] {
		case 1, 2:
			size, _ := protocol.FilePacketSize(marker[0])
			rest, e := r.bytes(size - 1)
			if e != nil {
				return nil, e
			}
			seq, payload, e := protocol.DecodeFilePacket(append(marker, rest...))
			if e != nil {
				retries++
				if retries > 3 {
					return nil, e
				}
				if e = c.session.writeBytes(t.ctx, t.generation, []byte{0x15}); e != nil {
					return nil, e
				}
				continue
			}
			if metadata && seq == expected-1 {
				retries++
				if retries > 3 {
					return nil, errors.New("too many duplicate download packets")
				}
				if e = c.session.writeBytes(t.ctx, t.generation, []byte{6}); e != nil {
					return nil, e
				}
				continue
			}
			if seq != expected {
				return nil, errors.New("legacy download sequence mismatch")
			}
			if !metadata {
				metadata = true
			} else {
				if len(data)+len(payload) > MaxFileBytes {
					return nil, errors.New("legacy download exceeds file size limit")
				}
				data = append(data, payload...)
			}
			expected++
			retries = 0
			if e = c.session.writeBytes(t.ctx, t.generation, []byte{6}); e != nil {
				return nil, e
			}
		case 4:
			if !metadata {
				return nil, errors.New("legacy download ended before metadata")
			}
			if e = c.session.writeBytes(t.ctx, t.generation, []byte{6}); e != nil {
				return nil, e
			}
			if e = r.success("download"); e != nil {
				return nil, e
			}
			return data, nil
		case 0x16:
			return nil, errors.New("firmware canceled legacy download")
		default:
			return nil, fmt.Errorf("unexpected legacy download byte 0x%02x", marker[0])
		}
	}
}
