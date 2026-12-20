package simulator

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"cncdeck/protocol"
)

func intPtrSim(v int) *int          { return &v }
func floatPtrSim(v float64) *float64 { return &v }

type legacyTestClient struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func dialLegacySim(t *testing.T, s *Server) *legacyTestClient {
	t.Helper()
	conn, err := net.DialTimeout("tcp", s.Address(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &legacyTestClient{t: t, conn: conn, r: bufio.NewReader(conn)}
}

func (c *legacyTestClient) writeBytes(b []byte) {
	c.t.Helper()
	_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.conn.Write(b); err != nil {
		c.t.Fatalf("legacy write failed: %v", err)
	}
}

func (c *legacyTestClient) readLine(timeout time.Duration) string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	line, err := c.r.ReadString('\n')
	if err != nil {
		c.t.Fatalf("legacy readLine failed: %v", err)
	}
	return line
}

func (c *legacyTestClient) commandUntilOK(cmd string) string {
	c.t.Helper()
	c.writeBytes([]byte(cmd + "\n"))
	var out strings.Builder
	deadline := time.Now().Add(2 * time.Second)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		line, err := c.r.ReadString('\n')
		if err != nil {
			c.t.Fatalf("legacy command %q failed (got %q): %v", cmd, out.String(), err)
		}
		out.WriteString(line)
		trimmed := strings.TrimSpace(line)
		if trimmed == "ok" || strings.HasPrefix(strings.ToLower(trimmed), "error") {
			return out.String()
		}
	}
}

func (c *testClient) diagnostic() protocol.DiagnosticReport {
	c.t.Helper()
	c.send(protocol.Command, []byte("diagnose"))
	deadline := time.Now().Add(2 * time.Second)
	buf := make([]byte, 4096)
	var raw strings.Builder
	for {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if err != nil {
			c.t.Fatalf("diagnose read failed: %v", err)
		}
		for _, f := range c.dec.Feed(buf[:n]) {
			if f.Type == protocol.Diagnostic {
				raw.Write(f.Data)
				if strings.Contains(raw.String(), "}") {
					d, err := protocol.ParseDiagnostic(raw.String())
					if err != nil {
						c.t.Fatal(err)
					}
					return d
				}
			}
		}
	}
}

type queuedClient struct {
	*testClient
	pending []protocol.Frame
}

func dialQueuedSim(t *testing.T, s *Server) *queuedClient {
	t.Helper()
	return &queuedClient{testClient: dialSim(t, s)}
}

func (c *queuedClient) nextFrame(timeout time.Duration) frameOrErr {
	if len(c.pending) > 0 {
		f := c.pending[0]
		c.pending = c.pending[1:]
		return frameOrErr{frame: f}
	}
	buf := make([]byte, 16384)
	deadline := time.Now().Add(timeout)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if n > 0 {
			frames := c.dec.Feed(buf[:n])
			if len(frames) > 0 {
				c.pending = append(c.pending, frames[1:]...)
				return frameOrErr{frame: frames[0]}
			}
		}
		if err != nil {
			return frameOrErr{err: err}
		}
	}
}

func (c *queuedClient) mustFrame(timeout time.Duration) protocol.Frame {
	c.t.Helper()
	res := c.nextFrame(timeout)
	if res.err != nil {
		c.t.Fatalf("read frame failed: %v", res.err)
	}
	return res.frame
}

func (c *queuedClient) framedUpload(t *testing.T, remotePath string, payload []byte) error {
	t.Helper()
	c.send(protocol.FileStart, []byte("upload "+remotePath))
	sum := md5.Sum(payload)
	c.send(protocol.FileMD5, []byte(fmt.Sprintf("%x", sum)))

	// Wait for FileView ack
	f := c.nextFrame(2 * time.Second)
	if f.err != nil {
		return f.err
	}
	if f.frame.Type != protocol.FileView {
		return fmt.Errorf("expected FileView, got 0x%02x", f.frame.Type)
	}

	const chunkSize = 8192
	totalPackets := uint32((len(payload) + chunkSize - 1) / chunkSize)
	if totalPackets == 0 {
		totalPackets = 1
	}
	view := make([]byte, 6)
	binary.BigEndian.PutUint32(view, totalPackets)
	binary.BigEndian.PutUint16(view[4:], chunkSize)
	c.send(protocol.FileView, view)

	for {
		res := c.nextFrame(2 * time.Second)
		if res.err != nil {
			return res.err
		}
		switch res.frame.Type {
		case protocol.FileData:
			if len(res.frame.Data) != 4 {
				return fmt.Errorf("short FileData request: %d", len(res.frame.Data))
			}
			seq := binary.BigEndian.Uint32(res.frame.Data)
			start := int(seq-1) * chunkSize
			end := min(start+chunkSize, len(payload))
			var chunk []byte
			if start < len(payload) {
				chunk = payload[start:end]
			}
			pkt := make([]byte, 4+len(chunk))
			binary.BigEndian.PutUint32(pkt, seq)
			copy(pkt[4:], chunk)
			c.send(protocol.FileData, pkt)
		case protocol.FileEnd:
			// Drain the trailing Info: upload success text frame.
			_ = c.nextFrame(time.Second)
			return nil
		case protocol.FileCancel:
			return fmt.Errorf("upload canceled: %s", string(res.frame.Data))
		}
	}
}

type frameOrErr struct {
	frame protocol.Frame
	err   error
}

func (c *testClient) readFrameErr(timeout time.Duration) frameOrErr {
	buf := make([]byte, 16384)
	deadline := time.Now().Add(timeout)
	for {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if n > 0 {
			frames := c.dec.Feed(buf[:n])
			if len(frames) > 0 {
				return frameOrErr{frame: frames[0]}
			}
		}
		if err != nil {
			return frameOrErr{err: err}
		}
	}
}

