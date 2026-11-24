// Package simulator is a loopback protocol peer, not a machining physics model.
package simulator

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"cncdeck/protocol"
)

// JawFixture is a test insert in machine coordinates. Values are ball-center
// trigger positions, so a test can specify a face independent of CNCdeck CAD.
type JawFixture struct {
	TopXY      [2]float64
	TopZ       float64
	FaceAxis   int
	FaceSign   float64
	FaceCenter float64
}
type Faults struct {
	DropNextBarrierReply       bool // Lose the connection after motion finishes, before acknowledging M400.
	JawFixture                 *JawFixture
	StockFixture               *StockFixture
	TargetTool                 *int
	JawStart                   *[3]float64 // Staged first station for fixed-jaw indication tests.
	CalibrationInput           bool
	ToolNumber                 *int
	ToolOffset                 *float64
	ReportedTLO                *float64
	ConfigText                 string
	CompressedConfig           bool
	ExistingCompressedFirmware bool
	Version                    string
	FirmwareVersion            string
	FirmwareProtocol           string
	RefuseFirmwareRename       bool
	KeepFirmwareVersion        bool
	ExistingFirmware           bool
	MissingConfig              bool
	Unhomed                    bool
	SpindleRPM                 float64
	MotionDelay                time.Duration
	ProbeDelay                 time.Duration
	OpenCover                  bool
	EmergencyStop              bool
	ProbeInput                 bool
	Fragment                   int
	ReplyDelay                 time.Duration
	StartDelay                 time.Duration
	JobDuration                time.Duration
	RefuseStart                bool
	ManualToolChange           bool
	Probe                      string // success, no-contact, triggered, malformed, timeout, disconnect
	DropCommand                string
	DropUploadPacket           uint32
	RetryUploadPacket          uint32
	CorruptDownload            bool
	SilentStatus               bool
}
type Server struct {
	protocol       string
	homed          bool
	position       [3]float64
	workOffset     [3]float64
	spindleRPM     float64
	extOn          bool
	resumeRPM      float64
	resumePosition [3]float64
	mu             sync.Mutex
	listener       net.Listener
	clients        map[net.Conn]bool
	files          map[string][]byte
	firmwareImages map[string][2]string
	dirs           map[string]bool
	state          string
	progress       int
	playing        bool
	jobEpoch       uint64
	faults         Faults
	commands       []string
	wg             sync.WaitGroup
	closed         chan struct{}
}

func Start(f Faults) (*Server, error) { return StartProtocol("framed", f) }
func StartProtocol(wireProtocol string, f Faults) (*Server, error) {
	if wireProtocol != "framed" && wireProtocol != "legacy" {
		return nil, fmt.Errorf("invalid simulator protocol")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{protocol: wireProtocol, homed: !f.Unhomed, position: [3]float64{0, 0, 10}, spindleRPM: f.SpindleRPM, listener: l, clients: map[net.Conn]bool{}, files: map[string][]byte{}, firmwareImages: map[string][2]string{}, dirs: map[string]bool{"/sd": true}, state: "Idle", faults: f, closed: make(chan struct{})}
	if f.JawStart != nil {
		s.position = *f.JawStart
	}
	s.files["/sd/config.txt"] = []byte("# simulator configuration\nwifi.password test-secret\nsoft_endstop.x_min -300\nsoft_endstop.x_max 0\nsoft_endstop.y_min -200\nsoft_endstop.y_max 0\nsoft_endstop.z_min -120\nsoft_endstop.z_max 20\nalpha_max_rate 3000\nstop_on_cover_open false\n")
	if f.ConfigText != "" {
		s.files["/sd/config.txt"] = []byte(f.ConfigText)
	}
	if f.MissingConfig {
		delete(s.files, "/sd/config.txt")
	}
	if f.ExistingFirmware {
		s.files["/sd/firmware.bin"] = []byte("existing")
	}
	s.dirs["/sd/.lz"] = true
	s.dirs["/sd/gcodes/.lz"] = true
	if f.CompressedConfig {
		s.files["/sd/gcodes/.lz/nfig.txt"] = []byte("opaque-compressed-test-secret")
	}
	if f.ExistingCompressedFirmware {
		s.files["/sd/gcodes/.lz/rmware.bin"] = []byte("old compressed image")
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			s.mu.Lock()
			s.clients[c] = true
			s.mu.Unlock()
			s.wg.Add(1)
			go s.serve(c)
		}
	}()
	return s, nil
}

