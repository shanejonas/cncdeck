package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cncdeck/simulator"
	"cncdeck/workspace"
)

const (
	machineFingerprintSettingKey  = "machine_fingerprint"
	shadowDivergenceAlertCooldown = 15 * time.Second
)

var spindleFilterLocks sync.Map // map[string]*sync.Mutex

func lockForSpindleCachePath(key string) *sync.Mutex {
	mu, _ := spindleFilterLocks.LoadOrStore(key, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// AttachSimulator binds a simulator.Server to this controller, registering the
// CutSim physics callback and synchronizing the workspace stock box into the
// simulator's VirtualWorkpiece.
func (c *Controller) AttachSimulator(s *simulator.Server) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.sim = s
	c.simWorkpieceSync = s != nil
	c.mu.Unlock()

	if s == nil {
		return
	}
	s.SetCutPhysicsProvider(c.buildCutPhysicsProvider())
	c.syncSimulatorWorkpiece()
}

// attachOwnedSimulator wires CutPhysicsProvider for an internally started
// simulator during Open. Workpiece sync is activated automatically for
// Carvera Air 2.2.0c or explicitly configured VirtualWorkpiece runs while
// leaving legacy fast-unit probe fixtures untouched.
func (c *Controller) attachOwnedSimulator(s *simulator.Server, faults simulator.Faults) {
	if c == nil || s == nil {
		return
	}
	syncWP := (faults.Profile == simulator.ProfileCarveraAir220c || faults.VirtualWorkpiece != nil) &&
		faults.StockFixture == nil && faults.JawFixture == nil && faults.JawStart == nil
	c.mu.Lock()
	c.sim = s
	c.simOwned = true
	c.simWorkpieceSync = syncWP
	c.mu.Unlock()

	s.SetCutPhysicsProvider(c.buildCutPhysicsProvider())
	if syncWP {
		c.syncSimulatorWorkpiece()
	}
}

// Simulator returns the currently attached simulator.Server, or nil when
// operating against real hardware without an attached simulator.
func (c *Controller) Simulator() *simulator.Server {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sim
}

// SyncSimulatorWorkpiece enables workspace-to-simulator workpiece sync and
// immediately pushes the current workspace stock box into the attached simulator.
func (c *Controller) SyncSimulatorWorkpiece() {
	if c == nil {
		return
	}
	c.mu.Lock()
	hasSim := c.sim != nil
	if hasSim {
		c.simWorkpieceSync = true
	}
	c.mu.Unlock()
	if hasSim {
		c.syncSimulatorWorkpiece()
	}
}

func (c *Controller) shouldSyncSimulatorWorkpiece() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sim != nil && c.simWorkpieceSync
}

func canonicalCutSimMaterial(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case s == "":
		return "aluminum_6061"
	case s == "aluminum_6061" || s == "aluminum_7075" || s == "brass" || s == "delrin" || s == "acrylic" || s == "fr4" || s == "hardwood":
		return s
	case strings.Contains(s, "7075"):
		return "aluminum_7075"
	case strings.Contains(s, "6061") || strings.Contains(s, "alum"):
		return "aluminum_6061"
	case strings.Contains(s, "brass") || strings.Contains(s, "bronze") || strings.Contains(s, "copper"):
		return "brass"
	case strings.Contains(s, "delrin") || strings.Contains(s, "acetal") || strings.Contains(s, "pom"):
		return "delrin"
	case strings.Contains(s, "acrylic") || strings.Contains(s, "pmma") || strings.Contains(s, "plexiglass"):
		return "acrylic"
	case strings.Contains(s, "fr4") || strings.Contains(s, "fr-4") || strings.Contains(s, "pcb") || strings.Contains(s, "g10"):
		return "fr4"
	case strings.Contains(s, "wood") || strings.Contains(s, "mdf") || strings.Contains(s, "plywood") || strings.Contains(s, "maple") || strings.Contains(s, "walnut"):
		return "hardwood"
	default:
		return "aluminum_6061"
	}
}

