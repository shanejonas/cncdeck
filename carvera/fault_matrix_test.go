package carvera

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cncdeck/gcode"
	"cncdeck/protocol"
	"cncdeck/simulator"
	"cncdeck/workspace"
)

func waitForReconnectIdle(t *testing.T, c *Controller, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		st, err := c.Refresh(ctx)
		cancel()
		if err == nil && st.Connected && st.Report != nil && st.Report.State == "Idle" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func assertNoG10Sent(t *testing.T, cmds []string) {
	t.Helper()
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd, "G10 ") {
			t.Fatalf("unexpected WCS write command sent during faulted probe: %q", cmd)
		}
	}
}

func TestProbingFaultMatrix(t *testing.T) {
	ctx := context.Background()
	faultModes := []string{"no-contact", "triggered", "malformed", "disconnect"}

	for _, mode := range faultModes {
		t.Run(mode, func(t *testing.T) {
			t.Run("general_probe_z_surface_xy_corner_bore_center", func(t *testing.T) {
				routines := []struct {
					name string
					spec GeneralProbeSpec
					pos  [3]float64
				}{
					{
						name: "z_surface",
						spec: GeneralProbeSpec{
							Routine:          "z_surface",
							WCS:              "G55",
							SetOrigin:        true,
							SearchDistanceMM: 15,
							ClearanceMM:      5,
							FeedMMMin:        60,
						},
						pos: [3]float64{-60, -50, -15},
					},
					{
						name: "xy_corner",
						spec: GeneralProbeSpec{
							Routine:          "xy_corner",
							Corner:           "front_left",
							WCS:              "G56",
							SetOrigin:        true,
							SearchDistanceMM: 15,
							ClearanceMM:      5,
							ProbeDepthMM:     4,
							FeedMMMin:        60,
						},
						pos: [3]float64{-60, -50, -15},
					},
					{
						name: "bore_center",
						spec: GeneralProbeSpec{
							Routine:            "bore_center",
							WCS:                "G57",
							SetOrigin:          true,
							ExpectedDiameterMM: 20,
							SearchDistanceMM:   15,
							ClearanceMM:        5,
							FeedMMMin:          60,
						},
						pos: [3]float64{-80, -60, -25},
					},
				}

				for _, tc := range routines {
					t.Run(tc.name, func(t *testing.T) {
						c, sim := openMachiningController(t, simulator.Faults{
							ToolNumber:  intPtr(999990),
							ToolOffset:  floatPtr(0),
							ProbeDelay:  5 * time.Millisecond,
							MotionDelay: 5 * time.Millisecond,
							Probe:       mode,
						})
						sim.SetPosition(tc.pos)

						review, err := c.ReviewGeneralProbe(ctx, tc.spec)
						if err != nil {
							t.Fatalf("ReviewGeneralProbe(%s) failed: %v", tc.name, err)
						}
						rec, err := c.RunGeneralProbe(ctx, review.ID, true)
						if err != nil {
							t.Fatalf("RunGeneralProbe(%s) returned storage error: %v", tc.name, err)
						}
						if rec.State != "failed" && rec.State != "unknown" {
							t.Fatalf("expected failed/unknown record state for %s under %s, got %+v", tc.name, mode, rec)
						}
						if rec.Error == "" {
							t.Fatalf("expected non-empty record error for %s under %s", tc.name, mode)
						}

						// Verify ZERO G10 commands were sent and WCS remains zeroed.
						assertNoG10Sent(t, sim.Commands())
						if mode == "disconnect" {
							waitForReconnectIdle(t, c, 3*time.Second)
						}
						tools, err := c.InspectTools(ctx)
						if err != nil {
							t.Fatalf("InspectTools after %s/%s failed: %v", mode, tc.name, err)
						}
						off := tools.Offsets[tc.spec.WCS]
						if len(off) >= 3 && (off[0] != 0 || off[1] != 0 || off[2] != 0) {
							t.Fatalf("WCS %s was corrupted after faulted probe: %v", tc.spec.WCS, off)
						}
					})
				}
			})

			t.Run("probe_calibration_preserves_prior_state", func(t *testing.T) {
				c, sim := openMachiningController(t, simulator.Faults{
					ToolNumber:  intPtr(999990),
					ToolOffset:  floatPtr(0),
					ProbeDelay:  5 * time.Millisecond,
					MotionDelay: 5 * time.Millisecond,
					Probe:       mode,
				})
				sim.SetPosition([3]float64{-80, -60, -25})

				seed := ProbeCalibration{
					CalibratedBallDiameterMM: 1.98,
					EffectiveBallXMM:         1.98,
					EffectiveBallYMM:         1.98,
					XRunoutOffsetMM:          -0.01,
					YRunoutOffsetMM:          -0.01,
					MeasuredSpanXMM:          18.02,
					MeasuredSpanYMM:          18.02,
					ReferenceKind:            "manual",
				}
				if err := c.SaveProbeCalibration(seed); err != nil {
					t.Fatalf("SaveProbeCalibration seed failed: %v", err)
				}

				_, err := c.CalibrateProbe(ctx, ProbeCalibrationSpec{
					ReferenceKind:         "ring",
					KnownXMM:              20.0,
					KnownYMM:              20.0,
					NominalBallDiameterMM: 2.0,
					SearchMM:              15.0,
					ClearanceMM:           5.0,
					FeedMMMin:             30.0,
				}, true)
				if err == nil {
					t.Fatalf("expected CalibrateProbe error under %s", mode)
				}

				loaded, err := c.GetProbeCalibration()
				if err != nil {
					t.Fatalf("GetProbeCalibration failed: %v", err)
				}
				if math.Abs(loaded.CalibratedBallDiameterMM-1.98) > 1e-6 || loaded.ReferenceKind != "manual" {
					t.Fatalf("persisted calibration was corrupted under %s: %+v", mode, loaded)
				}
			})

			t.Run("stock_angle_preserves_wcs", func(t *testing.T) {
				c, sim := openMachiningController(t, simulator.Faults{
					ToolNumber:  intPtr(999990),
					ToolOffset:  floatPtr(0),
					ProbeDelay:  5 * time.Millisecond,
					MotionDelay: 5 * time.Millisecond,
					Probe:       mode,
				})
				sim.SetPosition([3]float64{-90, -70, -25})

				_, err := c.ProbeStockAngle(ctx, StockAngleSpec{
					WCS:           "G54",
					Edge:          "front_y",
					SpanMM:        20,
					SearchMM:      10,
					FeedMMMin:     30,
					ApplyRotation: true,
				}, true)
				if err == nil {
					t.Fatalf("expected ProbeStockAngle error under %s", mode)
				}
				assertNoG10Sent(t, sim.Commands())
			})

			t.Run("fai_plan_reports_failure", func(t *testing.T) {
				c, sim := openMachiningController(t, simulator.Faults{
					ToolNumber:  intPtr(999990),
					ToolOffset:  floatPtr(0),
					ProbeDelay:  5 * time.Millisecond,
					MotionDelay: 5 * time.Millisecond,
					Probe:       mode,
				})
				sim.SetPosition([3]float64{-80, -60, -25})

				plan := FAIPlan{
					Name: "Fault Matrix FAI",
					Features: []FAIFeatureSpec{
						{
							ID:               "feat-z",
							Name:             "Top Z",
							Kind:             "surface_z",
							NominalMM:        0,
							TolerancePlusMM:  0.1,
							ToleranceMinusMM: 0.1,
							ProbeSpec: GeneralProbeSpec{
								Routine:          "z_surface",
								WCS:              "G54",
								SearchDistanceMM: 15,
								ClearanceMM:      5,
								FeedMMMin:        60,
							},
						},
						{
							ID:               "feat-bore",
							Name:             "Center Bore",
							Kind:             "bore_diameter",
							NominalMM:        20.0,
							TolerancePlusMM:  0.05,
							ToleranceMinusMM: 0.05,
							ProbeSpec: GeneralProbeSpec{
								Routine:            "bore_center",
								WCS:                "G54",
								ExpectedDiameterMM: 20.0,
								SearchDistanceMM:   15,
								ClearanceMM:        5,
								FeedMMMin:          60,
							},
						},
					},
				}

				report, err := c.RunFAIPlan(ctx, plan, true)
				if mode == "disconnect" {
					if err == nil {
						t.Fatal("expected non-nil error from RunFAIPlan under disconnect")
					}
				}
				if report.Passed {
					t.Fatalf("expected FAI report Passed=false under %s, got %+v", mode, report)
				}
				if report.PassCount != 0 || report.FailCount == 0 {
					t.Fatalf("expected PassCount=0 FailCount>0 under %s, got %+v", mode, report)
				}
				for _, f := range report.Features {
					if f.Pass || f.Error == "" {
						t.Fatalf("expected feature failure with error under %s, got %+v", mode, f)
					}
				}
				assertNoG10Sent(t, sim.Commands())
			})

			t.Run("surface_map_does_not_publish_corrupt_grid", func(t *testing.T) {
				c, sim := openMachiningController(t, simulator.Faults{
					ToolNumber:  intPtr(999990),
					ToolOffset:  floatPtr(0),
					ProbeDelay:  5 * time.Millisecond,
					MotionDelay: 5 * time.Millisecond,
					Probe:       mode,
				})
				sim.SetPosition([3]float64{-60, -60, -10})

				review, err := c.ReviewSurfaceMap(ctx, SurfaceMapSpec{
					WCS:            "G54",
					OriginX:        -60,
					OriginY:        -60,
					WidthX:         20,
					HeightY:        20,
					NX:             2,
					NY:             2,
					ClearanceZMM:   3,
					SearchDepthMM:  5,
					FeedMMMin:      60,
					ReferenceZMode: "origin",
				})
				if err != nil {
					t.Fatalf("ReviewSurfaceMap failed: %v", err)
				}
				rec, err := c.RunSurfaceMap(ctx, review.ID, true)
				if err != nil {
					t.Fatalf("RunSurfaceMap returned storage error: %v", err)
				}
				if rec.State != "failed" && rec.State != "unknown" {
					t.Fatalf("expected failed/unknown surface map record under %s, got %+v", mode, rec)
				}
				if rec.Error == "" {
					t.Fatalf("expected error detail on failed surface map under %s", mode)
				}
				if _, err := c.GetSurfaceMap(review.ID); !errors.Is(err, ErrSurfaceMapNotFound) {
					t.Fatalf("failed surface map should not be retrievable via GetSurfaceMap, got err=%v", err)
				}
			})
		})
	}
}

