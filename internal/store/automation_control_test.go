package store

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
)

type controlFixture struct {
	t         *testing.T
	db        *sql.DB
	hash      string
	id, grant int64
	now       time.Time
}

func newControlFixture(t *testing.T, db *sql.DB, name string) *controlFixture {
	t.Helper()
	if _, err := db.Exec("INSERT OR IGNORE INTO users(username,password_hash,role,created_at,updated_at) VALUES('owner','fixture','admin','','')"); err != nil {
		t.Fatal(err)
	}
	id, err := NewAutomationRepo(db).Create(domain.Automation{Name: name, SchedulerKind: "systemd", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	f := &controlFixture{t: t, db: db, id: id, now: time.Now().UTC().Truncate(time.Second), hash: "digest-" + name}
	err = f.change(ControlChange{Action: "pair", Target: "nightly", TokenHash: f.hash})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT id FROM automation_control_grants WHERE automation_id=?", id).Scan(&f.grant); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *controlFixture) change(c ControlChange) error {
	c.Actor, c.AutomationID, c.PairingID = "owner", f.id, f.grant
	return WithTxContext(f.t.Context(), f.db, func(tx *sql.Tx) error { return ChangeControlTx(f.t.Context(), tx, c, f.now) })
}

func (f *controlFixture) poll(p ctrl.Poll) (ctrl.Reply, error) {
	return AcceptControlPoll(f.t.Context(), f.db, f.hash, p, func() time.Time { return f.now })
}

func (f *controlFixture) snapshot() ControlSnapshot {
	f.t.Helper()
	s, err := AutomationControlSnapshot(f.t.Context(), f.db, f.id, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func TestControlTimeoutOfflineLateReceiptAndReplay(t *testing.T) {
	db := newTestDB(t)
	f := newControlFixture(t, db, "First")
	other := newControlFixture(t, db, "Second")
	f.now = f.now.Add(-10 * time.Minute)
	a := ControlChange{Action: "run_now", RequestID: strings.Repeat("a", 32)}
	if err := f.change(a); err != nil {
		t.Fatal(err)
	}
	// The background pass must expire never-delivered requests with no poll.
	if err := ExpireAutomationControl(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if got := f.snapshot().Recent[0].State; got != "expired" {
		t.Fatal(got)
	}
	if _, err := f.poll(ctrl.Poll{Receipt: &ctrl.Receipt{ID: a.RequestID, Code: "expired"}}); !errors.Is(err, ErrControlConflict) {
		t.Fatalf("receipt for never-delivered work: %v", err)
	}

	b := ControlChange{Action: "resume", RequestID: strings.Repeat("b", 32)}
	f.now = f.now.Add(time.Minute)
	if err := f.change(b); err != nil {
		t.Fatal(err)
	}
	paused := &ctrl.Observation{Paused: true, PausedSince: f.now.Add(-time.Hour).Unix(), TimeZone: "UTC"}
	if rep, err := f.poll(ctrl.Poll{Observed: paused}); err != nil || rep.Request == nil || rep.Request.ID != b.RequestID {
		t.Fatalf("dispatch %v %v", rep, err)
	}
	if rep, err := other.poll(ctrl.Poll{}); err != nil || rep.Request != nil {
		t.Fatal("cross-grant delivery", rep, err)
	}
	if _, err := other.poll(ctrl.Poll{Receipt: &ctrl.Receipt{ID: b.RequestID, Code: "applied"}}); !errors.Is(err, ErrControlConflict) {
		t.Fatal("cross-grant receipt", err)
	}
	f.now = f.now.Add(ctrl.MaxLifetime)
	// Snapshot is a read. It can show a deadline already reached while the
	// cleanup worker has not yet persisted the transition.
	if got := f.snapshot().Recent[0].State; got != "timed_out" {
		t.Fatal(got)
	}
	if n := countRows(t, db, "SELECT count(*) FROM automation_control_requests WHERE state='dispatched'"); n != 1 {
		t.Fatal("snapshot wrote state")
	}
	if err := ExpireAutomationControl(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	s := f.snapshot()
	if s.Recent[0].State != "timed_out" || !s.NeedsObservation || s.Observed == nil {
		t.Fatalf("timeout hid uncertainty or lost evidence: %+v", s)
	}
	ids, err := AutomationPauseIDs(t.Context(), db)
	if err != nil || ids[f.id] {
		t.Fatal("ambiguous resume still suppresses missing alerts", ids, err)
	}
	if rep, err := f.poll(ctrl.Poll{}); err != nil || rep.Request != nil {
		t.Fatal("timed out job replayed", rep, err)
	}

	// A new explicit action is allowed. A late receipt for the old action
	// settles its outcome without replacing a newer host observation.
	c := ControlChange{Action: "reschedule", RequestID: strings.Repeat("c", 32), Schedule: &ctrl.Schedule{Kind: "weekly", Weekdays: []int{7}, Hour: 4, Minute: 30}}
	if err := f.change(c); err != nil {
		t.Fatal(err)
	}
	fresh := &ctrl.Observation{TimeZone: "UTC", Effective: "Current schedule"}
	rep, err := f.poll(ctrl.Poll{Observed: fresh})
	if err != nil || rep.Request == nil || rep.Request.Schedule == nil || rep.Request.Schedule.String() != c.Schedule.String() {
		t.Fatal("typed schedule missing", rep, err)
	}
	late := ctrl.Poll{Receipt: &ctrl.Receipt{ID: b.RequestID, Code: "applied"}, Observed: paused}
	if rep, err := f.poll(late); err != nil || rep.Request == nil || rep.Request.ID != c.RequestID {
		t.Fatal("late receipt", rep, err)
	}
	if s := f.snapshot(); s.Observed.Paused || s.Recent[1].State != "applied" {
		t.Fatal("stale observation or lost receipt", s)
	}
	for range 2 {
		rep, err := f.poll(ctrl.Poll{Receipt: &ctrl.Receipt{ID: c.RequestID, Code: "uncertain"}})
		if err != nil || rep.Request != nil {
			t.Fatal("uncertain replay", rep, err)
		}
	}
	if err := f.change(c); err != nil {
		t.Fatal("form retry", err)
	}
	if n := countRows(t, db, "SELECT count(*) FROM automation_control_requests"); n != 3 {
		t.Fatal("retried form requeued", n)
	}
	if s := f.snapshot(); !s.NeedsObservation || s.Observed.Paused || s.Recent[0].State != "uncertain" {
		t.Fatal("ack-only invented evidence", s)
	}
	history, err := NewChangelogRepo(db).ListForEntity("automation", f.id)
	if err != nil {
		t.Fatal(err)
	}
	var ambiguous, uncertain int
	for _, e := range history {
		if e.Actor != "owner" {
			t.Fatal("lost actor", e)
		}
		switch e.Changes[0].New {
		case "timed_out":
			ambiguous++
		case "uncertain":
			uncertain++
		}
	}
	if ambiguous != 1 || uncertain != 1 {
		t.Fatal("lost or duplicate outcomes", history)
	}
}

func TestControlAcknowledgedDetachAbandonsDispatchedWork(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"script", "UPDATE automations SET script_path='/replacement' WHERE id=?"},
		{"scheduler", "UPDATE automations SET scheduler_kind='cron' WHERE id=?"},
		{"host", "UPDATE automations SET host_id=(SELECT id FROM hosts LIMIT 1) WHERE id=?"},
		{"deletion", "DELETE FROM automations WHERE id=?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newTestDB(t)
			if _, err := NewHostRepo(db).Create(domain.Host{Name: "Worker", Type: "vm"}); err != nil {
				t.Fatal(err)
			}
			f := newControlFixture(t, db, "Nightly")
			if err := f.change(ControlChange{Action: "pause", RequestID: strings.Repeat("a", 32)}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.poll(ctrl.Poll{}); err != nil {
				t.Fatal(err)
			}
			if err := f.change(ControlChange{Action: "revoke", AcknowledgeDetach: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(tc.sql, f.id); err != nil {
				t.Fatal(err)
			}
			if _, err := f.poll(ctrl.Poll{}); !errors.Is(err, ErrNotFound) {
				t.Fatal("stale grant", err)
			}
			history, err := NewChangelogRepo(db).ListForEntity("automation", f.id)
			if err != nil || len(history) != 5 || history[0].Changes[0].New != "revoke" || history[1].Actor != "owner" || history[1].Changes[0].New != "abandoned (outcome unknown)" {
				t.Fatal("abandoned work audit", history, err)
			}
		})
	}
}

func TestControlConcurrentEnqueueAndAtomicAudit(t *testing.T) {
	db := newTestDB(t)
	f := newControlFixture(t, db, "Job")
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, hex := range []string{"a", "b"} {
		go func() {
			<-start
			results <- f.change(ControlChange{Action: "pause", RequestID: strings.Repeat(hex, 32)})
		}()
	}
	close(start)
	wins, conflicts := 0, 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, ErrControlConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("%d wins %d conflicts", wins, conflicts)
	}
	reply, err := f.poll(ctrl.Poll{})
	if err != nil || reply.Request == nil {
		t.Fatal("dispatch", reply, err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_control_history BEFORE INSERT ON changelog BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.poll(ctrl.Poll{Receipt: &ctrl.Receipt{ID: reply.Request.ID, Code: "applied"}, Observed: &ctrl.Observation{TimeZone: "UTC"}}); err == nil {
		t.Fatal("receipt committed without audit")
	}
	s := f.snapshot()
	if s.Observed != nil || s.Recent[0].State != "dispatched" {
		t.Fatal("partial receipt", s)
	}
}

func TestControlPauseMarkerClockSkewAndActor(t *testing.T) {
	for _, skew := range []int64{-5, 5} {
		t.Run((time.Duration(skew) * time.Second).String(), func(t *testing.T) {
			db := newTestDB(t)
			f := newControlFixture(t, db, "Job")
			first := ControlChange{Action: "pause", RequestID: strings.Repeat("a", 32)}
			if err := f.change(first); err != nil {
				t.Fatal(err)
			}
			if _, err := f.poll(ctrl.Poll{}); err != nil {
				t.Fatal(err)
			}
			stamp := f.now.Unix() + skew
			obs := &ctrl.Observation{Enabled: true, Paused: true, PausedSince: stamp, TimeZone: "UTC"}
			receipt := &ctrl.Receipt{ID: first.RequestID, Code: "applied"}
			// A lost response can make the helper retry a receipt, this time
			// with the observation that was unavailable on its first attempt.
			if _, err := f.poll(ctrl.Poll{Receipt: receipt}); err != nil {
				t.Fatal(err)
			}
			if s := f.snapshot(); s.Observed != nil {
				t.Fatal("receipt invented pause")
			}
			if _, err := f.poll(ctrl.Poll{Receipt: receipt, Observed: obs}); err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				s := f.snapshot()
				if s.Observed == nil || !s.Observed.Enabled || !s.Observed.Paused || s.Observed.PausedSince != stamp || s.PausedBy != "owner" {
					t.Fatalf("lost marker or actor: %+v", s)
				}
			}
			check()
			if _, err := NewUserRepo(db).Create(domain.User{Username: "another-admin", Role: domain.RoleAdmin}); err != nil {
				t.Fatal(err)
			}
			next := ControlChange{AutomationID: f.id, PairingID: f.grant, Actor: "another-admin", Action: "pause", RequestID: strings.Repeat("b", 32)}
			if err := WithTx(db, func(tx *sql.Tx) error { return ChangeControlTx(t.Context(), tx, next, f.now) }); err != nil {
				t.Fatal(err)
			}
			if _, err := f.poll(ctrl.Poll{Observed: obs}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.poll(ctrl.Poll{Observed: obs, Receipt: &ctrl.Receipt{ID: next.RequestID, Code: "applied"}}); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}

func TestControlSnapshotDrift(t *testing.T) {
	s := ControlSnapshot{Automation: domain.Automation{Schedule: "Daily at 03:00", Enabled: true}}
	if s.ScheduleDiffers() || s.EnablementDiffers() {
		t.Fatal("missing observation cannot differ")
	}
	s.Observed = &ctrl.Observation{Enabled: true, Effective: "*-*-* 03:00:00", Schedule: &ctrl.Schedule{Kind: "daily", Hour: 3}}
	if s.ScheduleDiffers() || s.EnablementDiffers() {
		t.Fatal("equivalent typed schedule differs")
	}
	s.Automation.Schedule = "other"
	s.Automation.Enabled = false
	if !s.ScheduleDiffers() || !s.EnablementDiffers() {
		t.Fatal("different values not detected")
	}
	s.Automation.Schedule = s.Observed.Effective
	if s.ScheduleDiffers() {
		t.Fatal("matching raw schedule differs")
	}
}