func (c *Controller) buildCutPhysicsProvider() simulator.CutPhysicsProvider {
	return func(program []byte) map[int]simulator.LineCutLoad {
		if len(program) == 0 {
			return nil
		}
		setup, err := c.WorkspaceForSimulation()
		if err != nil {
			setup = workspace.Default()
		}
		material := canonicalCutSimMaterial(setup.Stock.Material)
		tools := c.AllCutTools()
		cals, _ := c.CuttingCalibrations()

		simRes, err := workspace.SimulateCut(setup, program, workspace.CutSimOptions{
			ResolutionMM: 0.75,
			Material:     material,
			Tools:        tools,
			Calibrations: cals,
			MaxSnapshots: 0,
			AllMoveStats: true,
		})
		if err != nil {
			return nil
		}

		loads := make(map[int]simulator.LineCutLoad, len(simRes.MoveStats))
		for _, st := range simRes.MoveStats {
			if st.Line <= 0 {
				continue
			}
			cur := loads[st.Line]
			cur.Line = st.Line
			if st.SpindlePowerW > cur.SpindlePowerW {
				cur.SpindlePowerW = st.SpindlePowerW
			}
			if st.CuttingForceN > cur.CuttingForceN {
				cur.CuttingForceN = st.CuttingForceN
			}
			if st.DeflectionMM > cur.DeflectionMM {
				cur.DeflectionMM = st.DeflectionMM
			}
			if st.EngagementAngleDeg > cur.EngagementDeg {
				cur.EngagementDeg = st.EngagementAngleDeg
			}
			cur.RemovedVolumeMM3 += st.RemovedVolumeMM3
			loads[st.Line] = cur
		}
		for _, warn := range simRes.Warnings {
			if warn.Line <= 0 {
				continue
			}
			cur := loads[warn.Line]
			cur.Line = warn.Line
			switch warn.Code {
			case "steep_tight_helix":
				cur.SteepTightHelix = true
			case "rapid_into_uncut_stock", "rapid_into_stock":
				cur.RapidIntoStock = true
			case "through_cut_into_parallels", "fixture_overlap", "fixture_collision", "holder_stock_overlap":
				cur.FixtureCollision = true
			}
			loads[warn.Line] = cur
		}
		return loads
	}
}

func (c *Controller) syncSimulatorWorkpiece() {
	sim := c.Simulator()
	if sim == nil {
		return
	}
	setup, err := c.WorkspaceForSimulation()
	if err != nil {
		setup, err = c.Workspace()
		if err != nil {
			return
		}
	}

	snap := sim.ChaosSnapshot()
	wp := snap.Workpiece
	if wp == nil {
		wp = &simulator.VirtualWorkpiece{}
	}
	if wp.BallRadius <= 0 {
		if setup.Probe.TipDiameter > 0 {
			wp.BallRadius = setup.Probe.TipDiameter / 2.0
		} else {
			wp.BallRadius = 1.0
		}
	}

	if setup.Stock.Removed {
		wp.Box = nil
		sim.SetVirtualWorkpiece(wp)
		return
	}

	var platePose workspace.Pose
	if pt, ok := c.ResolvedPlateTransform(); ok {
		platePose = pt.Pose
	} else {
		// Fallback to nominal Carvera Air SMW plate anchor position so attached
		// simulators still receive valid machine-frame stock coordinates.
		platePose = workspace.Pose{Position: workspace.Vec3{-302.765, -217.14, -87.35}}
	}

	box := workspace.StockBox(setup.Stock)
	box.Pose = workspace.Pose{
		Position: platePose.Apply(box.Pose.Position),
		Yaw:      platePose.Yaw + setup.Stock.Pose.Yaw,
	}
	lo, hi := box.Bounds()
	wp.Box = &simulator.ProbeBox{
		Min: [2]float64{lo[0], lo[1]},
		Max: [2]float64{hi[0], hi[1]},
		Top: hi[2],
	}
	sim.SetVirtualWorkpiece(wp)
}

