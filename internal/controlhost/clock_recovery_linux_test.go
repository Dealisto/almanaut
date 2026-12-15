package controlhost

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	if f.h.clock.HighWater <= correct.Unix() {
		t.Fatal("automatic rollback must retain the high-water mark")
	}
	if err := f.h.recoverClock(); err != nil {
		t.Fatal(err)
	}
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.h.clock.HighWater != correct.Unix() || len(f.units.applied) != 0 {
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

func TestCorruptCheckpointOfflineRecovery(t *testing.T) {
	f := setupFixture(t)
	req := f.request(1)
	f.serve(t, func(ctrl.Poll, string) (int, ctrl.Reply, error) { return 200, ctrl.Reply{}, nil })
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.h.stateDir, "clock")
	if err := os.WriteFile(path, []byte(strings.Repeat("?", 512)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.h.pass(t.Context()); err == nil {
		t.Fatal("poll accepted corrupt checkpoint")
	}
	if err := f.h.recoverClock(); err != nil {
		t.Fatal(err)
	}
	f.serve(t, func(p ctrl.Poll, _ string) (int, ctrl.Reply, error) {
		if p.Epoch == "" {
			t.Fatal("missing recovery epoch")
		}
		if p.Receipt != nil {
			return 200, ctrl.Reply{}, nil
		}
		return 200, ctrl.Reply{Request: &req}, nil
	})
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.units.applied) != 0 || f.state(t).lookup(req.ID).Code != "denied" {
		t.Fatal("pre-recovery request survived")
	}
}

func TestOfflineClockRecoveryRequiresPrivateExistingCheckpoint(t *testing.T) {
	for _, kind := range []string{"missing", "readable by others", "additional hard link", "symbolic link"} {
		t.Run(kind, func(t *testing.T) {
			f := setupFixture(t)
			f.serve(t, func(ctrl.Poll, string) (int, ctrl.Reply, error) { return http.StatusOK, ctrl.Reply{}, nil })
			if err := f.h.pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.h.stateDir, "clock")
			backup := path + ".saved"
			var err error
			switch kind {
			case "missing":
				err = os.Remove(path)
			case "readable by others":
				err = os.Chmod(path, 0644)
			case "additional hard link":
				err = os.Link(path, backup)
			case "symbolic link":
				if err = os.Rename(path, backup); err == nil {
					err = os.Symlink(backup, path)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := f.h.recoverClock(); err == nil {
				t.Fatal("recovered from untrusted file")
			}
		})
	}
}
