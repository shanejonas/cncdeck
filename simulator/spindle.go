package simulator

import (
	"math"
	"time"
)

const (
	spindleMaxPWM          = 0.90
	spindleAmbientTempC    = 28.0
	spindleMaxTempC        = 45.0
	spindleLPFSeconds      = 2.5
	spindlePIStepSeconds   = 0.210
	spindleKVMaxRPM        = 15000.0 // Unloaded RPM per unit PWM (0.90 -> 13,500 RPM)
	spindleMotorTauSec     = 0.95    // Rotor electromechanical acceleration time constant
	spindleCoastTauSec     = 1.15    // Unpowered coast-down time constant
	spindleThermalTauSec   = 45.0    // Spindle housing thermal time constant
	spindleZDriftPerDegC   = 0.0015  // mm of Z thermal growth per °C above 28°C
	spindleESCTripPowerW   = 520.0   // Instantaneous ESC overcurrent trip limit (W)
	spindleDroopRatioLimit = 0.65    // True RPM / target RPM stall threshold under heavy load
)

// spindleModel reproduces the Carvera Air 2.2.0c PWMSpindleControl.cpp BLDC
// control loop: 2.5 s low-pass feedback filter, 210 ms PI loop with 0.90 PWM
// ceiling, spin-up overshoot (~12,869 RPM at 12,000 RPM target), 8-9 s settling
// ring-down, M5 retained targetRPM coast-down, load torque droop, ESC H:41
// overload trip, and spindle thermal growth.
type spindleModel struct {
	targetRPM       float64
	trueRPM         float64
	filteredRPM     float64
	pwm             float64
	integral        float64
	piAccumSec      float64
	driven          bool
	spunUp          bool
	tempC           float64
	zThermalDriftMM float64
	lastStepAt      time.Time
}

func newSpindleModel(initialRPM float64) spindleModel {
	m := spindleModel{
		tempC:      spindleAmbientTempC,
		lastStepAt: time.Now(),
	}
	if initialRPM > 0 {
		m.targetRPM = initialRPM
		m.trueRPM = initialRPM
		m.filteredRPM = initialRPM
		m.driven = true
		m.spunUp = true
		m.pwm = clampFloat(initialRPM/spindleKVMaxRPM, 0.0, spindleMaxPWM)
		m.integral = m.pwm
	}
	return m
}

// CommandStart handles M3/M4 S<rpm>.
func (m *spindleModel) CommandStart(rpm float64, now time.Time) {
	if rpm < 0 {
		rpm = 0
	}
	wasDriven := m.driven
	m.targetRPM = rpm
	if rpm > 0 {
		m.driven = true
		if !wasDriven {
			m.spunUp = false
			m.piAccumSec = spindlePIStepSeconds // trigger immediate PI evaluation on first step
		}
	} else {
		m.driven = false
		m.pwm = 0
		m.integral = 0
		m.spunUp = false
	}
	if !now.IsZero() {
		m.lastStepAt = now
	}
}

// CommandStop handles M5: cuts ESC drive (pwm=0, driven=false) and coasts
// trueRPM down to 0 while intentionally retaining targetRPM in S: status.
func (m *spindleModel) CommandStop(now time.Time) {
	m.driven = false
	m.pwm = 0
	m.integral = 0
	m.piAccumSec = 0
	m.spunUp = false
	if !now.IsZero() {
		m.lastStepAt = now
	}
}

// Reset restores the spindle to cold stopped state (used by PowerCycle).
func (m *spindleModel) Reset(now time.Time) {
	m.targetRPM = 0
	m.trueRPM = 0
	m.filteredRPM = 0
	m.pwm = 0
	m.integral = 0
	m.piAccumSec = 0
	m.driven = false
	m.spunUp = false
	m.tempC = spindleAmbientTempC
	m.zThermalDriftMM = 0
	if !now.IsZero() {
		m.lastStepAt = now
	}
}

// Step advances the BLDC spindle model by dt seconds of simulated time under
// cutting loadPowerW and chipPackingDrag (Watts) with the active spindle
// override percentage. Returns true when an ESC H:41 overload alarm trips.
func (m *spindleModel) Step(dt, loadPowerW, chipPackingDrag, overridePct float64) bool {
	if dt <= 0 || math.IsNaN(dt) || math.IsInf(dt, 0) {
		return false
	}
	if loadPowerW < 0 {
		loadPowerW = 0
	}
	if chipPackingDrag < 0 {
		chipPackingDrag = 0
	}
	if overridePct <= 0 {
		overridePct = 100.0
	}

	// Sub-step at <= 25 ms so LPF, PI loop, and rotor ODE stay numerically accurate
	// even when polled infrequently or accelerated by TimeScale.
	remaining := dt
	for remaining > 1e-9 {
		h := remaining
		if h > 0.025 {
			h = 0.025
		}
		remaining -= h
		if m.stepSub(h, loadPowerW, chipPackingDrag, overridePct) {
			return true
		}
	}
	return false
}

