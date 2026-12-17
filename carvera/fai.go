package carvera

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	faiReportRecordKind = "fai-report"
	faiPlanRecordKind   = "fai-plan"
)

// ErrFAIReportNotFound is returned when a requested FAI report ID does not exist.
var ErrFAIReportNotFound = errors.New("FAI report not found")

// ErrFAIPlanNotFound is returned when a requested staged FAI plan ID does not exist.
var ErrFAIPlanNotFound = errors.New("FAI plan not found")

// FAIFeatureSpec defines one CAD feature to inspect during a first-article
// inspection plan. TolerancePlusMM and ToleranceMinusMM are non-negative
// limits around NominalMM (-ToleranceMinusMM <= MeasuredMM - NominalMM <= TolerancePlusMM).
type FAIFeatureSpec struct {
	ID                   string           `json:"id"`
	Name                 string           `json:"name"`
	Kind                 string           `json:"kind"` // "bore_diameter", "boss_width", "web_width", "pocket_width", "surface_z"
	NominalMM            float64          `json:"nominal_mm"`
	TolerancePlusMM      float64          `json:"tolerance_plus_mm"`
	ToleranceMinusMM     float64          `json:"tolerance_minus_mm"`
	ProbeSpec            GeneralProbeSpec `json:"probe_spec"`
	Source               string           `json:"source,omitempty"`
	Notes                string           `json:"notes,omitempty"`
	PredictedDeviationMM *float64         `json:"predicted_deviation_mm,omitempty"`
	PredictedYieldPct    *float64         `json:"predicted_yield_pct,omitempty"`
}

// FAIPlan defines a multi-feature first-article inspection routine tied to a
// part, setup sheet, or machining job.
type FAIPlan struct {
	ID              string           `json:"id,omitempty"`
	Name            string           `json:"name"`
	PartNumber      string           `json:"part_number,omitempty"`
	SetupSheetID    string           `json:"setup_sheet_id,omitempty"`
	JobID           string           `json:"job_id,omitempty"`
	Source          string           `json:"source,omitempty"`
	Notes           string           `json:"notes,omitempty"`
	VirtualYieldPct *float64         `json:"virtual_yield_pct,omitempty"`
	Features        []FAIFeatureSpec `json:"features"`
	CreatedAt       time.Time        `json:"created_at,omitempty"`
	UpdatedAt       time.Time        `json:"updated_at,omitempty"`
}

// FAIFeatureResult records the measured value, tolerance verdict, and
// suggested radial compensation for one inspected feature.
type FAIFeatureResult struct {
	ID                    string   `json:"id"`
	Name                  string   `json:"name"`
	Kind                  string   `json:"kind"`
	NominalMM             float64  `json:"nominal_mm"`
	MeasuredMM            float64  `json:"measured_mm"`
	DeviationMM           float64  `json:"deviation_mm"`
	TolerancePlusMM       float64  `json:"tolerance_plus_mm"`
	ToleranceMinusMM      float64  `json:"tolerance_minus_mm"`
	PredictedDeviationMM  *float64 `json:"predicted_deviation_mm,omitempty"`
	PredictedYieldPct     *float64 `json:"predicted_yield_pct,omitempty"`
	Pass                  bool     `json:"pass"`
	SuggestedRadialCompMM float64  `json:"suggested_radial_comp_mm"`
	ProbeRecordID         string   `json:"probe_record_id,omitempty"`
	Error                 string   `json:"error,omitempty"`
}

// FAIReport summarizes the outcome of executing an FAIPlan.
type FAIReport struct {
	ID           string             `json:"id"`
	PlanID       string             `json:"plan_id"`
	Name         string             `json:"name"`
	PartNumber   string             `json:"part_number,omitempty"`
	SetupSheetID string             `json:"setup_sheet_id,omitempty"`
	JobID        string             `json:"job_id,omitempty"`
	Passed       bool               `json:"passed"`
	PassCount    int                `json:"pass_count"`
	FailCount    int                `json:"fail_count"`
	Features     []FAIFeatureResult `json:"features"`
	CreatedAt    time.Time          `json:"created_at"`
	CompletedAt  time.Time          `json:"completed_at"`
}

