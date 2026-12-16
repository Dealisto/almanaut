package store

import (
	"context"
	"database/sql"

	"github.com/Dealisto/almanaut/internal/domain"
)

const latestAutomationRunID = `(SELECT id FROM automation_runs WHERE automation_id=a.id
	ORDER BY event_at DESC,id DESC LIMIT 1)`

// AutomationPageRuns reads only the newest evidence for the current page, in
// the same read snapshot as its inventory rows.
func AutomationPageRuns(ctx context.Context, tx *sql.Tx, ids []int64) (map[int64]*domain.BackupRun, error) {
	latest := make(map[int64]*domain.BackupRun, len(ids))
	err := eachIDBatch(ids, func(placeholders string, args []any) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+automationRuns.columns()+` FROM automation_runs
            WHERE id IN (SELECT `+latestAutomationRunID+` FROM automations a WHERE a.id IN (`+placeholders+`))`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := automationRuns.scan(rows)
			if err != nil {
				return err
			}
			latest[r.AutomationID] = &r
		}
		return rows.Err()
	})
	return latest, err
}
