package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

type automationFixture struct {
	db  *sql.DB
	id  int64
	now time.Time
}

func newAutomationFixture(t *testing.T) *automationFixture {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "automation.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := store.Migrate(db, ""); err != nil {
		t.Fatal(err)
	}
	id, err := store.NewAutomationRepo(db).Create(domain.Automation{
		Name: "index refresh", SchedulerKind: "cron", Enabled: true, AlertsEnabled: true, ExpectedIntervalMinutes: 60,
		Description: "private description", Notes: "private notes", ScriptPath: "/private/job",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2024, 11, 3, 5, 30, 0, 0, time.UTC)
	if _, err := db.Exec("UPDATE automations SET monitoring_since=? WHERE id=?", now.Format(time.RFC3339), id); err != nil {
		t.Fatal(err)
	}
	return &automationFixture{db: db, id: id, now: now}
}

func (f *automationFixture) report(t *testing.T, runID, status string, event time.Time) {
	t.Helper()
	run := domain.BackupRun{AutomationID: f.id, RunID: runID, Status: status}
	if status == "running" {
		run.StartedAt = event.Format(time.RFC3339Nano)
	} else {
		run.CompletedAt = event.Format(time.RFC3339Nano)
	}
	err := store.WithTx(f.db, func(tx *sql.Tx) error {
		_, _, err := store.NewBackupRunRepo(f.db).RecordAutomationTx(tx, run, f.now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *automationFixture) notifier(channels ...AutomationChannel) *AutomationNotifier {
	n := NewAutomationNotifier(f.db, channels)
	n.now = func() time.Time { return f.now }
	return n
}

func checkAutomationPass(t *testing.T, n *AutomationNotifier) {
	t.Helper()
	if err := n.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAutomationAlertRetriesOnlyFailedDestinationsAcrossRestart(t *testing.T) {
	f := newAutomationFixture(t)
	f.report(t, "private-run-id", "failed", f.now)
	fast, slow := &fakeSender{}, &fakeSender{}
	first := NewAutomationChannel("ntfy", "https://notify.example/private-topic", fast)
	second := NewAutomationChannel("discord", "https://notify.example/private-webhook", senderFunc(func(context.Context, Notification) error {
		return errors.New("offline")
	}))
	if err := f.notifier(first, second).Run(t.Context()); err == nil || len(fast.sent) != 1 {
		t.Fatalf("first pass: %v, sent %v", err, fast.sent)
	}
	firstBody := fast.sent[0].Body
	if strings.Contains(firstBody, "private") || !strings.Contains(firstBody, "index refresh") || !strings.Contains(firstBody, "failed") {
		t.Fatalf("unexpected alert: %q", firstBody)
	}
	var path string
	if err := f.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	f.db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.db.Close()
	second.sender = slow
	n := f.notifier(first, second)
	checkAutomationPass(t, n)
	f.now = f.now.Add(time.Minute)
	f.report(t, "consecutive-failure", "failed", f.now)
	checkAutomationPass(t, n)
	if len(fast.sent) != 1 || len(slow.sent) != 1 {
		t.Fatalf("duplicate or missing delivery: %v, %v", fast.sent, slow.sent)
	}
	// Changing a destination URL under the same channel name gets the current
	// incident. Neither the URL nor its embedded token belongs in receipts.
	second = NewAutomationChannel("discord", "https://notify.example/new-private-webhook", slow)
	checkAutomationPass(t, f.notifier(first, second))
	// Returning to the original destination retains its acknowledgement.
	checkAutomationPass(t, f.notifier(NewAutomationChannel("discord", "https://notify.example/private-webhook", slow)))
	var count, acknowledged int
	err = f.db.QueryRow(`SELECT count(*),count(CASE WHEN length(destination)=64 AND delivered=1 THEN 1 END)
		FROM automation_failure_deliveries`).Scan(&count, &acknowledged)
	if err != nil || count != 3 || acknowledged != 3 || len(slow.sent) != 2 || len(fast.sent) != 1 {
		t.Fatalf("rotation: receipts %d acknowledged %d sends %d/%d error %v", count, acknowledged, len(fast.sent), len(slow.sent), err)
	}
}

func TestAutomationAlertReclaimsInterruptedAttempt(t *testing.T) {
	f := newAutomationFixture(t)
	f.report(t, "interrupted", "failed", f.now)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	channel := NewAutomationChannel("ntfy", "topic", senderFunc(func(context.Context, Notification) error {
		cancel() // shutdown before the attempt can be released or acknowledged
		return ctx.Err()
	}))
	if err := f.notifier(channel).Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted pass: %v", err)
	}
	sender := &fakeSender{}
	channel.sender = sender
	n := f.notifier(channel)
	checkAutomationPass(t, n)
	if len(sender.sent) != 0 {
		t.Fatal("unexpired attempt was repeated")
	}
	f.now = f.now.Add(time.Minute)
	checkAutomationPass(t, n)
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 {
		t.Fatalf("expired attempt: %v", sender.sent)
	}
}

func TestAutomationAlertRearmsOnInterveningSuccess(t *testing.T) {
	f := newAutomationFixture(t)
	sender := &fakeSender{}
	n := f.notifier(NewAutomationChannel("ntfy", "topic", sender))
	f.now = f.now.Add(5 * time.Minute)
	f.report(t, "first-failure", "failed", f.now)
	checkAutomationPass(t, n)
	f.report(t, "delayed-old-success", "success", f.now.Add(-time.Minute))
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 {
		t.Fatalf("delayed evidence rearmed the incident: %v", sender.sent)
	}
	for _, includeStart := range []bool{true, false} {
		f.now = f.now.Add(time.Minute)
		runID := f.now.Format(time.RFC3339)
		if includeStart {
			f.report(t, runID, "running", f.now)
		}
		f.report(t, runID, "success", f.now)
		f.now = f.now.Add(time.Minute)
		f.report(t, f.now.Format(time.RFC3339), "failed", f.now)
		checkAutomationPass(t, n)
		checkAutomationPass(t, n)
	}
	if len(sender.sent) != 3 {
		t.Fatalf("want exactly one notification per failure incident: %v", sender.sent)
	}
}

func TestAutomationAlertGraceAndMissingCompletion(t *testing.T) {
	f := newAutomationFixture(t)
	sender := &fakeSender{}
	channel := NewAutomationChannel("ntfy", "topic", sender)
	n := f.notifier(channel)
	// One elapsed hour crosses the fallback transition, with the same local
	// clock time. The restarted notifier must retain the original deadline.
	f.now = f.now.Add(time.Hour).In(time.FixedZone("EST", -5*60*60))
	checkAutomationPass(t, n)
	if len(sender.sent) != 0 {
		t.Fatalf("early missing-first-report alert: %v", sender.sent)
	}
	f.now = f.now.Add(time.Second)
	checkAutomationPass(t, f.notifier(channel))
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 {
		t.Fatalf("first missed deadline: %v", sender.sent)
	}
	f.report(t, "job", "running", f.now)
	checkAutomationPass(t, n)
	f.now = f.now.Add(61 * time.Minute)
	checkAutomationPass(t, n)
	checkAutomationPass(t, n)
	if len(sender.sent) != 2 || !strings.Contains(sender.sent[1].Body, "completion") {
		t.Fatalf("missing completion: %v", sender.sent)
	}
	f.report(t, "job", "success", f.now)
	checkAutomationPass(t, n)
	f.now = f.now.Add(61 * time.Minute)
	checkAutomationPass(t, n)
	if len(sender.sent) != 3 {
		t.Fatalf("new missed deadline: %v", sender.sent)
	}
}

func TestAutomationAlertLateReportAfterRegistration(t *testing.T) {
	f := newAutomationFixture(t)
	sender := &fakeSender{}
	n := f.notifier(NewAutomationChannel("ntfy", "topic", sender))
	f.report(t, "delayed-start", "running", f.now.Add(-24*time.Hour))
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].Body, "completion") {
		t.Fatalf("old start received after registration: %v", sender.sent)
	}
}

func TestAutomationAlertRevalidatesAfterNetworkIO(t *testing.T) {
	for _, change := range []string{"disabled", "recovered", "deleted", "renamed", "host", "interval"} {
		t.Run(change, func(t *testing.T) {
			f := newAutomationFixture(t)
			f.report(t, "initial", "failed", f.now)
			later := &fakeSender{}
			second := NewAutomationChannel("z", "second", later)
			first := NewAutomationChannel("a", "first", senderFunc(func(ctx context.Context, _ Notification) error {
				// Another process checking the same destination sees the active lease.
				checkAutomationPass(t, f.notifier(NewAutomationChannel("a", "first", senderFunc(func(context.Context, Notification) error {
					t.Fatal("concurrent duplicate")
					return nil
				}))))
				repo := store.NewAutomationRepo(f.db)
				a, err := repo.Get(f.id)
				if err != nil {
					return err
				}
				switch change {
				case "disabled":
					a.AlertsEnabled = false
				case "recovered":
					f.report(t, "success", "success", f.now)
					return nil
				case "deleted":
					return repo.Delete(f.id)
				case "renamed":
					a.Name = "new name"
				case "interval":
					a.ExpectedIntervalMinutes++
				case "host":
					host, err := store.NewHostRepo(f.db).Create(domain.Host{Name: "new host", Type: "physical"})
					if err != nil {
						return err
					}
					a.HostID = &host
				}
				return repo.Update(a)
			}))
			checkAutomationPass(t, f.notifier(first, second))
			if change == "recovered" {
				// This destination first registers after the other send and recovery.
				if len(later.sent) != 0 {
					t.Fatalf("first registration replayed a recovered episode: %v", later.sent)
				}
			} else if change == "renamed" {
				if len(later.sent) != 1 || !strings.Contains(later.sent[0].Body, "new name") {
					t.Fatalf("stale name: %v", later.sent)
				}
			} else {
				state, err := store.ListAutomationAlerts(t.Context(), f.db)
				if err != nil || len(state) != 0 || len(later.sent) != 0 {
					t.Fatalf("obsolete incident after %s: %v, %v, %v", change, state, later.sent, err)
				}
			}
			if change == "host" || change == "interval" {
				a, err := store.NewAutomationRepo(f.db).Get(f.id)
				if err != nil {
					t.Fatal(err)
				}
				since, err := time.Parse(time.RFC3339Nano, a.MonitoringSince)
				if err != nil {
					t.Fatal(err)
				}
				f.now = since.Add(time.Duration(a.ExpectedIntervalMinutes) * time.Minute)
				checkAutomationPass(t, f.notifier(second))
				f.now = f.now.Add(time.Nanosecond)
				checkAutomationPass(t, f.notifier(second))
				if len(later.sent) != 1 || !strings.Contains(later.sent[0].Body, "first report") {
					t.Fatalf("new monitoring period after %s: %v", change, later.sent)
				}
			}
		})
	}
}

func TestAutomationConfirmedPauseOnlySuppressesMissingAndRechecks(t *testing.T) {
	f := newAutomationFixture(t)
	if _, err := f.db.Exec("UPDATE automations SET scheduler_kind='systemd' WHERE id=?", f.id); err != nil {
		t.Fatal(err)
	}
	other, err := store.NewAutomationRepo(f.db).Create(domain.Automation{Name: "Other", SchedulerKind: "systemd", Enabled: true, AlertsEnabled: true, ExpectedIntervalMinutes: 60})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE automations SET monitoring_since=? WHERE id=?", f.now.Format(time.RFC3339), other); err != nil {
		t.Fatal(err)
	}
	const hash = "test-pairing-digest"
	if _, err := f.db.Exec("INSERT INTO automation_control_grants(automation_id,token_hash,target) VALUES(?,?,?)", f.id, hash, "nightly"); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	n := f.notifier(NewAutomationChannel("ntfy", "test", sender))
	n.ControlEnabled = true
	checkAutomationPass(t, n) // Establish the destination while both jobs are healthy.
	if len(sender.sent) != 0 {
		t.Fatal("unexpected initial notification", sender.sent)
	}
	f.now = f.now.Add(2 * time.Hour)
	candidates, err := n.candidates(t.Context())
	if err != nil || len(candidates) != 2 {
		t.Fatalf("missing candidates %v %v", candidates, err)
	}
	observe := func(p ctrl.Observation) {
		t.Helper()
		if _, err := store.AcceptControlPoll(t.Context(), f.db, hash, ctrl.Poll{Observed: &p}, func() time.Time { return f.now }); err != nil {
			t.Fatal(err)
		}
	}
	observe(ctrl.Observation{Paused: true, PausedSince: f.now.Unix(), TimeZone: "UTC"})
	for _, c := range candidates {
		if err := n.deliver(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].Body, "Other") {
		t.Fatalf("pause during send selection: %v", sender.sent)
	}
	checkAutomationPass(t, n)
	f.report(t, "failed-during-pause", "failed", f.now)
	checkAutomationPass(t, n)
	if len(sender.sent) != 2 || !strings.Contains(sender.sent[1].Body, "failed") {
		t.Fatalf("failure suppressed: %v", sender.sent)
	}
	f.now = f.now.Add(2 * time.Hour)
	checkAutomationPass(t, n)
	if len(sender.sent) != 3 || !strings.Contains(sender.sent[2].Body, "helper") {
		t.Fatal("expected a silent helper alert while paused", sender.sent)
	}
	observe(ctrl.Observation{Enabled: true, TimeZone: "UTC"})
	checkAutomationPass(t, n)
	if len(sender.sent) != 3 {
		t.Fatal("missing alert inside resume grace period", sender.sent)
	}
}

