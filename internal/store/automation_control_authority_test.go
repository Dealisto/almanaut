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
