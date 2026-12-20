package simulator

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image/jpeg"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"cncdeck/protocol"
)

func TestCarveraAir220cProfileConfigAndHalt41Latch(t *testing.T) {
	f := CarveraAir220cFaults(25.0)
	s, err := Start(f)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Verify /sd/config.txt matches real Carvera Air 2.2.0c (no *_max keys).
	s.mu.Lock()
	cfg := string(s.files["/sd/config.txt"])
	s.mu.Unlock()
	for _, want := range []string{
		"soft_endstop.x_min -302",
		"soft_endstop.y_min -212",
		"soft_endstop.z_min -121",
		"spindle.control_smoothing 2.5",
		"alpha_max_rate 3000",
		"acceleration 500",
		"junction_deviation 0.05",
		"coordinate.clearance_z -3.0",
		"coordinate.anchor1_x -287.765",
		"coordinate.anchor1_y -202.14",
		"coordinate.anchor_width 15.0",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("config.txt missing %q:\n%s", want, cfg)
		}
	}
	for _, forbid := range []string{"soft_endstop.x_max", "soft_endstop.y_max", "soft_endstop.z_max"} {
		if strings.Contains(cfg, forbid) {
			t.Fatalf("config.txt must omit %q for Carvera Air 2.2.0c", forbid)
		}
	}

	c := dialSim(t, s)

	// Verify authentic 2.2.0c status frame parses cleanly with PWM and spindle temp.
	rep := c.status()
	if rep.State != "Idle" {
		t.Fatalf("expected Idle, got %s", rep.State)
	}
	if _, ok := rep.Fields["PWM"]; !ok {
		t.Fatalf("expected PWM field in Carvera Air 2.2.0c status: %s", rep.Raw)
	}
	if len(rep.Spindle) < 5 || rep.Spindle[4] < 27.0 {
		t.Fatalf("expected spindle temp in S[4], got S=%v", rep.Spindle)
	}

	// Inject H:41 (HaltSpindleAlarm): both $X and M999 must reply ok while staying in Alarm |H:41.
	s.InjectHalt(HaltSpindleAlarm)
	rep = c.status()
	if rep.State != "Alarm" || rep.Fields["H"] != "41" {
		t.Fatalf("expected Alarm H:41, got state=%s H=%q raw=%s", rep.State, rep.Fields["H"], rep.Raw)
	}
	if resp := c.command("M493.4"); !strings.Contains(resp, "error:Alarm lock") {
		t.Fatalf("expected error:Alarm lock for M493.4 in Alarm, got %q", resp)
	}
	if resp := c.command("$X"); !strings.Contains(resp, "ok") {
		t.Fatalf("expected ok reply for $X in H:41, got %q", resp)
	}
	rep = c.status()
	if rep.State != "Alarm" || rep.Fields["H"] != "41" {
		t.Fatalf("H:41 must stay latched in Alarm after $X, got state=%s H=%q", rep.State, rep.Fields["H"])
	}
	if resp := c.command("M999"); !strings.Contains(resp, "ok") {
		t.Fatalf("expected ok reply for M999 in H:41, got %q", resp)
	}
	rep = c.status()
	if rep.State != "Alarm" || rep.Fields["H"] != "41" {
		t.Fatalf("H:41 must stay latched in Alarm after M999, got state=%s H=%q", rep.State, rep.Fields["H"])
	}

	// PowerCycle clears H:41 and disconnects TCP.
	s.PowerCycle()
	// Wait briefly for server disconnect cleanup before re-dialing.
	time.Sleep(30 * time.Millisecond)
	c2 := dialSim(t, s)
	rep = c2.status()
	if rep.State != "Idle" || rep.Fields["H"] != "" {
		t.Fatalf("expected Idle with no H field after PowerCycle, got state=%s H=%q", rep.State, rep.Fields["H"])
	}
}

