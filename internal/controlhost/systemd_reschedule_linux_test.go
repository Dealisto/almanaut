package controlhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func fixtureDeadlineClock() (time.Time, uint64, error) {
	return time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC), 24 * 60 * 60 * 1_000_000, nil
}

// Both clocks model the same manager instance. An inactive oneshot can still
// have a previous activation that affects an interval after a reload.
func scheduleHistory(t *testing.T, m *fakeTimerManager, now time.Time, age, serviceAge time.Duration) {
	t.Helper()
	_, ticks, _ := m.s.scheduleClock()
	mono := int64(ticks)
	m.put(m.job.Timer, "Unit", "InactiveExitTimestamp", "t", now.Add(-age).UnixMicro())
	m.put(m.job.Timer, "Unit", "InactiveExitTimestampMonotonic", "t", mono-age.Microseconds())
	var service int64
	if serviceAge > 0 {
		service = mono - serviceAge.Microseconds()
	}
	m.put(m.job.Service, "Unit", "InactiveExitTimestampMonotonic", "t", service)
	m.put(m.job.Timer, "Timer", "LastTriggerUSec", "t", 0)
	m.put(m.job.Timer, "Timer", "LastTriggerUSecMonotonic", "t", 0)
}

func timerStamp(t *testing.T, m *fakeTimerManager, stamp time.Time) {
	t.Helper()
	dir := filepath.Join(m.s.root, "var/lib/systemd/timers")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "stamp-"+m.job.Timer)
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func calendarAt(when time.Time, kind string) ctrl.Schedule {
	when = when.UTC()
	s := ctrl.Schedule{Kind: kind, Hour: when.Hour(), Minute: when.Minute()}
	if kind == "weekly" {
		s.Weekdays = []int{(int(when.Weekday())+6)%7 + 1}
	}
	return s
}

func TestSystemdResumeAfterTenDayPause(t *testing.T) {
	for _, kind := range []string{"daily", "weekly", "interval"} {
		for _, persistent := range []bool{false, true} {
			for _, reboot := range []bool{false, true} {
				for _, whilePaused := range []bool{false, true} {
					name := fmt.Sprintf("%s/persistent=%t/reboot=%t/rescheduleWhilePaused=%t", kind, persistent, reboot, whilePaused)
					t.Run(name, func(t *testing.T) {
						checkResumeAfterPause(t, kind, persistent, reboot, whilePaused)
					})
				}
			}
		}
	}
}

func checkResumeAfterPause(t *testing.T, kind string, persistent, reboot, whilePaused bool) {
	t.Helper()
	m := newTimerManager(t)
	m.job.Actions = []string{"reschedule", "pause", "resume"}
	now, ticks, _ := fixtureDeadlineClock()
	m.s.deadlineClock = func() (time.Time, uint64, error) { return now, ticks, nil }
	scheduleHistory(t, m, now, time.Minute, time.Minute)
	m.put(m.job.Timer, "Timer", "Persistent", "b", persistent)
	if persistent {
		timerStamp(t, m, now.Add(-time.Minute))
	}
	v := calendarAt(now.Add(3*time.Hour), kind)
	if kind == "interval" {
		v = ctrl.Schedule{Kind: kind, Minutes: 15}
	}
	if !whilePaused {
		m.apply(t, "reschedule", &v, "applied")
	}
	m.apply(t, "pause", nil, "applied")
	paused := m.observe(t)
	const pause = 10 * 24 * time.Hour
	now = now.Add(pause)
	ticks += uint64(pause.Microseconds())
	if reboot {
		ticks = uint64(time.Minute.Microseconds())
		m.put(m.job.Timer, "Unit", "InactiveExitTimestamp", "t", 0)
		m.put(m.job.Timer, "Unit", "InactiveExitTimestampMonotonic", "t", 0)
		m.put(m.job.Service, "Unit", "InactiveExitTimestampMonotonic", "t", 0)
		m.reload()
	}
	if whilePaused {
		m.apply(t, "reschedule", &v, "applied")
	}
	want := []string{"daemon-reload", "stop report.timer"}
	if whilePaused {
		want = []string{"stop report.timer", "daemon-reload"}
	}
	o := m.observe(t)
	if !slices.Equal(m.changes, want) || !o.Paused || o.PausedSince != paused.PausedSince || o.NextAt != 0 || o.Running || !sameSchedule(*o.Schedule, v) {
		t.Fatalf("before resume: %+v, commands %v", o, m.changes)
	}
	m.apply(t, "resume", nil, "applied")
	m.apply(t, "resume", nil, "applied")
	if o = m.observe(t); o.Paused || !o.Enabled || !sameSchedule(*o.Schedule, v) || !slices.Equal(m.changes, append(want, "start report.timer")) {
		t.Fatalf("after resume: %+v, commands %v", o, m.changes)
	}
}

