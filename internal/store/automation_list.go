package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"modernc.org/sqlite"
)

// Keep list filters, ordering and displayed badges on the same health rule as
// the run history. The query supplies one clock for both count and selection.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("almanaut_automation_state", 7, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		enabled, enabledOK := args[0].(int64)
		interval, intervalOK := args[1].(int64)
		since, sinceOK := args[2].(string)
		if !enabledOK || !intervalOK || !sinceOK {
			return nil, fmt.Errorf("invalid automation monitoring policy")
		}
		status, _ := args[3].(string)
		event, _ := args[4].(string)
		now := time.Unix(0, args[5].(int64))
		var latest *domain.BackupRun
		if status != "" {
			latest = &domain.BackupRun{Status: status, StartedAt: event, CompletedAt: event}
		}
		state, _ := domain.AutomationRunHealth(domain.Automation{Enabled: enabled != 0, ExpectedIntervalMinutes: interval, MonitoringSince: since}, latest, now)
		if args[6] != nil && state != "failed" {
			return "paused", nil
		}
		return state, nil
	})
}

// AutomationListPage joins only the newest event for each job, using the same
// indexed order as run history. A confirmed pause suppresses missing reports,
// while a reported failure remains visible.
func AutomationListPage(ctx context.Context, tx *sql.Tx, spec InventoryQuery, filter InventoryFilter, controlEnabled bool, limit, offset int) ([]domain.Automation, int, error) {
	pauseSince, pauseActor, pauseJoin := "NULL", "''", ""
	if controlEnabled {
		pauseSince, pauseActor = "p.since", "COALESCE(p.actor,'')"
		pauseJoin = " LEFT JOIN automation_control_pauses p ON p.automation_id=a.id"
	}
	state := "almanaut_automation_state(a.enabled,a.expected_interval_minutes,a.monitoring_since,r.status,r.event_at,?," + pauseSince + ")"
	pauseColumns := "COALESCE(" + pauseSince + ",0) AS paused_since, " + pauseActor + " AS paused_by"
	spec.Table = `(SELECT a.*, COALESCE(r.event_at,'') AS last_run_at, ` + pauseColumns + ", " + state + ` AS run_state
		FROM automations a LEFT JOIN automation_runs r ON r.id=(
			SELECT id FROM automation_runs WHERE automation_id=a.id ORDER BY event_at DESC,id DESC LIMIT 1
		)` + pauseJoin + ")"
	args := []any{time.Now().UnixNano()}
	if filter.Status == "paused" {
		spec.Table = "(SELECT * FROM " + spec.Table + " WHERE paused_since>0)"
	} else if filter.Status != "" {
		spec.Table = "(SELECT * FROM " + spec.Table + " WHERE run_state=?)"
		args = append(args, filter.Status)
	}
	spec.Search = append(append([]string(nil), spec.Search...),
		"CASE e.run_state WHEN 'never' THEN 'Never reported' ELSE e.run_state END",
		"CASE WHEN e.paused_since>0 THEN 'Paused' END")
	spec.Order = "CASE e.run_state WHEN 'failed' THEN 0 WHEN 'late' THEN 1 WHEN 'paused' THEN 2 ELSE 3 END, " + spec.Order
	const columns = "id, " + automationFields + ", monitoring_since, run_state, last_run_at, paused_since, paused_by"
	rows, total, err := inventoryPageRows(ctx, tx, spec, filter, columns, args, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var items []domain.Automation
	for rows.Next() {
		var a domain.Automation
		dest := append(automationScanColumns(&a), &a.RunState, &a.LastRunAt, &a.PausedSince, &a.PausedBy)
		if err := rows.Scan(dest...); err != nil {
			return nil, 0, err
		}
		items = append(items, a)
	}
	return items, total, rows.Err()
}
