package store

import (
	"context"
	"database/sql"
	"errors"
)

// AutomationScript is deliberately separate from every portable inventory record.
type AutomationScript struct {
	Name, CapturedAt, Digest, Source string
	Enabled                          bool
}

// AutomationScriptForAdmin reads the optional private copy with its catalog label.
func AutomationScriptForAdmin(ctx context.Context, db *sql.DB, id int64) (AutomationScript, error) {
	var s AutomationScript
	err := db.QueryRowContext(ctx, `SELECT a.name, s.automation_id IS NOT NULL,
		coalesce(s.captured_at,''), coalesce(s.digest,''), coalesce(s.source,'')
		FROM automations a LEFT JOIN automation_scripts s ON a.id=s.automation_id
		WHERE a.id=?`, id).Scan(&s.Name, &s.Enabled, &s.CapturedAt, &s.Digest, &s.Source)
	return s, notFound(err)
}

// EnableAutomationScript binds an upload credential to this record until disabled.
func EnableAutomationScript(ctx context.Context, db *sql.DB, id int64, hash string) (bool, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO automation_scripts(automation_id,upload_hash)
		SELECT id,? FROM automations WHERE id=? ON CONFLICT(automation_id) DO NOTHING`, hash, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// DisableAutomationScript removes the credential and private content atomically.
func DisableAutomationScript(ctx context.Context, db *sql.DB, id int64) error {
	_, err := db.ExecContext(ctx, "DELETE FROM automation_scripts WHERE automation_id=?", id)
	if err != nil {
		return err
	}
	return CleanupAutomationScripts(ctx, db)
}

// CanUploadAutomationScript checks consent before the HTTP handler reads a script.
func CanUploadAutomationScript(ctx context.Context, db *sql.DB, id int64, hash string) (bool, error) {
	var allowed bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_scripts WHERE automation_id=? AND upload_hash=?)`, id, hash).Scan(&allowed)
	return allowed, err
}

// ErrOlderScriptCopy indicates an out-of-order or conflicting capture.
var ErrOlderScriptCopy = errors.New("a newer or conflicting copy has already been received")

// PutAutomationScript rechecks the credential and capture order in the write transaction.
// Equal timestamps with the same digest are safe retries.
func PutAutomationScript(ctx context.Context, db *sql.DB, id int64, hash, capturedAt, digest, source string) error {
	err := WithTxContext(ctx, db, func(tx *sql.Tx) error {
		var previous, previousDigest string
		err := tx.QueryRowContext(ctx, `SELECT captured_at,digest FROM automation_scripts WHERE automation_id=? AND upload_hash=?`, id, hash).Scan(&previous, &previousDigest)
		if err != nil {
			return notFound(err)
		}
		if previous > capturedAt || (previous == capturedAt && previousDigest != digest) {
			return ErrOlderScriptCopy
		}
		if previous == capturedAt {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE automation_scripts SET captured_at=?,digest=?,source=? WHERE automation_id=?`, capturedAt, digest, source, id)
		return err
	})
	if err != nil {
		return err
	}
	return CleanupAutomationScripts(ctx, db)
}
