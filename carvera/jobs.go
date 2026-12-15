package carvera

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"cncdeck/gcode"
	"cncdeck/protocol"
	"cncdeck/workspace"
)

var (
	ErrJobNotFound     = errors.New("job not found")
	ErrProfileNotFound = errors.New("no saved machine profile")
)

func (c *Controller) persist(r *Record) error {
	if err := c.store.save(r); err != nil {
		c.fatal = err
		c.Events.Publish("storage_error", err.Error())
		return err
	}
	if c.fatal != nil {
		c.fatal = nil
		c.Events.Publish("storage_recovered", map[string]bool{"ok": true})
	}
	c.Events.Publish(r.Kind, r)
	return nil
}
func (c *Controller) transition(id, state, detail string, result any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.store.get(id)
	if err != nil {
		return err
	}
	r.State = state
	if state != "starting" {
		r.VerifyProgress = nil
	}
	if state == "unknown" || state == "failed" {
		r.Error = detail
	} else if state == "completed" {
		r.Error = ""
	}
	if result != nil {
		r.Result, err = json.Marshal(result)
		if err != nil {
			return err
		}
	}
	r.Observations = append(r.Observations, Observation{time.Now().UTC(), state, detail})
	if len(r.Observations) > 256 {
		r.Observations = r.Observations[len(r.Observations)-256:]
	}
	return c.persist(&r)
}
func (c *Controller) Record(id string) (Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.store.get(id)
}
func (c *Controller) Jobs() ([]Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.store.list("job")
}

// DeleteJob removes a non-active prepared/loaded job record and deletes its owned
// SD card file from the machine when connected and idle.
func (c *Controller) DeleteJob(ctx context.Context, id string) error {
	if err := c.authorize(deleteFile); err != nil {
		return err
	}
	c.mu.Lock()
	job, err := c.store.get(id)
	c.mu.Unlock()
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrJobNotFound
		}
		return err
	}
	if job.Kind != "job" {
		return ErrJobNotFound
	}
	switch job.State {
	case "starting", "running", "paused", "tool_change_wait", "cancel_requested", "created", "uploading":
		return errors.New("cannot delete an active or uploading program")
	}

	fileStillReferenced := false
	if job.File != "" {
		c.mu.Lock()
		jobs, listErr := c.store.list("job")
		c.mu.Unlock()
		if listErr != nil {
			return listErr
		}
		for _, other := range jobs {
			if other.ID != id && other.File == job.File {
				fileStillReferenced = true
				break
			}
		}
	}

	if job.File != "" && !fileStillReferenced {
		c.mu.Lock()
		_, owned := c.store.file(job.File)
		c.mu.Unlock()
		if owned == nil {
			// Delete owned SD file when machine is reachable; if already missing on SD, still clean up the record.
			if err := c.Delete(ctx, job.File); err != nil {
				msg := strings.ToLower(err.Error())
				if !strings.Contains(msg, "not found") && !strings.Contains(msg, "no such") && !errors.Is(err, ErrDisconnected) {
					return err
				}
				c.mu.Lock()
				_ = c.store.forgetFile(job.File)
				c.mu.Unlock()
			}
		}
	}

	c.mu.Lock()
	if c.jobPreview != nil && c.jobPreview.Job == id {
		c.jobPreview = nil
	}
	err = c.store.delete(id)
	if err == nil && job.SHA256 != "" {
		_ = c.store.deleteProgramBlobIfUnreferenced(job.SHA256)
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if c.Events != nil {
		c.Events.Publish("job", map[string]any{"id": id, "state": "deleted", "name": job.Name})
	}
	return nil
}
func outcome(err error) string {
	if errors.Is(err, ErrDisconnected) || errors.Is(err, ErrHalted) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "unknown"
	}
	return "failed"
}
type PrepareOptions struct {
	RestartSourceJobID string `json:"restart_source_job_id,omitempty"`
	RestartTargetLine  int    `json:"restart_target_line,omitempty"`
}

