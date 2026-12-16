package controlhost

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"golang.org/x/sys/unix"
)

// The manager preserves trigger history over daemon-reload. Evaluate the
// proposed schedule against that history before installing anything.
func (s Systemd) safeFirstDeadline(ctx context.Context, j Job, x inspectedTimer, v ctrl.Schedule) bool {
	spacing := max(time.Duration(j.MinMinutes)*time.Minute, time.Duration(j.CooldownSeconds)*time.Second)
	if v.Kind == "interval" {
		return s.safeIntervalDeadline(ctx, j, x.active, time.Duration(v.Minutes)*time.Minute, spacing)
	}

	window := spacing + managerTimeout
	var activated, last uint64
	var persistent bool
	if s.properties(ctx, j.Timer, "Unit", property{"InactiveExitTimestamp", "t", &activated}) != nil ||
		s.properties(ctx, j.Timer, "Timer", property{"LastTriggerUSec", "t", &last}, property{"Persistent", "b", &persistent}) != nil ||
		activated > math.MaxInt64 || last > math.MaxInt64 || persistent != x.persistent {
		return false
	}
	var stamp time.Time
	if x.persistent {
		var err error
		stamp, err = s.persistentStamp(j)
		if err != nil {
			return false
		}
	}
	zone, err := hostZone(s.root)
	if err != nil || zone != x.TimeZone {
		return false
	}
	loc := time.UTC
	if x.TimeZone != "UTC" {
		// Use the actual host tzdata, including locally installed zones.
		b, err := os.ReadFile(filepath.Join(s.root, "/usr/share/zoneinfo", x.TimeZone))
		if err != nil {
			return false
		}
		loc, err = time.LoadLocationFromTZData(x.TimeZone, b)
		if err != nil {
			return false
		}
	}
	now, _, err := s.scheduleClock()
	if err != nil {
		return false
	}
	base := now
	if last != 0 {
		base = time.UnixMicro(int64(last))
	} else if activated != 0 {
		base = time.UnixMicro(int64(activated))
	} else if x.active {
		return false
	}
	if base.After(now) || stamp.After(now) {
		return false
	}
	if !stamp.IsZero() && stamp.Before(base) {
		base = stamp
	}
	return calendarWindowClear(v, base.In(loc), now.Add(window))
}

func (s Systemd) safeIntervalDeadline(ctx context.Context, j Job, active bool, period, spacing time.Duration) bool {
	var activated, service, last uint64
	if s.properties(ctx, j.Timer, "Unit", property{"InactiveExitTimestampMonotonic", "t", &activated}) != nil ||
		s.properties(ctx, j.Service, "Unit", property{"InactiveExitTimestampMonotonic", "t", &service}) != nil ||
		s.properties(ctx, j.Timer, "Timer", property{"LastTriggerUSecMonotonic", "t", &last}) != nil {
		return false
	}
	_, now, err := s.scheduleClock()
	if err != nil || now == 0 || activated > now || service > now || last > now {
		return false
	}
	if !active {
		activated = now // Earliest possible next timer activation.
	}
	if activated == 0 || period < spacing {
		return false
	}
	interval := uint64(period.Microseconds())
	unitBase := max(service, last)
	base := activated
	if last != 0 && now-activated > interval {
		// After a trigger, systemd drops an elapsed OnActiveSec on reload.
		base = unitBase
	} else if unitBase != 0 {
		// A still-pending OnActiveSec can precede OnUnitActiveSec.
		base = min(activated, unitBase)
	}

	// Both expressions use the same period. Their earliest deadline must
	// respect the minimum spacing even from the more recent activation.
	if max(activated, unitBase)-base > interval-uint64(spacing.Microseconds()) {
		return false
	}
	age := now - base
	if age >= interval {
		return false
	}
	// Reserve a manager transaction plus the cooldown before the first run.
	lead := managerTimeout + time.Duration(j.CooldownSeconds)*time.Second
	return interval-age >= uint64(lead.Microseconds())
}

func (s Systemd) scheduleClock() (time.Time, uint64, error) {
	if s.deadlineClock != nil {
		return s.deadlineClock()
	}
	var ts unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return time.Now(), uint64(ts.Nano() / 1000), err
}

