package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
)

// CleanupAutomationScripts processes committed retirements in the background.
// Only a successful TRUNCATE checkpoint can retire the intent. A passive checkpoint can leave old frames
// in the WAL, and a busy checkpoint returns a status row even without an error.
func CleanupAutomationScripts(ctx context.Context, db *sql.DB) error {
	var generation int64
	var rebuild bool
	err := db.QueryRowContext(ctx, `SELECT generation,rebuild FROM automation_script_cleanup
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
	if err := truncateScriptWAL(ctx, db); err != nil {
		return err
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

// A TRUNCATE checkpoint can hold the writer lock while it waits for an old
// reader. Yield that lock immediately and let the scheduled retry handle it.
func truncateScriptWAL(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var timeout int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&timeout); err != nil {
		return err
	}
	defer func() {
		// Restore the caller's busy handler even if the pass was cancelled.
		// Discard this connection if it cannot safely rejoin the pool.
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA busy_timeout=%d", timeout)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		return err
	}
	var busy, logPages, copied int
	if err := conn.QueryRowContext(ctx, "PRAGMA main.wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &copied); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("checkpoint blocked by a reader or writer")
	}
	return nil
}