func TestAutomationFailureEpisodesAcrossStartsAndOutage(t *testing.T) {
	f := newAutomationFixture(t)
	healthy, recovered := &fakeSender{}, &fakeSender{}
	first := NewAutomationChannel("a", "first", healthy)
	second := NewAutomationChannel("b", "second", senderFunc(func(context.Context, Notification) error { return errors.New("offline") }))
	step := func(id, status string) {
		t.Helper()
		f.now = f.now.Add(time.Second)
		f.report(t, id, status, f.now)
	}
	step("one", "failed")
	step("two", "running")
	err := f.notifier(first, second).Run(t.Context())
	if err == nil || len(healthy.sent) != 1 {
		t.Errorf("first failure followed by start: sent %d, delivery error %v", len(healthy.sent), err)
	}
	step("two", "failed")
	step("three", "running")
	step("three", "success")
	step("four", "failed")
	step("five", "running")
	step("five", "success")
	// No checks during the outage. Even the last terminal report falls out
	// of the bounded run list before the notifier restarts.
	for i := range store.BackupRunRetention + 1 {
		step(fmt.Sprintf("start-%d", i), "running")
	}
	var path string
	if err := f.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	f.db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.db.Close()
	second.sender = recovered
	for range 3 {
		checkAutomationPass(t, f.notifier(first, second))
	}
	if len(healthy.sent) != 2 || len(recovered.sent) != 1 || !strings.Contains(recovered.sent[0].Body, "2 failure episodes") {
		t.Errorf("after restart and pruning: healthy sends %d, recovered destination %v", len(healthy.sent), recovered.sent)
	}
}

