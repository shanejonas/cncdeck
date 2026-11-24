package carvera

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"cncdeck/protocol"
)

// This peer implements only the documented legacy inspection/storage exchange.
// Test faults change wire replies without changing production transport code.
type legacyPeer struct {
	mu              sync.Mutex
	l               net.Listener
	connections     map[net.Conn]bool
	files           map[string][]byte
	directory       bool
	commands        []string
	rejectUpload    bool
	corruptDownload bool
	dropUpload      bool
	wg              sync.WaitGroup
}

func startLegacyPeer(t *testing.T) *legacyPeer {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	p := &legacyPeer{l: l, connections: map[net.Conn]bool{}, files: map[string][]byte{}}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			p.mu.Lock()
			p.connections[c] = true
			p.mu.Unlock()
			p.wg.Add(1)
			go p.serve(c)
		}
	}()
	t.Cleanup(func() {
		l.Close()
		p.mu.Lock()
		for c := range p.connections {
			c.Close()
		}
		p.mu.Unlock()
		p.wg.Wait()
	})
	return p
}
func (p *legacyPeer) serve(c net.Conn) {
	defer p.wg.Done()
	defer func() { c.Close(); p.mu.Lock(); delete(p.connections, c); p.mu.Unlock() }()
	r := bufio.NewReader(c)
	for {
		b, e := r.ReadByte()
		if e != nil {
			return
		}
		if b == '?' {
			io.WriteString(c, "<Idle|MPos:0,0,0|F:0,0,100|S:0,0,100>\n")
			continue
		}
		line, e := r.ReadString('\n')
		if e != nil {
			return
		}
		cmd := strings.TrimSpace(string(b) + line)
		p.mu.Lock()
		p.commands = append(p.commands, cmd)
		p.mu.Unlock()
		switch {
		case cmd == "model":
			io.WriteString(c, "model = CA1, 2, 1, 0\n")
		case cmd == "version":
			io.WriteString(c, "version = 2.")
			io.WriteString(c, "0.0c\n")
		case cmd == "diagnose":
			io.WriteString(c, "{P:0,0}\n")
		case strings.HasPrefix(cmd, "ls -s -e "):
			p.mu.Lock()
			exists := p.directory
			var listing strings.Builder
			for name, data := range p.files {
				fmt.Fprintf(&listing, "%s %d 20261023000000\r\n", path.Base(name), len(data))
			}
			p.mu.Unlock()
			if !exists {
				c.Write([]byte{0x16})
				io.WriteString(c, "Could not open directory\r\n")
			} else {
				io.WriteString(c, listing.String())
				c.Write([]byte{4})
			}
		case strings.HasPrefix(cmd, "mkdir "):
			p.mu.Lock()
			p.directory = true
			p.mu.Unlock()
			c.Write([]byte{4})
			io.WriteString(c, "created directory /sd/headless-tests\r\n")
		case strings.HasPrefix(cmd, "rm "):
			name := strings.TrimSuffix(strings.TrimPrefix(cmd, "rm "), " -e")
			p.mu.Lock()
			delete(p.files, name)
			p.mu.Unlock()
			c.Write([]byte{4})
		case strings.HasPrefix(cmd, "upload "):
			if !p.upload(c, r, strings.TrimPrefix(cmd, "upload ")) {
				return
			}
		case strings.HasPrefix(cmd, "download "):
			if !p.download(c, r, strings.TrimPrefix(cmd, "download ")) {
				return
			}
		default:
			io.WriteString(c, "error: unsupported\n")
		}
	}
}
func (p *legacyPeer) upload(c net.Conn, r *bufio.Reader, name string) bool {
	c.Write([]byte{'C'})
	expected := byte(0)
	metadata := false
	rejected := false
	var data []byte
	for {
		first, e := r.ReadByte()
		if e != nil {
			return false
		}
		switch first {
		case 0x16:
			r.ReadByte()
			c.Write([]byte{6})
			return true
		case 4:
			c.Write([]byte{6})
			p.mu.Lock()
			p.files[name] = data
			p.mu.Unlock()
			io.WriteString(c, "Info: upload success\r\n")
			return true
		case 1, 2:
			size, _ := protocol.FilePacketSize(first)
			packet := make([]byte, size)
			packet[0] = first
			if _, e = io.ReadFull(r, packet[1:]); e != nil {
				return false
			}
			seq, b, e := protocol.DecodeFilePacket(packet)
			if e != nil || seq != expected {
				c.Write([]byte{0x15})
				continue
			}
			p.mu.Lock()
			reject, drop := p.rejectUpload, p.dropUpload
			p.mu.Unlock()
			if drop && metadata {
				return false
			}
			if reject && metadata && !rejected {
				rejected = true
				c.Write([]byte{0x15})
				continue
			}
			if metadata {
				data = append(data, b...)
			} else {
				metadata = true
			}
			expected++
			c.Write([]byte{6})
		default:
			return false
		}
	}
}
func (p *legacyPeer) download(c net.Conn, r *bufio.Reader, name string) bool {
	p.mu.Lock()
	data, exists := p.files[name]
	corrupt := p.corruptDownload
	p.mu.Unlock()
	if !exists {
		c.Write([]byte{0x16})
		return true
	}
	first, e := r.ReadByte()
	if e != nil || first != 'C' {
		return false
	}
	sum := md5.Sum(data)
	chunks := [][]byte{[]byte(fmt.Sprintf("%x", sum))}
	for start := 0; start < len(data); start += 8192 {
		chunks = append(chunks, data[start:min(start+8192, len(data))])
	}
	for i, b := range chunks {
		packet, _ := protocol.EncodeFilePacket(byte(i), b)
		if corrupt && i == 1 {
			packet[len(packet)-1] ^= 1
		}
		for tries := 0; tries < 5; tries++ {
			c.Write(packet)
			ack, e := r.ReadByte()
			if e != nil {
				return false
			}
			if ack == 6 {
				break
			}
			if ack == 0x16 {
				r.ReadByte()
				return true
			}
			if ack != 0x15 {
				return false
			}
			if tries == 4 {
				return false
			}
		}
	}
	c.Write([]byte{4})
	ack, e := r.ReadByte()
	if e != nil || ack != 6 {
		return false
	}
	io.WriteString(c, "Info: download success\r\n")
	return true
}
func legacyMachine(t *testing.T, p *legacyPeer, cap Capability) *Controller {
	t.Helper()
	c, e := Open(context.Background(), Config{Target: p.l.Addr().String(), Protocol: "legacy", Capability: cap, PollInterval: time.Hour, Timeout: time.Second})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(c.Close)
	return c
}
func TestLegacyReadOnlyInspection(t *testing.T) {
	p := startLegacyPeer(t)
	c := legacyMachine(t, p, ReadOnly)
	ctx := context.Background()
	if _, e := c.Refresh(ctx); e != nil {
		t.Fatal(e)
	}
	id, e := c.Identity(ctx)
	if e != nil || id["version"] != "2.0.0c" {
		t.Fatal(id, e)
	}
	if _, e = c.Diagnostic(ctx); e != nil {
		t.Fatal(e)
	}
	if e = c.Reconnect(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Refresh(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Upload(ctx, "test.txt", []byte("no")); e != ErrForbidden {
		t.Fatal(e)
	}
	if _, e = c.Command(ctx, "M3"); e != ErrForbidden {
		t.Fatal(e)
	}
}
func TestLegacyFileRoundTripAndExplicitRetry(t *testing.T) {
	p := startLegacyPeer(t)
	p.rejectUpload = true
	c := legacyMachine(t, p, Storage)
	data := bytes.Repeat([]byte{0, 1, 2, 4, 6, 0x15, 0x16, 0x18, 0x1a, 0xff, '\n'}, 1600)
	ctx := context.Background()
	f, e := c.Upload(ctx, "stationary-test.txt", data)
	if e != nil || !f.Verified {
		t.Fatal(f, e)
	}
	if len(f.Path) > 63 {
		t.Fatal("generated path exceeds legacy firmware limit", f.Path)
	}
	entries, e := c.ListFiles(ctx)
	if e != nil || len(entries) != 1 || entries[0].Size != int64(len(data)) {
		t.Fatal(entries, e)
	}
	got, e := c.Download(ctx, f.Path)
	if e != nil || !bytes.Equal(got, data) {
		t.Fatal(e)
	}
	if e = c.Delete(ctx, f.Path); e != nil {
		t.Fatal(e)
	}
}
func TestLegacyTransferFailures(t *testing.T) {
	for _, fault := range []string{"drop", "crc"} {
		t.Run(fault, func(t *testing.T) {
			p := startLegacyPeer(t)
			p.dropUpload = fault == "drop"
			p.corruptDownload = fault == "crc"
			c := legacyMachine(t, p, Storage)
			f, e := c.Upload(context.Background(), "test.txt", []byte("unverified"))
			if e == nil || f.Verified {
				t.Fatal(f, e)
			}
		})
	}
}
