package workspace

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	minCalibrationKc11Scale = 0.25
	maxCalibrationKc11Scale = 2.50
	minStickoutForceScale   = 0.35
	maxStickoutForceScale   = 1.50
)

// CuttingCalibration stores empirical cutting physics and chatter-envelope
// measurements learned from real machine runs, keyed by workpiece material and
// physical tool geometry fingerprint (independent of tool-crib slot number).
type CuttingCalibration struct {
	ID                  string    `json:"id"`
	Material            string    `json:"material"`
	ToolSignature       string    `json:"tool_signature"`
	ToolFamily          string    `json:"tool_family,omitempty"`
	ToolLabel           string    `json:"tool_label,omitempty"`
	ReferenceStickoutMM float64   `json:"reference_stickout_mm,omitempty"`
	Kc11Scale           float64   `json:"kc11_scale,omitempty"`
	MaxPowerW           float64   `json:"max_power_w,omitempty"`
	MaxForceN           float64   `json:"max_force_n,omitempty"`
	MaxDeflectionMM     float64   `json:"max_deflection_mm,omitempty"`
	AvoidChatterHz      []float64 `json:"avoid_chatter_hz,omitempty"`
	SampleCount         int       `json:"sample_count,omitempty"`
	Confidence          string    `json:"confidence,omitempty"` // "low", "medium", "high"
	SourceJobIDs        []string  `json:"source_job_ids,omitempty"`
	Notes               string    `json:"notes,omitempty"`
	UpdatedAt           time.Time `json:"updated_at,omitempty"`
}

// ResolvedToolCalibration is the effective calibration applied to one CutTool
// in a given material, after exact/family matching and stickout scaling.
type ResolvedToolCalibration struct {
	CalibrationID  string    `json:"calibration_id"`
	MatchKind      string    `json:"match_kind"` // "exact" or "family"
	ToolSignature  string    `json:"tool_signature"`
	Kc11Scale      float64   `json:"kc11_scale"`
	MaxPowerW      float64   `json:"max_power_w,omitempty"`
	MaxForceN      float64   `json:"max_force_n,omitempty"`
	MaxDeflection  float64   `json:"max_deflection_mm,omitempty"`
	AvoidChatterHz []float64 `json:"avoid_chatter_hz,omitempty"`
}

func normalizeToolKindForSignature(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return "endmill"
	}
	return k
}

func normalizeToolMaterialForSignature(mat string) string {
	m := strings.ToLower(strings.TrimSpace(mat))
	if m == "" {
		return "carbide"
	}
	return m
}

// ToolSignature returns a deterministic physical fingerprint for a cutter based
// on its kind, diameter, flute count, substrate material, and specialty tip
// geometry. Tool slot number and stickout are intentionally excluded so
// renumbering a tool crib never mis-keys a calibration.
func ToolSignature(tool CutTool) string {
	kind := normalizeToolKindForSignature(tool.Kind)
	mat := normalizeToolMaterialForSignature(tool.ToolMaterial)
	flutes := tool.Flutes
	if flutes <= 0 {
		flutes = 2
	}
	diam := math.Round(tool.DiameterMM*100.0) / 100.0
	var b strings.Builder
	fmt.Fprintf(&b, "%s:d%.2f:f%d:%s", kind, diam, flutes, mat)
	if kind != "ballnose" && tool.CornerRadiusMM > 0.005 {
		fmt.Fprintf(&b, ":r%.2f", math.Round(tool.CornerRadiusMM*100.0)/100.0)
	}
	if (kind == "chamfer" || kind == "vbit" || kind == "drill") && tool.TipAngleDeg > 0 {
		fmt.Fprintf(&b, ":a%.1f", math.Round(tool.TipAngleDeg*10.0)/10.0)
	}
	return b.String()
}

// ToolFamilySignature returns the broader cutter family key (kind + flutes +
// substrate material) used as a fallback for Kc11Scale only when an exact
// diameter match does not yet exist.
func ToolFamilySignature(tool CutTool) string {
	kind := normalizeToolKindForSignature(tool.Kind)
	mat := normalizeToolMaterialForSignature(tool.ToolMaterial)
	flutes := tool.Flutes
	if flutes <= 0 {
		flutes = 2
	}
	return fmt.Sprintf("%s:f%d:%s", kind, flutes, mat)
}

// CalibrationKey builds the canonical storage ID for a material + tool signature.
func CalibrationKey(material, toolSignature string) string {
	return strings.ToLower(strings.TrimSpace(material)) + "|" + strings.ToLower(strings.TrimSpace(toolSignature))
}