func TestSystemdRescheduleProtectsFirstDeadline(t *testing.T) {
	for _, name := range []string{"persistent catch-up", "active calendar catch-up", "persistent stamp", "previous oneshot", "elapsed timer interval", "calendar min_minutes", "calendar cooldown", "interval cooldown", "interval remaining time"} {
		t.Run(name, func(t *testing.T) {
			m := newTimerManager(t)
			j := &m.job
			j.Actions = []string{"reschedule"}
			j.MinMinutes, j.CooldownSeconds = 2, 30
			now, _, _ := m.s.scheduleClock()
			scheduleHistory(t, m, now, 2*time.Hour, 0)
			v := calendarAt(now.Add(-30*time.Minute), "daily")
			switch name {
			case "persistent catch-up":
				m.put(j.Timer, "Timer", "LastTriggerUSec", "t", now.Add(-time.Hour).UnixMicro())
				timerStamp(t, m, now.Add(-time.Hour))
			case "active calendar catch-up":
				m.put(j.Timer, "Timer", "Persistent", "b", false)
			case "persistent stamp":
				timerStamp(t, m, now.Add(-26*time.Hour))
				v = calendarAt(now.Add(3*time.Hour), "daily")
			case "previous oneshot":
				scheduleHistory(t, m, now, time.Second, 10*time.Minute)
				v = ctrl.Schedule{Kind: "interval", Minutes: 5}
			case "elapsed timer interval":
				v = ctrl.Schedule{Kind: "interval", Minutes: 5}
			case "calendar min_minutes":
				j.MinMinutes = 15
				v = calendarAt(now.Add(5*time.Minute), "daily")
			case "calendar cooldown":
				j.CooldownSeconds = 600
				v = calendarAt(now.Add(5*time.Minute), "weekly")
			case "interval cooldown":
				scheduleHistory(t, m, now, time.Second, 0)
				j.CooldownSeconds = 600
				v = ctrl.Schedule{Kind: "interval", Minutes: 5}
			case "interval remaining time":
				scheduleHistory(t, m, now, 6*time.Minute, time.Second)
				j.MinMinutes = 5
				v = ctrl.Schedule{Kind: "interval", Minutes: 10}
			}
			original := m.observe(t)
			for i := 1; i <= 2; i++ {
				r := m.request("reschedule", &v)
				r.ID = fmt.Sprintf("%032x", i)
				if got := m.s.Apply(t.Context(), *j, r); got != "schedule_too_soon" {
					t.Fatalf("request %d returned %q, want schedule_too_soon", i, got)
				}
				if after := m.observe(t); after.Effective != original.Effective || after.Running || len(m.changes) != 0 {
					t.Fatalf("request %d: effective=%s, running=%v, changes=%v", i, after.Effective, after.Running, m.changes)
				}
				for _, path := range []string{m.unitPath(j.Timer + ".d/" + overrideName), filepath.Join(m.s.root, m.s.StateDir, originalName(*j))} {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("unexpected policy file at %s: %v", path, err)
					}
				}
			}
		})
	}
}

func TestSystemdIntervalFirstDeadline(t *testing.T) {
	const minute = time.Minute
	for _, tc := range []struct {
		name                          string
		timerAge, serviceAge, lastAge time.Duration
		minutes, cooldown             int
		want                          string
	}{
		{"fresh first interval at minimum", time.Second, 0, 0, 5, 30, "applied"},
		{"elapsed activation after trigger", time.Hour, minute, 6 * minute, 10, 30, "applied"},
		{"exact minimum after trigger", time.Hour, minute, 2 * minute, 5, 30, "applied"},
		{"trigger newer than service", time.Hour, 8 * minute, minute, 5, 30, "applied"},
		{"trigger without retained service history", time.Hour, 0, minute, 5, 30, "applied"},
		{"future activation before service minimum", 4 * minute, minute, 2 * minute, 5, 30, ctrl.ScheduleTooSoon},
		{"activation due now", 5 * minute, minute, 2 * minute, 5, 30, ctrl.ScheduleTooSoon},
		{"service deadline imminent", time.Hour, 5*minute - 5*time.Second, 6 * minute, 5, 1, ctrl.ScheduleTooSoon},
		{"service deadline inside cooldown", time.Hour, 4 * minute, 6 * minute, 5, 90, ctrl.ScheduleTooSoon},
		{"reload would consume cooldown", time.Hour, 4 * minute, 6 * minute, 5, 50, ctrl.ScheduleTooSoon},
		{"service deadline elapsed", time.Hour, 7 * minute, 6 * minute, 5, 30, ctrl.ScheduleTooSoon},
		{"no trigger to disable activation", time.Hour, minute, 0, 5, 30, ctrl.ScheduleTooSoon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTimerManager(t)
			m.job.Actions = []string{"reschedule"}
			m.job.MinMinutes, m.job.CooldownSeconds = 5, tc.cooldown
			now, mono, _ := m.s.scheduleClock()
			scheduleHistory(t, m, now, tc.timerAge, tc.serviceAge)
			if tc.lastAge > 0 {
				m.put(m.job.Timer, "Timer", "LastTriggerUSecMonotonic", "t", mono-uint64(tc.lastAge.Microseconds()))
			}
			v := ctrl.Schedule{Kind: "interval", Minutes: tc.minutes}
			before := m.observe(t)
			for range 2 {
				m.apply(t, "reschedule", &v, tc.want)
			}
			after := m.observe(t)
			if tc.want == "applied" {
				if !slices.Equal(m.changes, []string{"daemon-reload"}) || !sameSchedule(*after.Schedule, v) || after.Running {
					t.Fatalf("unexpected schedule or manager commands: %+v, %v", after, m.changes)
				}
			} else if len(m.changes) != 0 || after.Effective != before.Effective || after.Running {
				t.Fatalf("refused change reached manager: %+v, %v", after, m.changes)
			}
		})
	}
}

