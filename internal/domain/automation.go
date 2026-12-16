package domain

import (
	"fmt"
	"strings"
	"time"
)

// Automation documents a scheduled job. Its schedule and script path are
// operator-supplied inventory text.
type Automation struct {
	ID                      int64  `yaml:"id" json:"id"`
	Name                    string `yaml:"name" json:"name"`
	Description             string `yaml:"description" json:"description"`
	HostID                  *int64 `yaml:"host_id" json:"host_id"`
	SchedulerKind           string `yaml:"scheduler_kind" json:"scheduler_kind"`
	Schedule                string `yaml:"schedule" json:"schedule"`
	Enabled                 bool   `yaml:"enabled" json:"enabled"`
	ScriptPath              string `yaml:"script_path" json:"script_path"`
	Notes                   string `yaml:"notes" json:"notes"`
	ExpectedIntervalMinutes int64  `yaml:"expected_interval_minutes" json:"expected_interval_minutes"`
	AlertsEnabled           bool   `yaml:"alerts_enabled" json:"alerts_enabled"`

	PauseNeedsObservation bool                    `yaml:"-" json:"-"`
	RetainedPause         RetainedAutomationPause `yaml:"-" json:"-"`
	PauseObservedAt       int64                   `yaml:"-" json:"-"`
	PausedSince           int64                   `yaml:"-" json:"-"`
	PausedBy              string                  `yaml:"-" json:"-"`
	RunState              string                  `yaml:"-" json:"-"` // derived for inventory lists
	LastRunAt             string                  `yaml:"-" json:"-"`

	// MonitoringSince is the start of the current monitoring policy in UTC.
	MonitoringSince string `yaml:"-" json:"-"`
	ResumedAt       string `yaml:"-" json:"-"` // server time of the last confirmed resume
}

// RetainedAutomationPause identifies the last observation of a detached host.
type RetainedAutomationPause struct {
	PairingID, Since, ObservedAt int64
	Actor, Target, Host          string
}

const AutomationObservationFreshness = 5 * time.Minute

var SchedulerKinds = []string{"systemd", "cron", "proxmox", "other"}

// MaxAutomationIntervalMinutes matches the ten-year limit for backup policies.
const MaxAutomationIntervalMinutes = 87600 * 60

func (a Automation) Validate() error {
	if strings.TrimSpace(a.Name) == "" {
		return fmt.Errorf("name is required")
	}
	if !contains(SchedulerKinds, a.SchedulerKind) {
		return fmt.Errorf("scheduler_kind must be one of %s", strings.Join(SchedulerKinds, ", "))
	}
	if a.HostID != nil && *a.HostID <= 0 {
		return fmt.Errorf("host_id must be positive")
	}
	if a.ExpectedIntervalMinutes < 0 || a.ExpectedIntervalMinutes > MaxAutomationIntervalMinutes {
		return fmt.Errorf("expected_interval_minutes must be between 0 and %d", MaxAutomationIntervalMinutes)
	}
	return nil
}
