package simulator

import (
	"math"
	"time"
)

// VirtualWorkpiece describes a workspace-synced physical stock piece and vise
// geometry for realistic G38.2/G38.3 probing simulation, including multiple
// bores and pockets, saw-cut slope and ripple, workpiece XY skew, and vise step Z.
type VirtualWorkpiece struct {
	BallRadius     float64       `json:"ball_radius_mm"`
	Box            *ProbeBox     `json:"box,omitempty"`
	SawCutSlopeX   float64       `json:"saw_cut_slope_x,omitempty"`
	SawCutSlopeY   float64       `json:"saw_cut_slope_y,omitempty"`
	SawCutRippleMM float64       `json:"saw_cut_ripple_mm,omitempty"`
	SkewDeg        float64       `json:"skew_deg,omitempty"`
	ViseStepZ      *float64      `json:"vise_step_z,omitempty"`
	Bores          []ProbeBore   `json:"bores,omitempty"`
	Pockets        []ProbePocket `json:"pockets,omitempty"`
}

func cloneVirtualWorkpiece(wp *VirtualWorkpiece) *VirtualWorkpiece {
	if wp == nil {
		return nil
	}
	cp := *wp
	if wp.Box != nil {
		b := *wp.Box
		cp.Box = &b
	}
	if wp.ViseStepZ != nil {
		z := *wp.ViseStepZ
		cp.ViseStepZ = &z
	}
	if len(wp.Bores) > 0 {
		cp.Bores = make([]ProbeBore, len(wp.Bores))
		for i, bore := range wp.Bores {
			if bore.BottomZ != nil {
				bz := *bore.BottomZ
				bore.BottomZ = &bz
			}
			cp.Bores[i] = bore
		}
	}
	if len(wp.Pockets) > 0 {
		cp.Pockets = append([]ProbePocket(nil), wp.Pockets...)
	}
	return &cp
}

// SetVirtualWorkpiece configures the simulator's workspace-synced physical
// workpiece for G38.2/G38.3 probing and virtual camera rendering.
func (s *Server) SetVirtualWorkpiece(wp *VirtualWorkpiece) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.virtualWorkpiece = cloneVirtualWorkpiece(wp)
}

// ChaosState is a JSON-serializable snapshot of the simulator's fidelity
// profile, active faults, spindle physics, halt state, and virtual workpiece.
type ChaosState struct {
	Profile         FidelityProfile   `json:"profile"`
	TimeScale       float64           `json:"time_scale"`
	State           string            `json:"state"`
	HaltCode        int               `json:"halt_code"`
	CoverOpen       bool              `json:"cover_open"`
	EmergencyStop   bool              `json:"emergency_stop"`
	WiFiDropped     bool              `json:"wifi_dropped"`
	WiFiDownUntil   *time.Time        `json:"wifi_down_until,omitempty"`
	TLOShiftMM      float64           `json:"tlo_shift_mm"`
	BoggingActive   bool              `json:"bogging_active"`
	ChatterActive   bool              `json:"chatter_active"`
	ChatterHz       float64           `json:"chatter_hz,omitempty"`
	ReplayActive    bool              `json:"replay_active"`
	SpindleTarget   float64           `json:"spindle_target_rpm"`
	SpindleTrueRPM  float64           `json:"spindle_true_rpm"`
	SpindleFiltered float64           `json:"spindle_filtered_rpm"`
	SpindlePWM      float64           `json:"spindle_pwm"`
	SpindleTempC    float64           `json:"spindle_temp_c"`
	ZThermalDriftMM float64           `json:"z_thermal_drift_mm"`
	SpindleDriven   bool              `json:"spindle_driven"`
	Workpiece       *VirtualWorkpiece `json:"workpiece,omitempty"`
}

// ChaosSnapshot returns the live fault-injection and digital-twin physics state.
func (s *Server) ChaosSnapshot() ChaosState {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advanceSpindleIdleLocked(now)

	wifiDropped := !s.wifiDownUntil.IsZero() && now.Before(s.wifiDownUntil)
	var wifiUntil *time.Time
	if wifiDropped {
		t := s.wifiDownUntil.UTC()
		wifiUntil = &t
	}
	boggingActive := !s.boggingUntil.IsZero() && now.Before(s.boggingUntil)
	chatterActive := s.chatterHz > 0 && !s.chatterUntil.IsZero() && now.Before(s.chatterUntil)

	trueRPM := s.spindle.trueRPM
	filteredRPM := s.spindle.filteredRPM
	targetRPM := s.spindle.targetRPM
	driven := s.spindle.driven
	if !s.useSpindlePhysicsLocked() && !s.replayActive {
		trueRPM = s.spindleRPM
		filteredRPM = s.spindleRPM
		targetRPM = 10000
		driven = s.spindleRPM > 0
	}

	return ChaosState{
		Profile:         s.faults.Profile,
		TimeScale:       s.effectiveTimeScaleLocked(),
		State:           s.state,
		HaltCode:        s.haltReason,
		CoverOpen:       s.faults.OpenCover,
		EmergencyStop:   s.faults.EmergencyStop,
		WiFiDropped:     wifiDropped,
		WiFiDownUntil:   wifiUntil,
		TLOShiftMM:      s.tloShiftMM,
		BoggingActive:   boggingActive,
		ChatterActive:   chatterActive,
		ChatterHz:       s.chatterHz,
		ReplayActive:    s.replayActive,
		SpindleTarget:   targetRPM,
		SpindleTrueRPM:  trueRPM,
		SpindleFiltered: filteredRPM,
		SpindlePWM:      s.spindle.pwm,
		SpindleTempC:    s.spindle.tempC,
		ZThermalDriftMM: s.spindle.zThermalDriftMM,
		SpindleDriven:   driven,
		Workpiece:       cloneVirtualWorkpiece(s.virtualWorkpiece),
	}
}