func (c *Controller) renderSimCameraSnapshot() ([]byte, string, error) {
	sim := c.Simulator()
	if sim == nil {
		return nil, "", errors.New("sim:// camera requires an attached simulator")
	}
	data, err := sim.RenderCameraJPEG()
	if err != nil {
		return nil, "", err
	}
	return data, "image/jpeg", nil
}

// MachineFingerprint returns the persisted self-calibrating physical dynamics
// fingerprint from SQLite settings, falling back to DefaultMachineFingerprint.
func (c *Controller) MachineFingerprint() workspace.MachineFingerprint {
	if c == nil {
		return workspace.DefaultMachineFingerprint()
	}
	c.mu.Lock()
	var fp workspace.MachineFingerprint
	var err error
	if c.store == nil || c.store.db == nil {
		err = sql.ErrNoRows
	} else {
		err = c.store.setting(machineFingerprintSettingKey, &fp)
	}
	c.mu.Unlock()
	if err != nil {
		return workspace.DefaultMachineFingerprint()
	}
	if fp.ToolWear == nil {
		fp.ToolWear = map[string]workspace.ToolWearState{}
	}
	return fp
}

// fingerprintBasePWMFrom returns the calibrated true-air no-load PWM at rpm
// only when fp has real observed samples (>= 10) within 750 RPM of rpm.
// Uncalibrated default curves return (0, false) so fresh controllers derive
// their baseline directly from live settled free-spin samples.
func fingerprintBasePWMFrom(fp workspace.MachineFingerprint, rpm float64) (float64, bool) {
	if !finite(rpm) || rpm < 1000 {
		return 0, false
	}
	if fp.RecordingCount == 0 || len(fp.NoLoadPWMCurve) == 0 {
		return 0, false
	}
	hasNearbyReal := false
	for _, pt := range fp.NoLoadPWMCurve {
		if pt.Samples >= 10 && math.Abs(float64(pt.RPM)-rpm) <= 750 {
			hasNearbyReal = true
			break
		}
	}
	if !hasNearbyReal {
		return 0, false
	}
	est := fp.ExpectedBasePWM(rpm)
	if !finite(est) || est <= 0.05 || est >= fp.MaxSpindlePWM-0.05 {
		return 0, false
	}
	return est, true
}