// ValidateCuttingCalibration normalizes and checks a CuttingCalibration before persistence.
func ValidateCuttingCalibration(c *CuttingCalibration) error {
	if c == nil {
		return errors.New("calibration is required")
	}
	matLimits, err := resolveMaterial(c.Material)
	if err != nil {
		return err
	}
	c.Material = matLimits.Name
	c.ToolSignature = strings.ToLower(strings.TrimSpace(c.ToolSignature))
	if c.ToolSignature == "" || len(c.ToolSignature) > 120 {
		return errors.New("tool_signature must contain 1–120 characters")
	}
	c.ToolFamily = strings.ToLower(strings.TrimSpace(c.ToolFamily))
	if c.ToolFamily == "" {
		// Derive family from "kind:dX.XX:fN:mat..." when omitted.
		parts := strings.Split(c.ToolSignature, ":")
		if len(parts) >= 4 {
			c.ToolFamily = parts[0] + ":" + parts[2] + ":" + parts[3]
		}
	}
	c.ID = CalibrationKey(c.Material, c.ToolSignature)
	c.ToolLabel = strings.TrimSpace(c.ToolLabel)
	c.Notes = strings.TrimSpace(c.Notes)
	if len(c.Notes) > 1000 {
		return errors.New("calibration notes must be at most 1000 characters")
	}
	if c.Kc11Scale != 0 {
		if !finite(c.Kc11Scale) || c.Kc11Scale < minCalibrationKc11Scale || c.Kc11Scale > maxCalibrationKc11Scale {
			return fmt.Errorf("kc11_scale must be between %.2f and %.2f", minCalibrationKc11Scale, maxCalibrationKc11Scale)
		}
	}
	if c.MaxPowerW < 0 || !finite(c.MaxPowerW) || c.MaxPowerW > 1000 {
		return errors.New("max_power_w must be between 0 and 1000")
	}
	if c.MaxForceN < 0 || !finite(c.MaxForceN) || c.MaxForceN > 500 {
		return errors.New("max_force_n must be between 0 and 500")
	}
	if c.MaxDeflectionMM < 0 || !finite(c.MaxDeflectionMM) || c.MaxDeflectionMM > 1.0 {
		return errors.New("max_deflection_mm must be between 0 and 1.0")
	}
	if c.ReferenceStickoutMM < 0 || !finite(c.ReferenceStickoutMM) || c.ReferenceStickoutMM > 150 {
		return errors.New("reference_stickout_mm must be between 0 and 150")
	}
	cleanHz := make([]float64, 0, len(c.AvoidChatterHz))
	for _, hz := range c.AvoidChatterHz {
		if finite(hz) && hz >= 100 && hz <= 10000 {
			cleanHz = append(cleanHz, math.Round(hz*10.0)/10.0)
		}
	}
	c.AvoidChatterHz = cleanHz
	switch strings.ToLower(strings.TrimSpace(c.Confidence)) {
	case "", "low", "medium", "high":
		if c.Confidence == "" {
			if c.SampleCount >= 80 {
				c.Confidence = "high"
			} else if c.SampleCount >= 20 {
				c.Confidence = "medium"
			} else {
				c.Confidence = "low"
			}
		}
	default:
		return fmt.Errorf("unsupported confidence %q", c.Confidence)
	}
	return nil
}

// ResolveToolCalibration finds the best empirical calibration for (material, tool),
// matching exact physical ToolSignature first (scaling force limits with stickout^3)
// and falling back to ToolFamilySignature for Kc11Scale only.
func ResolveToolCalibration(material string, tool CutTool, cals []CuttingCalibration) (ResolvedToolCalibration, bool) {
	if len(cals) == 0 {
		return ResolvedToolCalibration{}, false
	}
	mat := strings.ToLower(strings.TrimSpace(material))
	if resolvedMat, err := resolveMaterial(material); err == nil {
		mat = resolvedMat.Name
	}
	sig := ToolSignature(tool)
	fam := ToolFamilySignature(tool)

	var familyMatch *CuttingCalibration
	for i := range cals {
		c := &cals[i]
		cMat := strings.ToLower(strings.TrimSpace(c.Material))
		if resolvedCMat, err := resolveMaterial(c.Material); err == nil {
			cMat = resolvedCMat.Name
		}
		if cMat != mat {
			continue
		}
		if strings.ToLower(strings.TrimSpace(c.ToolSignature)) == sig {
			scale := c.Kc11Scale
			if scale <= 0 {
				scale = 1.0
			}
			maxForce := c.MaxForceN
			if maxForce > 0 && c.ReferenceStickoutMM > 0 && tool.StickoutMM > 0 {
				// Cantilever deflection delta ~ F * L^3 / (3EI); keep constant deflection ceiling as stickout changes.
				ratio := c.ReferenceStickoutMM / tool.StickoutMM
				stickScale := math.Pow(ratio, 3.0)
				if stickScale < minStickoutForceScale {
					stickScale = minStickoutForceScale
				}
				if stickScale > maxStickoutForceScale {
					stickScale = maxStickoutForceScale
				}
				maxForce = math.Round(maxForce*stickScale*10.0) / 10.0
			}
			return ResolvedToolCalibration{
				CalibrationID:  c.ID,
				MatchKind:      "exact",
				ToolSignature:  sig,
				Kc11Scale:      scale,
				MaxPowerW:      c.MaxPowerW,
				MaxForceN:      maxForce,
				MaxDeflection:  c.MaxDeflectionMM,
				AvoidChatterHz: append([]float64(nil), c.AvoidChatterHz...),
			}, true
		}
		if familyMatch == nil && c.ToolFamily != "" && strings.ToLower(strings.TrimSpace(c.ToolFamily)) == fam && c.Kc11Scale > 0 {
			familyMatch = c
		}
	}
	if familyMatch != nil {
		return ResolvedToolCalibration{
			CalibrationID: familyMatch.ID,
			MatchKind:     "family",
			ToolSignature: familyMatch.ToolSignature,
			Kc11Scale:     familyMatch.Kc11Scale,
		}, true
	}
	return ResolvedToolCalibration{}, false
}
