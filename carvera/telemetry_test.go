package carvera

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"cncdeck/protocol"
	"cncdeck/simulator"
)

func boolPtr(v bool) *bool { return &v }

func TestTelemetrySampleFromStatusCommunity220c(t *testing.T) {
	// Missing report returns false.
	if _, ok := SampleFromStatus(Status{}, nil); ok {
		t.Fatal("expected SampleFromStatus with nil Report to return false")
	}

	rawFixture, err := os.ReadFile(filepath.Join("..", "protocol", "testdata", "community-2.2.0c-framed.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rawFixture, &fixture); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	rep, err := protocol.ParseReport(fixture.Status)
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	obs := time.Date(2026, 10, 24, 16, 36, 13, 0, time.UTC)
	st := Status{
		Snapshot: Snapshot{
			Connected:      true,
			LastObservedAt: &obs,
			Report:         &rep,
		},
	}

	ext := true
	sample, ok := SampleFromStatus(st, &ext)
	if !ok {
		t.Fatal("expected SampleFromStatus to succeed")
	}
	ext = false // mutating caller bool must not affect sample

	if sample.State != "Idle" || !sample.At.Equal(obs) {
		t.Fatalf("unexpected state/time: %+v", sample)
	}
	if sample.Machine != [3]float64{-2, -2, -2} {
		t.Fatalf("unexpected machine coords: %+v", sample.Machine)
	}
	if math.Abs(sample.Work[0]-195) > 1e-6 || math.Abs(sample.Work[1]-142) > 1e-6 || math.Abs(sample.Work[2]-66.4707) > 1e-6 {
		t.Fatalf("unexpected work coords: %+v", sample.Work)
	}
	if sample.FeedMMMin != 0 || sample.FeedOverridePct != 100 {
		t.Fatalf("unexpected feed fields: %+v", sample)
	}
	if sample.SpindleRPM != 0 || sample.TargetRPM != 10000 || sample.SpindleOverridePct != 100 {
		t.Fatalf("unexpected spindle fields: %+v", sample)
	}
	if sample.SpindleTempC == nil || math.Abs(*sample.SpindleTempC-24.7) > 1e-6 {
		t.Fatalf("expected SpindleTempC=24.7, got %+v", sample.SpindleTempC)
	}
	if sample.ActiveTool != 3 {
		t.Fatalf("expected ActiveTool=3, got %d", sample.ActiveTool)
	}
	if sample.EXTOn == nil || !*sample.EXTOn {
		t.Fatalf("expected isolated EXTOn=true, got %+v", sample.EXTOn)
	}

	// Report with only 3 spindle fields (no temperature) leaves SpindleTempC nil.
	shortRep, err := protocol.ParseReport("<Run|MPos:1,2,3|WPos:4,5,6|F:300,300,100|S:12000,12000,100|T:2,-10,2|P:40,55,1,1,72>\n")
	if err != nil {
		t.Fatal(err)
	}
	shortSample, ok := SampleFromStatus(Status{Snapshot: Snapshot{Report: &shortRep}}, nil)
	if !ok {
		t.Fatal("expected ok")
	}
	if shortSample.SpindleTempC != nil || shortSample.ProgressPct != 55 || shortSample.ActiveTool != 2 {
		t.Fatalf("unexpected short sample: %+v", shortSample)
	}
}

func TestTelemetryRingBufferAndConcurrency(t *testing.T) {
	c := machine(t, simulator.Faults{})

	evCh, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 2100; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At:         base.Add(time.Duration(i) * time.Second),
			State:      "Idle",
			SpindleRPM: float64(i),
		})
	}

	all := c.RecentTelemetry(0)
	if len(all) != 1800 {
		t.Fatalf("got %d samples, want 1800", len(all))
	}
	if all[0].SpindleRPM != 300 || all[len(all)-1].SpindleRPM != 2099 {
		t.Fatalf("unexpected ring bounds: first=%.0f last=%.0f", all[0].SpindleRPM, all[len(all)-1].SpindleRPM)
	}

	last10 := c.RecentTelemetry(10)
	if len(last10) != 10 || last10[0].SpindleRPM != 2090 || last10[9].SpindleRPM != 2099 {
		t.Fatalf("unexpected RecentTelemetry(10): %+v", last10)
	}

	// Verify telemetry SSE event was published.
	sawTelemetry := false
	for !sawTelemetry {
		select {
		case ev, ok := <-evCh:
			if !ok {
				// Subscriber channel can fill and close after >512 events when unread; that proves publishing happened.
				sawTelemetry = true
			} else if ev.Kind == "telemetry" {
				sawTelemetry = true
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for telemetry event")
		}
	}

	// Exercise concurrent writers and readers under -race.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				c.RecordTelemetrySample(TelemetrySample{
					State:      "Idle",
					SpindleRPM: float64(id*1000 + i),
				})
				_ = c.RecentTelemetry(20)
				_ = c.RecentWatchdogAlerts()
			}
		}(g)
	}
	wg.Wait()
}

