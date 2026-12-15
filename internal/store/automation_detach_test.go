package store

import (
	"database/sql"
	"strings"
	"testing"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
)

func TestProtectedAutomationInventoryWritesNeedAcknowledgedDetach(t *testing.T) {
	type inventory struct {
		job  domain.Automation
		host int64
	}
	cases := []struct {
		name  string
		write func(*sql.DB, inventory) error
	}{
		{"host reassignment", func(db *sql.DB, i inventory) error {
			i.job.HostID = nil
			return NewAutomationRepo(db).Update(i.job)
		}},
		{"scheduler change", func(db *sql.DB, i inventory) error {
			i.job.SchedulerKind = "cron"
			return NewAutomationRepo(db).Update(i.job)
		}},
		{"script path change", func(db *sql.DB, i inventory) error {
			i.job.ScriptPath = "/fixtures/replacement"
			return NewAutomationRepo(db).Update(i.job)
		}},
		{"host deletion", func(db *sql.DB, i inventory) error {
			return NewHostRepo(db).Delete(i.host)
		}},
		{"automation deletion", func(db *sql.DB, i inventory) error {
			return NewAutomationRepo(db).Delete(i.job.ID)
		}},
		{"inventory replacement", func(db *sql.DB, i inventory) error {
			snapshot, err := Export(db)
			if err != nil {
				return err
			}
			return Import(db, snapshot)
		}},
	}
	for _, state := range []string{"paused", "queued", "dispatched"} {
		t.Run(state, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					db := newTestDB(t)
					host, err := NewHostRepo(db).Create(domain.Host{Name: "Fixture host", Type: "vm"})
					if err != nil {
						t.Fatal(err)
					}
					f := newControlFixture(t, db, "Fixture timer")
					// Assign the host before pairing a fresh grant for this identity.
					job, err := NewAutomationRepo(db).Get(f.id)
					if err != nil {
						t.Fatal(err)
					}
					job.HostID = &host
					if err := NewAutomationRepo(db).Update(job); err != nil {
						t.Fatal(err)
					}
					f.grant = 0
					if err := f.change(ControlChange{Action: "pair", Target: "nightly", TokenHash: f.hash}); err != nil {
						t.Fatal(err)
					}
					f.grant = f.snapshot().PairingID
					if state == "paused" {
						_, err = f.poll(ctrl.Poll{Observed: &ctrl.Observation{Paused: true, PausedSince: f.now.Unix(), TimeZone: "UTC"}})
					} else {
						err = f.change(ControlChange{Action: "pause", RequestID: strings.Repeat("c", 32)})
						if err == nil && state == "dispatched" {
							_, err = f.poll(ctrl.Poll{})
						}
					}
					if err != nil {
						t.Fatal(err)
					}
					job.Notes = "Routine inventory note"
					if err := NewAutomationRepo(db).Update(job); err != nil {
						t.Fatalf("ordinary edit failed: %v", err)
					}
					if err := tc.write(db, inventory{job: job, host: host}); err == nil {
						t.Fatal("protected inventory mutation committed without an acknowledged detach")
					}
					actual, err := NewAutomationRepo(db).Get(f.id)
					if err != nil || actual.HostID == nil || *actual.HostID != host || actual.SchedulerKind != job.SchedulerKind || actual.ScriptPath != job.ScriptPath || actual.Notes != job.Notes {
						t.Fatalf("protected record changed: %+v, %v", actual, err)
					}
					if s := f.snapshot(); s.PairingID != f.grant || (state != "paused" && (len(s.Recent) != 1 || s.Recent[0].State != state)) {
						t.Fatalf("protected control state changed: %+v", s)
					}
				})
			}
		})
	}
}

func TestRetainedPauseSurvivesReplacementPairAndProtectsInventory(t *testing.T) {
	db := newTestDB(t)
	f := newControlFixture(t, db, "Calendar")
	if _, err := NewUserRepo(db).Create(domain.User{Username: "owner", Role: domain.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	previous := f.grant
	marker := f.now.Unix()
	if _, err := f.poll(ctrl.Poll{Observed: &ctrl.Observation{Paused: true, PausedSince: marker, TimeZone: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.change(ControlChange{Action: "revoke", AcknowledgeDetach: true}); err != nil {
		t.Fatal(err)
	}
	f.grant = 0
	if err := f.change(ControlChange{Action: "pair", Target: "replacement", TokenHash: f.hash}); err != nil {
		t.Fatal(err)
	}
	f.grant = f.snapshot().PairingID
	if _, err := f.poll(ctrl.Poll{Observed: &ctrl.Observation{Enabled: true, TimeZone: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatal(err)
	}
	if err = Import(db, snap); err == nil {
		t.Fatal("replacement discarded detached evidence")
	}
	if err = NewAutomationRepo(db).Delete(f.id); err == nil {
		t.Fatal("deletion discarded detached evidence")
	}
	s := f.snapshot()
	if s.Automation.RetainedPause.PairingID != previous || s.Automation.RetainedPause.Since != marker || s.PairingID != f.grant || s.Automation.PausedSince != 0 {
		t.Fatalf("unexpected live and retained state: %+v", s)
	}
	ids, err := AutomationPauseIDs(t.Context(), db)
	if err != nil || ids[f.id] {
		t.Fatal("detached pause suppressed current monitoring", err)
	}
	// A failure to record the administrator's decision must also undo the clear.
	if _, err := db.Exec(`CREATE TRIGGER refuse_clear_history BEFORE INSERT ON changelog BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	clear := func() error {
		return WithTx(db, func(tx *sql.Tx) error {
			return ChangeControlTx(t.Context(), tx, ControlChange{Actor: "owner", Action: "clear_pause", AutomationID: f.id, PairingID: previous}, f.now)
		})
	}
	if err := clear(); err == nil || f.snapshot().Automation.RetainedPause.PairingID != previous {
		t.Fatal("audit failure did not roll back clear", err)
	}
	if _, err := db.Exec("DROP TRIGGER refuse_clear_history"); err != nil {
		t.Fatal(err)
	}
	if err := clear(); err != nil {
		t.Fatal(err)
	}
	if s := f.snapshot(); s.PairingID != f.grant || s.Automation.RetainedPause.PairingID != 0 {
		t.Fatalf("clear changed the live grant: %+v", s)
	}
	if err := Import(db, snap); err != nil {
		t.Fatal("cleared inventory cannot be replaced", err)
	}
}
