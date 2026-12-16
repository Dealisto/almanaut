package controlhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

type fakeUnits struct {
	observation    ctrl.Observation
	observationErr error
	applied        []ctrl.Request
	restored       int
	onApply        func()
}

func (f *fakeUnits) Observe(context.Context, Job) (ctrl.Observation, error) {
	return f.observation, f.observationErr
}
func (f *fakeUnits) Apply(_ context.Context, _ Job, r ctrl.Request) string {
	f.applied = append(f.applied, r)
	if f.onApply != nil {
		f.onApply()
	}
	f.observation.Effective = "updated timer"
	return "applied"
}
func (f *fakeUnits) Restore(context.Context, Job) error { f.restored++; return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fixture struct {
	h      *helper
	units  *fakeUnits
	config Config
	clock  time.Time
}

func setupFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	trust := fileTrust{root: dir, uid: uint32(os.Getuid())}
	state := filepath.Join(dir, "state")
	lock, err := trust.lockState(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	j := sampleJob()
	j.TokenFile = filepath.Join(dir, "grant.token")
	f := &fixture{config: Config{ServerURL: "https://inventory.example", Jobs: []Job{j}}, clock: time.Unix(2000000, 0),
		units: &fakeUnits{observation: ctrl.Observation{TimeZone: "UTC", Effective: "original timer"}}}
	f.h = &helper{files: trust, stateDir: state, configPath: filepath.Join(dir, "config.json"), backend: f.units,
		now: func() time.Time { return f.clock }}
	f.writeConfig(t)
	writePrivate(t, j.TokenFile, []byte("almctl_fixture\n"))
	return f
}

func writePrivate(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) writeConfig(t *testing.T) {
	t.Helper()
	b, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	writePrivate(t, f.h.configPath, b)
}

func (f *fixture) request(n int) ctrl.Request {
	return ctrl.Request{ID: fmt.Sprintf("%032x", n), Target: "archive", Action: "run_now", IssuedAt: f.clock.Unix(), ExpiresAt: f.clock.Add(time.Minute).Unix()}
}

func (f *fixture) state(t *testing.T) *ledger {
	t.Helper()
	l, err := f.h.files.ledger(f.h.path("archive"))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (f *fixture) consume(t *testing.T, r ctrl.Request) error {
	t.Helper()
	p, err := f.h.pairing("archive")
	if err != nil {
		t.Fatal(err)
	}
	return f.h.consume(t.Context(), p, f.state(t), r)
}

func (f *fixture) serve(t *testing.T, fn func(ctrl.Poll, string) (int, ctrl.Reply, error)) {
	t.Helper()
	f.h.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var p ctrl.Poll
		if err := ctrl.Decode(data, &p); err != nil {
			return nil, err
		}
		if p.Observed == nil || p.Observed.TimeZone != "UTC" {
			return nil, errors.New("missing expected observation")
		}
		status, reply, err := fn(p, r.Header.Get("Authorization"))
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(reply)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(b))), Header: make(http.Header)}, nil
	})}
}

func TestLostAcknowledgmentRedeliveryAndRevocation(t *testing.T) {
	f := setupFixture(t)
	r := f.request(1)
	polls := 0
	f.serve(t, func(p ctrl.Poll, token string) (int, ctrl.Reply, error) {
		polls++
		if polls <= 5 && token != "Bearer almctl_fixture" {
			t.Errorf("unexpected credential")
		}
		if polls >= 2 && polls <= 5 {
			if p.Receipt == nil || p.Receipt.ID != r.ID || p.Receipt.Code != "applied" || p.Observed.Effective != "updated timer" {
				t.Errorf("poll %d missing confirmed result or fresh observation: %+v", polls, p)
			}
		}
		switch polls {
		case 1:
			if p.Receipt != nil {
				t.Error("unexpected initial receipt")
			}
			return 200, ctrl.Reply{Request: &r}, nil
		case 2:
			return 0, ctrl.Reply{}, io.ErrUnexpectedEOF
		case 3:
			return 200, ctrl.Reply{Request: &r}, nil
		case 4, 5:
			return http.StatusUnauthorized, ctrl.Reply{}, nil
		default:
			if p.Receipt != nil || token != "Bearer almctl_replacement" {
				t.Error("receipt or credential crossed grant rotation")
			}
			return 200, ctrl.Reply{}, nil
		}
	})
	for i := 0; i < 3; i++ {
		if err := f.h.cycle(t.Context(), "archive"); err == nil {
			t.Errorf("cycle %d succeeded during failure", i)
		}
		if f.state(t).Pending != r.ID {
			t.Fatal("pending receipt lost")
		}
	}
	writePrivate(t, f.config.Jobs[0].TokenFile, []byte("almctl_replacement"))
	if err := f.h.cycle(t.Context(), "archive"); err != nil {
		t.Fatal(err)
	}
	if polls != 6 || len(f.units.applied) != 1 {
		t.Fatalf("polls=%d applied=%d", polls, len(f.units.applied))
	}
}