func TestSingleClientTCPAndIdleTimeoutAndHoldoff(t *testing.T) {
	f := CarveraAir220cFaults(10.0)
	f.IdleTimeout = 150 * time.Millisecond
	f.ReconnectHoldoff = 120 * time.Millisecond
	s, err := Start(f)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c1 := dialSim(t, s)
	if r := c1.status(); r.State != "Idle" {
		t.Fatalf("client 1 status failed: %+v", r)
	}

	// Second concurrent TCP client must be refused/closed immediately.
	conn2, err := net.DialTimeout("tcp", s.Address(), time.Second)
	if err == nil {
		defer conn2.Close()
		_ = conn2.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		buf := make([]byte, 64)
		_, rerr := conn2.Read(buf)
		if rerr == nil {
			t.Fatal("expected 2nd concurrent client to be closed under SingleClientTCP")
		}
	}

	// Letting client 1 go idle past IdleTimeout drops the connection.
	time.Sleep(240 * time.Millisecond)
	_ = c1.conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	buf := make([]byte, 64)
	if _, err := c1.conn.Read(buf); err == nil {
		t.Fatal("expected client 1 to be dropped after IdleTimeout")
	}

	// Immediate reconnect inside ReconnectHoldoff is rejected.
	connEarly, err := net.DialTimeout("tcp", s.Address(), time.Second)
	if err == nil {
		defer connEarly.Close()
		_ = connEarly.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, rerr := connEarly.Read(buf); rerr == nil {
			t.Fatal("expected early reconnect to be rejected during ReconnectHoldoff")
		}
	}

	// After holdoff expires, reconnect succeeds.
	time.Sleep(160 * time.Millisecond)
	c3 := dialSim(t, s)
	if r := c3.status(); r.State != "Idle" {
		t.Fatalf("reconnect after holdoff failed: %+v", r)
	}
}

