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

type AutomationFailureCandidate struct {
	AutomationID, LastAttempt int64
}

// AutomationFailureCandidates includes unseen destinations even when healthy
// so a later outage has a durable starting count. Reservation rechecks each row.
func AutomationFailureCandidates(ctx context.Context, db *sql.DB, channel, destination string, now time.Time) ([]AutomationFailureCandidate, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.id,coalesce(d.id,0)
		FROM automations a LEFT JOIN automation_failure_deliveries d ON d.automation_id=a.id AND d.channel=? AND d.destination=?
		WHERE a.enabled AND a.alerts_enabled AND (d.id IS NULL OR (a.failure_episodes>d.delivered AND d.lease_until<=?))`, channel, destination, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []AutomationFailureCandidate
	for rows.Next() {
		var c AutomationFailureCandidate
		if err := rows.Scan(&c.AutomationID, &c.LastAttempt); err != nil {
			return nil, err
		}
		pending = append(pending, c)
	}
	return pending, rows.Err()
}

// AutomationFailureDelivery records the last episode included in this send.
// Episodes arriving during delivery remain pending even when the send succeeds.
type AutomationFailureDelivery struct {
	ID, LastEpisode, Missed int64
}

func ReserveAutomationFailureTx(ctx context.Context, tx *sql.Tx, k AutomationAlertKey, destination string, now time.Time) (AutomationFailureDelivery, error) {
	// First observation starts at the current count, leaving just the open
	// episode pending. Starts do not close an episode, even when all retained
	// reports are starts and the last terminal outcome was pruned.
	_, err := tx.ExecContext(ctx, `INSERT INTO automation_failure_deliveries(automation_id,channel,destination,delivered,lease_until)
		SELECT a.id,?2,?3,a.failure_episodes - coalesce((
			SELECT status='failed' FROM automation_runs WHERE automation_id=a.id AND in_alert_period AND status!='running'
			ORDER BY event_at DESC,id DESC LIMIT 1
		),a.pruned_run_failed),0 FROM automations a
		WHERE a.id=?1 AND a.enabled AND a.alerts_enabled AND NOT EXISTS (
			SELECT 1 FROM automation_failure_deliveries WHERE automation_id=a.id AND channel=?2 AND destination=?3
		)`, k.AutomationID, k.Channel, destination)
	if err != nil {
		return AutomationFailureDelivery{}, err
	}
	// A fresh receipt ID fences acknowledgements after lease reclamation,
	// policy resets, and inventory replacement. Both writes share the lock.
	var delivery AutomationFailureDelivery
	var delivered int64
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_failure_deliveries(automation_id,channel,destination,lease_until)
		SELECT a.id,d.channel,d.destination,?4 FROM automations a
		JOIN automation_failure_deliveries d ON d.automation_id=a.id AND d.channel=?2 AND d.destination=?3
		WHERE a.id=?1 AND a.enabled AND a.alerts_enabled AND a.failure_episodes>d.delivered AND d.lease_until<=?5
		ON CONFLICT(automation_id,channel,destination) DO UPDATE SET id=excluded.id,lease_until=excluded.lease_until
		RETURNING id,(SELECT failure_episodes FROM automations WHERE id=?1),delivered`,
		k.AutomationID, k.Channel, destination, now.Add(time.Minute).Unix(), now.Unix()).Scan(&delivery.ID, &delivery.LastEpisode, &delivered)
	if errors.Is(err, sql.ErrNoRows) {
		return AutomationFailureDelivery{}, nil
	}
	delivery.Missed = delivery.LastEpisode - delivered
	return delivery, err
}

func FinishAutomationFailure(ctx context.Context, db *sql.DB, attempt AutomationFailureDelivery, sent bool) error {
	_, err := db.ExecContext(ctx, `UPDATE automation_failure_deliveries
		SET delivered=CASE WHEN ? THEN ? ELSE delivered END,lease_until=0 WHERE id=? AND lease_until!=0`,
		sent, attempt.LastEpisode, attempt.ID)
	return err
}
