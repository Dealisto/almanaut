package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
)

type ControlSnapshot struct {
	NeedsObservation, RequiresDetachAcknowledgement bool
	Automation                                      domain.Automation
	PairingID, LastPoll, ObservedAt                 int64
	Target, PausedBy                                string
	Observed                                        *ctrl.Observation
	Recent                                          []ControlStatus
}

// ScheduleDiffers compares the last observed schedule with the inventory value.
func (s ControlSnapshot) ScheduleDiffers() bool {
	if s.Observed == nil {
		return false
	}
	documented := strings.TrimSpace(s.Automation.Schedule)
	if s.Observed.Schedule != nil && strings.EqualFold(documented, s.Observed.Schedule.String()) {
		return false
	}
	return !strings.EqualFold(documented, strings.TrimSpace(s.Observed.Effective))
}

// EnablementDiffers compares the last observation with the inventory value.
func (s ControlSnapshot) EnablementDiffers() bool {
	return s.Observed != nil && s.Automation.Enabled != s.Observed.Enabled
}

type ControlStatus struct {
	Action, Actor, State string
	IssuedAt             int64
}

func AutomationControlSnapshot(ctx context.Context, db *sql.DB, id int64, now time.Time) (ControlSnapshot, error) {
	var s ControlSnapshot
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	s, err = readAutomationObservation(ctx, db, tx, id, true)
	if err != nil || s.PairingID == 0 {
		return s, err
	}
	// Show the deadline immediately, even between cleanup passes.
	rows, err := tx.QueryContext(ctx, `SELECT action,actor,issued_at,CASE
		WHEN expires_at<=? AND state='queued' THEN 'expired'
		WHEN expires_at<=? AND state='dispatched' THEN 'timed_out'
		ELSE state END FROM automation_control_requests
		WHERE grant_id=? ORDER BY issued_at DESC,rowid DESC LIMIT 20`, now.Unix(), now.Unix(), s.PairingID)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var q ControlStatus
		if err := rows.Scan(&q.Action, &q.Actor, &q.IssuedAt, &q.State); err != nil {
			return s, err
		}
		s.Recent = append(s.Recent, q)
	}
	return s, rows.Err()
}

const displayPauseColumns = "since,actor,observed_at,needs_observation,retained_grant_id,retained_since,retained_actor,retained_observed_at,retained_target,retained_host"

// AutomationDetailSnapshot reads inventory, run evidence and observed timer state
// in one snapshot. Request history and credentials are outside the detail view.
func AutomationDetailSnapshot(ctx context.Context, db *sql.DB, id int64, control bool) (ControlSnapshot, *domain.BackupRun, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ControlSnapshot{}, nil, err
	}
	defer tx.Rollback()
	s, err := readAutomationObservation(ctx, db, tx, id, control)
	if err != nil {
		return s, nil, err
	}
	run, err := LatestAutomationAlertRunTx(ctx, tx, id)
	return s, run, err
}

func readAutomationObservation(ctx context.Context, db *sql.DB, tx *sql.Tx, id int64, control bool) (ControlSnapshot, error) {
	var s ControlSnapshot
	var err error
	s.Automation, err = NewAutomationRepo(db).GetTx(tx, id)
	if err != nil || !control {
		return s, err
	}
	if err := NewAutomationRepo(db).WithTx(tx).LoadPause(&s.Automation); err != nil {
		return s, err
	}
	var observation string
	err = tx.QueryRowContext(ctx, `SELECT g.id,g.target,g.last_poll,g.observed_at,g.observation,g.needs_observation,coalesce(p.actor,'unknown (host)'),
		EXISTS(SELECT 1 FROM automation_protected_grants WHERE id=g.id)
		FROM automation_control_grants g LEFT JOIN automation_last_known_pauses p ON p.automation_id=g.automation_id
		WHERE g.automation_id=?`, id).Scan(&s.PairingID, &s.Target, &s.LastPoll, &s.ObservedAt, &observation, &s.NeedsObservation, &s.PausedBy, &s.RequiresDetachAcknowledgement)
	if err == sql.ErrNoRows {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if observation != "" {
		s.Observed = &ctrl.Observation{}
		if err := ctrl.Decode([]byte(observation), s.Observed); err != nil {
			return s, err
		}
	}
	return s, nil
}

func AutomationPagePauses(ctx context.Context, tx *sql.Tx, ids []int64, items []domain.Automation) error {
	index := make(map[int64]int, len(items))
	for i, a := range items {
		index[a.ID] = i
	}
	return eachIDBatch(ids, func(placeholders string, args []any) error {
		rows, err := tx.QueryContext(ctx, `SELECT automation_id,`+displayPauseColumns+` FROM automation_display_pauses WHERE automation_id IN (`+placeholders+")", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, since, observedAt int64
			var actor string
			var needsObservation bool
			var retained domain.RetainedAutomationPause
			if err := rows.Scan(&id, &since, &actor, &observedAt, &needsObservation, &retained.PairingID, &retained.Since, &retained.Actor, &retained.ObservedAt, &retained.Target, &retained.Host); err != nil {
				return err
			}
			i := index[id]
			items[i].PauseNeedsObservation = needsObservation
			items[i].RetainedPause = retained
			items[i].PausedSince, items[i].PausedBy, items[i].PauseObservedAt = since, actor, observedAt
		}
		return rows.Err()
	})
}

// Only the last confirmed host observation can suppress a missing report.
func AutomationPausedTx(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	var paused bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_control_pauses WHERE automation_id=?)`, id).Scan(&paused)
	return paused, err
}

func AutomationPauseIDs(ctx context.Context, db *sql.DB) (map[int64]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT automation_id FROM automation_control_pauses")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paused := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		paused[id] = true
	}
	return paused, rows.Err()
}

// LoadPause reads the observation displayed on the public automation detail.
func (r *AutomationRepo) LoadPause(a *domain.Automation) error {
	retained := &a.RetainedPause
	err := r.db.QueryRow("SELECT "+displayPauseColumns+" FROM automation_display_pauses WHERE automation_id=?", a.ID).
		Scan(&a.PausedSince, &a.PausedBy, &a.PauseObservedAt, &a.PauseNeedsObservation, &retained.PairingID, &retained.Since, &retained.Actor, &retained.ObservedAt, &retained.Target, &retained.Host)
	if err == sql.ErrNoRows {
		return nil
	}
	return err
}
