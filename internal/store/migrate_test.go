package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate (first): %v", err)
	}

	// hosts table must exist
	var name string
	err = db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name='hosts'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("hosts table not found: %v", err)
	}

	// migration must be recorded
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version='0001_init.sql'`,
	).Scan(&count); err != nil {
		t.Fatalf("schema_migrations query: %v", err)
	}
	if count != 1 {
		t.Fatalf("migration count = %d, want 1", count)
	}

	// running again must not error or double-apply
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate (second): %v", err)
	}
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version='0001_init.sql'`,
	).Scan(&count); err != nil {
		t.Fatalf("schema_migrations query (2): %v", err)
	}
	if count != 1 {
		t.Fatalf("migration count after re-run = %d, want 1", count)
	}
}

func TestMigrateCreatesIndexes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	for _, idx := range []string{
		"idx_relationships_from",
		"idx_relationships_to",
		"idx_tags_entity",
		"idx_tags_name",
	} {
		var name string
		err := db.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx,
		).Scan(&name)
		if err != nil {
			t.Errorf("index %q not found: %v", idx, err)
		}
	}
}

func TestMigrateCreatesHistoryTables(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	for _, table := range []string{"changelog", "journal_entries"} {
		var name string
		err := db.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&name)
		if err != nil {
			t.Fatalf("table %q not created by migrations: %v", table, err)
		}
	}
}

func TestMigrateCreatesAuthTables(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for _, tbl := range []string{"users", "sessions"} {
		var name string
		err := db.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl,
		).Scan(&name)
		if err != nil {
			t.Fatalf("table %q not created: %v", tbl, err)
		}
	}
}

func TestMigrateCreatesAPITokensTable(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var name string
	err = db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name='api_tokens'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("api_tokens table not created: %v", err)
	}
}

func TestUserRoleColumnBackfillsAdmin(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	// Insert as a legacy caller would (no role column) → DEFAULT must apply.
	if _, err := db.Exec(
		`INSERT INTO users (username, password_hash, created_at, updated_at) VALUES ('legacy','h','t','t')`,
	); err != nil {
		t.Fatalf("insert legacy user: %v", err)
	}
	var role string
	if err := db.QueryRow(`SELECT role FROM users WHERE username='legacy'`).Scan(&role); err != nil {
		t.Fatalf("scan role: %v", err)
	}
	if role != "admin" {
		t.Fatalf("legacy role = %q, want admin (no silent privilege loss)", role)
	}
}

// TestAgentTablesCreated locks the 0035 schema: the agent binding lives in its
// own table so that the hourly heartbeat never becomes a host field diff.
func TestAgentTablesCreated(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for _, table := range []string{"host_agents", "agent_reports"} {
		var name string
		err := db.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&name)
		if err != nil {
			t.Fatalf("table %q missing: %v", table, err)
		}
	}
	// A second agent claiming the same agent_id must violate the UNIQUE index.
	if _, err := db.Exec(
		`INSERT INTO hosts (name, type, os, cpu, ram, disk, status, ips, notes, rack_id, rack_position, u_height, check_address)
		 VALUES ('a','physical','','','','','', '[]', '', 0, 0, 0, '')`); err != nil {
		t.Fatalf("insert host a: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO hosts (name, type, os, cpu, ram, disk, status, ips, notes, rack_id, rack_position, u_height, check_address)
		 VALUES ('b','physical','','','','','', '[]', '', 0, 0, 0, '')`); err != nil {
		t.Fatalf("insert host b: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO host_agents (host_id, agent_id, fingerprint, last_seen) VALUES (1,'uuid-1','fp','t')`,
	); err != nil {
		t.Fatalf("first binding: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO host_agents (host_id, agent_id, fingerprint, last_seen) VALUES (2,'uuid-1','fp','t')`,
	); err == nil {
		t.Fatal("duplicate agent_id was accepted, want UNIQUE violation")
	}
}

func applyMigration(db *sql.DB, version, statements string) error {
	return WithTx(db, func(tx *sql.Tx) error {
		_, err := applyMigrationTx(tx, version, statements)
		return err
	})
}