func TestAutomationStartDoesNotRearmDeliveredFailure(t *testing.T) {
	f := newAutomationFixture(t)
	sender := &fakeSender{}
	n := f.notifier(NewAutomationChannel("test", "local", sender))
	f.report(t, "first", "failed", f.now)
	checkAutomationPass(t, n)
	f.now = f.now.Add(time.Minute)
	f.report(t, "next", "running", f.now)
	checkAutomationPass(t, n)
	f.report(t, "next", "failed", f.now)
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 {
		t.Fatalf("sent %d alerts within one failure episode, want one", len(sender.sent))
	}
}

func TestDelayedSuccessSeparatesFailureEpisodes(t *testing.T) {
	f := newAutomationFixture(t)
	sender := &fakeSender{}
	n := f.notifier(NewAutomationChannel("test", "local", sender))
	start := f.now
	f.now = start.Add(10 * time.Minute)
	f.report(t, "first", "failed", start)
	f.report(t, "last", "failed", f.now)
	checkAutomationPass(t, n)
	f.report(t, "earlier-success", "success", start.Add(-time.Minute))
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 {
		t.Fatal("success before both failures rearmed an alert")
	}
	f.report(t, "intervening", "running", start.Add(time.Minute))
	f.report(t, "intervening", "success", start.Add(2*time.Minute))
	f.report(t, "intervening", "success", start.Add(2*time.Minute))
	checkAutomationPass(t, n)
	checkAutomationPass(t, n)
	if len(sender.sent) != 2 {
		t.Fatalf("two distinct episodes produced %d alerts", len(sender.sent))
	}
}

