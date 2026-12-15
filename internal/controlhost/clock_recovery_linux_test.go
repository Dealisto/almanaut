package controlhost

import (
	"net/http"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func TestClockRecoveryAfterCorrectingHostTime(t *testing.T) {
	f := setupFixture(t)
	f.serve(t, func(ctrl.Poll, string) (int, ctrl.Reply, error) { return http.StatusOK, ctrl.Reply{}, nil })
	correct := f.clock
	f.clock = correct.Add(365 * 24 * time.Hour)
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.clock = correct
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.h.clockFloor <= correct.Unix() {
		t.Fatal("automatic rollback must retain the high-water mark")
	}
	recovery, ok := any(f.h).(interface{ recoverClock() error })
	if !ok {
		t.Fatal("offline clock recovery unavailable after correcting host time")
	}
	if err := recovery.recoverClock(); err != nil {
		t.Fatal(err)
	}
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.h.clockFloor != correct.Unix() || len(f.units.applied) != 0 {
		t.Fatal("recovery did not establish the corrected clock without a host action")
	}
}
