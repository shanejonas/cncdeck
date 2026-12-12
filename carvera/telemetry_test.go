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
	// 3. Cutting load raises PWM from baseline 0.32 -> 0.50 (delta = 0.18).
	loadPWM := 0.50
	c.RecordTelemetrySample(TelemetrySample{
		At:                 base.Add(4 * time.Second),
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
	wantLoadPct := (0.18 / (1.0 - 0.32)) * 100.0
	if math.Abs(rec.BaselinePWM-0.32) > 1e-6 || math.Abs(rec.PeakPWM-0.50) > 1e-6 || math.Abs(rec.PeakDeltaPWM-0.18) > 1e-6 || math.Abs(rec.PeakLoadPct-wantLoadPct) > 1e-4 {
		t.Fatalf("unexpected PWM/load summary: baseline=%.3f peak=%.3f delta=%.3f load=%.2f%% (want %.2f%%)", rec.BaselinePWM, rec.PeakPWM, rec.PeakDeltaPWM, rec.PeakLoadPct, wantLoadPct)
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