func (c *queuedClient) framedDownload(t *testing.T, remotePath string) ([]byte, string, error) {
	t.Helper()
	c.send(protocol.FileStart, []byte("download "+remotePath))
	first := c.nextFrame(2 * time.Second)
	if first.err != nil {
		return nil, "", first.err
	}
	if first.frame.Type == protocol.FileCancel {
		return nil, "", fmt.Errorf("download canceled: %s", string(first.frame.Data))
	}
	if first.frame.Type != protocol.FileMD5 {
		return nil, "", fmt.Errorf("expected FileMD5, got 0x%02x", first.frame.Type)
	}
	md5Hex := strings.TrimSpace(string(first.frame.Data))

	c.send(protocol.FileView, []byte("ok\r\n"))
	view := c.nextFrame(2 * time.Second)
	if view.err != nil {
		return nil, md5Hex, view.err
	}
	if view.frame.Type != protocol.FileView || len(view.frame.Data) != 6 {
		return nil, md5Hex, fmt.Errorf("bad FileView: 0x%02x len=%d", view.frame.Type, len(view.frame.Data))
	}
	totalPackets := binary.BigEndian.Uint32(view.frame.Data)
	var out []byte
	for seq := uint32(1); seq <= totalPackets; seq++ {
		req := make([]byte, 4)
		binary.BigEndian.PutUint32(req, seq)
		c.send(protocol.FileData, req)
		pkt := c.nextFrame(2 * time.Second)
		if pkt.err != nil {
			return nil, md5Hex, pkt.err
		}
		if pkt.frame.Type == protocol.FileCancel {
			return nil, md5Hex, fmt.Errorf("download canceled at seq %d", seq)
		}
		if pkt.frame.Type != protocol.FileData || len(pkt.frame.Data) < 4 {
			return nil, md5Hex, fmt.Errorf("bad FileData frame: 0x%02x", pkt.frame.Type)
		}
		out = append(out, pkt.frame.Data[4:]...)
	}
	c.send(protocol.FileEnd, []byte("ok\r\n"))
	endFrame := c.nextFrame(2 * time.Second)
	if endFrame.err != nil {
		return nil, md5Hex, endFrame.err
	}
	if endFrame.frame.Type != protocol.FileEnd {
		return nil, md5Hex, fmt.Errorf("expected FileEnd, got 0x%02x", endFrame.frame.Type)
	}
	// Drain Info: download success
	_ = c.nextFrame(time.Second)
	return out, md5Hex, nil
}