// CalibrateMachineFingerprint inspects all stored flight recordings and their
// AnalyzePostRun reports, computes an updated MachineFingerprint, persists it
// to SQLite settings["machine_fingerprint"], and returns it.
func (c *Controller) CalibrateMachineFingerprint() (workspace.MachineFingerprint, error) {
	if c == nil {
		return workspace.DefaultMachineFingerprint(), errors.New("controller is nil")
	}
	recordings, err := c.ListFlightRecordings()
	if err != nil {
		return workspace.MachineFingerprint{}, err
	}

	setup, setupErr := c.Workspace()
	if setupErr != nil {
		setup = workspace.Default()
	}
	defaultTools, _ := c.ListTools()
	cals, _ := c.CuttingCalibrations()
	maxPWM := c.maxSpindlePWM()

	inputs := make([]workspace.PostRunInput, 0, len(recordings))
	reports := make([]workspace.PostRunReport, 0, len(recordings))

	for _, rec := range recordings {
		var program []byte
		if rec.ProgramSHA256 != "" {
			program, _ = c.ProgramBlobBySHA256(rec.ProgramSHA256)
		}
		if len(program) == 0 && rec.JobID != "" {
			if jobRec, recErr := c.Record(rec.JobID); recErr == nil && jobRec.SHA256 != "" {
				program, _ = c.ProgramBlobBySHA256(jobRec.SHA256)
			}
		}

		material := strings.TrimSpace(rec.Material)
		if material == "" {
			material = setup.Stock.Material
		}
		material = canonicalCutSimMaterial(material)

		toolDefs := rec.ToolsSnapshot
		if len(toolDefs) == 0 {
			toolDefs = defaultTools
		}
		cutTools := make(map[int]workspace.CutTool, len(toolDefs))
		toolNames := make(map[int]string, len(toolDefs))
		for _, td := range toolDefs {
			if td.Name != "" {
				toolNames[td.Number] = td.Name
			}
			if ct, ok := CutToolFromDefinition(td); ok {
				cutTools[td.Number] = ct
			}
		}

		tele := make([]workspace.PostRunTelemetrySample, len(rec.Samples))
		for i, s := range rec.Samples {
			var workZ *float64
			if finite(s.Work[2]) && (s.Work[0] != 0 || s.Work[1] != 0 || s.Work[2] != 0) {
				z := s.Work[2]
				workZ = &z
			}
			tele[i] = workspace.PostRunTelemetrySample{
				At:              s.At,
				State:           s.State,
				LineNumber:      s.LineNumber,
				ActiveTool:      s.ActiveTool,
				SpindleRPM:      s.SpindleRPM,
				TargetRPM:       s.TargetRPM,
				SpindleTempC:    s.SpindleTempC,
				SpindlePWM:      s.SpindlePWM,
				BaselinePWM:     s.BaselinePWM,
				DeltaPWM:        s.DeltaPWM,
				SpindleLoadPct:  s.SpindleLoadPct,
				FeedMMMin:       s.FeedMMMin,
				FeedOverridePct: s.FeedOverridePct,
				WorkZ:           workZ,
			}
		}
		acoustics := make([]workspace.PostRunAcousticSample, len(rec.AcousticSamples))
		for i, a := range rec.AcousticSamples {
			acoustics[i] = workspace.PostRunAcousticSample{
				At:            a.At,
				LineNumber:    a.LineNumber,
				RMSdB:         a.RMSdB,
				ChatterIndex:  a.ChatterIndex,
				PeakChatterHz: a.PeakChatterHz,
				ChatterActive: a.ChatterActive,
				ToothFreqHz:   a.ToothFreqHz,
				NudgeCount:    a.NudgeCount,
			}
		}
		alerts := make([]workspace.PostRunAlert, len(rec.Alerts))
		for i, a := range rec.Alerts {
			alerts[i] = workspace.PostRunAlert{
				At:          a.At,
				Code:        a.Code,
				Severity:    a.Severity,
				Message:     a.Message,
				ActionTaken: a.ActionTaken,
				LineNumber:  a.Sample.LineNumber,
			}
		}

		in := workspace.PostRunInput{
			JobID:                rec.JobID,
			JobName:              rec.JobName,
			Material:             material,
			Setup:                setup,
			Program:              program,
			Tools:                cutTools,
			ToolNames:            toolNames,
			StartedAt:            rec.StartedAt,
			EndedAt:              rec.EndedAt,
			MaxSpindlePWM:        maxPWM,
			Telemetry:            tele,
			Acoustics:            acoustics,
			Alerts:               alerts,
			ExistingCalibrations: cals,
		}
		inputs = append(inputs, in)
		if rep, repErr := workspace.AnalyzePostRun(in); repErr == nil {
			reports = append(reports, rep)
		}
	}

	fp := workspace.IdentifyMachineFingerprint(inputs, reports, nil)

	c.mu.Lock()
	var saveErr error
	if c.store != nil && c.store.db != nil {
		saveErr = c.store.setSetting(machineFingerprintSettingKey, fp)
	}
	c.mu.Unlock()
	if saveErr != nil {
		return workspace.MachineFingerprint{}, saveErr
	}
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	hub.fpSnapshot = fp
	hub.fpLoadedAt = time.Now()
	hub.fpCached = true
	hub.mu.Unlock()
	if c.Events != nil {
		c.Events.Publish("machine_fingerprint", fp)
	}
	return fp, nil
}