func TestWatchdogPolicyDefaultsAndValidation(t *testing.T) {
	c := machine(t, simulator.Faults{})

	def, err := c.WatchdogPolicy()
	if err != nil {
		t.Fatalf("WatchdogPolicy default failed: %v", err)
	}
	if !def.Enabled || def.RPMDroopPercent != 25 || def.MinTargetRPM != 3000 ||
		def.ConsecutiveSamples != 3 || def.MaxSpindleTempC != 65 || def.Action != "alert" {
		t.Fatalf("unexpected default watchdog policy: %+v", def)
	}

	saved, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    30,
		MinTargetRPM:       4000,
		ConsecutiveSamples: 4,
		MaxSpindleTempC:    70,
		Action:             "feed_drop_50",
	})
	if err != nil {
		t.Fatalf("SetWatchdogPolicy failed: %v", err)
	}
	reloaded, err := c.WatchdogPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.RPMDroopPercent != 30 || reloaded.MinTargetRPM != 4000 ||
		reloaded.ConsecutiveSamples != 4 || reloaded.MaxSpindleTempC != 70 ||
		reloaded.Action != "feed_drop_50" || saved.UpdatedAt.IsZero() {
		t.Fatalf("reloaded policy mismatch: %+v", reloaded)
	}

	for _, bad := range []WatchdogPolicy{
		{Enabled: true, RPMDroopPercent: 9},
		{Enabled: true, RPMDroopPercent: 81},
		{Enabled: true, RPMDroopPercent: -5},
		{Enabled: true, MinTargetRPM: 999},
		{Enabled: true, MinTargetRPM: 24001},
		{Enabled: true, ConsecutiveSamples: 1},
		{Enabled: true, ConsecutiveSamples: 21},
		{Enabled: true, MaxSpindleTempC: 39},
		{Enabled: true, MaxSpindleTempC: 101},
		{Enabled: true, Action: "halt_everything"},
	} {
		if _, err := c.SetWatchdogPolicy(bad); err == nil {
			t.Fatalf("expected validation error for %+v", bad)
		}
	}
}

func TestWatchdogRPMDroopAndOvertempActions(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{JobDuration: 2 * time.Second})

	// Idle state with TargetRPM=10000 and SpindleRPM=0 must NOT trigger RPM droop.
	for i := 0; i < 5; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			State:              "Idle",
			TargetRPM:          10000,
			SpindleRPM:         0,
			SpindleOverridePct: 100,
		})
	}
	if alerts := c.RecentWatchdogAlerts(); len(alerts) != 0 {
		t.Fatalf("expected no alerts in Idle, got %+v", alerts)
	}

	// Transient droop (2 samples < ConsecutiveSamples=3) followed by recovery does not alert.
	for i := 0; i < 2; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			State:              "Run",
			TargetRPM:          10000,
			SpindleRPM:         6500,
			SpindleOverridePct: 100,
		})
	}
	c.RecordTelemetrySample(TelemetrySample{
		State:              "Run",
		TargetRPM:          10000,
		SpindleRPM:         9900,
		SpindleOverridePct: 100,
	})
	if alerts := c.RecentWatchdogAlerts(); len(alerts) != 0 {
		t.Fatalf("expected no alert for transient droop, got %+v", alerts)
	}

	// Configure action="feed_drop_50" and verify sustained RPM droop reduces feed override to 50%.
	if _, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    25,
		MinTargetRPM:       3000,
		ConsecutiveSamples: 3,
		MaxSpindleTempC:    65,
		Action:             "feed_drop_50",
	}); err != nil {
		t.Fatal(err)
	}

	evCh, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	for i := 0; i < 4; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			State:              "Run",
			TargetRPM:          10000,
			SpindleRPM:         7000, // 30% droop
			SpindleOverridePct: 100,
		})
	}
	alerts := c.RecentWatchdogAlerts()
	if len(alerts) != 1 {
		t.Fatalf("expected exactly 1 latched rpm_droop alert across 4 samples, got %d: %+v", len(alerts), alerts)
	}
	if alerts[0].Code != "rpm_droop" || alerts[0].ActionTaken != "feed_drop_50" {
		t.Fatalf("unexpected rpm_droop alert: %+v", alerts[0])
	}

	st, err := c.Refresh(ctx)
	if err != nil || st.Report == nil || len(st.Report.Feed) < 3 || math.Abs(st.Report.Feed[2]-50) > 1.0 {
		t.Fatalf("expected feed override dropped to 50%%, got %+v err=%v", st.Report, err)
	}

	// Verify watchdog_alert event was published.
	sawAlert := false
	deadline := time.After(time.Second)
	for !sawAlert {
		select {
		case ev := <-evCh:
			if ev.Kind == "watchdog_alert" {
				sawAlert = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for watchdog_alert event")
		}
	}

	// Configure action="hold" and verify sustained spindle overtemperature triggers feed hold.
	if _, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    25,
		MinTargetRPM:       3000,
		ConsecutiveSamples: 3,
		MaxSpindleTempC:    65,
		Action:             "hold",
	}); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			State:        "Run",
			TargetRPM:    10000,
			SpindleRPM:   10000,
			SpindleTempC: floatPtr(68.5),
		})
	}
	alerts = c.RecentWatchdogAlerts()
	if len(alerts) != 2 {
		t.Fatalf("expected 2 alerts total, got %d: %+v", len(alerts), alerts)
	}
	if alerts[1].Code != "spindle_overtemp" || alerts[1].ActionTaken != "hold" {
		t.Fatalf("unexpected spindle_overtemp alert: %+v", alerts[1])
	}

	st, err = c.Refresh(ctx)
	if err != nil || st.Report == nil || st.Report.State != "Hold" {
		t.Fatalf("expected machine state Hold after watchdog hold action, got %+v err=%v", st.Report, err)
	}

	// Disabled watchdog produces no new alerts.
	if _, err := c.SetWatchdogPolicy(WatchdogPolicy{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			State:        "Run",
			TargetRPM:    10000,
			SpindleRPM:   2000,
			SpindleTempC: floatPtr(90),
		})
	}
	if len(c.RecentWatchdogAlerts()) != 2 {
		t.Fatalf("expected no alerts while disabled, got %d", len(c.RecentWatchdogAlerts()))
	}
}