func TestSystemdRunNowOnlyWithElapsedTimer(t *testing.T) {
	m := newTimerManager(t)
	m.job.Actions, m.job.Forms = []string{"run_now"}, nil
	m.job.MinMinutes, m.job.MaxMinutes = 0, 0
	now, _, _ := m.s.scheduleClock()
	scheduleHistory(t, m, now, time.Hour, 30*time.Minute)
	m.apply(t, "reschedule", &ctrl.Schedule{Kind: "interval", Minutes: 5}, "denied")
	m.apply(t, "run_now", nil, "applied")
	if !slices.Equal(m.changes, []string{"--no-block start report.service"}) {
		t.Fatal(m.changes)
	}
}

func TestSystemdRescheduleFutureAndRepeated(t *testing.T) {
	m := newTimerManager(t)
	m.job.Actions = []string{"reschedule"}
	m.job.CooldownSeconds = 60
	now, _, _ := m.s.scheduleClock()
	scheduleHistory(t, m, now, time.Minute, time.Minute)
	timerStamp(t, m, now.Add(-time.Minute))
	for _, v := range []ctrl.Schedule{{Kind: "interval", Minutes: 15}, calendarAt(now.Add(3*time.Hour), "daily"), calendarAt(now.Add(4*time.Hour), "weekly")} {
		m.apply(t, "reschedule", &v, "applied")
		count := len(m.changes)
		if o := m.observe(t); !sameSchedule(v, *o.Schedule) || o.Running {
			t.Fatal(o)
		}
		m.apply(t, "reschedule", &v, "applied")
		if len(m.changes) != count {
			t.Fatalf("reloaded an already effective %s schedule: %v", v.Kind, m.changes)
		}
	}
}

func TestSystemdRefusedReschedulePreservesOverride(t *testing.T) {
	m := newTimerManager(t)
	m.job.Actions = []string{"reschedule"}
	m.job.MinMinutes, m.job.CooldownSeconds = 5, 120
	now, _, _ := m.s.scheduleClock()
	scheduleHistory(t, m, now, time.Minute, time.Minute)
	timerStamp(t, m, now.Add(-time.Minute))
	safe := ctrl.Schedule{Kind: "interval", Minutes: 30}
	m.apply(t, "reschedule", &safe, "applied")
	override := m.unitPath(m.job.Timer + ".d/" + overrideName)
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	original := filepath.Join(m.s.root, m.s.StateDir, originalName(m.job))
	before, baseline, changes := read(override), read(original), len(m.changes)
	tooClose := calendarAt(now.Add(3*time.Minute), "daily")
	for i := 1; i <= 2; i++ {
		r := m.request("reschedule", &tooClose)
		r.ID = fmt.Sprintf("%032x", i)
		if got := m.s.Apply(t.Context(), m.job, r); got != "schedule_too_soon" {
			t.Fatalf("request %d returned %s", i, got)
		}
		if read(override) != before || read(original) != baseline || len(m.changes) != changes || !sameSchedule(*m.observe(t).Schedule, safe) {
			t.Fatalf("request %d changed the effective timer", i)
		}
	}
}

