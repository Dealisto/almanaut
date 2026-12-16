package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies any embedded migrations not yet recorded in
// schema_migrations. Before applying pending migrations it writes a
// clean backup of the database next to dbPath. Safe to call repeatedly.
func Migrate(db *sql.DB, dbPath string) error {
	if _, err := db.Exec(
		`CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL
		)`,
	); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(db)
	if err != nil {
		return err
	}

	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read migrations dir: %w", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	var pending []string
	for _, f := range files {
		if !applied[f] {
			pending = append(pending, f)
		}
	}
	if len(pending) == 0 {
		return nil
	}

	if dbPath != "" {
		if err := backupDatabase(db, dbPath); err != nil {
			return fmt.Errorf("pre-migration backup: %w", err)
		}
	}

	const scriptSchema = "0057_automation_scripts.sql"
	const cleanupSchema = "0059_automation_script_cleanup.sql"
	for len(pending) > 0 {
		batch := pending[:1]
		if pending[0] == scriptSchema {
			// Install script storage and its retirement triggers atomically.
			// Concurrent starts and interrupted upgrades must agree on
			// whether a previous installation could have stored a copy.
			if i := slices.Index(pending, cleanupSchema); i >= 0 {
				batch = pending[:i+1]
			}
		}
		if err := WithTx(db, func(tx *sql.Tx) error {
			var installedScripts bool
			for _, f := range batch {
				body, err := migrationsFS.ReadFile("migrations/" + f)
				if err != nil {
					return fmt.Errorf("read migration %s: %w", f, err)
				}
				statements := string(body)
				if f == cleanupSchema && !installedScripts {
					// Even an empty legacy script table may have retired bytes.
					statements += "\nUPDATE automation_script_cleanup SET generation=1, rebuild=1 WHERE id=1;"
				}
				installed, err := applyMigrationTx(tx, f, statements)
				if err != nil {
					return err
				}
				if f == scriptSchema {
					installedScripts = installed
				}
			}
			return nil
		}); err != nil {
			return err
		}
		pending = pending[len(batch):]
	}
	return nil
}

// Recheck after taking the write lock. Another process may have applied the
// version since Migrate planned this batch.
func applyMigrationTx(tx *sql.Tx, version, statements string) (bool, error) {
	var applied bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)`, version).Scan(&applied); err != nil {
		return false, fmt.Errorf("check migration %s: %w", version, err)
	}
	if applied {
		return false, nil
	}
	if _, err := tx.Exec(statements); err != nil {
		return false, fmt.Errorf("apply %s: %w", version, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		version, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return false, fmt.Errorf("record %s: %w", version, err)
	}
	return true, nil
}

func appliedVersions(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query(`SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("query applied migrations: %w", err)
	}
	defer rows.Close()
	applied := map[string]bool{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan migration version: %w", err)
		}
		applied[v] = true
	}
	return applied, rows.Err()
}

// backupDatabase writes a consistent copy of the database using
// SQLite's VACUUM INTO, which is safe while the DB is open.
func backupDatabase(db *sql.DB, dbPath string) error {
	absolute, err := filepath.Abs(dbPath)
	if err != nil {
		return fmt.Errorf("resolve backup path: %w", err)
	}
	// VACUUM INTO interprets a leading "file:" as a URI. An absolute path
	// keeps literal filenames on the same destination reserved below, rather
	// than leaving an empty placeholder and creating another, public file.
	backup := fmt.Sprintf("%s.backup-%s", absolute, time.Now().UTC().Format("20060102-150405.000000000"))
	return SnapshotDatabase(context.Background(), db, backup)
}
