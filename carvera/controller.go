// Package carvera provides the machine API independently of HTTP. All wire
// operations pass through dispatch; hardware motion has no enabling flag yet.
package carvera

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cncdeck/firmware"
	"cncdeck/internal/appconfig"
	"cncdeck/protocol"
	"cncdeck/simulator"
)

type Capability string

const (
	JawIndication       Capability = "fixed-jaw-indication"
	Machining           Capability = "machining"
	ReadOnly            Capability = "stationary-read-only"
	Storage             Capability = "stationary-storage"
	FirmwareMaintenance Capability = "firmware-maintenance"
	Simulation          Capability = "simulator"
)

type Config struct {
	Target                 string // host:port; empty starts an owned loopback simulator
	Protocol               string // framed (default) or legacy
	Capability             Capability
	ConfigurationDirectory string
	ExpectedModel          string
	ExpectedFirmware       string
	FirmwareDirectory      string
	ModelDirectory         string
	FirmwareClient         *firmware.Client
	FirmwareRebootTimeout  time.Duration
	Database               string
	Directory              string
	Timeout                time.Duration
	StaleAfter             time.Duration
	PollInterval           time.Duration
	SimulatorFaults        simulator.Faults
	AutonomyLevel          AutonomyLevel
	AudioInput             string
	AudioAutoStart         bool
	CameraSource           string
	MediaDirectory         string
	AllowOffline           bool
}
type Controller struct {
	cfg                  Config
	session              *session
	store                *store
	Events               *Events
	audio                *audioManager
	media                *mediaRecorder
	camera               *cameraHub
	sim                  *simulator.Server
	simOwned             bool
	simWorkpieceSync     bool
	ctx                  context.Context
	cancel               context.CancelFunc
	wg                   sync.WaitGroup
	owner                chan struct{}
	mu                   sync.Mutex // serializes durable operation/job transitions and submissions
	transferMu           sync.Mutex
	dispatchGate         chan struct{} // orders complete command writes
	haltEpoch            atomic.Uint64
	sequenceStop         chan struct{}
	transfer             bool
	fatal                error
	identity             map[string]string
	identityGeneration   uint64
	identityVerifiedGen  uint64
	identityMismatch     string
	identityChanged      bool
	armedGeneration      uint64
	armedEpoch           uint64
	armedUntil           time.Time
	jawPreview           *JawSweep
	jawRunning           bool
	machiningSession     string
	stockPreview         *StockReview
	generalProbePreview  *GeneralProbeReview
	jobPreview           *JobReview
	toolChangeRunning    bool
	toolChangeGeneration uint64
	toolChangeEpoch      uint64
	toolChangeTarget     int
	machiningJob         bool
	jobPlaying           bool
	lastWCS              string
	contJog              *continuousJogSession
	targetLock           *os.File
}
type Status struct {
	Snapshot
	Target        string        `json:"target"`
	Capability    Capability    `json:"capability"`
	Protocol      string        `json:"protocol"`
	MotionEnabled bool          `json:"motion_enabled"`
	Autonomy      AutonomyLevel `json:"autonomy"`
	StorageError  string        `json:"storage_error,omitempty"`
	IdentityError string        `json:"identity_error,omitempty"`
}

