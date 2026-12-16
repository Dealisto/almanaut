package web

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

type automationSummary struct {
	Job                                                             domain.Automation
	State, LastRun, Result, PausedBy, Documented, HostSchedule      string
	PausedSince, NextAt, ObservedAt                                 int64
	ControlAvailable, Paired, Awaiting, ScheduleDrift, EnabledDrift bool
	RecoveryAvailable                                               bool
}

func loadAutomationSummary(ctx context.Context, db *sql.DB, id int64, control bool) (*automationSummary, error) {
	s, latest, err := store.AutomationDetailSnapshot(ctx, db, id, control)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	state, _ := domain.AutomationRunHealth(s.Automation, latest, now)
	view := &automationSummary{Job: s.Automation, State: state, Documented: s.Automation.Schedule,
		ControlAvailable: control && (s.Automation.SchedulerKind == "systemd" || s.Automation.RetainedPause.PairingID != 0), Paired: s.PairingID != 0,
		Awaiting: s.NeedsObservation, ObservedAt: s.ObservedAt}
	if !control && effectiveIsAdmin(ctx) {
		_, _, err := store.NewAutomationRepo(db).RecoveryPairings(id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		view.RecoveryAvailable = err == nil
	}
	if latest != nil {
		view.LastRun = latest.StartedAt
		if view.LastRun == "" {
			view.LastRun = latest.CompletedAt
		}
		view.Result = latest.Status
	}
	if o := s.Observed; o != nil && !s.NeedsObservation {
		if o.Paused {
			view.PausedSince, view.PausedBy = o.PausedSince, s.PausedBy
			if state != "failed" {
				view.State = "paused"
			}
		} else if o.NextAt > now.Unix() {
			view.NextAt = o.NextAt
		}
		view.ScheduleDrift, view.EnabledDrift = s.ScheduleDiffers(), s.EnablementDiffers()
		if o.Schedule != nil {
			view.HostSchedule = o.Schedule.String()
		}
	}
	return view, nil
}
