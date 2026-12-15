package notify

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

type AutomationChannel struct {
	name        string
	destination string
	sender      Sender
}

func NewAutomationChannel(name, endpoint string, sender Sender) AutomationChannel {
	return AutomationChannel{name: name, destination: fmt.Sprintf("%x", sha256.Sum256([]byte(endpoint))), sender: sender}
}

type AutomationNotifier struct {
	ControlEnabled bool
	db             *sql.DB
	channels       []AutomationChannel
	now            func() time.Time
}

func NewAutomationNotifier(db *sql.DB, channels []AutomationChannel) *AutomationNotifier {
	return &AutomationNotifier{db: db, channels: channels, now: time.Now}
}

// automationIncident uses the same deadlines as the run page. Missing first
// reports have their own persisted grace period. A fresh run that itself
// becomes overdue establishes a new missed deadline, even between checks.
func automationIncident(a domain.Automation, latest *domain.BackupRun, now time.Time) (key, body string) {
	if !a.Enabled || !a.AlertsEnabled {
		return "", ""
	}
	// Keep prior-policy receipts in run history. An old run delivered during
	// the current period still uses its event time for the health deadline.
	since, err := time.Parse(time.RFC3339Nano, a.MonitoringSince)
	if latest != nil && err == nil {
		if received, err := time.Parse(time.RFC3339Nano, latest.ReceivedAt); err == nil && received.Before(since) {
			latest = nil
		}
	}
	state, description := domain.AutomationRunHealth(a, latest, now)
	switch state {
	case "never":
		if err != nil || a.ExpectedIntervalMinutes <= 0 || now.Sub(since) <= time.Duration(a.ExpectedIntervalMinutes)*time.Minute {
			return "", ""
		}
	case "late":
		if latest != nil {
			state = fmt.Sprintf("late/%d/%s", latest.ID, latest.Status)
		}
	default:
		return "", ""
	}
	return state, fmt.Sprintf("Automation #%d (%s): %s", a.ID, a.Name, description)
}

type automationCandidate struct {
	key            store.AutomationAlertKey
	channel        AutomationChannel
	lastAttempt    int64
	failureBacklog int64
	silentHelper   bool
}

func (n *AutomationNotifier) candidates(ctx context.Context) ([]automationCandidate, error) {
	automations, err := store.NewAutomationRepo(n.db).List()
	if err != nil {
		return nil, err
	}
	runs, err := store.NewBackupRunRepo(n.db).LatestByAutomation(ctx)
	if err != nil {
		return nil, err
	}
	alerts, err := store.ListAutomationAlerts(ctx, n.db)
	if err != nil {
		return nil, err
	}
	now := n.now()
	var paused map[int64]bool
	if n.ControlEnabled {
		paused, err = store.AutomationPauseIDs(ctx, n.db)
		if err != nil {
			return nil, err
		}
	}
	var candidates []automationCandidate
	for _, a := range automations {
		var latest *domain.BackupRun
		if r, ok := runs[a.ID]; ok {
			latest = &r
		}
		incident, _ := automationIncident(a, latest, now)
		if paused[a.ID] && isMissingIncident(incident) {
			incident = ""
		}
		for _, channel := range n.channels {
			key := store.AutomationAlertKey{AutomationID: a.ID, Channel: channel.name}
			alert := alerts[key]
			if incident == "" && alert.ID == 0 {
				continue
			}
			if incident == alert.Incident && channel.destination == alert.Destination && (alert.Delivered || now.Unix() < alert.LeaseUntil) {
				continue
			}
			candidates = append(candidates, automationCandidate{key: key, channel: channel, lastAttempt: alert.ID})
		}
	}
	for _, channel := range n.channels {
		if n.ControlEnabled {
			ids, err := store.PendingSilentHelpers(ctx, n.db, channel.name, channel.destination, now)
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				candidates = append(candidates, automationCandidate{
					key: store.AutomationAlertKey{AutomationID: id, Channel: channel.name}, channel: channel, silentHelper: true,
				})
			}
		}
		pending, err := store.PendingAutomationFailures(ctx, n.db, channel.name, channel.destination, now)
		if err != nil {
			return nil, err
		}
		for _, p := range pending {
			candidates = append(candidates, automationCandidate{
				key:     store.AutomationAlertKey{AutomationID: p.AutomationID, Channel: channel.name},
				channel: channel, lastAttempt: p.LastAttempt, failureBacklog: p.Remaining,
			})
		}
	}
	// Untouched and least recently attempted first, including after restart.
	slices.SortFunc(candidates, func(a, b automationCandidate) int {
		return cmp.Or(cmp.Compare(a.lastAttempt, b.lastAttempt), cmp.Compare(a.key.AutomationID, b.key.AutomationID), cmp.Compare(a.key.Channel, b.key.Channel))
	})
	return candidates, nil
}