func Open(ctx context.Context, cfg Config) (*Controller, error) {
	if cfg.Protocol == "" {
		cfg.Protocol = "framed"
	}
	if cfg.Protocol != "framed" && cfg.Protocol != "legacy" {
		return nil, errors.New("protocol must be framed or legacy")
	}
	if cfg.ConfigurationDirectory == "" {
		cfg.ConfigurationDirectory = appconfig.DataPath("configuration")
	}
	if cfg.FirmwareDirectory == "" {
		cfg.FirmwareDirectory = appconfig.DataPath("firmware")
	}
	if cfg.FirmwareRebootTimeout <= 0 {
		cfg.FirmwareRebootTimeout = 90 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = 3 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Second
	}
	if cfg.Directory == "" {
		cfg.Directory = "/sd/headless-tests"
	}
	if !regexp.MustCompile(`^/sd/headless-[a-z0-9-]{1,32}$`).MatchString(cfg.Directory) {
		return nil, fmt.Errorf("directory must be /sd/headless- followed by 1–32 lowercase letters, digits or hyphens")
	}
	c := &Controller{machiningSession: newID(), cfg: cfg, Events: NewEvents(), owner: make(chan struct{}, 1), dispatchGate: make(chan struct{}, 1), sequenceStop: make(chan struct{})}
	c.audio = newAudioManager(c, cfg.AudioInput)
	address := cfg.Target
	target := cfg.Target
	if address == "" {
		s, err := simulator.StartProtocol(cfg.Protocol, cfg.SimulatorFaults)
		if err != nil {
			return nil, err
		}
		c.sim = s
		address = s.Address()
		target = "simulator"
		c.cfg.Capability = Simulation
	} else {
		if _, _, err := net.SplitHostPort(address); err != nil {
			return nil, fmt.Errorf("target must be host:port: %w", err)
		}
		if cfg.Capability == "" {
			c.cfg.Capability = ReadOnly
		}
		if c.canIndicate() && (cfg.Protocol != "framed" || !strings.HasPrefix(cfg.ExpectedModel, "CA1,") || cfg.ExpectedFirmware != "2.2.0c") {
			return nil, errors.New("fixed-jaw indication requires a saved framed Carvera Air 2.2.0c profile")
		}
		if !c.canIndicate() && c.cfg.Capability != ReadOnly && c.cfg.Capability != Storage && c.cfg.Capability != FirmwareMaintenance {
			return nil, fmt.Errorf("hardware permits stationary-read-only, stationary-storage, firmware-maintenance, fixed-jaw-indication, or machining")
		}
	}
	lock, err := lockTarget(target)
	if err != nil {
		if c.sim != nil {
			c.sim.Close()
		}
		return nil, err
	}
	c.targetLock = lock
	opened := false
	defer func() {
		if !opened && lock != nil {
			lock.Close()
		}
	}()
	s, err := openStore(cfg.Database, target)
	if err != nil {
		if c.sim != nil {
			c.sim.Close()
		}
		return nil, err
	}
	c.store = s
	if err = s.reconcile(); err != nil {
		s.close()
		if c.sim != nil {
			c.sim.Close()
		}
		return nil, err
	}
	if cfg.AutonomyLevel != "" {
		policy := DefaultAutonomyPolicyFor(cfg.AutonomyLevel)
		policy.UpdatedBy = "startup-flag"
		if _, err = c.SetAutonomy(policy); err != nil {
			s.close()
			if c.sim != nil {
				c.sim.Close()
			}
			return nil, err
		}
	}
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.camera = newCameraHub(c)
	c.media = newMediaRecorder(c)
	c.session = newSession(address, cfg.Timeout, cfg.StaleAfter, c.Events)
	c.session.legacy = cfg.Protocol == "legacy"
	c.session.allowTextCommands = c.cfg.Capability == Simulation
	c.session.onDrop = func(_ error) {
		c.downgradeAutonomousOnFault("machine connection lost")
	}
	if err = c.session.startWithOptions(c.ctx, cfg.AllowOffline); err != nil {
		c.cancel()
		s.close()
		if c.sim != nil {
			c.sim.Close()
		}
		return nil, err
	}
	if (cfg.ExpectedModel != "" || cfg.ExpectedFirmware != "") && c.session.snapshot().Connected {
		if err = c.verifyExpectedIdentityOnOpen(c.ctx); err != nil {
			c.Close()
			return nil, err
		}
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		tick := time.NewTicker(cfg.PollInterval)
		defer tick.Stop()
		syncConnected := func() {
			snap := c.session.snapshot()
			if !snap.Connected || len(c.owner) != 0 {
				return
			}
			var status Status
			if snap.Report != nil && ((len(snap.Report.Progress) >= 4 && snap.Report.Progress[3] == 1) || snap.Report.State == "Tool") {
				status, _ = c.refreshWithTimeout(c.ctx, max(45*time.Second, c.cfg.Timeout))
			} else {
				status, _ = c.Refresh(c.ctx)
			}
			if c.cfg.ExpectedModel != "" || c.cfg.ExpectedFirmware != "" {
				// Only run console identity verification (model/version) when live
				// status is fresh and the controller is Idle or Alarm.
				if !status.Connected || status.Stale || status.Report == nil || (status.Report.State != "Idle" && status.Report.State != "Alarm") {
					return
				}
				c.mu.Lock()
				verifiedGen := c.identityVerifiedGen
				c.mu.Unlock()
				if verifiedGen != status.Generation {
					if err := c.verifyExpectedIdentity(c.ctx); err != nil {
						c.Events.Publish("status", c.Status())
						return
					}
				}
			}
		}
		for {
			select {
			case <-c.ctx.Done():
				return
			case <-c.session.connectedNotify:
				syncConnected()
			case <-tick.C:
				syncConnected()
			}
		}
	}()
	if c.sim != nil {
		c.attachOwnedSimulator(c.sim, cfg.SimulatorFaults)
	}
	if cfg.AudioAutoStart && cfg.AudioInput != "" {
		if _, e := c.StartAudio(c.ctx, AudioConfig{Input: cfg.AudioInput}, true); e != nil {
			c.Close()
			return nil, e
		}
	}
	opened = true
	return c, nil
}
func (c *Controller) Close() {
	c.cancel()
	if c.media != nil {
		c.media.close()
	}
	if c.camera != nil {
		c.camera.close()
	}
	if c.audio != nil {
		c.audio.close()
	}
	c.session.close()
	c.wg.Wait()
	c.mu.Lock()
	sim := c.sim
	simOwned := c.simOwned
	c.mu.Unlock()
	if simOwned && sim != nil {
		sim.Close()
	}
	c.store.close()
	if c.targetLock != nil {
		c.targetLock.Close()
	}
}