// DropWiFi disconnects all active TCP clients and rejects new TCP connections
// for the given duration to simulate a Carvera Air Wi-Fi AP dropout.
func (s *Server) DropWiFi(duration time.Duration) {
	s.mu.Lock()
	if duration > 0 {
		s.wifiDownUntil = time.Now().Add(duration)
	} else {
		s.wifiDownUntil = time.Time{}
	}
	conns := make([]netConnCloser, 0, len(s.clients))
	for c := range s.clients {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

type netConnCloser interface {
	Close() error
}

// tripHaltLocked transitions the machine into Alarm with the specified halt code.
func (s *Server) tripHaltLocked(code int) {
	if code <= 0 {
		code = HaltSoft
	}
	s.state = "Alarm"
	s.haltReason = code
	s.playing = false
	s.measuringTool = false
	s.currentFeed = 0
	s.currentPowerW = 0
	s.jobEpoch++
	if s.useSpindlePhysicsLocked() {
		s.spindle.CommandStop(time.Now())
		s.spindleRPM = 0
		s.spindle.trueRPM = 0
		s.spindle.filteredRPM = 0
	} else {
		s.spindleRPM = 0
	}
}

// InjectHalt immediately puts the simulator into Alarm with the specified
// Smoothieware halt reason code (for example HaltSpindleAlarm = 41).
func (s *Server) InjectHalt(code int) {
	s.mu.Lock()
	s.tripHaltLocked(code)
	s.mu.Unlock()
}

// PowerCycle simulates physically power-cycling the Carvera Air controller:
// clears latched H:41 / alarm states, marks axes unhomed, resets spindle
// thermal/PI state, and drops active TCP connections.
func (s *Server) PowerCycle() {
	s.mu.Lock()
	s.state = "Idle"
	s.haltReason = HaltNone
	s.homed = false
	s.playing = false
	s.measuringTool = false
	s.currentFeed = 0
	s.commandedFeed = 0
	s.currentPowerW = 0
	s.progress = 0
	s.currentLine = 0
	s.spindleRPM = 0
	s.spindle.Reset(time.Now())
	s.faults.EmergencyStop = false
	s.jobEpoch++
	conns := make([]netConnCloser, 0, len(s.clients))
	for c := range s.clients {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// InjectTLOShift injects a tool-length offset error (mm) that is applied to the
// next M490.2 or M491 measurement (passing 0 clears any pending shift).
func (s *Server) InjectTLOShift(deltaMM float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tloShiftMM = deltaMM
}

// InjectBogging activates the 1.15 s acoustic spindle-bogging signature for duration
// (passing <= 0 clears it immediately).
func (s *Server) InjectBogging(duration time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if duration <= 0 {
		s.boggingUntil = time.Time{}
		return
	}
	s.boggingUntil = time.Now().Add(duration)
}

// InjectChatter activates a strong non-harmonic chatter resonance at freqHz for
// duration (passing freqHz <= 0 or duration <= 0 clears it immediately).
func (s *Server) InjectChatter(freqHz float64, duration time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if freqHz <= 0 || duration <= 0 {
		s.chatterHz = 0
		s.chatterUntil = time.Time{}
		return
	}
	s.chatterHz = freqHz
	s.chatterUntil = time.Now().Add(duration)
}

// SetCoverOpen sets the enclosure cover interlock state. In ProfileCarveraAir220c,
// opening the cover while the machine is running trips HaltCoverOpen (H:21).
func (s *Server) SetCoverOpen(open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults.OpenCover = open
	if open && s.isCarveraAir220cLocked() && s.state == "Run" {
		s.tripHaltLocked(HaltCoverOpen)
	}
}

// SetEmergencyStop sets the physical E-stop interlock state. Activating E-stop
// immediately halts the machine in Alarm state.
func (s *Server) SetEmergencyStop(active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults.EmergencyStop = active
	if active {
		s.tripHaltLocked(HaltSoft)
	}
}

// SetTimeScale updates the simulator's physics and delay acceleration factor
// (values <= 0 default to 1.0).
func (s *Server) SetTimeScale(scale float64) {
	if scale <= 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		scale = 1.0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults.TimeScale = scale
}

// SetProfile switches the simulator's fidelity profile at runtime.
func (s *Server) SetProfile(profile FidelityProfile) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults.Profile = profile
	if profile == ProfileCarveraAir220c {
		s.faults.BlockDiagnoseDuringJob = true
		s.faults.HaltRequiresM999 = true
		s.faults.SingleClientTCP = true
		s.faults.SpindleRunState = true
		s.faults.ManualToolChange = true
		s.faults.EnableSpindlePhysics = true
		s.faults.AccuratePlayback = true
		if s.faults.ConfigText == "" {
			s.files["/sd/config.txt"] = []byte(CarveraAir220cConfigText)
		}
		if s.faults.Version == "" {
			s.faults.Version = "2.2.0c"
		}
		if s.spindle.tempC < spindleAmbientTempC {
			s.spindle.tempC = spindleAmbientTempC
		}
		s.spindle.lastStepAt = time.Now()
	}
}