func TestSafetyInterlocksBlockMotion(t *testing.T) {
	ctx := context.Background()

	t.Run("OpenCover blocks cutting while allowing spindle-off probing and arming", func(t *testing.T) {
		c := machine(t, simulator.Faults{OpenCover: true})
		r, err := c.Readiness(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r.CuttingAllowed || r.LidClosed == nil || *r.LidClosed {
			t.Fatalf("expected CuttingAllowed=false LidClosed=false with OpenCover, got %+v", r)
		}
		if !slices.Contains(r.Blockers, "Motion session is not armed.") {
			t.Fatalf("expected unarmed blocker, got %v", r.Blockers)
		}
		if _, err := c.ArmMotion(ctx); err != nil {
			t.Fatalf("expected ArmMotion to succeed for spindle-off moves with OpenCover=true, got %v", err)
		}
		rArmed, err := c.Readiness(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !rArmed.MotionAllowed || rArmed.CuttingAllowed {
			t.Fatalf("expected MotionAllowed=true CuttingAllowed=false when armed with OpenCover, got %+v", rArmed)
		}
	})

	t.Run("EmergencyStop blocks readiness arming manual jog home and alarm clear", func(t *testing.T) {
		cSim := machine(t, simulator.Faults{EmergencyStop: true})
		r, err := cSim.Readiness(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r.MotionAllowed || r.Diagnostic == nil || r.Diagnostic.EmergencyStop == nil || !*r.Diagnostic.EmergencyStop {
			t.Fatalf("expected EmergencyStop active and MotionAllowed=false, got %+v", r)
		}
		if !slices.Contains(r.Blockers, "Emergency-stop input must be clear.") {
			t.Fatalf("expected E-stop blocker, got %v", r.Blockers)
		}
		if _, err := cSim.ArmMotion(ctx); err == nil {
			t.Fatal("expected ArmMotion to fail with EmergencyStop=true")
		}

		// Machining controller: save profile first, then verify Manual jog/home/clear-alarm are blocked.
		cMach, sim := openMachiningController(t, simulator.Faults{
			EmergencyStop: true,
			ToolNumber:    intPtr(1),
			ToolOffset:    floatPtr(0),
			MotionDelay:   10 * time.Millisecond,
		})
		cfgSnap, err := cMach.BackupConfiguration(ctx)
		if err != nil {
			t.Fatalf("BackupConfiguration failed: %v", err)
		}
		if _, err := cMach.SaveProfile(ctx, cfgSnap.ID); err != nil {
			t.Fatalf("SaveProfile failed: %v", err)
		}
		if _, err := cMach.Manual(ctx, "jog", ManualRequest{Axis: "X", Distance: -2, Confirmed: true}, "estop-jog"); err == nil {
			t.Fatal("expected Manual jog to fail while E-stop active")
		}
		if _, err := cMach.Manual(ctx, "home", ManualRequest{Confirmed: true}, "estop-home"); err == nil {
			t.Fatal("expected Manual home to fail while E-stop active")
		}

		// Trigger Alarm via halt, verify clear-alarm is blocked while E-stop active, then succeeds once cleared.
		if _, err := cMach.Control(ctx, "halt"); err != nil {
			t.Fatalf("Control(halt) failed: %v", err)
		}
		time.Sleep(40 * time.Millisecond)
		if _, err := cMach.Manual(ctx, "clear-alarm", ManualRequest{Confirmed: true}, "estop-clear"); err == nil {
			t.Fatal("expected Manual clear-alarm to fail while E-stop active")
		}

		// Clear E-stop fault and verify Manual clear-alarm, home, jog, ext, and PrepareTool/CalibrateTool work cleanly.
		sim.SetFaults(simulator.Faults{
			Version:       "2.2.0c",
			EmergencyStop: false,
			ToolNumber:    intPtr(1),
			ToolOffset:    floatPtr(-10.0),
			StockFixture:  &simulator.StockFixture{Min: [2]float64{-120, -100}, Max: [2]float64{-20, -20}, Top: -20},
			MotionDelay:   10 * time.Millisecond,
		})
		clearRec, err := cMach.Manual(ctx, "clear-alarm", ManualRequest{Confirmed: true}, "clear-ok")
		if err != nil {
			t.Fatalf("Manual clear-alarm failed after E-stop released: %v", err)
		}
		until(t, cMach, clearRec.ID, "completed")

		homeRec, err := cMach.Manual(ctx, "home", ManualRequest{Confirmed: true}, "home-ok")
		if err != nil {
			t.Fatalf("Manual home failed: %v", err)
		}
		until(t, cMach, homeRec.ID, "completed")

		sim.SetPosition([3]float64{-50, -50, -10})
		jogRec, err := cMach.Manual(ctx, "jog", ManualRequest{Axis: "X", Distance: -2, Confirmed: true}, "jog-ok")
		if err != nil {
			t.Fatalf("Manual jog failed: %v", err)
		}
		until(t, cMach, jogRec.ID, "completed")

		extOn := true
		extRec, err := cMach.Manual(ctx, "ext", ManualRequest{Enabled: &extOn, Confirmed: true}, "ext-ok")
		if err != nil {
			t.Fatalf("Manual ext failed: %v", err)
		}
		until(t, cMach, extRec.ID, "completed")

		// CalibrateTool on active tool T1 and PrepareTool to T3 with ConfirmCutter
		calRec, err := cMach.CalibrateTool(ctx, 1, true)
		if err != nil {
			t.Fatalf("CalibrateTool(1) failed: %v", err)
		}
		until(t, cMach, calRec.ID, "completed")

		prepRec, err := cMach.PrepareTool(ctx, 3, true)
		if err != nil {
			t.Fatalf("PrepareTool(3) failed: %v", err)
		}
		until(t, cMach, prepRec.ID, "tool_change_wait")
		if res, err := cMach.ConfirmCutter(ctx, true); err != nil || !res["accepted"] {
			t.Fatalf("ConfirmCutter failed: res=%+v err=%v", res, err)
		}
		until(t, cMach, prepRec.ID, "completed")
	})

	t.Run("Unhomed blocks move job start and probing until homed", func(t *testing.T) {
		c := machine(t, simulator.Faults{
			Unhomed:     true,
			ToolNumber:  intPtr(999990),
			ToolOffset:  floatPtr(0),
			MotionDelay: 10 * time.Millisecond,
		})
		r, err := c.Readiness(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r.MotionAllowed || r.Homed == nil || *r.Homed {
			t.Fatalf("expected Homed=false MotionAllowed=false, got %+v", r)
		}
		if !slices.Contains(r.Blockers, "XYZ homing is unconfirmed") {
			t.Fatalf("expected XYZ homing blocker, got %v", r.Blockers)
		}

		// Arming is allowed before homing so Home() can execute, but Move() remains blocked.
		if _, err := c.ArmMotion(ctx); err != nil {
			t.Fatalf("ArmMotion when unhomed failed: %v", err)
		}
		minLim, maxLim := -200.0, 50.0
		if _, err := c.Move(ctx, MoveSpec{
			Axis: "X", Distance: -1, Feed: 100, Units: "mm", CoordinateFrame: "machine",
			Minimum: &minLim, Maximum: &maxLim,
		}, "unhomed-move"); err == nil {
			t.Fatal("expected Move to fail while unhomed")
		}

		// Probing and surface map review are blocked while unhomed.
		if _, err := c.ReviewGeneralProbe(ctx, GeneralProbeSpec{Routine: "z_surface", WCS: "G54"}); err == nil {
			t.Fatal("expected ReviewGeneralProbe to fail while unhomed")
		}
		if _, err := c.CalibrateProbe(ctx, ProbeCalibrationSpec{ReferenceKind: "ring", KnownXMM: 20, KnownYMM: 20, SearchMM: 15}, true); err == nil {
			t.Fatal("expected CalibrateProbe to fail while unhomed")
		}
		if _, err := c.ReviewSurfaceMap(ctx, SurfaceMapSpec{WCS: "G54", WidthX: 10, HeightY: 10, NX: 2, NY: 2}); err == nil {
			t.Fatal("expected ReviewSurfaceMap to fail while unhomed")
		}

		// Job start fails while unhomed.
		job := prepared(t, c)
		startOp, err := c.StartJob(ctx, job.ID, "unhomed-start")
		if err != nil {
			t.Fatalf("StartJob submission failed: %v", err)
		}
		until(t, c, startOp.ID, "failed")

		// Homing succeeds and clears the blocker.
		homeRec, err := c.Home(ctx, "unhomed-home")
		if err != nil {
			t.Fatalf("Home failed: %v", err)
		}
		until(t, c, homeRec.ID, "completed")
		r2, err := c.Readiness(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !r2.MotionAllowed || r2.Homed == nil || !*r2.Homed {
			t.Fatalf("expected MotionAllowed=true after Home, got %+v", r2)
		}
	})
}

func TestTelemetryWatchdogDroopAndOvertemp(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{JobDuration: 1500 * time.Millisecond})

	evCh, unsub, _ := c.Events.Subscribe(0)
	defer unsub()

	// 1. Configure watchdog with Action="alert", ConsecutiveSamples=3, RPMDroopPercent=25, MaxSpindleTempC=65.
	pol, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    25,
		MinTargetRPM:       3000,
		ConsecutiveSamples: 3,
		MaxSpindleTempC:    65,
		Action:             "alert",
	})
	if err != nil {
		t.Fatalf("SetWatchdogPolicy failed: %v", err)
	}
	if pol.Action != "alert" || pol.ConsecutiveSamples != 3 {
		t.Fatalf("unexpected saved watchdog policy: %+v", pol)
	}

	base := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	// Idle with 0 RPM vs 10000 target -> ZERO false triggers.
	for i := 0; i < 6; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At: base.Add(time.Duration(i) * time.Second), State: "Idle",
			SpindleRPM: 0, TargetRPM: 10000, SpindleOverridePct: 100,
		})
	}
	// Run ramp-up: 2 samples below threshold (< ConsecutiveSamples=3), then normal RPM -> ZERO false triggers.
	c.RecordTelemetrySample(TelemetrySample{At: base.Add(10 * time.Second), State: "Run", SpindleRPM: 2000, TargetRPM: 10000, SpindleOverridePct: 100})
	c.RecordTelemetrySample(TelemetrySample{At: base.Add(11 * time.Second), State: "Run", SpindleRPM: 5000, TargetRPM: 10000, SpindleOverridePct: 100})
	c.RecordTelemetrySample(TelemetrySample{At: base.Add(12 * time.Second), State: "Run", SpindleRPM: 9800, TargetRPM: 10000, SpindleOverridePct: 100})
	// Target below MinTargetRPM -> ZERO false triggers.
	for i := 0; i < 4; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At: base.Add(time.Duration(20+i) * time.Second), State: "Run",
			SpindleRPM: 500, TargetRPM: 2000, SpindleOverridePct: 100,
		})
	}
	if alerts := c.RecentWatchdogAlerts(); len(alerts) != 0 {
		t.Fatalf("expected 0 false alerts during Idle/ramp-up/low-target, got %+v", alerts)
	}

	// 2. Sustained RPM droop (3 consecutive samples at 5000 vs 10000 target = 50% droop) with Action="alert".
	for i := 0; i < 4; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At: base.Add(time.Duration(30+i) * time.Second), State: "Run",
			SpindleRPM: 5000, TargetRPM: 10000, SpindleOverridePct: 100,
		})
	}
	alerts := c.RecentWatchdogAlerts()
	if len(alerts) != 1 || alerts[0].Code != "rpm_droop" || alerts[0].ActionTaken != "alert" || alerts[0].Severity != "warning" {
		t.Fatalf("expected 1 latched rpm_droop alert, got %+v", alerts)
	}
	// Verify watchdog_alert event was published.
	gotAlertEv := false
	deadline := time.After(time.Second)
	for !gotAlertEv {
		select {
		case ev := <-evCh:
			if ev.Kind == "watchdog_alert" {
				gotAlertEv = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for watchdog_alert event")
		}
	}

	// Recover RPM to clear latch, then test Action="feed_drop_50" against live simulator.
	c.RecordTelemetrySample(TelemetrySample{At: base.Add(40 * time.Second), State: "Run", SpindleRPM: 9900, TargetRPM: 10000, SpindleOverridePct: 100})
	if _, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled: true, RPMDroopPercent: 25, MinTargetRPM: 3000, ConsecutiveSamples: 2, MaxSpindleTempC: 65, Action: "feed_drop_50",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		c.RecordTelemetrySample(TelemetrySample{
			At: base.Add(time.Duration(45+i) * time.Second), State: "Run",
			SpindleRPM: 4000, TargetRPM: 10000, SpindleOverridePct: 100,
		})
	}
	alerts = c.RecentWatchdogAlerts()
	if len(alerts) != 2 || alerts[1].ActionTaken != "feed_drop_50" || alerts[1].Severity != "critical" {
		t.Fatalf("expected feed_drop_50 critical alert, got %+v", alerts)
	}
	st, err := c.Refresh(ctx)
	if err != nil || st.Report == nil || len(st.Report.Feed) < 3 || st.Report.Feed[2] != 50 {
		t.Fatalf("expected simulator feed override to drop to 50%%, got st=%+v err=%v", st, err)
	}

	// 3. Over-temperature (72 C > 65 C) parsed from Carvera 2.2.0c status line with Action="hold".
	if _, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled: true, RPMDroopPercent: 25, MinTargetRPM: 3000, ConsecutiveSamples: 2, MaxSpindleTempC: 65, Action: "hold",
	}); err != nil {
		t.Fatal(err)
	}
	c.BeginFlightRecording("job-wd-overtemp", "hot_cut.nc")

	hotRep, err := protocol.ParseReport("<Run|MPos:-10,-20,-5,0,0|WPos:0,0,0,0,0|F:400,400,100|S:10000,10000,100,0,72.0,25.0|T:1,-15,1|P:20,50,1,1,40>\n")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		obs := base.Add(time.Duration(60+i) * time.Second)
		sample, ok := SampleFromStatus(Status{Snapshot: Snapshot{Connected: true, LastObservedAt: &obs, Report: &hotRep}}, nil)
		if !ok || sample.SpindleTempC == nil || *sample.SpindleTempC != 72.0 {
			t.Fatalf("unexpected hot SampleFromStatus: ok=%v sample=%+v", ok, sample)
		}
		c.RecordTelemetrySample(sample)
	}
	alerts = c.RecentWatchdogAlerts()
	if len(alerts) != 3 || alerts[2].Code != "spindle_overtemp" || alerts[2].ActionTaken != "hold" || alerts[2].Severity != "critical" {
		t.Fatalf("expected spindle_overtemp hold alert, got %+v", alerts)
	}
	st, err = c.Refresh(ctx)
	if err != nil || st.Report == nil || st.Report.State != "Hold" {
		t.Fatalf("expected simulator state=Hold after overtemp hold action, got %+v err=%v", st, err)
	}

	// 4. Ring buffer wrap at 1,800 samples & flight recording decimation/persistence.
	// Disable watchdog so the 2,200 bulk samples don't trigger extra holds.
	if _, err := c.SetWatchdogPolicy(WatchdogPolicy{
		Enabled: false, RPMDroopPercent: 25, MinTargetRPM: 3000, ConsecutiveSamples: 3, MaxSpindleTempC: 65, Action: "alert",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2500; i++ {
		temp := 30.0 + float64(i%20)
		c.RecordTelemetrySample(TelemetrySample{
			At:           base.Add(time.Duration(100+i) * time.Second),
			State:        "Run",
			SpindleRPM:   float64(8000 + i),
			TargetRPM:    12000,
			SpindleTempC: &temp,
		})
	}
	ring := c.RecentTelemetry(0)
	if len(ring) != 1800 {
		t.Fatalf("expected ring buffer length 1800, got %d", len(ring))
	}
	if ring[0].SpindleRPM != 8700 || ring[len(ring)-1].SpindleRPM != 10499 {
		t.Fatalf("unexpected ring buffer wrap values: first=%.0f last=%.0f", ring[0].SpindleRPM, ring[len(ring)-1].SpindleRPM)
	}

	rec, err := c.FinishFlightRecording("job-wd-overtemp")
	if err != nil {
		t.Fatalf("FinishFlightRecording failed: %v", err)
	}
	if rec.SampleCount < 2502 || len(rec.Samples) != 1800 || rec.PeakTempC != 72.0 || rec.PeakRPM != 10499 || len(rec.Alerts) != 1 {
		t.Fatalf("unexpected flight recording summary: count=%d decimated=%d peakTemp=%.1f peakRPM=%.0f alerts=%d",
			rec.SampleCount, len(rec.Samples), rec.PeakTempC, rec.PeakRPM, len(rec.Alerts))
	}
	loaded, err := c.GetFlightRecording("job-wd-overtemp")
	if err != nil || loaded.SampleCount != rec.SampleCount || len(loaded.Samples) != 1800 || len(loaded.Alerts) != 1 {
		t.Fatalf("GetFlightRecording mismatch: %+v err=%v", loaded, err)
	}
	list, err := c.ListFlightRecordings()
	if err != nil || len(list) != 1 || list[0].JobID != "job-wd-overtemp" {
		t.Fatalf("ListFlightRecordings mismatch: %+v err=%v", list, err)
	}
}

func TestEXTVacuumPolicyAndDisconnect(t *testing.T) {
	ctx := context.Background()

	t.Run("live toggle power scaling policy tool change pause and cooldown", func(t *testing.T) {
		c := machine(t, simulator.Faults{})

		// Save policy with PowerPercent=60 and CooldownSeconds=1
		saved, err := c.SetVacuumPolicy(VacuumPolicy{
			AutoEXT:               true,
			CooldownSeconds:       1,
			PauseDuringToolChange: true,
			PowerPercent:          60,
		})
		if err != nil {
			t.Fatalf("SetVacuumPolicy failed: %v", err)
		}
		if saved.PowerPercent != 60 || saved.CooldownSeconds != 1 || !saved.AutoEXT {
			t.Fatalf("unexpected saved policy: %+v", saved)
		}

		// Live ON/OFF and SSR power note
		st, err := c.SetEXTLive(ctx, true)
		if err != nil || st.EXTOn == nil || !*st.EXTOn {
			t.Fatalf("SetEXTLive(true) failed: %+v err=%v", st, err)
		}
		if !strings.Contains(st.Note, "M851 S100") {
			t.Fatalf("expected SSR M851 S100 note for PowerPercent=60, got %q", st.Note)
		}
		st, err = c.SetEXTLive(ctx, false)
		if err != nil || st.EXTOn == nil || *st.EXTOn {
			t.Fatalf("SetEXTLive(false) failed: %+v err=%v", st, err)
		}

		// Job lifecycle hooks: start -> tool wait (OFF) -> resume (ON) -> end (1s cooldown -> OFF)
		if err := c.VacuumOnJobStart(ctx); err != nil {
			t.Fatalf("VacuumOnJobStart failed: %v", err)
		}
		st, err = c.VacuumStatus(ctx)
		if err != nil || st.EXTOn == nil || !*st.EXTOn {
			t.Fatalf("expected EXT ON after VacuumOnJobStart: %+v err=%v", st, err)
		}

		if err := c.VacuumOnToolWait(ctx); err != nil {
			t.Fatalf("VacuumOnToolWait failed: %v", err)
		}
		st, err = c.VacuumStatus(ctx)
		if err != nil || st.EXTOn == nil || *st.EXTOn {
			t.Fatalf("expected EXT OFF during tool change wait: %+v err=%v", st, err)
		}

		if err := c.VacuumOnJobResume(ctx); err != nil {
			t.Fatalf("VacuumOnJobResume failed: %v", err)
		}
		st, err = c.VacuumStatus(ctx)
		if err != nil || st.EXTOn == nil || !*st.EXTOn {
			t.Fatalf("expected EXT ON after VacuumOnJobResume: %+v err=%v", st, err)
		}

		if err := c.VacuumOnJobEnd(ctx); err != nil {
			t.Fatalf("VacuumOnJobEnd failed: %v", err)
		}
		st, err = c.VacuumStatus(ctx)
		if err != nil || !st.CooldownActive || st.CooldownEndsAt == nil || st.EXTOn == nil || !*st.EXTOn {
			t.Fatalf("expected active cooldown with EXT still ON immediately after job end: %+v err=%v", st, err)
		}

		// Wait for 1-second cooldown to turn EXT off
		deadline := time.Now().Add(3 * time.Second)
		turnedOff := false
		for time.Now().Before(deadline) {
			st, err = c.VacuumStatus(ctx)
			if err == nil && !st.CooldownActive && st.EXTOn != nil && !*st.EXTOn {
				turnedOff = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !turnedOff {
			t.Fatalf("cooldown timer did not turn EXT off: %+v", st)
		}

		// CooldownSeconds=0 turns EXT off immediately
		if _, err := c.SetVacuumPolicy(VacuumPolicy{
			AutoEXT: true, CooldownSeconds: 0, PauseDuringToolChange: true, PowerPercent: 100,
		}); err != nil {
			t.Fatal(err)
		}
		if err := c.VacuumOnJobStart(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.VacuumOnJobEnd(ctx); err != nil {
			t.Fatal(err)
		}
		st, err = c.VacuumStatus(ctx)
		if err != nil || st.CooldownActive || st.EXTOn == nil || *st.EXTOn {
			t.Fatalf("expected immediate EXT OFF when CooldownSeconds=0: %+v err=%v", st, err)
		}
	})

	t.Run("abrupt controller Close during active cooldown has no hang or leak", func(t *testing.T) {
		c, err := Open(ctx, Config{
			Timeout:      2 * time.Second,
			PollInterval: time.Hour,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.SetVacuumPolicy(VacuumPolicy{
			AutoEXT:               true,
			CooldownSeconds:       60,
			PauseDuringToolChange: true,
			PowerPercent:          100,
		}); err != nil {
			c.Close()
			t.Fatal(err)
		}
		if err := c.VacuumOnJobStart(ctx); err != nil {
			c.Close()
			t.Fatal(err)
		}
		if err := c.VacuumOnJobEnd(ctx); err != nil {
			c.Close()
			t.Fatal(err)
		}
		st, err := c.VacuumStatus(ctx)
		if err != nil || !st.CooldownActive {
			c.Close()
			t.Fatalf("expected active 60s cooldown before Close, got %+v err=%v", st, err)
		}

		startClose := time.Now()
		c.Close()
		if elapsed := time.Since(startClose); elapsed > 2*time.Second {
			t.Fatalf("Close() took %v during active 60s cooldown; expected prompt cancellation", elapsed)
		}
		// Give cleanup goroutine a moment and ensure vacuumRuntimes entry was removed.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if _, ok := vacuumRuntimes.Load(c); !ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("vacuumRuntimes still contained closed controller entry")
	})
}

func TestFragmentedWireAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	c := machine(t, simulator.Faults{
		Fragment:    3,
		JobDuration: 1200 * time.Millisecond,
		MotionDelay: 10 * time.Millisecond,
	})

	program := []byte(strings.Join([]string{
		"G21 G90 G17 G54",
		"M3 S12000",
		"G0 Z10.000",
		"G0 X-10.000 Y-10.000",
		"G1 Z-1.000 F120",
		"G1 X-30.000 Y-10.000 F400",
		"G1 X-30.000 Y-30.000 F400",
		"G1 X-10.000 Y-30.000 F400",
		"G0 Z10.000",
		"M5",
		"M2",
	}, "\n") + "\n")

	if _, err := gcode.Inspect(program, gcode.Setup{}); err != nil {
		t.Fatalf("gcode.Inspect failed on initial program: %v", err)
	}

	prepOp, err := c.Prepare(ctx, "frag_part.nc", program, "frag-prep-1")
	if err != nil {
		t.Fatalf("Prepare over Fragment=3 failed: %v", err)
	}
	until(t, c, prepOp.ID, "completed")
	until(t, c, prepOp.JobID, "ready")

	startOp, err := c.StartJob(ctx, prepOp.JobID, "frag-start-1")
	if err != nil {
		t.Fatalf("StartJob over Fragment=3 failed: %v", err)
	}
	until(t, c, prepOp.JobID, "running")

	// Trigger mid-job Halt!
	if _, err := c.Control(ctx, "halt"); err != nil {
		t.Fatalf("Control(halt) failed: %v", err)
	}
	until(t, c, prepOp.JobID, "halted")
	until(t, c, startOp.ID, "halted")

	// Recover from Alarm: wait for StartJob goroutine to release ownership, clear alarm ($X), reconnect, arm, and re-home ($H).
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err = c.Command(ctx, "$X")
		if err == nil {
			break
		}
		if !errors.Is(err, ErrBusy) || time.Now().After(deadline) {
			t.Fatalf("Command($X) failed: %v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	waitForReconnectIdle(t, c, 3*time.Second)
	if _, err := c.ArmMotion(ctx); err != nil {
		t.Fatalf("ArmMotion after halt recovery failed: %v", err)
	}
	homeRec, err := c.Home(ctx, "frag-rehome-1")
	if err != nil {
		t.Fatalf("Home after halt recovery failed: %v", err)
	}
	until(t, c, homeRec.ID, "completed")

	// Build Restart-from-Line program at line 7 (G1 X-30 Y-30), verify gcode.Inspect passes.
	restartPlan, err := gcode.BuildRestartProgram(program, 7, 12.0, 150.0)
	if err != nil {
		t.Fatalf("BuildRestartProgram failed: %v", err)
	}
	restartBytes := []byte(restartPlan.Program)
	if _, err := gcode.Inspect(restartBytes, gcode.Setup{}); err != nil {
		t.Fatalf("gcode.Inspect failed on restart program: %v", err)
	}

	// Speed up simulator job duration for clean restart completion under 3-byte fragmentation.
	c.sim.SetFaults(simulator.Faults{
		Fragment:    3,
		JobDuration: 250 * time.Millisecond,
		MotionDelay: 10 * time.Millisecond,
	})
	restartPrep, err := c.Prepare(ctx, "frag_part_restart.nc", restartBytes, "frag-restart-prep")
	if err != nil {
		t.Fatalf("Prepare restart program failed: %v", err)
	}
	until(t, c, restartPrep.ID, "completed")
	until(t, c, restartPrep.JobID, "ready")

	restartStart, err := c.StartJob(ctx, restartPrep.JobID, "frag-restart-start")
	if err != nil {
		t.Fatalf("StartJob restart program failed: %v", err)
	}
	until(t, c, restartPrep.JobID, "completed")
	until(t, c, restartStart.ID, "completed")
}

func TestSQLiteRestartDurability(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "cncdeck-durability.db")
	surfaceZ := -25.0

	faults := simulator.Faults{
		ToolNumber:  intPtr(999990),
		ToolOffset:  floatPtr(0),
		ProbeDelay:  5 * time.Millisecond,
		MotionDelay: 5 * time.Millisecond,
		ProbeTargets: &simulator.ProbeTargets{
			BallRadius: 1.0,
			SurfaceZ:   &surfaceZ,
			Bore: &simulator.ProbeBore{
				Center: [2]float64{-80, -60},
				Radius: 10.0,
				TopZ:   -20.0,
			},
		},
	}

	// Mock camera endpoint serving valid JPEG bytes.
	camImg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xff, 0xd9}
	camSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(camImg)
	}))
	defer camSrv.Close()

	// Phase 1: Open controller #1 on disk SQLite DB and persist all 11 subsystems.
	c1, err := Open(ctx, Config{
		Database:        dbPath,
		Timeout:         3 * time.Second,
		PollInterval:    time.Hour,
		SimulatorFaults: faults,
	})
	if err != nil {
		t.Fatalf("Open(c1) failed: %v", err)
	}
	c1.sim.SetPosition([3]float64{-80, -60, -24})

	// 1. Tools including T8 single-form threadmill + calibration & usage
	t8In := ToolDefinition{
		Number:           8,
		Name:             "M6 Single-Form Threadmill",
		Kind:             "threadmill",
		DiameterMM:       4.2,
		FluteLengthMM:    12.0,
		StickoutMM:       26.0,
		Flutes:           3,
		CornerRadiusMM:   0.05,
		PitchMM:          1.0,
		PitchMinMM:       0.5,
		TipAngleDeg:      60.0,
		SingleForm:       true,
		HolderDiameterMM: 16.0,
		HolderLengthMM:   28.0,
		Material:         "carbide",
		Notes:            "60-deg metric single-form threadmill",
	}
	if _, err := c1.UpsertTool(t8In); err != nil {
		c1.Close()
		t.Fatalf("UpsertTool(T8) failed: %v", err)
	}
	if err := c1.RecordToolCalibration(8, -14.275); err != nil {
		c1.Close()
		t.Fatalf("RecordToolCalibration(8) failed: %v", err)
	}
	if err := c1.RecordToolUsage(8, 123.5); err != nil {
		c1.Close()
		t.Fatalf("RecordToolUsage(8) failed: %v", err)
	}

	// 2. Autonomy policy
	savedAuto, err := c1.SetAutonomy(AutonomyPolicy{
		Level:             AutonomySupervisedProbe,
		MaxAgentJogMM:     8.5,
		AllowFeedOverride: true,
		AllowMDI:          true,
		UpdatedBy:         "durability-test",
	})
	if err != nil {
		c1.Close()
		t.Fatalf("SetAutonomy failed: %v", err)
	}

	// 3. Pending & approved proposals
	pendingProp, err := c1.CreateProposal(ProposalRequest{
		Actor:   "agent-v3",
		Action:  ActionJobStart,
		Kind:    "job_start",
		Title:   "Run Op1 Roughing",
		Summary: "Pending operator signoff",
		Payload: json.RawMessage(`{"job_id":"job-pending-1"}`),
		TTL:     time.Hour,
	})
	if err != nil {
		c1.Close()
		t.Fatalf("CreateProposal(pending) failed: %v", err)
	}
	approvedSeed, err := c1.CreateProposal(ProposalRequest{
		Actor:   "agent-v3",
		Action:  ActionManualMove,
		Kind:    "manual_jog",
		Title:   "Jog X -2mm",
		Summary: "Approved jog",
		Payload: json.RawMessage(`{"axis":"X","distance_mm":-2}`),
		TTL:     time.Hour,
	})
	if err != nil {
		c1.Close()
		t.Fatalf("CreateProposal(approved) failed: %v", err)
	}
	approvedProp, err := c1.ApproveProposal(ctx, approvedSeed.ID, "operator-tim", "verified clear", func(_ context.Context, _ Proposal) (string, error) {
		return "exec-rec-42", nil
	})
	if err != nil {
		c1.Close()
		t.Fatalf("ApproveProposal failed: %v", err)
	}

	// 4. Setup sheet
	savedSheet, err := c1.SaveSetupSheet(SetupSheet{
		Name:       "CNCdeck Manifold Block",
		PartNumber: "CD-9001",
		Material:   "6061-T6",
		Notes:      "2-op vise job",
		Operations: []SetupOperation{
			{
				ID:            "op-1",
				Order:         1,
				Name:          "Op1 Top Pockets & Threads",
				Workholding:   "Low-profile vise",
				WCS:           "G54",
				StockSize:     [3]float64{100, 60, 20},
				RequiredTools: []int{1, 8},
				Status:        SetupOpPending,
			},
		},
	})
	if err != nil {
		c1.Close()
		t.Fatalf("SaveSetupSheet failed: %v", err)
	}
	savedSheet, err = c1.UpdateSetupOperation(savedSheet.ID, "op-1", SetupOpCompleted, "job-op1-99", "all bores in spec")
	if err != nil {
		c1.Close()
		t.Fatalf("UpdateSetupOperation failed: %v", err)
	}

	// 5. EXT vacuum policy
	savedVac, err := c1.SetVacuumPolicy(VacuumPolicy{
		AutoEXT:               true,
		CooldownSeconds:       25,
		PauseDuringToolChange: false,
		PowerPercent:          80,
	})
	if err != nil {
		c1.Close()
		t.Fatalf("SetVacuumPolicy failed: %v", err)
	}

	// 6. Watchdog policy + flight recording
	savedWD, err := c1.SetWatchdogPolicy(WatchdogPolicy{
		Enabled:            true,
		RPMDroopPercent:    30,
		MinTargetRPM:       4000,
		ConsecutiveSamples: 4,
		MaxSpindleTempC:    68,
		Action:             "feed_drop_50",
	})
	if err != nil {
		c1.Close()
		t.Fatalf("SetWatchdogPolicy failed: %v", err)
	}
	c1.BeginFlightRecording("job-durability-1", "op1.nc")
	c1.RecordTelemetrySample(TelemetrySample{At: time.Now().UTC(), State: "Run", SpindleRPM: 11500, TargetRPM: 12000})
	savedFlight, err := c1.FinishFlightRecording("job-durability-1")
	if err != nil {
		c1.Close()
		t.Fatalf("FinishFlightRecording failed: %v", err)
	}

	// 7. Probe calibration
	savedCal := ProbeCalibration{
		CalibratedBallDiameterMM: 1.972,
		EffectiveBallXMM:         1.970,
		EffectiveBallYMM:         1.974,
		XRunoutOffsetMM:          -0.015,
		YRunoutOffsetMM:          -0.013,
		MeasuredSpanXMM:          18.030,
		MeasuredSpanYMM:          18.026,
		ReferenceKind:            "ring",
		Notes:                    []string{"20mm ring gauge"},
	}
	if err := c1.SaveProbeCalibration(savedCal); err != nil {
		c1.Close()
		t.Fatalf("SaveProbeCalibration failed: %v", err)
	}

	// 8. FAI report
	savedFAI, err := c1.RunFAIPlan(ctx, FAIPlan{
		Name:         "Durability FAI",
		PartNumber:   "CD-9001",
		SetupSheetID: savedSheet.ID,
		JobID:        "job-op1-99",
		Features: []FAIFeatureSpec{
			{
				ID:               "fai-bore-1",
				Name:             "20mm Master Bore",
				Kind:             "bore_diameter",
				NominalMM:        20.0,
				TolerancePlusMM:  0.1,
				ToleranceMinusMM: 0.1,
				ProbeSpec: GeneralProbeSpec{
					Routine:            "bore_center",
					WCS:                "G54",
					ExpectedDiameterMM: 20.0,
					SearchDistanceMM:   15.0,
					ClearanceMM:        5.0,
					BallDiameterMM:     2.0,
					FeedMMMin:          60.0,
				},
			},
		},
	}, true)
	if err != nil || !savedFAI.Passed {
		c1.Close()
		t.Fatalf("RunFAIPlan failed: report=%+v err=%v", savedFAI, err)
	}

	// 9. Surface map (2x2 grid)
	c1.sim.SetPosition([3]float64{-60, -60, -15})
	smReview, err := c1.ReviewSurfaceMap(ctx, SurfaceMapSpec{
		WCS:            "G54",
		OriginX:        -60,
		OriginY:        -60,
		WidthX:         10,
		HeightY:        10,
		NX:             2,
		NY:             2,
		ClearanceZMM:   3,
		SearchDepthMM:  25,
		FeedMMMin:      60,
		ReferenceZMode: "mean",
	})
	if err != nil {
		c1.Close()
		t.Fatalf("ReviewSurfaceMap failed: %v", err)
	}
	// Put surfaceZ at -1.0 relative to WCS Z=0 so clearanceZ=+3 -> searchBottom=-22 hits -1.0 cleanly.
	surfaceZ = -1.0
	c1.sim.SetPosition([3]float64{-60, -60, 3})
	smReview, err = c1.ReviewSurfaceMap(ctx, SurfaceMapSpec{
		WCS:            "G54",
		OriginX:        -60,
		OriginY:        -60,
		WidthX:         10,
		HeightY:        10,
		NX:             2,
		NY:             2,
		ClearanceZMM:   3,
		SearchDepthMM:  5,
		FeedMMMin:      60,
		ReferenceZMode: "mean",
	})
	if err != nil {
		c1.Close()
		t.Fatalf("ReviewSurfaceMap(2) failed: %v", err)
	}
	smRec, err := c1.RunSurfaceMap(ctx, smReview.ID, true)
	if err != nil || smRec.State != "completed" {
		c1.Close()
		t.Fatalf("RunSurfaceMap failed: rec=%+v err=%v", smRec, err)
	}
	savedMap, err := c1.GetSurfaceMap(smReview.ID)
	if err != nil {
		c1.Close()
		t.Fatalf("GetSurfaceMap failed: %v", err)
	}

	// 10. Visual checkpoint on disk + verify 0600 file permissions
	savedCP, err := c1.CaptureVisualCheckpoint(ctx, camSrv.URL, CaptureCheckpointRequest{
		Stage:        VisionStagePreStart,
		JobID:        "job-op1-99",
		SetupSheetID: savedSheet.ID,
		OperationID:  "op-1",
		Notes:        "fixture clamps verified",
	})
	if err != nil {
		c1.Close()
		t.Fatalf("CaptureVisualCheckpoint failed: %v", err)
	}
	imgPath := filepath.Join(filepath.Dir(dbPath), "vision", savedCP.ID+".jpg")
	fi, err := os.Stat(imgPath)
	if err != nil {
		c1.Close()
		t.Fatalf("vision image missing on disk at %s: %v", imgPath, err)
	}
	if perm := fi.Mode().Perm(); perm != 0600 {
		c1.Close()
		t.Fatalf("vision image file mode = %04o, want 0600", perm)
	}

	// 11. Workspace revision
	ws, err := c1.Workspace()
	if err != nil {
		c1.Close()
		t.Fatalf("Workspace() failed: %v", err)
	}
	ws.Name = "durability-revision-setup"
	savedWS, err := c1.SaveWorkspace(ws)
	if err != nil {
		c1.Close()
		t.Fatalf("SaveWorkspace failed: %v", err)
	}
	if savedWS.Revision <= ws.Revision {
		c1.Close()
		t.Fatalf("expected workspace revision to increment: old=%d new=%d", ws.Revision, savedWS.Revision)
	}

	// Close controller #1 completely.
	c1.Close()

	// Phase 2: Reopen a brand-new controller #2 on the EXACT same SQLite DB file and assert 100% reload fidelity!
	c2, err := Open(ctx, Config{
		Database:        dbPath,
		Timeout:         3 * time.Second,
		PollInterval:    time.Hour,
		SimulatorFaults: faults,
	})
	if err != nil {
		t.Fatalf("Open(c2) failed: %v", err)
	}
	defer c2.Close()

	// Verify 1: T8 single-form threadmill
	gotT8, err := c2.GetTool(8)
	if err != nil {
		t.Fatalf("reopen GetTool(8) failed: %v", err)
	}
	if gotT8.Kind != "threadmill" || !gotT8.SingleForm || gotT8.PitchMM != 1.0 || gotT8.PitchMinMM != 0.5 ||
		gotT8.TipAngleDeg != 60.0 || gotT8.LastMeasuredTLO == nil || math.Abs(*gotT8.LastMeasuredTLO-(-14.275)) > 1e-6 ||
		gotT8.UsageSeconds != 123.5 || gotT8.JobCount != 1 {
		t.Fatalf("reopened T8 mismatch: %+v", gotT8)
	}

	// Verify 2: Autonomy policy
	gotAuto, err := c2.Autonomy()
	if err != nil {
		t.Fatalf("reopen Autonomy failed: %v", err)
	}
	if gotAuto.Level != savedAuto.Level || gotAuto.MaxAgentJogMM != savedAuto.MaxAgentJogMM ||
		gotAuto.AllowFeedOverride != savedAuto.AllowFeedOverride || gotAuto.AllowMDI != savedAuto.AllowMDI ||
		gotAuto.UpdatedBy != savedAuto.UpdatedBy {
		t.Fatalf("reopened Autonomy mismatch: got %+v want %+v", gotAuto, savedAuto)
	}

	// Verify 3: Pending & approved proposals
	gotPending, err := c2.GetProposal(pendingProp.ID)
	if err != nil || gotPending.State != ProposalPending || gotPending.Title != pendingProp.Title {
		t.Fatalf("reopened pending proposal mismatch: %+v err=%v", gotPending, err)
	}
	gotApproved, err := c2.GetProposal(approvedProp.ID)
	if err != nil || gotApproved.State != ProposalCompleted || gotApproved.ExecutionRecordID != "exec-rec-42" ||
		gotApproved.DecidedBy != "operator-tim" || gotApproved.DecisionNote != "verified clear" {
		t.Fatalf("reopened approved proposal mismatch: %+v err=%v", gotApproved, err)
	}

	// Verify 4: Setup sheet
	gotSheet, err := c2.GetSetupSheet(savedSheet.ID)
	if err != nil || gotSheet.Name != savedSheet.Name || gotSheet.PartNumber != "CD-9001" ||
		len(gotSheet.Operations) != 1 || gotSheet.Operations[0].Status != SetupOpCompleted ||
		gotSheet.Operations[0].JobID != "job-op1-99" || !slices.Equal(gotSheet.Operations[0].RequiredTools, []int{1, 8}) {
		t.Fatalf("reopened setup sheet mismatch: %+v err=%v", gotSheet, err)
	}

	// Verify 5: EXT vacuum policy
	gotVac, err := c2.VacuumPolicy()
	if err != nil || gotVac.AutoEXT != savedVac.AutoEXT || gotVac.CooldownSeconds != savedVac.CooldownSeconds ||
		gotVac.PauseDuringToolChange != savedVac.PauseDuringToolChange || gotVac.PowerPercent != savedVac.PowerPercent {
		t.Fatalf("reopened vacuum policy mismatch: got %+v want %+v", gotVac, savedVac)
	}

	// Verify 6: Watchdog policy & flight recording
	gotWD, err := c2.WatchdogPolicy()
	if err != nil || gotWD.Enabled != savedWD.Enabled || gotWD.RPMDroopPercent != savedWD.RPMDroopPercent ||
		gotWD.MinTargetRPM != savedWD.MinTargetRPM || gotWD.ConsecutiveSamples != savedWD.ConsecutiveSamples ||
		gotWD.MaxSpindleTempC != savedWD.MaxSpindleTempC || gotWD.Action != savedWD.Action {
		t.Fatalf("reopened watchdog policy mismatch: got %+v want %+v", gotWD, savedWD)
	}
	gotFlight, err := c2.GetFlightRecording(savedFlight.JobID)
	if err != nil || gotFlight.SampleCount != 1 || gotFlight.PeakRPM != 11500 {
		t.Fatalf("reopened flight recording mismatch: %+v err=%v", gotFlight, err)
	}

	// Verify 7: Probe calibration
	gotCal, err := c2.GetProbeCalibration()
	if err != nil || math.Abs(gotCal.CalibratedBallDiameterMM-savedCal.CalibratedBallDiameterMM) > 1e-6 ||
		math.Abs(gotCal.EffectiveBallXMM-savedCal.EffectiveBallXMM) > 1e-6 ||
		math.Abs(gotCal.EffectiveBallYMM-savedCal.EffectiveBallYMM) > 1e-6 ||
		gotCal.ReferenceKind != "ring" {
		t.Fatalf("reopened probe calibration mismatch: %+v err=%v", gotCal, err)
	}

	// Verify 8: FAI report
	gotFAI, err := c2.GetFAIReport(savedFAI.ID)
	if err != nil || !gotFAI.Passed || gotFAI.PassCount != 1 || len(gotFAI.Features) != 1 ||
		math.Abs(gotFAI.Features[0].MeasuredMM-20.0) > 0.01 {
		t.Fatalf("reopened FAI report mismatch: %+v err=%v", gotFAI, err)
	}

	// Verify 9: Surface map
	gotMap, err := c2.GetSurfaceMap(savedMap.ID)
	if err != nil || gotMap.NX != 2 || gotMap.NY != 2 || math.Abs(gotMap.ReferenceZ-(-1.0)) > 0.01 {
		t.Fatalf("reopened surface map mismatch: %+v err=%v", gotMap, err)
	}

	// Verify 10: Visual checkpoint metadata, bytes, and 0600 file mode
	gotCP, err := c2.GetVisualCheckpoint(savedCP.ID)
	if err != nil || gotCP.SHA256 != savedCP.SHA256 || gotCP.Bytes != len(camImg) || gotCP.Notes != "fixture clamps verified" {
		t.Fatalf("reopened visual checkpoint mismatch: %+v err=%v", gotCP, err)
	}
	gotImgBytes, gotCT, err := c2.ReadVisualCheckpointImage(savedCP.ID)
	if err != nil || gotCT != "image/jpeg" || !bytes.Equal(gotImgBytes, camImg) {
		t.Fatalf("reopened visual checkpoint image mismatch: ct=%q len=%d err=%v", gotCT, len(gotImgBytes), err)
	}
	if fi2, err := os.Stat(imgPath); err != nil || fi2.Mode().Perm() != 0600 {
		t.Fatalf("reopened vision image mode mismatch: err=%v perm=%v", err, fi2)
	}

	// Verify 11: Workspace revision & history
	gotWS, err := c2.Workspace()
	if err != nil || gotWS.Revision != savedWS.Revision || gotWS.Name != "durability-revision-setup" {
		t.Fatalf("reopened workspace mismatch: got rev=%d name=%q want rev=%d err=%v", gotWS.Revision, gotWS.Name, savedWS.Revision, err)
	}
	hist, err := c2.WorkspaceHistory()
	if err != nil || len(hist) < 1 {
		t.Fatalf("reopened workspace history missing: len=%d err=%v", len(hist), err)
	}
}

func TestStockLocateAndOriginFaultMatrix(t *testing.T) {
	ctx := context.Background()

	// Build a Machining controller with saved profile, fixed jaw reading, and clamped stock.
	setupStockController := func(t *testing.T, probeFault string) (*Controller, workspace.Setup, *simulator.Server) {
		t.Helper()
		tool, target, tlo := 999990, -1, 15.0
		f := simulator.Faults{
			Version:     "2.2.0c",
			JawStart:    &[3]float64{-2, -2, -3},
			ToolNumber:  &tool,
			TargetTool:  &target,
			ToolOffset:  &tlo,
			ProbeDelay:  5 * time.Millisecond,
			MotionDelay: 5 * time.Millisecond,
			JawFixture: &simulator.JawFixture{
				TopXY:      [2]float64{-169.765, -64.8941},
				TopZ:       -15,
				FaceAxis:   1,
				FaceSign:   1,
				FaceCenter: -72,
			},
			ConfigText: "coordinate.clearance_z -3\ncoordinate.anchor1_x -287.765\ncoordinate.anchor1_y -202.14\ncoordinate.anchor_width 15\nsoft_endstop.x_min -302\nsoft_endstop.y_min -212\nsoft_endstop.z_min -121\n",
		}
		c, sim := openMachiningController(t, f)
		setupProfile(t, c)

		s := workspace.Default()
		s.Stock.Removed = true
		s.Probe.Kind = "xyz"
		j, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "mount", Kind: "fixed", Anchor: "M6-X073-Y171"})
		if err != nil {
			t.Fatal(err)
		}
		s, err = c.SaveWorkspace(j.Setup)
		if err != nil {
			t.Fatal(err)
		}

		// Run automatic fixed-jaw indication first (overhead -> find).
		ov, err := c.ReviewJaw(ctx, s.Revision, "vise-1", "overhead", 0)
		if err != nil || ov.ID == "" {
			t.Fatalf("ReviewJaw(overhead) failed: id=%q probs=%v err=%v", ov.ID, ov.Problems, err)
		}
		if rec, err := c.RunJawSweep(ctx, ov.ID, true); err != nil || rec.State != "completed" {
			t.Fatalf("RunJawSweep(overhead) failed: state=%s err=%v (%s)", rec.State, err, rec.Error)
		}
		find, err := c.ReviewJaw(ctx, s.Revision, "vise-1", "find", 0)
		if err != nil || find.ID == "" {
			t.Fatalf("ReviewJaw(find) failed: id=%q probs=%v err=%v", find.ID, find.Problems, err)
		}
		if rec, err := c.RunJawSweep(ctx, find.ID, true); err != nil || rec.State != "completed" {
			t.Fatalf("RunJawSweep(find) failed: state=%s err=%v (%s)", rec.State, err, rec.Error)
		}

		// Place 10mm-tall stock and fit adjustable jaw.
		s.Stock.Size[2] = 10
		prevStock, err := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: "vise-1", Action: "place-stock"})
		if err != nil {
			t.Fatal(err)
		}
		s = prevStock.Setup
		adj, err := workspace.SearchJaws(workspace.JawSearch{Setup: s, ViseID: "vise-1", Mode: "adjustable", StockSize: s.Stock.Size})
		if err != nil || len(adj.Candidates) == 0 {
			t.Fatalf("SearchJaws failed: %v %v", err, adj.Problems)
		}
		s.Vises[0].Jaws.Adjustable = adj.Candidates[0].Adjustable
		s, err = c.SaveWorkspace(s)
		if err != nil {
			t.Fatal(err)
		}

		// Park at overhead clearance Z, enable StockFixture for M493.4 travel window, then compute exact bounds.
		sim.SetPosition([3]float64{-2, -2, -3})
		f.JawFixture = nil
		f.StockFixture = &simulator.StockFixture{Min: [2]float64{-250, -150}, Max: [2]float64{-50, -50}, Top: -30}
		sim.SetFaults(f)
		revCheck, err := c.ReviewStock(ctx, s.Revision)
		if err != nil {
			t.Fatalf("ReviewStock pre-check failed: %v", err)
		}
		box := workspace.StockBox(s.Stock)
		box.Pose = workspace.Pose{Position: revCheck.Plate.Apply(box.Pose.Position), Yaw: revCheck.Plate.Yaw + s.Stock.Pose.Yaw}
		lo, hi := box.Bounds()
		f.Probe = probeFault
		f.StockFixture = &simulator.StockFixture{
			Min: [2]float64{lo[0] - revCheck.Radius, lo[1] - revCheck.Radius},
			Max: [2]float64{hi[0] + revCheck.Radius, hi[1] + revCheck.Radius},
			Top: hi[2] + revCheck.Radius,
		}
		sim.SetFaults(f)
		return c, s, sim
	}

	t.Run("no-contact fault fails cleanly without setting G54", func(t *testing.T) {
		c, s, sim := setupStockController(t, "no-contact")
		rev, err := c.ReviewStock(ctx, s.Revision)
		if err != nil || rev.ID == "" {
			t.Fatalf("ReviewStock failed: %+v err=%v", rev, err)
		}
		rec, err := c.MeasureStock(ctx, rev.ID, true)
		if err != nil {
			t.Fatalf("MeasureStock returned storage error: %v", err)
		}
		if rec.State == "completed" {
			t.Fatalf("expected failed stock measurement under no-contact, got %+v", rec)
		}
		if c.CanApplyStockOrigin(&rec) {
			t.Fatal("failed stock measurement must not be eligible for ApplyStockOrigin")
		}
		if _, err := c.ApplyStockOrigin(ctx, rec.ID, true); err == nil {
			t.Fatal("expected ApplyStockOrigin to reject failed measurement")
		}
		assertNoG10Sent(t, sim.Commands())
	})

	t.Run("clean stock locate and ApplyStockOrigin verifies G54", func(t *testing.T) {
		c, s, _ := setupStockController(t, "")
		rev, err := c.ReviewStock(ctx, s.Revision)
		if err != nil || rev.ID == "" {
			t.Fatalf("ReviewStock failed: %+v err=%v", rev, err)
		}
		rec, err := c.MeasureStock(ctx, rev.ID, true)
		if err != nil || rec.State != "completed" {
			t.Fatalf("MeasureStock failed: state=%s err=%v detail=%s", rec.State, err, rec.Error)
		}
		if !c.CanApplyStockOrigin(&rec) {
			t.Fatal("expected completed stock measurement to satisfy CanApplyStockOrigin")
		}
		origRec, err := c.ApplyStockOrigin(ctx, rec.ID, true)
		if err != nil || origRec.State != "completed" {
			t.Fatalf("ApplyStockOrigin failed: state=%s err=%v detail=%s", origRec.State, err, origRec.Error)
		}
		recs, err := c.StockRecords()
		if err != nil || recs["measurement"] == nil || recs["origin"] == nil {
			t.Fatalf("StockRecords missing measurement/origin: %+v err=%v", recs, err)
		}

		// Clamp stock in workspace, plan & simulate software-only measurement, and list measurements.
		clamped, err := c.ReportWorkspaceClamp(s.Revision, "vise-1", "report-clamped", true)
		if err != nil {
			t.Fatalf("ReportWorkspaceClamp failed: %v", err)
		}
		wPlan, err := c.PlanWorkspace(workspace.PlanRequest{Revision: clamped.Revision, Kind: "top", Clearance: 10, Search: 8, Feed: 60})
		if err != nil {
			t.Fatalf("PlanWorkspace failed: %v", err)
		}
		simMeas, err := c.SimulateWorkspace(workspace.SimulationRequest{PlanID: wPlan.ID})
		if err != nil || simMeas.ID == "" {
			t.Fatalf("SimulateWorkspace failed: %+v err=%v", simMeas, err)
		}
		measList, err := c.WorkspaceMeasurements()
		if err != nil || len(measList) < 1 {
			t.Fatalf("WorkspaceMeasurements failed: len=%d err=%v", len(measList), err)
		}
	})
}