func TestSystemdRechecksDeadlineAtPublicationAndReload(t *testing.T) {
	for _, phase := range []string{"baseline fsync", "new override fsync", "replaced override fsync", "interval override fsync", "resume marker fsync"} {
		t.Run(phase, func(t *testing.T) {
			m := newTimerManager(t)
			now, mono, _ := m.s.scheduleClock()
			scheduleHistory(t, m, now, time.Minute, time.Minute)
			timerStamp(t, m, now.Add(-time.Minute))
			j := m.job
			baseline := filepath.Join(m.s.root, m.s.StateDir, originalName(j))
			marker := filepath.Join(m.s.root, m.s.StateDir, markerName(j))
			override := m.unitPath(j.Timer + ".d/" + overrideName)
			v := calendarAt(now.Add(time.Hour), "daily")
			action := "reschedule"
			if phase == "interval override fsync" {
				v = ctrl.Schedule{Kind: "interval", Minutes: 15}
			}
			if phase == "replaced override fsync" {
				m.apply(t, "reschedule", &ctrl.Schedule{Kind: "interval", Minutes: 15}, "applied")
			}
			if phase == "resume marker fsync" {
				m.apply(t, "reschedule", &v, "applied")
				m.apply(t, "pause", nil, "applied")
				action = "resume"
			}

			type savedFile struct {
				data string
				info os.FileInfo
			}
			saved := make(map[string]savedFile)
			for _, path := range []string{override, baseline, marker} {
				fi, err := os.Stat(path)
				if errors.Is(err, os.ErrNotExist) {
					saved[path] = savedFile{}
					continue
				}
				b, readErr := os.ReadFile(path)
				if err != nil || readErr != nil {
					t.Fatal(err, readErr)
				}
				saved[path] = savedFile{string(b), fi}
			}
			count := len(m.changes)
			delayed := false
			m.s.deadlineClock = func() (time.Time, uint64, error) {
				switch phase {
				case "baseline fsync":
					_, err := os.Stat(baseline)
					delayed = err == nil
				default:
					b, _ := os.ReadFile(override)
					want, _ := overrideBytes(v)
					delayed = string(b) == string(want)
				}
				if delayed {
					if phase == "interval override fsync" {
						return now.Add(time.Hour), mono + uint64(time.Hour.Microseconds()), nil
					}
					// Suspend advances realtime without advancing CLOCK_MONOTONIC.
					return now.Add(2 * time.Hour), mono, nil
				}
				return now, mono, nil
			}
			if action == "resume" {
				m.s.command = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
					if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
						delayed = true
						m.put(j.Service, "Unit", "Job", "(uo)", []any{12, "/org/freedesktop/systemd1/job/12"})
					}
					return m.run(ctx, bin, args...)
				}
				m.apply(t, action, nil, "busy")
			} else {
				m.apply(t, action, &v, "schedule_too_soon")
			}
			if !delayed || len(m.changes) != count {
				t.Fatalf("delay=%v, manager commands=%v", delayed, m.changes)
			}
			for path, before := range saved {
				fi, err := os.Stat(path)
				if before.info == nil {
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("unexpected file at %s", path)
					}
					continue
				}
				b, readErr := os.ReadFile(path)
				if err != nil || readErr != nil || !os.SameFile(before.info, fi) || string(b) != before.data {
					t.Fatalf("original file was not restored at %s", path)
				}
			}
		})
	}
}

func TestSystemdScheduleRefusalReceiptAndCooldown(t *testing.T) {
	m := newTimerManager(t)
	f := setupFixture(t)
	f.clock = time.Now()
	m.job.Actions = []string{"reschedule"}
	m.job.CooldownSeconds = 30
	m.job.TokenFile = f.config.Jobs[0].TokenFile
	f.config.Jobs = []Job{m.job}
	f.writeConfig(t)
	f.h.backend = m.s
	now, _, _ := m.s.scheduleClock()
	scheduleHistory(t, m, now, 10*time.Minute, 10*time.Minute)
	p, err := f.h.pairing(m.job.Target)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, minutes int
		want        string
	}{
		{1, 5, "schedule_too_soon"}, {1, 5, "schedule_too_soon"},
		{2, 5, "schedule_too_soon"}, {3, 30, "applied"}, {4, 40, "busy"},
	} {
		r := m.request("reschedule", &ctrl.Schedule{Kind: "interval", Minutes: tc.minutes})
		r.IssuedAt, r.ExpiresAt = f.clock.Unix(), f.clock.Unix()+120
		r.ID = fmt.Sprintf("%032x", tc.id)
		path := f.h.path(m.job.Target)
		l, err := f.h.files.ledger(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.h.consume(t.Context(), p, l, r); err != nil {
			t.Fatal(err)
		}
		l, err = f.h.files.ledger(path)
		if err != nil || l.Hold || l.Pending != r.ID || l.lookup(r.ID).Code != tc.want {
			t.Fatalf("expected a durable %s receipt, ledger=%+v err=%v", tc.want, l, err)
		}
	}
	if len(m.changes) != 1 || m.changes[0] != "daemon-reload" || m.observe(t).Running {
		t.Fatal(m.changes)
	}
}
