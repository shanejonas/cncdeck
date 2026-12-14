package simulator

import (
	"hash/fnv"
	"math"
	"strings"
	"time"
)

// FidelityProfile selects the behavioral fidelity level of the simulator.
// The zero value (ProfileFastUnit) keeps fast unit-test behavior unchanged.
type FidelityProfile string

const (
	ProfileFastUnit       FidelityProfile = ""
	ProfileCarveraAir220c FidelityProfile = "carvera-air-2.2.0c"
)

// Smoothieware / Carvera Air halt reason codes reported in the status |H:<code> field.
const (
	HaltNone         = 0
	HaltSoft         = 2
	HaltCoverOpen    = 21
	HaltSpindleAlarm = 41
)

// CarveraAir220cConfigText matches the real Carvera Air 2.2.0c /sd/config.txt.
// Note that real Carvera Air firmware omits soft_endstop.*_max keys.
const CarveraAir220cConfigText = `# Carvera Air 2.2.0c configuration
wifi.password test-secret
soft_endstop.x_min -302
soft_endstop.y_min -212
soft_endstop.z_min -121
spindle.control_smoothing 2.5
alpha_max_rate 3000
acceleration 500
junction_deviation 0.05
stop_on_cover_open true
coordinate.clearance_z -3.0
coordinate.anchor1_x -287.765
coordinate.anchor1_y -202.14
coordinate.anchor_width 15.0
`

// DefaultToolTLOMap returns the realistic per-tool TLO table (mm) for a
// Carvera Air tool rack.
func DefaultToolTLOMap() map[int]float64 {
	return map[int]float64{
		0:       0.0,
		1:       29.812,
		11:      29.800,
		20:      27.756,
		21:      28.057,
		31:      29.100,
		32:      28.650,
		40:      28.400,
		50:      29.500,
		51:      29.520,
		52:      29.540,
		999990:  34.230,
	}
}

// CarveraAir220cFaults returns a faithful Carvera Air 2.2.0c simulator
// configuration. timeScale accelerates simulated durations and physics
// (e.g. 1.0 for real time, 20.0 for fast CI); values <= 0 default to 1.0.
func CarveraAir220cFaults(timeScale float64) Faults {
	if timeScale <= 0 || math.IsNaN(timeScale) || math.IsInf(timeScale, 0) {
		timeScale = 1.0
	}
	return Faults{
		Profile:                ProfileCarveraAir220c,
		TimeScale:              timeScale,
		ConfigText:             CarveraAir220cConfigText,
		Version:                "2.2.0c",
		BlockDiagnoseDuringJob: true,
		HaltRequiresM999:       true,
		SingleClientTCP:        true,
		SpindleRunState:        true,
		ManualToolChange:       true,
		EnableSpindlePhysics:   true,
		AccuratePlayback:       true,
	}
}

// measureToolTLO computes a deterministic tool length offset for the given tool
// with ±0.004 mm probe repeatability jitter across measurement sequences.
func measureToolTLO(tool int, seq uint64, tloMap map[int]float64) float64 {
	base, ok := tloMap[tool]
	if !ok {
		base = 34.230
	}
	h := fnv.New64a()
	var buf [16]byte
	for i := 0; i < 8; i++ {
		buf[i] = byte(tool >> (i * 8))
		buf[8+i] = byte(seq >> (i * 8))
	}
	_, _ = h.Write(buf[:])
	// Map hash deterministically into [-1.0, +1.0] then scale to ±0.004 mm.
	u := float64(h.Sum64()%10001)/5000.0 - 1.0
	jitter := u * 0.004
	return math.Round((base+jitter)*10000.0) / 10000.0
}

func (s *Server) isCarveraAir220cLocked() bool {
	return s.faults.Profile == ProfileCarveraAir220c
}

func (s *Server) useSpindlePhysicsLocked() bool {
	return s.faults.Profile == ProfileCarveraAir220c || s.faults.EnableSpindlePhysics
}

func (s *Server) useAccuratePlaybackLocked() bool {
	return s.faults.Profile == ProfileCarveraAir220c || s.faults.AccuratePlayback
}

func (s *Server) effectiveTimeScaleLocked() float64 {
	if s.faults.TimeScale > 0 && !math.IsNaN(s.faults.TimeScale) && !math.IsInf(s.faults.TimeScale, 0) {
		return s.faults.TimeScale
	}
	return 1.0
}

func (s *Server) scaleDurationLocked(d, minFloor time.Duration) time.Duration {
	if d <= 0 {
		return minFloor
	}
	scaled := time.Duration(float64(d) / s.effectiveTimeScaleLocked())
	if scaled < minFloor {
		return minFloor
	}
	return scaled
}

// isBusyConsoleBlockedLocked reports whether real Carvera Air 2.2.0c firmware
// ignores the console command in the current machine state.
func (s *Server) isBusyConsoleBlockedLocked(cmd string) bool {
	if !s.isCarveraAir220cLocked() {
		return false
	}
	switch s.state {
	case "Run", "Tool", "Pause", "Hold", "Home":
	default:
		return false
	}
	switch {
	case cmd == "diagnose", cmd == "model", cmd == "version", cmd == "progress":
		return true
	case cmd == "ls" || strings.HasPrefix(cmd, "ls "):
		return true
	default:
		return false
	}
}
