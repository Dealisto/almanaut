package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

// AutomationAttentionItem identifies a run issue or a silent paused helper.
type AutomationAttentionItem struct {
	ID, ObservedAt int64
	Name, State    string
}

// AutomationsNeedingAttention reads the latest run and confirmed pause in one
// snapshot. A pause suppresses a missed deadline while a current failure
// remains actionable. Delivery settings belong to the notifier.
func AutomationsNeedingAttention(ctx context.Context, db *sql.DB, controlEnabled bool, now time.Time) ([]AutomationAttentionItem, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.id, a.name, a.expected_interval_minutes, a.monitoring_since, a.resumed_at,
		coalesce(r.status,''), coalesce(r.started_at,''), coalesce(r.completed_at,''),
		coalesce(p.needs_observation=0,0), coalesce(p.observed_at,0)
		FROM automations a
		LEFT JOIN automation_last_known_pauses p ON ? AND p.automation_id=a.id
		LEFT JOIN automation_runs r ON r.id=`+latestAutomationRunID+`
		WHERE a.enabled=1 ORDER BY a.name, a.id`, controlEnabled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var issues []AutomationAttentionItem
	for rows.Next() {
		a := domain.Automation{Enabled: true}
		var run domain.BackupRun
		var paused bool
		var observedAt int64
		if err := rows.Scan(&a.ID, &a.Name, &a.ExpectedIntervalMinutes, &a.MonitoringSince, &a.ResumedAt,
			&run.Status, &run.StartedAt, &run.CompletedAt, &paused, &observedAt); err != nil {
			return nil, err
		}
		if observedAt > 0 && observedAt < now.Add(-domain.AutomationObservationFreshness).Unix() {
			issues = append(issues, AutomationAttentionItem{ID: a.ID, Name: a.Name, State: "silent", ObservedAt: observedAt})
		}
		var latest *domain.BackupRun
		if run.Status != "" {
			latest = &run
		}
		state, _ := domain.AutomationRunHealth(a, latest, now)
		if state == "failed" || (state == "late" && !paused) {
			issues = append(issues, AutomationAttentionItem{ID: a.ID, Name: a.Name, State: state})
		}
	}
	return issues, rows.Err()
}
