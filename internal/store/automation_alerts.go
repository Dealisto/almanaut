package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

// AutomationAlert identifies the latest attempt for one automation and channel.
// Only a digest of the destination URL is persisted.
type AutomationAlert struct {
	ID          int64
	Destination string
	Incident    string
	Delivered   bool
	LeaseUntil  int64
}

type AutomationAlertKey struct {
	AutomationID int64
	Channel      string
}

func ListAutomationAlerts(ctx context.Context, db *sql.DB) (map[AutomationAlertKey]AutomationAlert, error) {
	rows, err := db.QueryContext(ctx, "SELECT id, automation_id, channel, destination, incident, delivered, lease_until FROM automation_alerts")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	alerts := make(map[AutomationAlertKey]AutomationAlert)
	for rows.Next() {
		var k AutomationAlertKey
		var a AutomationAlert
		if err := rows.Scan(&a.ID, &k.AutomationID, &k.Channel, &a.Destination, &a.Incident, &a.Delivered, &a.LeaseUntil); err != nil {
			return nil, err
		}
		alerts[k] = a
	}
	return alerts, rows.Err()
}

// LatestAutomationAlertRunTx refreshes one candidate under the same write lock
// used to reserve delivery. The batch scan shares the run page's repository.
func LatestAutomationAlertRunTx(ctx context.Context, tx *sql.Tx, automationID int64) (*domain.BackupRun, error) {
	r, err := automationRuns.scan(tx.QueryRowContext(ctx, "SELECT "+automationRuns.columns()+
		" FROM automation_runs WHERE automation_id=? ORDER BY event_at DESC,id DESC LIMIT 1", automationID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return &r, err
}

// ReserveAutomationAlertTx retires resolved incidents, or reserves one current
// delivery. Its id protects a newer incident from an obsolete acknowledgement.
// The lease outlasts the channel HTTP timeout and expires after a process crash.
func ReserveAutomationAlertTx(ctx context.Context, tx *sql.Tx, k AutomationAlertKey, destination, incident string, latest *domain.BackupRun, now time.Time) (int64, error) {
	if incident == "" {
		_, err := tx.ExecContext(ctx, "DELETE FROM automation_alerts WHERE automation_id=? AND channel=?", k.AutomationID, k.Channel)
		return 0, err
	}
	var eventAt string
	var runRowID int64
	if latest != nil {
		runRowID = latest.ID
		eventAt = latest.CompletedAt
		if latest.Status == "running" {
			eventAt = latest.StartedAt
		}
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO automation_alerts
		(automation_id, channel, destination, incident, event_at, run_row_id, lease_until) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(automation_id, channel) DO UPDATE SET id=excluded.id,
		  destination=excluded.destination, incident=excluded.incident, event_at=excluded.event_at,
		  run_row_id=excluded.run_row_id,
		  lease_until=excluded.lease_until, delivered=0
		WHERE destination!=excluded.destination OR incident!=excluded.incident OR (delivered=0 AND lease_until<=?)
		RETURNING id`, k.AutomationID, k.Channel, destination, incident, eventAt, runRowID, now.Add(time.Minute).Unix(), now.Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func FinishAutomationAlert(ctx context.Context, db *sql.DB, id int64, delivered bool) error {
	_, err := db.ExecContext(ctx, "UPDATE automation_alerts SET delivered=?, lease_until=0 WHERE id=?", delivered, id)
	return err
}
