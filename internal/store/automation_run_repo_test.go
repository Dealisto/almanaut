package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

func TestAutomationRunWindowPersistsAndCascades(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := Migrate(db, ""); err != nil {
		t.Fatal(err)
	}
	jobs := NewAutomationRepo(db)
	job := domain.Automation{Name: "Nightly inventory", SchedulerKind: "cron", Enabled: true, ExpectedIntervalMinutes: 60}
	id, err := jobs.Create(job)
	if err != nil {
		t.Fatal(err)
	}
	job.Name = "Other inventory"
	other, err := jobs.Create(job)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ctx := context.Background()
	run := domain.BackupRun{AutomationID: id, Status: "running", StartedAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}
	err = WithTx(db, func(tx *sql.Tx) error {
		repo := NewBackupRunRepo(db)
		for i := range BackupRunRetention {
			run.RunID = fmt.Sprintf("regular-%d", i)
			if _, _, err := repo.RecordAutomationTx(tx, run, now); err != nil {
				return err
			}
		}
		run.AutomationID = other
		if _, _, err := repo.RecordAutomationTx(tx, run, now); err != nil {
			return err
		}
		run.AutomationID = id
		run.Status = "failed"
		run.CompletedAt = now.Format(time.RFC3339Nano)
		run.RunID = "latest"
		_, _, err := repo.RecordAutomationTx(tx, run, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	replay := domain.BackupRun{AutomationID: id, Status: "running", StartedAt: run.StartedAt, RunID: "regular-0"}
	err = WithTx(db, func(tx *sql.Tx) error {
		_, _, err := NewBackupRunRepo(db).RecordAutomationTx(tx, replay, now)
		return err
	})
	if !errors.Is(err, ErrBackupRunTooOld) {
		t.Fatalf("pruned retry=%v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewBackupRunRepo(db)
	latest, err := repo.LatestByAutomation(ctx)
	if err != nil || len(latest) != 2 || latest[id].RunID != "latest" || latest[other].Status != "running" {
		t.Fatalf("latest=%+v err=%v", latest, err)
	}
	list, err := repo.ListByAutomation(ctx, id)
	if err != nil || len(list) != BackupRunRetention || list[0].RunID != "latest" || list[1].RunID != "regular-199" || list[len(list)-1].RunID != "regular-1" {
		t.Fatalf("window size=%d err=%v", len(list), err)
	}
	snapshot, err := Export(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := Import(db, snapshot); err != nil {
		t.Fatal(err)
	}
	latest, err = repo.LatestByAutomation(ctx)
	if err != nil || len(latest) != 0 {
		t.Fatalf("replacement retained runs %+v err=%v", latest, err)
	}
}

func TestAutomationRunConcurrentCompletions(t *testing.T) {
	db := newTestDB(t)
	id, err := NewAutomationRepo(db).Create(domain.Automation{Name: "Daily cleanup", SchedulerKind: "systemd"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := domain.BackupRun{AutomationID: id, RunID: "job-1", Status: "running", StartedAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}
	repo := NewBackupRunRepo(db)
	if err := WithTx(db, func(tx *sql.Tx) error { _, _, err := repo.RecordAutomationTx(tx, run, now); return err }); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, status := range []string{"success", "failed"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			terminal := run
			terminal.Status = status
			terminal.CompletedAt = now.Format(time.RFC3339Nano)
			results <- WithTx(db, func(tx *sql.Tx) error { _, _, err := repo.RecordAutomationTx(tx, terminal, now); return err })
		}()
	}
	wg.Wait()
	close(results)
	conflicts := 0
	for err := range results {
		if errors.Is(err, ErrBackupRunConflict) {
			conflicts++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if conflicts != 1 {
		t.Fatalf("conflicts=%d", conflicts)
	}
	list, err := repo.ListByAutomation(context.Background(), id)
	if err != nil || len(list) != 1 || list[0].Status == "running" {
		t.Fatalf("final=%+v err=%v", list, err)
	}
}

func TestAutomationRunMigrationPreservesExistingBackupEvidence(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "upgrade.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() >= "0054" {
			break
		}
		body, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(db, entry.Name(), string(body)); err != nil {
			t.Fatal(err)
		}
	}
	id, err := NewBackupRepo(db).Create(domain.Backup{Source: "Existing job"})
	if err != nil {
		t.Fatal(err)
	}
	const stamp = "2025-11-01T03:32:16.382000000Z"
	for _, external := range []string{"oldest", "newest"} {
		if _, err := db.Exec(`INSERT INTO backup_runs (backup_id,run_id,status,completed_at,duration_seconds,size_bytes,message,received_at) VALUES (?,?,'success',?,0,0,'copied',?)`, id, external, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(db, ""); err != nil {
		t.Fatal(err)
	}
	runs, err := NewBackupRunRepo(db).List(context.Background(), id)
	if err != nil || len(runs) != 2 || runs[0].ID != 2 || runs[1].ID != 1 || runs[0].RunID != "newest" || runs[1].RunID != "oldest" {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
	for _, run := range runs {
		if run.AutomationID != 0 || run.BackupID != id || run.CompletedAt != stamp || run.ReceivedAt != stamp || run.Message != "copied" || run.DurationSeconds == nil || *run.DurationSeconds != 0 || run.SizeBytes == nil || *run.SizeBytes != 0 {
			t.Fatalf("legacy data changed: %+v", run)
		}
	}
}

func TestAutomationFailureUpgradePreservesUnresolvedReceipts(t *testing.T) {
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
		if file.Name() >= "0060" {
			break
		}
		sql, err := migrationsFS.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(db, file.Name(), string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.Exec(`INSERT INTO automations (id,name,scheduler_kind,enabled,alerts_enabled,monitoring_since)
		VALUES (1,'fixture','cron',1,1,'2025-01-01T00:00:00.000Z');
		INSERT INTO automation_runs(id,automation_id,run_id,status,started_at,completed_at,received_at)
		VALUES (1,1,'one','failed','','2025-01-02T00:00:00.000000000Z','2025-01-02T00:00:00Z'),
		       (2,1,'two','running','2025-01-03T00:00:00.000000000Z','','2025-01-03T00:00:00Z');
		INSERT INTO automation_alerts(automation_id,channel,destination,incident,event_at,run_row_id,lease_until,delivered)
		VALUES (1,'a','first','failed','2025-01-02T00:00:00.000000000Z',1,0,1),
		       (1,'b','second','failed','2025-01-02T00:00:00.000000000Z',1,0,0)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2025, 1, 4, 0, 0, 0, 0, time.UTC)
	var destinations int
	if err := db.QueryRow("SELECT count(*) FROM automation_failure_destinations").Scan(&destinations); err != nil || destinations != 2 {
		t.Fatalf("known destinations after upgrade: %d, error %v", destinations, err)
	}
	for _, channel := range []struct {
		name, destination string
		pending           int
	}{{"a", "first", 0}, {"b", "second", 1}, {"c", "new", 1}} {
		backlog, err := AutomationFailureCandidates(t.Context(), db, channel.name, channel.destination, now)
		if err != nil || len(backlog) != channel.pending || len(backlog) > 0 && backlog[0].AutomationID != 1 {
			t.Fatalf("channel %s: backlog %v, error %v", channel.name, backlog, err)
		}
		err = WithTx(db, func(tx *sql.Tx) error {
			key := AutomationAlertKey{AutomationID: 1, Channel: channel.name}
			attempt, err := ReserveAutomationFailureTx(t.Context(), tx, key, channel.destination, now)
			if err == nil && attempt.Missed != int64(channel.pending) {
				t.Errorf("channel %s reserved %d episodes, want %d", channel.name, attempt.Missed, channel.pending)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