// RegisterFirmware supplies metadata for an owned simulator's synthetic reboot.
// The bytes actually published on its SD card must match this hash.
func (s *Server) RegisterFirmware(hash, version, wireProtocol string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.firmwareImages[hash] = [2]string{version, wireProtocol}
}
func (s *Server) Address() string { return s.listener.Addr().String() }
func (s *Server) SetFaults(f Faults) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = f
	if f.ConfigText != "" {
		s.files["/sd/config.txt"] = []byte(f.ConfigText)
	}
}

// SetPosition sets an idle simulator's machine coordinates for a test.
func (s *Server) SetPosition(pos [3]float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.position = pos
}

func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}
func (s *Server) Disconnect() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		c.Close()
	}
}
func (s *Server) Close()        { close(s.closed); s.listener.Close(); s.Disconnect(); s.wg.Wait() }
func (s *Server) fault() Faults { s.mu.Lock(); defer s.mu.Unlock(); return s.faults }

type peer struct {
	protocol         string
	motionDone       chan struct{}
	absolute         bool
	modeStack        []bool
	s                *Server
	c                net.Conn
	writeMu          sync.Mutex
	upload, download string
	data             []byte
	packets, next    uint32
	packetSize       uint16
	retried          bool
	tasks            sync.WaitGroup
	ctx              context.Context
	cancel           context.CancelFunc
}