func (m *spindleModel) stepSub(dt, loadPowerW, chipPackingDrag, overridePct float64) bool {
	totalLoadW := loadPowerW + chipPackingDrag
	cmdRPM := 0.0
	if m.driven {
		cmdRPM = m.targetRPM * (overridePct / 100.0)
	}

	if m.driven && cmdRPM > 0 {
		// Step PI loop every 210 ms simulated time using the 2.5 s low-pass
		// filtered RPM feedback + speed feedforward, matching Carvera Air PWMSpindleControl.cpp.
		m.piAccumSec += dt
		for m.piAccumSec >= spindlePIStepSeconds {
			m.piAccumSec -= spindlePIStepSeconds
			ff := cmdRPM / spindleKVMaxRPM
			errNorm := (cmdRPM - m.filteredRPM) / spindleKVMaxRPM
			const (
				kp = 0.45
				ki = 0.08
			)
			rawOut := ff + kp*errNorm + m.integral
			// Conditional integration prevents excessive windup while saturated at 0.90.
			if (rawOut < spindleMaxPWM || errNorm < 0) && (rawOut > 0.0 || errNorm > 0) {
				m.integral = clampFloat(m.integral+ki*errNorm*spindlePIStepSeconds, -0.25, 0.35)
			}
			m.pwm = clampFloat(ff+kp*errNorm+m.integral, 0.0, spindleMaxPWM)
		}

		// Equilibrium rotor RPM under current PWM and load torque droop.
		// At 12,000 RPM no-load, PWM settles near 0.727. Cutting torque + chip
		// packing drags rotor equilibrium down proportionally to totalLoadW.
		droopRPM := totalLoadW * 9.5
		eqRPM := m.pwm*spindleKVMaxRPM - droopRPM
		if eqRPM < 0 {
			eqRPM = 0
		}
		alphaMotor := clampFloat(dt/spindleMotorTauSec, 0.0, 1.0)
		m.trueRPM += (eqRPM - m.trueRPM) * alphaMotor
		if m.trueRPM >= 0.85*cmdRPM {
			m.spunUp = true
		}
	} else {
		// M5 coast-down: PWM is zero while targetRPM remains latched.
		m.pwm = 0
		m.integral = 0
		m.piAccumSec = 0
		m.spunUp = false
		decay := math.Exp(-dt / spindleCoastTauSec)
		m.trueRPM *= decay
		if m.trueRPM < 5.0 {
			m.trueRPM = 0
		}
	}

	// 2.5 s first-order LPF on reported RPM (spindle.control_smoothing 2.5).
	alphaLPF := clampFloat(dt/spindleLPFSeconds, 0.0, 1.0)
	m.filteredRPM += (m.trueRPM - m.filteredRPM) * alphaLPF
	if !m.driven && m.trueRPM == 0 && m.filteredRPM < 1.0 {
		m.filteredRPM = 0
	}

	// Spindle thermal model: 28°C ambient warming up to 45°C under sustained load.
	rpmHeat := 4.0 * clampFloat(m.trueRPM/15000.0, 0.0, 1.0)
	loadHeat := 13.0 * clampFloat(totalLoadW/400.0, 0.0, 1.0)
	eqTemp := clampFloat(spindleAmbientTempC+rpmHeat+loadHeat, spindleAmbientTempC, spindleMaxTempC)
	alphaTemp := clampFloat(dt/spindleThermalTauSec, 0.0, 1.0)
	m.tempC = clampFloat(m.tempC+(eqTemp-m.tempC)*alphaTemp, spindleAmbientTempC, spindleMaxTempC)
	m.zThermalDriftMM = spindleZDriftPerDegC * math.Max(0.0, m.tempC-spindleAmbientTempC)

	// ESC H:41 overload protection: trip on instantaneous power > 520 W or
	// severe rotor stall (< 65% target RPM) under heavy cutting load while driven.
	if m.driven && cmdRPM > 0 {
		if totalLoadW > spindleESCTripPowerW {
			return true
		}
		if m.spunUp && totalLoadW >= 200.0 && m.trueRPM < spindleDroopRatioLimit*cmdRPM {
			return true
		}
	}
	return false
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// advanceSpindleIdleLocked steps the spindle model forward by elapsed wall time
// (scaled by TimeScale) when spindle physics is active and no playback/replay
// loop is currently driving it.
func (s *Server) advanceSpindleIdleLocked(now time.Time) {
	if !s.useSpindlePhysicsLocked() || s.playing || s.replayActive {
		return
	}
	if s.spindle.lastStepAt.IsZero() {
		s.spindle.lastStepAt = now
		return
	}
	wallDt := now.Sub(s.spindle.lastStepAt).Seconds()
	if wallDt <= 0 {
		return
	}
	s.spindle.lastStepAt = now
	simDt := wallDt * s.effectiveTimeScaleLocked()
	// Cap a single catch-up step to 30 simulated seconds to avoid huge stalls.
	if simDt > 30.0 {
		simDt = 30.0
	}
	s.spindle.Step(simDt, 0, 0, float64(s.spindleOverride))
	s.spindleRPM = s.spindle.filteredRPM
}
