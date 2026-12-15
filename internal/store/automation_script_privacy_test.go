package store

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestRetiredAutomationScriptAbsentFromDatabaseFiles(t *testing.T) {
	for _, operation := range []string{"disable", "replace", "delete", "change path", "change host", "delete host", "replace inventory"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			db := newTestDB(t)
			if err := CleanupAutomationScripts(ctx, db); err != nil {
				t.Fatal(err)
			}
			var path string
			if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
				t.Fatal(err)
			}
			host, err := NewHostRepo(db).Create(domain.Host{Name: "test host", Type: "physical"})
			if err != nil {
				t.Fatal(err)
			}
			a := domain.Automation{Name: "test job", SchedulerKind: "cron", HostID: &host}
			repo := NewAutomationRepo(db)
			a.ID, err = repo.Create(a)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := EnableAutomationScript(ctx, db, a.ID, "test-grant"); err != nil {
				t.Fatal(err)
			}
			marker := "harmless-fixture-" + rand.Text()
			if err := PutAutomationScript(ctx, db, a.ID, "test-grant", "1", "first", strings.Repeat(marker, 1000)); err != nil {
				t.Fatal(err)
			}
			// Copy the live pages to the main file and retain the WAL frames.
			if _, err := db.Exec("PRAGMA wal_checkpoint(FULL)"); err != nil {
				t.Fatal(err)
			}
			if !fileContainsScriptMarker(t, path, marker) || !fileContainsScriptMarker(t, path+"-wal", marker) {
				t.Fatal("fixture must exercise both database files")
			}
			switch operation {
			case "disable":
				err = DisableAutomationScript(ctx, db, a.ID)
			case "replace":
				err = PutAutomationScript(ctx, db, a.ID, "test-grant", "2", "new", "new fixture")
			case "delete":
				err = repo.Delete(a.ID)
			case "change path":
				a.ScriptPath = "/new"
				err = repo.Update(a)
			case "change host":
				a.HostID = nil
				err = repo.Update(a)
			case "delete host":
				err = NewHostRepo(db).Delete(host)
			case "replace inventory":
				err = Import(db, Snapshot{Version: 1})
			}
			if err != nil {
				t.Fatal(err)
			}
			allowed, err := CanUploadAutomationScript(ctx, db, a.ID, "test-grant")
			if err != nil || allowed != (operation == "replace") {
				t.Fatalf("unexpected upload grant after mutation: %t, %v", allowed, err)
			}
			if operation == "replace" {
				s, err := AutomationScriptForAdmin(ctx, db, a.ID)
				if err != nil || s.Source != "new fixture" {
					t.Fatalf("replacement missing: %v", err)
				}
			}
			if err := CleanupAutomationScripts(ctx, db); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"", "-wal"} {
				if fileContainsScriptMarker(t, path+suffix, marker) {
					t.Errorf("retired test marker present in %s", "database"+suffix)
				}
			}
		})
	}
}