// ShadowStatus returns the current Tier 5 LiveShadowTwin status, or an idle
// snapshot when no shadow twin is attached.
func (c *Controller) ShadowStatus() workspace.ShadowStatus {
	if c == nil {
		return workspace.ShadowStatus{Status: "idle"}
	}
	hub := telemetryHubFor(c)
	hub.mu.Lock()
	shadow := hub.shadow
	hub.mu.Unlock()
	if shadow == nil {
		return workspace.ShadowStatus{Status: "idle"}
	}
	return shadow.Status()
}

// startLiveShadowTwinAsync looks up local program bytes and inputs quickly
// without touching the wire, then builds workspace.NewLiveShadowTwin on a
// background goroutine so runJob and play are never stalled.
func (c *Controller) startLiveShadowTwinAsync(seq uint64, jobID, programSHA256, material string, toolsSnap []ToolDefinition) {
	if c == nil || jobID == "" {
		return
	}
	var progBytes []byte
	if sha := strings.TrimSpace(programSHA256); sha != "" {
		progBytes, _ = c.ProgramBlobBySHA256(sha)
	}
	if len(progBytes) == 0 {
		if jobRec, err := c.Record(jobID); err == nil && jobRec.SHA256 != "" {
			progBytes, _ = c.ProgramBlobBySHA256(jobRec.SHA256)
		}
	}
	if len(progBytes) == 0 {
		return
	}

	setup, err := c.WorkspaceForSimulation()
	if err != nil {
		setup = workspace.Default()
	}
	mat := strings.TrimSpace(material)
	if mat == "" {
		mat = setup.Stock.Material
	}
	mat = canonicalCutSimMaterial(mat)

	toolDefs := toolsSnap
	if len(toolDefs) == 0 {
		toolDefs, _ = c.ListTools()
	}
	cutTools := make(map[int]workspace.CutTool, len(toolDefs))
	for _, td := range toolDefs {
		if ct, ok := CutToolFromDefinition(td); ok {
			cutTools[td.Number] = ct
		}
	}
	cals, _ := c.CuttingCalibrations()
	fp := c.MachineFingerprint()
	opts := workspace.CutSimOptions{
		ResolutionMM: 0.75,
		Material:     mat,
		Tools:        cutTools,
		Calibrations: cals,
	}

	progCopy := append([]byte(nil), progBytes...)
	hub := telemetryHubFor(c)
	go func() {
		twin, twinErr := workspace.NewLiveShadowTwin(jobID, setup, progCopy, opts, fp)
		if twinErr != nil || twin == nil {
			return
		}
		hub.mu.Lock()
		if hub.active != nil && hub.active.seq == seq {
			hub.shadow = twin
			hub.shadowLastStatus = ""
			hub.shadowLastAlertAt = time.Time{}
		}
		hub.mu.Unlock()
	}()
}

// latestAcousticRPM returns the current live acoustic RPM from the daemon audio
// manager only when capture is running, harmonic confidence is high, and the
// spindle is actively cutting (not rapid/retracting).
func (c *Controller) latestAcousticRPM(sample TelemetrySample) float64 {
	if c == nil || c.audio == nil {
		return 0
	}
	if sample.State != "Run" || sample.FeedMMMin <= 0 || sample.SpindleRPM < 1000 {
		return 0
	}
	// If live Hall-effect tach confirms the spindle is rock-solid within 1.5% of
	// target RPM and ESC PWM is below 0.78, do not feed off-target room/vacuum
	// acoustic estimates into the Shadow Twin divergence detector.
	if sample.TargetRPM >= 3000 && sample.SpindleRPM >= sample.TargetRPM*0.985 &&
		(sample.SpindlePWM == nil || !finite(*sample.SpindlePWM) || *sample.SpindlePWM < 0.78) {
		return 0
	}
	c.audio.mu.Lock()
	running := c.audio.running
	rpm := c.audio.acousticRPM
	confident := c.audio.acousticRPMConfident
	c.audio.mu.Unlock()
	if !running || !confident || !finite(rpm) || rpm <= 0 {
		return 0
	}
	return rpm
}