// Reconnect closes only the TCP connection and waits for a new generation.
// It sends no machine reset, unlock or recovery commands.
func (c *Controller) Reconnect(ctx context.Context) error {
	if err := c.acquire(); err != nil {
		return err
	}
	defer c.release()
	g := c.session.snapshot().Generation
	c.session.mu.Lock()
	conn := c.session.conn
	c.session.mu.Unlock()
	if conn != nil {
		c.session.drop(conn, ErrDisconnected)
	}
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
			s := c.session.snapshot()
			if s.Connected && s.Generation > g {
				return nil
			}
		}
	}
}
func (c *Controller) canIndicate() bool {
	return c.cfg.Capability == JawIndication || c.cfg.Capability == Machining
}

func (c *Controller) Status() Status {
	c.mu.Lock()
	err := c.fatal
	mismatch := c.identityMismatch
	c.mu.Unlock()
	autonomy := AutonomyPropose
	if p, e := c.Autonomy(); e == nil {
		autonomy = p.Level
	}
	s := Status{Snapshot: c.session.snapshot(), Target: c.store.target, Capability: c.cfg.Capability, Protocol: c.wireProtocol(), MotionEnabled: c.cfg.Capability == Simulation || c.canIndicate(), Autonomy: autonomy}
	if err != nil {
		s.StorageError = err.Error()
	}
	if mismatch != "" {
		s.IdentityError = mismatch
	}
	return s
}
func (c *Controller) timeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.cfg.Timeout)
}
func (c *Controller) acquire() error {
	select {
	case c.owner <- struct{}{}:
		return nil
	default:
		return ErrBusy
	}
}
func (c *Controller) release() { <-c.owner }

// IsBusy reports whether an exclusive controller operation currently holds ownership.
func (c *Controller) IsBusy() bool { return len(c.owner) > 0 }

