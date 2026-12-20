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
	"strconv"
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
	ProbeTargets               *ProbeTargets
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
	SpindleRunState            bool // Match 2.2.0c reporting State "Run" with feed 0 while spindle spins.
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
	BlockDiagnoseDuringJob     bool // Match real Carvera 2.2.0c ignoring console "diagnose" while Run/Tool.
	HaltRequiresM999           bool // Match Smoothieware HALT states where $X replies ok but stays in Alarm until M999.

	// Digital-twin fidelity and physics configuration (zero values preserve fast unit-test mode).
	Profile               FidelityProfile
	TimeScale             float64
	SingleClientTCP       bool
	IdleTimeout           time.Duration
	ReconnectHoldoff      time.Duration
	SDTransferBytesPerSec int
	VirtualWorkpiece      *VirtualWorkpiece
	EnableSpindlePhysics  bool
	AccuratePlayback      bool
}
type Server struct {
	protocol        string
	homed           bool
	position        [3]float64
	wcsOffsets      [6][3]float64
	wcsRotations    [6]float64
	activeWCS       int
	feedOverride    int
	spindleOverride int
	spindleRPM      float64
	extOn           bool
	resumeRPM       float64
	resumePosition  [3]float64
	mu              sync.Mutex
	listener        net.Listener
	clients         map[net.Conn]bool
	files           map[string][]byte
	firmwareImages  map[string][2]string
	dirs            map[string]bool
	dynamicProbeBox *ProbeBox
	state           string
	progress        int
	playing         bool
	measuringTool   bool
	jobEpoch        uint64
	faults          Faults
	commands        []string
	wg              sync.WaitGroup
	closed          chan struct{}

	// Digital-twin runtime state.
	spindle               spindleModel
	haltReason            int
	toolTLOMap            map[int]float64
	tloMeasureSeq         uint64
	tloShiftMM            float64
	currentLine           int
	totalLines            int
	currentFeed           float64
	commandedFeed         float64
	currentPowerW         float64
	currentFlutes         int
	elapsedSimSec         float64
	cutPhysicsProvider    CutPhysicsProvider
	virtualWorkpiece      *VirtualWorkpiece
	wifiDownUntil         time.Time
	reconnectHoldoffUntil time.Time
	boggingUntil          time.Time
	chatterHz             float64
	chatterUntil          time.Time
	audioCfg              SynthAudioConfig
	audioState            synthAudioState
	replayActive          bool
	replayStop            chan struct{}
	replayDone            chan struct{}
	replayAudioPCM        []int16
	replayAudioPos        int
}