func normalizeFAIPlan(plan FAIPlan, calibratedBallMM float64) (FAIPlan, error) {
	plan.Name = strings.TrimSpace(plan.Name)
	if n := utf8.RuneCountInString(plan.Name); n < 1 || n > 120 {
		return plan, errors.New("FAI plan name must contain 1–120 characters")
	}
	plan.PartNumber = strings.TrimSpace(plan.PartNumber)
	if utf8.RuneCountInString(plan.PartNumber) > 80 {
		return plan, errors.New("part_number must be at most 80 characters")
	}
	plan.SetupSheetID = strings.TrimSpace(plan.SetupSheetID)
	plan.JobID = strings.TrimSpace(plan.JobID)
	plan.Source = strings.TrimSpace(plan.Source)
	if utf8.RuneCountInString(plan.Source) > 40 {
		return plan, errors.New("FAI plan source must be at most 40 characters")
	}
	plan.Notes = strings.TrimSpace(plan.Notes)
	if utf8.RuneCountInString(plan.Notes) > 800 {
		return plan, errors.New("FAI plan notes must be at most 800 characters")
	}
	if plan.VirtualYieldPct != nil && (!finite(*plan.VirtualYieldPct) || *plan.VirtualYieldPct < 0 || *plan.VirtualYieldPct > 100) {
		return plan, errors.New("virtual_yield_pct must be between 0 and 100")
	}
	plan.ID = strings.TrimSpace(plan.ID)
	if plan.ID == "" {
		plan.ID = newID()
	}
	if len(plan.Features) < 1 || len(plan.Features) > 64 {
		return plan, errors.New("FAI plan must contain 1–64 features")
	}

	features := make([]FAIFeatureSpec, len(plan.Features))
	seenIDs := make(map[string]bool, len(plan.Features))
	for i, feat := range plan.Features {
		feat.ID = strings.TrimSpace(feat.ID)
		if feat.ID == "" {
			feat.ID = newID()
		}
		if seenIDs[feat.ID] {
			return plan, fmt.Errorf("duplicate FAI feature id %q", feat.ID)
		}
		seenIDs[feat.ID] = true

		feat.Name = strings.TrimSpace(feat.Name)
		if n := utf8.RuneCountInString(feat.Name); n < 1 || n > 120 {
			return plan, fmt.Errorf("feature %d name must contain 1–120 characters", i+1)
		}
		if !finite(feat.NominalMM) {
			return plan, fmt.Errorf("feature %q nominal_mm must be finite", feat.Name)
		}
		if !finite(feat.TolerancePlusMM) || feat.TolerancePlusMM < 0 || feat.TolerancePlusMM > 50 {
			return plan, fmt.Errorf("feature %q tolerance_plus_mm must be 0–50 mm", feat.Name)
		}
		if !finite(feat.ToleranceMinusMM) || feat.ToleranceMinusMM < 0 || feat.ToleranceMinusMM > 50 {
			return plan, fmt.Errorf("feature %q tolerance_minus_mm must be 0–50 mm", feat.Name)
		}
		feat.Source = strings.TrimSpace(feat.Source)
		if utf8.RuneCountInString(feat.Source) > 40 {
			return plan, fmt.Errorf("feature %q source must be at most 40 characters", feat.Name)
		}
		feat.Notes = strings.TrimSpace(feat.Notes)
		if utf8.RuneCountInString(feat.Notes) > 300 {
			return plan, fmt.Errorf("feature %q notes must be at most 300 characters", feat.Name)
		}
		if feat.PredictedDeviationMM != nil && (!finite(*feat.PredictedDeviationMM) || math.Abs(*feat.PredictedDeviationMM) > 50) {
			return plan, fmt.Errorf("feature %q predicted_deviation_mm must be within +/-50 mm", feat.Name)
		}
		if feat.PredictedYieldPct != nil && (!finite(*feat.PredictedYieldPct) || *feat.PredictedYieldPct < 0 || *feat.PredictedYieldPct > 100) {
			return plan, fmt.Errorf("feature %q predicted_yield_pct must be between 0 and 100", feat.Name)
		}

		ps := feat.ProbeSpec
		if ps.BallDiameterMM == 0 && calibratedBallMM > 0 {
			ps.BallDiameterMM = calibratedBallMM
		}
		switch feat.Kind {
		case "bore_diameter":
			if feat.NominalMM <= 0 {
				return plan, fmt.Errorf("feature %q bore_diameter requires positive nominal_mm", feat.Name)
			}
			if ps.Routine == "" {
				ps.Routine = "bore_center"
			}
			if ps.Routine != "bore_center" {
				return plan, fmt.Errorf("feature %q bore_diameter requires probe routine bore_center", feat.Name)
			}
			if ps.ExpectedDiameterMM == 0 {
				ps.ExpectedDiameterMM = feat.NominalMM
			}
		case "boss_width":
			if feat.NominalMM <= 0 {
				return plan, fmt.Errorf("feature %q boss_width requires positive nominal_mm", feat.Name)
			}
			if ps.Routine == "" {
				ps.Routine = "boss_center"
			}
			if ps.Routine != "boss_center" {
				return plan, fmt.Errorf("feature %q boss_width requires probe routine boss_center", feat.Name)
			}
			if ps.ExpectedWidthMM == 0 && ps.ExpectedLengthMM == 0 && ps.ExpectedDiameterMM == 0 {
				ps.ExpectedWidthMM = feat.NominalMM
				ps.ExpectedLengthMM = feat.NominalMM
			}
		case "web_width":
			if feat.NominalMM <= 0 {
				return plan, fmt.Errorf("feature %q web_width requires positive nominal_mm", feat.Name)
			}
			if ps.Routine == "" {
				ps.Routine = "web_pocket"
			}
			if ps.Routine != "web_pocket" {
				return plan, fmt.Errorf("feature %q web_width requires probe routine web_pocket", feat.Name)
			}
			if ps.Feature == "" {
				ps.Feature = "web"
			}
			if ps.Feature != "web" {
				return plan, fmt.Errorf("feature %q web_width requires probe feature web", feat.Name)
			}
			if ps.Axis == "" {
				ps.Axis = "X"
			}
			if ps.ExpectedDiameterMM == 0 {
				ps.ExpectedDiameterMM = feat.NominalMM
			}
		case "pocket_width":
			if feat.NominalMM <= 0 {
				return plan, fmt.Errorf("feature %q pocket_width requires positive nominal_mm", feat.Name)
			}
			if ps.Routine == "" {
				ps.Routine = "web_pocket"
			}
			if ps.Routine != "web_pocket" {
				return plan, fmt.Errorf("feature %q pocket_width requires probe routine web_pocket", feat.Name)
			}
			if ps.Feature == "" {
				ps.Feature = "pocket"
			}
			if ps.Feature != "pocket" {
				return plan, fmt.Errorf("feature %q pocket_width requires probe feature pocket", feat.Name)
			}
			if ps.Axis == "" {
				ps.Axis = "X"
			}
			if ps.ExpectedDiameterMM == 0 {
				ps.ExpectedDiameterMM = feat.NominalMM
			}
		case "surface_z":
			if ps.Routine == "" {
				ps.Routine = "z_surface"
			}
			if ps.Routine != "z_surface" {
				return plan, fmt.Errorf("feature %q surface_z requires probe routine z_surface", feat.Name)
			}
		default:
			return plan, fmt.Errorf("feature %q kind must be bore_diameter, boss_width, web_width, pocket_width, or surface_z", feat.Name)
		}

		normPS, err := normalizeGeneralProbeSpec(ps)
		if err != nil {
			return plan, fmt.Errorf("feature %q probe_spec: %w", feat.Name, err)
		}
		feat.ProbeSpec = normPS
		features[i] = feat
	}
	plan.Features = features
	return plan, nil
}

