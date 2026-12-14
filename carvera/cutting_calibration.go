package carvera

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"cncdeck/workspace"
)

const cuttingCalibrationsSettingKey = "cutting_calibrations"

// ErrCalibrationNotFound is returned when a cutting calibration ID does not exist.
var ErrCalibrationNotFound = errors.New("cutting calibration not found")

// ToolSignatureForDefinition returns the physical geometry fingerprint for a
// cutting ToolDefinition, or "" for non-cutting probes.
func ToolSignatureForDefinition(td ToolDefinition) string {
	ct, ok := CutToolFromDefinition(td)
	if !ok {
		return ""
	}
	return workspace.ToolSignature(ct)
}

func (c *Controller) loadCuttingCalibrationsLocked() ([]workspace.CuttingCalibration, error) {
	if c.store == nil || c.store.db == nil {
		return []workspace.CuttingCalibration{}, nil
	}
	var list []workspace.CuttingCalibration
	err := c.store.setting(cuttingCalibrationsSettingKey, &list)
	if errors.Is(err, sql.ErrNoRows) {
		return []workspace.CuttingCalibration{}, nil
	}
	if err != nil {
		return nil, err
	}
	sortCuttingCalibrations(list)
	return list, nil
}

func sortCuttingCalibrations(list []workspace.CuttingCalibration) {
	slices.SortFunc(list, func(a, b workspace.CuttingCalibration) int {
		if cmp := strings.Compare(a.Material, b.Material); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ToolSignature, b.ToolSignature)
	})
}

// CuttingCalibrations returns all learned cutting physics calibrations persisted
// in SQLite, ordered by material and physical tool signature.
func (c *Controller) CuttingCalibrations() ([]workspace.CuttingCalibration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loadCuttingCalibrationsLocked()
}

// UpsertCuttingCalibration validates and saves a cutting calibration keyed by
// (material, physical tool_signature) into SQLite.
func (c *Controller) UpsertCuttingCalibration(cal workspace.CuttingCalibration) (workspace.CuttingCalibration, error) {
	if err := workspace.ValidateCuttingCalibration(&cal); err != nil {
		return workspace.CuttingCalibration{}, err
	}
	cal.UpdatedAt = time.Now().UTC()

	c.mu.Lock()
	list, err := c.loadCuttingCalibrationsLocked()
	if err != nil {
		c.mu.Unlock()
		return workspace.CuttingCalibration{}, err
	}
	replaced := false
	for i := range list {
		if list[i].ID == cal.ID {
			if len(cal.SourceJobIDs) == 0 && len(list[i].SourceJobIDs) > 0 {
				cal.SourceJobIDs = append([]string(nil), list[i].SourceJobIDs...)
			}
			list[i] = cal
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, cal)
	}
	sortCuttingCalibrations(list)
	if c.store == nil || c.store.db == nil {
		c.mu.Unlock()
		return workspace.CuttingCalibration{}, errors.New("calibration store is unavailable")
	}
	err = c.store.setSetting(cuttingCalibrationsSettingKey, list)
	c.mu.Unlock()
	if err != nil {
		return workspace.CuttingCalibration{}, err
	}
	if c.Events != nil {
		c.Events.Publish("cutting_calibration", list)
	}
	return cal, nil
}

// DeleteCuttingCalibration removes a learned calibration by its canonical ID
// ("<material>|<tool_signature>").
func (c *Controller) DeleteCuttingCalibration(id string) error {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return ErrCalibrationNotFound
	}
	c.mu.Lock()
	list, err := c.loadCuttingCalibrationsLocked()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	idx := -1
	for i := range list {
		if strings.ToLower(list[i].ID) == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		c.mu.Unlock()
		return ErrCalibrationNotFound
	}
	list = append(list[:idx], list[idx+1:]...)
	if c.store == nil || c.store.db == nil {
		c.mu.Unlock()
		return errors.New("calibration store is unavailable")
	}
	err = c.store.setSetting(cuttingCalibrationsSettingKey, list)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if c.Events != nil {
		c.Events.Publish("cutting_calibration", list)
	}
	return nil
}
