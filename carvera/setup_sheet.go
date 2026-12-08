package carvera

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const setupSheetRecordKind = "setup-sheet"

// Setup operation lifecycle states.
const (
	SetupOpPending    = "pending"
	SetupOpInProgress = "in_progress"
	SetupOpCompleted  = "completed"
	SetupOpSkipped    = "skipped"
)

var (
	ErrSetupSheetNotFound     = errors.New("setup sheet not found")
	ErrSetupOperationNotFound = errors.New("setup operation not found")
)

// SetupOperation describes one machining operation in a multi-operation setup sheet.
type SetupOperation struct {
	ID            string     `json:"id"`
	Order         int        `json:"order"`
	Name          string     `json:"name"`
	Workholding   string     `json:"workholding,omitempty"`
	WCS           string     `json:"wcs"`
	StockSize     [3]float64 `json:"stock_size_mm"`
	RequiredTools []int      `json:"required_tools,omitempty"`
	ProbeNotes    string     `json:"probe_notes,omitempty"`
	JobID         string     `json:"job_id,omitempty"`
	ProgramName   string     `json:"program_name,omitempty"`
	ProgramSHA256 string     `json:"program_sha256,omitempty"`
	Status        string     `json:"status"`
	Notes         string     `json:"notes,omitempty"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
}

// SetupSheet stores a multi-operation machining plan and tracks progress across operations.
type SetupSheet struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	PartNumber string           `json:"part_number,omitempty"`
	Material   string           `json:"material,omitempty"`
	Notes      string           `json:"notes,omitempty"`
	Operations []SetupOperation `json:"operations"`
	CreatedAt  time.Time        `json:"created_at"`
	UpdatedAt  time.Time        `json:"updated_at"`
}

func validSetupWCS(wcs string) bool {
	switch wcs {
	case "G54", "G55", "G56", "G57", "G58", "G59":
		return true
	}
	return false
}

func validSetupOpStatus(status string) bool {
	switch status {
	case SetupOpPending, SetupOpInProgress, SetupOpCompleted, SetupOpSkipped:
		return true
	}
	return false
}

func cloneSetupSheet(sheet SetupSheet) SetupSheet {
	ops := make([]SetupOperation, len(sheet.Operations))
	for i, op := range sheet.Operations {
		opCopy := op
		if op.RequiredTools != nil {
			opCopy.RequiredTools = slices.Clone(op.RequiredTools)
		}
		if op.CompletedAt != nil {
			ts := *op.CompletedAt
			opCopy.CompletedAt = &ts
		}
		ops[i] = opCopy
	}
	sheet.Operations = ops
	return sheet
}

func validateAndNormalizeSetupSheet(sheet *SetupSheet, now time.Time) error {
	sheet.Name = strings.TrimSpace(sheet.Name)
	if n := utf8.RuneCountInString(sheet.Name); n < 1 || n > 120 {
		return errors.New("setup sheet name must contain 1–120 characters")
	}
	sheet.PartNumber = strings.TrimSpace(sheet.PartNumber)
	if utf8.RuneCountInString(sheet.PartNumber) > 80 {
		return errors.New("part_number must be at most 80 characters")
	}
	sheet.Material = strings.TrimSpace(sheet.Material)
	if utf8.RuneCountInString(sheet.Material) > 80 {
		return errors.New("material must be at most 80 characters")
	}
	if utf8.RuneCountInString(sheet.Notes) > 2000 {
		return errors.New("setup sheet notes must be at most 2000 characters")
	}
	if strings.TrimSpace(sheet.ID) == "" {
		sheet.ID = newID()
	} else {
		sheet.ID = strings.TrimSpace(sheet.ID)
	}
	if sheet.Operations == nil {
		sheet.Operations = []SetupOperation{}
	}
	seenIDs := make(map[string]bool, len(sheet.Operations))
	for i := range sheet.Operations {
		op := &sheet.Operations[i]
		op.ID = strings.TrimSpace(op.ID)
		if op.ID == "" {
			op.ID = newID()
		}
		if seenIDs[op.ID] {
			return fmt.Errorf("duplicate operation id %q", op.ID)
		}
		seenIDs[op.ID] = true
		if op.Order <= 0 {
			op.Order = i + 1
		}
		op.Name = strings.TrimSpace(op.Name)
		if n := utf8.RuneCountInString(op.Name); n < 1 || n > 120 {
			return fmt.Errorf("operation %d name must contain 1–120 characters", i+1)
		}
		op.WCS = strings.TrimSpace(op.WCS)
		if op.WCS == "" {
			op.WCS = "G54"
		}
		if !validSetupWCS(op.WCS) {
			return fmt.Errorf("operation %q WCS must be G54–G59", op.Name)
		}
		for _, dim := range op.StockSize {
			if !finite(dim) || dim < 0 || dim > 500 {
				return fmt.Errorf("operation %q stock dimensions must be between 0 and 500 mm", op.Name)
			}
		}
		for _, toolNum := range op.RequiredTools {
			if !validToolNumber(toolNum) {
				return fmt.Errorf("operation %q has invalid required tool %d", op.Name, toolNum)
			}
		}
		op.Status = strings.TrimSpace(op.Status)
		if op.Status == "" {
			op.Status = SetupOpPending
		}
		if !validSetupOpStatus(op.Status) {
			return fmt.Errorf("operation %q has invalid status %q", op.Name, op.Status)
		}
		if utf8.RuneCountInString(op.Workholding) > 200 {
			return fmt.Errorf("operation %q workholding must be at most 200 characters", op.Name)
		}
		if utf8.RuneCountInString(op.ProbeNotes) > 1000 {
			return fmt.Errorf("operation %q probe_notes must be at most 1000 characters", op.Name)
		}
		if utf8.RuneCountInString(op.Notes) > 1000 {
			return fmt.Errorf("operation %q notes must be at most 1000 characters", op.Name)
		}
		if op.Status == SetupOpCompleted && op.CompletedAt == nil {
			ts := now
			op.CompletedAt = &ts
		}
		if op.Status != SetupOpCompleted {
			op.CompletedAt = nil
		}
	}
	slices.SortStableFunc(sheet.Operations, func(a, b SetupOperation) int {
		return a.Order - b.Order
	})
	return nil
}

// ListSetupSheets returns all saved setup sheets ordered by most recently updated first.
func (c *Controller) ListSetupSheets() ([]SetupSheet, error) {
	c.mu.Lock()
	rows, err := c.store.list(setupSheetRecordKind)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := make([]SetupSheet, 0, len(rows))
	for _, rec := range rows {
		var sheet SetupSheet
		if err := json.Unmarshal(rec.Result, &sheet); err != nil {
			return nil, err
		}
		if sheet.Operations == nil {
			sheet.Operations = []SetupOperation{}
		}
		out = append(out, cloneSetupSheet(sheet))
	}
	slices.SortFunc(out, func(a, b SetupSheet) int {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if a.UpdatedAt.Before(b.UpdatedAt) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// GetSetupSheet returns a single setup sheet by ID.
func (c *Controller) GetSetupSheet(id string) (SetupSheet, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	c.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return SetupSheet{}, ErrSetupSheetNotFound
	}
	if err != nil {
		return SetupSheet{}, err
	}
	if rec.Kind != setupSheetRecordKind {
		return SetupSheet{}, ErrSetupSheetNotFound
	}
	var sheet SetupSheet
	if err := json.Unmarshal(rec.Result, &sheet); err != nil {
		return SetupSheet{}, err
	}
	if sheet.Operations == nil {
		sheet.Operations = []SetupOperation{}
	}
	return cloneSetupSheet(sheet), nil
}

// SaveSetupSheet validates and saves a setup sheet, publishing a "setup_sheet" event.
func (c *Controller) SaveSetupSheet(sheet SetupSheet) (SetupSheet, error) {
	sheet = cloneSetupSheet(sheet)
	now := time.Now().UTC()
	if err := validateAndNormalizeSetupSheet(&sheet, now); err != nil {
		return SetupSheet{}, err
	}

	c.mu.Lock()
	var existingRec *Record
	if rec, err := c.store.get(sheet.ID); err == nil {
		if rec.Kind != setupSheetRecordKind {
			c.mu.Unlock()
			return SetupSheet{}, errors.New("record ID belongs to a different record kind")
		}
		var old SetupSheet
		if unmarshalErr := json.Unmarshal(rec.Result, &old); unmarshalErr == nil && !old.CreatedAt.IsZero() {
			sheet.CreatedAt = old.CreatedAt
		}
		existingRec = &rec
	} else if !errors.Is(err, sql.ErrNoRows) {
		c.mu.Unlock()
		return SetupSheet{}, err
	}

	if sheet.CreatedAt.IsZero() {
		sheet.CreatedAt = now
	}
	sheet.UpdatedAt = now
	data, err := json.Marshal(sheet)
	if err != nil {
		c.mu.Unlock()
		return SetupSheet{}, err
	}
	rec := Record{
		ID:        sheet.ID,
		Kind:      setupSheetRecordKind,
		State:     "completed",
		Name:      sheet.Name,
		Result:    data,
		CreatedAt: sheet.CreatedAt,
	}
	if existingRec != nil {
		rec.Observations = existingRec.Observations
	}
	rec.Observations = append(rec.Observations, Observation{
		At:     now,
		State:  "completed",
		Detail: "setup sheet saved",
	})
	if len(rec.Observations) > 64 {
		rec.Observations = rec.Observations[len(rec.Observations)-64:]
	}
	if err := c.store.save(&rec); err != nil {
		c.fatal = err
		c.mu.Unlock()
		c.Events.Publish("storage_error", err.Error())
		return SetupSheet{}, err
	}
	c.mu.Unlock()
	c.Events.Publish("setup_sheet", sheet)
	return cloneSetupSheet(sheet), nil
}

// DeleteSetupSheet removes a setup sheet by ID.
func (c *Controller) DeleteSetupSheet(id string) error {
	c.mu.Lock()
	res, err := c.store.db.Exec(`DELETE FROM records WHERE id=? AND target=? AND kind=?`, id, c.store.target, setupSheetRecordKind)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrSetupSheetNotFound
	}
	c.Events.Publish("setup_sheet_deleted", map[string]string{"id": id})
	return nil
}

// UpdateSetupOperation updates a single operation's status, linked job ID, and notes within a setup sheet.
func (c *Controller) UpdateSetupOperation(sheetID, opID, status, jobID, notes string) (SetupSheet, error) {
	status = strings.TrimSpace(status)
	if !validSetupOpStatus(status) {
		return SetupSheet{}, fmt.Errorf("invalid operation status %q", status)
	}
	if utf8.RuneCountInString(notes) > 1000 {
		return SetupSheet{}, errors.New("operation notes must be at most 1000 characters")
	}

	c.mu.Lock()
	rec, err := c.store.get(sheetID)
	if errors.Is(err, sql.ErrNoRows) {
		c.mu.Unlock()
		return SetupSheet{}, ErrSetupSheetNotFound
	}
	if err != nil {
		c.mu.Unlock()
		return SetupSheet{}, err
	}
	if rec.Kind != setupSheetRecordKind {
		c.mu.Unlock()
		return SetupSheet{}, ErrSetupSheetNotFound
	}
	var sheet SetupSheet
	if err := json.Unmarshal(rec.Result, &sheet); err != nil {
		c.mu.Unlock()
		return SetupSheet{}, err
	}
	now := time.Now().UTC()
	found := false
	for i := range sheet.Operations {
		if sheet.Operations[i].ID == opID {
			op := &sheet.Operations[i]
			op.Status = status
			if jobID != "" {
				op.JobID = strings.TrimSpace(jobID)
			}
			if notes != "" {
				op.Notes = notes
			}
			if status == SetupOpCompleted {
				ts := now
				op.CompletedAt = &ts
			} else {
				op.CompletedAt = nil
			}
			found = true
			break
		}
	}
	if !found {
		c.mu.Unlock()
		return SetupSheet{}, ErrSetupOperationNotFound
	}
	sheet.UpdatedAt = now
	data, err := json.Marshal(sheet)
	if err != nil {
		c.mu.Unlock()
		return SetupSheet{}, err
	}
	rec.Result = data
	rec.Observations = append(rec.Observations, Observation{
		At:     now,
		State:  status,
		Detail: fmt.Sprintf("operation %s -> %s", opID, status),
	})
	if len(rec.Observations) > 64 {
		rec.Observations = rec.Observations[len(rec.Observations)-64:]
	}
	if err := c.store.save(&rec); err != nil {
		c.fatal = err
		c.mu.Unlock()
		c.Events.Publish("storage_error", err.Error())
		return SetupSheet{}, err
	}
	c.mu.Unlock()
	c.Events.Publish("setup_sheet", sheet)
	return cloneSetupSheet(sheet), nil
}