func extractFAIMeasurement(feat FAIFeatureSpec, res GeneralProbeResult) (measured float64, radial bool, err error) {
	switch feat.Kind {
	case "bore_diameter":
		if res.DiameterMM == nil {
			return 0, true, errors.New("probe result did not include bore diameter")
		}
		return *res.DiameterMM, true, nil
	case "boss_width":
		if feat.ProbeSpec.Axis == "Y" {
			if res.LengthMM == nil {
				return 0, true, errors.New("probe result did not include boss Y length")
			}
			return *res.LengthMM, true, nil
		}
		if res.WidthMM == nil {
			return 0, true, errors.New("probe result did not include boss X width")
		}
		return *res.WidthMM, true, nil
	case "web_width", "pocket_width":
		if res.SpanMM == nil {
			return 0, true, errors.New("probe result did not include span")
		}
		return *res.SpanMM, true, nil
	case "surface_z":
		if res.SurfaceZ == nil {
			return 0, false, errors.New("probe result did not include surface Z")
		}
		workZ := *res.SurfaceZ - res.Plan.existingOrigin[2] - res.Plan.TLO
		return workZ, false, nil
	default:
		return 0, false, fmt.Errorf("unsupported FAI feature kind %q", feat.Kind)
	}
}

// RunFAIPlan executes each feature in plan sequentially using
// ReviewGeneralProbe and RunGeneralProbe, checks for halt/cancellation between
// features, evaluates tolerances and suggested radial compensation, persists
// the FAIReport as a "fai-report" record, and publishes a "fai_report" event.
func (c *Controller) RunFAIPlan(ctx context.Context, plan FAIPlan, confirmed bool) (FAIReport, error) {
	if err := c.authorize(generalProbe); err != nil {
		return FAIReport{}, err
	}
	if !confirmed {
		return FAIReport{}, errors.New("confirm the first-article inspection plan before running")
	}

	calibratedBallMM := 0.0
	if cal, err := c.GetProbeCalibration(); err == nil && cal.CalibratedBallDiameterMM > 0 {
		calibratedBallMM = cal.CalibratedBallDiameterMM
	}
	plan, err := normalizeFAIPlan(plan, calibratedBallMM)
	if err != nil {
		return FAIReport{}, err
	}

	// Verify probe tool readiness upfront before creating a persisted FAI report
	// so running FAI with a cutting tool loaded rejects immediately.
	needs3DProbe := false
	for _, feat := range plan.Features {
		if feat.ProbeSpec.Routine != "z_surface" {
			needs3DProbe = true
			break
		}
	}
	snap := c.Status()
	if snap.Report != nil && len(snap.Report.Tool) > 0 {
		activeTool := int(math.Round(snap.Report.Tool[0]))
		if needs3DProbe && activeTool != 999990 {
			return FAIReport{}, errors.New("first-article inspection requires the 3D Touch Probe (T999990) to be loaded")
		}
		if !needs3DProbe && activeTool != 999990 && activeTool != 0 {
			return FAIReport{}, errors.New("first-article inspection requires the 3D Touch Probe (T999990) or Wired Z Probe (T0) to be loaded")
		}
	}

	startEpoch := c.haltEpoch.Load()
	now := time.Now().UTC()
	report := FAIReport{
		ID:           newID(),
		PlanID:       plan.ID,
		Name:         plan.Name,
		PartNumber:   plan.PartNumber,
		SetupSheetID: plan.SetupSheetID,
		JobID:        plan.JobID,
		Features:     make([]FAIFeatureResult, 0, len(plan.Features)),
		CreatedAt:    now,
	}

	var runErr error
	for _, feat := range plan.Features {
		if ctxErr := ctx.Err(); ctxErr != nil {
			runErr = ctxErr
			break
		}
		if c.haltEpoch.Load() != startEpoch {
			runErr = ErrHalted
			break
		}

		fRes := FAIFeatureResult{
			ID:                   feat.ID,
			Name:                 feat.Name,
			Kind:                 feat.Kind,
			NominalMM:            feat.NominalMM,
			TolerancePlusMM:      feat.TolerancePlusMM,
			ToleranceMinusMM:     feat.ToleranceMinusMM,
			PredictedDeviationMM: feat.PredictedDeviationMM,
			PredictedYieldPct:    feat.PredictedYieldPct,
		}

		review, err := c.ReviewGeneralProbe(ctx, feat.ProbeSpec)
		if err != nil {
			fRes.Pass = false
			fRes.Error = err.Error()
			report.FailCount++
			report.Features = append(report.Features, fRes)
			if errors.Is(err, ErrHalted) || errors.Is(err, ErrDisconnected) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				runErr = err
				break
			}
			continue
		}

		if c.haltEpoch.Load() != startEpoch {
			runErr = ErrHalted
			break
		}

		rec, err := c.RunGeneralProbe(ctx, review.ID, true)
		fRes.ProbeRecordID = rec.ID
		if c.haltEpoch.Load() != startEpoch || rec.State == "halted" {
			fRes.Pass = false
			if rec.Error != "" {
				fRes.Error = rec.Error
			} else {
				fRes.Error = ErrHalted.Error()
			}
			report.FailCount++
			report.Features = append(report.Features, fRes)
			runErr = ErrHalted
			break
		}
		if err != nil {
			fRes.Pass = false
			fRes.Error = err.Error()
			report.FailCount++
			report.Features = append(report.Features, fRes)
			if errors.Is(err, ErrHalted) || errors.Is(err, ErrDisconnected) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				runErr = err
				break
			}
			continue
		}
		if rec.State != "completed" {
			fRes.Pass = false
			if rec.Error != "" {
				fRes.Error = rec.Error
			} else {
				fRes.Error = "probe did not complete (state: " + rec.State + ")"
			}
			report.FailCount++
			report.Features = append(report.Features, fRes)
			continue
		}

		var probeRes GeneralProbeResult
		if err := json.Unmarshal(rec.Result, &probeRes); err != nil {
			fRes.Pass = false
			fRes.Error = "failed to decode probe result: " + err.Error()
			report.FailCount++
			report.Features = append(report.Features, fRes)
			continue
		}

		measured, radial, err := extractFAIMeasurement(feat, probeRes)
		if err != nil {
			fRes.Pass = false
			fRes.Error = err.Error()
			report.FailCount++
			report.Features = append(report.Features, fRes)
			continue
		}

		dev := measured - feat.NominalMM
		pass := dev >= -feat.ToleranceMinusMM-1e-9 && dev <= feat.TolerancePlusMM+1e-9
		fRes.MeasuredMM = measured
		fRes.DeviationMM = dev
		fRes.Pass = pass
		if radial {
			fRes.SuggestedRadialCompMM = dev / 2.0
		}
		if pass {
			report.PassCount++
		} else {
			report.FailCount++
		}
		report.Features = append(report.Features, fRes)
	}

	report.CompletedAt = time.Now().UTC()
	report.Passed = runErr == nil && report.FailCount == 0 && len(report.Features) == len(plan.Features)

	state := "completed"
	detail := fmt.Sprintf("FAI finished: %d passed, %d failed", report.PassCount, report.FailCount)
	if runErr != nil {
		state = outcome(runErr)
		detail = runErr.Error()
	}

	data, err := json.Marshal(report)
	if err != nil {
		return report, err
	}
	rec := Record{
		ID:              report.ID,
		Kind:            faiReportRecordKind,
		State:           state,
		RequestedAction: "first-article inspection " + report.Name,
		Name:            report.Name,
		JobID:           report.JobID,
		Result:          data,
		CreatedAt:       report.CreatedAt,
		Observations: []Observation{
			{At: report.CompletedAt, State: state, Detail: detail},
		},
	}
	if runErr != nil {
		rec.Error = runErr.Error()
	}

	c.mu.Lock()
	saveErr := c.store.save(&rec)
	if saveErr != nil {
		c.fatal = saveErr
		c.mu.Unlock()
		c.Events.Publish("storage_error", saveErr.Error())
		return report, saveErr
	}
	c.mu.Unlock()

	c.Events.Publish("fai_report", report)
	return report, runErr
}

