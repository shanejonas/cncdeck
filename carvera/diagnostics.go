package carvera

// Severity levels for structured diagnostics.
const (
	SeverityBlocker = "blocker"
	SeverityWarning = "warning"
	SeverityInfo    = "info"
)

// Canonical diagnostic codes for machine readiness, setup, program review, and autonomy checks.
const (
	DiagNotHomed             = "not_homed"
	DiagLidOpen              = "lid_open"
	DiagLidUnverified        = "lid_unverified"
	DiagSpindleActive        = "spindle_active"
	DiagLaserActive          = "laser_active"
	DiagEstopActive          = "estop_active"
	DiagProbeTriggered       = "probe_triggered"
	DiagSetterTriggered      = "setter_triggered"
	DiagDisconnected         = "disconnected"
	DiagStaleStatus          = "stale_status"
	DiagNotIdle              = "not_idle"
	DiagUnsupportedFirmware  = "unsupported_firmware"
	DiagIdentityChanged      = "identity_changed"
	DiagNotArmed             = "not_armed"
	DiagCapabilityRestricted = "capability_restricted"
	DiagTLOMismatch          = "tlo_mismatch"
	DiagFixtureOverlap       = "fixture_overlap"
	DiagRapidIntoStock       = "rapid_into_stock"
	DiagToolMismatch         = "tool_mismatch"
	DiagAutonomyBlocked      = "autonomy_blocked"
	DiagApprovalRequired     = "approval_required"
)

// DiagnosticItem describes a single machine, setup, program, or policy finding.
type DiagnosticItem struct {
	Code            string    `json:"code"`
	Severity        string    `json:"severity"` // "blocker", "warning", "info"
	Message         string    `json:"message"`
	Line            int       `json:"line,omitempty"`
	Coordinates     []float64 `json:"coordinates_mm,omitempty"`
	SuggestedAction string    `json:"suggested_action,omitempty"`
}

var defaultSuggestedActions = map[string]string{
	DiagNotHomed:             "Run XYZ homing ($H) before starting motion.",
	DiagLidOpen:              "Close the enclosure lid before starting the spindle or cutting.",
	DiagLidUnverified:        "Complete the operator cover input check in System → Physical input commissioning to verify lid polarity.",
	DiagSpindleActive:        "Wait for the spindle to stop and verify 0 RPM before continuing.",
	DiagLaserActive:          "Turn off the laser output before continuing.",
	DiagEstopActive:          "Release the emergency-stop button and clear the alarm.",
	DiagProbeTriggered:       "Release or disconnect the probe so the probe input reads inactive.",
	DiagSetterTriggered:      "Clear the tool setter so the calibration input reads inactive.",
	DiagDisconnected:         "Reconnect to the machine and verify status before continuing.",
	DiagStaleStatus:          "Wait for a fresh status report from the machine.",
	DiagNotIdle:              "Wait for the machine to return to Idle state.",
	DiagUnsupportedFirmware:  "Connect to a supported Carvera Air model running verified firmware 2.2.0c.",
	DiagIdentityChanged:      "Restart CNCdeck and inspect the machine profile again.",
	DiagNotArmed:             "Arm the simulator motion session before sending moves.",
	DiagCapabilityRestricted: "Restart CNCdeck with the required hardware capability enabled.",
	DiagTLOMismatch:          "Recalibrate the active tool on the tool setter so status and coordinate TLO values match.",
	DiagFixtureOverlap:       "Adjust toolpath, tool stickout, or fixture placement to clear the overlap.",
	DiagRapidIntoStock:       "Raise the retract or clearance height above the stock before rapid moves.",
	DiagToolMismatch:         "Install and prepare the tool required by the program or probe cycle.",
	DiagAutonomyBlocked:      "Raise the autonomy policy level or perform this action as a human operator.",
	DiagApprovalRequired:     "Submit a proposal and wait for human operator approval.",
}

// SuggestedActionFor returns the default operator action for a canonical diagnostic code.
func SuggestedActionFor(code string) string {
	return defaultSuggestedActions[code]
}

// NewDiagnostic builds a DiagnosticItem, filling in the default suggested action when omitted.
func NewDiagnostic(code, severity, message, suggestedAction string) DiagnosticItem {
	if suggestedAction == "" {
		suggestedAction = SuggestedActionFor(code)
	}
	return DiagnosticItem{
		Code:            code,
		Severity:        severity,
		Message:         message,
		SuggestedAction: suggestedAction,
	}
}

// NewBlocker constructs a blocker-severity DiagnosticItem.
func NewBlocker(code, message, suggestedAction string) DiagnosticItem {
	return NewDiagnostic(code, SeverityBlocker, message, suggestedAction)
}

// NewWarning constructs a warning-severity DiagnosticItem.
func NewWarning(code, message, suggestedAction string) DiagnosticItem {
	return NewDiagnostic(code, SeverityWarning, message, suggestedAction)
}

