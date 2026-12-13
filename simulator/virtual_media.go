package simulator

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math"
	"strconv"
	"sync"
	"time"
)

const synthAudioSampleRate = 16000

// SynthAudioConfig tunes the amplitude levels of the synthetic 16 kHz mono
// shop audio generator.
type SynthAudioConfig struct {
	SampleRate   int
	AmbientFloor float64
	VacuumLevel  float64
	SpindleLevel float64
	CuttingLevel float64
	ChatterLevel float64
}

// DefaultSynthAudioConfig returns calibrated default audio synthesis levels
// matching the Carvera Air microphone capture profile at 16 kHz mono.
func DefaultSynthAudioConfig() SynthAudioConfig {
	return SynthAudioConfig{
		SampleRate:   synthAudioSampleRate,
		AmbientFloor: 0.002,
		VacuumLevel:  0.07,
		SpindleLevel: 0.16,
		CuttingLevel: 0.14,
		ChatterLevel: 0.34,
	}
}

// SetSynthAudioConfig overrides the simulator's synthetic audio synthesis levels.
func (s *Server) SetSynthAudioConfig(cfg SynthAudioConfig) {
	if cfg.SampleRate <= 0 {
		cfg.SampleRate = synthAudioSampleRate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audioCfg = cfg
}

type synthAudioState struct {
	phaseSpindle float64
	phaseTooth1  float64
	phaseTooth2  float64
	phaseTooth3  float64
	phaseVac1    float64
	phaseVac2    float64
	phaseChatter float64
	boggingSec   float64
	rngState     uint64
}

func (st *synthAudioState) nextNoise() float64 {
	if st.rngState == 0 {
		st.rngState = 0x9e3779b97f4a7c15
	}
	x := st.rngState
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	st.rngState = x
	// Uniform [-1, 1]
	return float64(int64(x>>11))/float64(1<<52) - 1.0
}

// SynthAudioFrame synthesizes numSamples of 16 kHz mono signed 16-bit PCM
// reflecting the live pre-LPF spindle rotor speed, tooth-passing harmonics,
// cutting load hiss, vacuum motor whine, and any injected bogging or chatter.
func (s *Server) SynthAudioFrame(numSamples int) []int16 {
	if numSamples <= 0 {
		return nil
	}
	now := time.Now()

	s.mu.Lock()
	s.advanceSpindleIdleLocked(now)
	cfg := s.audioCfg
	if cfg.SampleRate <= 0 {
		cfg = DefaultSynthAudioConfig()
	}
	trueRPM := s.spindle.trueRPM
	driven := s.spindle.driven
	if !s.useSpindlePhysicsLocked() && !s.replayActive {
		trueRPM = s.spindleRPM
		driven = s.spindleRPM > 0
	}
	flutes := s.currentFlutes
	if flutes < 1 {
		flutes = 2
	}
	powerW := s.currentPowerW
	extOn := s.extOn
	boggingActive := !s.boggingUntil.IsZero() && now.Before(s.boggingUntil)
	chatterActive := s.chatterHz > 0 && !s.chatterUntil.IsZero() && now.Before(s.chatterUntil)
	chatterHz := s.chatterHz
	st := s.audioState
	s.mu.Unlock()

	sr := float64(cfg.SampleRate)
	dt := 1.0 / sr
	twoPi := 2.0 * math.Pi
	out := make([]int16, numSamples)

	loadNorm := clampFloat(powerW/350.0, 0.0, 1.5)
	cutting := powerW > 5.0 || (driven && trueRPM > 1000)

	for i := 0; i < numSamples; i++ {
		noise := st.nextNoise()
		sample := cfg.AmbientFloor * noise

		// Stationary vacuum broadband + 310 Hz / 620 Hz motor whine when EXT is on.
		if extOn {
			st.phaseVac1 += twoPi * 310.0 * dt
			st.phaseVac2 += twoPi * 620.0 * dt
			if st.phaseVac1 >= twoPi {
				st.phaseVac1 -= twoPi
			}
			if st.phaseVac2 >= twoPi {
				st.phaseVac2 -= twoPi
			}
			sample += cfg.VacuumLevel * (0.45*noise + 0.38*math.Sin(st.phaseVac1) + 0.17*math.Sin(st.phaseVac2))
		}

		// Live pre-LPF spindle fundamental + tooth-passing harmonics.
		if trueRPM > 60.0 {
			fSpindle := trueRPM / 60.0
			ampBoost := 1.0
			if boggingActive {
				// Exact 1.15 s limit-cycle bogging swing (0.86..1.17 * f_spindle)
				// matching real incident ef2d4631.
				st.boggingSec += dt
				swing := 1.015 - 0.155*math.Sin(twoPi*st.boggingSec/1.15)
				fSpindle *= swing
				ampBoost = 1.45
			}

			st.phaseSpindle += twoPi * fSpindle * dt
			if st.phaseSpindle >= twoPi {
				st.phaseSpindle -= twoPi
			}
			spindleSig := math.Sin(st.phaseSpindle)

			// Tooth-passing harmonics (1x, 2x, 3x) when actively cutting / driven.
			toothSig := 0.0
			if cutting {
				fTooth := fSpindle * float64(flutes)
				st.phaseTooth1 += twoPi * fTooth * dt
				st.phaseTooth2 += twoPi * (2.0 * fTooth) * dt
				st.phaseTooth3 += twoPi * (3.0 * fTooth) * dt
				if st.phaseTooth1 >= twoPi {
					st.phaseTooth1 -= twoPi
				}
				if st.phaseTooth2 >= twoPi {
					st.phaseTooth2 -= twoPi
				}
				if st.phaseTooth3 >= twoPi {
					st.phaseTooth3 -= twoPi
				}
				toothScale := 0.25 + 0.75*loadNorm
				toothSig = toothScale * (0.55*math.Sin(st.phaseTooth1) + 0.28*math.Sin(st.phaseTooth2) + 0.14*math.Sin(st.phaseTooth3))
			}

			sample += cfg.SpindleLevel * ampBoost * (0.75*spindleSig + 0.55*toothSig)

			// Load-proportional broadband cutting hiss.
			if loadNorm > 0.02 {
				sample += cfg.CuttingLevel * loadNorm * noise
			}
		}

		// Injected non-harmonic chatter resonance.
		if chatterActive {
			st.phaseChatter += twoPi * chatterHz * dt
			if st.phaseChatter >= twoPi {
				st.phaseChatter -= twoPi
			}
			sample += cfg.ChatterLevel * math.Sin(st.phaseChatter)
		}

		clamped := clampFloat(sample, -1.0, 1.0)
		out[i] = int16(math.Round(clamped * 32767.0))
	}

	s.mu.Lock()
	s.audioState = st
	s.mu.Unlock()
	return out
}

type simAudioStream struct {
	s       *Server
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	buf     []byte
	closed  bool
	nextHop time.Time
}

// NewAudioStream returns an io.ReadCloser streaming real-time 16 kHz mono
// signed 16-bit little-endian (s16le) PCM frames compatible with audio capture
// consumers. When a recording replay with attached audio is active, it streams
// the recorded PCM in sync; otherwise it streams live SynthAudioFrame audio.
func (s *Server) NewAudioStream(ctx context.Context) io.ReadCloser {
	if ctx == nil {
		ctx = context.Background()
	}
	streamCtx, cancel := context.WithCancel(ctx)
	return &simAudioStream{
		s:      s,
		ctx:    streamCtx,
		cancel: cancel,
	}
}

func (a *simAudioStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.closed {
		return 0, io.EOF
	}
	if len(a.buf) == 0 {
		// Pace reads at 64 ms per 1024-sample hop so callers receive real-time cadence
		// without spinning CPU, while still delivering the very first hop immediately.
		now := time.Now()
		if !a.nextHop.IsZero() && now.Before(a.nextHop) {
			wait := time.Until(a.nextHop)
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-a.ctx.Done():
				timer.Stop()
				a.closed = true
				return 0, io.EOF
			case <-a.s.closed:
				timer.Stop()
				a.closed = true
				return 0, io.EOF
			}
		} else {
			select {
			case <-a.ctx.Done():
				a.closed = true
				return 0, io.EOF
			case <-a.s.closed:
				a.closed = true
				return 0, io.EOF
			default:
			}
		}
		const hopSamples = 1024
		samples := a.s.nextReplayAudioChunk(hopSamples)
		if samples == nil {
			samples = a.s.SynthAudioFrame(hopSamples)
		}
		raw := make([]byte, len(samples)*2)
		for i, v := range samples {
			binary.LittleEndian.PutUint16(raw[i*2:i*2+2], uint16(v))
		}
		a.buf = raw
		a.nextHop = time.Now().Add(64 * time.Millisecond)
	}

	n := copy(p, a.buf)
	a.buf = a.buf[n:]
	return n, nil
}