func isMissingIncident(key string) bool {
	return key == "never" || strings.HasPrefix(key, "late/") || key == "late"
}

func (n *AutomationNotifier) deliver(ctx context.Context, c automationCandidate) (bool, error) {
	var attempt int64
	var body string
	err := store.WithTxContext(ctx, n.db, func(tx *sql.Tx) error {
		a, err := store.NewAutomationRepo(n.db).GetTx(tx, c.key.AutomationID)
		if errors.Is(err, store.ErrNotFound) {
			return nil // receipts cascade on deletion
		}
		if err != nil {
			return err
		}
		now := n.now()
		if c.silentHelper {
			attempt, err = store.ReserveSilentHelperTx(ctx, tx, c.key, c.channel.destination, now)
			body = fmt.Sprintf("Automation #%d (%s): the helper has stopped confirming the paused timer. Check the helper and timer on the host.", a.ID, a.Name)
			return err
		}
		if c.failureBacklog > 0 {
			var episode int64
			attempt, episode, err = store.ReserveAutomationFailureTx(ctx, tx, c.key, c.channel.destination, now)
			body = fmt.Sprintf("Automation #%d (%s): a reported run failed (episode %d).", a.ID, a.Name, episode)
			return err
		}
		latest, err := store.LatestAutomationAlertRunTx(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		incident, message := automationIncident(a, latest, now)
		if n.ControlEnabled && isMissingIncident(incident) {
			paused, err := store.AutomationPausedTx(ctx, tx, a.ID)
			if err != nil {
				return err
			}
			if paused {
				incident = ""
			}
		}
		body = message
		attempt, err = store.ReserveAutomationAlertTx(ctx, tx, c.key, c.channel.destination, incident, latest, now)
		return err
	})
	if err != nil || attempt == 0 {
		return false, err
	}
	err = c.channel.sender.Send(ctx, Notification{Title: "Automation alert", Body: body, Tags: "warning"})
	finish := store.FinishAutomationAlert
	if c.failureBacklog > 0 {
		finish = store.FinishAutomationFailure
	} else if c.silentHelper {
		finish = store.FinishSilentHelper
	}
	err = errors.Join(err, finish(ctx, n.db, attempt, err == nil))
	return err == nil, err
}

func (n *AutomationNotifier) Run(ctx context.Context) error {
	candidates, err := n.candidates(ctx)
	if err != nil {
		return err
	}
	var result error
	// Drain the backlog seen at the start of this pass in round-robin order.
	// A failed destination gets another attempt on the next scheduled pass.
	for len(candidates) > 0 {
		c := candidates[0]
		candidates = candidates[1:]
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if sent, err := n.deliver(ctx, c); err != nil {
			result = errors.Join(result, fmt.Errorf("automation %d, %s: %w", c.key.AutomationID, c.key.Channel, err))
		} else if sent && c.failureBacklog > 1 {
			c.failureBacklog--
			candidates = append(candidates, c)
		}
	}
	return result
}