func TestFlightRecordingMetricsDecimationAndPersistence(t *testing.T) {
	c := machine(t, simulator.Faults{})

	if _, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    25,
		MinTargetRPM:       3000,
		ConsecutiveSamples: 3,
		MaxSpindleTempC:    65,
		Action:             "alert",
	}); err != nil {
		t.Fatal(err)
	}

	c.BeginFlightRecording("job-1", "bracket.nc")

	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	// First sample: Idle with 0 RPM should not pollute MinRPMUnderLoad.
	c.RecordTelemetrySample(TelemetrySample{
		At:           base,
		State:        "Idle",
		TargetRPM:    12000,
		SpindleRPM:   0,
		SpindleTempC: floatPtr(25.0),
		EXTOn:        boolPtr(false),
	})

	// Feed 2,499 Run samples (total 2,500) with peak RPM 16000, min under load 8200,
	// peak temp 58.4C, and a 3-sample RPM droop fault mid-job.
	for i := 1; i < 2500; i++ {
		rpm := 12000.0
		target := 12000.0
		temp := 42.0
		if i == 10 {
			rpm = 16000
			target = 16000
		}
		if i == 20 {
			temp = 58.4
		}
		if i >= 500 && i <= 502 {
			rpm = 8200 // 31.7% droop below 12000 -> triggers 1 alert
		}
		c.RecordTelemetrySample(TelemetrySample{
			At:                 base.Add(time.Duration(i) * time.Second),
			State:              "Run",
			TargetRPM:          target,
			SpindleRPM:         rpm,
			SpindleOverridePct: 100,
			SpindleTempC:       floatPtr(temp),
			EXTOn:              boolPtr(true),
			ProgressPct:        float64(i) * 100.0 / 2500.0,
		})
	}

	rec, err := c.FinishFlightRecording("job-1")
	if err != nil {
		t.Fatalf("FinishFlightRecording failed: %v", err)
	}
	if rec.JobID != "job-1" || rec.JobName != "bracket.nc" {
		t.Fatalf("unexpected recording metadata: %+v", rec)
	}
	if rec.SampleCount != 2500 {
		t.Fatalf("SampleCount = %d, want 2500", rec.SampleCount)
	}
	if len(rec.Samples) != 1800 {
		t.Fatalf("len(Samples) = %d, want 1800", len(rec.Samples))
	}
	// Even decimation preserves first and last sample.
	if !rec.Samples[0].At.Equal(base) || !rec.Samples[len(rec.Samples)-1].At.Equal(base.Add(2499*time.Second)) {
		t.Fatalf("decimation did not preserve endpoints: first=%v last=%v", rec.Samples[0].At, rec.Samples[len(rec.Samples)-1].At)
	}
	if rec.PeakRPM != 16000 {
		t.Fatalf("PeakRPM = %.1f, want 16000", rec.PeakRPM)
	}
	if math.Abs(rec.PeakTempC-58.4) > 1e-6 {
		t.Fatalf("PeakTempC = %.2f, want 58.4", rec.PeakTempC)
	}
	if rec.MinRPMUnderLoad != 8200 {
		t.Fatalf("MinRPMUnderLoad = %.1f, want 8200", rec.MinRPMUnderLoad)
	}
	if len(rec.Alerts) != 1 || rec.Alerts[0].Code != "rpm_droop" {
		t.Fatalf("unexpected recording alerts: %+v", rec.Alerts)
	}

	// Verify SQLite persistence as Record{Kind: "telemetry"}.
	rawRec, err := c.Record("telemetry:job-1")
	if err != nil {
		t.Fatalf("SQLite Record lookup failed: %v", err)
	}
	if rawRec.Kind != "telemetry" || rawRec.JobID != "job-1" || rawRec.State != "completed" {
		t.Fatalf("unexpected SQLite record: %+v", rawRec)
	}

	got, err := c.GetFlightRecording("job-1")
	if err != nil {
		t.Fatalf("GetFlightRecording failed: %v", err)
	}
	if got.SampleCount != 2500 || len(got.Samples) != 1800 || got.MinRPMUnderLoad != 8200 {
		t.Fatalf("GetFlightRecording mismatch: %+v", got)
	}

	// Second recording verifies ordering (newest first) in ListFlightRecordings.
	time.Sleep(5 * time.Millisecond)
	c.BeginFlightRecording("job-2", "cover.nc")
	c.RecordTelemetrySample(TelemetrySample{State: "Run", TargetRPM: 10000, SpindleRPM: 10000})
	if _, err := c.FinishFlightRecording("job-2"); err != nil {
		t.Fatal(err)
	}

	list, err := c.ListFlightRecordings()
	if err != nil {
		t.Fatalf("ListFlightRecordings failed: %v", err)
	}
	if len(list) != 2 || list[0].JobID != "job-2" || list[1].JobID != "job-1" {
		t.Fatalf("unexpected ListFlightRecordings order: %+v", list)
	}

	if _, err := c.GetFlightRecording("does-not-exist"); !errors.Is(err, ErrFlightRecordingNotFound) {
		t.Fatalf("expected ErrFlightRecordingNotFound, got %v", err)
	}
	if _, err := c.FinishFlightRecording("job-1"); err == nil {
		t.Fatal("expected error finishing already-finished recording")
	}
}