func (c *Controller) Prepare(ctx context.Context, name string, data []byte, key string, opts ...PrepareOptions) (Record, error) {
	var opt PrepareOptions
	if len(opts) > 0 {
		opt = opts[0]
		opt.RestartSourceJobID = strings.TrimSpace(opt.RestartSourceJobID)
		if opt.RestartTargetLine < 0 {
			opt.RestartTargetLine = 0
		}
	}
	if err := c.authorize(uploadFile); err != nil {
		return Record{}, err
	}
	if len(data) == 0 || len(data) > MaxFileBytes {
		return Record{}, errors.New("invalid job size")
	}
	if err := c.validatePath(c.cfg.Directory+"/"+strings.Repeat("0", 32)+"-"+name, false); err != nil {
		return Record{}, err
	}
	var requiredTools []int
	var totalLines int
	var estimatedSeconds float64
	var toolSchedule []ToolSegmentSummary
	if c.cfg.Capability == Machining || c.cfg.Capability == Simulation {
		_, initialPlan, err := gcode.PrepareMultiToolProgram(data, 0)
		if err != nil {
			return Record{}, err
		}
		data, initialPlan, err = gcode.PrepareMultiToolProgram(data, initialPlan.InitialTool)
		if err != nil {
			return Record{}, err
		}
		report, err := gcode.Inspect(data, gcode.Setup{AllowMultiTool: len(initialPlan.Tools) > 1})
		if err != nil {
			return Record{}, err
		}
		requiredTools = report.Tools
		totalLines = report.Lines
		estimatedSeconds = report.EstimatedSeconds
		for _, seg := range report.ToolSegments {
			toolSchedule = append(toolSchedule, ToolSegmentSummary{
				Tool:             seg.Tool,
				StartLine:        seg.StartLine,
				EndLine:          seg.EndLine,
				EstimatedSeconds: seg.EstimatedSeconds,
			})
		}
	}
	checksum := sha256.Sum256(data)
	sumHex := fmt.Sprintf("%x", checksum)
	remotePath, err := c.stagedSDPath(sumHex, name)
	if err != nil {
		return Record{}, err
	}
	fp := fmt.Sprintf("%s:%s", name, sumHex)
	if opt.RestartSourceJobID != "" || opt.RestartTargetLine > 0 {
		fp = fmt.Sprintf("%s:%s:%s:%d", name, sumHex, opt.RestartSourceJobID, opt.RestartTargetLine)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok, err := c.store.request("prepare", key, fp); ok || err != nil {
		return r, err
	}
	// System of record: persist exact program bytes in SQLite immediately (works offline and while cutting).
	if err := c.store.saveProgramBlob(sumHex, data); err != nil {
		return Record{}, err
	}
	c.cacheFileContent(sumHex, data)
	resultJSON, _ := json.Marshal(File{Path: remotePath, SHA256: sumHex, Bytes: len(data), Verified: true})
	job := Record{
		ID:                 newID(),
		Kind:               "job",
		State:              "ready",
		Name:               name,
		File:               remotePath,
		RequiredTools:      requiredTools,
		TotalLines:         totalLines,
		EstimatedSeconds:   estimatedSeconds,
		ToolSchedule:       toolSchedule,
		RestartSourceJobID: opt.RestartSourceJobID,
		RestartTargetLine:  opt.RestartTargetLine,
		SHA256:             sumHex,
		Result:             resultJSON,
		RequestedAction:    "prepare",
		Observations:       []Observation{{At: time.Now().UTC(), State: "ready", Detail: "stored in CNCdeck database"}},
	}
	op := Record{
		ID:              newID(),
		Kind:            "operation",
		State:           "completed",
		JobID:           job.ID,
		File:            remotePath,
		Name:            name,
		SHA256:          sumHex,
		Result:          resultJSON,
		RequestedAction: "prepare",
		Observations:    []Observation{{At: time.Now().UTC(), State: "completed", Detail: "stored in CNCdeck database"}},
	}
	if err := c.persist(&job); err != nil {
		return Record{}, err
	}
	if err := c.persist(&op); err != nil {
		return Record{}, err
	}
	if err := c.store.remember("prepare", key, fp, op.ID); err != nil {
		return Record{}, err
	}
	return op, nil
}

// JobProgram returns the canonical G-code bytes for jobID from CNCdeck's SQLite
// program store (falling back to SD download for legacy pre-migration records).
func (c *Controller) JobProgram(ctx context.Context, jobID string) (Record, []byte, error) {
	job, err := c.Record(jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Record{}, nil, ErrJobNotFound
		}
		return Record{}, nil, err
	}
	if job.Kind != "job" {
		return Record{}, nil, ErrJobNotFound
	}
	data, err := c.programBytesForRecord(ctx, job)
	if err != nil {
		return Record{}, nil, err
	}
	return job, data, nil
}

// ProgramBlobBySHA256 returns raw G-code bytes from the content-addressed SQLite store.
func (c *Controller) ProgramBlobBySHA256(sumHex string) ([]byte, error) {
	c.mu.Lock()
	data, err := c.store.programBlob(sumHex)
	c.mu.Unlock()
	if err == nil {
		return data, nil
	}
	if cached, ok := c.cachedFileContent(sumHex); ok {
		return cached, nil
	}
	return nil, err
}

