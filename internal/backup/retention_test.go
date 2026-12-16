package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Dealisto/almanaut/internal/job"
)

func TestRetentionKeepsGoodHistoryAfterDamagedSnapshotOrClockReversal(t *testing.T) {
	for _, newest := range []string{"corrupt", "future"} {
		t.Run(newest, func(t *testing.T) {
			db, source := oldDatabase(t)
			m, err := New(db, source, t.TempDir(), 2, "test")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
				t.Fatal(err)
			}
			if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
				t.Fatal(err)
			}
			history, err := m.List(t.Context())
			if err != nil || len(history) != 2 {
				t.Fatalf("initial snapshots: %+v, %v", history, err)
			}
			recent := history[0]
			if newest == "corrupt" {
				damageSnapshot(t, m, recent)
			} else {
				recent.CreatedAt = time.Now().Add(24 * time.Hour)
				replaceManifest(t, m, recent)
			}
			if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := Verify(t.Context(), filepath.Join(m.directory, history[1].Directory, databaseName)); err != nil {
				t.Fatalf("%s snapshot displaced the last good historical backup: %v", newest, err)
			}
		})
	}
}

func TestRetentionWaitsForEnoughIntactSnapshots(t *testing.T) {
	db, source := oldDatabase(t)
	m, err := New(db, source, t.TempDir(), 2, "test")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	damaged, err := m.List(t.Context())
	if err != nil || len(damaged) != 2 {
		t.Fatalf("initial snapshots: %+v, %v", damaged, err)
	}
	for _, snapshot := range damaged {
		damageSnapshot(t, m, snapshot)
	}
	for _, want := range []int{3, 2} {
		if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
			t.Fatal(err)
		}
		list, err := m.List(t.Context())
		if err != nil || len(list) != want {
			t.Fatalf("cleanup left %d snapshots, want %d: %v", len(list), want, err)
		}
	}
}

func damageSnapshot(t *testing.T, m *Manager, snapshot Manifest) {
	t.Helper()
	// The manifest and file length still look like a completed run.
	path := filepath.Join(m.directory, snapshot.Directory, databaseName)
	if err := os.WriteFile(path, make([]byte, snapshot.Verification.Bytes), 0o600); err != nil {
		t.Fatal(err)
	}
}

func replaceManifest(t *testing.T, m *Manager, manifest Manifest) {
	t.Helper()
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.directory, manifest.Directory, manifestName), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBackupStartupDelayIgnoresInvalidSnapshots(t *testing.T) {
	for _, kind := range []string{"future", "damaged database", "missing manifest", "incomplete manifest"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db, source := oldDatabase(t)
				m, err := New(db, source, t.TempDir(), 3, "test")
				if err != nil {
					t.Fatal(err)
				}
				if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
					t.Fatal(err)
				}
				time.Sleep(5 * time.Hour)
				if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
					t.Fatal(err)
				}
				history, err := m.List(t.Context())
				if err != nil || len(history) != 2 {
					t.Fatalf("initial snapshots: %+v, %v", history, err)
				}
				recent := history[0]
				dir := filepath.Join(m.directory, recent.Directory)
				time.Sleep(time.Hour)
				switch kind {
				case "future":
					recent.CreatedAt = time.Now().Add(48 * time.Hour)
					replaceManifest(t, m, recent)
				case "damaged database":
					damageSnapshot(t, m, recent)
				case "missing manifest":
					if err := os.Remove(filepath.Join(dir, manifestName)); err != nil {
						t.Fatal(err)
					}
				case "incomplete manifest":
					recent.Verification.SchemaVersion = ""
					replaceManifest(t, m, recent)
				}

				// The only usable snapshot is six hours old.
				for _, tc := range []struct{ interval, remaining time.Duration }{
					{24 * time.Hour, 18 * time.Hour},
					{8 * time.Hour, 2 * time.Hour},
					{6 * time.Hour, 0},
					{2 * time.Hour, 0},
				} {
					delay, err := m.StartupDelay(t.Context(), tc.interval)
					if err != nil || delay != tc.remaining {
						t.Errorf("interval %s: startup delay = %s, %v; want %s", tc.interval, delay, err, tc.remaining)
					}
				}
			})
		})
	}
}