func (c *Controller) observeShadowTelemetry(hub *TelemetryHub, sample TelemetrySample) {
	if c == nil || hub == nil {
		return
	}
	hub.mu.Lock()
	shadow := hub.shadow
	hub.mu.Unlock()
	if shadow == nil {
		return
	}

	obs := workspace.ShadowObservation{
		At:                 sample.At,
		State:              sample.State,
		LineNumber:         sample.LineNumber,
		ActiveTool:         sample.ActiveTool,
		SpindleRPM:         sample.SpindleRPM,
		TargetRPM:          sample.TargetRPM,
		SpindlePWM:         cloneFloatPtr(sample.SpindlePWM),
		SpindleLoadPct:     cloneFloatPtr(sample.SpindleLoadPct),
		AcousticRPM:        c.latestAcousticRPM(sample),
		FeedMMMin:          sample.FeedMMMin,
		FeedOverridePct:    sample.FeedOverridePct,
		SpindleOverridePct: sample.SpindleOverridePct,
	}
	st := shadow.Observe(obs)

	shouldAlert := false
	hub.mu.Lock()
	if hub.shadow == shadow {
		if st.Status == "divergent" {
			cooldownReady := hub.shadowLastAlertAt.IsZero() || sample.At.Sub(hub.shadowLastAlertAt) >= shadowDivergenceAlertCooldown
			if cooldownReady {
				shouldAlert = true
				hub.shadowLastAlertAt = sample.At
			}
		}
		hub.shadowLastStatus = st.Status
	}
	hub.mu.Unlock()

	if shouldAlert {
		reason := st.AnomalyReason
		if reason == "" {
			reason = "load_or_acoustic_divergence"
		}
		msg := fmt.Sprintf("Shadow twin divergence (%.2fσ) at line %d: %s (expected load %.1f%%, measured %.1f%%)",
			st.DivergenceSigma, st.LineNumber, reason, st.ExpectedLoadPct, st.MeasuredLoadPct)
		c.RecordExternalWatchdogAlert("shadow_divergence", "warning", msg)
	}
}

// FlightRecordingToReplay converts a saved FlightRecording (and optional WAV
// bytes) into a simulator.ReplayRecording for live TCP/audio replay.
func FlightRecordingToReplay(rec FlightRecording, wavData []byte) simulator.ReplayRecording {
	samples := make([]simulator.ReplaySample, len(rec.Samples))
	maxLine := 0
	for i, s := range rec.Samples {
		if s.LineNumber > maxLine {
			maxLine = s.LineNumber
		}
		samples[i] = simulator.ReplaySample{
			At:                 s.At,
			State:              s.State,
			Machine:            s.Machine,
			Work:               s.Work,
			FeedMMMin:          s.FeedMMMin,
			FeedOverridePct:    s.FeedOverridePct,
			SpindleRPM:         s.SpindleRPM,
			TargetRPM:          s.TargetRPM,
			SpindleOverridePct: s.SpindleOverridePct,
			SpindleTempC:       cloneFloatPtr(s.SpindleTempC),
			SpindlePWM:         cloneFloatPtr(s.SpindlePWM),
			EXTOn:              cloneBoolPtr(s.EXTOn),
			LineNumber:         s.LineNumber,
			ProgressPct:        s.ProgressPct,
			ActiveTool:         s.ActiveTool,
		}
	}
	return simulator.ReplayRecording{
		JobID:      rec.JobID,
		JobName:    rec.JobName,
		TotalLines: maxLine,
		Samples:    samples,
		WAVData:    wavData,
	}
}