func (c *Controller) programBytesForRecord(ctx context.Context, job Record) ([]byte, error) {
	if job.SHA256 != "" {
		c.mu.Lock()
		data, err := c.store.programBlob(job.SHA256)
		c.mu.Unlock()
		if err == nil && len(data) > 0 {
			return data, nil
		}
		if cached, ok := c.cachedFileContent(job.SHA256); ok {
			c.mu.Lock()
			_ = c.store.saveProgramBlob(job.SHA256, cached)
			c.mu.Unlock()
			return cached, nil
		}
	}
	if job.File == "" {
		return nil, errors.New("program bytes not found in database")
	}
	data, err := c.download(ctx, job.File)
	if err != nil {
		return nil, err
	}
	sumHex := fmt.Sprintf("%x", sha256.Sum256(data))
	if job.SHA256 != "" && sumHex != job.SHA256 {
		return nil, errors.New("program changed on SD card")
	}
	c.mu.Lock()
	_ = c.store.saveProgramBlob(sumHex, data)
	c.mu.Unlock()
	c.cacheFileContent(sumHex, data)
	return data, nil
}
func (c *Controller) StartJob(ctx context.Context, id, key string) (Record, error) {
	op, err := c.startJob(id, key, "", false, c.cfg.Capability == Machining)
	if err == nil {
		c.supersedePendingProposals(func(p Proposal) bool {
			return p.Kind == "start_job" && proposalJobID(p) == id
		}, "Superseded by direct job start.", op.ID)
	}
	return op, err
}

func (c *Controller) StartReviewedJob(id, key, review string, confirmed bool) (Record, error) {
	if c.cfg.Capability != Machining && c.cfg.Capability != Simulation {
		return Record{}, ErrForbidden
	}
	op, err := c.startJob(id, key, review, confirmed, true)
	if err == nil {
		c.supersedePendingProposals(func(p Proposal) bool {
			return p.Kind == "start_job" && proposalJobID(p) == id
		}, "Superseded by direct job start.", op.ID)
	}
	return op, err
}