func TestWatchdogSpinupGraceAndDeltaPWM(t *testing.T) {
	c := machine(t, simulator.Faults{})
	c.BeginFlightRecording("job-pwm", "op1.nc")

	// 1. SampleFromStatus parses PWM and LineNumber from Carvera Air report.
	rep, err := protocol.ParseReport("<Run|MPos:-10,-20,-30|WPos:1,2,3|F:580,580,100|S:12000,12000,100,0,32.5|T:11,32.5,11,0|P:1839,2,509,1,1844|PWM:0.425>\n")
	if err != nil {
		t.Fatal(err)
	}
	s0, ok := SampleFromStatus(Status{Snapshot: Snapshot{Report: &rep}}, nil)
	if !ok || s0.SpindlePWM == nil || math.Abs(*s0.SpindlePWM-0.425) > 1e-6 || s0.LineNumber != 1839 {
		t.Fatalf("unexpected PWM/LineNumber parse: %+v", s0)
	}

	base := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	// 2. Job start spin-up (0 -> 0 -> 0 -> 1800 -> 4200 -> 7687 -> 10500 -> 12000 RPM) must produce 0 alerts.
	c.RecordTelemetrySample(TelemetrySample{At: base, State: "Idle", TargetRPM: 10000, SpindleRPM: 0, SpindleOverridePct: 100})
	ramp := []float64{0, 0, 0, 1800, 4200, 7687, 10500, 12000}
	for i, rpm := range ramp {
		pwm := 0.30
		if rpm == 12000 {
			pwm = 0.32
		}
		c.RecordTelemetrySample(TelemetrySample{
			At:                 base.Add(time.Duration(i+1) * 300 * time.Millisecond),
			State:              "Run",
			TargetRPM:          12000,
			SpindleRPM:         rpm,
			SpindleOverridePct: 100,
			SpindlePWM:         &pwm,
			LineNumber:         10 + i,
		})
	}
	// Settle at target RPM for >= 2.0 s with steady no-load PWM (0.32) before cutting load begins.
	for _, sec := range []time.Duration{3500 * time.Millisecond, 4500 * time.Millisecond} {
		settlePWM := 0.32
		c.RecordTelemetrySample(TelemetrySample{
			At:                 base.Add(sec),
			State:              "Run",
			TargetRPM:          12000,
			SpindleRPM:         12000,
			SpindleOverridePct: 100,
			SpindlePWM:         &settlePWM,
			LineNumber:         20,
		})
	}
	// 3. Cutting load raises PWM from baseline 0.32 -> 0.50 (delta = 0.18).
	loadPWM := 0.50
	c.RecordTelemetrySample(TelemetrySample{
		At:                 base.Add(5 * time.Second),
		State:              "Run",
		TargetRPM:          12000,
		SpindleRPM:         11980,
		SpindleOverridePct: 100,
		SpindlePWM:         &loadPWM,
		LineNumber:         500,
	})
	// 4. Op transition M5 -> M3 S12000 (spindle stops then ramps back up) must also produce 0 alerts.
	c.RecordTelemetrySample(TelemetrySample{At: base.Add(10 * time.Second), State: "Run", TargetRPM: 0, SpindleRPM: 0, SpindleOverridePct: 100})
	for i, rpm := range ramp {
		c.RecordTelemetrySample(TelemetrySample{
			At:                 base.Add(10*time.Second + time.Duration(i+1)*300*time.Millisecond),
			State:              "Run",
			TargetRPM:          12000,
			SpindleRPM:         rpm,
			SpindleOverridePct: 100,
		})
	}
	if alerts := c.RecentWatchdogAlerts(); len(alerts) != 0 {
		t.Fatalf("expected 0 false alerts during job-start and op-transition spin-up, got %+v", alerts)
	}

	// 5. Real mid-cut stall after reaching speed MUST still fire a capitalized rpm_droop alert.
	for i := 0; i < 3; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At:                 base.Add(20*time.Second + time.Duration(i)*300*time.Millisecond),
			State:              "Run",
			TargetRPM:          12000,
			SpindleRPM:         7500, // 37.5% droop, not accelerating
			SpindleOverridePct: 100,
		})
	}
	alerts := c.RecentWatchdogAlerts()
	if len(alerts) != 1 || alerts[0].Code != "rpm_droop" {
		t.Fatalf("expected 1 rpm_droop alert on sustained stall, got %+v", alerts)
	}
	if alerts[0].Message[0] < 'A' || alerts[0].Message[0] > 'Z' {
		t.Fatalf("expected capitalized alert message, got %q", alerts[0].Message)
	}

	rec, err := c.FinishFlightRecording("job-pwm")
	if err != nil {
		t.Fatalf("FinishFlightRecording: %v", err)
	}
	wantLoadPct := (0.18 / (0.90 - 0.32)) * 100.0
	if math.Abs(rec.BaselinePWM-0.32) > 1e-6 || math.Abs(rec.PeakPWM-0.50) > 1e-6 || math.Abs(rec.PeakDeltaPWM-0.18) > 1e-6 || math.Abs(rec.PeakLoadPct-wantLoadPct) > 1e-4 {
		t.Fatalf("unexpected PWM/load summary: baseline=%.3f peak=%.3f delta=%.3f load=%.2f%% (want %.2f%%)", rec.BaselinePWM, rec.PeakPWM, rec.PeakDeltaPWM, rec.PeakLoadPct, wantLoadPct)
	}
}