func (c *Controller) trackHalt(t *transaction) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t.checkHalt = true
	t.haltEpoch = c.haltEpoch.Load()
	t.stop = c.sequenceStop
}

type intent int

const (
	queryStatus intent = iota
	queryModel
	queryVersion
	queryDiagnostic
	queryHoming
	queryModal
	queryOffsets
	queryToolLength
	listConfiguration
	readConfiguration
	listFiles
	makeDirectory
	uploadFile
	downloadFile
	deleteFile
	playJob
	pauseJob
	resumeJob
	abortJob
	queryProgress
	rawCommand
	probeCommand
	holdControl
	resumeControl
	haltControl
	homeAxes
	moveAxis
	listFirmware
	readFirmware
	publishFirmware
	resetFirmware
	jawSeek
	jawPosition
	jawWait
	jawApproachMove
	jawApproachProbe
	stockSeek
	setStockOrigin
	loadCutter
	manualCommand
	continuousJogCommand
	generalProbe
	setOverride
	mdiCommand
)

func (c *Controller) authorize(op intent) error {
	c.mu.Lock()
	fatal := c.fatal
	mismatch := c.identityMismatch
	verifiedGen := c.identityVerifiedGen
	c.mu.Unlock()
	if fatal != nil && op != queryStatus && op != haltControl && op != holdControl && op != pauseJob && op != abortJob && op != loadCutter {
		return fmt.Errorf("persistent store failed: %w", fatal)
	}
	if op > readConfiguration && op != haltControl && (c.cfg.ExpectedModel != "" || c.cfg.ExpectedFirmware != "") {
		if mismatch != "" {
			return errors.New(mismatch)
		}
		snap := c.session.snapshot()
		allowUnverified := op == holdControl || op == pauseJob || op == abortJob ||
			(op == loadCutter && snap.Report != nil && snap.Report.State == "Tool")
		if snap.Connected && verifiedGen != snap.Generation && !allowUnverified {
			return errors.New("machine identity has not been verified on this connection yet")
		}
	}
	if op >= listFirmware && op <= resetFirmware && (c.cfg.Capability == FirmwareMaintenance || c.cfg.Capability == Simulation) {
		return nil
	}
	if c.canIndicate() && (op == jawSeek || op == jawPosition || op == jawWait || op == jawApproachMove || op == jawApproachProbe || op == haltControl) {
		return nil
	}
	if c.cfg.Capability == Machining {
		switch op {
		case playJob, pauseJob, resumeJob, abortJob, holdControl, resumeControl, queryProgress, stockSeek, setStockOrigin, loadCutter, manualCommand, continuousJogCommand, generalProbe, setOverride, mdiCommand:
			return nil
		}
	}
	if op <= readConfiguration {
		return nil
	}
	if op <= deleteFile && (c.cfg.Capability == Machining || c.cfg.Capability == Storage || c.cfg.Capability == FirmwareMaintenance || c.cfg.Capability == Simulation) {
		return nil
	}
	if c.cfg.Capability == Simulation {
		return nil
	}
	return ErrForbidden
}
func (c *Controller) validatePath(name string, dir bool) error {
	if dir && name == c.cfg.Directory {
		return nil
	}
	if path.Dir(name) != c.cfg.Directory || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`).MatchString(path.Base(name)) || strings.Contains(strings.ToLower(name), ".lz") {
		return fmt.Errorf("path must name an uncompressed file directly in %s", c.cfg.Directory)
	}
	return nil
}
func singleCommand(s string) error {
	if len(s) == 0 || len(s) > 480 || strings.TrimSpace(s) != s {
		return fmt.Errorf("command must contain 1–480 characters with no surrounding whitespace")
	}
	for _, r := range s {
		if r < 32 || r > 126 || strings.ContainsRune(";&|", r) {
			return fmt.Errorf("command chaining and control characters are forbidden")
		}
	}
	return nil
}

// dispatch is the only command renderer. Stationary operations are enum values
// with fixed syntax, never user text classified by its first token.
func (c *Controller) dispatch(ctx context.Context, t *transaction, op intent, arg string) error {
	epoch := c.haltEpoch.Load()
	select {
	case c.dispatchGate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.dispatchGate }()
	if op >= playJob && op != haltControl && epoch != c.haltEpoch.Load() {
		return ErrHalted
	}
	if err := c.authorize(op); err != nil {
		return err
	}
	if t != nil && t.checkHalt && t.haltEpoch != c.haltEpoch.Load() {
		return ErrHalted
	}
	f := protocol.Frame{Type: protocol.Command}
	switch op {
	case queryStatus:
		f.Type = protocol.Realtime
		f.Data = []byte{'?'}
	case queryModel:
		f.Data = []byte("model")
	case queryVersion:
		f.Data = []byte("version")
	case queryDiagnostic:
		f.Data = []byte("diagnose")
	case queryHoming:
		f.Data = []byte("G28.6")
	case queryModal:
		f.Data = []byte("$G")
	case queryOffsets:
		f.Data = []byte("$#")
	case queryToolLength:
		f.Data = []byte("M493.4")
	case listConfiguration, readConfiguration:
		command, err := configurationCommand(op, arg, c.wireProtocol())
		if err != nil {
			return err
		}
		f.Data = []byte(command)
		if op == readConfiguration {
			f.Type = protocol.FileStart
		}
	case listFiles, makeDirectory, uploadFile, downloadFile, deleteFile:
		if err := c.validatePath(arg, op == listFiles || op == makeDirectory); err != nil {
			return err
		}
		if op == downloadFile || op == deleteFile {
			if _, err := c.store.file(arg); err != nil {
				return fmt.Errorf("file is not owned by this service: %w", err)
			}
		}
		prefix := map[intent]string{listFiles: "ls -s ", makeDirectory: "mkdir ", uploadFile: "upload ", downloadFile: "download ", deleteFile: "rm "}[op]
		if c.wireProtocol() == "legacy" && op == listFiles {
			prefix = "ls -s -e "
		}
		f.Data = []byte(prefix + arg)
		if c.wireProtocol() == "legacy" && (op == makeDirectory || op == deleteFile) {
			f.Data = append(f.Data, []byte(" -e")...)
		}
		if op == uploadFile || op == downloadFile {
			f.Type = protocol.FileStart
		}
	case listFirmware, readFirmware, publishFirmware, resetFirmware:
		if t == nil {
			return errors.New("firmware operation requires a transaction")
		}
		command, err := c.firmwareCommand(op, arg)
		if err != nil {
			return err
		}
		f.Data = []byte(command)
		if op == readFirmware {
			f.Type = protocol.FileStart
		}
	case playJob:
		if err := c.validatePath(arg, false); err != nil {
			return err
		}
		f.Data = []byte("play " + arg)
	case pauseJob:
		f.Data = []byte("suspend")
	case resumeJob:
		f.Data = []byte("resume")
	case abortJob:
		f.Data = []byte("abort")
	case queryProgress:
		f.Data = []byte("progress")
	case jawSeek, jawPosition, jawApproachMove, jawApproachProbe:
		if t == nil || !t.checkHalt {
			return ErrForbidden
		}
		pattern := jawSeekSyntax
		if op == jawPosition {
			pattern = jawPositionSyntax
		}
		if op == jawApproachMove {
			pattern = jawApproachMoveSyntax
		}
		if op == jawApproachProbe {
			pattern = jawApproachProbeSyntax
		}
		if !pattern.MatchString(arg) {
			return errors.New("invalid fixed-jaw motion")
		}
		f.Data = []byte(arg)
	case manualCommand:
		if t == nil || !t.checkHalt {
			return ErrForbidden
		}
		switch arg {
		case "$H", "$X", "M999", "M851 S100", "M852":
		default:
			if !manualJogSyntax.MatchString(arg) {
				return errors.New("invalid machine control command")
			}
		}
		f.Data = []byte(arg)
	case continuousJogCommand:
		if t == nil || !t.checkHalt {
			return ErrForbidden
		}
		if !validContinuousJogCommand(arg) {
			return errors.New("invalid continuous jog command")
		}
		f.Data = []byte(arg)
	case stockSeek, setStockOrigin, loadCutter:
		if t == nil || !t.checkHalt {
			return ErrForbidden
		}
		pattern := stockSeekSyntax
		if op == setStockOrigin {
			pattern = stockOriginSyntax
		}
		if op == loadCutter {
			pattern = loadCutterSyntax
		}
		if !pattern.MatchString(arg) {
			return errors.New("invalid machining command")
		}
		f.Data = []byte(arg)
	case generalProbe:
		if t == nil || !t.checkHalt {
			return ErrForbidden
		}
		if !generalProbeSyntax.MatchString(arg) {
			return errors.New("invalid general probe command")
		}
		f.Data = []byte(arg)
	case setOverride:
		if !overrideSyntax.MatchString(arg) {
			return errors.New("invalid override command")
		}
		f.Data = []byte(arg)
	case mdiCommand:
		if t == nil || !t.checkHalt {
			return ErrForbidden
		}
		if err := validateMDICommand(arg); err != nil {
			return err
		}
		f.Data = []byte(arg)
	case jawWait:
		f.Data = []byte("M400")
	case rawCommand, probeCommand, homeAxes, moveAxis:
		if err := singleCommand(arg); err != nil {
			return err
		}
		f.Data = []byte(arg)
	case holdControl, resumeControl, haltControl:
		f.Type = protocol.Realtime
		f.Data = []byte{map[intent]byte{holdControl: '!', resumeControl: '~', haltControl: 0x18}[op]}
	default:
		return fmt.Errorf("unknown operation")
	}
	if c.wireProtocol() == "legacy" && ((op >= listFiles && op <= deleteFile) || (op >= listFirmware && op <= resetFirmware) || op == listConfiguration || op == readConfiguration) {
		if t == nil {
			return errors.New("file operation requires a transaction")
		}
		return t.writeRawBytes(append(f.Data, '\n'))
	}
	if t != nil {
		return t.send(f)
	}
	return c.session.write(ctx, c.session.snapshot().Generation, f)
}
func (c *Controller) fresh(t *transaction) error {
	if err := c.dispatch(t.ctx, t, queryStatus, ""); err != nil {
		return err
	}
	for {
		f, err := t.next()
		if err != nil {
			return err
		}
		if f.Type == protocol.Status {
			r, e := protocol.ParseReport(string(f.Data))
			if e != nil {
				return e
			}
			if r.State != "Idle" {
				return ErrBusy
			}
			if c.cfg.Capability != Simulation && (len(r.Spindle) == 0 || r.Spindle[0] != 0) {
				return errors.New("stationary storage requires confirmed zero spindle speed")
			}
			s := c.session.snapshot()
			if s.Stale || s.Generation != t.generation {
				return ErrBusy
			}
			return nil
		}
	}
}
func (c *Controller) queryStatusWithRetry(t *transaction, retryEvery time.Duration) error {
	if err := c.dispatch(t.ctx, t, queryStatus, ""); err != nil {
		return err
	}
	var retry <-chan time.Time
	if retryEvery > 0 {
		ticker := time.NewTicker(retryEvery)
		defer ticker.Stop()
		retry = ticker.C
	}
	for {
		select {
		case <-t.stop:
			return ErrHalted
		case <-t.ctx.Done():
			return t.ctx.Err()
		case <-retry:
			if err := c.dispatch(t.ctx, t, queryStatus, ""); err != nil {
				return err
			}
		case r := <-t.replies:
			if r.err != nil {
				return r.err
			}
			if r.frame.Type == protocol.Status {
				return nil
			}
		}
	}
}
func (c *Controller) Refresh(ctx context.Context) (Status, error) {
	return c.refreshWithTimeout(ctx, c.cfg.Timeout)
}

func (c *Controller) refreshWithTimeout(ctx context.Context, limit time.Duration) (Status, error) {
	if limit <= 0 {
		limit = c.cfg.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	retryEvery := time.Duration(0)
	if limit >= 2*time.Second {
		retryEvery = min(1500*time.Millisecond, limit/2)
	}
	err := c.session.transaction(ctx, func(t *transaction) error {
		return c.queryStatusWithRetry(t, retryEvery)
	})
	status := c.Status()
	if err == nil && status.Report != nil && !status.Stale {
		extPtr := vacuumRuntimeFor(c).getLastEXT()
		if sample, ok := SampleFromStatus(status, extPtr); ok {
			c.RecordTelemetrySample(sample)
		}
	}
	return status, err
}

func (c *Controller) stateAllowsConsole(r *protocol.Report) bool {
	if r == nil {
		return false
	}
	if r.State == "Idle" || r.State == "Alarm" {
		return true
	}
	// Carvera Air reports State="Run" when the spindle is turned on via MDI
	// even with no motion or SD job active. Allow owner-initiated MDI inspection
	// (e.g. RunMDI sending M3/M5) only when no tool change or SD job is active,
	// axes are stationary, and the spindle is actively spinning.
	if r.State == "Run" && len(c.owner) > 0 {
		c.mu.Lock()
		playing := c.jobPlaying
		toolChanging := c.toolChangeRunning
		c.mu.Unlock()
		feedMoving := len(r.Feed) > 0 && r.Feed[0] > 0
		sdPlaying := len(r.Progress) >= 4 && r.Progress[3] == 1
		spindleRunning := len(r.Spindle) > 0 && r.Spindle[0] > 0
		if !toolChanging && !playing && !feedMoving && !sdPlaying && spindleRunning {
			return true
		}
	}
	return false
}

func (c *Controller) ensureIdleOrAlarmForConsole(ctx context.Context) (Snapshot, error) {
	c.mu.Lock()
	activeBusy := c.jobPlaying || c.contJog != nil
	c.mu.Unlock()
	c.transferMu.Lock()
	transferring := c.transfer
	c.transferMu.Unlock()
	if activeBusy || transferring {
		return c.session.snapshot(), ErrBusy
	}
	snap := c.session.snapshot()
	if !snap.Connected {
		return snap, ErrDisconnected
	}
	if snap.Report != nil {
		if !c.stateAllowsConsole(snap.Report) {
			return snap, ErrBusy
		}
		if !snap.Stale {
			return snap, nil
		}
	}
	st, err := c.Refresh(ctx)
	if err != nil {
		return st.Snapshot, err
	}
	if !st.Connected {
		return st.Snapshot, ErrDisconnected
	}
	if st.Stale || st.Report == nil || !c.stateAllowsConsole(st.Report) {
		return st.Snapshot, ErrBusy
	}
	return st.Snapshot, nil
}

func (c *Controller) Identity(ctx context.Context) (map[string]string, error) {
	snap, err := c.ensureIdleOrAlarmForConsole(ctx)
	if err != nil {
		return map[string]string{}, err
	}
	return c.identityQuery(ctx, snap.Generation)
}

func (c *Controller) identityQuery(ctx context.Context, generation uint64) (map[string]string, error) {
	out := map[string]string{}
	for _, q := range []struct {
		op  intent
		key string
	}{{queryModel, "model"}, {queryVersion, "version"}} {
		queryTimeout := c.cfg.Timeout
		if queryTimeout >= 2*time.Second && queryTimeout < 12*time.Second {
			queryTimeout = 12 * time.Second
		}
		queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
		err := c.session.transaction(queryCtx, func(t *transaction) error {
			if err := c.dispatch(queryCtx, t, q.op, ""); err != nil {
				return err
			}
			var text string
			for {
				f, e := t.next()
				if e != nil {
					return e
				}
				if f.Type != protocol.Text {
					continue
				}
				text += string(f.Data)
				for {
					line, rest, complete := strings.Cut(text, "\n")
					if !complete {
						break
					}
					text = rest
					if strings.HasPrefix(strings.TrimSpace(line), q.key+" = ") {
						out[q.key] = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), q.key+" = "))
						return nil
					}
				}
				if len(text) > 16384 {
					return errors.New("identity response too long")
				}
			}
		})
		cancel()
		if err != nil {
			return out, err
		}
	}
	if c.session.snapshot().Generation != generation || !c.session.snapshot().Connected {
		return out, ErrDisconnected
	}
	c.mu.Lock()
	if c.identity != nil && (c.identity["model"] != out["model"] || c.identity["version"] != out["version"]) {
		c.identityChanged = true
		c.armedGeneration = 0
	}
	c.identity = map[string]string{"model": out["model"], "version": out["version"]}
	c.identityGeneration = generation
	if c.cfg.ExpectedModel != "" || c.cfg.ExpectedFirmware != "" {
		modelOK := c.cfg.ExpectedModel == "" || out["model"] == c.cfg.ExpectedModel
		fwOK := c.cfg.ExpectedFirmware == "" || out["version"] == c.cfg.ExpectedFirmware
		if modelOK && fwOK {
			c.identityVerifiedGen = generation
			c.identityMismatch = ""
		} else {
			c.identityMismatch = "machine identity or firmware differs from saved profile; inspect using an explicit target and save a new profile"
			c.identityChanged = true
			c.armedGeneration = 0
		}
	}
	c.mu.Unlock()
	return out, nil
}

func (c *Controller) verifyExpectedIdentityOnOpen(ctx context.Context) error {
	identity, err := c.identityQuery(ctx, c.session.snapshot().Generation)
	if err != nil {
		return err
	}
	if (c.cfg.ExpectedModel != "" && identity["model"] != c.cfg.ExpectedModel) ||
		(c.cfg.ExpectedFirmware != "" && identity["version"] != c.cfg.ExpectedFirmware) {
		return errors.New("machine identity or firmware differs from saved profile; inspect using an explicit target and save a new profile")
	}
	return nil
}

func (c *Controller) verifyExpectedIdentity(ctx context.Context) error {
	identity, err := c.Identity(ctx)
	if err != nil {
		return err
	}
	if (c.cfg.ExpectedModel != "" && identity["model"] != c.cfg.ExpectedModel) ||
		(c.cfg.ExpectedFirmware != "" && identity["version"] != c.cfg.ExpectedFirmware) {
		return errors.New("machine identity or firmware differs from saved profile; inspect using an explicit target and save a new profile")
	}
	return nil
}
func (c *Controller) Diagnostic(ctx context.Context) (string, error) {
	snap, err := c.ensureIdleOrAlarmForConsole(ctx)
	if err != nil {
		if errors.Is(err, ErrBusy) && snap.Report != nil && snap.Report.State != "Idle" && snap.Report.State != "Alarm" {
			return "", fmt.Errorf("%w: diagnostic query unavailable while machine is in %s state", ErrBusy, snap.Report.State)
		}
		return "", err
	}
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	var raw string
	err = c.session.transaction(ctx, func(t *transaction) error {
		if err := c.dispatch(ctx, t, queryDiagnostic, ""); err != nil {
			return err
		}
		for {
			f, e := t.next()
			if e != nil {
				return e
			}
			if f.Type == protocol.Diagnostic {
				raw += string(f.Data)
				if len(raw) > 16384 {
					return errors.New("diagnostic response too large")
				}
				if strings.Contains(raw, "}") {
					return nil
				}
			}
		}
	})
	return raw, err
}

func (c *Controller) wireProtocol() string {
	if c.session.isLegacy() {
		return "legacy"
	}
	return "framed"
}
