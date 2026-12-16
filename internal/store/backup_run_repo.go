package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

const BackupRunRetention = 200

var ErrBackupRunConflict = errors.New("run_id already exists with different report data")
var ErrBackupRunTooOld = errors.New("report predates the retained backup history window")

type RunDisposition int

const (
	RunDuplicate RunDisposition = iota
	RunCreated
	RunCompleted
)

type BackupRunRepo struct{ db *sql.DB }

func NewBackupRunRepo(db *sql.DB) *BackupRunRepo { return &BackupRunRepo{db: db} }

// SQL identifiers below come only from these two schema definitions.
type runTable struct {
	table, parent, owner, eventTime string
}

var backupRuns = runTable{"backup_runs", "backups", "backup_id", "completed_at"}
var automationRuns = runTable{"automation_runs", "automations", "automation_id", "event_at"}

func (t runTable) columns() string {
	fields := "id," + t.owner + ",run_id,status,started_at,completed_at,received_at"
	if t == backupRuns {
		fields += ",duration_seconds,size_bytes,message"
	}
	return fields
}

func (t runTable) scan(s scanner) (domain.BackupRun, error) {
	var run domain.BackupRun
	owner := &run.BackupID
	if t == automationRuns {
		owner = &run.AutomationID
	}
	fields := []any{&run.ID, owner, &run.RunID, &run.Status, &run.StartedAt, &run.CompletedAt, &run.ReceivedAt}
	if t == backupRuns {
		fields = append(fields, &run.DurationSeconds, &run.SizeBytes, &run.Message)
	}
	if err := s.Scan(fields...); err != nil {
		return run, notFound(fmt.Errorf("scan job run: %w", err))
	}
	return run, nil
}

// RecordTx records a completed backup. A retry of any retained report is a no-op.
func (r *BackupRunRepo) RecordTx(tx *sql.Tx, run domain.BackupRun, now time.Time) (domain.BackupRun, bool, error) {
	run, err := domain.NormalizeBackupRun(run, now)
	if err != nil {
		return run, false, &ConstraintError{Reason: err.Error()}
	}
	stored, disposition, err := backupRuns.record(tx, run.BackupID, run, now)
	return stored, disposition == RunCreated, err
}

// RecordAutomationTx distinguishes insertion, completion and acknowledgement of a retry.
func (r *BackupRunRepo) RecordAutomationTx(tx *sql.Tx, run domain.BackupRun, now time.Time) (domain.BackupRun, RunDisposition, error) {
	run, err := domain.NormalizeAutomationRun(run, now)
	if err != nil {
		return run, RunDuplicate, &ConstraintError{Reason: err.Error()}
	}
	stored, disposition, err := automationRuns.record(tx, run.AutomationID, run, now)
	if err == nil && disposition != RunDuplicate && stored.Status != "running" {
		err = countAutomationFailureTx(tx, stored)
	}
	return stored, disposition, err
}

func (t runTable) record(tx *sql.Tx, ownerID int64, run domain.BackupRun, now time.Time) (domain.BackupRun, RunDisposition, error) {
	var exists int
	if err := tx.QueryRow("SELECT 1 FROM "+t.parent+" WHERE id=?", ownerID).Scan(&exists); err != nil {
		return run, RunDuplicate, notFound(err)
	}
	existing, err := t.scan(tx.QueryRow("SELECT "+t.columns()+" FROM "+t.table+" WHERE "+t.owner+"=? AND run_id=?", ownerID, run.RunID))
	if err == nil {
		return t.reconcile(tx, existing, run, now)
	}
	if !errors.Is(err, ErrNotFound) {
		return run, RunDuplicate, err
	}
	window := " FROM " + t.table + " WHERE " + t.owner + "=? ORDER BY " + t.eventTime + " DESC,id DESC"
	var cutoff string
	err = tx.QueryRow("SELECT "+t.eventTime+window+" LIMIT 1 OFFSET ?", ownerID, BackupRunRetention-1).Scan(&cutoff)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return run, RunDuplicate, err
	}
	eventTime := run.CompletedAt
	if run.Status == "running" {
		eventTime = run.StartedAt
	}
	if cutoff != "" && eventTime <= cutoff {
		return run, RunDuplicate, ErrBackupRunTooOld
	}
	run.ReceivedAt = now.UTC().Format(time.RFC3339Nano)
	var result sql.Result
	if t == backupRuns {
		result, err = tx.Exec(`INSERT INTO backup_runs (backup_id,run_id,status,started_at,completed_at,duration_seconds,size_bytes,message,received_at) VALUES (?,?,?,?,?,?,?,?,?)`, ownerID, run.RunID, run.Status, run.StartedAt, run.CompletedAt, run.DurationSeconds, run.SizeBytes, run.Message, run.ReceivedAt)
	} else {
		result, err = tx.Exec(`INSERT INTO automation_runs (automation_id,run_id,status,started_at,completed_at,received_at) VALUES (?,?,?,?,?,?)`, ownerID, run.RunID, run.Status, run.StartedAt, run.CompletedAt, run.ReceivedAt)
	}
	if err != nil {
		return run, RunDuplicate, fmt.Errorf("insert job run: %w", err)
	}
	run.ID, err = result.LastInsertId()
	if err != nil {
		return run, RunDuplicate, err
	}
	_, err = tx.Exec("DELETE FROM "+t.table+" WHERE "+t.owner+"=? AND id NOT IN (SELECT id"+window+" LIMIT ?)", ownerID, ownerID, BackupRunRetention)
	if err != nil {
		return run, RunDuplicate, fmt.Errorf("prune job run history: %w", err)
	}
	return run, RunCreated, nil
}

