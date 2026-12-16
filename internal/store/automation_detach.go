package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	sqlite3 "modernc.org/sqlite/lib"
)

var ErrControlDetach = &ConstraintError{Reason: "The timer may remain paused or complete a pending request on the host. An administrator must acknowledge the detach warning in Timer control."}
var ErrRetainedPause = &ConstraintError{Reason: "A detached timer has a retained pause. An administrator must verify the timer on the host and clear its last confirmed pause in Timer control before replacing or deleting this automation."}
var ErrControlAdmin = errors.New("administrator required")

func automationDetachConstraint(err error) *ConstraintError {
	var code interface{ Code() int }
	if !errors.As(err, &code) || code.Code() != sqlite3.SQLITE_CONSTRAINT_TRIGGER {
		return nil
	}
	switch {
	case strings.Contains(err.Error(), "automation_detach_required"):
		return ErrControlDetach
	case strings.Contains(err.Error(), "automation_retained_pause"):
		return ErrRetainedPause
	default:
		return nil
	}
}

// A retained marker can coexist with a new, unprotected pairing. Only the
// protected grant and the specific retained marker have recovery actions.
const automationRecoveryRecords = ` FROM automations a
	LEFT JOIN automation_control_grants g ON g.automation_id=a.id
	LEFT JOIN automation_protected_grants p ON p.id=g.id
	LEFT JOIN automation_retained_pauses r ON r.grant_id=(
		SELECT grant_id FROM automation_retained_pauses WHERE automation_id=a.id ORDER BY grant_id DESC LIMIT 1)
	WHERE (p.id IS NOT NULL OR r.grant_id IS NOT NULL)`

func (r *AutomationRepo) RecoveryPairings(id int64) (protected, retained int64, err error) {
	err = r.db.QueryRow("SELECT coalesce(p.id,0),coalesce(r.grant_id,0)"+automationRecoveryRecords+" AND a.id=?", id).Scan(&protected, &retained)
	return protected, retained, notFound(err)
}

func AutomationRecoveryOptions(ctx context.Context, db *sql.DB) ([]InventoryOption, error) {
	rows, err := db.QueryContext(ctx, "SELECT a.id,a.name"+automationRecoveryRecords+" ORDER BY a.name,a.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []InventoryOption
	for rows.Next() {
		var record InventoryOption
		if err := rows.Scan(&record.ID, &record.Label); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func requireDetachAdmin(ctx context.Context, tx *sql.Tx, actor string) error {
	var admin bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE username=? AND role=?)", actor, domain.RoleAdmin).Scan(&admin)
	if err == nil && !admin {
		return ErrControlAdmin
	}
	return err
}

func acknowledgeDetachTx(ctx context.Context, tx *sql.Tx, c ControlChange) (bool, error) {
	var protected bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM automation_protected_grants WHERE id=?)", c.PairingID).Scan(&protected); err != nil || !protected {
		return false, err
	}
	if !c.AcknowledgeDetach {
		return false, ErrControlDetach
	}
	if err := requireDetachAdmin(ctx, tx, c.Actor); err != nil {
		return false, err
	}
	// An uncertain command can invalidate freshness but cannot erase the
	// previous observation. Preserve its host marker and attribution.
	if _, err := tx.ExecContext(ctx, `INSERT INTO automation_retained_pauses(grant_id,automation_id,target,host_label,since,observed_at,actor)
		SELECT g.id,g.automation_id,g.target,coalesce(h.name,''),json_extract(g.observation,'$.paused_since'),g.observed_at,coalesce(r.actor,'unknown (host)')
		FROM automation_control_grants g JOIN automations a ON a.id=g.automation_id LEFT JOIN hosts h ON h.id=a.host_id
		LEFT JOIN automation_control_requests r ON r.grant_id=g.id
			AND r.confirmed_pause_since=json_extract(nullif(g.observation,''),'$.paused_since') AND r.confirmed_pause_since>0
		WHERE g.id=? AND json_extract(nullif(g.observation,''),'$.paused')=1`, c.PairingID); err != nil {
		return false, err
	}
	_, err := tx.ExecContext(ctx, "UPDATE automation_control_grants SET detach_acknowledged=1 WHERE id=?", c.PairingID)
	return true, err
}

func clearRetainedPauseTx(ctx context.Context, tx *sql.Tx, c ControlChange, name string, now time.Time) error {
	if err := requireDetachAdmin(ctx, tx, c.Actor); err != nil {
		return err
	}
	var target string
	var since int64
	err := tx.QueryRowContext(ctx, `DELETE FROM automation_retained_pauses WHERE automation_id=? AND grant_id=? RETURNING target,since`, c.AutomationID, c.PairingID).Scan(&target, &since)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrControlConflict
	}
	if err != nil {
		return err
	}
	return (&ChangelogRepo{db: tx}).Create(ChangeEvent{EntityType: "automation", EntityID: c.AutomationID, Label: name, Action: "control", Actor: c.Actor,
		Changes: []domain.FieldChange{
			{Field: "Last confirmed pause", Old: time.Unix(since, 0).UTC().Format(time.RFC3339), New: "cleared after host verification"},
			{Field: "Pairing ID", New: strconv.FormatInt(c.PairingID, 10)},
			{Field: "Local target", New: target},
		}, CreatedAt: now.UTC().Format(time.RFC3339)})
}
