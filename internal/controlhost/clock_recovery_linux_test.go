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

func TestClockRecoveryFencesUnseenAndOldEnvelopes(t *testing.T) {
	f := setupFixture(t)
	// Keep a valid envelope from the corrected time that was never delivered.
	legacy := f.request(1)
	future := f.clock.Add(30 * 24 * time.Hour)
	f.serve(t, func(ctrl.Poll, string) (int, ctrl.Reply, error) { return 200, ctrl.Reply{}, nil })
	f.clock = future
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.clock = time.Unix(legacy.IssuedAt, 0)
	if err := f.h.recoverClock(); err != nil {
		t.Fatal(err)
	}
	var epoch string
	next := &legacy
	f.serve(t, func(p ctrl.Poll, _ string) (int, ctrl.Reply, error) {
		if p.Epoch == "" {
			t.Fatal("poll omitted recovered epoch")
		}
		epoch = p.Epoch
		if p.Receipt != nil || next == nil {
			return 200, ctrl.Reply{}, nil
		}
		return 200, ctrl.Reply{Request: next}, nil
	})
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.state(t).lookup(legacy.ID).Code != "denied" || len(f.units.applied) != 0 {
		t.Fatal("an unclaimed legacy envelope survived the recovery fence")
	}
	f.clock = f.clock.Add(2 * time.Minute)
	genuine := f.request(2)
	genuine.ID = epoch + "." + genuine.ID
	next = &genuine
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.state(t).lookup(genuine.ID).Code != "applied" || len(f.units.applied) != 1 {
		t.Fatal("fresh post-recovery action did not run once")
	}
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.units.applied) != 1 {
		t.Fatal("duplicate executed after recovery")
	}
	// A second correction must reject unseen requests saved after the first.
	oldEpoch := f.request(3)
	previousEpoch := epoch
	oldEpoch.ID = epoch + "." + oldEpoch.ID
	next = nil
	f.clock = future
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.clock = time.Unix(oldEpoch.IssuedAt, 0)
	if err := f.h.recoverClock(); err != nil {
		t.Fatal(err)
	}
	next = &oldEpoch
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if epoch == previousEpoch || len(f.units.applied) != 1 || f.state(t).lookup(oldEpoch.ID).Code != "denied" {
		t.Fatal("repeated recovery retained the old epoch")
	}
}