func (a *simAudioStream) Close() error {
	a.mu.Lock()
	a.closed = true
	a.buf = nil
	a.mu.Unlock()
	a.cancel()
	return nil
}

// RenderCameraJPEG renders a 640x360 dark-theme shop telemetry and work-envelope
// visualization of the live simulator state as a JPEG byte slice using only the
// Go standard library.
func (s *Server) RenderCameraJPEG() ([]byte, error) {
	const (
		width  = 640
		height = 360
	)
	now := time.Now()
	s.mu.Lock()
	s.advanceSpindleIdleLocked(now)
	state := s.state
	haltCode := s.haltReason
	pos := s.position
	progress := s.progress
	curLine := s.currentLine
	totalLines := s.totalLines
	rpm := s.spindleRPM
	targetRPM := s.spindle.targetRPM
	pwm := s.spindle.pwm
	tempC := s.spindle.tempC
	if !s.useSpindlePhysicsLocked() && !s.replayActive {
		targetRPM = 10000
		if rpm > 0 {
			pwm = clampFloat(rpm/spindleKVMaxRPM, 0, spindleMaxPWM)
		}
		tempC = spindleAmbientTempC
	}
	tool := 1
	if s.faults.ToolNumber != nil {
		tool = *s.faults.ToolNumber
	}
	var wpBox *ProbeBox
	if s.virtualWorkpiece != nil && s.virtualWorkpiece.Box != nil {
		cp := *s.virtualWorkpiece.Box
		wpBox = &cp
	} else if s.dynamicProbeBox != nil {
		cp := *s.dynamicProbeBox
		wpBox = &cp
	}
	s.mu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	bg := color.RGBA{18, 22, 28, 255}
	panel := color.RGBA{26, 32, 42, 255}
	border := color.RGBA{56, 68, 86, 255}
	gridCol := color.RGBA{38, 46, 58, 255}
	textCol := color.RGBA{230, 236, 244, 255}
	mutedCol := color.RGBA{148, 163, 184, 255}
	accentBlue := color.RGBA{56, 189, 248, 255}
	accentGreen := color.RGBA{52, 211, 153, 255}
	accentAmber := color.RGBA{251, 191, 36, 255}
	accentRed := color.RGBA{248, 113, 113, 255}

	fillRect(img, 0, 0, width, height, bg)

	// Top header bar.
	fillRect(img, 0, 0, width, 42, panel)
	drawHLine(img, 0, width, 42, border)
	drawText(img, 14, 14, "CARVERA AIR DIGITAL TWIN", 2, textCol)

	// State badge.
	badgeCol := accentGreen
	badgeLabel := state
	switch state {
	case "Run", "Home":
		badgeCol = accentBlue
	case "Tool", "Pause", "Hold":
		badgeCol = accentAmber
	case "Alarm":
		badgeCol = accentRed
		if haltCode > 0 {
			badgeLabel = "ALARM H:" + strconv.Itoa(haltCode)
		}
	}
	badgeW := len(badgeLabel)*12 + 20
	if badgeW < 84 {
		badgeW = 84
	}
	fillRect(img, width-badgeW-14, 8, badgeW, 26, badgeCol)
	drawText(img, width-badgeW-4, 14, badgeLabel, 2, color.RGBA{14, 18, 24, 255})

	// Left panel: XY work envelope (-302..0, -212..0).
	const (
		envX = 16
		envY = 56
		envW = 360
		envH = 252
	)
	fillRect(img, envX, envY, envW, envH, panel)
	strokeRect(img, envX, envY, envW, envH, border)

	// Envelope gridlines.
	for i := 1; i < 6; i++ {
		gx := envX + i*envW/6
		drawVLine(img, gx, envY+1, envY+envH-1, gridCol)
	}
	for i := 1; i < 4; i++ {
		gy := envY + i*envH/4
		drawHLine(img, envX+1, envX+envW-1, gy, gridCol)
	}

	mapXY := func(mx, my float64) (int, int) {
		nx := clampFloat((mx+302.0)/302.0, 0.0, 1.0)
		ny := clampFloat(1.0-(my+212.0)/212.0, 0.0, 1.0)
		return envX + int(nx*float64(envW-1)), envY + int(ny*float64(envH-1))
	}

	// Optional virtual workpiece box outline.
	if wpBox != nil {
		x0, y1 := mapXY(wpBox.Min[0], wpBox.Min[1])
		x1, y0 := mapXY(wpBox.Max[0], wpBox.Max[1])
		if x1 > x0 && y1 > y0 {
			fillRect(img, x0, y0, x1-x0, y1-y0, color.RGBA{45, 72, 104, 255})
			strokeRect(img, x0, y0, x1-x0, y1-y0, accentBlue)
		}
	}

	// Tool crosshair at current MPos.
	cx, cy := mapXY(pos[0], pos[1])
	drawHLine(img, envX+1, envX+envW-1, cy, color.RGBA{70, 140, 190, 255})
	drawVLine(img, cx, envY+1, envY+envH-1, color.RGBA{70, 140, 190, 255})
	fillRect(img, cx-4, cy-4, 9, 9, accentAmber)
	strokeRect(img, cx-6, cy-6, 13, 13, textCol)

	drawText(img, envX+8, envY+8, "XY WORK ENVELOPE", 1, mutedCol)

	// Right panel: telemetry gauges.
	const (
		hudX = 392
		hudY = 56
		hudW = 232
		hudH = 252
	)
	fillRect(img, hudX, hudY, hudW, hudH, panel)
	strokeRect(img, hudX, hudY, hudW, hudH, border)

	drawText(img, hudX+12, hudY+14, "TOOL T"+strconv.Itoa(tool), 2, textCol)
	drawText(img, hudX+12, hudY+40, "X "+formatFixed1(pos[0])+" Y "+formatFixed1(pos[1]), 1, mutedCol)
	drawText(img, hudX+12, hudY+54, "Z "+formatFixed1(pos[2])+" TEMP "+formatFixed1(tempC)+"C", 1, mutedCol)

	// RPM bar.
	drawText(img, hudX+12, hudY+80, "RPM "+strconv.Itoa(int(math.Round(rpm)))+" / "+strconv.Itoa(int(math.Round(targetRPM))), 1, textCol)
	drawBar(img, hudX+12, hudY+94, hudW-24, 16, clampFloat(rpm/15000.0, 0, 1), accentBlue, border)

	// PWM bar (Carvera Air max 0.90).
	pwmPct := int(math.Round(pwm * 100.0))
	drawText(img, hudX+12, hudY+124, "PWM "+strconv.Itoa(pwmPct)+" PCT", 1, textCol)
	pwmCol := accentGreen
	if pwm >= 0.85 {
		pwmCol = accentRed
	} else if pwm >= 0.75 {
		pwmCol = accentAmber
	}
	drawBar(img, hudX+12, hudY+138, hudW-24, 16, clampFloat(pwm/spindleMaxPWM, 0, 1), pwmCol, border)

	// Line counter.
	lineText := "LINE " + strconv.Itoa(curLine)
	if totalLines > 0 {
		lineText += " / " + strconv.Itoa(totalLines)
	}
	drawText(img, hudX+12, hudY+174, lineText, 1, textCol)
	drawText(img, hudX+12, hudY+194, "PROG "+strconv.Itoa(progress)+" PCT", 1, mutedCol)

	// Bottom progress bar.
	drawBar(img, 16, 322, width-32, 22, clampFloat(float64(progress)/100.0, 0, 1), accentGreen, border)
	drawText(img, 24, 329, "PROGRESS "+strconv.Itoa(progress)+" PCT", 1, textCol)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 82}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func formatFixed1(v float64) string {
	return strconv.FormatFloat(v, 'f', 1, 64)
}

func fillRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	b := img.Bounds()
	x0, y0 := max(x, b.Min.X), max(y, b.Min.Y)
	x1, y1 := min(x+w, b.Max.X), min(y+h, b.Max.Y)
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			img.SetRGBA(px, py, c)
		}
	}
}

func drawHLine(img *image.RGBA, x0, x1, y int, c color.RGBA) {
	b := img.Bounds()
	if y < b.Min.Y || y >= b.Max.Y {
		return
	}
	for px := max(x0, b.Min.X); px < min(x1, b.Max.X); px++ {
		img.SetRGBA(px, y, c)
	}
}

func drawVLine(img *image.RGBA, x, y0, y1 int, c color.RGBA) {
	b := img.Bounds()
	if x < b.Min.X || x >= b.Max.X {
		return
	}
	for py := max(y0, b.Min.Y); py < min(y1, b.Max.Y); py++ {
		img.SetRGBA(x, py, c)
	}
}

func strokeRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	drawHLine(img, x, x+w, y, c)
	drawHLine(img, x, x+w, y+h-1, c)
	drawVLine(img, x, y, y+h, c)
	drawVLine(img, x+w-1, y, y+h, c)
}

func drawBar(img *image.RGBA, x, y, w, h int, frac float64, fill, border color.RGBA) {
	fillRect(img, x, y, w, h, color.RGBA{14, 18, 24, 255})
	fw := int(math.Round(float64(w-2) * clampFloat(frac, 0, 1)))
	if fw > 0 {
		fillRect(img, x+1, y+1, fw, h-2, fill)
	}
	strokeRect(img, x, y, w, h, border)
}

