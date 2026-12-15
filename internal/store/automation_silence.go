package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

// The read and write paths share the same observation and policy predicate.
// A poll without evidence updates last_poll alone and cannot resolve silence.
const silentPausedHelpers = ` FROM automation_last_known_pauses p JOIN automations a ON a.id=p.automation_id
	WHERE a.enabled AND a.alerts_enabled AND p.observed_at<?`

func PendingSilentHelpers(ctx context.Context, db *sql.DB, channel, destination string, now time.Time) ([]int64, error) {
	rows, err := db.QueryContext(ctx, "SELECT a.id"+silentPausedHelpers+`
		AND NOT EXISTS (SELECT 1 FROM automation_silence_deliveries d
			WHERE d.grant_id=p.grant_id AND d.channel=? AND d.destination=? AND (d.delivered OR d.lease_until>?))`,
		now.Add(-domain.AutomationObservationFreshness).Unix(), channel, destination, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func ReserveSilentHelperTx(ctx context.Context, tx *sql.Tx, k AutomationAlertKey, destination string, now time.Time) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO automation_silence_deliveries(grant_id,channel,destination,lease_until)
		SELECT p.grant_id,?,?,?`+silentPausedHelpers+` AND a.id=?
		ON CONFLICT(grant_id,channel,destination) DO UPDATE SET id=excluded.id,lease_until=excluded.lease_until
		WHERE delivered=0 AND lease_until<=? RETURNING id`,
		k.Channel, destination, now.Add(time.Minute).Unix(), now.Add(-domain.AutomationObservationFreshness).Unix(), k.AutomationID, now.Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func FinishSilentHelper(ctx context.Context, db *sql.DB, attempt int64, delivered bool) error {
	_, err := db.ExecContext(ctx, "UPDATE automation_silence_deliveries SET delivered=?,lease_until=0 WHERE id=?", delivered, attempt)
	return err
}
