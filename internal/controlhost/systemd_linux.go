package controlhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

type timerMapping struct {
	Target, Timer, Service                        string
	TimerFile, ServiceFile, OverrideDir, StateDir fileIdentity
}

type timerOriginal struct {
	Version         int
	Mapping         timerMapping
	Enabled, Active bool
	Schedule        ctrl.Schedule
}

type pauseMarker struct {
	Since  int64
	Active bool
}

func originalName(j Job) string { return "original-" + j.Target + ".json" }
func markerName(j Job) string   { return "paused-" + j.Target }

type inspectedTimer struct {
	ctrl.Observation
	mapping                                           timerMapping
	original                                          *timerOriginal
	override                                          *ctrl.Schedule
	marker                                            *pauseMarker
	active, timerBusy, serviceBusy, stale, persistent bool
}

func readTimerJSON[T any](f *timerFiles, name string) (*T, error) {
	b, err := optionalFile(f, f.state, name)
	if err != nil || b == nil {
		return nil, err
	}
	return canonicalJSON[T](b)
}

func canonicalJSON[T any](b []byte) (*T, error) {
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, errMapping
	}
	canonical, err := json.Marshal(v)
	if err != nil || !bytes.Equal(b, canonical) {
		return nil, errMapping
	}
	return &v, nil
}

func putTimerJSON(dir *os.File, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeTimerFile(dir, name, b, false)
}

// Restrict local timer fragments to the supported profile. In particular, a new
// systemd trigger or timer option must receive explicit support before use.
func simpleFragment(b []byte, j Job, stateDir string) bool {
	section := ""
	guard := false
	service := strings.TrimSuffix(j.Timer, ".timer") + ".service"
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasSuffix(line, "\\") {
			return false
		}
		if strings.HasPrefix(line, "[") {
			if line != "[Unit]" && line != "[Timer]" && line != "[Install]" {
				return false
			}
			section = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return false
		}
		switch section + strings.TrimSpace(key) {
		case "[Unit]ConditionPathExists":
			if guard || strings.TrimSpace(value) != "!"+stateDir+"/"+markerName(j) {
				return false
			}
			guard = true
		case "[Timer]Unit":
			service = strings.TrimSpace(value)
			if service != j.Service {
				return false
			}
		case "[Unit]Description", "[Unit]Documentation", "[Timer]OnCalendar", "[Timer]OnActiveSec", "[Timer]OnUnitActiveSec", "[Timer]AccuracySec", "[Timer]Persistent":
		case "[Install]WantedBy":
			if strings.TrimSpace(value) != "timers.target" {
				return false
			}
		default:
			return false
		}
	}
	return guard && service == j.Service
}

func (f *timerFiles) mapping(j Job, stateDir string) (timerMapping, error) {
	m := timerMapping{Target: j.Target, Timer: j.Timer, Service: j.Service}
	b, id, err := f.read(f.units, j.Timer)
	if err != nil {
		return m, err
	}
	if !simpleFragment(b, j, stateDir) {
		return m, errMapping
	}
	m.TimerFile = id
	if _, m.ServiceFile, err = f.read(f.units, j.Service); err != nil {
		return m, err
	}
	if m.OverrideDir, err = identity(f.drop, f.uid, true); err != nil {
		return m, err
	}
	m.StateDir, err = identity(f.state, f.uid, true)
	m.TimerFile.Path = unitDirectory + "/" + j.Timer
	m.ServiceFile.Path = unitDirectory + "/" + j.Service
	m.OverrideDir.Path = m.TimerFile.Path + ".d"
	m.StateDir.Path = stateDir
	return m, err
}