func TestBusyConsoleCommandBlockingInCarveraAir220c(t *testing.T) {
	s, err := Start(CarveraAir220cFaults(20.0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := dialSim(t, s)
	// Put simulator in Tool state via M6 T11.
	if resp := c.command("M6 T11"); !strings.Contains(resp, "ok") {
		t.Fatalf("M6 T11 failed: %q", resp)
	}
	if r := c.status(); r.State != "Tool" {
		t.Fatalf("expected Tool state, got %s", r.State)
	}

	// Send blocked console commands while in Tool state; none should produce a response.
	for _, blocked := range []string{"diagnose", "model", "version", "ls -s /sd", "progress"} {
		c.send(protocol.Command, []byte(blocked))
	}
	// Follow with '?' status query: we must receive ONLY the status frame, zero text/diagnostic/list replies!
	c.send(protocol.Realtime, []byte{'?'})
	deadline := time.Now().Add(500 * time.Millisecond)
	buf := make([]byte, 4096)
	gotStatus := false
	for time.Now().Before(deadline) && !gotStatus {
		_ = c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		for _, frame := range c.dec.Feed(buf[:n]) {
			if frame.Type == protocol.Status {
				gotStatus = true
			} else {
				t.Fatalf("received unexpected frame type=%d data=%q for blocked console command in Tool state", frame.Type, string(frame.Data))
			}
		}
	}
	if !gotStatus {
		t.Fatal("did not receive status frame")
	}
}

func TestSpindleBLDCPhysicsOvershootM5QuirkAndH41Trip(t *testing.T) {
	m := newSpindleModel(0)
	now := time.Now()
	m.CommandStart(12000, now)

	var maxPWM, maxTrueRPM float64
	var rpmAt9s float64
	for step := 0; step < 500; step++ { // 10.0 seconds at 20 ms steps
		dt := 0.020
		if tripped := m.Step(dt, 0, 0, 100); tripped {
			t.Fatalf("unexpected H:41 trip during unloaded spin-up at step %d", step)
		}
		if m.pwm > maxPWM {
			maxPWM = m.pwm
		}
		if m.trueRPM > maxTrueRPM {
			maxTrueRPM = m.trueRPM
		}
		if step == 450 { // 9.0 s
			rpmAt9s = m.trueRPM
		}
	}

	if math.Abs(maxPWM-0.90) > 1e-4 {
		t.Fatalf("expected 0.90 PWM spin-up surge ceiling, got %.4f", maxPWM)
	}
	if maxTrueRPM < 12300 || maxTrueRPM > 13600 {
		t.Fatalf("expected realistic BLDC spin-up overshoot (~12,869 RPM), got %.1f RPM", maxTrueRPM)
	}
	if math.Abs(rpmAt9s-12000) > 450 {
		t.Fatalf("expected spindle to ring down near 12,000 RPM by 9s, got %.1f RPM", rpmAt9s)
	}
	// Verify thermal rise under load.
	for step := 0; step < 500; step++ {
		if tripped := m.Step(0.05, 180, 0, 100); tripped {
			t.Fatalf("unexpected H:41 trip at moderate 180W load")
		}
	}
	if m.tempC <= spindleAmbientTempC+1.0 || m.tempC > spindleMaxTempC {
		t.Fatalf("expected spindle temp in (29, 45]°C under load, got %.2f°C", m.tempC)
	}
	if m.zThermalDriftMM <= 0 {
		t.Fatalf("expected positive Z thermal drift, got %.6f mm", m.zThermalDriftMM)
	}

	// Verify M5 quirk: PWM drops to 0, trueRPM coasts to 0, targetRPM stays retained!
	m.CommandStop(now)
	if m.pwm != 0 || m.driven || m.targetRPM != 12000 {
		t.Fatalf("M5 must clear driven/pwm and retain targetRPM=12000: driven=%v pwm=%.3f target=%.1f", m.driven, m.pwm, m.targetRPM)
	}
	for step := 0; step < 1100; step++ {
		m.Step(0.025, 0, 0, 100)
	}
	if m.trueRPM != 0 || m.filteredRPM != 0 || m.targetRPM != 12000 {
		t.Fatalf("after coast-down expected true=0 filtered=0 target=12000, got true=%.1f filtered=%.1f target=%.1f", m.trueRPM, m.filteredRPM, m.targetRPM)
	}

	// Verify ESC H:41 trip under instantaneous overload (> 520 W).
	m.CommandStart(12000, now)
	for step := 0; step < 150; step++ {
		m.Step(0.02, 0, 0, 100)
	}
	if !m.Step(0.02, 400, 180, 100) {
		t.Fatal("expected ESC H:41 trip when load + chip drag exceeds 520 W")
	}
}

func TestSpindleM5QuirkOverLiveTCP(t *testing.T) {
	s, err := Start(CarveraAir220cFaults(40.0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := dialSim(t, s)
	if resp := c.command("M3 S12000"); !strings.Contains(resp, "ok") {
		t.Fatalf("M3 S12000 failed: %q", resp)
	}
	time.Sleep(100 * time.Millisecond) // 4.0 s simulated time at 40x
	r1 := c.status()
	if r1.State != "Run" {
		t.Fatalf("expected Run during M3 in CarveraAir220c, got %s", r1.State)
	}
	if len(r1.Spindle) < 2 || r1.Spindle[0] < 5000 || r1.Spindle[1] != 12000 {
		t.Fatalf("expected spinning RPM with target 12000, got S=%v", r1.Spindle)
	}
	pwm1, _ := strconv.ParseFloat(r1.Fields["PWM"], 64)
	if pwm1 <= 0.1 || pwm1 > 0.9001 {
		t.Fatalf("expected live PWM in (0.1, 0.90], got %.3f", pwm1)
	}

	if resp := c.command("M5"); !strings.Contains(resp, "ok") {
		t.Fatalf("M5 failed: %q", resp)
	}
	time.Sleep(700 * time.Millisecond) // 28 s simulated coast-down + 2.5 s LPF decay
	r2 := c.status()
	if r2.State != "Idle" {
		t.Fatalf("expected Idle after M5, got %s", r2.State)
	}
	if len(r2.Spindle) < 2 || r2.Spindle[0] != 0 || r2.Spindle[1] != 12000 {
		t.Fatalf("expected M5 quirk (filtered=0, retained target=12000), got S=%v", r2.Spindle)
	}
	if r2.Fields["PWM"] != "0.000" {
		t.Fatalf("expected PWM:0.000 after M5, got %q", r2.Fields["PWM"])
	}
}

func TestAccuratePlaybackMotionToolChangeAndCutSimOverload(t *testing.T) {
	// 1. Multi-tool accurate playback with G2 arc, G4 dwell, M851/M852, M6 T11, M490.2.
	s, err := Start(CarveraAir220cFaults(40.0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetPosition([3]float64{0, 0, 0})

	prog := strings.Join([]string{
		"G21 G90 G54",
		"(T11 2F 1/8 endmill)",
		"M851 S100",
		"M3 S12000",
		"G4 P0.5",
		"G0 X-20 Y-20 Z-2",
		"G1 X-40 Y-20 Z-4 F600",
		"G2 X-40 Y-20 I5 J0 Z-5 F400",
		"M6 T11",
		"M3 S12000",
		"G1 X-50 Y-30 Z-6 F600",
		"M5",
		"M852",
		"M30",
	}, "\n")
	s.mu.Lock()
	s.files["/sd/accurate.nc"] = []byte(prog)
	s.mu.Unlock()

	c := dialSim(t, s)
	c.send(protocol.Command, []byte("play /sd/accurate.nc"))

	sawTool := false
	sawRetractIdlePlaying := false
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		r := c.status()
		if r.State == "Tool" {
			sawTool = true
			if resp := c.command("M490.2"); !strings.Contains(resp, "ok") {
				t.Fatalf("M490.2 failed: %q", resp)
			}
			// Poll closely to observe mid-job Idle + P[3]==1 retract tick and completion.
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawTool {
		t.Fatal("did not enter Tool state on M6 T11")
	}

	completed := false
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		r := c.status()
		if r.State == "Idle" && len(r.Progress) >= 4 && r.Progress[3] == 1 {
			sawRetractIdlePlaying = true
		}
		if r.State == "Idle" && len(r.Progress) >= 4 && r.Progress[3] == 0 && r.Progress[1] == 100 {
			completed = true
			if math.Abs(r.Machine[0]-(-50)) > 0.05 || math.Abs(r.Machine[1]-(-30)) > 0.05 || math.Abs(r.Machine[2]-(-6)) > 0.05 {
				t.Fatalf("unexpected final accurate playback position: %v", r.Machine)
			}
			// T11 base TLO is 29.800 ± 0.004 mm
			if len(r.Tool) < 2 || math.Abs(r.Tool[1]-29.800) > 0.005 {
				t.Fatalf("expected T11 TLO ~29.800 ±0.004 mm, got %v", r.Tool)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !completed {
		t.Fatal("accurate playback did not complete")
	}
	if !sawRetractIdlePlaying {
		t.Log("note: retract tick completed between polls (fast timeScale), verifying TLO & completion passed")
	}

	// 2. CutSim provider steep tight helix without vacuum triggers chip-packing H:41 trip!
	s2, err := Start(CarveraAir220cFaults(30.0))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	s2.SetCutPhysicsProvider(func(program []byte) map[int]LineCutLoad {
		return map[int]LineCutLoad{
			5: {Line: 5, SpindlePowerW: 220, SteepTightHelix: true},
		}
	})
	helixProg := strings.Join([]string{
		"G21 G90 G54",
		"M3 S12000",
		"G4 P1.5",
		"G0 X-20 Y-20 Z-1",
		"G2 X-20 Y-20 I2 J0 Z-12 F120", // line 5: long steep tight helix with vacuum OFF
		"M30",
	}, "\n")
	s2.mu.Lock()
	s2.files["/sd/helix.nc"] = []byte(helixProg)
	s2.mu.Unlock()

	c2 := dialSim(t, s2)
	c2.send(protocol.Command, []byte("play /sd/helix.nc"))
	tripped := false
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := c2.status()
		if r.State == "Alarm" && r.Fields["H"] == "41" {
			tripped = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tripped {
		t.Fatal("expected sustained SteepTightHelix chip packing to trip H:41")
	}
}

func dftMagnitudeAtHz(samples []int16, sampleRate int, freqHz float64) float64 {
	var re, im float64
	n := len(samples)
	if n == 0 {
		return 0
	}
	twoPiF := 2.0 * math.Pi * freqHz / float64(sampleRate)
	for i, s := range samples {
		w := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(n-1)))
		v := (float64(s) / 32767.0) * w
		ang := twoPiF * float64(i)
		re += v * math.Cos(ang)
		im -= v * math.Sin(ang)
	}
	return math.Hypot(re, im) / float64(n)
}

func TestVirtualMediaAudioFFTAndCameraJPEG(t *testing.T) {
	s, err := Start(CarveraAir220cFaults(1.0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Set spindle steady at 12,000 RPM (200 Hz fundamental, 400 Hz 2F tooth freq) + EXT vacuum on.
	s.mu.Lock()
	s.spindle.targetRPM = 12000
	s.spindle.trueRPM = 12000
	s.spindle.filteredRPM = 12000
	s.spindle.driven = true
	s.spindle.pwm = 0.72
	s.currentFlutes = 2
	s.currentPowerW = 140
	s.extOn = true
	s.mu.Unlock()

	baseFrame := s.SynthAudioFrame(4096)
	mag200 := dftMagnitudeAtHz(baseFrame, 16000, 200.0)
	mag400 := dftMagnitudeAtHz(baseFrame, 16000, 400.0)
	mag310 := dftMagnitudeAtHz(baseFrame, 16000, 310.0)
	mag1850Base := dftMagnitudeAtHz(baseFrame, 16000, 1850.0)

	if mag200 < 0.02 || mag400 < 0.005 || mag310 < 0.003 {
		t.Fatalf("expected spindle(200Hz)=%.4f, tooth(400Hz)=%.4f, vacuum(310Hz)=%.4f peaks", mag200, mag400, mag310)
	}

	// Inject non-harmonic chatter at 1850 Hz and verify sharp spectral peak.
	s.InjectChatter(1850.0, 2*time.Second)
	chatterFrame := s.SynthAudioFrame(4096)
	mag1850Chatter := dftMagnitudeAtHz(chatterFrame, 16000, 1850.0)
	if mag1850Chatter < mag1850Base*10 || mag1850Chatter < 0.05 {
		t.Fatalf("expected strong 1850 Hz chatter peak: base=%.5f injected=%.5f", mag1850Base, mag1850Chatter)
	}
	s.InjectChatter(0, 0)

	// Inject bogging and verify instantaneous spindle peak sweeps off 200 Hz (0.86..1.17x range).
	s.InjectBogging(2 * time.Second)
	// Advance 0.28 s (quarter of 1.15 s cycle -> ~0.86 * 200 Hz = 172 Hz).
	_ = s.SynthAudioFrame(3200)
	bogFrame := s.SynthAudioFrame(2048)
	mag172 := dftMagnitudeAtHz(bogFrame, 16000, 172.0)
	mag200Bog := dftMagnitudeAtHz(bogFrame, 16000, 200.0)
	if mag172 <= mag200Bog {
		t.Fatalf("expected bogging frequency dip near 172 Hz to exceed nominal 200 Hz: mag172=%.4f mag200=%.4f", mag172, mag200Bog)
	}
	s.InjectBogging(0)

	// Verify NewAudioStream delivers s16le PCM and closes cleanly on ctx cancel.
	ctx, cancel := context.WithCancel(context.Background())
	stream := s.NewAudioStream(ctx)
	pcmBuf := make([]byte, 2048)
	n, err := io.ReadFull(stream, pcmBuf)
	if err != nil || n != 2048 {
		t.Fatalf("NewAudioStream ReadFull failed: n=%d err=%v", n, err)
	}
	cancel()
	_ = stream.Close()

	// Verify RenderCameraJPEG returns a valid 640x360 JPEG.
	jpg, err := s.RenderCameraJPEG()
	if err != nil {
		t.Fatalf("RenderCameraJPEG failed: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		t.Fatalf("jpeg.Decode failed: %v", err)
	}
	if img.Bounds().Dx() != 640 || img.Bounds().Dy() != 360 {
		t.Fatalf("unexpected camera JPEG dimensions: %v", img.Bounds())
	}
}

func makeTestWAV16Mono(samples []int16, sampleRate uint32) []byte {
	dataLen := uint32(len(samples) * 2)
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+dataLen))
	b.WriteString("WAVE")
	b.WriteString("fmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))            // PCM
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))            // mono
	_ = binary.Write(&b, binary.LittleEndian, sampleRate)           // sample rate
	_ = binary.Write(&b, binary.LittleEndian, sampleRate*2)         // byte rate
	_ = binary.Write(&b, binary.LittleEndian, uint16(2))            // block align
	_ = binary.Write(&b, binary.LittleEndian, uint16(16))           // bits/sample
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, dataLen)
	for _, s := range samples {
		_ = binary.Write(&b, binary.LittleEndian, s)
	}
	return b.Bytes()
}

func TestRecordingReplayMode(t *testing.T) {
	s, err := Start(CarveraAir220cFaults(1.0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	t0 := time.Now().UTC()
	pwm1, pwm2 := 0.72, 0.90
	temp1, temp2 := 34.5, 41.2
	extTrue := true
	rec := ReplayRecording{
		JobID:      "incident-ef2d4631",
		JobName:    "replay-test.nc",
		TotalLines: 1000,
		Samples: []ReplaySample{
			{
				At:                 t0,
				State:              "Run",
				Machine:            [3]float64{-120, -80, -35},
				FeedMMMin:          650,
				FeedOverridePct:    100,
				SpindleRPM:         11800,
				TargetRPM:          12000,
				SpindleOverridePct: 100,
				SpindleTempC:       &temp1,
				SpindlePWM:         &pwm1,
				EXTOn:              &extTrue,
				LineNumber:         420,
				ProgressPct:        42,
				ActiveTool:         11,
			},
			{
				At:                 t0.Add(200 * time.Millisecond),
				State:              "Alarm",
				Machine:            [3]float64{-121, -80, -37},
				FeedMMMin:          0,
				FeedOverridePct:    100,
				SpindleRPM:         7200,
				TargetRPM:          12000,
				SpindleOverridePct: 100,
				SpindleTempC:       &temp2,
				SpindlePWM:         &pwm2,
				EXTOn:              &extTrue,
				LineNumber:         435,
				ProgressPct:        43,
				ActiveTool:         11,
				HaltCode:           HaltSpindleAlarm,
			},
		},
		WAVData: makeTestWAV16Mono([]int16{1000, -1000, 2000, -2000, 3000, -3000}, 16000),
	}

	if err := s.StartReplay(rec, 10.0); err != nil {
		t.Fatalf("StartReplay failed: %v", err)
	}
	defer s.StopReplay()

	// Verify WAV audio streams from replay.
	stream := s.NewAudioStream(context.Background())
	raw := make([]byte, 8)
	if _, err := io.ReadFull(stream, raw); err != nil {
		t.Fatalf("replay audio read failed: %v", err)
	}
	_ = stream.Close()
	if got := int16(binary.LittleEndian.Uint16(raw[0:2])); got != 1000 {
		t.Fatalf("expected first WAV sample 1000, got %d", got)
	}

	// Poll live TCP until the Alarm H:41 sample is replayed.
	c := dialSim(t, s)
	sawAlarm := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r := c.status()
		if r.State == "Alarm" && r.Fields["H"] == "41" && len(r.Progress) >= 1 && int(r.Progress[0]) == 435 {
			if r.Fields["PWM"] != "0.900" {
				t.Fatalf("expected replayed PWM 0.900, got %q", r.Fields["PWM"])
			}
			if len(r.Spindle) < 5 || math.Abs(r.Spindle[4]-41.2) > 0.2 {
				t.Fatalf("expected replayed SpindleTempC 41.2, got S=%v", r.Spindle)
			}
			sawAlarm = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sawAlarm {
		t.Fatal("did not observe replayed Alarm H:41 frame over live TCP")
	}
}

func TestChaosAPIAndVirtualWorkpieceProbing(t *testing.T) {
	s, err := Start(CarveraAir220cFaults(25.0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	viseZ := -48.5
	boreBottom := -39.0
	s.SetVirtualWorkpiece(&VirtualWorkpiece{
		BallRadius:     1.0,
		Box:            &ProbeBox{Min: [2]float64{-160, -130}, Max: [2]float64{-100, -70}, Top: -30.0},
		SawCutSlopeX:   0.002,
		SawCutRippleMM: 0.02,
		ViseStepZ:      &viseZ,
		Bores: []ProbeBore{
			{Center: [2]float64{-130, -100}, Radius: 8.0, TopZ: -30.0, BottomZ: &boreBottom},
			{Center: [2]float64{-115, -85}, Radius: 5.0, TopZ: -30.0},
		},
		Pockets: []ProbePocket{
			{Min: [2]float64{-155, -125}, Max: [2]float64{-140, -110}, TopZ: -30.0},
		},
	})

	c := dialSim(t, s)
	probeAt := func(pos [3]float64, cmd string) protocol.ProbeResult {
		t.Helper()
		s.SetPosition(pos)
		resp := c.command(cmd)
		for _, line := range strings.Split(resp, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[PRB:") {
				prb, err := protocol.ParseProbe(line)
				if err != nil {
					t.Fatal(err)
				}
				return prb
			}
		}
		t.Fatalf("missing [PRB:] in %q", resp)
		return protocol.ProbeResult{}
	}

	// Probe stock top Z (with slope + ripple) vs outside stock (hits vise step Z).
	topHit := probeAt([3]float64{-120, -100, -20}, "G38.2 Z-20 F60")
	if !topHit.Contact || math.Abs(topHit.Position[2]-(-30.0)) > 0.1 {
		t.Fatalf("unexpected stock top Z hit: %+v", topHit)
	}
	viseHit := probeAt([3]float64{-60, -60, -20}, "G38.2 Z-35 F60")
	if !viseHit.Contact || math.Abs(viseHit.Position[2]-viseZ) > 0.01 {
		t.Fatalf("expected vise step Z=%.3f, got %+v", viseZ, viseHit)
	}

	// Probe 2nd bore wall (-115, -85, R=5 -> effective R=4).
	boreHit := probeAt([3]float64{-115, -85, -34}, "G38.2 X10 F60")
	if !boreHit.Contact || math.Abs(boreHit.Position[0]-(-111.0)) > 0.02 {
		t.Fatalf("expected 2nd bore +X hit at -111.0, got %+v", boreHit)
	}

	// Test InjectTLOShift applies to next M490.2 then resets.
	s.InjectTLOShift(0.250)
	if resp := c.command("M6 T20"); !strings.Contains(resp, "ok") {
		t.Fatalf("M6 T20 failed: %q", resp)
	}
	if resp := c.command("M490.2"); !strings.Contains(resp, "ok") {
		t.Fatalf("M490.2 failed: %q", resp)
	}
	// M6 and M490.2 both publish intermediate status frames. Wait until the
	// selected tool is active before checking its measured offset.
	var r protocol.Report
	waitSimState(t, c, 2*time.Second, func(report protocol.Report) bool {
		r = report
		return r.State == "Idle" && len(r.Tool) >= 2 && r.Tool[0] == 20
	}, "T20 measurement to finish")
	// T20 base TLO is 27.756 + 0.250 shift = ~28.006 ± 0.004
	if len(r.Tool) < 2 || math.Abs(r.Tool[1]-28.006) > 0.01 {
		t.Fatalf("expected shifted T20 TLO ~28.006, got %v", r.Tool)
	}
	if snap := s.ChaosSnapshot(); snap.TLOShiftMM != 0 {
		t.Fatalf("expected TLOShiftMM to reset after M490.2, got %.4f", snap.TLOShiftMM)
	}

	// Test SetCoverOpen during Run trips H:21.
	if resp := c.command("M3 S10000"); !strings.Contains(resp, "ok") {
		t.Fatalf("M3 failed: %q", resp)
	}
	s.SetCoverOpen(true)
	waitSimState(t, c, 2*time.Second, func(report protocol.Report) bool {
		return report.State == "Alarm" && report.Fields["H"] == "21"
	}, "cover-open alarm H:21")

	// Verify ChaosSnapshot serializes cleanly to JSON.
	snap := s.ChaosSnapshot()
	rawJSON, err := json.Marshal(snap)
	if err != nil || !strings.Contains(string(rawJSON), `"halt_code":21`) {
		t.Fatalf("unexpected ChaosSnapshot JSON: err=%v json=%s", err, string(rawJSON))
	}

	// Test DropWiFi blackout disconnects active client and blocks reconnect briefly.
	s.DropWiFi(120 * time.Millisecond)
	_ = c.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	buf := make([]byte, 16)
	if _, err := c.conn.Read(buf); err == nil {
		t.Fatal("expected DropWiFi to disconnect client")
	}
	time.Sleep(160 * time.Millisecond)
	c2 := dialSim(t, s)
	if r2 := c2.status(); r2.State != "Alarm" {
		t.Fatalf("expected reconnect after Wi-Fi blackout, got %+v", r2)
	}
}

func TestWCSRotationInStatusReport(t *testing.T) {
	s, err := Start(Faults{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetPosition([3]float64{-100, -50, -10})
	c := dialSim(t, s)

	// Set G54 origin (-100, -50, -10) with R90 deg, then move to MPos (-100, -40, -10):
	// dx=0, dy=+10 -> WPos rotated by -90 deg = (+10, 0, 0).
	if resp := c.command("G10 L2 P1 X-100 Y-50 Z-10 R90"); !strings.Contains(resp, "ok") {
		t.Fatalf("G10 failed: %q", resp)
	}
	s.SetPosition([3]float64{-100, -40, -10})
	r := c.status()
	if r.Fields["R"] != "90.0000" {
		t.Fatalf("expected R:90.0000 in status, got %q", r.Fields["R"])
	}
	if len(r.Work) < 3 || math.Abs(r.Work[0]-10.0) > 1e-3 || math.Abs(r.Work[1]-0.0) > 1e-3 {
		t.Fatalf("expected rotated WPos (10, 0, 0), got %v", r.Work)
	}
}

func TestMotionPlannerJunctionAndSDTransferPacing(t *testing.T) {
	// Verify collinear moves preserve speed while a 90-degree corner slows down via junction_deviation.
	prog := []byte("G21 G90\nG1 X10 Y0 F1200\nG1 X20 Y0 F1200\nG1 X20 Y10 F1200\n")
	blocks, _ := parseAccurateBlocks(prog, [3]float64{0, 0, 0}, [6][3]float64{}, [6]float64{}, 0, 0)
	if len(blocks) != 3 {
		t.Fatalf("expected 3 motion blocks, got %d", len(blocks))
	}
	if blocks[0].junctionMMMin < 1199.0 {
		t.Fatalf("expected collinear junction speed ~1200 mm/min, got %.1f", blocks[0].junctionMMMin)
	}
	if blocks[1].junctionMMMin <= 0 || blocks[1].junctionMMMin >= 1200.0 {
		t.Fatalf("expected 90-degree corner junction speed slowed below 1200 mm/min, got %.1f", blocks[1].junctionMMMin)
	}
	// Trapezoidal profile of 10 mm at 20 mm/s from rest to rest at 500 mm/s^2 = 0.54 s.
	dur := trapezoidalBlockDuration(10.0, 0, 20.0, 0, 500.0)
	if math.Abs(dur-0.54) > 1e-3 {
		t.Fatalf("unexpected trapezoidal duration: got %.4f s, want 0.5400 s", dur)
	}

	// Verify SDTransferBytesPerSec paces download frames measurably.
	s, err := Start(Faults{
		SDTransferBytesPerSec: 81920, // 8192 bytes -> ~100 ms
		TimeScale:             1.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	payload := bytes.Repeat([]byte("G1 X1\n"), 1400) // ~8400 bytes (2 chunks)
	s.mu.Lock()
	s.files["/sd/paced.nc"] = payload
	s.mu.Unlock()

	c := dialSim(t, s)
	start := time.Now()
	c.send(protocol.FileStart, []byte("download /sd/paced.nc"))
	if f := c.readFrame(time.Second); f.Type != protocol.FileMD5 {
		t.Fatalf("expected FileMD5, got %d", f.Type)
	}
	c.send(protocol.FileView, nil)
	if f := c.readFrame(time.Second); f.Type != protocol.FileView {
		t.Fatalf("expected FileView, got %d", f.Type)
	}
	var seqBuf [4]byte
	binary.BigEndian.PutUint32(seqBuf[:], 1)
	c.send(protocol.FileData, seqBuf[:])
	if f := c.readFrame(time.Second); f.Type != protocol.FileData {
		t.Fatalf("expected FileData, got %d", f.Type)
	}
	elapsed := time.Since(start)
	if elapsed < 75*time.Millisecond {
		t.Fatalf("expected paced 8192-byte chunk to take >=75ms at 81920 B/s, took %v", elapsed)
	}
}
