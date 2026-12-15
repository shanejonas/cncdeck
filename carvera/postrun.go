package carvera

import (
	"context"
	"strings"

	"cncdeck/workspace"
)

// AnalyzeFlightRecording correlates a saved flight recording's measured spindle
// telemetry and acoustic chatter streams line-for-line against CutSim physics
// predictions for the exact program that was run, returning per-operation
// scorecards, hotspots, and conservatively damped CuttingCalibration proposals
// keyed by physical tool signature.
func (c *Controller) AnalyzeFlightRecording(ctx context.Context, jobID string) (workspace.PostRunReport, error) {
	rec, err := c.GetFlightRecording(jobID)
	if err != nil {
		return workspace.PostRunReport{}, err
	}

	var program []byte
	if rec.ProgramSHA256 != "" {
		program, _ = c.ProgramBlobBySHA256(rec.ProgramSHA256)
	}
	if len(program) == 0 {
		if _, data, jobErr := c.JobProgram(ctx, rec.JobID); jobErr == nil {
			program = data
		}
	}

	setup, err := c.Workspace()
	if err != nil {
		setup = workspace.Default()
	}

	material := strings.TrimSpace(rec.Material)
	if material == "" {
		material = strings.TrimSpace(setup.Stock.Material)
	}
	if material == "" {
		material = "aluminum_6061"
	}

	// Prefer the tool library snapshot captured at job start so later crib
	// renumbering or edits cannot distort historical analysis.
	toolDefs := rec.ToolsSnapshot
	if len(toolDefs) == 0 {
		toolDefs, _ = c.ListTools()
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

	cals, _ := c.CuttingCalibrations()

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

	return workspace.AnalyzePostRun(workspace.PostRunInput{
		JobID:                rec.JobID,
		JobName:              rec.JobName,
		Material:             material,
		Setup:                setup,
		Program:              program,
		Tools:                cutTools,
		ToolNames:            toolNames,
		StartedAt:            rec.StartedAt,
		EndedAt:              rec.EndedAt,
		Telemetry:            tele,
		Acoustics:            acoustics,
		Alerts:               alerts,
		ExistingCalibrations: cals,
	})
}