// NewInfo constructs an info-severity DiagnosticItem.
func NewInfo(code, message, suggestedAction string) DiagnosticItem {
	return NewDiagnostic(code, SeverityInfo, message, suggestedAction)
}

func diagMessage(message, fallback string) string {
	if message != "" {
		return message
	}
	return fallback
}

func copyCoords(coords []float64) []float64 {
	if len(coords) == 0 {
		return nil
	}
	out := make([]float64, len(coords))
	copy(out, coords)
	return out
}

func BlockerNotHomed(message string) DiagnosticItem {
	return NewBlocker(DiagNotHomed, diagMessage(message, "XYZ homing is unconfirmed"), "")
}

func BlockerLidOpen(message string) DiagnosticItem {
	return NewBlocker(DiagLidOpen, diagMessage(message, "Enclosure lid is open."), "")
}

func BlockerLidUnverified(message string) DiagnosticItem {
	return NewBlocker(DiagLidUnverified, diagMessage(message, "Cover input polarity is unverified; lid position is unknown."), "")
}

func WarningLidUnverified(message string) DiagnosticItem {
	return NewWarning(DiagLidUnverified, diagMessage(message, "Cover input polarity is unverified; lid position is unknown."), "")
}

func BlockerSpindleActive(message string) DiagnosticItem {
	return NewBlocker(DiagSpindleActive, diagMessage(message, "Spindle is active or zero speed is unconfirmed."), "")
}

func BlockerLaserActive(message string) DiagnosticItem {
	return NewBlocker(DiagLaserActive, diagMessage(message, "Laser output is active or unconfirmed off."), "")
}

func BlockerEstopActive(message string) DiagnosticItem {
	return NewBlocker(DiagEstopActive, diagMessage(message, "Emergency-stop input must be clear."), "")
}

func BlockerProbeTriggered(message string) DiagnosticItem {
	return NewBlocker(DiagProbeTriggered, diagMessage(message, "Probe input is triggered or unknown."), "")
}

func BlockerSetterTriggered(message string) DiagnosticItem {
	return NewBlocker(DiagSetterTriggered, diagMessage(message, "Tool-setter input is triggered or unknown."), "")
}

func BlockerDisconnected(message string) DiagnosticItem {
	return NewBlocker(DiagDisconnected, diagMessage(message, "Machine connection is offline."), "")
}

func BlockerStaleStatus(message string) DiagnosticItem {
	return NewBlocker(DiagStaleStatus, diagMessage(message, "Fresh connection status required."), "")
}

func BlockerNotIdle(message string) DiagnosticItem {
	return NewBlocker(DiagNotIdle, diagMessage(message, "Machine must be Idle."), "")
}

func BlockerUnsupportedFirmware(message string) DiagnosticItem {
	return NewBlocker(DiagUnsupportedFirmware, diagMessage(message, "Unsupported firmware or model."), "")
}

func BlockerIdentityChanged(message string) DiagnosticItem {
	return NewBlocker(DiagIdentityChanged, diagMessage(message, "Machine identity or firmware changed; restart and inspect again."), "")
}

func BlockerNotArmed(message string) DiagnosticItem {
	return NewBlocker(DiagNotArmed, diagMessage(message, "Motion session is not armed."), "")
}

func BlockerCapabilityRestricted(message string) DiagnosticItem {
	return NewBlocker(DiagCapabilityRestricted, diagMessage(message, "Operation is disabled for the current capability."), "")
}

func BlockerTLOMismatch(message string) DiagnosticItem {
	return NewBlocker(DiagTLOMismatch, diagMessage(message, "Tool length offset reports disagree or do not match expected value."), "")
}

func BlockerFixtureOverlap(message string, line int, coordinates []float64) DiagnosticItem {
	d := NewBlocker(DiagFixtureOverlap, diagMessage(message, "Toolpath overlaps modeled fixture geometry."), "")
	d.Line = line
	d.Coordinates = copyCoords(coordinates)
	return d
}

func BlockerRapidIntoStock(message string, line int, coordinates []float64) DiagnosticItem {
	d := NewBlocker(DiagRapidIntoStock, diagMessage(message, "Rapid move intersects stock envelope."), "")
	d.Line = line
	d.Coordinates = copyCoords(coordinates)
	return d
}

func BlockerToolMismatch(message string) DiagnosticItem {
	return NewBlocker(DiagToolMismatch, diagMessage(message, "active tool does not match expected tool"), "")
}

func BlockerAutonomyBlocked(message string) DiagnosticItem {
	return NewBlocker(DiagAutonomyBlocked, diagMessage(message, "action is disallowed by the current autonomy policy"), "")
}

func WarningApprovalRequired(message string) DiagnosticItem {
	return NewWarning(DiagApprovalRequired, diagMessage(message, "human operator approval is required before executing this action"), "")
}