func TestAutomationFailureStaysOpenAfterPruning(t *testing.T) {
	f := newAutomationFixture(t)
	sender := &fakeSender{}
	n := f.notifier(NewAutomationChannel("test", "local", sender))
	f.report(t, "first", "failed", f.now)
	for i := range store.BackupRunRetention {
		f.now = f.now.Add(time.Second)
		f.report(t, fmt.Sprintf("start-%d", i), "running", f.now)
	}
	f.now = f.now.Add(time.Second)
	// The first observation sees only start reports in the retained window.
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 {
		t.Fatalf("pruned open episode produced %d alerts", len(sender.sent))
	}
	f.report(t, "next", "failed", f.now)
	checkAutomationPass(t, n)
	if len(sender.sent) != 1 {
		t.Fatalf("open episode produced %d alerts", len(sender.sent))
	}
}

func TestAutomationFailureBaselineAndRestoredDestination(t *testing.T) {
	f := newAutomationFixture(t)
	known, rotated, active := &fakeSender{}, &fakeSender{}, &fakeSender{}
	original := NewAutomationChannel("ntfy", "first", known)
	// Register at zero before any failure or notification attempt.
	checkAutomationPass(t, f.notifier(original))
	step := func(id string, status string) {
		f.now = f.now.Add(time.Second)
		f.report(t, id, status, f.now)
	}
	for i := range 40 {
		step(fmt.Sprintf("failure-%d", i), "failed")
		step(fmt.Sprintf("recovery-%d", i), "success")
	}
	second := NewAutomationChannel("ntfy", "second", rotated)
	checkAutomationPass(t, f.notifier(second))
	if len(rotated.sent) != 0 {
		t.Errorf("first seen after recovery: sent %d historical alerts", len(rotated.sent))
	}
	step("open", "failed")
	step("next-start", "running")
	checkAutomationPass(t, f.notifier(NewAutomationChannel("ntfy", "third", active)))
	if len(active.sent) != 1 || !strings.Contains(active.sent[0].Body, "failed") {
		t.Errorf("first seen during active episode: got %d alerts", len(active.sent))
	}
	step("closed", "success")
	checkAutomationPass(t, f.notifier(original))
	checkAutomationPass(t, f.notifier(original))
	if len(known.sent) != 1 || !strings.Contains(known.sent[0].Body, "41 failure episodes") {
		t.Errorf("restored original destination: sent %d, want one summary of 41", len(known.sent))
	}
	checkAutomationPass(t, f.notifier(second))
	if len(rotated.sent) != 1 || !strings.Contains(rotated.sent[0].Body, "1 failure episode") {
		t.Errorf("restored second destination: sent %d, want only one intervening episode", len(rotated.sent))
	}
}