func (t runTable) reconcile(tx *sql.Tx, stored, incoming domain.BackupRun, now time.Time) (domain.BackupRun, RunDisposition, error) {
	incoming.ID = stored.ID
	incoming.ReceivedAt = stored.ReceivedAt
	if t == automationRuns {
		if stored.StartedAt != "" && incoming.StartedAt != "" && stored.StartedAt != incoming.StartedAt {
			return stored, RunDuplicate, ErrBackupRunConflict
		}
		if incoming.StartedAt == "" {
			incoming.StartedAt = stored.StartedAt
		}
		// A delayed start acknowledges the already recorded completion.
		if stored.Status != "running" && incoming.Status == "running" && incoming.StartedAt <= stored.CompletedAt {
			return stored, RunDuplicate, nil
		}
		if stored.Status == "running" && incoming.Status != "running" && incoming.StartedAt <= incoming.CompletedAt {
			incoming.ReceivedAt = now.UTC().Format(time.RFC3339Nano)
			_, err := tx.Exec(`UPDATE automation_runs SET status=?,completed_at=?,received_at=?,in_alert_period=1 WHERE id=?`, incoming.Status, incoming.CompletedAt, incoming.ReceivedAt, stored.ID)
			return incoming, RunCompleted, err
		}
	}
	if !reflect.DeepEqual(stored, incoming) {
		return stored, RunDuplicate, ErrBackupRunConflict
	}
	return stored, RunDuplicate, nil
}

func (r *BackupRunRepo) List(ctx context.Context, backupID int64) ([]domain.BackupRun, error) {
	return backupRuns.list(ctx, r.db, backupID)
}

func (r *BackupRunRepo) ListByAutomation(ctx context.Context, automationID int64) ([]domain.BackupRun, error) {
	return automationRuns.list(ctx, r.db, automationID)
}

func (t runTable) list(ctx context.Context, db *sql.DB, id int64) ([]domain.BackupRun, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+t.columns()+" FROM "+t.table+" WHERE "+t.owner+"=? ORDER BY "+t.eventTime+" DESC,id DESC LIMIT ?", id, BackupRunRetention)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []domain.BackupRun{}
	for rows.Next() {
		run, err := t.scan(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (r *BackupRunRepo) LatestByBackup(ctx context.Context) (map[int64]domain.BackupRun, error) {
	return backupRuns.latest(ctx, r.db)
}

func (r *BackupRunRepo) LatestByAutomation(ctx context.Context) (map[int64]domain.BackupRun, error) {
	return automationRuns.latest(ctx, r.db)
}

func (t runTable) latest(ctx context.Context, db *sql.DB) (map[int64]domain.BackupRun, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+t.columns()+" FROM "+t.table+" WHERE id IN (SELECT (SELECT id FROM "+t.table+" WHERE "+t.owner+"=p.id ORDER BY "+t.eventTime+" DESC,id DESC LIMIT 1) FROM "+t.parent+" p)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make(map[int64]domain.BackupRun)
	for rows.Next() {
		run, err := t.scan(rows)
		if err != nil {
			return nil, err
		}
		id := run.BackupID
		if t == automationRuns {
			id = run.AutomationID
		}
		runs[id] = run
	}
	return runs, rows.Err()
}
