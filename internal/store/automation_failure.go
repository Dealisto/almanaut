package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

// Count contiguous failed terminal outcomes in (event_at, id) order. Inserting
// a failure between two non-failures creates an episode. Inserting a delayed
// success between two failures splits an episode. All other insertions leave
// the count intact. Starts and duplicate reports never call this function.
func countAutomationFailureTx(tx *sql.Tx, run domain.BackupRun) error {
	const predecessor = `SELECT status='failed' FROM automation_runs WHERE automation_id=?1
		AND in_alert_period AND status!='running' AND (event_at,id)<(?2,?3) ORDER BY event_at DESC,id DESC LIMIT 1`
	const successor = `SELECT status='failed' FROM automation_runs WHERE automation_id=?1
		AND in_alert_period AND status!='running' AND (event_at,id)>(?2,?3) ORDER BY event_at,id LIMIT 1`
	_, err := tx.Exec(`UPDATE automations SET failure_episodes=failure_episodes+1 WHERE id=?1 AND enabled AND alerts_enabled
		AND coalesce((`+predecessor+`),pruned_run_failed)=?4 AND coalesce((`+successor+`),0)=?4`,
		run.AutomationID, run.CompletedAt, run.ID, run.Status == "success")
	return err
}

type AutomationFailureBacklog struct {
	AutomationID, Remaining, LastAttempt int64
}

// PendingAutomationFailures reads only the counters. Notification outages can
// outlast run retention without retaining payloads or growing a delivery queue.
func PendingAutomationFailures(ctx context.Context, db *sql.DB, channel, destination string, now time.Time) ([]AutomationFailureBacklog, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.id,a.failure_episodes-coalesce(d.delivered,0),coalesce(d.id,0)
		FROM automations a LEFT JOIN automation_failure_deliveries d ON d.automation_id=a.id AND d.channel=? AND d.destination=?
		WHERE a.enabled AND a.alerts_enabled AND a.failure_episodes>coalesce(d.delivered,0) AND coalesce(d.lease_until,0)<=?`, channel, destination, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []AutomationFailureBacklog
	for rows.Next() {
		var b AutomationFailureBacklog
		if err := rows.Scan(&b.AutomationID, &b.Remaining, &b.LastAttempt); err != nil {
			return nil, err
		}
		pending = append(pending, b)
	}
	return pending, rows.Err()
}

// A fresh receipt ID for every reservation fences acknowledgements from an
// expired lease or a previous monitoring period.
func ReserveAutomationFailureTx(ctx context.Context, tx *sql.Tx, k AutomationAlertKey, destination string, now time.Time) (attempt, episode int64, err error) {
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_failure_deliveries(automation_id,channel,destination,lease_until)
		SELECT id,?,?,? FROM automations WHERE id=? AND enabled AND alerts_enabled AND failure_episodes>0
		ON CONFLICT(automation_id,channel,destination) DO UPDATE SET id=excluded.id,lease_until=excluded.lease_until
		WHERE lease_until<=? AND delivered<(SELECT failure_episodes FROM automations WHERE id=excluded.automation_id)
		RETURNING id,delivered+1`, k.Channel, destination, now.Add(time.Minute).Unix(), k.AutomationID, now.Unix()).Scan(&attempt, &episode)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	return attempt, episode, err
}

func FinishAutomationFailure(ctx context.Context, db *sql.DB, attempt int64, delivered bool) error {
	_, err := db.ExecContext(ctx, `UPDATE automation_failure_deliveries SET delivered=delivered+?,lease_until=0 WHERE id=? AND lease_until!=0`, delivered, attempt)
	return err
}