func TestAutomationFailureAcknowledgesOnlyReservedEpisodes(t *testing.T) {
	f := newAutomationFixture(t)
	var bodies []string
	var attempts int
	channel := NewAutomationChannel("ntfy", "fixture", senderFunc(func(_ context.Context, msg Notification) error {
		bodies = append(bodies, msg.Body)
		attempts++
		f.now = f.now.Add(time.Second)
		f.report(t, fmt.Sprintf("success-%d", attempts), "success", f.now)
		f.now = f.now.Add(time.Second)
		f.report(t, fmt.Sprintf("failed-%d", attempts), "failed", f.now)
		if attempts == 1 {
			return errors.New("offline")
		}
		return nil
	}))
	f.report(t, "first", "failed", f.now)
	if err := f.notifier(channel).Run(t.Context()); err == nil {
		t.Fatal("missing delivery error")
	}
	checkAutomationPass(t, f.notifier(channel))
	final := &fakeSender{}
	channel.sender = final
	checkAutomationPass(t, f.notifier(channel))
	checkAutomationPass(t, f.notifier(channel))
	if len(bodies) != 2 || !strings.Contains(bodies[1], "2 failure episodes") || len(final.sent) != 1 || !strings.Contains(final.sent[0].Body, "1 failure episode") {
		t.Fatalf("retry and concurrent arrivals: %v, later %v", bodies, final.sent)
	}
}

func TestAutomationFailureExpiredAcknowledgementAfterRetry(t *testing.T) {
	f := newAutomationFixture(t)
	f.report(t, "first", "failed", f.now)
	later := &fakeSender{}
	channel := NewAutomationChannel("ntfy", "fixture", later)
	slow := channel
	slow.sender = senderFunc(func(context.Context, Notification) error {
		f.now = f.now.Add(time.Minute)
		f.report(t, "recovery", "success", f.now)
		f.now = f.now.Add(time.Second)
		f.report(t, "second", "failed", f.now)
		retry := channel
		retry.sender = senderFunc(func(_ context.Context, msg Notification) error {
			if !strings.Contains(msg.Body, "2 failure episodes") {
				t.Fatalf("reclaimed lease: %q", msg.Body)
			}
			return errors.New("offline")
		})
		if err := f.notifier(retry).Run(t.Context()); err == nil {
			t.Fatal("missing retry failure")
		}
		return nil // the original acknowledgement arrives after the new attempt
	})
	checkAutomationPass(t, f.notifier(slow))
	checkAutomationPass(t, f.notifier(channel))
	checkAutomationPass(t, f.notifier(channel))
	if len(later.sent) != 1 || !strings.Contains(later.sent[0].Body, "2 failure episodes") {
		t.Fatalf("stale acknowledgement advanced the new attempt: %v", later.sent)
	}
}

