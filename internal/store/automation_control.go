package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
)

var ErrControlConflict = errors.New("pairing, request or receipt conflicts with current state")
var ErrControlInput = errors.New("invalid automation control action")

// ControlChange carries the authenticated administrator and the pairing
// displayed on the confirmation form. Only the explicit pair action mints a grant.
type ControlChange struct {
	AcknowledgeDetach                           bool
	AutomationID, PairingID                     int64
	Actor, Action, Target, TokenHash, RequestID string
	Schedule                                    *ctrl.Schedule
}

func ChangeControlTx(ctx context.Context, tx *sql.Tx, c ControlChange, now time.Time) error {
	var name, kind, target, epoch string
	var pairing int64
	err := tx.QueryRowContext(ctx, `SELECT a.name,a.scheduler_kind,coalesce(g.id,0),coalesce(g.target,''),coalesce(g.clock_epoch,'')
		FROM automations a LEFT JOIN automation_control_grants g ON g.automation_id=a.id WHERE a.id=?`, c.AutomationID).Scan(&name, &kind, &pairing, &target, &epoch)
	if err != nil {
		return notFound(err)
	}
	if c.Actor == "" {
		return ErrControlInput
	}
	if c.Action == "clear_pause" {
		return clearRetainedPauseTx(ctx, tx, c, name, now)
	}
	if kind != "systemd" {
		return ErrControlInput
	}
	if pairing != c.PairingID {
		return ErrControlConflict
	}
	switch c.Action {
	case "pair", "revoke":
		var acknowledged bool
		if c.Action == "pair" {
			if pairing != 0 {
				return ErrControlConflict
			}
			if !ctrl.ValidTarget(c.Target) || c.TokenHash == "" {
				return ErrControlInput
			}
			target = c.Target
			err = tx.QueryRowContext(ctx, `INSERT INTO automation_control_grants(automation_id,target,token_hash) VALUES(?,?,?) RETURNING id`, c.AutomationID, target, c.TokenHash).Scan(&pairing)
		} else {
			if pairing == 0 {
				return ErrControlConflict
			}
			acknowledged, err = acknowledgeDetachTx(ctx, tx, c)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM automation_control_grants WHERE id=?`, pairing)
		}
		if err != nil {
			return err
		}
		changes := []domain.FieldChange{
			{Field: "Pairing", New: c.Action},
			{Field: "Pairing ID", New: strconv.FormatInt(pairing, 10)},
			{Field: "Local target", New: target},
		}
		if acknowledged {
			changes = append(changes, domain.FieldChange{Field: "Detach warning", New: "acknowledged"})
		}
		return (&ChangelogRepo{db: tx}).Create(ChangeEvent{EntityType: "automation", EntityID: c.AutomationID, Label: name, Actor: c.Actor, Action: "control",
			Changes: changes, CreatedAt: now.UTC().Format(time.RFC3339)})
	}
	if pairing == 0 {
		return ErrControlConflict
	}
	req := ctrl.Request{ID: c.RequestID, Target: target, Action: c.Action, Schedule: c.Schedule, IssuedAt: now.Unix(), ExpiresAt: now.Add(ctrl.MaxLifetime).Unix()}
	if !ctrl.ValidID(req.ID) || req.Validate(now) != nil {
		return ErrControlInput
	}
	schedule := ""
	if req.Schedule != nil {
		b, err := json.Marshal(req.Schedule)
		if err != nil {
			return err
		}
		schedule = string(b)
	}
	if err := expireControl(ctx, tx, pairing, now); err != nil {
		return err
	}
	// Resolve the account under the same write lock as the authenticated
	// enqueue. A later account with the same username is a different issuer.
	var issuerID int64
	err = tx.QueryRowContext(ctx, "SELECT id FROM users WHERE username=? AND role='admin'", c.Actor).Scan(&issuerID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrControlAdmin
	}
	if err != nil {
		return err
	}
	// A double submit, even after a successful receipt, reuses the form's ID.
	var previousGrant, previousIssuer int64
	var actor, action, previousSchedule string
	err = tx.QueryRowContext(ctx, `SELECT grant_id,coalesce(actor_user_id,0),actor,action,schedule FROM automation_control_requests WHERE id=?`, req.ID).Scan(&previousGrant, &previousIssuer, &actor, &action, &previousSchedule)
	if err == nil {
		if previousGrant == pairing && previousIssuer == issuerID && actor == c.Actor && action == req.Action && previousSchedule == schedule {
			return nil
		}
		return ErrControlConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO automation_control_requests(id,grant_id,automation_id,label,actor,action,schedule,issued_at,expires_at,updated_at,clock_epoch,actor_user_id)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, req.ID, pairing, c.AutomationID, name, c.Actor, req.Action, schedule, req.IssuedAt, req.ExpiresAt, now.Unix(), epoch, issuerID)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if count == 0 && err == nil {
		return ErrControlConflict
	}
	return err
}

type controlExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func expireControl(ctx context.Context, db controlExecer, grant int64, now time.Time) error {
	query := `UPDATE automation_control_requests SET
		state=CASE delivered WHEN 0 THEN 'expired' ELSE 'timed_out' END,updated_at=?
		WHERE state IN ('queued','dispatched') AND expires_at<=?`
	args := []any{now.Unix(), now.Unix()}
	if grant != 0 {
		query += " AND grant_id=?"
		args = append(args, grant)
	}
	_, err := db.ExecContext(ctx, query, args...)
	return err
}

// ExpireAutomationControl releases stale work without a helper connection.
func ExpireAutomationControl(ctx context.Context, db *sql.DB) error {
	return expireControl(ctx, db, 0, time.Now())
}

// AcceptControlPoll rechecks the dedicated credential under the write lock.
// A failed receipt also rolls back the observation and delivery.
func AcceptControlPoll(ctx context.Context, db *sql.DB, hash string, p ctrl.Poll, clock func() time.Time) (ctrl.Reply, error) {
	var reply ctrl.Reply
	if p.Validate() != nil {
		return reply, ErrControlInput
	}
	err := WithTxContext(ctx, db, func(tx *sql.Tx) error {
		now := clock()
		var grant int64
		var target string
		err := tx.QueryRowContext(ctx, `SELECT id,target FROM automation_control_grants WHERE token_hash=?`, hash).Scan(&grant, &target)
		if err != nil {
			return notFound(err)
		}
		if err := expireControl(ctx, tx, grant, now); err != nil {
			return err
		}
		observe := true
		if p.Receipt != nil {
			observe, err = recordControlReceipt(ctx, tx, grant, *p.Receipt, p.Observed != nil, now)
			if err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE automation_control_grants SET last_poll=?,clock_epoch=? WHERE id=?", now.Unix(), p.Epoch, grant); err != nil {
			return err
		}
		if observe && p.Observed != nil {
			if p.Observed.Paused {
				if err := attributeControlPause(ctx, tx, grant, p.Observed.PausedSince); err != nil {
					return err
				}
			}
			if !p.Observed.Paused {
				// The previous raw observation survives an uncertain receipt.
				// Only an accepted paused-to-active transition resets the clock.
				if _, err := tx.ExecContext(ctx, `UPDATE automations SET resumed_at=?1, monitoring_since=?1
					WHERE id=(SELECT automation_id FROM automation_control_grants WHERE id=?2
					AND json_extract(nullif(observation,''),'$.paused')=1)`, now.UTC().Format(time.RFC3339Nano), grant); err != nil {
					return err
				}
			}
			b, err := json.Marshal(p.Observed)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE automation_control_grants SET observation=?,observed_at=?,needs_observation=0 WHERE id=?`, string(b), now.Unix(), grant); err != nil {
				return err
			}
		}
		req := ctrl.Request{Target: target}
		var schedule, requestEpoch string
		var authorized bool
		err = tx.QueryRowContext(ctx, `SELECT id,action,schedule,issued_at,expires_at,clock_epoch,
			EXISTS(SELECT 1 FROM users WHERE id=q.actor_user_id AND role='admin') FROM automation_control_requests q
			WHERE grant_id=? AND state IN ('queued','dispatched')`, grant).Scan(&req.ID, &req.Action, &schedule, &req.IssuedAt, &req.ExpiresAt, &requestEpoch, &authorized)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !authorized {
			_, err = tx.ExecContext(ctx, `UPDATE automation_control_requests SET state=CASE delivered
				WHEN 0 THEN 'authorization_lost' ELSE 'authorization_lost_after_delivery' END, updated_at=? WHERE id=?`, now.Unix(), req.ID)
			return err
		}
		if schedule != "" {
			req.Schedule = &ctrl.Schedule{}
			if err := ctrl.Decode([]byte(schedule), req.Schedule); err != nil {
				return err
			}
		}
		if err := req.Validate(now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE automation_control_requests SET state='dispatched',updated_at=?,delivered=1,
			previous_pause_since=coalesce((SELECT json_extract(nullif(observation,''),'$.paused_since')
				FROM automation_control_grants WHERE id=?),0) WHERE id=? AND delivered=0`, now.Unix(), grant, req.ID)
		if requestEpoch != "" {
			req.ID = requestEpoch + "." + req.ID
		}
		reply.Request = &req
		return err
	})
	if err != nil {
		return ctrl.Reply{}, err
	}
	return reply, nil
}

func recordControlReceipt(ctx context.Context, tx *sql.Tx, grant int64, r ctrl.Receipt, hasObservation bool, now time.Time) (bool, error) {
	epoch, local, _ := ctrl.SplitRequestID(r.ID)
	var state, action string
	var superseded, awaitingObservation bool
	err := tx.QueryRowContext(ctx, `SELECT state,action,EXISTS(SELECT 1 FROM automation_control_requests newer
		WHERE newer.grant_id=q.grant_id AND newer.rowid>q.rowid AND newer.delivered=1),
		(SELECT needs_observation OR observed_at=0 FROM automation_control_grants WHERE id=q.grant_id)
		FROM automation_control_requests q WHERE grant_id=? AND id=? AND clock_epoch=? AND delivered=1`, grant, local, epoch).Scan(&state, &action, &superseded, &awaitingObservation)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrControlConflict
	}
	if err != nil {
		return false, err
	}
	// A duplicate or delayed result may carry an old observation. Preserve the
	// newer snapshot; independent regular polls continue to refresh it.
	if state == r.Code {
		return !superseded && awaitingObservation, nil
	}
	if state != "dispatched" && state != "timed_out" && state != "authorization_lost_after_delivery" {
		return false, ErrControlConflict
	}
	if !hasObservation && !superseded && (action == "pause" || action == "resume" || action == "reschedule") && (r.Code == "applied" || r.Code == "uncertain" || r.Code == "failed") {
		if _, err = tx.ExecContext(ctx, `UPDATE automation_control_grants SET needs_observation=1 WHERE id=?`, grant); err != nil {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE automation_control_requests SET state=?,updated_at=? WHERE id=?`, r.Code, now.Unix(), local)
	return !superseded, err
}

// Attribute a pause only after an applied request and a host observation agree.
// The helper clock can differ by five seconds. Freeze the first matching
// request against the host marker, including when the receipt arrives alone.
// An already observed pause cannot be attributed to a later request.
func attributeControlPause(ctx context.Context, tx *sql.Tx, grant, since int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE automation_control_requests SET confirmed_pause_since=?
		WHERE id=(SELECT id FROM automation_control_requests
			WHERE grant_id=? AND action='pause' AND state='applied' AND confirmed_pause_since=0
			  AND previous_pause_since!=? AND ? BETWEEN issued_at-5 AND min(updated_at,expires_at)+5
			ORDER BY issued_at,rowid LIMIT 1)
		  AND NOT EXISTS(SELECT 1 FROM automation_control_requests
			WHERE grant_id=? AND confirmed_pause_since=? AND confirmed_pause_since>0)`,
		since, grant, since, since, grant, since)
	return err
}
