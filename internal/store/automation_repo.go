package store

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/Dealisto/almanaut/internal/domain"
	sqlite3 "modernc.org/sqlite/lib"
)

// AutomationRepo persists job inventory and the beginning of its monitoring window.
type AutomationRepo struct{ db DBTX }

func NewAutomationRepo(db *sql.DB) *AutomationRepo          { return &AutomationRepo{db: db} }
func (r *AutomationRepo) WithTx(tx *sql.Tx) *AutomationRepo { return &AutomationRepo{db: tx} }

func (r *AutomationRepo) CreateTx(tx *sql.Tx, a domain.Automation) (int64, error) {
	return r.WithTx(tx).Create(a)
}
func (r *AutomationRepo) UpdateTx(tx *sql.Tx, a domain.Automation) error {
	return r.WithTx(tx).Update(a)
}
func (r *AutomationRepo) DeleteTx(tx *sql.Tx, id int64) error { return r.WithTx(tx).Delete(id) }
func (r *AutomationRepo) GetTx(tx *sql.Tx, id int64) (domain.Automation, error) {
	return r.WithTx(tx).Get(id)
}

const automationFields = `name, description, host_id, scheduler_kind, schedule, enabled,
	script_path, notes, expected_interval_minutes, alerts_enabled`
const selectAutomation = "SELECT id, " + automationFields + ", monitoring_since, resumed_at FROM automations"

func automationScanColumns(a *domain.Automation) []any {
	return []any{&a.ID, &a.Name, &a.Description, &a.HostID, &a.SchedulerKind, &a.Schedule,
		&a.Enabled, &a.ScriptPath, &a.Notes, &a.ExpectedIntervalMinutes, &a.AlertsEnabled, &a.MonitoringSince, &a.ResumedAt}
}

func scanAutomation(s scanner) (domain.Automation, error) {
	var a domain.Automation
	err := s.Scan(automationScanColumns(&a)...)
	return a, notFound(err)
}

func (r *AutomationRepo) Get(id int64) (domain.Automation, error) {
	return scanAutomation(r.db.QueryRow(selectAutomation+" WHERE id=?", id))
}

func (r *AutomationRepo) Count() (int, error) {
	var count int
	err := r.db.QueryRow("SELECT COUNT(*) FROM automations").Scan(&count)
	return count, err
}

func (r *AutomationRepo) List() ([]domain.Automation, error) {
	return r.list(selectAutomation + " ORDER BY name, id")
}

func (r *AutomationRepo) ForHost(id int64) ([]domain.Automation, error) {
	return r.list(selectAutomation+" WHERE host_id=? ORDER BY name, id", id)
}

func (r *AutomationRepo) list(query string, args ...any) ([]domain.Automation, error) {
	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.Automation{}
	for rows.Next() {
		a, err := scanAutomation(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (r *AutomationRepo) Create(a domain.Automation) (int64, error) {
	return r.insert(a, nil)
}

// A restore supplies the inventory ID. Both creation paths start a fresh
// monitoring window using SQLite's UTC default.
func (r *AutomationRepo) insert(a domain.Automation, id *int64) (int64, error) {
	if err := a.Validate(); err != nil {
		return 0, &ConstraintError{Reason: err.Error()}
	}
	res, err := r.db.Exec("INSERT INTO automations (id, "+automationFields+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		id, a.Name, a.Description, a.HostID, a.SchedulerKind, a.Schedule, a.Enabled, a.ScriptPath, a.Notes, a.ExpectedIntervalMinutes, a.AlertsEnabled)
	if err != nil {
		return 0, automationWriteError(err)
	}
	return res.LastInsertId()
}

func (r *AutomationRepo) Update(a domain.Automation) error {
	if err := a.Validate(); err != nil {
		return &ConstraintError{Reason: err.Error()}
	}
	res, err := r.db.Exec(`UPDATE automations SET name=?, description=?, host_id=?, scheduler_kind=?, schedule=?, enabled=?,
		script_path=?, notes=?, expected_interval_minutes=?, alerts_enabled=?,
		monitoring_since=CASE WHEN (enabled=0 AND ?) OR (alerts_enabled=0 AND ?) OR expected_interval_minutes!=?
			THEN strftime('%Y-%m-%dT%H:%M:%fZ','now') ELSE monitoring_since END WHERE id=?`,
		a.Name, a.Description, a.HostID, a.SchedulerKind, a.Schedule, a.Enabled, a.ScriptPath, a.Notes, a.ExpectedIntervalMinutes, a.AlertsEnabled,
		a.Enabled, a.AlertsEnabled, a.ExpectedIntervalMinutes, a.ID)
	if err != nil {
		return automationWriteError(err)
	}
	if err := rowsAffectedOrNotFound(res); err != nil {
		return err
	}
	return cleanupAfterScriptMutation(r.db)
}

func automationWriteError(err error) error {
	if c := automationDetachConstraint(err); c != nil {
		return c
	}
	var code interface{ Code() int }
	if errors.As(err, &code) && code.Code() == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
		return &ConstraintError{Reason: "host does not exist"}
	}
	return fmt.Errorf("write automation: %w", err)
}

func (r *AutomationRepo) Delete(id int64) error {
	res, err := r.db.Exec("DELETE FROM automations WHERE id=?", id)
	if err != nil {
		return automationWriteError(err)
	}
	if err := rowsAffectedOrNotFound(res); err != nil {
		return err
	}
	return cleanupAfterScriptMutation(r.db)
}
