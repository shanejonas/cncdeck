package simulator

import (
	"encoding/binary"
	"errors"
	"math"
	"time"
)

// ReplaySample mirrors CNCdeck's TelemetrySample JSON schema so saved
// FlightRecording artifacts can be replayed directly through live TCP status frames.
type ReplaySample struct {
	At                 time.Time  `json:"at"`
	State              string     `json:"state"`
	Machine            [3]float64 `json:"machine_mm"`
	Work               [3]float64 `json:"work_mm"`
	FeedMMMin          float64    `json:"feed_mm_min"`
	FeedOverridePct    float64    `json:"feed_override_pct"`
	SpindleRPM         float64    `json:"spindle_rpm"`
	TargetRPM          float64    `json:"target_rpm"`
	SpindleOverridePct float64    `json:"spindle_override_pct"`
	SpindleTempC       *float64   `json:"spindle_temp_c,omitempty"`
	SpindlePWM         *float64   `json:"spindle_pwm,omitempty"`
	EXTOn              *bool      `json:"ext_on,omitempty"`
	LineNumber         int        `json:"line_number,omitempty"`
	ProgressPct        float64    `json:"progress_pct"`
	ActiveTool         int        `json:"active_tool"`
	HaltCode           int        `json:"halt_code,omitempty"`
}

// ReplayRecording holds a flight recording (and optional synchronized 16 kHz
// mono PCM or WAV bytes) for real-incident replay through the simulator.
type ReplayRecording struct {
	JobID      string         `json:"job_id"`
	JobName    string         `json:"job_name"`
	TotalLines int            `json:"total_lines,omitempty"`
	Samples    []ReplaySample `json:"samples"`
	AudioPCM   []int16        `json:"-"`
	WAVData    []byte         `json:"-"`
}

// StartReplay begins replaying rec through the simulator's live TCP status
// frames (and audio stream if AudioPCM/WAVData is supplied) at speed multiplier
// (e.g. 1.0 real-time, 10.0 fast replay). Any previous replay is stopped first.
func (s *Server) StartReplay(rec ReplayRecording, speed float64) error {
	if len(rec.Samples) == 0 {
		return errors.New("replay recording contains no samples")
	}
	if speed <= 0 || math.IsNaN(speed) || math.IsInf(speed, 0) {
		speed = 1.0
	}

	pcm := rec.AudioPCM
	if len(pcm) == 0 && len(rec.WAVData) > 0 {
		decoded, err := decodeWAV16Mono(rec.WAVData)
		if err != nil {
			return err
		}
		pcm = decoded
	}

	// Stop any existing replay cleanly before starting the new one.
	s.StopReplay()

	samples := append([]ReplaySample(nil), rec.Samples...)
	totalLines := rec.TotalLines
	if totalLines <= 0 {
		for _, smp := range samples {
			if smp.LineNumber > totalLines {
				totalLines = smp.LineNumber
			}
		}
	}

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})

	s.mu.Lock()
	s.replayStop = stopCh
	s.replayDone = doneCh
	s.replayActive = true
	s.replayAudioPCM = append([]int16(nil), pcm...)
	s.replayAudioPos = 0
	s.totalLines = totalLines
	// Apply the first sample immediately so callers polling right after
	// StartReplay observe the initial recorded state.
	s.applyReplaySampleLocked(samples[0], totalLines)
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(doneCh)
		defer func() {
			s.mu.Lock()
			if s.replayStop == stopCh {
				s.replayActive = false
				s.replayAudioPCM = nil
				s.replayAudioPos = 0
			}
			s.mu.Unlock()
		}()

		for i := 1; i < len(samples); i++ {
			dt := 100 * time.Millisecond
			if !samples[i].At.IsZero() && !samples[i-1].At.IsZero() {
				delta := samples[i].At.Sub(samples[i-1].At)
				if delta > 0 {
					dt = delta
				}
			}
			wait := time.Duration(float64(dt) / speed)
			if wait < time.Millisecond {
				wait = time.Millisecond
			}
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-stopCh:
				timer.Stop()
				return
			case <-s.closed:
				timer.Stop()
				return
			}

			s.mu.Lock()
			if s.replayStop != stopCh {
				s.mu.Unlock()
				return
			}
			s.applyReplaySampleLocked(samples[i], totalLines)
			s.mu.Unlock()
		}
	}()

	return nil
}

// StopReplay cancels any active recording replay and waits for it to stop.
func (s *Server) StopReplay() {
	s.mu.Lock()
	stopCh := s.replayStop
	doneCh := s.replayDone
	s.replayStop = nil
	s.replayDone = nil
	s.replayActive = false
	s.replayAudioPCM = nil
	s.replayAudioPos = 0
	s.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		<-doneCh
	}
}