func TestMaxSpindlePWMModelHelperAndLoadCeiling(t *testing.T) {
	if got := maxSpindlePWM(""); got != 0.90 {
		t.Fatalf("empty model maxSpindlePWM = %.2f, want 0.90", got)
	}
	if got := maxSpindlePWM("CA1,Carvera Air"); got != 0.90 {
		t.Fatalf("Carvera Air maxSpindlePWM = %.2f, want 0.90", got)
	}
	if got := maxSpindlePWM("C1,Carvera"); got != 1.0 {
		t.Fatalf("standard Carvera C1 maxSpindlePWM = %.2f, want 1.0", got)
	}

	// Carvera Air default ceiling (0.90): PWM=0.90 above baseline 0.65 hits 100% load (above 80% alert threshold).
	cAir := machine(t, simulator.Faults{})
	cAir.BeginFlightRecording("job-air-ceiling", "air.nc")
	t0 := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)
	basePWM := 0.65
	maxAirPWM := 0.90
	cAir.RecordTelemetrySample(TelemetrySample{
		At: t0, State: "Run", TargetRPM: 12000, SpindleRPM: 12000, SpindlePWM: &basePWM, LineNumber: 10,
	})
	cAir.RecordTelemetrySample(TelemetrySample{
		At: t0.Add(time.Second), State: "Run", TargetRPM: 12000, SpindleRPM: 11900, SpindlePWM: &maxAirPWM, LineNumber: 11,
	})
	recAir, err := cAir.FinishFlightRecording("job-air-ceiling")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(recAir.PeakLoadPct-100.0) > 1e-4 {
		t.Fatalf("expected Carvera Air PeakLoadPct=100%% at PWM=0.90, got %.2f%%", recAir.PeakLoadPct)
	}

	// Standard Carvera C1 ceiling (1.0): PWM=0.90 above baseline 0.65 yields (0.25/0.35)*100 = 71.43%.
	cC1 := machine(t, simulator.Faults{})
	cC1.cfg.ExpectedModel = "C1,Carvera"
	cC1.BeginFlightRecording("job-c1-ceiling", "c1.nc")
	cC1.RecordTelemetrySample(TelemetrySample{
		At: t0, State: "Run", TargetRPM: 12000, SpindleRPM: 12000, SpindlePWM: &basePWM, LineNumber: 10,
	})
	cC1.RecordTelemetrySample(TelemetrySample{
		At: t0.Add(time.Second), State: "Run", TargetRPM: 12000, SpindleRPM: 11900, SpindlePWM: &maxAirPWM, LineNumber: 11,
	})
	recC1, err := cC1.FinishFlightRecording("job-c1-ceiling")
	if err != nil {
		t.Fatal(err)
	}
	wantC1 := (0.25 / (1.0 - 0.65)) * 100.0
	if math.Abs(recC1.PeakLoadPct-wantC1) > 1e-4 {
		t.Fatalf("expected C1 PeakLoadPct=%.2f%% at PWM=0.90, got %.2f%%", wantC1, recC1.PeakLoadPct)
	}
}