func TestScheduledRetentionBudget(t *testing.T) {
	const creationTimeout = 10 * time.Minute
	const retentionTimeout = 5 * time.Minute
	readErr := errors.New("snapshot read interrupted")
	for _, tc := range []struct {
		name                      string
		createDelay, historyDelay time.Duration
		parentTimeout             time.Duration
		cancelDuringHash          bool
		hashErr                   error
		wantErr                   string
		wantCount                 int
	}{
		{name: "slow verification succeeds", createDelay: 9 * time.Minute, historyDelay: 4 * time.Minute, wantCount: 2},
		{name: "retention exhausted", createDelay: 9 * time.Minute, historyDelay: 6 * time.Minute, wantErr: "retention timed out after 5m0s", wantCount: 3},
		{name: "shutdown during verification", historyDelay: time.Minute, cancelDuringHash: true, wantErr: context.Canceled.Error(), wantCount: 3},
		{name: "parent deadline during verification", parentTimeout: 11 * time.Minute, createDelay: 9 * time.Minute, historyDelay: 3 * time.Minute, wantErr: "retention failed: context deadline exceeded", wantCount: 3},
		{name: "indeterminate checksum", hashErr: readErr, wantErr: readErr.Error(), wantCount: 3},
		{name: "creation exhausted", createDelay: 11 * time.Minute, wantErr: context.DeadlineExceeded.Error(), wantCount: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db, source := oldDatabase(t)
				m, err := New(db, source, t.TempDir(), 2, "test")
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := m.run(t.Context(), time.Minute, time.Minute); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Minute)
				}
				before, err := m.List(t.Context())
				if err != nil || len(before) != 2 {
					t.Fatalf("initial snapshots: %+v, %v", before, err)
				}
				parent := t.Context()
				if tc.parentTimeout > 0 {
					var cancel context.CancelFunc
					parent, cancel = context.WithTimeout(parent, tc.parentTimeout)
					defer cancel()
				}
				ctx, stop := context.WithCancel(parent)
				defer stop()
				var historyBudget, creationBudget time.Duration
				m.hashFile = func(ctx context.Context, path string) (string, error) {
					deadline, _ := ctx.Deadline()
					dir := filepath.Base(filepath.Dir(path))
					switch dir {
					case before[1].Directory:
						return hashFile(ctx, path)
					case before[0].Directory:
						historyBudget = time.Until(deadline)
						time.Sleep(tc.historyDelay)
						if tc.cancelDuringHash {
							stop()
						}
						if tc.hashErr != nil {
							return "", tc.hashErr
						}
					default:
						creationBudget = time.Until(deadline)
						time.Sleep(tc.createDelay)
					}
					return hashFile(ctx, path)
				}

				var logs bytes.Buffer
				r := job.New(log.New(&logs, "", 0))
				def := m.Job(0, creationTimeout, retentionTimeout)
				run := def.Run
				done := make(chan struct{})
				def.Run = func(ctx context.Context) error {
					defer close(done)
					return run(ctx)
				}
				r.Register(def)
				go r.Start(ctx)
				<-done
				synctest.Wait()
				stop()
				synctest.Wait()

				status := r.Statuses()[0]
				if creationBudget != creationTimeout {
					t.Errorf("creation began with %s, want %s", creationBudget, creationTimeout)
				}
				wantHistoryBudget := retentionTimeout
				if tc.parentTimeout > 0 {
					wantHistoryBudget = min(retentionTimeout, tc.parentTimeout-tc.createDelay)
				}
				if tc.createDelay > creationTimeout {
					wantHistoryBudget = 0
				}
				if historyBudget != wantHistoryBudget {
					t.Errorf("history verification began with %s, want %s", historyBudget, wantHistoryBudget)
				}
				if tc.wantErr == "" {
					if status.LastErr != "" {
						t.Errorf("slow verification failed: %s", status.LastErr)
					}
				} else if !strings.Contains(status.LastErr, tc.wantErr) || !strings.Contains(logs.String(), tc.wantErr) {
					t.Errorf("want %q in runner status and log, got %q and %q", tc.wantErr, status.LastErr, logs.String())
				}
				after, err := m.List(t.Context())
				if err != nil || len(after) != tc.wantCount {
					t.Fatalf("got %d snapshots, want %d: %v", len(after), tc.wantCount, err)
				}
				var dirs []string
				for _, snap := range after {
					dirs = append(dirs, snap.Directory)
					digest, err := hashFile(t.Context(), filepath.Join(m.directory, snap.Directory, databaseName))
					if err != nil || digest != snap.SHA256 {
						t.Errorf("snapshot %s damaged: %v", snap.Directory, err)
					}
				}
				if !slices.Contains(dirs, before[0].Directory) || slices.Contains(dirs, before[1].Directory) != (tc.wantErr != "") {
					t.Errorf("unexpected retained history: %v (previous snapshots %s and %s)", dirs, before[0].Directory, before[1].Directory)
				}
			})
		})
	}
}