func (c *Controller) startJob(id, key, review string, confirmed, requireReview bool) (Record, error) {
	if err := c.authorize(playJob); err != nil {
		return Record{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok, err := c.store.request("start:"+id, key, id); ok || err != nil {
		return r, err
	}
	var planned *JobReview
	if requireReview {
		p := c.jobPreview
		if !confirmed || p == nil || p.ID != review || p.Job != id || time.Now().After(p.Expires) {
			return Record{}, errors.New("review the job and confirm the start first")
		}
		planned = p
	}
	job, err := c.store.get(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Record{}, ErrJobNotFound
		}
		return Record{}, err
	}
	if job.Kind != "job" || job.State != "ready" {
		return Record{}, errors.New("job must be ready; unknown outcomes cannot be restarted")
	}
	if err = c.acquire(); err != nil {
		return Record{}, err
	}
	op := Record{ID: newID(), Kind: "operation", State: "accepted", JobID: id, RequestedAction: "start"}
	if err = c.persist(&op); err != nil {
		c.release()
		return Record{}, err
	}
	if err = c.store.remember("start:"+id, key, id, op.ID); err != nil {
		c.release()
		return Record{}, err
	}
	job.State = "starting"
	job.RequestedAction = "start"
	if err = c.persist(&job); err != nil {
		c.release()
		return Record{}, err
	}
	if planned != nil {
		c.jobPreview = nil
	}
	if c.cfg.Capability == Machining || c.cfg.Capability == Simulation {
		c.machiningJob = true
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		released := false
		release := func() {
			if released {
				return
			}
			released = true
			c.mu.Lock()
			c.machiningJob = false
			c.jobPlaying = false
			c.mu.Unlock()
			c.release()
		}
		defer release()
		err := c.runJob(job, op, planned, release)
		if err != nil {
			state := outcome(err)
			jobState := state
			if operation, e := c.Record(op.ID); e == nil && operation.State == "accepted" {
				jobState = "ready" // No play command was sent.
			}
			release()
			_ = c.transition(job.ID, jobState, err.Error(), nil)
			_ = c.transition(op.ID, state, err.Error(), nil)
		}
	}()
	return op, nil
}
func (c *Controller) updateJobVerifyProgress(jobID string, vp *JobVerifyProgress) {
	c.mu.Lock()
	r, err := c.store.get(jobID)
	if err != nil || r.State != "starting" {
		c.mu.Unlock()
		return
	}
	r.VerifyProgress = vp
	_ = c.persist(&r)
	c.mu.Unlock()
}

func (c *Controller) runJob(job, op Record, planned *JobReview, release func()) error {
	c.updateJobVerifyProgress(job.ID, &JobVerifyProgress{Stage: "verifying_sd", Percent: 0})
	// Load canonical bytes from CNCdeck's DB system of record, then stage/verify on the mill SD execution cache.
	sourceData, err := c.programBytesForRecord(c.ctx, job)
	if err != nil {
		return err
	}
	data, err := c.stageProgramToSD(c.ctx, job.File, sourceData, func(stage string, bytesDone, totalBytes int, pct float64) {
		c.updateJobVerifyProgress(job.ID, &JobVerifyProgress{
			Stage:      stage,
			Bytes:      bytesDone,
			TotalBytes: totalBytes,
			Percent:    pct,
		})
	})
	if err != nil {
		return err
	}
	hash := sha256.Sum256(data)
	if fmt.Sprintf("%x", hash) != job.SHA256 {
		return errors.New("job content changed since preparation")
	}
	if planned != nil {
		c.updateJobVerifyProgress(job.ID, &JobVerifyProgress{Stage: "checking_setup", Bytes: len(data), TotalBytes: len(data), Percent: 94})
		current, err := c.inspectJob(c.ctx, job, data, JobReviewOptions{
			AllowStockRapidOverride: planned.StockRapidOverridden,
			PriorJobIDs:             planned.priorJobIDs,
		})
		if err != nil {
			return err
		}
		if current.usesSpindle && current.lidClosed != nil && !*current.lidClosed {
			return errors.New("Close the enclosure lid before starting this job.")
		}
		// planned.Expires was already checked at StartReviewedJob entry before SD staging.
		if !sameJobReview(*planned, current) {
			return errors.New("machine, tool or setup changed; review the job again")
		}
	}
	c.updateJobVerifyProgress(job.ID, &JobVerifyProgress{Stage: "starting_firmware", Bytes: len(data), TotalBytes: len(data), Percent: 98})
	ctx, cancel := c.timeout(c.ctx)
	defer cancel()
	generation := uint64(0)
	err = c.session.transaction(ctx, func(t *transaction) error {
		c.trackHalt(t)
		if err := c.fresh(t); err != nil {
			return err
		}
		if planned != nil {
			if t.generation != planned.generation || t.haltEpoch != planned.epoch {
				return ErrDisconnected
			}
			r := c.session.snapshot().Report
			if r == nil || len(r.Machine) < 3 || len(r.Tool) < 3 || !nearVec3(workspace.Vec3(r.Machine[:3]), planned.position, 0.005) ||
				r.Tool[0] != float64(planned.Tool) || !nearFloat(r.Tool[1], planned.TLO, .002) {
				return errors.New("position or cutter changed before start")
			}
		}
		generation = t.generation
		if err := c.transition(op.ID, "transmitting", "start will not be retried", nil); err != nil {
			return err
		}
		c.mu.Lock()
		c.jobPlaying = true
		c.mu.Unlock()
		if err := c.dispatch(ctx, t, playJob, job.File); err != nil {
			return err
		}
		_, err := readText(t, func(line string) bool { return strings.HasPrefix(line, "Playing ") })
		return err
	})
	if err != nil {
		return err
	}
	if err = c.transition(op.ID, "accepted_by_firmware", "Playing report received; awaiting observed execution", nil); err != nil {
		return err
	}
	startDeadline := time.Now().Add(max(20*time.Second, c.cfg.Timeout))
	seenRunning := false
	vacuumStarted := false
	resumeVacuumPending := false
	toolWaitTarget := 0
	pendingToolTLOCheck := 0
	disconnected := false
	toolCutSeconds := map[int]float64{}
	var lastCutAt time.Time
	var postToolWaitUntil time.Time
	var runMaterial string
	if setup, setupErr := c.Workspace(); setupErr == nil {
		runMaterial = setup.Stock.Material
	}
	toolsSnap, _ := c.ListTools()
	c.BeginFlightRecordingWithContext(job.ID, job.Name, job.SHA256, runMaterial, toolsSnap)
	defer func() {
		_, _ = c.FinishFlightRecording(job.ID)
		if vacuumStarted && !disconnected {
			c.VacuumOnJobEnd(c.ctx)
		}
	}()
	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		current, err := c.Record(job.ID)
		if err != nil {
			return err
		}
		if terminal(current.State) {
			release()
			return c.transition(op.ID, current.State, current.Error, nil)
		}
		inToolProbeWindow := current.State == "tool_change_wait" || (!postToolWaitUntil.IsZero() && time.Now().Before(postToolWaitUntil))
		if c.session.snapshot().Generation != generation || !c.session.snapshot().Connected {
			lastCutAt = time.Time{}
			if seenRunning && c.cfg.Timeout >= 2*time.Second {
				if nextGen, ok := c.waitForActiveJobReconnect(c.ctx, inToolProbeWindow); ok {
					generation = nextGen
					_ = c.transition(job.ID, current.State, "reconnected to active machine job", nil)
					continue
				}
			}
			disconnected = true
			return ErrDisconnected
		}
		status, err := c.jobStatusRefresh(c.ctx, generation, seenRunning, inToolProbeWindow)
		if err != nil {
			lastCutAt = time.Time{}
			if seenRunning && c.cfg.Timeout >= 2*time.Second && errors.Is(err, ErrDisconnected) {
				if nextGen, ok := c.waitForActiveJobReconnect(c.ctx, inToolProbeWindow); ok {
					generation = nextGen
					_ = c.transition(job.ID, current.State, "reconnected to active machine job", nil)
					continue
				}
			}
			if errors.Is(err, ErrDisconnected) {
				disconnected = true
			}
			return err
		}
		if status.Generation != generation {
			lastCutAt = time.Time{}
			if seenRunning && c.cfg.Timeout >= 2*time.Second {
				if nextGen, ok := c.waitForActiveJobReconnect(c.ctx, inToolProbeWindow); ok {
					generation = nextGen
					_ = c.transition(job.ID, current.State, "reconnected to active machine job", nil)
					continue
				}
			}
			disconnected = true
			return ErrDisconnected
		}
		if status.Report == nil || status.Stale {
			continue
		}
		state := status.Report.State
		if state == "Alarm" {
			lastCutAt = time.Time{}
			resumeVacuumPending = false
			_ = c.transition(job.ID, "halted", "alarm observed; position trust unknown", nil)
			return c.transition(op.ID, "halted", "alarm observed; position trust unknown", nil)
		}
		now := time.Now()
		if state == "Run" && len(status.Report.Spindle) > 0 && status.Report.Spindle[0] > 0 {
			if !lastCutAt.IsZero() {
				dt := now.Sub(lastCutAt).Seconds()
				if dt > 0 && dt < 30 {
					activeTool := 0
					if len(status.Report.Tool) >= 1 && status.Report.Tool[0] > 0 {
						activeTool = int(status.Report.Tool[0])
					} else if planned != nil && planned.Tool > 0 {
						activeTool = planned.Tool
					} else if len(job.RequiredTools) == 1 {
						activeTool = job.RequiredTools[0]
					}
					if activeTool > 0 {
						toolCutSeconds[activeTool] += dt
					}
				}
			}
			lastCutAt = now
		} else {
			lastCutAt = time.Time{}
		}
		switch state {
		case "Run":
			seenRunning = true
			if current.State != "running" && current.State != "cancel_requested" {
				wasToolWait := current.State == "tool_change_wait"
				if wasToolWait {
					postToolWaitUntil = time.Now().Add(60 * time.Second)
				}
				_ = c.transition(job.ID, "running", "Run observed", nil)
				if !vacuumStarted {
					vacuumStarted = true
					c.VacuumOnJobStart(c.ctx)
				} else if wasToolWait {
					// Delay M851 S100 until M490.2 tool-length probing finishes
					// (when spindle spins up), because Carvera blocks console
					// commands during M490.2 and a 5s timeout drops the TCP link.
					resumeVacuumPending = true
				}
			}
			if pendingToolTLOCheck > 0 && len(status.Report.Tool) >= 2 && int(status.Report.Tool[0]) == pendingToolTLOCheck {
				c.checkAndRecordToolTLO(pendingToolTLOCheck, status.Report.Tool[1])
				pendingToolTLOCheck = 0
			}
			if resumeVacuumPending {
				spindleSpinning := len(status.Report.Spindle) > 0 && status.Report.Spindle[0] > 0
				if spindleSpinning {
					resumeVacuumPending = false
					c.VacuumOnJobResume(c.ctx)
				}
			}
		case "Tool":
			seenRunning = true
			postToolWaitUntil = time.Now().Add(60 * time.Second)
			resumeVacuumPending = false
			if len(status.Report.Tool) >= 3 && status.Report.Tool[2] > 0 {
				toolWaitTarget = int(status.Report.Tool[2])
				pendingToolTLOCheck = toolWaitTarget
			}
			if current.State != "tool_change_wait" {
				if vacuumStarted {
					c.VacuumOnToolWait(c.ctx)
				}
				c.MediaPause(job.ID, "tool_change_wait")
				_ = c.transition(job.ID, "tool_change_wait", "manual tool change required", nil)
			}
		case "Pause", "Hold", "Wait":
			resumeVacuumPending = false
			if current.State != "paused" && current.State != "cancel_requested" {
				_ = c.transition(job.ID, "paused", state+" observed", nil)
			}
		case "Idle":
			// During the M490.2 tool-setter retract window, Carvera briefly
			// reports Idle with Progress[3]==1 (SD playing) before spinning up
			// the spindle; avoid calling confirmJobEnd mid-probe.
			if inToolProbeWindow && len(status.Report.Progress) >= 4 && status.Report.Progress[3] == 1 {
				continue
			}
			if seenRunning && current.State != "cancel_requested" {
				resumeVacuumPending = false
				finished, err := c.confirmJobEnd(generation)
				if err != nil {
					return err
				}
				if finished {
					for toolNum, secs := range toolCutSeconds {
						if secs > 0 {
							_ = c.RecordToolUsage(toolNum, secs)
						}
					}
					release()
					_ = c.transition(job.ID, "completed", "player finished and machine is Idle", nil)
					return c.transition(op.ID, "completed", "job completed", nil)
				}
			}
		}
		if !seenRunning && time.Now().After(startDeadline) {
			return fmt.Errorf("start never observed: %w", context.DeadlineExceeded)
		}
	}
}