func (c *Controller) resolveSpindleMediaMeta(jobID string, segIdx int, rawPath string) (jobDir, cacheTag string, segStart, segEnd time.Time, rec *FlightRecording) {
	base := c.mediaBaseDir()
	jobDir = filepath.Join(base, jobID)
	if segIdx >= 0 {
		cacheTag = fmt.Sprintf("%d", segIdx)
	} else {
		cacheTag = "root"
	}

	loaded, err := c.GetFlightRecording(jobID)
	if err != nil {
		return jobDir, cacheTag, segStart, segEnd, nil
	}
	rec = &loaded
	segStart = loaded.StartedAt
	segEnd = loaded.EndedAt

	if loaded.Media != nil {
		cleanRaw := filepath.Clean(rawPath)
		for _, seg := range loaded.Media.Segments {
			if segIdx >= 0 && seg.Index == segIdx {
				if !seg.StartedAt.IsZero() {
					segStart = seg.StartedAt
				}
				if !seg.EndedAt.IsZero() {
					segEnd = seg.EndedAt
				}
				return jobDir, fmt.Sprintf("%d", seg.Index), segStart, segEnd, rec
			}
			if segIdx < 0 {
				if seg.AudioFile != "" && filepath.Clean(filepath.Join(jobDir, filepath.FromSlash(seg.AudioFile))) == cleanRaw {
					if !seg.StartedAt.IsZero() {
						segStart = seg.StartedAt
					}
					if !seg.EndedAt.IsZero() {
						segEnd = seg.EndedAt
					}
					return jobDir, fmt.Sprintf("%d", seg.Index), segStart, segEnd, rec
				}
				if seg.VideoFile != "" && filepath.Clean(filepath.Join(jobDir, filepath.FromSlash(seg.VideoFile))) == cleanRaw {
					if !seg.StartedAt.IsZero() {
						segStart = seg.StartedAt
					}
					if !seg.EndedAt.IsZero() {
						segEnd = seg.EndedAt
					}
					return jobDir, fmt.Sprintf("%d", seg.Index), segStart, segEnd, rec
				}
			}
		}
	}
	return jobDir, cacheTag, segStart, segEnd, rec
}

func writeFileAtomic(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".spindle-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0600); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// EnsureSpindleFilteredAudio ensures a deterministic cached vacuum-filtered
// spindle WAV (spindle_<seg>.wav) and sidecar stats JSON exist for jobID and
// segIdx, recomputing atomically whenever the raw WAV is newer or cache is absent.
func (c *Controller) EnsureSpindleFilteredAudio(jobID string, segIdx int) (string, VacuumFilterStats, error) {
	jobID = strings.TrimSpace(jobID)
	rawPath, _, err := c.FlightMediaSegmentPath(jobID, segIdx, "audio")
	if err != nil {
		return "", VacuumFilterStats{}, err
	}
	jobDir, cacheTag, segStart, segEnd, rec := c.resolveSpindleMediaMeta(jobID, segIdx, rawPath)
	cacheWAV := filepath.Join(jobDir, fmt.Sprintf("spindle_%s.wav", cacheTag))
	cacheStats := filepath.Join(jobDir, fmt.Sprintf("spindle_%s.stats.json", cacheTag))

	mu := lockForSpindleCachePath(cacheWAV)
	mu.Lock()
	defer mu.Unlock()

	rawInfo, err := os.Stat(rawPath)
	if err != nil {
		return "", VacuumFilterStats{}, err
	}
	if wavInfo, wErr := os.Stat(cacheWAV); wErr == nil && !wavInfo.IsDir() && wavInfo.Size() > 0 && !rawInfo.ModTime().After(wavInfo.ModTime()) {
		if statsBytes, sErr := os.ReadFile(cacheStats); sErr == nil {
			var cached VacuumFilterStats
			if json.Unmarshal(statsBytes, &cached) == nil && cached.SampleRateHz > 0 {
				return cacheWAV, cached, nil
			}
		}
	}

	rawBytes, err := os.ReadFile(rawPath)
	if err != nil {
		return "", VacuumFilterStats{}, err
	}
	var opts VacuumFilterOptions
	if rec != nil {
		opts = ExtractVacuumRefHints(*rec, segStart, segEnd)
	}
	filteredWAV, stats, err := FilterVacuumNoiseWAV(rawBytes, opts)
	if err != nil {
		return "", VacuumFilterStats{}, err
	}
	if err := writeFileAtomic(cacheWAV, filteredWAV); err != nil {
		return "", VacuumFilterStats{}, err
	}
	statsJSON, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return "", VacuumFilterStats{}, err
	}
	if err := writeFileAtomic(cacheStats, statsJSON); err != nil {
		return "", VacuumFilterStats{}, err
	}
	return cacheWAV, stats, nil
}

