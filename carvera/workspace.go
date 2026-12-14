package carvera

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"time"

	"cncdeck/workspace"
)

// Workspace operations only read/write local storage. They never acquire the
// wire session, change the machine's work origin, or dispatch commands.
func (c *Controller) Workspace() (workspace.Setup, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.workspace()
}
func (c *Controller) workspace() (workspace.Setup, error) {
	var s workspace.Setup
	err := c.store.setting("workspace", &s)
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.Default(), nil
	}
	s = workspace.Migrate(s)
	workspace.NormalizeStockOrientation(&s)
	workspace.RefreshDependencies(&s)
	return s, err
}
func (c *Controller) SaveWorkspace(s workspace.Setup) (workspace.Setup, error) {
	c.mu.Lock()
	saved, err := c.saveWorkspaceLocked(s, false, false)
	c.mu.Unlock()
	if err == nil && c.shouldSyncSimulatorWorkpiece() {
		c.syncSimulatorWorkpiece()
	}
	return saved, err
}
func (c *Controller) saveWorkspaceLocked(s workspace.Setup, allowReport, allowIntended bool) (workspace.Setup, error) {
	return c.saveWorkspaceLockedOpts(s, allowReport, allowIntended, false)
}
func (c *Controller) saveWorkspaceLockedOpts(s workspace.Setup, allowReport, allowIntended, allowInPlaceHeightEdit bool) (workspace.Setup, error) {
	if c.jawRunning || c.toolChangeRunning || c.machiningJob {
		return s, fmt.Errorf("%w: machine operation in progress", ErrBusy)
	}
	s = workspace.Migrate(s)
	workspace.NormalizeStockOrientation(&s)
	workspace.RefreshDependencies(&s)
	if err := s.Validate(); err != nil {
		return s, err
	}
	old, err := c.workspace()
	if err != nil {
		return s, err
	}
	if old.Revision != s.Revision {
		return old, fmt.Errorf("%w: workspace changed; reload before saving", ErrBusy)
	}
	if !allowInPlaceHeightEdit {
		if err = workspace.CheckPhysicalLock(old, s, allowReport); err != nil {
			return old, err
		}
	}
	if !allowIntended && !reflect.DeepEqual(old.Intended, s.Intended) {
		var expected *workspace.IntendedSetup
		b, _ := json.Marshal(old.Intended)
		_ = json.Unmarshal(b, &expected)
		check := s
		check.Intended = expected
		workspace.RefreshDependencies(&check)
		if !reflect.DeepEqual(check.Intended, s.Intended) {
			return old, errors.New("use the explicit intended-setup commit endpoint")
		}
	}
	// The timestamp belongs to the saved revision, not the caller. Compare the
	// serialized content so an unchanged save does not add history or stale plans.
	s.UpdatedAt = old.UpdatedAt
	current, err := json.Marshal(old)
	if err != nil {
		return old, err
	}
	proposed, err := json.Marshal(s)
	if err != nil {
		return old, err
	}
	if bytes.Equal(current, proposed) {
		return old, nil
	}
	s.Revision++
	s.UpdatedAt = time.Now().UTC()
	b, err := json.Marshal(s)
	if err != nil {
		return s, err
	}
	r := Record{ID: newID(), Kind: "workspace-revision", Target: c.store.target, State: "completed", Result: b, CreatedAt: s.UpdatedAt, UpdatedAt: s.UpdatedAt, Observations: []Observation{{s.UpdatedAt, "completed", "Local setup saved; no machine commands sent"}}}
	rb, err := json.Marshal(r)
	if err != nil {
		return s, err
	}
	tx, err := c.store.db.Begin()
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO settings(target,key,data) VALUES(?,?,?) ON CONFLICT(target,key) DO UPDATE SET data=excluded.data`, c.store.target, "workspace", b); err != nil {
		return s, err
	}
	if _, err = tx.Exec(`INSERT INTO records(id,target,kind,data) VALUES(?,?,?,?)`, r.ID, c.store.target, r.Kind, rb); err != nil {
		return s, err
	}
	return s, tx.Commit()
}
func (c *Controller) WorkspaceHistory() ([]Record, error) { return c.store.list("workspace-revision") }

func (c *Controller) WorkspaceModels() workspace.ModelCache {
	dir := c.cfg.ModelDirectory
	if dir == "" {
		dir = filepath.Join(filepath.Dir(c.cfg.Database), "workspace-models")
	}
	return workspace.ModelCache{Directory: dir}
}

// Report operations change local records only; they send no machine commands.
func (c *Controller) ReportWorkspaceClamp(revision int, id, action string, confirmed bool) (workspace.Setup, error) {
	c.mu.Lock()
	s, e := c.workspace()
	if e != nil {
		c.mu.Unlock()
		return s, e
	}
	if s.Revision != revision {
		c.mu.Unlock()
		return s, fmt.Errorf("%w: setup revision changed", ErrBusy)
	}
	if action != "report-clamped" && action != "report-released" {
		c.mu.Unlock()
		return s, errors.New("invalid clamp report action")
	}
	p, e := workspace.PreviewJaws(workspace.JawRequest{Setup: s, ViseID: id, Action: action, OperatorReported: confirmed})
	if e != nil {
		c.mu.Unlock()
		return s, e
	}
	saved, err := c.saveWorkspaceLocked(p.Setup, true, false)
	syncWP := err == nil && c.sim != nil && c.simWorkpieceSync
	c.mu.Unlock()
	if syncWP {
		c.syncSimulatorWorkpiece()
	}
	return saved, err
}
func (c *Controller) CommitWorkspaceCandidate(revision int, candidate workspace.JawCandidate) (workspace.Setup, error) {
	c.mu.Lock()
	s, e := c.workspace()
	if e != nil {
		c.mu.Unlock()
		return s, e
	}
	if s.Revision != revision {
		c.mu.Unlock()
		return s, fmt.Errorf("%w: setup revision changed", ErrBusy)
	}
	next, e := workspace.CommitCandidate(s, candidate)
	if e != nil {
		c.mu.Unlock()
		return s, e
	}
	saved, err := c.saveWorkspaceLocked(next, false, true)
	syncWP := err == nil && c.sim != nil && c.simWorkpieceSync
	c.mu.Unlock()
	if syncWP {
		c.syncSimulatorWorkpiece()
	}
	return saved, err
}

// UpdateWorkspaceStock updates stock dimensions, optional parallel/support height,
// and optional physically measured vise step height. When only stock height (Z)
// changes on already-seated stock and reseat is false, SeatState ("planned") is
// preserved (even while ClampState is "operator-reported" for multi-stage cuts).
// When reseat is true, stock is re-seated against the active mounted fixed jaw.
func (c *Controller) UpdateWorkspaceStock(size workspace.Vec3, supportHeight *float64, measuredStep *float64, reseat bool) (workspace.Setup, error) {
	for _, dim := range size {
		if !finite(dim) || dim <= 0 || dim > 1000 {
			return workspace.Setup{}, errors.New("stock dimensions must be positive finite values up to 1000 mm")
		}
	}
	if supportHeight != nil && (!finite(*supportHeight) || *supportHeight < 0 || *supportHeight > 500) {
		return workspace.Setup{}, errors.New("support height must be between 0 and 500 mm")
	}
	if measuredStep != nil && (!finite(*measuredStep) || *measuredStep <= 0 || *measuredStep > 20) {
		return workspace.Setup{}, errors.New("measured step height must be greater than 0 and at most 20 mm")
	}

	c.mu.Lock()
	s, err := c.workspace()
	if err != nil {
		c.mu.Unlock()
		return s, err
	}

	viseIdx := -1
	if s.Stock.Holding.ViseID != "" {
		for i := range s.Vises {
			if s.Vises[i].ID == s.Stock.Holding.ViseID {
				viseIdx = i
				break
			}
		}
	}
	if viseIdx < 0 {
		for i := range s.Vises {
			if s.Vises[i].Jaws != nil && s.Vises[i].Jaws.Fixed.Mounted {
				viseIdx = i
				break
			}
		}
	}
	if viseIdx < 0 && len(s.Vises) > 0 {
		viseIdx = 0
	}

	inPlaceHeightOnly := s.Stock.Holding.ClampState == "operator-reported" &&
		!reseat &&
		math.Abs(size[0]-s.Stock.Size[0]) <= 1e-9 &&
		math.Abs(size[1]-s.Stock.Size[1]) <= 1e-9 &&
		(supportHeight == nil || math.Abs(*supportHeight-s.Stock.Holding.SupportHeight) <= 1e-9)

	s.Stock.Size = size
	if measuredStep != nil {
		if viseIdx < 0 || s.Vises[viseIdx].Jaws == nil {
			c.mu.Unlock()
			return s, errors.New("no vise with jaws configured for measured step height")
		}
		step := *measuredStep
		s.Vises[viseIdx].Jaws.MeasuredStepHeightMM = &step
	}
	if supportHeight != nil {
		s.Stock.Holding.SupportHeight = *supportHeight
	}
	if reseat {
		if viseIdx < 0 || s.Vises[viseIdx].Jaws == nil || !s.Vises[viseIdx].Jaws.Fixed.Mounted {
			c.mu.Unlock()
			return s, errors.New("mount the fixed jaw before re-seating stock")
		}
		if err := workspace.PlaceStock(&s, s.Vises[viseIdx].ID); err != nil {
			c.mu.Unlock()
			return s, err
		}
	}

	saved, err := c.saveWorkspaceLockedOpts(s, false, false, inPlaceHeightOnly)
	c.mu.Unlock()
	if err == nil && c.shouldSyncSimulatorWorkpiece() {
		c.syncSimulatorWorkpiece()
	}
	return saved, err
}
