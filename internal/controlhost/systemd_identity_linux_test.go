package controlhost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func replaceFragment(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".restored", b, info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".restored", path); err != nil {
		t.Fatal(err)
	}
}

// A normal backup restore recreates the directories and fragments.
func restoreTimerBackup(t *testing.T, m *fakeTimerManager) {
	t.Helper()
	for _, dir := range []string{filepath.Join(m.s.root, m.s.StateDir), m.unitPath(m.job.Timer + ".d")} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dir, dir+".backup"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir + ".backup")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			b, err := os.ReadFile(filepath.Join(dir+".backup", entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, entry.Name()), b, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	replaceFragment(t, m.unitPath(m.job.Timer))
	replaceFragment(t, m.unitPath(m.job.Service))
}

// This is the exact on-disk format written before persistent mapping metadata.
// The old device and inode numbers describe the filesystem the copy came from.
func writeLegacyOriginal(t *testing.T, m *fakeTimerManager) {
	t.Helper()
	digest := func(name string) string {
		b, err := os.ReadFile(m.unitPath(name))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256(b))
	}
	v := fmt.Sprintf(`{"Mapping":{"Target":"report","Timer":"report.timer","Service":"report.service","TimerFile":{"Device":111,"Inode":21,"Digest":"%s"},"ServiceFile":{"Device":111,"Inode":25,"Digest":"%s"},"OverrideDir":{"Device":111,"Inode":32,"Digest":""},"StateDir":{"Device":112,"Inode":35,"Digest":""}},"Enabled":true,"Active":true,"Schedule":{"hour":3,"kind":"daily","minute":0}}`, digest(m.job.Timer), digest(m.job.Service))
	path := filepath.Join(m.s.root, m.s.StateDir, originalName(m.job))
	if err := os.WriteFile(path, []byte(v), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSystemdRestoredPauseIdentity(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		for _, action := range []string{"resume", "restore"} {
			t.Run(fmt.Sprintf("legacy=%t/%s", legacy, action), func(t *testing.T) {
				m := newTimerManager(t)
				m.apply(t, "pause", nil, "applied")
				paused := m.observe(t)
				if legacy {
					writeLegacyOriginal(t, m)
				}
				restoreTimerBackup(t, m)
				if o := m.observe(t); !o.Paused || o.PausedSince != paused.PausedSince || !o.Enabled {
					t.Fatal(o)
				}
				if action == "resume" {
					m.apply(t, "resume", nil, "applied")
				} else if err := m.s.Restore(t.Context(), m.job); err != nil {
					t.Fatal(err)
				}
				if o := m.observe(t); o.Paused || o.NextAt == 0 || !o.Enabled || o.Schedule.Hour != 3 {
					t.Fatal(o)
				}
				path := filepath.Join(m.s.root, m.s.StateDir, originalName(m.job))
				b, err := os.ReadFile(path)
				if action == "restore" {
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("restore did not release baseline: %v", err)
					}
				} else if err != nil || bytes.Contains(b, []byte(`"Inode"`)) || bytes.Contains(b, []byte(`"Device"`)) {
					t.Fatalf("expected portable baseline after %s: %s (%v)", action, b, err)
				}
			})
		}
	}
}

func TestSystemdPersistentMappingChanges(t *testing.T) {
	for _, name := range []string{"timer mode", "service mode", "directory mode", "edited service", "edited legacy service"} {
		t.Run(name, func(t *testing.T) {
			m := newTimerManager(t)
			m.apply(t, "pause", nil, "applied")
			changes := len(m.changes)
			var err error
			switch name {
			case "timer mode":
				err = os.Chmod(m.unitPath(m.job.Timer), 0600)
			case "service mode":
				err = os.Chmod(m.unitPath(m.job.Service), 0600)
			case "directory mode":
				err = os.Chmod(m.unitPath(m.job.Timer+".d"), 0750)
			default:
				if name == "edited legacy service" {
					writeLegacyOriginal(t, m)
				}
				err = os.WriteFile(m.unitPath(m.job.Service), []byte("[Service]\nType=oneshot\nExecStart=/usr/bin/true\n"), 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			m.apply(t, "resume", nil, "denied")
			if err := m.s.Restore(t.Context(), m.job); err == nil || len(m.changes) != changes {
				t.Fatalf("changed mapping: restore=%v, manager changes=%v", err, m.changes)
			}
		})
	}
}

func TestSystemdPinsIdentityDuringOperation(t *testing.T) {
	for _, action := range []string{"resume", "restore"} {
		t.Run(action, func(t *testing.T) {
			m := newTimerManager(t)
			m.apply(t, "pause", nil, "applied")
			changes := len(m.changes)
			replaced := false
			m.s.command = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
				if !replaced && bin == "/usr/bin/busctl" {
					replaceFragment(t, m.unitPath(m.job.Service))
					replaced = true
				}
				return m.run(ctx, bin, args...)
			}
			if action == "resume" {
				m.apply(t, "resume", nil, "denied")
			} else if err := m.s.Restore(t.Context(), m.job); err == nil {
				t.Fatal("restored across an in-flight fragment replacement")
			}
			if !replaced || len(m.changes) != changes || !m.observe(t).Paused {
				t.Fatalf("replacement=%v, changes=%v", replaced, m.changes)
			}
		})
	}
}

func TestSystemdPortableBaselineContents(t *testing.T) {
	m := newTimerManager(t)
	m.apply(t, "pause", nil, "applied")
	path := filepath.Join(m.s.root, m.s.StateDir, originalName(m.job))
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := canonicalJSON[timerOriginal](b)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		path string
		id   fileIdentity
		file bool
	}{
		{unitDirectory + "/" + m.job.Timer, v.Mapping.TimerFile, true},
		{unitDirectory + "/" + m.job.Service, v.Mapping.ServiceFile, true},
		{unitDirectory + "/" + m.job.Timer + ".d", v.Mapping.OverrideDir, false},
		{m.s.StateDir, v.Mapping.StateDir, false},
	} {
		name := filepath.Join(m.s.root, entry.path)
		fi, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if entry.id.Path != entry.path || entry.id.UID != st.Uid || entry.id.GID != st.Gid || entry.id.Mode != uint32(fi.Mode().Perm()) {
			t.Fatalf("unexpected metadata for %s: %+v", name, entry.id)
		}
		if entry.file {
			b, err := os.ReadFile(name)
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != entry.id.Digest {
				t.Fatalf("fragment digest for %s: %v", name, err)
			}
		}
	}
}