// Compact 5x7 pixel font for crisp HUD labels without external font dependencies.
var font5x7 = map[rune][7]uint8{
	' ': {0, 0, 0, 0, 0, 0, 0},
	'-': {0, 0, 0, 0x1f, 0, 0, 0},
	'.': {0, 0, 0, 0, 0, 0x0c, 0x0c},
	':': {0, 0x0c, 0x0c, 0, 0x0c, 0x0c, 0},
	'/': {0x01, 0x02, 0x04, 0x08, 0x10, 0, 0},
	'0': {0x0e, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0e},
	'1': {0x04, 0x0c, 0x04, 0x04, 0x04, 0x04, 0x0e},
	'2': {0x0e, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1f},
	'3': {0x1e, 0x01, 0x01, 0x0e, 0x01, 0x01, 0x1e},
	'4': {0x02, 0x06, 0x0a, 0x12, 0x1f, 0x02, 0x02},
	'5': {0x1f, 0x10, 0x1e, 0x01, 0x01, 0x11, 0x0e},
	'6': {0x06, 0x08, 0x10, 0x1e, 0x11, 0x11, 0x0e},
	'7': {0x1f, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0e, 0x11, 0x11, 0x0e, 0x11, 0x11, 0x0e},
	'9': {0x0e, 0x11, 0x11, 0x0f, 0x01, 0x02, 0x0c},
	'A': {0x0e, 0x11, 0x11, 0x1f, 0x11, 0x11, 0x11},
	'B': {0x1e, 0x11, 0x11, 0x1e, 0x11, 0x11, 0x1e},
	'C': {0x0e, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0e},
	'D': {0x1c, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1c},
	'E': {0x1f, 0x10, 0x10, 0x1e, 0x10, 0x10, 0x1f},
	'F': {0x1f, 0x10, 0x10, 0x1e, 0x10, 0x10, 0x10},
	'G': {0x0e, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0f},
	'H': {0x11, 0x11, 0x11, 0x1f, 0x11, 0x11, 0x11},
	'I': {0x0e, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0e},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1f},
	'M': {0x11, 0x1b, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O': {0x0e, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0e},
	'P': {0x1e, 0x11, 0x11, 0x1e, 0x10, 0x10, 0x10},
	'R': {0x1e, 0x11, 0x11, 0x1e, 0x14, 0x12, 0x11},
	'S': {0x0f, 0x10, 0x10, 0x0e, 0x01, 0x01, 0x1e},
	'T': {0x1f, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0e},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0a, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1b, 0x11},
	'X': {0x11, 0x11, 0x0a, 0x04, 0x0a, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0a, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1f, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1f},
}

func drawText(img *image.RGBA, x, y int, s string, scale int, c color.RGBA) {
	if scale < 1 {
		scale = 1
	}
	curX := x
	for _, r := range s {
		if r >= 'a' && r <= 'z' {
			r = r - 'a' + 'A'
		}
		glyph, ok := font5x7[r]
		if !ok {
			curX += 6 * scale
			continue
		}
		for row := 0; row < 7; row++ {
			bits := glyph[row]
			for col := 0; col < 5; col++ {
				if bits&(1<<(4-col)) != 0 {
					fillRect(img, curX+col*scale, y+row*scale, scale, scale, c)
				}
			}
		}
		curX += 6 * scale
	}
}
