package controlhost

import (
	"net/http"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func TestUnknownReceiptAllowsObservationsToResume(t *testing.T) {
	f := setupFixture(t)
	r := f.request(1)
	if err := f.consume(t, r); err != nil {
		t.Fatal(err)
	}
	polls := 0
	f.serve(t, func(p ctrl.Poll, _ string) (int, ctrl.Reply, error) {
		polls++
		if p.Receipt != nil {
			if p.Receipt.ID != r.ID {
				t.Fatal("unexpected receipt identity")
			}
			return http.StatusConflict, ctrl.Reply{}, nil
		}
		return http.StatusOK, ctrl.Reply{}, nil
	})
	_ = f.h.cycle(t.Context(), "archive")
	if err := f.h.cycle(t.Context(), "archive"); err != nil {
		t.Fatalf("next observation remains blocked after a receipt conflict: %v", err)
	}
	prior := f.state(t).lookup(r.ID)
	if polls != 2 || prior == nil || prior.Code != "applied" || len(f.units.applied) != 1 {
		t.Fatal("conflict handling lost the disposition or repeated the operation")
	}
}

func TestReceiptConflictKeepsUncertainHoldAcrossRestart(t *testing.T) {
	f := setupFixture(t)
	r := f.request(1)
	if err := f.consume(t, r); err != nil {
		t.Fatal(err)
	}
	l := f.state(t)
	l.lookup(r.ID).Code = "uncertain"
	l.Hold = true
	if err := l.save(f.h.path("archive")); err != nil {
		t.Fatal(err)
	}
	f.serve(t, func(p ctrl.Poll, _ string) (int, ctrl.Reply, error) {
		if p.Receipt == nil || p.Receipt.Code != "uncertain" {
			t.Fatal("missing uncertain receipt")
		}
		return http.StatusConflict, ctrl.Reply{}, nil
	})
	_ = f.h.cycle(t.Context(), "archive")
	l = f.state(t)
	if l.Pending != "" || !l.Hold || l.lookup(r.ID) == nil || l.lookup(r.ID).Code != "uncertain" {
		t.Fatal("conflict changed the held disposition")
	}
	if err := f.consume(t, r); err != nil {
		t.Fatal(err)
	}
	if f.state(t).Pending != "" || len(f.units.applied) != 1 {
		t.Fatal("a quarantined receipt was queued again")
	}
	f.clock = f.clock.Add(time.Hour)
	next := f.request(2)
	if err := f.consume(t, next); err != nil {
		t.Fatal(err)
	}
	if f.state(t).lookup(next.ID).Code != "denied" || len(f.units.applied) != 1 {
		t.Fatal("conflict released the local uncertainty hold")
	}
}