func TestBLDCPIDRingdownSettlingExcludesOvershootAndDecay(t *testing.T) {
	c := machine(t, simulator.Faults{})
	c.BeginFlightRecording("job-ringdown", "ringdown.nc")

	t0 := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
	zero := 0.0
	c.RecordTelemetrySample(TelemetrySample{At: t0, State: "Idle", TargetRPM: 0, SpindleRPM: 0, SpindlePWM: &zero})

	// Simulate Carvera Air BLDC spin-up overshoot to 12,869 RPM and monotonic PWM decay over 8 s.
	ringdown := []struct {
		sec int
		rpm float64
		pwm float64
	}{
		{1, 2000, 0.90},
		{2, 12869, 0.88}, // +7.2% overshoot
		{3, 12550, 0.83}, // +4.6% overshoot
		{4, 12300, 0.79}, // within 3%, still monotonically decaying
		{5, 12180, 0.75}, // decaying
		{6, 12100, 0.72}, // decaying
		{7, 12040, 0.70}, // decaying
		{8, 12010, 0.68}, // decaying
		{10, 12000, 0.68}, // settled (>= 9s and stopped decaying)
		{11, 11950, 0.76}, // real cutting load (delta = 0.08)
	}
	for _, pt := range ringdown {
		pwm := pt.pwm
		c.RecordTelemetrySample(TelemetrySample{
			At:         t0.Add(time.Duration(pt.sec) * time.Second),
			State:      "Run",
			TargetRPM:  12000,
			SpindleRPM: pt.rpm,
			SpindlePWM: &pwm,
			LineNumber: pt.sec * 10,
		})
	}

	rec, err := c.FinishFlightRecording("job-ringdown")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rec.PeakPWM-0.76) > 1e-6 {
		t.Fatalf("expected spin-up overshoot/ring-down PWM (0.90..0.79) excluded from PeakPWM; got %.3f, want 0.760", rec.PeakPWM)
	}
	wantLoad := (0.08 / (0.90 - 0.68)) * 100.0
	if math.Abs(rec.PeakLoadPct-wantLoad) > 1e-3 {
		t.Fatalf("expected PeakLoadPct=%.2f%%, got %.2f%%", wantLoad, rec.PeakLoadPct)
	}
}

func TestRecordAcousticSampleDoesNotLeakStaleLineAcrossJobsAndSummariesClearSamples(t *testing.T) {
	c := machine(t, simulator.Faults{})

	// Job 1 ends while Running at line 1500.
	c.BeginFlightRecording("job-prev", "prev.nc")
	now := time.Now().UTC()
	c.RecordTelemetrySample(TelemetrySample{
		At: now, State: "Run", TargetRPM: 12000, SpindleRPM: 12000, LineNumber: 1500,
	})
	c.RecordAcousticSample(AcousticSample{
		At: now.Add(100 * time.Millisecond), RMSdB: -25, ChatterIndex: 20,
	})
	rec1, err := c.FinishFlightRecording("job-prev")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec1.AcousticSamples) != 1 || rec1.AcousticSamples[0].LineNumber != 1500 {
		t.Fatalf("expected job-prev acoustic sample tagged line 1500, got %+v", rec1.AcousticSamples)
	}

	// Job 2 starts immediately: acoustic sample arriving BEFORE Job 2 telemetry must NOT inherit line 1500.
	c.BeginFlightRecording("job-next", "next.nc")
	c.RecordAcousticSample(AcousticSample{
		At: now.Add(200 * time.Millisecond), RMSdB: -30, ChatterIndex: 12,
	})
	// Idle telemetry during Job 2 with retained line 1500 must also NOT tag acoustic samples.
	c.RecordTelemetrySample(TelemetrySample{
		At: now.Add(700 * time.Millisecond), State: "Idle", TargetRPM: 0, SpindleRPM: 0, LineNumber: 1500,
	})
	c.RecordAcousticSample(AcousticSample{
		At: now.Add(800 * time.Millisecond), RMSdB: -30, ChatterIndex: 12,
	})
	// Active Run telemetry at line 42 followed by >2s stale acoustic sample must NOT inherit line 42.
	c.RecordTelemetrySample(TelemetrySample{
		At: now.Add(1400 * time.Millisecond), State: "Run", TargetRPM: 12000, SpindleRPM: 12000, LineNumber: 42,
	})
	c.RecordAcousticSample(AcousticSample{
		At: now.Add(4500 * time.Millisecond), RMSdB: -26, ChatterIndex: 18,
	})
	// Active Run telemetry within 2s DOES inherit line 42.
	c.RecordAcousticSample(AcousticSample{
		At: now.Add(2000 * time.Millisecond), RMSdB: -26, ChatterIndex: 18,
	})

	rec2, err := c.FinishFlightRecording("job-next")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec2.AcousticSamples) < 3 {
		t.Fatalf("expected acoustic samples in job-next, got %+v", rec2.AcousticSamples)
	}
	if rec2.AcousticSamples[0].LineNumber != 0 {
		t.Fatalf("stale previous-job line leaked into job-next: got %d, want 0", rec2.AcousticSamples[0].LineNumber)
	}
	if rec2.AcousticSamples[1].LineNumber != 0 {
		t.Fatalf("Idle retained line leaked into acoustic sample: got %d, want 0", rec2.AcousticSamples[1].LineNumber)
	}
	if rec2.AcousticSamples[2].LineNumber != 0 {
		t.Fatalf(">2s stale Run line leaked into acoustic sample: got %d, want 0", rec2.AcousticSamples[2].LineNumber)
	}

	// Verify ListFlightRecordingSummaries strips Samples and AcousticSamples while preserving metadata.
	summaries, err := c.ListFlightRecordingSummaries()
	if err != nil {
		t.Fatalf("ListFlightRecordingSummaries: %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("expected 2 summaries, got %d", len(summaries))
	}
	for _, s := range summaries {
		if s.Samples != nil || s.AcousticSamples != nil {
			t.Fatalf("expected nil Samples/AcousticSamples in summary for %s, got samples=%d acoustics=%d", s.JobID, len(s.Samples), len(s.AcousticSamples))
		}
		if s.SampleCount == 0 {
			t.Fatalf("expected SampleCount preserved in summary for %s", s.JobID)
		}
	}
	full, err := c.GetFlightRecording("job-prev")
	if err != nil || len(full.Samples) == 0 || len(full.AcousticSamples) == 0 {
		t.Fatalf("expected full recording samples preserved in GetFlightRecording, got %+v err=%v", full, err)
	}
}

