package store

import (
	"strings"
	"testing"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func TestControlDeliveryRequiresOriginalAdministrator(t *testing.T) {
	for _, change := range []string{"demote", "delete", "replace"} {
		t.Run(change, func(t *testing.T) {
			db := newTestDB(t)
			seed := "INSERT OR IGNORE INTO users(username,password_hash,role,created_at,updated_at) VALUES('owner','fixture','admin','','')"
			if _, err := db.Exec(seed); err != nil {
				t.Fatal(err)
			}
			f := newControlFixture(t, db, "Synthetic timer")
			request := ControlChange{Action: "pause", RequestID: strings.Repeat("e", 32)}
			if err := f.change(request); err != nil {
				t.Fatal(err)
			}
			changeSQL := "DELETE FROM users WHERE username='owner'"
			if change == "demote" {
				changeSQL = "UPDATE users SET role='viewer' WHERE username='owner'"
			}
			if _, err := db.Exec(changeSQL); err != nil {
				t.Fatal(err)
			}
			if change == "replace" {
				if _, err := db.Exec(seed); err != nil {
					t.Fatal(err)
				}
			}
			reply, err := f.poll(ctrl.Poll{})
			if err != nil || reply.Request != nil {
				t.Fatalf("queue did not cancel work after the account changed: canceled=%v err=%v", reply.Request == nil, err)
			}
		})
	}
}

func TestDemotedAdministratorCannotCauseRedelivery(t *testing.T) {
	db := newTestDB(t)
	_, err := db.Exec("INSERT OR IGNORE INTO users(username,password_hash,role,created_at,updated_at) VALUES('owner','fixture','admin','','')")
	if err != nil {
		t.Fatal(err)
	}
	f := newControlFixture(t, db, "Dispatch history")
	id := strings.Repeat("5", 32)
	if err := f.change(ControlChange{Action: "resume", RequestID: id}); err != nil {
		t.Fatal(err)
	}
	first, err := f.poll(ctrl.Poll{})
	if err != nil || first.Request == nil {
		t.Fatal("first delivery", err)
	}
	if _, err = db.Exec("UPDATE users SET role='viewer' WHERE username='owner'"); err != nil {
		t.Fatal(err)
	}
	second, err := f.poll(ctrl.Poll{})
	if err != nil || second.Request != nil {
		t.Fatal("dispatched work sent again after demotion", err)
	}
	var state string
	if err := db.QueryRow("SELECT state FROM automation_control_requests WHERE id=?", id).Scan(&state); err != nil || state != "authorization_lost_after_delivery" {
		t.Fatalf("expected an unresolved disposition, got %q, error %v", state, err)
	}
	_, err = f.poll(ctrl.Poll{Receipt: &ctrl.Receipt{ID: id, Code: "applied"}, Observed: &ctrl.Observation{TimeZone: "UTC"}})
	if err != nil {
		t.Fatal("valid receipt after authority changed", err)
	}
	if err := db.QueryRow("SELECT state FROM automation_control_requests WHERE id=?", id).Scan(&state); err != nil || state != "applied" {
		t.Fatalf("final receipt %q, %v", state, err)
	}
	history, err := NewChangelogRepo(db).ListForEntity("automation", f.id)
	if err != nil || len(history) < 4 || history[0].Actor != "owner" {
		t.Fatal("missing original attribution", err)
	}
}