func TestClaimRecoveryAndOfflineRestoration(t *testing.T) {
	f := setupFixture(t)
	r := f.request(1)
	f.units.onApply = func() {
		l := f.state(t)
		if !l.Hold || l.lookup(r.ID).Code != "uncertain" || l.LastStart != f.clock.Unix() {
			t.Fatal("mutation preceded durable claim")
		}
		panic("simulated interruption")
	}
	func() {
		defer func() {
			if recover() != "simulated interruption" {
				t.Fatal("interruption missing")
			}
		}()
		_ = f.consume(t, r)
	}()
	f.units.onApply = nil
	if err := f.consume(t, r); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(24 * time.Hour)
	next := f.request(2)
	if err := f.consume(t, next); err != nil {
		t.Fatal(err)
	}
	if l := f.state(t); !l.Hold || l.lookup(next.ID).Code != "denied" || l.lookup(r.ID).Code != "uncertain" || len(f.units.applied) != 1 {
		t.Fatal("interrupted operation was retried or forgotten")
	}
	if err := os.Remove(f.config.Jobs[0].TokenFile); err != nil {
		t.Fatal(err)
	}
	if err := f.h.restore(t.Context(), "archive"); err != nil {
		t.Fatal(err)
	}
	if l := f.state(t); l.Hold || l.lookup(r.ID).Code != "uncertain" || f.units.restored != 1 {
		t.Fatal("offline reconciliation lost the uncertain disposition")
	}
}

func TestExecutionPolicyAndCooldownSurviveRestart(t *testing.T) {
	f := setupFixture(t)
	check := func(r ctrl.Request, want string) {
		t.Helper()
		if err := f.consume(t, r); err != nil {
			t.Fatal(err)
		}
		if got := f.state(t).lookup(r.ID).Code; got != want {
			t.Fatalf("%s: got %s want %s", r.ID, got, want)
		}
	}
	r := f.request(1)
	check(r, "applied")
	other := f.request(2)
	other.Action = "pause"
	check(other, "busy")
	f.clock = f.clock.Add(time.Minute)
	r = f.request(3)
	r.Target = "other"
	check(r, "denied")
	r = f.request(4)
	r.Action = "/usr/bin/id"
	check(r, "denied")
	r = f.request(5)
	r.ExpiresAt = f.clock.Unix()
	check(r, "expired")
	r = f.request(6)
	r.ExpiresAt += 1000
	check(r, "denied")
	f.units.observation.Running = true
	check(f.request(7), "busy")
	f.units.observation.Running = false
	f.units.observationErr = errors.New("unavailable")
	check(f.request(8), "failed")
	f.units.observationErr = nil
	r = f.request(9)
	check(r, "applied")
	r.Action = "pause"
	if err := f.consume(t, r); err == nil {
		t.Fatal("same ID with changed contents accepted")
	}
	if len(f.units.applied) != 2 {
		t.Fatal("unexpected mutation")
	}
}

func TestLocalRevocationDuringDelivery(t *testing.T) {
	for _, rotate := range []bool{false, true} {
		t.Run(fmt.Sprint("rotate=", rotate), func(t *testing.T) {
			f := setupFixture(t)
			r := f.request(1)
			f.serve(t, func(p ctrl.Poll, _ string) (int, ctrl.Reply, error) {
				if p.Receipt != nil {
					if p.Receipt.Code != "denied" {
						t.Error("expected denial")
					}
					return 200, ctrl.Reply{}, nil
				}
				if rotate {
					writePrivate(t, f.config.Jobs[0].TokenFile, []byte("almctl_rotated"))
				} else {
					f.config.Jobs[0].Actions = []string{"pause"}
					f.config.Jobs[0].Forms = nil
					f.config.Jobs[0].MinMinutes = 0
					f.config.Jobs[0].MaxMinutes = 0
					f.writeConfig(t)
				}
				return 200, ctrl.Reply{Request: &r}, nil
			})
			if err := f.h.cycle(t.Context(), "archive"); (err != nil) != rotate {
				t.Fatalf("cycle error=%v", err)
			}
			if len(f.units.applied) != 0 {
				t.Fatal("locally revoked operation applied")
			}
		})
	}
}

