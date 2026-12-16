package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestRetentionKeepsGoodHistoryAfterDamagedSnapshotOrClockReversal(t *testing.T) {
	for _, newest := range []string{"corrupt", "future"} {
		t.Run(newest, func(t *testing.T) {
			db, source := oldDatabase(t)
			m, err := New(db, source, t.TempDir(), 2, "test")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := m.Run(t.Context()); err != nil {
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
			if err := m.Run(t.Context()); err != nil {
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
		if err := m.Run(t.Context()); err != nil {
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
		if err := m.Run(t.Context()); err != nil {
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
				if err := m.Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(5 * time.Hour)
				if err := m.Run(t.Context()); err != nil {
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