func fileContainsScriptMarker(t *testing.T, path, marker string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && strings.HasSuffix(path, "-wal") {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Contains(data, []byte(marker))
}

func TestScriptDisableReportsUnfinishedCheckpoint(t *testing.T) {
	db := newTestDB(t)
	ctx := t.Context()
	id, err := NewAutomationRepo(db).Create(domain.Automation{Name: "fixture", SchedulerKind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnableAutomationScript(ctx, db, id, "test"); err != nil {
		t.Fatal(err)
	}
	marker := "harmless-fixture-" + rand.Text()
	if err := PutAutomationScript(ctx, db, id, "test", "1", "fixture", marker); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	external, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer external.Close()
	reader, err := external.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	var snapshot string
	if err := reader.QueryRow("SELECT source FROM automation_scripts").Scan(&snapshot); err != nil || snapshot != marker {
		t.Fatalf("old snapshot: %v", err)
	}
	if err := DisableAutomationScript(ctx, db, id); err != nil {
		t.Fatalf("disable with pinned reader: %v", err)
	}
	if ok, err := CanUploadAutomationScript(ctx, db, id, "test"); err != nil || ok {
		t.Fatalf("grant after logical deletion: %t, %v", ok, err)
	}
	start := time.Now()
	if err := CleanupAutomationScripts(ctx, db); err == nil || !strings.Contains(err.Error(), "checkpoint blocked") {
		t.Fatalf("expected background checkpoint to yield to a reader: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Errorf("checkpoint spent %v waiting on a pinned reader", elapsed)
	}
	if timeout := countRows(t, db, "PRAGMA busy_timeout"); timeout != 5000 {
		t.Errorf("connection returned to the pool with busy timeout %d", timeout)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if countRows(t, restarted, "SELECT count(*) FROM automation_script_cleanup WHERE completed<generation") != 1 {
		t.Fatal("lost cleanup intent on restart")
	}
	if err := reader.QueryRow("SELECT source FROM automation_scripts").Scan(&snapshot); err != nil || snapshot != marker {
		t.Fatalf("existing snapshot: %v", err)
	}
	if !fileContainsScriptMarker(t, path, marker) && !fileContainsScriptMarker(t, path+"-wal", marker) {
		t.Fatal("expected old bytes while reader is pinned")
	}
	if err := reader.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := CleanupAutomationScripts(ctx, restarted); err != nil {
		t.Fatal(err)
	}
	if fileContainsScriptMarker(t, path, marker) || fileContainsScriptMarker(t, path+"-wal", marker) ||
		countRows(t, restarted, "SELECT count(*) FROM automation_script_cleanup WHERE completed<generation") != 0 {
		t.Fatal("cleanup incomplete after reader release and retry")
	}
}

func TestScriptCleanupRebuildsLegacyFreePages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	old, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=secure_delete(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec("CREATE TABLE schema_migrations(version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	files, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name() >= "0058" {
			break
		}
		statements, err := migrationsFS.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(old, file.Name(), string(statements)); err != nil {
			t.Fatal(err)
		}
	}
	marker := "harmless-legacy-" + rand.Text()
	if _, err := old.Exec("INSERT INTO automations(id,name,scheduler_kind) VALUES (1,'fixture','cron')"); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("INSERT INTO automation_scripts(automation_id,upload_hash,source) VALUES (1,'fixture',?)", strings.Repeat(marker, 1000)); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("DELETE FROM automation_scripts"); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if !fileContainsScriptMarker(t, path, marker) {
		t.Fatal("legacy fixture has no retired bytes")
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := Migrate(db, path); err != nil {
		t.Fatal(err)
	}
	if err := CleanupAutomationScripts(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if fileContainsScriptMarker(t, path, marker) || fileContainsScriptMarker(t, path+"-wal", marker) {
		t.Fatal("legacy retired bytes survived cleanup")
	}
}

func BenchmarkInventorySecureDelete(b *testing.B) {
	for _, size := range []int{256, 64 << 10} {
		for _, mode := range []string{"OFF", "ON"} {
			b.Run(fmt.Sprintf("%d-bytes/%s", size, mode), func(b *testing.B) {
				db, err := Open(filepath.Join(b.TempDir(), "writes.db"))
				if err != nil {
					b.Fatal(err)
				}
				defer db.Close()
				if err := Migrate(db, ""); err != nil {
					b.Fatal(err)
				}
				// Connection-local comparison. Exercise committed attachment insert
				// and delete separately so both the live blob and freed pages hit WAL.
				conn, err := db.Conn(b.Context())
				if err != nil {
					b.Fatal(err)
				}
				defer conn.Close()
				if _, err := conn.ExecContext(b.Context(), "PRAGMA secure_delete="+mode); err != nil {
					b.Fatal(err)
				}
				content := make([]byte, size)
				for b.Loop() {
					res, err := conn.ExecContext(b.Context(), `INSERT INTO attachments
						(entity_type,entity_id,filename,content_type,size,content,uploaded_at,uploaded_by)
						VALUES ('host',1,'fixture','text/plain',?,?,'now','fixture')`, size, content)
					if err != nil {
						b.Fatal(err)
					}
					id, err := res.LastInsertId()
					if err != nil {
						b.Fatal(err)
					}
					if _, err := conn.ExecContext(b.Context(), "DELETE FROM attachments WHERE id=?", id); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestScriptCleanupConcurrentRetirements(t *testing.T) {
	ctx := t.Context()
	db := newTestDB(t)
	if err := CleanupAutomationScripts(ctx, db); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	const workers = 4
	var ids [workers]int64
	var markers [workers]string
	var pool [workers]*sql.DB
	for i := range workers {
		conn, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		pool[i] = conn
		ids[i], err = NewAutomationRepo(db).Create(domain.Automation{Name: "fixture", SchedulerKind: "cron"})
		if err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprint(i)
		markers[i] = "harmless-concurrent-" + rand.Text()
		if _, err := EnableAutomationScript(ctx, conn, ids[i], key); err != nil {
			t.Fatal(err)
		}
		if err := PutAutomationScript(ctx, conn, ids[i], key, "1", "fixture", strings.Repeat(markers[i], 1000)); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	results := make(chan error, workers)
	for i := range workers {
		go func() { <-start; results <- DisableAutomationScript(ctx, pool[i], ids[i]) }()
	}
	close(start)
	for range workers {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if err := CleanupAutomationScripts(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, marker := range markers {
		if fileContainsScriptMarker(t, path, marker) || fileContainsScriptMarker(t, path+"-wal", marker) {
			t.Fatal("stale generation acknowledged")
		}
	}
}

func TestScriptCleanupUpgradeWithoutScriptSchema(t *testing.T) {
	for _, tc := range []struct{ name, last string }{
		{"fresh", "0000"}, {"v1.2.1", "0047"}, {"master", "0053"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := Open(filepath.Join(t.TempDir(), "upgrade.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("CREATE TABLE schema_migrations(version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)"); err != nil {
				t.Fatal(err)
			}
			files, err := migrationsFS.ReadDir("migrations")
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				if file.Name()[:4] > tc.last {
					break
				}
				body, err := migrationsFS.ReadFile("migrations/" + file.Name())
				if err != nil {
					t.Fatal(err)
				}
				if err := applyMigration(db, file.Name(), string(body)); err != nil {
					t.Fatal(err)
				}
			}
			if err := Migrate(db, ""); err != nil {
				t.Fatal(err)
			}
			before := countRows(t, db, "PRAGMA schema_version")
			if err := CleanupAutomationScripts(t.Context(), db); err != nil {
				t.Fatal(err)
			}
			if after := countRows(t, db, "PRAGMA schema_version"); after != before {
				t.Fatalf("cleanup rebuilt a database with no prior script schema: schema version %d -> %d", before, after)
			}
		})
	}
}

func TestScriptCleanupDiskFullPreservesIntentAndInventory(t *testing.T) {
	db := newTestDB(t)
	ctx := t.Context()
	// Bound only the temporary database. Make the completion write require
	// more pages than its limit to get an actual SQLITE_FULL from SQLite.
	if _, err := db.Exec(`UPDATE automation_script_cleanup SET generation=generation+1,rebuild=0;
		CREATE TABLE fixture_space(data BLOB);
		CREATE TRIGGER fixture_cleanup_space BEFORE UPDATE OF completed ON automation_script_cleanup
		BEGIN INSERT INTO fixture_space VALUES(zeroblob(1048576)); END`); err != nil {
		t.Fatal(err)
	}
	pages := countRows(t, db, "PRAGMA page_count")
	if _, err := db.Exec(fmt.Sprintf("PRAGMA max_page_count=%d", pages+16)); err != nil {
		t.Fatal(err)
	}
	var code interface{ Code() int }
	if err := CleanupAutomationScripts(ctx, db); !errors.As(err, &code) || code.Code() != sqlite3.SQLITE_FULL {
		t.Fatalf("expected SQLITE_FULL in cleanup: %v", err)
	}
	if err := Import(db, Snapshot{Version: 1, Hosts: []domain.Host{{ID: 1, Name: "fixture", Type: "vm"}}}); err != nil {
		t.Errorf("inventory save during cleanup outage: %v", err)
	}
	if countRows(t, db, "SELECT count(*) FROM hosts WHERE name='fixture'") != 1 || countRows(t, db, "SELECT count(*) FROM automation_script_cleanup WHERE completed<generation") != 1 {
		t.Fatal("lost inventory or cleanup intent")
	}
	if _, err := db.Exec("DROP TRIGGER fixture_cleanup_space"); err != nil {
		t.Fatal(err)
	}
	if err := CleanupAutomationScripts(ctx, db); err != nil {
		t.Fatal(err)
	}
	if countRows(t, db, "SELECT count(*) FROM automation_script_cleanup WHERE completed<generation") != 0 {
		t.Fatal("cleanup still pending after retry")
	}
}
