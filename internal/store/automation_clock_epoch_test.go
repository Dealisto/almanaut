package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func TestRecoveryEpochIsFrozenAtQueueTime(t *testing.T) {
	f := newControlFixture(t, newTestDB(t), "Clock recovery")
	epoch := strings.Repeat("3", 32)
	var recovered ctrl.Poll
	if err := ctrl.Decode([]byte(`{"epoch":"`+epoch+`"}`), &recovered); err != nil {
		t.Fatal("could not announce a clock recovery", err)
	}
	request := ControlChange{Action: "pause", RequestID: strings.Repeat("a", 32)}
	if err := f.change(request); err != nil {
		t.Fatal(err)
	}
	previous, err := f.poll(recovered)
	if err != nil || previous.Request == nil {
		t.Fatal("previous request", err)
	}
	if previous.Request.ID != request.RequestID {
		t.Fatal("a pending request acquired the new epoch")
	}
	f.now = f.now.Add(3 * time.Minute)
	if _, err := f.poll(recovered); err != nil {
		t.Fatal(err)
	}
	request.RequestID = strings.Repeat("b", 32)
	if err := f.change(request); err != nil {
		t.Fatal(err)
	}
	fresh, err := f.poll(recovered)
	if err != nil || fresh.Request == nil || fresh.Request.ID != epoch+"."+request.RequestID {
		t.Fatal("fresh request did not acquire the observed epoch", err)
	}
	if _, err := f.poll(ctrl.Poll{Epoch: epoch, Receipt: &ctrl.Receipt{ID: fresh.Request.ID, Code: "applied"}}); err != nil {
		t.Fatal("qualified receipt", err)
	}
	if _, err := f.poll(ctrl.Poll{Epoch: epoch, Receipt: &ctrl.Receipt{ID: request.RequestID, Code: "applied"}}); !errors.Is(err, ErrControlConflict) {
		t.Fatal("unqualified receipt crossed an epoch", err)
	}
}
