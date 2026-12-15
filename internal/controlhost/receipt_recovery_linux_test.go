package controlhost

import (
	"net/http"
	"testing"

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