func TestIdleOfflineClockAndBoundedReplay(t *testing.T) {
	f := setupFixture(t)
	f.serve(t, func(ctrl.Poll, string) (int, ctrl.Reply, error) { return 0, ctrl.Reply{}, errors.New("offline") })
	if err := f.h.pass(t.Context()); err == nil {
		t.Fatal("offline poll accepted")
	}
	f.clock = f.clock.Add(-time.Hour)
	r := f.request(1)
	f.serve(t, func(p ctrl.Poll, _ string) (int, ctrl.Reply, error) {
		if p.Receipt != nil {
			return 200, ctrl.Reply{}, nil
		}
		return 200, ctrl.Reply{Request: &r}, nil
	})
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l := f.state(t); l.lookup(r.ID).Code != "denied" || len(f.units.applied) != 0 {
		t.Fatal("rollback reopened command window")
	}

	l := f.state(t)
	at := f.clock.Unix()
	for i := 2; i <= maxRecords; i++ {
		rec := l.Records[0]
		rec.ID = f.request(i).ID
		l.Records = append(l.Records, rec)
	}
	l.Records[0].Code = "uncertain"
	l.Pending = l.Records[1].ID
	if err := l.makeRoom(at); err == nil {
		t.Fatal("live replay evidence evicted")
	}
	future := at + int64(replayWindow/time.Second) + 1
	l.HighWater = future + 60
	if err := l.makeRoom(future); err == nil {
		t.Fatal("pruned during rollback")
	}
	if err := l.makeRoom(l.HighWater); err != nil {
		t.Fatal(err)
	}
	if len(l.Records) != maxRecords-1 || l.lookup(r.ID) == nil || l.lookup(l.Pending) == nil || l.lookup(f.request(3).ID) != nil {
		t.Fatal("unsafe eviction")
	}
}

func TestClaimWriteFailureStopsMutation(t *testing.T) {
	f := setupFixture(t)
	if err := os.Mkdir(f.h.path("archive")+".new", 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.consume(t, f.request(1)); err == nil {
		t.Fatal("claim should fail")
	}
	if len(f.units.applied) != 0 {
		t.Fatal("applied without durable record")
	}
}

func TestFullLedgerRefusesLiveIDsAndPreventsReplayAfterPruning(t *testing.T) {
	f := setupFixture(t)
	r := f.request(1)
	if err := f.consume(t, r); err != nil {
		t.Fatal(err)
	}
	l := f.state(t)
	l.Pending = ""
	for i := 2; i <= maxRecords; i++ {
		rec := l.Records[0]
		rec.ID = f.request(i).ID
		l.Records = append(l.Records, rec)
	}
	if err := l.save(f.h.path("archive")); err != nil {
		t.Fatal(err)
	}
	if err := f.consume(t, f.request(maxRecords+1)); err == nil {
		t.Fatal("full ledger accepted fresh work")
	}
	if len(f.units.applied) != 1 {
		t.Fatal("full ledger allowed mutation")
	}
	f.clock = f.clock.Add(replayWindow + time.Second)
	if err := f.consume(t, f.request(maxRecords+1)); err != nil {
		t.Fatal(err)
	}
	if l := f.state(t); len(l.Records) != maxRecords || l.lookup(r.ID) != nil {
		t.Fatal("expected bounded pruning")
	}
	f.clock = time.Unix(r.IssuedAt, 0)
	if err := f.consume(t, r); err == nil {
		t.Fatal("full ledger pruned during rollback")
	}
	if len(f.units.applied) != 2 {
		t.Fatal("evicted request replayed after rollback")
	}
}

func TestCopiedCredentialCannotSendAnotherTargetsObservation(t *testing.T) {
	f := setupFixture(t)
	other := sampleJob()
	other.Target, other.Timer, other.Service = "second", "second.timer", "second.service"
	other.TokenFile = filepath.Join(f.h.files.root, "other.token")
	f.config.Jobs = append(f.config.Jobs, other)
	f.writeConfig(t)
	writePrivate(t, other.TokenFile, []byte("almctl_fixture"))
	for _, target := range []string{"archive", "second"} {
		if _, err := f.h.pairing(target); err == nil {
			t.Fatal("copied grant accepted")
		}
	}
	writePrivate(t, other.TokenFile, []byte("almctl_different"))
	if _, err := f.h.pairing("second"); err != nil {
		t.Fatal(err)
	}
}