func (p *peer) send(typ byte, data []byte) error {
	f := p.s.fault()
	if f.ReplyDelay > 0 {
		select {
		case <-time.After(f.ReplyDelay):
		case <-p.ctx.Done():
			return p.ctx.Err()
		}
	}
	wire, err := protocol.Encode(protocol.Frame{Type: typ, Data: data})
	if p.protocol == "legacy" {
		wire, err = append([]byte(nil), data...), nil
		if typ == protocol.ListEnd {
			wire = []byte{4}
		}
		if typ == protocol.ListError {
			wire = []byte{0x16}
		}
	}
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	p.c.SetWriteDeadline(time.Now().Add(time.Second))
	for len(wire) > 0 {
		n := len(wire)
		if f.Fragment > 0 {
			n = min(n, f.Fragment)
		}
		w, e := p.c.Write(wire[:n])
		if e != nil {
			return e
		}
		wire = wire[w:]
	}
	return nil
}
func (p *peer) text(s string) { _ = p.send(protocol.Text, []byte(s)) }
func (p *peer) status() {
	if p.s.fault().SilentStatus {
		return
	}
	p.s.mu.Lock()
	state, pc, pos, rpm, offset := p.s.state, p.s.progress, p.s.position, p.s.spindleRPM, p.s.workOffset
	p.s.mu.Unlock()
	f := p.s.fault()
	tool, tlo := 1, 0.0
	if f.ToolNumber != nil {
		tool = *f.ToolNumber
	}
	target := tool
	if f.TargetTool != nil {
		target = *f.TargetTool
	}
	if f.ToolOffset != nil {
		tlo = *f.ToolOffset
	}
	_ = p.send(protocol.Status, []byte(fmt.Sprintf("<%s|MPos:%.4f,%.4f,%.4f,0,0|WPos:%.4f,%.4f,%.4f,0,0|F:0,100,100|S:%.1f,10000,100|T:%d,%.4f,%d|P:%d,%d,1,1,%d|R:0.0000|C:2,1,0,1>\n", state, pos[0], pos[1], pos[2], pos[0]-offset[0], pos[1]-offset[1], pos[2]-offset[2]-tlo, rpm, tool, tlo, target, pc*20, pc, pc*20)))
}
func (s *Server) serve(c net.Conn) {
	defer s.wg.Done()
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	wireProtocol := s.protocol
	s.mu.Unlock()
	p := &peer{protocol: wireProtocol, s: s, c: c, ctx: ctx, cancel: cancel, absolute: true}
	defer func() {
		cancel()
		c.Close()
		p.tasks.Wait()
		s.mu.Lock()
		delete(s.clients, c)
		s.mu.Unlock()
	}()
	if p.protocol == "legacy" {
		p.serveLegacy()
		return
	}
	var dec protocol.Decoder
	buf := make([]byte, 16384)
	for {
		n, err := c.Read(buf)
		for _, f := range dec.Feed(buf[:n]) {
			p.handle(f)
		}
		if err != nil {
			return
		}
	}
}
func (p *peer) handle(f protocol.Frame) {
	if f.Type == protocol.Realtime {
		if len(f.Data) != 1 {
			return
		}
		p.s.mu.Lock()
		p.s.commands = append(p.s.commands, fmt.Sprintf("realtime:%02x", f.Data[0]))
		p.s.mu.Unlock()
		switch f.Data[0] {
		case '?':
			p.status()
		case '!':
			p.s.mu.Lock()
			p.s.state = "Hold"
			p.s.mu.Unlock()
			p.status()
		case '~':
			p.s.mu.Lock()
			if p.s.playing {
				p.s.state = "Run"
			}
			p.s.mu.Unlock()
			p.status()
		case 0x18:
			p.s.mu.Lock()
			p.s.state = "Alarm"
			p.s.homed = false
			p.s.spindleRPM = 0
			p.s.playing = false
			p.s.jobEpoch++
			p.s.mu.Unlock()
			p.upload = ""
			p.text("ALARM: Abort during cycle\r\n")
			p.status()
		}
		return
	}
	if f.Type == protocol.FileCancel {
		p.upload = ""
		p.download = ""
		p.data = nil
		return
	}
	if p.upload != "" {
		p.receiveFile(f)
		return
	}
	if p.download != "" {
		p.sendFile(f)
		return
	}
	if f.Type != protocol.Command && f.Type != protocol.FileStart {
		return
	}
	cmd := strings.TrimSpace(string(f.Data))
	p.s.mu.Lock()
	p.s.commands = append(p.s.commands, cmd)
	p.s.mu.Unlock()
	if p.s.fault().DropCommand == cmd {
		p.c.Close()
		return
	}
	switch {
	case cmd == "reset":
		p.text("Rebooting machine in 3 seconds...\r\n")
		faults := p.s.fault()
		p.s.mu.Lock()
		if image, ok := p.s.firmwareImages[fmt.Sprintf("%x", sha256.Sum256(p.s.files["/sd/firmware.bin"]))]; ok {
			if faults.FirmwareVersion == "" {
				faults.FirmwareVersion = image[0]
			}
			if faults.FirmwareProtocol == "" {
				faults.FirmwareProtocol = image[1]
			}
		}
		if !faults.KeepFirmwareVersion && faults.FirmwareVersion != "" {
			p.s.faults.Version = faults.FirmwareVersion
			delete(p.s.files, "/sd/firmware.bin")
		}
		if faults.FirmwareProtocol != "" {
			p.s.protocol = faults.FirmwareProtocol
		}
		p.s.homed = false
		p.s.mu.Unlock()
		p.c.Close()
	case strings.HasPrefix(cmd, "mv "):
		args := strings.Fields(cmd)
		if len(args) != 3 || p.s.fault().RefuseFirmwareRename {
			_ = p.send(protocol.ListError, []byte("rename failed\r\n"))
			return
		}
		p.s.mu.Lock()
		data, exists := p.s.files[args[1]]
		_, occupied := p.s.files[args[2]]
		if exists && !occupied {
			p.s.files[args[2]] = data
			delete(p.s.files, args[1])
		}
		p.s.mu.Unlock()
		if !exists || occupied {
			_ = p.send(protocol.ListError, []byte("rename failed\r\n"))
			return
		}
		_ = p.send(protocol.ListEnd, []byte("ok\r\n"))
		p.text("renamed " + args[1] + " to " + args[2] + "\r\n")
	case cmd == "version":
		version := p.s.fault().Version
		if version == "" {
			version = "SIMULATOR-2.2.0c"
		}
		p.text("version = " + version + "\n")
	case cmd == "model":
		p.text("model = CA1, 2, 0, 0\n")
	case cmd == "diagnose":
		p.diagnostic()
	case cmd == "$G":
		p.text("[G0 G54 G17 G21 G90 G94 M0 M5 M9 T1 F100 S10000]\nok\n")
	case cmd == "$#":
		f := p.s.fault()
		tlo := 0.0
		if f.ToolOffset != nil {
			tlo = *f.ToolOffset
		}
		if f.ReportedTLO != nil {
			tlo = *f.ReportedTLO
		}
		p.s.mu.Lock()
		o := p.s.workOffset
		p.s.mu.Unlock()
		p.text(fmt.Sprintf("[G54:%.4f,%.4f,%.4f,0,0,0]\n[G92:0,0,0,0,0]\n[TL0:%.4f]\n[PRB:0,0,0:0]\nok\n", o[0], o[1], o[2], tlo))
	case cmd == "M493.4":
		current, reference := -20.0, -10.0
		f := p.s.fault()
		if f.StockFixture != nil && f.ToolOffset != nil {
			reference = -115.340
			current = reference + *f.ToolOffset
		}
		p.text(fmt.Sprintf("current tool offset [%.4f] , reference tool offset [%.4f]\nno one-off tool setter position offsets configured\nTool setter position (MCS): X[-10.000] Y[-20.000] Z[-100.000]\nok\n", current, reference))
	case strings.HasPrefix(cmd, "G10 L2 P1 "):
		var o [3]float64
		if _, err := fmt.Sscanf(cmd, "G10 L2 P1 X%f Y%f Z%f R0", &o[0], &o[1], &o[2]); err != nil {
			p.text("error: invalid G54\n")
			break
		}
		p.s.mu.Lock()
		p.s.workOffset = o
		p.s.mu.Unlock()
		p.text("ok\n")
	case strings.HasPrefix(cmd, "M6 T"):
		var tool int
		if _, err := fmt.Sscanf(cmd, "M6 T%d", &tool); err != nil {
			p.text("error: invalid tool\n")
			break
		}
		p.s.mu.Lock()
		p.s.state = "Tool"
		p.s.faults.TargetTool = &tool
		p.s.mu.Unlock()
		p.text("ok\n")
		p.status()
	case cmd == "M491" || cmd == "M490.2":
		p.toolLength(cmd)
	case cmd == "G28.6":
		p.s.mu.Lock()
		h := p.s.homed
		p.s.mu.Unlock()
		p.text(fmt.Sprintf("X:%d Y:%d Z:%d \nok\n", boolInt(h), boolInt(h), boolInt(h)))
	case cmd == "$H" || strings.HasPrefix(cmd, "G53 G1 ") || strings.HasPrefix(cmd, "G1 ") || strings.HasPrefix(cmd, "G0 "):
		p.move(cmd)
	case cmd == "$X":
		p.s.mu.Lock()
		alarm := p.s.state == "Alarm" && !p.s.faults.EmergencyStop
		if alarm {
			p.s.state = "Idle"
		}
		p.s.mu.Unlock()
		if alarm {
			p.text("[Caution: Unlocked]\nok\n")
			p.status()
		} else {
			p.text("error: alarm could not be cleared\n")
		}
	case cmd == "M851 S100" || cmd == "M852":
		p.s.mu.Lock()
		p.s.extOn = cmd == "M851 S100"
		p.s.mu.Unlock()
		p.text("ok\n")
	case cmd == "M400":
		p.barrier()
	case cmd == "M120":
		p.modeStack = append(p.modeStack, p.absolute)
		p.text("ok\n")
	case cmd == "M121":
		if len(p.modeStack) > 0 {
			p.absolute = p.modeStack[len(p.modeStack)-1]
			p.modeStack = p.modeStack[:len(p.modeStack)-1]
		}
		p.text("ok\n")
	case cmd == "G90" || cmd == "G91":
		p.absolute = cmd == "G90"
		p.text("ok\n")
	case strings.HasPrefix(cmd, "ls -s "):
		root := strings.TrimPrefix(cmd, "ls -s ")
		p.s.mu.Lock()
		exists := p.s.dirs[root]
		var lines []string
		for name, data := range p.s.files {
			if path.Dir(name) == root {
				lines = append(lines, fmt.Sprintf("%s %d 20261023000000\r\n", path.Base(name), len(data)))
			}
		}
		p.s.mu.Unlock()
		if !exists {
			_ = p.send(protocol.ListError, []byte("Could not open directory!\r\n"))
			return
		}
		sort.Strings(lines)
		for _, line := range lines {
			_ = p.send(protocol.ListData, []byte(line))
		}
		_ = p.send(protocol.ListEnd, []byte("Load directory finished.\r\n"))
	case strings.HasPrefix(cmd, "mkdir "):
		name := strings.TrimPrefix(cmd, "mkdir ")
		p.s.mu.Lock()
		exists := p.s.dirs[name]
		p.s.dirs[name] = true
		p.s.mu.Unlock()
		typ := protocol.ListEnd
		if exists {
			typ = protocol.ListError
		}
		_ = p.send(typ, []byte("ok\r\n"))
	case strings.HasPrefix(cmd, "rm "):
		name := strings.TrimPrefix(cmd, "rm ")
		p.s.mu.Lock()
		_, exists := p.s.files[name]
		delete(p.s.files, name)
		p.s.mu.Unlock()
		typ := protocol.ListEnd
		if !exists {
			typ = protocol.ListError
		}
		_ = p.send(typ, []byte("ok\r\n"))
	case strings.HasPrefix(cmd, "upload "):
		p.upload = strings.TrimPrefix(cmd, "upload ")
		p.data = nil
		p.next = 1
		p.retried = false
	case strings.HasPrefix(cmd, "download "):
		name := strings.TrimPrefix(cmd, "download ")
		p.s.mu.Lock()
		data, ok := p.s.files[name]
		if name == "/sd/config.txt" && p.s.faults.CompressedConfig {
			data, ok = p.s.files["/sd/gcodes/.lz/nfig.txt"]
		}
		p.data = append([]byte(nil), data...)
		p.s.mu.Unlock()
		if !ok {
			_ = p.send(protocol.FileCancel, []byte("missing"))
			return
		}
		p.download = name
		sum := md5.Sum(data)
		_ = p.send(protocol.FileMD5, []byte(fmt.Sprintf("%x", sum)))
	case strings.HasPrefix(cmd, "play "):
		p.play(strings.TrimPrefix(cmd, "play "))
	case cmd == "suspend":
		p.s.mu.Lock()
		playing := p.s.playing
		if playing {
			p.s.state = "Pause"
			p.s.resumeRPM = p.s.spindleRPM
			p.s.resumePosition = p.s.position
			p.s.spindleRPM = 0
		}
		p.s.mu.Unlock()
		if playing {
			p.text("Suspended, resume to continue playing\n")
			p.status()
		} else {
			p.text("Can not suspend when not playing file!\n")
		}
	case cmd == "resume":
		p.s.mu.Lock()
		playing := p.s.playing
		if playing {
			p.s.state = "Run"
			p.s.spindleRPM = p.s.resumeRPM
			p.s.position = p.s.resumePosition
		}
		p.s.mu.Unlock()
		if playing {
			p.text("Playing file resumed\n")
			p.status()
		} else {
			p.text("Not suspended\n")
		}
	case cmd == "abort":
		p.s.mu.Lock()
		p.s.playing = false
		p.s.state = "Idle"
		p.s.jobEpoch++
		p.s.mu.Unlock()
		p.text("Aborted playing or paused file.\r\n")
		p.status()
	case cmd == "progress":
		p.s.mu.Lock()
		playing, pc := p.s.playing, p.s.progress
		p.s.mu.Unlock()
		if playing {
			p.text(fmt.Sprintf("file: simulator, %d %% complete\r\n", pc))
		} else {
			p.text("Not currently playing\r\n")
		}
	case strings.HasPrefix(cmd, "G38.2 "), strings.HasPrefix(cmd, "G38.3 "):
		p.probe(cmd)
	default:
		p.text("ok\n")
	}
}
func (p *peer) receiveFile(f protocol.Frame) {
	switch f.Type {
	case protocol.FileMD5:
		_ = p.send(protocol.FileView, []byte("ok\r\n"))
	case protocol.FileView:
		if len(f.Data) != 6 {
			return
		}
		p.packets = binary.BigEndian.Uint32(f.Data)
		p.packetSize = binary.BigEndian.Uint16(f.Data[4:])
		p.requestPacket()
	case protocol.FileData:
		if len(f.Data) < 4 {
			return
		}
		seq := binary.BigEndian.Uint32(f.Data)
		fault := p.s.fault()
		if fault.DropUploadPacket == seq {
			p.c.Close()
			return
		}
		if fault.RetryUploadPacket == seq && !p.retried {
			p.retried = true
			p.requestPacket()
			return
		}
		if seq != p.next {
			p.requestPacket()
			return
		}
		p.data = append(p.data, f.Data[4:]...)
		if seq == p.packets {
			p.s.mu.Lock()
			p.s.files[p.upload] = append([]byte(nil), p.data...)
			p.s.mu.Unlock()
			p.upload = ""
			_ = p.send(protocol.FileEnd, []byte("ok\r\n"))
			p.text("Info: upload success\r\n")
		} else {
			p.next++
			p.requestPacket()
		}
	case protocol.FileRetry:
		p.requestPacket()
	}
}
func (p *peer) requestPacket() {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, p.next)
	_ = p.send(protocol.FileData, b)
}
func (p *peer) sendFile(f protocol.Frame) {
	switch f.Type {
	case protocol.FileView:
		b := make([]byte, 6)
		binary.BigEndian.PutUint32(b, uint32((len(p.data)+8191)/8192))
		binary.BigEndian.PutUint16(b[4:], 8192)
		_ = p.send(protocol.FileView, b)
	case protocol.FileData:
		if len(f.Data) != 4 {
			return
		}
		seq := binary.BigEndian.Uint32(f.Data)
		start := (int(seq) - 1) * 8192
		if start < 0 || start >= len(p.data) {
			_ = p.send(protocol.FileCancel, nil)
			return
		}
		b := append(append([]byte(nil), f.Data...), p.data[start:min(start+8192, len(p.data))]...)
		if p.s.fault().CorruptDownload && len(b) > 4 {
			b[4] ^= 1
		}
		_ = p.send(protocol.FileData, b)
	case protocol.FileEnd:
		p.download = ""
		p.data = nil
		_ = p.send(protocol.FileEnd, []byte("ok\r\n"))
		p.text("Info: download success\r\n")
	}
}
func (p *peer) play(name string) {
	f := p.s.fault()
	p.s.mu.Lock()
	_, ok := p.s.files[name]
	busy := p.s.playing || !p.s.homed
	p.s.mu.Unlock()
	if f.RefuseStart || !ok || busy {
		p.text("error: start refused\n")
		return
	}
	p.text("Playing " + name + "\r\n")
	p.s.mu.Lock()
	p.s.playing = true
	p.s.progress = 0
	p.s.jobEpoch++
	epoch := p.s.jobEpoch
	p.s.mu.Unlock()
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		select {
		case <-time.After(f.StartDelay):
		case <-p.ctx.Done():
			return
		}
		p.s.mu.Lock()
		if epoch != p.s.jobEpoch {
			p.s.mu.Unlock()
			return
		}
		p.s.state = "Run"
		p.s.mu.Unlock()
		p.status()
		duration := f.JobDuration
		if duration <= 0 {
			duration = 2 * time.Second
		}
		tick := time.NewTicker(duration / 20)
		defer tick.Stop()
		toolWaited := false
		for {
			select {
			case <-p.ctx.Done():
				return
			case <-tick.C:
			}
			p.s.mu.Lock()
			if epoch != p.s.jobEpoch {
				p.s.mu.Unlock()
				return
			}
			if f.ManualToolChange && !toolWaited && p.s.progress >= 25 {
				p.s.state = "Tool"
				toolWaited = true
			}
			if p.s.state == "Run" {
				p.s.progress += 5
			}
			done := p.s.progress >= 100
			if done {
				p.s.state = "Idle"
				p.s.playing = false
			}
			p.s.mu.Unlock()
			p.status()
			if done {
				return
			}
		}
	}()
}
func (p *peer) probe(cmd string) {
	f := p.s.fault()
	if f.Probe == "disconnect" {
		p.c.Close()
		return
	}
	if f.Probe == "timeout" {
		return
	}
	if f.Probe == "triggered" {
		p.text("Error:ZProbe triggered before move, aborting command.\n")
		return
	}
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		select {
		case <-time.After(max(40*time.Millisecond, f.ProbeDelay)):
		case <-p.ctx.Done():
			return
		}
		p.s.mu.Lock()
		alarm := p.s.state == "Alarm"
		p.s.mu.Unlock()
		if alarm {
			return
		}
		switch f.Probe {
		case "malformed":
			p.text("[PRB:garbage]\n")
		case "no-contact":
			p.text("[PRB:0,0,5:0]\n")
		default:
			if f.StockFixture != nil {
				p.stockProbe(cmd, *f.StockFixture)
				break
			}
			if f.JawFixture != nil {
				p.fixtureProbe(cmd, *f.JawFixture, f.Probe == "blocked-descent")
				break
			}
			if f.JawStart == nil {
				p.text("[PRB:0,0,5:1]\n")
				break
			}
			var axis byte
			var travel float64
			if _, err := fmt.Sscanf(cmd, "G38.2 %c%f", &axis, &travel); err != nil || (axis != 'X' && axis != 'Y') {
				p.text("error: unsupported simulated jaw search\n")
				return
			}
			a := strings.IndexByte("XY", axis)
			p.s.mu.Lock()
			pos := p.s.position
			sign := 1.0
			if travel < 0 {
				sign = -1
			}
			// A flat face with 0.001 mm normal deviation per mm along its length.
			pos[a] = f.JawStart[a] + sign + 0.001*(pos[1-a]-f.JawStart[1-a])
			p.s.position = pos
			p.s.mu.Unlock()
			p.text(fmt.Sprintf("[PRB:%.3f,%.3f,%.3f:1]\n", pos[0], pos[1], pos[2]))
		}
		p.text("ok\n")
	}()
}