func (s *Server) applyReplaySampleLocked(smp ReplaySample, totalLines int) {
	if smp.State != "" {
		s.state = smp.State
	}
	s.position = smp.Machine
	s.currentFeed = smp.FeedMMMin
	s.commandedFeed = smp.FeedMMMin
	if smp.FeedOverridePct > 0 {
		s.feedOverride = int(math.Round(smp.FeedOverridePct))
	}
	if smp.SpindleOverridePct > 0 {
		s.spindleOverride = int(math.Round(smp.SpindleOverridePct))
	}
	s.spindleRPM = smp.SpindleRPM
	s.spindle.filteredRPM = smp.SpindleRPM
	s.spindle.trueRPM = smp.SpindleRPM
	s.spindle.targetRPM = smp.TargetRPM
	s.spindle.driven = smp.SpindleRPM > 0 || (smp.SpindlePWM != nil && *smp.SpindlePWM > 0)
	if smp.SpindlePWM != nil {
		s.spindle.pwm = *smp.SpindlePWM
	} else {
		s.spindle.pwm = 0
	}
	if smp.SpindleTempC != nil {
		s.spindle.tempC = *smp.SpindleTempC
		s.spindle.zThermalDriftMM = spindleZDriftPerDegC * math.Max(0.0, s.spindle.tempC-spindleAmbientTempC)
	}
	if smp.EXTOn != nil {
		s.extOn = *smp.EXTOn
	}
	s.currentLine = smp.LineNumber
	if totalLines > 0 {
		s.totalLines = totalLines
	}
	s.progress = int(math.Round(smp.ProgressPct))
	s.playing = smp.State == "Run" || smp.State == "Tool" || smp.State == "Pause" || smp.State == "Hold"
	if smp.ActiveTool >= 0 {
		t := smp.ActiveTool
		s.faults.ToolNumber = &t
	}
	if smp.State == "Alarm" {
		s.haltReason = smp.HaltCode
		if s.haltReason == 0 {
			s.haltReason = HaltSoft
		}
	} else {
		s.haltReason = HaltNone
	}
}

func (s *Server) nextReplayAudioChunk(n int) []int16 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.replayActive || len(s.replayAudioPCM) == 0 {
		return nil
	}
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = s.replayAudioPCM[s.replayAudioPos]
		s.replayAudioPos++
		if s.replayAudioPos >= len(s.replayAudioPCM) {
			s.replayAudioPos = 0
		}
	}
	return out
}

// decodeWAV16Mono parses a standard RIFF/WAVE 16-bit PCM byte slice (mono or
// downmixed multi-channel) into int16 samples.
func decodeWAV16Mono(data []byte) ([]int16, error) {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, errors.New("invalid WAV header")
	}
	var (
		channels      int
		bitsPerSample int
		pcmBytes      []byte
	)
	off := 12
	for off+8 <= len(data) {
		chunkID := string(data[off : off+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		off += 8
		if chunkSize < 0 || off+chunkSize > len(data) {
			return nil, errors.New("truncated WAV chunk")
		}
		payload := data[off : off+chunkSize]
		switch chunkID {
		case "fmt ":
			if len(payload) < 16 {
				return nil, errors.New("truncated WAV fmt chunk")
			}
			audioFormat := binary.LittleEndian.Uint16(payload[0:2])
			if audioFormat != 1 {
				return nil, errors.New("unsupported WAV format (requires PCM)")
			}
			channels = int(binary.LittleEndian.Uint16(payload[2:4]))
			bitsPerSample = int(binary.LittleEndian.Uint16(payload[14:16]))
		case "data":
			pcmBytes = payload
		}
		off += chunkSize
		if chunkSize%2 == 1 && off < len(data) {
			off++
		}
	}
	if channels < 1 || bitsPerSample != 16 || len(pcmBytes) < 2*channels {
		return nil, errors.New("WAV must be 16-bit PCM with at least one sample")
	}
	frameBytes := channels * 2
	numFrames := len(pcmBytes) / frameBytes
	out := make([]int16, numFrames)
	for i := 0; i < numFrames; i++ {
		var sum int32
		base := i * frameBytes
		for ch := 0; ch < channels; ch++ {
			s := int16(binary.LittleEndian.Uint16(pcmBytes[base+ch*2 : base+ch*2+2]))
			sum += int32(s)
		}
		out[i] = int16(sum / int32(channels))
	}
	return out, nil
}