// ListFAIReports returns all persisted first-article inspection reports
// ordered newest first.
func (c *Controller) ListFAIReports() ([]FAIReport, error) {
	c.mu.Lock()
	rows, err := c.store.list(faiReportRecordKind)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := make([]FAIReport, 0, len(rows))
	for _, rec := range rows {
		var rep FAIReport
		if err := json.Unmarshal(rec.Result, &rep); err != nil {
			return nil, err
		}
		if rep.ID == "" {
			rep.ID = rec.ID
		}
		if rep.CreatedAt.IsZero() {
			rep.CreatedAt = rec.CreatedAt
		}
		if rep.Features == nil {
			rep.Features = []FAIFeatureResult{}
		}
		out = append(out, rep)
	}
	slices.SortFunc(out, func(a, b FAIReport) int {
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.Before(b.CreatedAt) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// GetFAIReport retrieves a single persisted first-article inspection report by ID.
func (c *Controller) GetFAIReport(id string) (FAIReport, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	c.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return FAIReport{}, ErrFAIReportNotFound
	}
	if err != nil {
		return FAIReport{}, err
	}
	if rec.Kind != faiReportRecordKind {
		return FAIReport{}, ErrFAIReportNotFound
	}
	var rep FAIReport
	if err := json.Unmarshal(rec.Result, &rep); err != nil {
		return FAIReport{}, err
	}
	if rep.ID == "" {
		rep.ID = rec.ID
	}
	if rep.CreatedAt.IsZero() {
		rep.CreatedAt = rec.CreatedAt
	}
	if rep.Features == nil {
		rep.Features = []FAIFeatureResult{}
	}
	return rep, nil
}

// SaveFAIPlan validates and persists a staged first-article inspection plan
// (typically derived by an agent from SolidCraft/CamCraft CAD geometry or
// created by the operator) and publishes an "fai_plan" event.
func (c *Controller) SaveFAIPlan(plan FAIPlan) (FAIPlan, error) {
	if c == nil || c.store == nil {
		return FAIPlan{}, errors.New("controller store is not initialized")
	}
	var calibratedBallMM float64
	if cal, err := c.GetProbeCalibration(); err == nil && cal.CalibratedBallDiameterMM > 0 {
		calibratedBallMM = cal.CalibratedBallDiameterMM
	}
	normalized, err := normalizeFAIPlan(plan, calibratedBallMM)
	if err != nil {
		return FAIPlan{}, err
	}

	now := time.Now().UTC()
	createdAt := now
	c.mu.Lock()
	if existing, getErr := c.store.get(normalized.ID); getErr == nil && existing.Kind == faiPlanRecordKind {
		var prev FAIPlan
		if json.Unmarshal(existing.Result, &prev) == nil && !prev.CreatedAt.IsZero() {
			createdAt = prev.CreatedAt
		} else if !existing.CreatedAt.IsZero() {
			createdAt = existing.CreatedAt
		}
	}
	normalized.CreatedAt = createdAt
	normalized.UpdatedAt = now
	if normalized.Source == "" {
		normalized.Source = "agent"
	}

	raw, marshalErr := json.Marshal(normalized)
	if marshalErr != nil {
		c.mu.Unlock()
		return FAIPlan{}, marshalErr
	}
	rec := Record{
		ID:              normalized.ID,
		Kind:            faiPlanRecordKind,
		State:           "saved",
		RequestedAction: "save FAI plan " + normalized.Name,
		Name:            normalized.Name,
		JobID:           normalized.JobID,
		Result:          raw,
		CreatedAt:       createdAt,
		UpdatedAt:       now,
	}
	if saveErr := c.store.save(&rec); saveErr != nil {
		c.fatal = saveErr
		c.mu.Unlock()
		c.Events.Publish("storage_error", saveErr.Error())
		return FAIPlan{}, saveErr
	}
	c.mu.Unlock()

	if c.Events != nil {
		c.Events.Publish("fai_plan", normalized)
	}
	return normalized, nil
}

// ListFAIPlans returns all staged first-article inspection plans ordered newest first.
func (c *Controller) ListFAIPlans() ([]FAIPlan, error) {
	c.mu.Lock()
	rows, err := c.store.list(faiPlanRecordKind)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := make([]FAIPlan, 0, len(rows))
	for _, rec := range rows {
		var plan FAIPlan
		if err := json.Unmarshal(rec.Result, &plan); err != nil {
			return nil, err
		}
		if plan.ID == "" {
			plan.ID = rec.ID
		}
		if plan.CreatedAt.IsZero() {
			plan.CreatedAt = rec.CreatedAt
		}
		if plan.UpdatedAt.IsZero() {
			plan.UpdatedAt = rec.UpdatedAt
		}
		if plan.Features == nil {
			plan.Features = []FAIFeatureSpec{}
		}
		out = append(out, plan)
	}
	slices.SortFunc(out, func(a, b FAIPlan) int {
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

// GetFAIPlan retrieves a single staged first-article inspection plan by ID.
func (c *Controller) GetFAIPlan(id string) (FAIPlan, error) {
	c.mu.Lock()
	rec, err := c.store.get(id)
	c.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		return FAIPlan{}, ErrFAIPlanNotFound
	}
	if err != nil {
		return FAIPlan{}, err
	}
	if rec.Kind != faiPlanRecordKind {
		return FAIPlan{}, ErrFAIPlanNotFound
	}
	var plan FAIPlan
	if err := json.Unmarshal(rec.Result, &plan); err != nil {
		return FAIPlan{}, err
	}
	if plan.ID == "" {
		plan.ID = rec.ID
	}
	if plan.CreatedAt.IsZero() {
		plan.CreatedAt = rec.CreatedAt
	}
	if plan.UpdatedAt.IsZero() {
		plan.UpdatedAt = rec.UpdatedAt
	}
	if plan.Features == nil {
		plan.Features = []FAIFeatureSpec{}
	}
	return plan, nil
}

// DeleteFAIPlan deletes a staged first-article inspection plan by ID.
func (c *Controller) DeleteFAIPlan(id string) error {
	c.mu.Lock()
	res, err := c.store.db.Exec(`DELETE FROM records WHERE id=? AND target=? AND kind=?`, id, c.store.target, faiPlanRecordKind)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrFAIPlanNotFound
	}
	if c.Events != nil {
		c.Events.Publish("fai_plan_deleted", map[string]string{"id": id})
	}
	return nil
}

// RunSavedFAIPlan loads a staged FAIPlan by ID and executes it on the machine.
func (c *Controller) RunSavedFAIPlan(ctx context.Context, id string, confirmed bool) (FAIReport, error) {
	plan, err := c.GetFAIPlan(strings.TrimSpace(id))
	if err != nil {
		return FAIReport{}, err
	}
	return c.RunFAIPlan(ctx, plan, confirmed)
}
