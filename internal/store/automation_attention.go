package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

// AutomationAttentionItem identifies an enabled job with a failed or late run.
type AutomationAttentionItem struct {
	ID          int64
	Name, State string
}

// AutomationsNeedingAttention reads the latest run and confirmed pause in one
// snapshot. A pause suppresses a missed deadline while a current failure
// remains actionable. Delivery settings belong to the notifier.
func AutomationsNeedingAttention(ctx context.Context, db *sql.DB, controlEnabled bool, now time.Time) ([]AutomationAttentionItem, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.id, a.name, a.expected_interval_minutes, a.monitoring_since, a.resumed_at,
		coalesce(r.status,''), coalesce(r.started_at,''), coalesce(r.completed_at,''),
		CASE WHEN ? THEN EXISTS (SELECT 1 FROM automation_control_pauses WHERE automation_id=a.id) ELSE 0 END
		FROM automations a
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
		if err := rows.Scan(&a.ID, &a.Name, &a.ExpectedIntervalMinutes, &a.MonitoringSince, &a.ResumedAt,
			&run.Status, &run.StartedAt, &run.CompletedAt, &paused); err != nil {
			return nil, err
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