func waitSimState(t *testing.T, c interface{ status() protocol.Report }, timeout time.Duration, pred func(protocol.Report) bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last protocol.Report
	for time.Now().Before(deadline) {
		last = c.status()
		if pred(last) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; last state=%s tool=%v", desc, last.State, last.Tool)
}

func TestSimulatorStartProtocolValidationAndFramedCommands(t *testing.T) {
	if _, err := StartProtocol("bogus", Faults{}); err == nil {
		t.Fatal("expected error for invalid wire protocol")
	}

	s, err := StartProtocol("framed", Faults{
		Version:          "2.2.0c-test",
		ToolNumber:       intPtrSim(4),
		ToolOffset:       floatPtrSim(-12.345),
		ReportedTLO:      floatPtrSim(-12.500),
		StockFixture:     &StockFixture{Min: [2]float64{-100, -100}, Max: [2]float64{-10, -10}, Top: -20},
		OpenCover:        false,
		EmergencyStop:    false,
		ProbeInput:       true,
		CalibrationInput: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := dialSim(t, s)

	// version and model
	c.send(protocol.Command, []byte("version"))
	if f := c.readFrame(time.Second); !strings.Contains(string(f.Data), "2.2.0c-test") {
		t.Fatalf("unexpected version reply: %q", string(f.Data))
	}
	c.send(protocol.Command, []byte("model"))
	if f := c.readFrame(time.Second); !strings.Contains(string(f.Data), "CA1, 2, 0, 0") {
		t.Fatalf("unexpected model reply: %q", string(f.Data))
	}

	// EXT vacuum commands M851 S100 / M852 and diagnostic reflection, plus M801/M802/M496.3 default acks.
	d := c.diagnostic()
	if d.EXT == nil || *d.EXT {
		t.Fatalf("expected initial EXT=false, got %+v", d)
	}
	if d.CoverInput == nil || !*d.CoverInput {
		t.Fatalf("expected CoverInput=true (closed), got %+v", d)
	}
	if d.ProbeTriggered == nil || !*d.ProbeTriggered || d.CalibrationTriggered == nil || !*d.CalibrationTriggered {
		t.Fatalf("expected probe & calibration inputs active, got %+v", d)
	}

	if resp := c.command("M851 S100"); !strings.Contains(resp, "ok") {
		t.Fatalf("M851 S100 failed: %q", resp)
	}
	d = c.diagnostic()
	if d.EXT == nil || !*d.EXT {
		t.Fatalf("expected EXT=true after M851 S100, got %+v", d)
	}
	if resp := c.command("M852"); !strings.Contains(resp, "ok") {
		t.Fatalf("M852 failed: %q", resp)
	}
	d = c.diagnostic()
	if d.EXT == nil || *d.EXT {
		t.Fatalf("expected EXT=false after M852, got %+v", d)
	}
	for _, cmd := range []string{"M801", "M802", "M496.3"} {
		if resp := c.command(cmd); !strings.Contains(resp, "ok") {
			t.Fatalf("%s failed: %q", cmd, resp)
		}
	}

	// G28.6 homing status
	if resp := c.command("G28.6"); !strings.Contains(resp, "X:1 Y:1 Z:1") {
		t.Fatalf("unexpected G28.6 reply: %q", resp)
	}

	// M493.4 with StockFixture + ToolOffset
	if resp := c.command("M493.4"); !strings.Contains(resp, "-115.3400") || !strings.Contains(resp, "-127.6850") {
		t.Fatalf("unexpected M493.4 reply: %q", resp)
	}

	// $# with ReportedTLO override
	if resp := c.command("$#"); !strings.Contains(resp, "[TL0:-12.5000]") {
		t.Fatalf("expected ReportedTLO in $#: %q", resp)
	}

	// G10 L2 P1..P6 with rotation and error paths
	for p := 1; p <= 6; p++ {
		cmd := fmt.Sprintf("G10 L2 P%d X%d.0 Y%d.0 Z-5.0 R%.2f", p, -10*p, -5*p, float64(p)*0.5)
		if resp := c.command(cmd); !strings.Contains(resp, "ok") {
			t.Fatalf("%s failed: %q", cmd, resp)
		}
	}
	// G10 L20 P0 (active WCS) with ToolOffset applied on Z
	if resp := c.command("G10 L20 P0 X1 Y2 Z3"); !strings.Contains(resp, "ok") {
		t.Fatalf("G10 L20 P0 failed: %q", resp)
	}
	for _, bad := range []string{
		"G10 L2 P1 X",
		"G10 L2 P1 XNaN",
		"G10 L2 P1 R400",
		"G10 L2 P1 Q5",
		"G10 L99 P1 X1",
		"G10 L2 P7 X1",
		"G10 L2 P1",
	} {
		if resp := c.command(bad); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected error for %q, got %q", bad, resp)
		}
	}

	// Spindle M3/M4/M5 and $G modal reflection
	if resp := c.command("M3 S12000"); !strings.Contains(resp, "ok") {
		t.Fatalf("M3 S12000 failed: %q", resp)
	}
	if modal := c.command("$G"); !strings.Contains(modal, " M3 ") || !strings.Contains(modal, " T4 ") {
		t.Fatalf("unexpected $G while spinning: %q", modal)
	}
	if resp := c.command("M4 S-10"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected error for M4 S-10, got %q", resp)
	}
	if resp := c.command("M4 S8000"); !strings.Contains(resp, "ok") {
		t.Fatalf("M4 S8000 failed: %q", resp)
	}
	// Motion refused while spindle is running
	if resp := c.command("G53 G0 X-10"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected motion refused while spindle spinning, got %q", resp)
	}
	if resp := c.command("M5"); !strings.Contains(resp, "ok") {
		t.Fatalf("M5 failed: %q", resp)
	}

	// M120/G91/M121 modal stack and $G
	if resp := c.command("M120"); !strings.Contains(resp, "ok") {
		t.Fatalf("M120 failed: %q", resp)
	}
	if resp := c.command("G91"); !strings.Contains(resp, "ok") {
		t.Fatalf("G91 failed: %q", resp)
	}
	if modal := c.command("$G"); !strings.Contains(modal, " G91 ") {
		t.Fatalf("expected G91 in $G, got %q", modal)
	}
	if resp := c.command("M121"); !strings.Contains(resp, "ok") {
		t.Fatalf("M121 failed: %q", resp)
	}
	if modal := c.command("$G"); !strings.Contains(modal, " G90 ") {
		t.Fatalf("expected G90 restored by M121, got %q", modal)
	}

	// Invalid overrides
	for _, bad := range []string{"M220 S", "M220 X100", "M220 SNaN"} {
		if resp := c.command(bad); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected error for %q, got %q", bad, resp)
		}
	}

	// M6 invalid and valid, M490.2, M491
	if resp := c.command("M6 Tbad"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected error for M6 Tbad, got %q", resp)
	}
	if resp := c.command("M490.2"); !strings.Contains(strings.ToLower(resp), "error") {
		t.Fatalf("expected error for M490.2 outside Tool state, got %q", resp)
	}
	if resp := c.command("M491"); !strings.Contains(resp, "ok") {
		t.Fatalf("M491 failed: %q", resp)
	}
	waitSimState(t, c, 3*time.Second, func(st protocol.Report) bool { return st.State == "Idle" }, "Idle after M491")
	if resp := c.command("M6 T7"); !strings.Contains(resp, "ok") {
		t.Fatalf("M6 T7 failed: %q", resp)
	}
	if st := c.status(); st.State != "Tool" {
		t.Fatalf("expected Tool state after M6 T7, got %s", st.State)
	}
	if resp := c.command("M490.2"); !strings.Contains(resp, "ok") {
		t.Fatalf("M490.2 failed: %q", resp)
	}
	waitSimState(t, c, 3*time.Second, func(st protocol.Report) bool { return st.State == "Idle" && len(st.Tool) > 0 && int(st.Tool[0]) == 7 }, "Idle + Tool 7 after M490.2")

	// Commands log verification & wcsName out-of-range fallback
	if cmds := s.Commands(); len(cmds) < 15 {
		t.Fatalf("expected recorded commands, got %d", len(cmds))
	}
	if got := wcsName(-1); got != "G54" {
		t.Fatalf("wcsName(-1) = %q, want G54", got)
	}
	if got := wcsName(99); got != "G54" {
		t.Fatalf("wcsName(99) = %q, want G54", got)
	}
}

func TestSimulatorLegacyProtocolCommandsAndTransfers(t *testing.T) {
	s, err := StartProtocol("legacy", Faults{
		CompressedConfig:           true,
		ExistingCompressedFirmware: true,
		RetryUploadPacket:          1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := dialLegacySim(t, s)

	// Realtime status query '?'
	c.writeBytes([]byte{'?'})
	statusLine := c.readLine(time.Second)
	if !strings.HasPrefix(statusLine, "<Idle|") {
		t.Fatalf("unexpected legacy status: %q", statusLine)
	}

	// Commands in legacy mode: M851 S100, M852, G28.6, $G, $#, M220, M223, mkdir, ls -s -e
	if resp := c.commandUntilOK("M851 S100"); !strings.Contains(resp, "ok") {
		t.Fatalf("legacy M851 S100 failed: %q", resp)
	}
	if resp := c.commandUntilOK("M852"); !strings.Contains(resp, "ok") {
		t.Fatalf("legacy M852 failed: %q", resp)
	}
	if resp := c.commandUntilOK("M220 S110"); !strings.Contains(resp, "ok") {
		t.Fatalf("legacy M220 failed: %q", resp)
	}
	if resp := c.commandUntilOK("M223 S95"); !strings.Contains(resp, "ok") {
		t.Fatalf("legacy M223 failed: %q", resp)
	}
	if resp := c.commandUntilOK("G28.6"); !strings.Contains(resp, "X:1 Y:1 Z:1") {
		t.Fatalf("legacy G28.6 failed: %q", resp)
	}
	if resp := c.commandUntilOK("$G"); !strings.Contains(resp, "G54") {
		t.Fatalf("legacy $G failed: %q", resp)
	}
	if resp := c.commandUntilOK("$#"); !strings.Contains(resp, "[G54:") {
		t.Fatalf("legacy $# failed: %q", resp)
	}

	// mkdir in legacy mode sends ListEnd (0x04) then "created directory ..."
	c.writeBytes([]byte("mkdir /sd/headless-leg\n"))
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	b, err := c.r.ReadByte()
	if err != nil || b != 4 {
		t.Fatalf("expected 0x04 after legacy mkdir, got 0x%02x err=%v", b, err)
	}
	if line := c.readLine(time.Second); !strings.Contains(line, "created directory /sd/headless-leg") {
		t.Fatalf("unexpected legacy mkdir reply: %q", line)
	}

	// Legacy XMODEM upload with RetryUploadPacket=1
	payload := bytes.Repeat([]byte("G1 X10 Y20 F300\n"), 600) // >8192 bytes (2 chunks)
	sum := md5.Sum(payload)
	c.writeBytes([]byte("upload /sd/headless-leg/job.nc\n"))
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	ch, err := c.r.ReadByte()
	if err != nil || ch != 'C' {
		t.Fatalf("expected 'C' for legacy upload, got 0x%02x err=%v", ch, err)
	}

	sendLegacyPkt := func(seq byte, chunk []byte, expectNAKFirst bool) {
		t.Helper()
		pkt, err := protocol.EncodeFilePacket(seq, chunk)
		if err != nil {
			t.Fatal(err)
		}
		c.writeBytes(pkt)
		_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		ack, err := c.r.ReadByte()
		if err != nil {
			t.Fatalf("seq %d read ack failed: %v", seq, err)
		}
		if expectNAKFirst {
			if ack != 0x15 {
				t.Fatalf("expected NAK (0x15) on seq %d retry, got 0x%02x", seq, ack)
			}
			c.writeBytes(pkt)
			ack, err = c.r.ReadByte()
			if err != nil || ack != 6 {
				t.Fatalf("seq %d retry ack failed: 0x%02x err=%v", seq, ack, err)
			}
			return
		}
		if ack != 6 {
			t.Fatalf("expected ACK (0x06) on seq %d, got 0x%02x", seq, ack)
		}
	}
	sendLegacyPkt(0, []byte(fmt.Sprintf("%x", sum)), false)
	sendLegacyPkt(1, payload[:8192], true)
	sendLegacyPkt(2, payload[8192:], false)
	c.writeBytes([]byte{4}) // EOT
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if ack, err := c.r.ReadByte(); err != nil || ack != 6 {
		t.Fatalf("expected EOT ACK, got 0x%02x err=%v", ack, err)
	}
	if line := c.readLine(time.Second); !strings.Contains(line, "upload success") {
		t.Fatalf("unexpected upload success line: %q", line)
	}

	// Legacy ls -s -e
	c.writeBytes([]byte("ls -s -e /sd/headless-leg\n"))
	line := c.readLine(time.Second)
	if !strings.Contains(line, "job.nc") {
		t.Fatalf("expected job.nc in ls output, got %q", line)
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	if endByte, err := c.r.ReadByte(); err != nil || endByte != 4 {
		t.Fatalf("expected 0x04 ListEnd, got 0x%02x err=%v", endByte, err)
	}

	// Legacy download with NAK retry on packet 1
	c.writeBytes([]byte("download /sd/headless-leg/job.nc\n"))
	c.writeBytes([]byte{'C'})
	var downloaded []byte
	nakSent := false
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		hdr, err := c.r.ReadByte()
		if err != nil {
			t.Fatalf("legacy download read failed: %v", err)
		}
		if hdr == 4 {
			c.writeBytes([]byte{6})
			break
		}
		sz, err := protocol.FilePacketSize(hdr)
		if err != nil {
			t.Fatalf("FilePacketSize(0x%02x): %v", hdr, err)
		}
		pkt := make([]byte, sz)
		pkt[0] = hdr
		if _, err := io.ReadFull(c.r, pkt[1:]); err != nil {
			t.Fatal(err)
		}
		seq, chunk, err := protocol.DecodeFilePacket(pkt)
		if err != nil {
			t.Fatal(err)
		}
		if seq == 1 && !nakSent {
			nakSent = true
			c.writeBytes([]byte{0x15}) // request retransmit
			continue
		}
		c.writeBytes([]byte{6})
		if seq > 0 {
			downloaded = append(downloaded, chunk...)
		}
	}
	if line := c.readLine(time.Second); !strings.Contains(line, "download success") {
		t.Fatalf("expected download success, got %q", line)
	}
	if !bytes.Equal(downloaded, payload) {
		t.Fatalf("legacy downloaded payload mismatch: got %d bytes, want %d", len(downloaded), len(payload))
	}

	// Legacy CompressedConfig download (/sd/config.txt returns /sd/gcodes/.lz/nfig.txt)
	c.writeBytes([]byte("download /sd/config.txt\n"))
	c.writeBytes([]byte{'C'})
	var cfgData []byte
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		hdr, err := c.r.ReadByte()
		if err != nil {
			t.Fatal(err)
		}
		if hdr == 4 {
			c.writeBytes([]byte{6})
			break
		}
		sz, _ := protocol.FilePacketSize(hdr)
		pkt := make([]byte, sz)
		pkt[0] = hdr
		_, _ = io.ReadFull(c.r, pkt[1:])
		seq, chunk, err := protocol.DecodeFilePacket(pkt)
		if err != nil {
			t.Fatal(err)
		}
		c.writeBytes([]byte{6})
		if seq > 0 {
			cfgData = append(cfgData, chunk...)
		}
	}
	_ = c.readLine(time.Second)
	if !strings.Contains(string(cfgData), "opaque-compressed-test-secret") {
		t.Fatalf("expected compressed config bytes, got %q", string(cfgData))
	}

	// Legacy missing download returns 0x16
	c.writeBytes([]byte("download /sd/does-not-exist.nc\n"))
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	if b, err := c.r.ReadByte(); err != nil || b != 0x16 {
		t.Fatalf("expected 0x16 for missing legacy download, got 0x%02x err=%v", b, err)
	}

	// Legacy upload cancel (0x16, 0x16 -> ACK 0x06)
	c.writeBytes([]byte("upload /sd/headless-leg/canceled.nc\n"))
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = c.r.ReadByte() // 'C'
	c.writeBytes([]byte{0x16, 0x16})
	if ack, err := c.r.ReadByte(); err != nil || ack != 6 {
		t.Fatalf("expected ACK after upload cancel, got 0x%02x err=%v", ack, err)
	}

	// Legacy download cancel (0x16, 0x16) and CorruptDownload
	s.SetFaults(Faults{CorruptDownload: true})
	c.writeBytes([]byte("download /sd/headless-leg/job.nc\n"))
	c.writeBytes([]byte{'C'})
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	// Packet 0 (MD5)
	hdr, _ := c.r.ReadByte()
	sz, _ := protocol.FilePacketSize(hdr)
	pkt := make([]byte, sz)
	pkt[0] = hdr
	_, _ = io.ReadFull(c.r, pkt[1:])
	c.writeBytes([]byte{6})
	// Packet 1 (corrupted CRC)
	hdr, _ = c.r.ReadByte()
	sz, _ = protocol.FilePacketSize(hdr)
	pkt = make([]byte, sz)
	pkt[0] = hdr
	_, _ = io.ReadFull(c.r, pkt[1:])
	if _, _, err := protocol.DecodeFilePacket(pkt); err == nil {
		t.Fatal("expected CRC corruption error on legacy packet 1")
	}
	c.writeBytes([]byte{0x16, 0x16})

	// Legacy DropUploadPacket closes connection
	s.SetFaults(Faults{DropUploadPacket: 1})
	c.writeBytes([]byte("upload /sd/headless-leg/drop.nc\n"))
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = c.r.ReadByte() // 'C'
	sendLegacyPkt(0, []byte(fmt.Sprintf("%x", sum)), false)
	pkt1, _ := protocol.EncodeFilePacket(1, []byte("abc"))
	c.writeBytes(pkt1)
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c.r.ReadByte(); err == nil {
		t.Fatal("expected disconnect on legacy DropUploadPacket=1")
	}
}

func TestSimulatorFramedFileTransfersAndFaults(t *testing.T) {
	s, err := Start(Faults{
		MissingConfig:     true,
		RetryUploadPacket: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := dialQueuedSim(t, s)

	// MissingConfig causes download /sd/config.txt to cancel
	if _, _, err := c.framedDownload(t, "/sd/config.txt"); err == nil {
		t.Fatal("expected error downloading missing config.txt")
	}

	// mkdir new and duplicate
	c.send(protocol.Command, []byte("mkdir /sd/headless-files"))
	if f := c.mustFrame(time.Second); f.Type != protocol.ListEnd {
		t.Fatalf("expected ListEnd on mkdir, got 0x%02x", f.Type)
	}
	c.send(protocol.Command, []byte("mkdir /sd/headless-files"))
	if f := c.mustFrame(time.Second); f.Type != protocol.ListError {
		t.Fatalf("expected ListError on duplicate mkdir, got 0x%02x", f.Type)
	}

	// ls -s missing dir
	c.send(protocol.Command, []byte("ls -s /sd/no-such-dir"))
	if f := c.mustFrame(time.Second); f.Type != protocol.ListError {
		t.Fatalf("expected ListError on missing dir, got 0x%02x", f.Type)
	}

	// Upload multi-packet file with RetryUploadPacket=1
	payload := bytes.Repeat([]byte("G0 X1 Y2 Z3\n"), 900) // >8192 bytes
	if err := c.framedUpload(t, "/sd/headless-files/part.nc", payload); err != nil {
		t.Fatalf("framedUpload failed: %v", err)
	}

	// ls -s existing dir
	c.send(protocol.Command, []byte("ls -s /sd/headless-files"))
	var listed strings.Builder
	for {
		f := c.mustFrame(time.Second)
		if f.Type == protocol.ListData {
			listed.Write(f.Data)
		} else if f.Type == protocol.ListEnd {
			break
		} else {
			t.Fatalf("unexpected frame during ls: 0x%02x", f.Type)
		}
	}
	if !strings.Contains(listed.String(), "part.nc") {
		t.Fatalf("part.nc missing from ls output: %q", listed.String())
	}

	// Download and verify MD5
	got, md5Hex, err := c.framedDownload(t, "/sd/headless-files/part.nc")
	if err != nil {
		t.Fatalf("framedDownload failed: %v", err)
	}
	wantSum := fmt.Sprintf("%x", md5.Sum(payload))
	if md5Hex != wantSum || !bytes.Equal(got, payload) {
		t.Fatalf("download mismatch: md5=%s want=%s len=%d want=%d", md5Hex, wantSum, len(got), len(payload))
	}

	// CorruptDownload flips a bit in downloaded payload so MD5 mismatches
	s.SetFaults(Faults{CorruptDownload: true})
	corrupt, corruptMD5, err := c.framedDownload(t, "/sd/headless-files/part.nc")
	if err != nil {
		t.Fatalf("corrupt framedDownload failed: %v", err)
	}
	if fmt.Sprintf("%x", md5.Sum(corrupt)) == corruptMD5 {
		t.Fatal("expected CorruptDownload to alter payload bytes")
	}

	// CompressedConfig in framed mode
	s.mu.Lock()
	s.files["/sd/gcodes/.lz/nfig.txt"] = []byte("framed-compressed-config")
	s.mu.Unlock()
	s.SetFaults(Faults{CompressedConfig: true})
	cfgBytes, _, err := c.framedDownload(t, "/sd/config.txt")
	if err != nil || string(cfgBytes) != "framed-compressed-config" {
		t.Fatalf("framed CompressedConfig mismatch: %q err=%v", string(cfgBytes), err)
	}

	// FileCancel during upload + FileRetry + out-of-order seq
	s.SetFaults(Faults{})
	c.send(protocol.FileStart, []byte("upload /sd/headless-files/cancel.nc"))
	c.send(protocol.FileMD5, []byte("deadbeef"))
	_ = c.mustFrame(time.Second) // FileView
	view := make([]byte, 6)
	binary.BigEndian.PutUint32(view, 1)
	binary.BigEndian.PutUint16(view[4:], 8192)
	c.send(protocol.FileView, view)
	_ = c.mustFrame(time.Second) // FileData req seq 1
	// Send wrong seq (99) to trigger re-request, then FileRetry, then FileCancel
	wrong := make([]byte, 8)
	binary.BigEndian.PutUint32(wrong, 99)
	c.send(protocol.FileData, wrong)
	_ = c.mustFrame(time.Second)
	c.send(protocol.FileRetry, nil)
	_ = c.mustFrame(time.Second)
	c.send(protocol.FileCancel, nil)

	// Out-of-range download packet triggers FileCancel
	c.send(protocol.FileStart, []byte("download /sd/headless-files/part.nc"))
	_ = c.mustFrame(time.Second) // FileMD5
	c.send(protocol.FileView, []byte("ok\r\n"))
	_ = c.mustFrame(time.Second) // FileView
	badSeq := make([]byte, 4)
	binary.BigEndian.PutUint32(badSeq, 999)
	c.send(protocol.FileData, badSeq)
	if f := c.mustFrame(time.Second); f.Type != protocol.FileCancel {
		t.Fatalf("expected FileCancel for out-of-range download seq, got 0x%02x", f.Type)
	}
	c.send(protocol.FileCancel, nil)

	// rm existing and missing file
	c.send(protocol.Command, []byte("rm /sd/headless-files/part.nc"))
	if f := c.mustFrame(time.Second); f.Type != protocol.ListEnd {
		t.Fatalf("expected ListEnd on rm, got 0x%02x", f.Type)
	}
	c.send(protocol.Command, []byte("rm /sd/headless-files/part.nc"))
	if f := c.mustFrame(time.Second); f.Type != protocol.ListError {
		t.Fatalf("expected ListError on second rm, got 0x%02x", f.Type)
	}

	// DropUploadPacket disconnects peer
	s.SetFaults(Faults{DropUploadPacket: 1})
	if err := c.framedUpload(t, "/sd/headless-files/drop.nc", []byte("hello")); err == nil {
		t.Fatal("expected error when DropUploadPacket=1")
	}
}

func TestSimulatorProbeFaultModesAndFixtures(t *testing.T) {
	t.Run("all probe fault modes", func(t *testing.T) {
		for _, mode := range []string{"no-contact", "triggered", "malformed", "timeout", "disconnect", "default"} {
			t.Run(mode, func(t *testing.T) {
				f := Faults{ProbeDelay: 5 * time.Millisecond}
				if mode != "default" {
					f.Probe = mode
				}
				s, err := Start(f)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				c := dialSim(t, s)

				switch mode {
				case "default":
					resp := c.command("G38.2 Z-10 F60")
					if !strings.Contains(resp, "[PRB:0,0,5:1]") {
						t.Fatalf("expected default PRB hit, got %q", resp)
					}
				case "no-contact":
					resp := c.command("G38.2 Z-10 F60")
					if !strings.Contains(resp, "[PRB:0,0,5:0]") {
						t.Fatalf("expected no-contact PRB, got %q", resp)
					}
				case "triggered":
					resp := c.command("G38.2 Z-10 F60")
					if !strings.Contains(resp, "triggered before move") {
						t.Fatalf("expected triggered error, got %q", resp)
					}
				case "malformed":
					resp := c.command("G38.2 Z-10 F60")
					if !strings.Contains(resp, "[PRB:garbage]") {
						t.Fatalf("expected malformed PRB, got %q", resp)
					}
				case "timeout":
					c.send(protocol.Command, []byte("G38.2 Z-10 F60"))
					if res := c.readFrameErr(120 * time.Millisecond); res.err == nil {
						t.Fatalf("expected timeout without reply, got frame 0x%02x %q", res.frame.Type, string(res.frame.Data))
					}
				case "disconnect":
					c.send(protocol.Command, []byte("G38.2 Z-10 F60"))
					if res := c.readFrameErr(time.Second); res.err == nil {
						t.Fatalf("expected disconnect error, got frame 0x%02x", res.frame.Type)
					}
				}
			})
		}
	})

	t.Run("StockFixture JawFixture JawStart and BoreBottomZ", func(t *testing.T) {
		// StockFixture top Z, +X, -X, +Y, -Y
		sStock, err := Start(Faults{
			ProbeDelay: 5 * time.Millisecond,
			StockFixture: &StockFixture{
				Min: [2]float64{-120, -90},
				Max: [2]float64{-60, -30},
				Top: -25.0,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sStock.Close()
		cs := dialSim(t, sStock)
		sStock.SetPosition([3]float64{-90, -60, -15})
		if resp := cs.command("G38.2 Z-20 F60"); !strings.Contains(resp, "[PRB:-90.000,-60.000,-25.000:1]") {
			t.Fatalf("StockFixture Z top mismatch: %q", resp)
		}
		sStock.SetPosition([3]float64{-125, -60, -28})
		if resp := cs.command("G38.2 X10 F60"); !strings.Contains(resp, "[PRB:-120.000,-60.000,-28.000:1]") {
			t.Fatalf("StockFixture +X mismatch: %q", resp)
		}
		sStock.SetPosition([3]float64{-55, -60, -28})
		if resp := cs.command("G38.2 X-10 F60"); !strings.Contains(resp, "[PRB:-60.000,-60.000,-28.000:1]") {
			t.Fatalf("StockFixture -X mismatch: %q", resp)
		}

		// JawFixture normal and blocked-descent
		sJaw, err := Start(Faults{
			ProbeDelay: 5 * time.Millisecond,
			JawFixture: &JawFixture{
				TopXY:      [2]float64{-80, -50},
				TopZ:       -30.0,
				FaceAxis:   1,
				FaceSign:   -1,
				FaceCenter: -55.0,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sJaw.Close()
		cj := dialSim(t, sJaw)
		sJaw.SetPosition([3]float64{-80, -50, -20})
		if resp := cj.command("G38.2 Z-15 F60"); !strings.Contains(resp, "[PRB:-80.000,-50.000,-30.000:1]") {
			t.Fatalf("JawFixture top Z mismatch: %q", resp)
		}
		sJaw.SetPosition([3]float64{-75, -50, -34})
		if resp := cj.command("G38.2 Y-10 F60"); !strings.Contains(resp, ":1]") {
			t.Fatalf("JawFixture face hit mismatch: %q", resp)
		}
		sJaw.SetFaults(Faults{
			ProbeDelay: 5 * time.Millisecond,
			Probe:      "blocked-descent",
			JawFixture: &JawFixture{TopXY: [2]float64{-80, -50}, TopZ: -30.0, FaceAxis: 1, FaceSign: -1, FaceCenter: -55.0},
		})
		sJaw.SetPosition([3]float64{-75, -40, -20})
		if resp := cj.command("G38.3 Z-10 F60"); !strings.Contains(resp, "[PRB:-75.000,-40.000,-25.000:1]") {
			t.Fatalf("JawFixture blocked-descent mismatch: %q", resp)
		}

		// JawStart linear face search and unsupported Z
		sStart, err := Start(Faults{
			ProbeDelay: 5 * time.Millisecond,
			JawStart:   &[3]float64{-50, -40, -20},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sStart.Close()
		cSt := dialSim(t, sStart)
		if resp := cSt.command("G38.2 Y-5 F60"); !strings.Contains(resp, "[PRB:-50.000,-41.000,-20.000:1]") {
			t.Fatalf("JawStart Y-5 mismatch: %q", resp)
		}
		if resp := cSt.command("G38.2 Z-5 F60"); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected error for JawStart Z search, got %q", resp)
		}

		// ProbeTargets Bore BottomZ, Box top, invalid axis/cmd
		botZ := -35.0
		sTgt, err := Start(Faults{
			ProbeDelay: 5 * time.Millisecond,
			ProbeTargets: &ProbeTargets{
				BallRadius: 1.0,
				Bore:       &ProbeBore{Center: [2]float64{-50, -50}, Radius: 10, TopZ: -20, BottomZ: &botZ},
				Box:        &ProbeBox{Min: [2]float64{-120, -120}, Max: [2]float64{-100, -100}, Top: -18},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sTgt.Close()
		ct := dialSim(t, sTgt)
		sTgt.SetPosition([3]float64{-50, -50, -25})
		if resp := ct.command("G38.2 Z-15 F60"); !strings.Contains(resp, "-35.000:1]") {
			t.Fatalf("expected Bore BottomZ hit, got %q", resp)
		}
		sTgt.SetPosition([3]float64{-110, -110, -10})
		if resp := ct.command("G38.2 Z-15 F60"); !strings.Contains(resp, "-18.000:1]") {
			t.Fatalf("expected Box Top hit, got %q", resp)
		}
		for _, cmd := range []string{"G38.2 A-5 F60", "G38.2 X0 F60", "G38.3 ZNaN F60", "G38.2 Y+Inf F60"} {
			resp := ct.command(cmd)
			if !strings.HasPrefix(resp, "error: invalid probe") || strings.Contains(resp, "ok") {
				t.Fatalf("expected only an error for %q, got %q", cmd, resp)
			}
		}
		// An extra ok sent separately would be read as the reply to this probe.
		sTgt.SetPosition([3]float64{-110, -110, -10})
		if resp := ct.command("G38.2 Z-15 F60"); !strings.Contains(resp, "-18.000:1]") {
			t.Fatalf("expected a fresh probe result after errors, got %q", resp)
		}
	})
}

func TestSimulatorFirmwareStagingAndProtocolTransition(t *testing.T) {
	img := []byte("synthetic-carvera-2.2.0c-firmware-image")
	imgHash := fmt.Sprintf("%x", sha256.Sum256(img))

	// Start in legacy mode with ExistingFirmware and RefuseFirmwareRename=true.
	s, err := StartProtocol("legacy", Faults{
		Version:              "1.0.0-legacy",
		ExistingFirmware:     true,
		RefuseFirmwareRename: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterFirmware(imgHash, "2.2.0c", "framed")

	// Verify mv refused when RefuseFirmwareRename=true
	cLeg := dialLegacySim(t, s)
	cLeg.writeBytes([]byte("mv /sd/firmware.bin /sd/firmware.bak\n"))
	_ = cLeg.conn.SetReadDeadline(time.Now().Add(time.Second))
	if b, err := cLeg.r.ReadByte(); err != nil || b != 0x16 {
		t.Fatalf("expected 0x16 when RefuseFirmwareRename=true, got 0x%02x err=%v", b, err)
	}

	// Allow rename, backup existing firmware, stage new firmware, verify KeepFirmwareVersion first
	s.SetFaults(Faults{Version: "1.0.0-legacy", KeepFirmwareVersion: true})
	cLeg.writeBytes([]byte("mv /sd/firmware.bin /sd/firmware.bak\n"))
	_ = cLeg.conn.SetReadDeadline(time.Now().Add(time.Second))
	if b, err := cLeg.r.ReadByte(); err != nil || b != 4 {
		t.Fatalf("expected 0x04 on valid legacy mv, got 0x%02x err=%v", b, err)
	}
	_ = cLeg.readLine(time.Second) // renamed ...

	// mv missing source fails
	cLeg.writeBytes([]byte("mv /sd/missing.bin /sd/other.bin\n"))
	_ = cLeg.conn.SetReadDeadline(time.Now().Add(time.Second))
	if b, err := cLeg.r.ReadByte(); err != nil || b != 0x16 {
		t.Fatalf("expected 0x16 for mv missing source, got 0x%02x err=%v", b, err)
	}

	// Place staged image at /sd/firmware.bin and reset with KeepFirmwareVersion=true
	s.mu.Lock()
	s.files["/sd/firmware.bin"] = img
	s.mu.Unlock()
	cLeg.writeBytes([]byte("reset\n"))
	if line := cLeg.readLine(time.Second); !strings.Contains(line, "Rebooting") {
		t.Fatalf("unexpected reset reply: %q", line)
	}
	// Protocol transitioned to framed because RegisterFirmware supplied "framed"
	cFramed := dialSim(t, s)
	cFramed.send(protocol.Command, []byte("version"))
	if f := cFramed.readFrame(time.Second); !strings.Contains(string(f.Data), "1.0.0-legacy") {
		t.Fatalf("KeepFirmwareVersion should retain old version, got %q", string(f.Data))
	}

	// Now allow version update on reset
	s.SetFaults(Faults{Version: "1.0.0-legacy", KeepFirmwareVersion: false})
	cFramed.send(protocol.Command, []byte("reset"))
	_ = cFramed.readFrame(time.Second)

	cFramed2 := dialSim(t, s)
	cFramed2.send(protocol.Command, []byte("version"))
	if f := cFramed2.readFrame(time.Second); !strings.Contains(string(f.Data), "2.2.0c") {
		t.Fatalf("expected upgraded version 2.2.0c after reset, got %q", string(f.Data))
	}
	// After reset, machine is unhomed
	if resp := cFramed2.command("G28.6"); !strings.Contains(resp, "X:0 Y:0 Z:0") {
		t.Fatalf("expected unhomed after reset, got %q", resp)
	}
}

func TestSimulatorJobExecutionInterlocksAndFaultHooks(t *testing.T) {
	t.Run("Unhomed OpenCover EmergencyStop and $X", func(t *testing.T) {
		s, err := Start(Faults{
			Unhomed:       true,
			OpenCover:     true,
			EmergencyStop: true,
			MotionDelay:   10 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		c := dialSim(t, s)

		d := c.diagnostic()
		if d.CoverInput == nil || *d.CoverInput {
			t.Fatalf("expected CoverInput=false when OpenCover=true, got %+v", d)
		}
		if d.EmergencyStop == nil || !*d.EmergencyStop {
			t.Fatalf("expected EmergencyStop=true, got %+v", d)
		}

		// Motion and play refused while unhomed
		if resp := c.command("G0 X-10"); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected home required error, got %q", resp)
		}
		s.mu.Lock()
		s.files["/sd/test.nc"] = []byte("G0 X-5\n")
		s.mu.Unlock()
		if resp := c.command("play /sd/test.nc"); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected play refused when unhomed, got %q", resp)
		}

		// Home via $H + M400
		if resp := c.command("$H"); !strings.Contains(resp, "ok") {
			t.Fatalf("$H failed: %q", resp)
		}
		if resp := c.command("M400"); !strings.Contains(resp, "ok") {
			t.Fatalf("M400 failed: %q", resp)
		}
		if resp := c.command("G28.6"); !strings.Contains(resp, "X:1 Y:1 Z:1") {
			t.Fatalf("expected homed after $H, got %q", resp)
		}

		// Move with G90, G91, G53, and invalid axis value
		if resp := c.command("G0 Xbad"); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected error for invalid move, got %q", resp)
		}
		if resp := c.command("G91"); !strings.Contains(resp, "ok") {
			t.Fatal(resp)
		}
		if resp := c.command("G1 X-5 Y-3 Z-2 F300"); !strings.Contains(resp, "ok") {
			t.Fatal(resp)
		}
		if resp := c.command("M400"); !strings.Contains(resp, "ok") {
			t.Fatal(resp)
		}
		if st := c.status(); math.Abs(st.Machine[0]-(-5)) > 1e-3 {
			t.Fatalf("expected X=-5 after G91 move, got %v", st.Machine)
		}

		// Ctrl-X triggers Alarm; $X refused while EmergencyStop=true, accepted once cleared
		c.send(protocol.Realtime, []byte{0x18})
		time.Sleep(30 * time.Millisecond)
		if resp := c.command("$X"); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected $X refused while EmergencyStop=true, got %q", resp)
		}
		s.SetFaults(Faults{EmergencyStop: false})
		if resp := c.command("$X"); !strings.Contains(resp, "Unlocked") {
			t.Fatalf("expected $X to unlock Alarm, got %q", resp)
		}
		// $X when already Idle returns error
		if resp := c.command("$X"); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected $X error when not in Alarm, got %q", resp)
		}
	})

	t.Run("ManualToolChange suspend resume hold abort progress Fragment3", func(t *testing.T) {
		s, err := Start(Faults{
			Fragment:         3,
			ReplyDelay:       2 * time.Millisecond,
			StartDelay:       10 * time.Millisecond,
			JobDuration:      400 * time.Millisecond,
			ManualToolChange: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.mu.Lock()
		s.files["/sd/prog.nc"] = []byte("%\n(header comment)\nG20 G91 G55 ; inches incremental\nG0 X0.5 Y0.25\nG21 G90 G53 G1 Z-5 F100\nG54 G1 X-10 Y-10 F300\n")
		s.mu.Unlock()

		c := dialSim(t, s)

		// Idle suspend/resume/progress
		c.send(protocol.Command, []byte("suspend"))
		if f := c.readFrame(time.Second); !strings.Contains(string(f.Data), "Can not suspend") {
			t.Fatalf("unexpected idle suspend reply: %q", string(f.Data))
		}
		c.send(protocol.Command, []byte("resume"))
		if f := c.readFrame(time.Second); !strings.Contains(string(f.Data), "Not suspended") {
			t.Fatalf("unexpected idle resume reply: %q", string(f.Data))
		}
		c.send(protocol.Command, []byte("progress"))
		if f := c.readFrame(time.Second); !strings.Contains(string(f.Data), "Not currently playing") {
			t.Fatalf("unexpected idle progress reply: %q", string(f.Data))
		}

		// Play program under 3-byte TCP fragmentation
		c.send(protocol.Command, []byte("play /sd/prog.nc"))
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if st := c.status(); st.State == "Run" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		// progress while playing
		c.send(protocol.Command, []byte("progress"))
		sawProgress := false
		for i := 0; i < 10; i++ {
			f := c.readFrame(time.Second)
			if f.Type == protocol.Text && strings.Contains(string(f.Data), "file: simulator") {
				sawProgress = true
				break
			}
		}
		if !sawProgress {
			t.Fatal("expected file progress text while playing")
		}

		// Feed hold '!' and resume '~'
		c.send(protocol.Realtime, []byte{'!'})
		deadline = time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if st := c.status(); st.State == "Hold" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		c.send(protocol.Realtime, []byte{'~'})

		// Suspend and resume commands
		c.send(protocol.Command, []byte("suspend"))
		deadline = time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if st := c.status(); st.State == "Pause" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		c.send(protocol.Command, []byte("resume"))

		// Wait for ManualToolChange Tool state, then abort
		sawTool := false
		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if st := c.status(); st.State == "Tool" {
				sawTool = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !sawTool {
			t.Fatal("expected ManualToolChange to pause in Tool state")
		}
		c.send(protocol.Command, []byte("abort"))
		deadline = time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if st := c.status(); st.State == "Idle" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	})

	t.Run("RefuseStart DropNextBarrierReply DropCommand and SilentStatus", func(t *testing.T) {
		s, err := Start(Faults{
			RefuseStart:          true,
			DropNextBarrierReply: true,
			MotionDelay:          10 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.mu.Lock()
		s.files["/sd/a.nc"] = []byte("G0 X-1\n")
		s.mu.Unlock()

		c := dialSim(t, s)
		if resp := c.command("play /sd/a.nc"); !strings.Contains(strings.ToLower(resp), "error") {
			t.Fatalf("expected RefuseStart error, got %q", resp)
		}

		// DropNextBarrierReply closes connection on M400 after move
		if resp := c.command("G53 G0 X-2"); !strings.Contains(resp, "ok") {
			t.Fatal(resp)
		}
		c.send(protocol.Command, []byte("M400"))
		for {
			res := c.readFrameErr(time.Second)
			if res.err != nil {
				break // connection dropped as expected
			}
			if res.frame.Type == protocol.Text && strings.Contains(string(res.frame.Data), "ok") {
				t.Fatal("expected M400 reply to be dropped")
			}
		}

		// DropCommand drops connection on matching command
		s.SetFaults(Faults{DropCommand: "M5"})
		c2 := dialSim(t, s)
		c2.send(protocol.Command, []byte("M5"))
		if res := c2.readFrameErr(time.Second); res.err == nil {
			t.Fatalf("expected disconnect on DropCommand=M5, got frame 0x%02x", res.frame.Type)
		}

		// SilentStatus suppresses status reply to '?'
		s.SetFaults(Faults{SilentStatus: true})
		c3 := dialSim(t, s)
		c3.send(protocol.Realtime, []byte{'?'})
		if res := c3.readFrameErr(120 * time.Millisecond); res.err == nil {
			t.Fatalf("expected silence under SilentStatus=true, got frame 0x%02x", res.frame.Type)
		}
	})
}
