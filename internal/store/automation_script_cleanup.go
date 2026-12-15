package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrScriptCleanupPending = errors.New("private script database file cleanup is pending")

// CleanupAutomationScripts runs after a mutation commits, and at startup and
// periodically for interrupted or busy attempts. Only a successful TRUNCATE
// checkpoint can retire the intent: a passive checkpoint can leave old frames
// in the WAL, and a busy checkpoint returns a status row even without an error.
func CleanupAutomationScripts(ctx context.Context, db *sql.DB) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(ErrScriptCleanupPending, err)
		}
	}()
	var generation int64
	var rebuild bool
	err = db.QueryRowContext(ctx, `SELECT generation,rebuild FROM automation_script_cleanup
		WHERE id=1 AND completed<generation`).Scan(&generation, &rebuild)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if rebuild {
		if _, err := db.ExecContext(ctx, "VACUUM"); err != nil {
			return fmt.Errorf("rebuild database: %w", err)
		}
		// Once the rebuilt pages commit, only their checkpoint remains. This
		// prevents a pinned reader from forcing a rebuild on every retry.
		if _, err := db.ExecContext(ctx, "UPDATE automation_script_cleanup SET rebuild=0 WHERE id=1 AND rebuild=1"); err != nil {
			return err
		}
	}
	var busy, logPages, copied int
	if err := db.QueryRowContext(ctx, "PRAGMA main.wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &copied); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("checkpoint blocked by a reader or writer")
	}
	// A retirement racing the checkpoint has its own, newer generation.
	// Never acknowledge it on the strength of this checkpoint.
	result, err := db.ExecContext(ctx, `UPDATE automation_script_cleanup SET completed=generation
		WHERE id=1 AND generation=?`, generation)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("another script retirement committed during cleanup")
	}
	return err
}

// Standalone repo mutations have committed. A tx-bound caller finishes
// cleanup once after the entire inventory transaction and webhook dispatch.
func cleanupAfterScriptMutation(db DBTX) error {
	if pool, ok := db.(*sql.DB); ok {
		return CleanupAutomationScripts(context.Background(), pool)
	}
	return nil
}
