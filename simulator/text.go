package simulator

import (
	"bufio"
	"crypto/md5"
	"fmt"
	"io"
	"strings"
	"time"

	"cncdeck/protocol"
)

func (p *peer) serveLegacy() {
	r := bufio.NewReader(p.c)
	var line []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return
		}
		if strings.ContainsRune("?!~\x18", rune(b)) {
			p.handle(protocol.Frame{Type: protocol.Realtime, Data: []byte{b}})
			continue
		}
		if b != '\n' {
			line = append(line, b)
			if len(line) > 480 {
				return
			}
			continue
		}
		cmd := strings.TrimSpace(string(line))
		line = nil
		if strings.HasPrefix(cmd, "upload ") || strings.HasPrefix(cmd, "download ") {
			p.s.mu.Lock()
			p.s.commands = append(p.s.commands, cmd)
			p.s.mu.Unlock()
			var ok bool
			if strings.HasPrefix(cmd, "upload ") {
				ok = p.uploadText(r, strings.TrimPrefix(cmd, "upload "))
			} else {
				ok = p.downloadText(r, strings.TrimPrefix(cmd, "download "))
			}
			if !ok {
				return
			}
			continue
		}
		cmd = strings.Replace(cmd, "ls -s -e ", "ls -s ", 1)
		cmd = strings.TrimSuffix(cmd, " -e")
		p.handle(protocol.Frame{Type: protocol.Command, Data: []byte(cmd)})
		if strings.HasPrefix(cmd, "mkdir ") {
			p.text("created directory " + strings.TrimPrefix(cmd, "mkdir ") + "\r\n")
		}
	}
}

func (p *peer) raw(data []byte) bool {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_ = p.c.SetWriteDeadline(time.Now().Add(time.Second))
	for len(data) > 0 {
		n, err := p.c.Write(data)
		if err != nil || n == 0 {
			return false
		}
		data = data[n:]
	}
	return true
}

func (p *peer) uploadText(r *bufio.Reader, name string) bool {
	if !p.raw([]byte{'C'}) {
		return false
	}
	var data []byte
	index := 0
	retried := false
	for {
		b, err := r.ReadByte()
		if err != nil {
			return false
		}
		if b == 0x16 {
			_, err = r.ReadByte()
			return err == nil && p.raw([]byte{6})
		}
		if b == 4 {
			p.s.mu.Lock()
			p.s.files[name] = data
			p.s.mu.Unlock()
			return p.raw([]byte{6}) && p.raw([]byte("Info: upload success\r\n"))
		}
		size, err := protocol.FilePacketSize(b)
		if err != nil {
			return false
		}
		packet := make([]byte, size)
		packet[0] = b
		if _, err = io.ReadFull(r, packet[1:]); err != nil {
			return false
		}
		seq, chunk, err := protocol.DecodeFilePacket(packet)
		f := p.s.fault()
		if index > 0 && uint32(index) == f.DropUploadPacket {
			return false
		}
		if err != nil || seq != byte(index) || (index > 0 && uint32(index) == f.RetryUploadPacket && !retried) {
			retried = true
			if !p.raw([]byte{0x15}) {
				return false
			}
			continue
		}
		if index > 0 {
			data = append(data, chunk...)
			if len(data) > 32*1024*1024 {
				return false
			}
		}
		index++
		if !p.raw([]byte{6}) {
			return false
		}
	}
}

func (p *peer) downloadText(r *bufio.Reader, name string) bool {
	p.s.mu.Lock()
	data, ok := p.s.files[name]
	if name == "/sd/config.txt" && p.s.faults.CompressedConfig {
		data, ok = p.s.files["/sd/gcodes/.lz/nfig.txt"]
	}
	data = append([]byte(nil), data...)
	p.s.mu.Unlock()
	if !ok {
		return p.raw([]byte{0x16})
	}
	b, err := r.ReadByte()
	if err != nil || b != 'C' {
		return false
	}
	sum := md5.Sum(data)
	chunks := [][]byte{[]byte(fmt.Sprintf("%x", sum))}
	for start := 0; start < len(data); start += 8192 {
		chunks = append(chunks, data[start:min(start+8192, len(data))])
	}
	for index, chunk := range chunks {
		packet, _ := protocol.EncodeFilePacket(byte(index), chunk)
		if index == 1 && p.s.fault().CorruptDownload {
			packet[len(packet)-1] ^= 1
		}
		acked := false
		for retry := 0; retry < 4; retry++ {
			if !p.raw(packet) {
				return false
			}
			ack, err := r.ReadByte()
			if err != nil {
				return false
			}
			if ack == 6 {
				acked = true
				break
			}
			if ack == 0x16 {
				_, err = r.ReadByte()
				return err == nil
			}
			if ack != 0x15 {
				return false
			}
		}
		if !acked {
			return false
		}
	}
	if !p.raw([]byte{4}) {
		return false
	}
	ack, err := r.ReadByte()
	return err == nil && ack == 6 && p.raw([]byte("Info: download success\r\n"))
}