func (f *timerFiles) diskState(j Job, stateDir string, x *inspectedTimer) error {
	var err error
	if x.mapping, err = f.mapping(j, stateDir); err != nil {
		return err
	}
	if f.pinned == nil {
		f.pinned = &x.mapping
	} else if *f.pinned != x.mapping {
		return errMapping
	}
	if x.original, err = f.original(j, x.mapping.portable()); err != nil {
		return err
	}
	if x.marker, err = readTimerJSON[pauseMarker](f, markerName(j)); err != nil {
		return err
	}
	if x.marker != nil && (x.original == nil || x.marker.Since <= 0) {
		return errMapping
	}

	// ReadDir consumes a descriptor's offset. Open a fresh descriptor anchored
	// at the pinned directory for each inspection, including post-action checks.
	dir, err := childFile(f.drop, ".", true)
	if err != nil {
		return err
	}
	defer dir.Close()
	owned := false
	for {
		names, readErr := dir.Readdirnames(32)
		for _, name := range names {
			switch {
			case name == overrideName:
				owned = true
			case strings.HasPrefix(name, ".almanaut-") && ctrl.ValidID(strings.TrimPrefix(name, ".almanaut-")):
				// A crash before rename can leave a temporary file. systemd
				// ignores it. Never promote or delete it during recovery.
			default:
				return errMapping
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if !owned {
		return nil
	}
	if x.original == nil {
		return errMapping
	}
	b, _, err := f.read(f.drop, overrideName)
	if err != nil {
		return err
	}
	x.override, err = parseOverride(b)
	return err
}

func (s Systemd) inspect(ctx context.Context, j Job, f *timerFiles, recovering bool) (inspectedTimer, error) {
	var x inspectedTimer
	if err := f.diskState(j, s.StateDir, &x); err != nil {
		return x, err
	}
	timer, err := s.readUnit(ctx, j.Timer, "Triggers")
	if err != nil {
		return x, err
	}
	service, err := s.readUnit(ctx, j.Service, "TriggeredBy")
	if err != nil {
		return x, err
	}
	if err = checkUnits(j, timer, service); err != nil {
		return x, err
	}
	path := unitDirectory + "/" + j.Timer + ".d/" + overrideName
	if len(timer.dropins) > 0 && !slices.Equal(timer.dropins, []string{path}) {
		return x, errMapping
	}
	x.stale = timer.stale || (len(timer.dropins) > 0) != (x.override != nil)
	if x.stale && (!recovering || x.original == nil) {
		return x, errMapping
	}
	if err = s.checkGuard(ctx, j); err != nil {
		return x, err
	}
	if err = s.checkService(ctx, j); err != nil {
		return x, err
	}
	t, err := s.readTimer(ctx, j)
	if err != nil {
		return x, err
	}
	if t.unit != j.Service {
		return x, errMapping
	}
	sched, effective, err := t.schedule()
	if err != nil {
		return x, err
	}
	x.Enabled = timer.enabled == "enabled"
	if x.original != nil {
		want := &x.original.Schedule
		if x.override != nil {
			want = x.override
		}
		if x.Enabled != x.original.Enabled || (!x.stale && !sameSchedule(*want, sched)) {
			return x, errMapping
		}
	}
	x.Schedule = &sched
	x.Effective = fmt.Sprintf("%s, AccuracySec=%s", effective, time.Duration(t.accuracy)*time.Microsecond)
	x.persistent = t.persistent
	if t.persistent {
		x.Effective += ", Persistent=yes"
	}
	x.TimeZone, err = hostZone(s.root)
	if err != nil {
		return x, err
	}
	x.LastAt = epochUSec(t.last)
	x.active = timer.active == "active"
	x.timerBusy = timer.busy() || (!x.active && timer.active != "inactive")
	x.Running = service.active != "inactive" && service.active != "failed"
	x.serviceBusy = x.Running || service.busy()
	if x.active {
		x.NextAt, err = t.nextAt()
		if err != nil {
			return x, err
		}
	}
	if x.marker != nil {
		if !recovering && (x.active || x.timerBusy) {
			return x, errMapping
		}
		x.Paused = !x.active && !x.timerBusy
		if x.Paused {
			x.PausedSince = x.marker.Since
		}
	}
	if err := s.checkPaths(j, f); err != nil {
		return x, err
	}
	return x, x.Observation.Validate()
}

func (s Systemd) Observe(ctx context.Context, j Job) (ctrl.Observation, error) {
	f, err := s.openFiles(j)
	if err != nil {
		return ctrl.Observation{}, err
	}
	defer f.close()
	x, err := s.inspect(ctx, j, f, false)
	if err != nil {
		return ctrl.Observation{}, err
	}
	return x.Observation, nil
}

func (s Systemd) manage(ctx context.Context, j Job, f *timerFiles, args ...string) error {
	if err := s.checkPaths(j, f); err != nil {
		return err
	}
	return s.submit(ctx, args...)
}

func (s Systemd) submit(ctx context.Context, args ...string) error {
	_, err := s.run(ctx, "/usr/bin/systemctl", append([]string{"--system", "--no-ask-password", "--no-pager", "--job-mode=fail"}, args...)...)
	return err
}

func (x inspectedTimer) baselineBytes() ([]byte, error) {
	v := timerOriginal{Mapping: x.mapping.portable(), Enabled: x.Enabled, Active: x.active, Schedule: *x.Schedule}
	if x.original != nil {
		v = *x.original
	}
	v.Version = 2
	return json.Marshal(v)
}

func (x inspectedTimer) saveBaseline(f *timerFiles, j Job) error {
	if x.original != nil && x.original.Version == 2 {
		return nil
	}
	b, err := x.baselineBytes()
	if err != nil {
		return err
	}
	return writeTimerFile(f.state, originalName(j), b, x.original != nil)
}

// The caller holds the target lock and has already durably consumed the request.
func (s Systemd) Apply(ctx context.Context, j Job, r ctrl.Request) string {
	if code := j.check(r, time.Now()); code != "" {
		return code
	}
	f, err := s.openFiles(j)
	if err != nil {
		return "denied"
	}
	defer f.close()
	x, err := s.inspect(ctx, j, f, false)
	if err != nil {
		return "denied"
	}
	if x.timerBusy || (r.Action == "run_now" && x.serviceBusy) {
		return "busy"
	}
	if r.Action == "run_now" && x.Paused {
		return "denied"
	}
	if probeTimerRenames(f.state) != nil || probeTimerRenames(f.drop) != nil {
		return "denied"
	}
	// Reapplying the effective schedule would unnecessarily re-arm the timer.
	if r.Action == "reschedule" && sameSchedule(*x.Schedule, *r.Schedule) {
		return "applied"
	}
	guarded := r.Action == "reschedule" || r.Action == "resume" && x.Paused && x.marker.Active && x.override != nil
	if guarded {
		code := s.applyWithDeadline(ctx, j, r, f, x)
		if code != "applied" {
			return code
		}
	} else {
		if err := x.saveBaseline(f, j); err != nil {
			return "failed"
		}
		if code := j.check(r, time.Now()); code != "" {
			return code
		}
		if s.checkPaths(j, f) != nil {
			return "denied"
		}
		switch r.Action {
		case "run_now":
			// A queued/active oneshot uses the same service object as the timer.
			// Acknowledge queue acceptance without waiting for payload completion.
			if err = s.manage(ctx, j, f, "--no-block", "start", j.Service); err != nil || s.checkPaths(j, f) != nil {
				return "uncertain"
			}
			return "applied"
		case "pause":
			if x.Paused {
				return "applied"
			}
			m := pauseMarker{Since: time.Now().Unix(), Active: x.active}
			if err = putTimerJSON(f.state, markerName(j), m); err == nil {
				err = s.manage(ctx, j, f, "stop", j.Timer)
			}
		case "resume":
			if !x.Paused {
				return "applied"
			}
			if err = removeTimerFile(f.state, markerName(j)); err == nil && x.marker.Active {
				err = s.manage(ctx, j, f, "start", j.Timer)
			}
		}
		if err != nil {
			return "uncertain"
		}
	}
	after, err := s.inspect(ctx, j, f, false)
	if err != nil || after.timerBusy {
		return "uncertain"
	}
	switch r.Action {
	case "pause":
		if !after.Paused {
			return "uncertain"
		}
	case "resume":
		if after.Paused || after.active != x.marker.Active {
			return "uncertain"
		}
	case "reschedule":
		if !sameSchedule(*after.Schedule, *r.Schedule) || after.active != x.active || after.Paused != x.Paused {
			return "uncertain"
		}
	}
	return "applied"
}

// Restore uses only the local mapping and baseline under the caller's target lock.
func (s Systemd) Restore(ctx context.Context, j Job) error {
	f, err := s.openFiles(j)
	if err != nil {
		return err
	}
	defer f.close()
	x, err := s.inspect(ctx, j, f, true)
	if err != nil {
		return err
	}
	if x.original == nil {
		return nil
	}
	if x.timerBusy {
		return errors.New("timer has a pending transaction")
	}
	if x.active && !x.original.Active {
		if err = s.manage(ctx, j, f, "stop", j.Timer); err != nil {
			return err
		}
	}
	if x.override != nil {
		if err = removeTimerFile(f.drop, overrideName); err != nil {
			return err
		}
	}
	if x.override != nil || x.stale {
		if err = s.manage(ctx, j, f, "daemon-reload"); err != nil {
			return err
		}
	}
	// Recheck the manager's mapping and schedule before releasing the pause.
	after, err := s.inspect(ctx, j, f, true)
	if err != nil {
		return err
	}
	if after.stale || !sameSchedule(*after.Schedule, x.original.Schedule) {
		return errMapping
	}
	if err = removeTimerFile(f.state, markerName(j)); err != nil {
		return err
	}
	if x.original.Active && !after.active {
		if err = s.manage(ctx, j, f, "start", j.Timer); err != nil {
			return err
		}
	}
	after, err = s.inspect(ctx, j, f, false)
	if err != nil {
		return err
	}
	if after.timerBusy || after.active != x.original.Active || after.Paused || !sameSchedule(*after.Schedule, x.original.Schedule) {
		return errMapping
	}
	return removeTimerFile(f.state, originalName(j))
}