func (p *peer) fixtureProbe(cmd string, j JawFixture, blocked bool) {
	var code string
	var axis byte
	var travel float64
	if _, err := fmt.Sscanf(cmd, "%s %c%f", &code, &axis, &travel); err != nil {
		return
	}
	i := strings.IndexByte("XYZ", axis)
	if i < 0 {
		return
	}
	p.s.mu.Lock()
	start := p.s.position
	end := start
	end[i] += travel
	hit := false
	at := 0.0
	if i == 2 && math.Abs(start[0]-j.TopXY[0]) < 2 && math.Abs(start[1]-j.TopXY[1]) < 2 {
		at = j.TopZ
		hit = true
	}
	if i == 2 && blocked && code == "G38.3" {
		at = start[2] + travel/2
		hit = true
	}
	if i == j.FaceAxis && j.FaceSign*travel > 0 && start[2] < j.TopZ {
		at = j.FaceCenter + .001*(start[1-i]-j.TopXY[1-i])
		hit = true
	}
	hit = hit && (at-start[i])/travel >= 0 && (at-start[i])/travel <= 1
	if hit {
		end[i] = at
	}
	p.s.position = end
	p.s.mu.Unlock()
	p.text(fmt.Sprintf("[PRB:%.3f,%.3f,%.3f:%d]\n", end[0], end[1], end[2], boolInt(hit)))
}