// waitForActiveJobReconnect waits up to 60 seconds for a transient TCP drop to
// recover when an SD-card job is already running, retrying across transient
// Idle/Home/disconnected frames until live status confirms active execution.
func (c *Controller) waitForActiveJobReconnect(ctx context.Context, inToolProbeWindow bool) (uint64, bool) {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		snap := c.session.snapshot()
		if snap.Connected && snap.Generation > 0 {
			st, err := c.jobStatusRefresh(ctx, snap.Generation, true, inToolProbeWindow)
			if err == nil && st.Connected && st.Report != nil && !st.Stale {
				switch st.Report.State {
				case "Run", "Tool", "Pause", "Hold", "Wait":
					return st.Generation, true
				case "Idle":
					if len(st.Report.Progress) >= 4 && st.Report.Progress[3] == 1 {
						return st.Generation, true
					}
				case "Alarm":
					return 0, false
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(250 * time.Millisecond):
		}
	}
	return 0, false
}

// jobStatusRefresh polls live status during an active job with extended retry
// patience: up to 45 s while Carvera Air blocks '?' replies during a mid-job
// M6/M490.2 tool-length probe, and up to 15 s for transient Wi-Fi pauses
// during normal cutting (when cfg.Timeout >= 2 s so short unit tests fail fast).
func (c *Controller) jobStatusRefresh(ctx context.Context, generation uint64, seenRunning, inToolProbeWindow bool) (Status, error) {
	waitLimit := c.cfg.Timeout
	if seenRunning && c.cfg.Timeout >= 2*time.Second {
		if inToolProbeWindow {
			waitLimit = max(45*time.Second, waitLimit)
		} else {
			waitLimit = max(15*time.Second, waitLimit)
		}
	}
	pollCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	retryEvery := time.Duration(0)
	if waitLimit >= 2*time.Second {
		retryEvery = min(1500*time.Millisecond, waitLimit/2)
	}
	err := c.session.transaction(pollCtx, func(t *transaction) error {
		if t.generation != generation {
			return ErrDisconnected
		}
		return c.queryStatusWithRetry(t, retryEvery)
	})
	status := c.Status()
	if err == nil && status.Report != nil && !status.Stale {
		extPtr := vacuumRuntimeFor(c).getLastEXT()
		if sample, ok := SampleFromStatus(status, extPtr); ok {
			c.RecordTelemetrySample(sample)
		}
	}
	return status, err
}

func (c *Controller) confirmJobEnd(g uint64) (bool, error) {
	ctx, cancel := c.timeout(c.ctx)
	defer cancel()
	done := false
	err := c.session.transaction(ctx, func(t *transaction) error {
		if t.generation != g {
			return ErrDisconnected
		}
		if err := c.dispatch(ctx, t, queryProgress, ""); err != nil {
			return err
		}
		text, err := readText(t, func(line string) bool {
			return line == "Not currently playing" || strings.HasPrefix(line, "file:") || strings.HasPrefix(line, "SD ")
		})
		if err != nil {
			return err
		}
		if !strings.Contains(text, "Not currently playing") {
			return nil
		}
		if err = c.ack(t, jawWait, ""); err != nil {
			return err
		}
		if err = c.fresh(t); err != nil {
			return err
		}
		done = true
		return nil
	})
	return done, err
}

// readText handles firmware lines split over several TEXT frames. A command
// acknowledgement and a physical completion observation are distinct.
func readText(t *transaction, match func(string) bool) (string, error) {
	return readTextWithAlarm(t, match, false)
}

func readTextWithAlarm(t *transaction, match func(string) bool, allowAlarm bool) (string, error) {
	var buf, all string
	// The Air's Wi-Fi server defaults to a 10-second idle timeout. During a
	// long jaw move this transaction owns the connection and the usual
	// status poll is paused. Keep sending realtime status queries while
	// waiting for the firmware's text reply, including M400 and G38.
	var ticks <-chan time.Time
	if t.pollWhileWaiting != nil {
		timer := time.NewTicker(2 * time.Second)
		defer timer.Stop()
		ticks = timer.C
	}
	var awaitingStatus time.Time
	matched := false
	for !matched {
		var f protocol.Frame
		select {
		case <-t.stop:
			return all, ErrHalted
		case <-t.ctx.Done():
			return all, t.ctx.Err()
		case now := <-ticks:
			// Carvera firmware blocks '?' status replies while G38.2/G38.3
			// is actively probing, so keep polling as a Wi-Fi keepalive but
			// allow up to 45s for slow probe moves before treating the link
			// as silently stalled.
			if awaitingStatus.IsZero() {
				if err := t.pollWhileWaiting(); err != nil {
					return all, err
				}
				awaitingStatus = now
			} else if now.Sub(awaitingStatus) >= 45*time.Second {
				return all, fmt.Errorf("no realtime status during probe/motion wait: %w", ErrDisconnected)
			} else if err := t.pollWhileWaiting(); err != nil {
				return all, err
			}
			continue
		case reply := <-t.replies:
			if reply.err != nil {
				return all, reply.err
			}
			f = reply.frame
		}
		if f.Type == protocol.Status {
			awaitingStatus = time.Time{}
			r, e := protocol.ParseReport(string(f.Data))
			if e == nil && r.State == "Alarm" && !allowAlarm {
				return all, errors.New("machine alarm")
			}
			continue
		}
		if f.Type != protocol.Text {
			continue
		}
		buf += string(f.Data)
		all += string(f.Data)
		if len(all) > 65536 {
			return all, errors.New("text response too large")
		}
		for {
			line, rest, ok := strings.Cut(buf, "\n")
			if !ok {
				break
			}
			buf = rest
			line = strings.TrimSpace(line)
			lower := strings.ToLower(line)
			if strings.HasPrefix(lower, "ok -") {
				return all, errors.New("firmware did not execute command: " + line)
			}
			if strings.HasPrefix(lower, "error") || strings.HasPrefix(lower, "alarm") || strings.HasPrefix(line, "File not found") || strings.HasPrefix(line, "Currently printing") {
				return all, errors.New(line)
			}
			if match(line) {
				// Consume an outstanding poll reply here. The position check
				// after this command must issue its own fresh query.
				matched = true
				break
			}
		}
	}
	return all, nil
}
func (c *Controller) ack(t *transaction, op intent, command string) error {
	if err := c.dispatch(t.ctx, t, op, command); err != nil {
		return err
	}
	_, err := readText(t, func(line string) bool { return line == "ok" || strings.HasPrefix(line, "ok ") })
	return err
}
func (c *Controller) JobAction(ctx context.Context, id, action string) (Record, error) {
	op, match := pauseJob, "Suspended, resume to continue playing"
	switch action {
	case "pause":
	case "resume":
		op = resumeJob
		match = "Playing file resumed"
	case "cancel":
		op = abortJob
		match = "Aborted playing or paused file."
	default:
		return Record{}, errors.New("unknown job action")
	}
	if err := c.authorize(op); err != nil {
		return Record{}, err
	}
	job, err := c.Record(id)
	if err != nil {
		return Record{}, err
	}
	if job.Kind != "job" {
		return Record{}, errors.New("not a job")
	}
	if action == "pause" && job.State != "running" {
		return Record{}, errors.New("job is not running")
	}
	if action == "resume" && job.State != "paused" && job.State != "tool_change_wait" {
		return Record{}, errors.New("job is not paused or waiting for a tool")
	}
	if action == "cancel" && job.State != "running" && job.State != "paused" && job.State != "tool_change_wait" {
		return Record{}, errors.New("job is not active")
	}
	if action == "cancel" {
		if err = c.transition(id, "cancel_requested", "graceful abort requested; queued motion may drain", nil); err != nil {
			return Record{}, err
		}
	}
	txTimeout := c.cfg.Timeout
	if action == "cancel" {
		txTimeout = max(25*time.Second, c.cfg.Timeout+20*time.Second)
	}
	ctx, cancel := context.WithTimeout(ctx, txTimeout)
	defer cancel()
	epoch := c.haltEpoch.Load()
	err = c.session.transaction(ctx, func(t *transaction) error {
		c.trackHalt(t)
		if t.haltEpoch != epoch {
			return ErrHalted
		}
		if err := c.dispatch(t.ctx, t, op, ""); err != nil {
			return err
		}
		if _, err := readText(t, func(line string) bool { return line == match }); err != nil {
			return err
		}
		if action == "cancel" {
			return c.waitCancelIdle(t, 20*time.Second)
		}
		return nil
	})
	if err != nil {
		_ = c.transition(id, outcome(err), err.Error(), nil)
		return Record{}, err
	}
	state := map[string]string{"pause": "paused", "resume": "running", "cancel": "canceled"}[action]
	if err = c.transition(id, state, match, nil); err != nil {
		return Record{}, err
	}
	return c.Record(id)
}

func (c *Controller) waitCancelIdle(t *transaction, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		if err := c.dispatch(t.ctx, t, queryStatus, ""); err != nil {
			return err
		}
		var report *protocol.Report
		for report == nil {
			f, err := t.next()
			if err != nil {
				return err
			}
			if f.Type == protocol.Status {
				r, e := protocol.ParseReport(string(f.Data))
				if e != nil {
					return e
				}
				report = &r
			}
		}
		if report.State == "Alarm" {
			return errors.New("machine entered Alarm during cancel")
		}
		spindleStopped := len(report.Spindle) > 0 && report.Spindle[0] == 0
		if c.cfg.Capability == Simulation && len(report.Spindle) == 0 {
			spindleStopped = true
		}
		if report.State == "Idle" && spindleStopped {
			s := c.session.snapshot()
			if !s.Stale && s.Generation == t.generation {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("machine did not return to Idle with spindle stopped after abort (state=%s): %w", report.State, context.DeadlineExceeded)
		}
		select {
		case <-t.stop:
			return ErrHalted
		case <-t.ctx.Done():
			return t.ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}
func (c *Controller) Command(ctx context.Context, command string) (map[string]any, error) {
	if err := c.authorize(rawCommand); err != nil {
		return nil, err
	}
	if err := singleCommand(command); err != nil {
		return nil, err
	}
	if err := c.acquire(); err != nil {
		return nil, err
	}
	defer c.release()
	ctx, cancel := c.timeout(ctx)
	defer cancel()
	err := c.session.transaction(ctx, func(t *transaction) error { return c.dispatch(ctx, t, rawCommand, command) })
	// An arbitrary command may have no acknowledgement. Quarantine this stream
	// so a delayed reply cannot satisfy a later typed transaction. No replay.
	c.session.mu.Lock()
	conn := c.session.conn
	c.session.mu.Unlock()
	if conn != nil {
		c.session.drop(conn, ErrDisconnected)
	}
	return map[string]any{"transmitted": err == nil, "firmware_accepted": nil, "physical_completion": nil}, err
}
func (c *Controller) Control(ctx context.Context, action string) (map[string]any, error) {
	if c.cfg.Capability == JawIndication {
		c.mu.Lock()
		running := c.jawRunning
		c.mu.Unlock()
		if action != "halt" || !running {
			return nil, ErrForbidden
		}
	}
	op := haltControl
	switch action {
	case "halt":
	case "hold":
		op = holdControl
	case "resume":
		op = resumeControl
	default:
		return nil, errors.New("unknown realtime control")
	}
	if err := c.authorize(op); err != nil {
		return nil, err
	}
	g := c.session.snapshot().Generation
	limit := c.cfg.Timeout
	if op == haltControl {
		limit = 200 * time.Millisecond
		c.mu.Lock()
		c.haltEpoch.Add(1)
		close(c.sequenceStop)
		c.sequenceStop = make(chan struct{})
		c.armedGeneration = 0
		c.mu.Unlock()
		c.downgradeAutonomousOnFault("emergency halt issued")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	result := map[string]any{"transmitted": false, "stopped_confirmed": false, "action": action, "generation": g}
	if op == haltControl {
		c.transferMu.Lock()
		transferring := c.transfer
		c.transferMu.Unlock()
		if transferring && c.wireProtocol() == "legacy" {
			// Halt is not a control byte inside XMODEM. Do not inject it into payload.
			c.dropGeneration(g, ErrHalted)
			result["detail"] = "text file transfer interrupted; halt was not transmitted"
			return result, ErrHalted
		}
		if transferring {
			if err := c.session.write(ctx, g, protocol.Frame{Type: protocol.FileCancel, Data: []byte("ok\r\n")}); err != nil {
				c.dropGeneration(g, err)
				return result, err
			}
		}
	}
	t := &transaction{s: c.session, ctx: ctx, generation: g}
	err := c.dispatch(ctx, t, op, "")
	result["transmitted"] = err == nil
	if err != nil && op == haltControl {
		c.dropGeneration(g, err)
	}
	result["observation"] = c.Status()
	c.Events.Publish("control", result)
	return result, err
}

func (c *Controller) dropGeneration(g uint64, err error) {
	c.session.mu.Lock()
	conn := c.session.conn
	current := c.session.generation
	c.session.mu.Unlock()
	if conn != nil && current == g {
		c.session.drop(conn, err)
	}
}