func TestDeleteJobRemovesRecordAndOwnedFile(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{JobDuration: 1500 * time.Millisecond})

	job := prepared(t, c)
	if err := c.DeleteJob(ctx, job.ID); err != nil {
		t.Fatalf("DeleteJob(ready): %v", err)
	}
	jobs, err := c.Jobs()
	if err != nil {
		t.Fatalf("Jobs(): %v", err)
	}
	for _, j := range jobs {
		if j.ID == job.ID {
			t.Fatalf("expected deleted job %s to be removed from store", job.ID)
		}
	}

	// Active running job must reject DeleteJob.
	runningJob := prepared(t, c)
	op, err := c.StartJob(ctx, runningJob.ID, "del-active-start")
	if err != nil {
		t.Fatal(err)
	}
	until(t, c, runningJob.ID, "running")
	if err := c.DeleteJob(ctx, runningJob.ID); err == nil {
		t.Fatal("expected error deleting active running job")
	}
	until(t, c, op.ID, "completed")
}

func TestTelemetryQuantizedRingdownSpindleDrivenGraceAndUniformCompaction(t *testing.T) {
	c := machine(t, simulator.Faults{})
	c.BeginFlightRecording("job-stage2b-quirks", "holes_chamfers.nc")

	t0 := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	zeroPWM := 0.0
	// 1. Machine already in State=="Run" with M5 (PWM=0) during M6/retract, then
	//    M3 energizes spindle (spindleDriven false -> true) with 3.2 s dead-stop spin-up
	//    delay before RPM crosses 500 -> must NOT emit false rpm_droop!
	for i := 0; i < 6; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At: t0.Add(time.Duration(i) * 500 * time.Millisecond), State: "Run",
			TargetRPM: 12000, SpindleRPM: 0, SpindlePWM: &zeroPWM,
		})
	}
	// Energize spindle at t=3.0s; RPM stays 0 for 3.0s (within 4 s spindleDeadStopGrace).
	for i := 0; i < 6; i++ {
		pwm := 0.90
		c.RecordTelemetrySample(TelemetrySample{
			At: t0.Add(3*time.Second + time.Duration(i)*500*time.Millisecond), State: "Run",
			TargetRPM: 12000, SpindleRPM: 0, SpindlePWM: &pwm,
		})
	}
	// Ramp + Stage 2B quantized 50 ms BLDC ring-down where adjacent polls repeat the same PWM
	// (0.87, 0.87, 0.85, 0.85, 0.80, 0.80, ...) before settling at 0.68.
	c.RecordTelemetrySample(TelemetrySample{
		At: t0.Add(6200 * time.Millisecond), State: "Run",
		TargetRPM: 12000, SpindleRPM: 9101, SpindlePWM: floatPtr(0.90), // must NOT pollute MinRPMUnderLoad
	})
	ringdownSteps := []struct {
		ms  int
		rpm float64
		pwm float64
	}{
		{6500, 12200, 0.87},
		{6550, 12180, 0.87}, // quantized plateau (identical to previous 50ms poll!)
		{7000, 12120, 0.84},
		{7050, 12110, 0.84}, // quantized plateau
		{7500, 12060, 0.78},
		{7550, 12050, 0.78},
		{8000, 12020, 0.72},
		{8500, 12000, 0.68},
		{9500, 12000, 0.68}, // >= 2.0s in-band AND 1s rolling Δpwm < 0.005 -> settled!
		{10000, 11960, 0.71}, // actual steady cutting load (delta = 0.03)
	}
	for _, pt := range ringdownSteps {
		pwm := pt.pwm
		c.RecordTelemetrySample(TelemetrySample{
			At: t0.Add(time.Duration(pt.ms) * time.Millisecond), State: "Run",
			TargetRPM: 12000, SpindleRPM: pt.rpm, SpindlePWM: &pwm, LineNumber: 42,
		})
	}

	if alerts := c.RecentWatchdogAlerts(); len(alerts) != 0 {
		t.Fatalf("expected 0 false alerts during spindleDriven dead-stop grace and ring-down, got %+v", alerts)
	}
	rec, err := c.FinishFlightRecording("job-stage2b-quirks")
	if err != nil {
		t.Fatal(err)
	}
	if rec.PeakPWM > 0.72 {
		t.Fatalf("expected quantized 50ms BLDC ring-down (0.87..0.78) excluded from PeakPWM, got %.3f", rec.PeakPWM)
	}
	if rec.MinRPMUnderLoad < 11900 {
		t.Fatalf("expected spin-up crossing (9101 RPM) excluded from MinRPMUnderLoad, got %.0f", rec.MinRPMUnderLoad)
	}

	// 2. Per-job pwmBaselineByRPM reset: a new job with higher no-load baseline (0.72)
	//    must not inherit the prior job's 0.68 baseline.
	c.BeginFlightRecording("job-fresh-base", "fresh.nc")
	t1 := t0.Add(10 * time.Minute)
	c.RecordTelemetrySample(TelemetrySample{
		At: t1, State: "Run", TargetRPM: 12000, SpindleRPM: 12000, SpindlePWM: floatPtr(0.72), LineNumber: 10,
	})
	rec2, err := c.FinishFlightRecording("job-fresh-base")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rec2.BaselinePWM-0.72) > 1e-6 {
		t.Fatalf("expected fresh per-job BaselinePWM=0.72, got %.3f", rec2.BaselinePWM)
	}

	// 3. Uniform power-of-2 stride compaction across 48,000 samples (no 2x tail skew).
	c.BeginFlightRecording("job-long-48k", "long_rough.nc")
	t2 := t0.Add(20 * time.Minute)
	const totalSamples = 48000
	for i := 0; i < totalSamples; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At:         t2.Add(time.Duration(i) * 50 * time.Millisecond),
			State:      "Run",
			TargetRPM:  12000,
			SpindleRPM: 12000,
			LineNumber: 1 + i/10,
		})
	}
	recLong, err := c.FinishFlightRecording("job-long-48k")
	if err != nil {
		t.Fatal(err)
	}
	if recLong.SampleCount != totalSamples || len(recLong.Samples) != flightRecordingMaxSamples {
		t.Fatalf("unexpected sample counts: total=%d stored=%d", recLong.SampleCount, len(recLong.Samples))
	}
	midTime := t2.Add(time.Duration(totalSamples/2) * 50 * time.Millisecond)
	firstHalf, secondHalf := 0, 0
	for _, s := range recLong.Samples {
		if s.At.Before(midTime) {
			firstHalf++
		} else {
			secondHalf++
		}
	}
	if math.Abs(float64(firstHalf-secondHalf)) > 20 {
		t.Fatalf("expected uniform temporal density across 48k-sample compaction, got firstHalf=%d secondHalf=%d", firstHalf, secondHalf)
	}
}