// EnsureSpindleFilteredVideo remuxes the recorded MP4 video track with the
// cached vacuum-filtered spindle WAV into spindle_<seg>.mp4. When filtered
// audio or ffmpeg is unavailable or remux fails, it falls back cleanly to the
// raw video path with fallback=true.
func (c *Controller) EnsureSpindleFilteredVideo(ctx context.Context, jobID string, segIdx int) (string, VacuumFilterStats, bool, error) {
	jobID = strings.TrimSpace(jobID)
	rawVideoPath, _, err := c.FlightMediaSegmentPath(jobID, segIdx, "video")
	if err != nil {
		return "", VacuumFilterStats{}, false, err
	}
	spindleWAVPath, stats, wavErr := c.EnsureSpindleFilteredAudio(jobID, segIdx)
	if wavErr != nil {
		return rawVideoPath, VacuumFilterStats{}, true, nil
	}

	jobDir, cacheTag, _, _, _ := c.resolveSpindleMediaMeta(jobID, segIdx, rawVideoPath)
	cacheMP4 := filepath.Join(jobDir, fmt.Sprintf("spindle_%s.mp4", cacheTag))

	mu := lockForSpindleCachePath(cacheMP4)
	mu.Lock()
	defer mu.Unlock()

	vidInfo, err := os.Stat(rawVideoPath)
	if err != nil {
		return "", VacuumFilterStats{}, false, err
	}
	wavInfo, err := os.Stat(spindleWAVPath)
	if err != nil {
		return rawVideoPath, stats, true, nil
	}
	if mp4Info, mErr := os.Stat(cacheMP4); mErr == nil && !mp4Info.IsDir() && mp4Info.Size() > 0 &&
		!vidInfo.ModTime().After(mp4Info.ModTime()) && !wavInfo.ModTime().After(mp4Info.ModTime()) {
		return cacheMP4, stats, false, nil
	}

	ffmpegPath, err := findFFmpegBinary()
	if err != nil {
		return rawVideoPath, stats, true, nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	remuxCtx, cancel := context.WithTimeout(ctx, mediaRemuxTimeout(rawVideoPath, spindleWAVPath))
	defer cancel()

	tmpMP4 := filepath.Join(jobDir, fmt.Sprintf("spindle_%s.tmp.%d.mp4", cacheTag, time.Now().UnixNano()))
	defer func() { _ = os.Remove(tmpMP4) }()

	args := []string{
		"-nostdin",
		"-loglevel", "error",
		"-y",
		"-i", rawVideoPath,
		"-i", spindleWAVPath,
		"-map", "0:v:0",
		"-map", "1:a:0",
		"-c:v", "copy",
		"-c:a", "aac",
		"-b:a", "96k",
		"-movflags", "+faststart",
		"-shortest",
		tmpMP4,
	}
	cmd := exec.CommandContext(remuxCtx, ffmpegPath, args...)
	if err := cmd.Run(); err != nil {
		return rawVideoPath, stats, true, nil
	}
	info, err := os.Stat(tmpMP4)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return rawVideoPath, stats, true, nil
	}
	if err := os.Rename(tmpMP4, cacheMP4); err != nil {
		return rawVideoPath, stats, true, nil
	}
	return cacheMP4, stats, false, nil
}

// round4 rounds a float to 4 decimal places for clean JSON output.
func round4(v float64) float64 {
	if !finite(v) {
		return 0
	}
	return math.Round(v*10000) / 10000
}