// systemd stores the previous persistent activation in the stamp's mtime.
// Read its metadata through the same trusted directory walk as unit files.
func (s Systemd) persistentStamp(j Job) (time.Time, error) {
	dir, err := s.trustedDir("/var/lib/systemd/timers")
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	defer dir.Close()
	fd, err := childFile(dir, "stamp-"+j.Timer, false)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	defer fd.Close()
	if _, err := identity(fd, s.uid, false); err != nil {
		return time.Time{}, err
	}
	info, err := fd.Stat()
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// Check the entire interval, including missed occurrences before today. Across
// a local offset transition the two clock readings can name the same local
// minute, so conservatively decline that change.
func calendarWindowClear(v ctrl.Schedule, base, end time.Time) bool {
	_, transition := base.ZoneBounds()
	if (!transition.IsZero() && !transition.After(end)) || end.Sub(base) >= 7*24*time.Hour {
		return false
	}
	_, offset := base.Zone()
	loc := time.FixedZone("", offset)
	b := base.In(loc)
	next := time.Date(b.Year(), b.Month(), b.Day(), v.Hour, v.Minute, 0, 0, loc)
	if !next.After(base) {
		next = next.AddDate(0, 0, 1)
	}
	for !next.After(end) {
		if v.Kind == "daily" || slices.Contains(v.Weekdays, (int(next.Weekday())+6)%7+1) {
			return false
		}
		next = next.AddDate(0, 0, 1)
	}
	return true
}

// Stage file contents before publishing. Recheck after each directory fsync,
// including immediately before submitting the manager operation. A late policy
// refusal reverses the renames while the original files are still available.
func (s Systemd) applyTimerChange(ctx context.Context, j Job, r ctrl.Request, f *timerFiles, x inspectedTimer) string {
	check := func() string {
		if err := s.checkPaths(j, f); err != nil {
			return "denied"
		}
		timer, err := s.readUnit(ctx, j.Timer, "Triggers")
		if err != nil {
			return "denied"
		}
		service, err := s.readUnit(ctx, j.Service, "TriggeredBy")
		if err != nil || checkUnits(j, timer, service) != nil || (timer.enabled == "enabled") != x.Enabled {
			return "denied"
		}
		if timer.busy() || service.busy() || (service.active != "inactive" && service.active != "failed") ||
			(x.active && timer.active != "active") || (!x.active && timer.active != "inactive") {
			return "busy"
		}
		if r.Action == "reschedule" {
			if x.Paused {
				// The inactive timer cannot arm on reload while its condition is blocked.
				marker, err := readTimerJSON[pauseMarker](f, markerName(j))
				if err != nil || marker == nil || *marker != *x.marker {
					return "denied"
				}
				if r.Schedule.Kind == "interval" && r.Schedule.Minutes*60 < j.CooldownSeconds {
					return ctrl.ScheduleTooSoon
				}
			} else if !s.safeFirstDeadline(ctx, j, x, *r.Schedule) {
				return ctrl.ScheduleTooSoon
			}
		}
		if ctx.Err() != nil {
			return "failed"
		}
		return j.check(r, time.Now())
	}
	if x.serviceBusy {
		return "busy"
	}
	if code := check(); code != "" {
		return code
	}

	var changes []*timerFileChange
	if x.original == nil || x.original.Version == 0 {
		b, err := x.baselineBytes()
		if err != nil {
			return "failed"
		}
		c, err := prepareTimerFile(f.state, originalName(j), b, x.original != nil)
		if err != nil {
			return "failed"
		}
		defer c.discard()
		changes = append(changes, c)
	}
	dir, name, replace := f.state, markerName(j), true
	args := []string{"start", j.Timer}
	var content []byte
	if r.Action == "reschedule" {
		var err error
		content, err = overrideBytes(*r.Schedule)
		if err != nil {
			return "denied"
		}
		dir, name, replace = f.drop, overrideName, x.override != nil
		args = []string{"daemon-reload"}
	}
	c, err := prepareTimerFile(dir, name, content, replace)
	if err != nil {
		return "failed"
	}
	defer c.discard()
	changes = append(changes, c)

	for i := 0; ; i++ {
		if code := check(); code != "" {
			for k := i - 1; k >= 0; k-- {
				if err := changes[k].rename(true); err != nil || changes[k].dir.Sync() != nil {
					return "uncertain"
				}
			}
			return code
		}
		if i == len(changes) {
			break
		}
		if err := changes[i].rename(false); err != nil || changes[i].dir.Sync() != nil {
			return "uncertain"
		}
	}
	if err := s.submit(ctx, args...); err != nil {
		return "uncertain"
	}
	return "applied"
}