func TestAutomationFailureSummaryPerAutomation(t *testing.T) {
	f := newAutomationFixture(t)
	firstID := f.id
	secondID, err := store.NewAutomationRepo(f.db).Create(domain.Automation{
		Name: "second fixture", SchedulerKind: "cron", Enabled: true, AlertsEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE automations SET monitoring_since=? WHERE id=?", f.now.Format(time.RFC3339), secondID); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	n := f.notifier(NewAutomationChannel("ntfy", "fixture", sender))
	checkAutomationPass(t, n)
	for i, id := range []int64{firstID, secondID} {
		f.id = id
		for episode := range i + 2 {
			f.now = f.now.Add(time.Second)
			f.report(t, fmt.Sprintf("failed-%d", episode), "failed", f.now)
			f.now = f.now.Add(time.Second)
			f.report(t, fmt.Sprintf("ok-%d", episode), "success", f.now)
		}
	}
	checkAutomationPass(t, n)
	checkAutomationPass(t, n)
	if len(sender.sent) != 2 || sender.sent[0].Body == sender.sent[1].Body {
		t.Fatalf("want a distinct summary per automation, got %v", sender.sent)
	}
	for _, msg := range sender.sent {
		switch {
		case strings.Contains(msg.Body, "(index refresh)") && strings.Contains(msg.Body, "2 failure episodes"):
		case strings.Contains(msg.Body, "(second fixture)") && strings.Contains(msg.Body, "3 failure episodes"):
		default:
			t.Fatalf("wrong summary: %q", msg.Body)
		}
	}
}

func TestKnownFailureDestinationStartsNewMonitoringPeriodsAtZero(t *testing.T) {
	for _, change := range []string{"new automation", "host", "enabled", "alerts", "interval"} {
		t.Run(change, func(t *testing.T) {
			f := newAutomationFixture(t)
			sender := &fakeSender{}
			channel := NewAutomationChannel("ntfy", "existing", sender)
			checkAutomationPass(t, f.notifier(channel))
			repo := store.NewAutomationRepo(f.db)
			job, err := repo.Get(f.id)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "new automation":
				job.Name = "new job"
				f.id, err = repo.Create(job)
			case "host":
				host, e := store.NewHostRepo(f.db).Create(domain.Host{Name: "other", Type: "physical"})
				if e != nil {
					t.Fatal(e)
				}
				job.HostID = &host
			case "enabled", "alerts":
				if change == "enabled" {
					job.Enabled = false
				} else {
					job.AlertsEnabled = false
				}
				if err := repo.Update(job); err != nil {
					t.Fatal(err)
				}
				job.Enabled, job.AlertsEnabled = true, true
			case "interval":
				job.ExpectedIntervalMinutes++
			}
			if change != "new automation" {
				err = repo.Update(job)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.now = f.now.Add(time.Second)
			f.report(t, "failure", "failed", f.now)
			f.now = f.now.Add(time.Second)
			f.report(t, "recovery", "success", f.now)
			checkAutomationPass(t, f.notifier(channel))
			checkAutomationPass(t, f.notifier(channel))
			if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].Body, "1 failure episode") {
				t.Fatalf("known destination after %s: want one recovered failure, got %v", change, sender.sent)
			}
			rotated := &fakeSender{}
			checkAutomationPass(t, f.notifier(NewAutomationChannel("ntfy", "new-url", rotated)))
			if len(rotated.sent) != 0 {
				t.Fatalf("new URL replayed past failures: %v", rotated.sent)
			}
		})
	}
}

func TestFirstFailureDestinationBaselinesAllExistingAutomations(t *testing.T) {
	f := newAutomationFixture(t)
	original := f.id
	other, err := store.NewAutomationRepo(f.db).Create(domain.Automation{Name: "second", SchedulerKind: "cron", Enabled: true, AlertsEnabled: true, ExpectedIntervalMinutes: 60})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{original, other} {
		f.id = id
		f.report(t, "failure", "failed", f.now)
		f.now = f.now.Add(time.Second)
		f.report(t, "recovery", "success", f.now)
	}
	sender := &fakeSender{}
	checkAutomationPass(t, f.notifier(NewAutomationChannel("ntfy", "rotated", sender)))
	if len(sender.sent) != 0 {
		t.Fatal("new destination replayed history", sender.sent)
	}
}