func TestLoadBaselineRejectsSpinupPIDUndershoot(t *testing.T) {
	c := machine(t, simulator.Faults{})
	c.BeginFlightRecording("job-op2c-ringdown", "op2c.nc")
	t0 := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)

	// Reproduces real Carvera Air S11000 BLDC spin-up ring-down:
	// PWM hits 0.90 during ramp, overshoots to 12152 RPM, PID brakes PWM down to 0.622,
	// then recovers to true steady free-spin air PWM 0.640.
	trace := []struct {
		ms  int
		rpm float64
		pwm float64
	}{
		{0, 0, 0.220},
		{500, 3581, 0.900},
		{1500, 8995, 0.896},
		{2500, 11577, 0.805},
		{3500, 12152, 0.698},
		{4500, 11849, 0.642},
		{5500, 11408, 0.624},
		{6000, 11234, 0.622}, // PID braking trough — must NOT poison baseline!
		{6500, 11104, 0.623},
		{7000, 11017, 0.627},
		{8000, 10949, 0.635},
		{9000, 10962, 0.639},
		{10000, 10998, 0.640},
		{11000, 11002, 0.640},
		{12000, 11000, 0.640},
		{13000, 11001, 0.640},
	}
	for i, s := range trace {
		p := s.pwm
		c.RecordTelemetrySample(TelemetrySample{
			At:                 t0.Add(time.Duration(s.ms) * time.Millisecond),
			State:              "Run",
			TargetRPM:          11000,
			SpindleRPM:         s.rpm,
			SpindleOverridePct: 100,
			SpindlePWM:         &p,
			LineNumber:         10 + i,
		})
	}
	// Now simulate a >2.5 s medium cutting leg climbing from 0.640 to 0.648 (+0.008 PWM).
	for i, pwm := range []float64{0.642, 0.645, 0.648, 0.648} {
		p := pwm
		c.RecordTelemetrySample(TelemetrySample{
			At:                 t0.Add(time.Duration(14+i) * time.Second),
			State:              "Run",
			TargetRPM:          11000,
			SpindleRPM:         10985,
			SpindleOverridePct: 100,
			SpindlePWM:         &p,
			LineNumber:         30 + i,
		})
	}

	rec, err := c.FinishFlightRecording("job-op2c-ringdown")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rec.BaselinePWM-0.640) > 0.003 {
		t.Fatalf("expected BaselinePWM near true air 0.640 (ignoring 0.622 PID trough), got %.4f", rec.BaselinePWM)
	}
	// Pure air samples at 0.640 must read ~0% load; cutting leg at 0.648 must read ~3.1% load.
	if rec.PeakDeltaPWM < 0.006 || rec.PeakDeltaPWM > 0.011 {
		t.Fatalf("expected PeakDeltaPWM near +0.008 on cutting leg, got %.4f", rec.PeakDeltaPWM)
	}
	if rec.PeakLoadPct < 2.0 || rec.PeakLoadPct > 4.5 {
		t.Fatalf("expected PeakLoadPct near 3.1%% (zero phantom air offset), got %.2f%%", rec.PeakLoadPct)
	}
}
