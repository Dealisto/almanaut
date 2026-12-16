package notify

import (
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func pairMonitoringFixture(t *testing.T, f *automationFixture) func(*ctrl.Observation) {
	t.Helper()
	if _, err := f.db.Exec("UPDATE automations SET scheduler_kind='systemd' WHERE id=?", f.id); err != nil {
		t.Fatal(err)
	}
	const digest = "monitoring-fixture"
	if _, err := f.db.Exec("INSERT INTO automation_control_grants(automation_id,token_hash,target) VALUES(?,?,?)", f.id, digest, "calendar"); err != nil {
		t.Fatal(err)
	}
	return func(observation *ctrl.Observation) {
		t.Helper()
		if _, err := store.AcceptControlPoll(t.Context(), f.db, digest, ctrl.Poll{Observed: observation}, func() time.Time { return f.now }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestObservedResumeRestartsMissingReportDeadline(t *testing.T) {
	for _, prior := range []string{"no report", "success", "running"} {
		t.Run(prior, func(t *testing.T) {
			f := newAutomationFixture(t)
			observe := pairMonitoringFixture(t, f)
			if prior != "no report" {
				f.report(t, "before-pause", prior, f.now)
			}
			observe(&ctrl.Observation{Paused: true, PausedSince: f.now.Unix(), TimeZone: "UTC"})
			f.now = f.now.Add(48 * time.Hour)
			active := &ctrl.Observation{Enabled: true, TimeZone: "UTC"}
			observe(active)

			sender := &fakeSender{}
			channel := NewAutomationChannel("ntfy", "first", sender)
			pass := func() {
				n := f.notifier(channel)
				n.ControlEnabled = true
				checkAutomationPass(t, n)
			}
			checkHealth := func(wantLate bool) {
				t.Helper()
				a, err := store.NewAutomationRepo(f.db).Get(f.id)
				if err != nil {
					t.Fatal(err)
				}
				history, err := store.NewBackupRunRepo(f.db).ListByAutomation(t.Context(), f.id)
				if err != nil {
					t.Fatal(err)
				}
				var latest *domain.BackupRun
				if prior != "no report" {
					if len(history) != 1 || history[0].RunID != "before-pause" {
						t.Fatalf("pre-pause history changed: %v", history)
					}
					latest = &history[0]
				}
				if state, _ := domain.AutomationRunHealth(a, latest, f.now); (state == "late") != wantLate {
					t.Errorf("run health at %s = %s, want late=%v", f.now, state, wantLate)
				}
			}
			pass()
			checkHealth(false)
			f.now = f.now.Add(time.Hour)
			observe(active) // A regular poll cannot extend the resume grace period.
			pass()
			checkHealth(false)
			if len(sender.sent) != 0 {
				t.Errorf("missing alert inside the resume grace period: %v", sender.sent)
			}
			f.now = f.now.Add(time.Second)
			checkHealth(true)
			pass()
			pass()
			if len(sender.sent) != 1 {
				t.Errorf("expected one alert after the new deadline, got %v", sender.sent)
			}
		})
	}
}

func TestPausedHelperSilenceIsIndependentOfRunFailures(t *testing.T) {
	f := newAutomationFixture(t)
	observe := pairMonitoringFixture(t, f)
	paused := &ctrl.Observation{Paused: true, PausedSince: f.now.Unix(), TimeZone: "UTC"}
	observe(paused)
	a, b := &fakeSender{}, &fakeSender{}
	first, second := NewAutomationChannel("ntfy", "first", a), NewAutomationChannel("discord", "second", b)
	pass := func() {
		n := f.notifier(first, second)
		n.ControlEnabled = true
		checkAutomationPass(t, n)
	}
	check := func(sender *fakeSender, silence, failures int) {
		t.Helper()
		var helper, failed int
		for _, msg := range sender.sent {
			body := strings.ToLower(msg.Body)
			switch {
			case strings.Contains(body, "helper") && strings.Contains(body, "index refresh"):
				helper++
			case strings.Contains(body, "failed"):
				failed++
			default:
				t.Errorf("unexpected paused-job notification: %q", msg.Body)
			}
		}
		if helper != silence || failed != failures {
			t.Errorf("got %d helper alerts and %d failures, want %d and %d", helper, failed, silence, failures)
		}
	}
	f.now = f.now.Add(5 * time.Minute)
	pass()
	check(a, 0, 0)
	f.now = f.now.Add(time.Second)
	observe(nil) // The helper polled without providing current timer evidence.
	f.report(t, "failed-while-paused", "failed", f.now)
	pass()
	pass()
	check(a, 1, 1)
	check(b, 1, 1)

	second = NewAutomationChannel("discord", "replacement", b)
	pass()
	check(a, 1, 1)
	check(b, 2, 2)

	// Fresh evidence rearms silence even if the notifier never checked the
	// recovered state. An unresolved run failure remains a single episode.
	observe(paused)
	f.now = f.now.Add(2 * time.Hour)
	pass()
	pass()
	check(a, 2, 1)
	check(b, 3, 2)
}

func TestUnconfirmedPauseSendsSilenceAndRunAlerts(t *testing.T) {
	f := newAutomationFixture(t)
	observe := pairMonitoringFixture(t, f)
	observe(&ctrl.Observation{Paused: true, PausedSince: f.now.Unix(), TimeZone: "UTC"})
	if _, err := f.db.Exec("UPDATE automation_control_grants SET needs_observation=1 WHERE automation_id=?", f.id); err != nil {
		t.Fatal(err)
	}
	ntfy, discord := &fakeSender{}, &fakeSender{}
	n := f.notifier(NewAutomationChannel("ntfy", "fixture-topic", ntfy), NewAutomationChannel("discord", "fixture-hook", discord))
	n.ControlEnabled = true
	checkAutomationPass(t, n)
	f.now = f.now.Add(72 * time.Hour)
	observe(nil)
	checkAutomationPass(t, n)
	f.report(t, "reported-failure", "failed", f.now)
	checkAutomationPass(t, n)
	checkAutomationPass(t, n)
	for channel, sender := range map[string]*fakeSender{"ntfy": ntfy, "discord": discord} {
		var silence, late, failed int
		for _, msg := range sender.sent {
			switch {
			case strings.Contains(msg.Body, "helper has stopped confirming"):
				silence++
			case strings.Contains(msg.Body, "expected interval"):
				late++
			case strings.Contains(msg.Body, "failed"):
				failed++
			}
		}
		if silence != 1 || late != 1 || failed != 1 || len(sender.sent) != 3 {
			t.Errorf("%s after 72 hours: silence=%d late=%d failed=%d total=%d", channel, silence, late, failed, len(sender.sent))
		}
	}
}