func Start(f Faults) (*Server, error) { return StartProtocol("framed", f) }
func StartProtocol(wireProtocol string, f Faults) (*Server, error) {
	if wireProtocol != "framed" && wireProtocol != "legacy" {
		return nil, fmt.Errorf("invalid simulator protocol")
	}
	if f.Profile == ProfileCarveraAir220c {
		f.SingleClientTCP = true
		if f.Version == "" {
			f.Version = "2.2.0c"
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{
		protocol:         wireProtocol,
		homed:            !f.Unhomed,
		position:         [3]float64{0, 0, 10},
		feedOverride:     100,
		spindleOverride:  100,
		spindleRPM:       f.SpindleRPM,
		listener:         l,
		clients:          map[net.Conn]bool{},
		files:            map[string][]byte{},
		firmwareImages:   map[string][2]string{},
		dirs:             map[string]bool{"/sd": true},
		state:            "Idle",
		faults:           f,
		closed:           make(chan struct{}),
		spindle:          newSpindleModel(f.SpindleRPM),
		toolTLOMap:       DefaultToolTLOMap(),
		currentFlutes:    2,
		virtualWorkpiece: cloneVirtualWorkpiece(f.VirtualWorkpiece),
		audioCfg:         DefaultSynthAudioConfig(),
	}
	if f.JawStart != nil {
		s.position = *f.JawStart
	}
	if f.Profile == ProfileCarveraAir220c {
		s.files["/sd/config.txt"] = []byte(CarveraAir220cConfigText)
	} else {
		s.files["/sd/config.txt"] = []byte("# simulator configuration\nwifi.password test-secret\nsoft_endstop.x_min -300\nsoft_endstop.x_max 0\nsoft_endstop.y_min -200\nsoft_endstop.y_max 0\nsoft_endstop.z_min -120\nsoft_endstop.z_max 20\nalpha_max_rate 3000\nstop_on_cover_open false\ncoordinate.clearance_z -3.0\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15.0\n")
	}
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
			now := time.Now()
			s.mu.Lock()
			reject := (!s.wifiDownUntil.IsZero() && now.Before(s.wifiDownUntil)) ||
				(!s.reconnectHoldoffUntil.IsZero() && now.Before(s.reconnectHoldoffUntil)) ||
				(s.faults.SingleClientTCP && len(s.clients) >= 1)
			if !reject {
				s.clients[c] = true
			}
			s.mu.Unlock()
			if reject {
				_ = c.Close()
				continue
			}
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
	if f.Profile == ProfileCarveraAir220c {
		f.SingleClientTCP = true
	}
	s.faults = f
	if f.ConfigText != "" {
		s.files["/sd/config.txt"] = []byte(f.ConfigText)
	}
	if f.VirtualWorkpiece != nil {
		s.virtualWorkpiece = cloneVirtualWorkpiece(f.VirtualWorkpiece)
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
func (s *Server) Close() {
	s.StopReplay()
	close(s.closed)
	s.listener.Close()
	s.Disconnect()
	s.wg.Wait()
}
func (s *Server) fault() Faults { s.mu.Lock(); defer s.mu.Unlock(); return s.faults }

type peer struct {
	protocol         string
	motionDone       chan struct{}
	plannedPos       [3]float64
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
func wcsName(idx int) string {
	if idx < 0 || idx >= 6 {
		return "G54"
	}
	return fmt.Sprintf("G%d", 54+idx)
}

func (p *peer) status() {
	if p.s.fault().SilentStatus {
		return
	}
	now := time.Now()
	p.s.mu.Lock()
	p.s.advanceSpindleIdleLocked(now)
	state, pc, pos, rpm, playing := p.s.state, p.s.progress, p.s.position, p.s.spindleRPM, p.s.playing
	offset := p.s.wcsOffsets[p.s.activeWCS]
	rot := p.s.wcsRotations[p.s.activeWCS]
	feedOv, spindleOv := p.s.feedOverride, p.s.spindleOverride
	isAir220c := p.s.isCarveraAir220cLocked()
	usePhysics := p.s.useSpindlePhysicsLocked() || p.s.replayActive
	haltCode := p.s.haltReason
	curFeed, cmdFeed := p.s.currentFeed, p.s.commandedFeed
	curLine, totalLines := p.s.currentLine, p.s.totalLines
	elapsedSec := int(math.Round(p.s.elapsedSimSec))
	spFiltered := p.s.spindle.filteredRPM
	spTarget := p.s.spindle.targetRPM
	spPWM := p.s.spindle.pwm
	spTemp := p.s.spindle.tempC
	tool, tlo := 1, 0.0
	if p.s.faults.ToolNumber != nil {
		tool = *p.s.faults.ToolNumber
	}
	target := tool
	if p.s.faults.TargetTool != nil {
		target = *p.s.faults.TargetTool
	}
	if p.s.faults.ToolOffset != nil {
		tlo = *p.s.faults.ToolOffset
	}
	p.s.mu.Unlock()

	wx, wy := machineToWorkXY(pos[0], pos[1], offset, rot)
	wz := pos[2] - offset[2] - tlo
	haltSuffix := ""
	if state == "Alarm" && haltCode > 0 {
		haltSuffix = fmt.Sprintf("|H:%d", haltCode)
	}

	if isAir220c {
		if spTemp < spindleAmbientTempC {
			spTemp = spindleAmbientTempC
		}
		if cmdFeed <= 0 {
			cmdFeed = plannerAlphaMaxRateMMMin
		}
		if totalLines == 0 && playing {
			totalLines = max(curLine, 1)
		}
		frame := fmt.Sprintf(
			"<%s|MPos:%.4f,%.4f,%.4f,0.0000,0.0000|WPos:%.4f,%.4f,%.4f,0.0000,0.0000|R:%.4f|G:0|F:%.1f,%.1f,%.1f|S:%.1f,%.1f,%.1f,0,%.1f,23.0,0,0,0|T:%d,%.4f,%d,0|P:%d,%d,%d,%d,%d|W:0.00|L:0, 0, 0, 0.0,100.0|C:2,1,0,1|PWM:%.3f%s>\n",
			state,
			pos[0], pos[1], pos[2],
			wx, wy, wz,
			rot,
			curFeed, cmdFeed, float64(feedOv),
			spFiltered, spTarget, float64(spindleOv), spTemp,
			tool, tlo, target,
			curLine, pc, elapsedSec, boolInt(playing), totalLines,
			spPWM,
			haltSuffix,
		)
		_ = p.send(protocol.Status, []byte(frame))
		return
	}

	reportRPM := rpm
	reportTarget := 10000.0
	if usePhysics {
		reportRPM = spFiltered
		reportTarget = spTarget
	}
	_ = p.send(protocol.Status, []byte(fmt.Sprintf(
		"<%s|MPos:%.4f,%.4f,%.4f,0,0|WPos:%.4f,%.4f,%.4f,0,0|F:0,100,%d|S:%.1f,%.0f,%d|T:%d,%.4f,%d|P:%d,%d,1,%d,%d|R:%.4f|C:2,1,0,1%s>\n",
		state,
		pos[0], pos[1], pos[2],
		wx, wy, wz,
		feedOv,
		reportRPM, reportTarget, spindleOv,
		tool, tlo, target,
		pc*20, pc, boolInt(playing), pc*20,
		rot,
		haltSuffix,
	)))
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
		if s.faults.ReconnectHoldoff > 0 {
			s.reconnectHoldoffUntil = time.Now().Add(s.faults.ReconnectHoldoff)
		}
		s.mu.Unlock()
	}()
	if p.protocol == "legacy" {
		p.serveLegacy()
		return
	}
	var dec protocol.Decoder
	buf := make([]byte, 16384)
	for {
		if idleTimeout := s.fault().IdleTimeout; idleTimeout > 0 {
			_ = c.SetReadDeadline(time.Now().Add(idleTimeout))
		} else {
			_ = c.SetReadDeadline(time.Time{})
		}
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
			} else if p.s.state == "Hold" {
				p.s.state = "Idle"
			}
			p.s.mu.Unlock()
			p.status()
		case 0x18:
			p.s.mu.Lock()
			p.s.state = "Alarm"
			p.s.haltReason = HaltSoft
			p.s.homed = false
			p.s.spindleRPM = 0
			p.s.playing = false
			p.s.measuringTool = false
			p.s.currentFeed = 0
			p.s.currentPowerW = 0
			if p.s.useSpindlePhysicsLocked() {
				p.s.spindle.CommandStop(time.Now())
				p.s.spindle.trueRPM = 0
				p.s.spindle.filteredRPM = 0
			}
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
	busyBlocked := p.s.isBusyConsoleBlockedLocked(cmd)
	p.s.mu.Unlock()
	if p.s.fault().DropCommand == cmd {
		p.c.Close()
		return
	}
	if busyBlocked {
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
		p.s.mu.Lock()
		blockDiag := p.s.faults.BlockDiagnoseDuringJob && (p.s.state == "Run" || p.s.state == "Tool")
		p.s.mu.Unlock()
		if blockDiag {
			return
		}
		p.diagnostic()
	case cmd == "$G":
		p.s.mu.Lock()
		wcs := wcsName(p.s.activeWCS)
		rpm := p.s.spindleRPM
		tool := 1
		if p.s.faults.ToolNumber != nil {
			tool = *p.s.faults.ToolNumber
		}
		p.s.mu.Unlock()
		dist := "G90"
		if !p.absolute {
			dist = "G91"
		}
		spindleMode := "M5"
		if rpm > 0 {
			spindleMode = "M3"
		}
		p.text(fmt.Sprintf("[G0 %s G17 G21 %s G94 M0 %s M9 T%d F100 S10000]\nok\n", wcs, dist, spindleMode, tool))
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
		offsets := p.s.wcsOffsets
		rotations := p.s.wcsRotations
		p.s.mu.Unlock()
		var b strings.Builder
		for i := 0; i < 6; i++ {
			if rotations[i] == 0 {
				fmt.Fprintf(&b, "[%s:%.4f,%.4f,%.4f,0,0,0]\n", wcsName(i), offsets[i][0], offsets[i][1], offsets[i][2])
			} else {
				fmt.Fprintf(&b, "[%s:%.4f,%.4f,%.4f,0,0,%.4f]\n", wcsName(i), offsets[i][0], offsets[i][1], offsets[i][2], rotations[i])
			}
		}
		fmt.Fprintf(&b, "[G92:0,0,0,0,0]\n[TL0:%.4f]\n[PRB:0,0,0:0]\nok\n", tlo)
		p.text(b.String())
	case cmd == "M493.4":
		p.s.mu.Lock()
		alarmLocked := p.s.isCarveraAir220cLocked() && p.s.state == "Alarm"
		p.s.mu.Unlock()
		if alarmLocked {
			p.text("error:Alarm lock\n")
			break
		}
		current, reference := -20.0, -10.0
		f := p.s.fault()
		if f.StockFixture != nil && f.ToolOffset != nil {
			reference = -115.340
			current = reference + *f.ToolOffset
		}
		p.text(fmt.Sprintf("current tool offset [%.4f] , reference tool offset [%.4f]\nno one-off tool setter position offsets configured\nTool setter position (MCS): X[-10.000] Y[-20.000] Z[-100.000]\nok\n", current, reference))
	case cmd == "G54" || cmd == "G55" || cmd == "G56" || cmd == "G57" || cmd == "G58" || cmd == "G59":
		idx := int(cmd[2] - '4')
		p.s.mu.Lock()
		p.s.activeWCS = idx
		p.s.mu.Unlock()
		p.text("ok\n")
	case strings.HasPrefix(cmd, "G10 "):
		p.handleG10(cmd)
	case strings.HasPrefix(cmd, "M220 ") || strings.HasPrefix(cmd, "M223 "):
		p.handleOverride(cmd)
	case cmd == "M5" || cmd == "M3" || cmd == "M4" || strings.HasPrefix(cmd, "M3 ") || strings.HasPrefix(cmd, "M4 "):
		p.handleSpindle(cmd)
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
	case cmd == "$H" || strings.HasPrefix(cmd, "G53 G1 ") || strings.HasPrefix(cmd, "G53 G0 ") || strings.HasPrefix(cmd, "G1 ") || strings.HasPrefix(cmd, "G0 "):
		p.move(cmd)
	case cmd == "$X" || cmd == "M999":
		p.s.mu.Lock()
		alarm := p.s.state == "Alarm" && !p.s.faults.EmergencyStop
		latchedH41 := alarm && p.s.haltReason == HaltSpindleAlarm
		needsM999 := cmd == "$X" && p.s.faults.HaltRequiresM999
		if alarm && !needsM999 && !latchedH41 {
			p.s.state = "Idle"
			p.s.haltReason = HaltNone
		}
		p.s.mu.Unlock()
		if latchedH41 || (alarm && needsM999) {
			p.text("ok\n")
			p.status()
		} else if alarm {
			if cmd == "M999" {
				p.text("WARNING: After HALT you should home as position is currently unknown\nok\n")
			} else {
				p.text("[Caution: Unlocked]\nok\n")
			}
			p.status()
		} else {
			p.text("error: alarm could not be cleared\n")
		}
	case cmd == "M851 S100" || cmd == "M852":
		p.s.mu.Lock()
		p.s.extOn = cmd == "M851 S100"
		p.s.mu.Unlock()
		p.text("ok\n")
	case cmd == "M821" || cmd == "M822" || cmd == "M831" || cmd == "M832" || cmd == "M841" || cmd == "M842":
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
			p.s.resumePosition = p.s.position
			if p.s.useSpindlePhysicsLocked() {
				p.s.resumeRPM = p.s.spindle.targetRPM
				p.s.spindle.CommandStop(time.Now())
			} else {
				p.s.resumeRPM = p.s.spindleRPM
				p.s.spindleRPM = 0
			}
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
			p.s.position = p.s.resumePosition
			if p.s.useSpindlePhysicsLocked() {
				if p.s.resumeRPM > 0 {
					p.s.spindle.CommandStart(p.s.resumeRPM, time.Now())
				}
			} else {
				p.s.spindleRPM = p.s.resumeRPM
			}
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
		p.s.measuringTool = false
		p.s.state = "Idle"
		p.s.currentFeed = 0
		p.s.currentPowerW = 0
		if p.s.useSpindlePhysicsLocked() {
			p.s.spindle.CommandStop(time.Now())
		}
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
		p.paceSDTransfer(len(f.Data) - 4)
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
		p.paceSDTransfer(len(b) - 4)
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

func (p *peer) paceSDTransfer(nBytes int) {
	if nBytes <= 0 {
		return
	}
	p.s.mu.Lock()
	bps := p.s.faults.SDTransferBytesPerSec
	scale := p.s.effectiveTimeScaleLocked()
	p.s.mu.Unlock()
	if bps <= 0 {
		return
	}
	delay := time.Duration(float64(nBytes) / float64(bps) * float64(time.Second) / scale)
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	select {
	case <-timer.C:
	case <-p.ctx.Done():
		timer.Stop()
	}
}
func (p *peer) handleG10(cmd string) {
	fields := strings.Fields(cmd)
	lCode := -1
	pCode := -1
	var axisSet [3]bool
	var axisVal [3]float64
	rotSet := false
	rotVal := 0.0
	for _, field := range fields[1:] {
		if len(field) < 2 {
			p.text("error: invalid G10\n")
			return
		}
		code := field[0]
		val, err := strconv.ParseFloat(field[1:], 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
			p.text("error: invalid G10\n")
			return
		}
		switch code {
		case 'L':
			lCode = int(val)
		case 'P':
			pCode = int(val)
		case 'X':
			axisSet[0], axisVal[0] = true, val
		case 'Y':
			axisSet[1], axisVal[1] = true, val
		case 'Z':
			axisSet[2], axisVal[2] = true, val
		case 'R':
			if math.Abs(val) > 360 {
				p.text("error: invalid WCS rotation\n")
				return
			}
			rotSet, rotVal = true, val
		default:
			p.text("error: invalid G10\n")
			return
		}
	}
	if (lCode != 2 && lCode != 20) || pCode < 0 || pCode > 6 || (!axisSet[0] && !axisSet[1] && !axisSet[2] && !rotSet) {
		p.text("error: invalid G10\n")
		return
	}
	p.s.mu.Lock()
	idx := p.s.activeWCS
	if pCode >= 1 {
		idx = pCode - 1
	}
	tlo := 0.0
	if p.s.faults.ToolOffset != nil {
		tlo = *p.s.faults.ToolOffset
	}
	for i := 0; i < 3; i++ {
		if !axisSet[i] {
			continue
		}
		if lCode == 2 {
			p.s.wcsOffsets[idx][i] = axisVal[i]
		} else {
			if i == 2 {
				p.s.wcsOffsets[idx][i] = p.s.position[i] - tlo - axisVal[i]
			} else {
				p.s.wcsOffsets[idx][i] = p.s.position[i] - axisVal[i]
			}
		}
	}
	if rotSet {
		p.s.wcsRotations[idx] = rotVal
	}
	p.s.mu.Unlock()
	p.text("ok\n")
}

func (p *peer) handleOverride(cmd string) {
	fields := strings.Fields(cmd)
	if len(fields) != 2 || len(fields[1]) < 2 || fields[1][0] != 'S' {
		p.text("error: invalid override\n")
		return
	}
	val, err := strconv.ParseFloat(fields[1][1:], 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		p.text("error: invalid override\n")
		return
	}
	pct := int(math.Round(val))
	switch fields[0] {
	case "M220":
		if pct < 10 || pct > 200 {
			p.text("error: feed override out of range\n")
			return
		}
		p.s.mu.Lock()
		p.s.feedOverride = pct
		p.s.mu.Unlock()
	case "M223":
		if pct < 50 || pct > 150 {
			p.text("error: spindle override out of range\n")
			return
		}
		p.s.mu.Lock()
		p.s.spindleOverride = pct
		p.s.mu.Unlock()
	default:
		p.text("error: invalid override\n")
		return
	}
	p.text("ok\n")
}

func (p *peer) handleSpindle(cmd string) {
	fields := strings.Fields(cmd)
	switch fields[0] {
	case "M5":
		p.s.mu.Lock()
		now := time.Now()
		if p.s.useSpindlePhysicsLocked() {
			p.s.advanceSpindleIdleLocked(now)
			p.s.spindle.CommandStop(now)
			p.s.spindleRPM = p.s.spindle.filteredRPM
		} else {
			p.s.spindleRPM = 0
		}
		if p.s.faults.SpindleRunState && !p.s.playing && p.s.state == "Run" {
			p.s.state = "Idle"
		}
		p.s.mu.Unlock()
		p.text("ok\n")
	case "M3", "M4":
		rpm := 10000.0
		for _, field := range fields[1:] {
			if len(field) >= 2 && field[0] == 'S' {
				v, err := strconv.ParseFloat(field[1:], 64)
				if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
					p.text("error: invalid spindle speed\n")
					return
				}
				rpm = v
			}
		}
		p.s.mu.Lock()
		now := time.Now()
		if p.s.useSpindlePhysicsLocked() {
			p.s.advanceSpindleIdleLocked(now)
			p.s.spindle.CommandStart(rpm, now)
			p.s.spindleRPM = p.s.spindle.filteredRPM
		} else {
			p.s.spindleRPM = rpm
		}
		if p.s.faults.SpindleRunState && rpm > 0 && p.s.state == "Idle" {
			p.s.state = "Run"
		}
		p.s.mu.Unlock()
		p.text("ok\n")
	}
}

type plannedToolChange struct {
	waypointIdx int
	progress    int
	tool        int
	triggered   bool
}

type playbackPlan struct {
	waypoints   [][3]float64
	toolChanges []plannedToolChange
}

func parsePlaybackPlan(data []byte, start [3]float64, offsets [6][3]float64, activeWCS int, tlo float64) playbackPlan {
	plan := playbackPlan{waypoints: [][3]float64{start}}
	cur := start
	motion := ""
	absolute := true
	scale := 1.0
	wcs := activeWCS
	pendingTool := -1
	hasMoved := false

	for _, rawLine := range strings.Split(string(data), "\n") {
		var clean strings.Builder
		depth := 0
		for _, r := range rawLine {
			if r == ';' && depth == 0 {
				break
			}
			if r == '(' {
				depth++
				continue
			}
			if r == ')' {
				if depth > 0 {
					depth--
				}
				continue
			}
			if depth == 0 {
				clean.WriteRune(r)
			}
		}
		line := strings.ToUpper(strings.TrimSpace(clean.String()))
		if line == "" || line == "%" {
			continue
		}
		machineBlock := false
		hasM6 := false
		hasAxis := false
		var vals [3]float64
		var setAxis [3]bool
		for i := 0; i < len(line); {
			if line[i] == ' ' || line[i] == '\t' || line[i] == '\r' {
				i++
				continue
			}
			letter := line[i]
			if letter < 'A' || letter > 'Z' {
				break
			}
			i++
			startIdx := i
			if i < len(line) && (line[i] == '+' || line[i] == '-') {
				i++
			}
			for i < len(line) && ((line[i] >= '0' && line[i] <= '9') || line[i] == '.') {
				i++
			}
			v, err := strconv.ParseFloat(line[startIdx:i], 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			switch letter {
			case 'G':
				g := int(math.Round(v))
				switch g {
				case 0:
					motion = "G0"
				case 1:
					motion = "G1"
				case 20:
					scale = 25.4
				case 21:
					scale = 1.0
				case 53:
					machineBlock = true
				case 54, 55, 56, 57, 58, 59:
					wcs = g - 54
				case 90:
					absolute = true
				case 91:
					absolute = false
				}
			case 'M':
				if int(math.Round(v)) == 6 {
					hasM6 = true
				}
			case 'T':
				if v >= 0 {
					pendingTool = int(math.Round(v))
				}
			case 'X':
				setAxis[0], vals[0], hasAxis = true, v*scale, true
			case 'Y':
				setAxis[1], vals[1], hasAxis = true, v*scale, true
			case 'Z':
				setAxis[2], vals[2], hasAxis = true, v*scale, true
			}
		}
		if hasM6 && !hasAxis && pendingTool >= 0 && hasMoved {
			plan.toolChanges = append(plan.toolChanges, plannedToolChange{
				waypointIdx: len(plan.waypoints) - 1,
				tool:        pendingTool,
			})
			continue
		}
		if hasAxis && (motion == "G0" || motion == "G1") {
			next := cur
			off := offsets[wcs]
			for axis := 0; axis < 3; axis++ {
				if !setAxis[axis] {
					continue
				}
				if machineBlock {
					next[axis] = vals[axis]
				} else if absolute {
					next[axis] = off[axis] + vals[axis]
					if axis == 2 {
						next[axis] += tlo
					}
				} else {
					next[axis] += vals[axis]
				}
			}
			cur = next
			plan.waypoints = append(plan.waypoints, next)
			hasMoved = true
		}
	}
	segments := len(plan.waypoints) - 1
	for i := range plan.toolChanges {
		pc := 50
		if segments > 0 {
			pc = int(math.Round(float64(plan.toolChanges[i].waypointIdx) / float64(segments) * 100))
		}
		if pc < 5 {
			pc = 5
		}
		if pc > 95 {
			pc = 95
		}
		plan.toolChanges[i].progress = pc
	}
	return plan
}

func interpolateWaypoints(waypoints [][3]float64, progress int) [3]float64 {
	if len(waypoints) == 1 || progress <= 0 {
		return waypoints[0]
	}
	if progress >= 100 {
		return waypoints[len(waypoints)-1]
	}
	u := float64(progress) / 100.0 * float64(len(waypoints)-1)
	idx := int(u)
	if idx >= len(waypoints)-1 {
		return waypoints[len(waypoints)-1]
	}
	frac := u - float64(idx)
	a, b := waypoints[idx], waypoints[idx+1]
	return [3]float64{
		a[0] + (b[0]-a[0])*frac,
		a[1] + (b[1]-a[1])*frac,
		a[2] + (b[2]-a[2])*frac,
	}
}

func (p *peer) play(name string) {
	f := p.s.fault()
	p.s.mu.Lock()
	data, ok := p.s.files[name]
	busy := p.s.playing || !p.s.homed
	startPos := p.s.position
	offsets := p.s.wcsOffsets
	activeWCS := p.s.activeWCS
	tlo := 0.0
	if p.s.faults.ToolOffset != nil {
		tlo = *p.s.faults.ToolOffset
	}
	p.s.mu.Unlock()
	if f.RefuseStart || !ok || busy {
		p.text("error: start refused\n")
		return
	}
	p.s.mu.Lock()
	accurate := p.s.useAccuratePlaybackLocked()
	p.s.mu.Unlock()
	if accurate {
		p.playAccurate(name, data)
		return
	}
	plan := parsePlaybackPlan(data, startPos, offsets, activeWCS, tlo)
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
			if p.s.measuringTool {
				p.s.mu.Unlock()
				continue
			}
			if f.ManualToolChange && !toolWaited && p.s.progress >= 25 {
				p.s.state = "Tool"
				toolWaited = true
			}
			if p.s.state == "Run" {
				for i := range plan.toolChanges {
					if !plan.toolChanges[i].triggered && p.s.progress >= plan.toolChanges[i].progress {
						plan.toolChanges[i].triggered = true
						target := plan.toolChanges[i].tool
						p.s.faults.TargetTool = &target
						p.s.state = "Tool"
						break
					}
				}
			}
			if p.s.state == "Run" {
				p.s.progress += 5
				if p.s.progress > 100 {
					p.s.progress = 100
				}
				if len(plan.waypoints) >= 2 {
					p.s.position = interpolateWaypoints(plan.waypoints, p.s.progress)
				}
			}
			done := p.s.progress >= 100 && p.s.state == "Run"
			if done {
				if len(plan.waypoints) >= 2 {
					p.s.position = plan.waypoints[len(plan.waypoints)-1]
				}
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
// SetProbeBox updates the simulator's dynamic rectangular workpiece target
// when no explicit static ProbeTargets.Box was configured.
func (s *Server) SetProbeBox(box *ProbeBox) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if box == nil {
		s.dynamicProbeBox = nil
		return
	}
	cp := *box
	s.dynamicProbeBox = &cp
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
		dynBox := p.s.dynamicProbeBox
		wp := cloneVirtualWorkpiece(p.s.virtualWorkpiece)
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
			// Reject bad moves here so an error cannot also reach the final ok.
			var code string
			var axis byte
			var travel float64
			if _, err := fmt.Sscanf(cmd, "%s %c%f", &code, &axis, &travel); err != nil || travel == 0 || math.IsNaN(travel) || math.IsInf(travel, 0) {
				p.text("error: invalid probe command\n")
				return
			}
			i := strings.IndexByte("XYZ", axis)
			if i < 0 {
				p.text("error: invalid probe axis\n")
				return
			}
			if f.ProbeTargets != nil {
				targets := *f.ProbeTargets
				if targets.Box == nil && dynBox != nil {
					cp := *dynBox
					targets.Box = &cp
					targets.SurfaceZ = nil
				}
				p.targetProbe(i, travel, targets)
				break
			}
			if wp != nil {
				p.workpieceProbe(i, travel, *wp)
				break
			}
			if f.StockFixture != nil {
				p.stockProbe(i, travel, *f.StockFixture)
				break
			}
			if f.JawFixture != nil {
				p.fixtureProbe(i, travel, *f.JawFixture, f.Probe == "blocked-descent" && code == "G38.3")
				break
			}
			if f.JawStart == nil {
				p.text("[PRB:0,0,5:1]\n")
				break
			}
			if code != "G38.2" || i == 2 {
				p.text("error: unsupported simulated jaw search\n")
				return
			}
			p.s.mu.Lock()
			pos := p.s.position
			sign := 1.0
			if travel < 0 {
				sign = -1
			}
			// A flat face with 0.001 mm normal deviation per mm along its length.
			pos[i] = f.JawStart[i] + sign + 0.001*(pos[1-i]-f.JawStart[1-i])
			p.s.position = pos
			p.s.mu.Unlock()
			p.text(fmt.Sprintf("[PRB:%.3f,%.3f,%.3f:1]\n", pos[0], pos[1], pos[2]))
		}
		p.text("ok\n")
	}()
}

func (p *peer) fixtureProbe(i int, travel float64, j JawFixture, blocked bool) {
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
	if i == 2 && blocked {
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
