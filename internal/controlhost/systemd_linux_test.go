package controlhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"golang.org/x/sys/unix"
)

type fakeProperty struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type fakeTimerManager struct {
	s       Systemd
	job     Job
	props   map[string]map[string]fakeProperty
	changes []string
	fail    string
}

func (m *fakeTimerManager) put(unit, iface, key, sig string, data any) {
	m.props[unit+"."+iface][key] = fakeProperty{sig, data}
}

func (m *fakeTimerManager) unitPath(name string) string {
	return filepath.Join(m.s.root, unitDirectory, name)
}

func newTimerManager(t *testing.T) *fakeTimerManager {
	t.Helper()
	m := &fakeTimerManager{props: make(map[string]map[string]fakeProperty)}
	m.s = Systemd{StateDir: "/var/lib/almanaut-control", root: t.TempDir(), uid: uint32(os.Geteuid()), command: m.run, deadlineClock: fixtureDeadlineClock}
	m.job = Job{Target: "report", Timer: "report.timer", Service: "report.service", Actions: []string{"pause", "resume", "run_now", "reschedule"}, Forms: []string{"daily", "weekly", "interval"}, MinMinutes: 2, MaxMinutes: 1000}
	j := m.job
	for _, dir := range []string{m.unitPath(j.Timer + ".d"), filepath.Join(m.s.root, m.s.StateDir)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{j.Timer, j.Service} {
		b, err := os.ReadFile(filepath.Join("..", "..", "packaging", "automation-control", name))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(m.unitPath(name), b, 0644); err != nil {
			t.Fatal(err)
		}
		m.props[name+".Unit"] = map[string]fakeProperty{
			"Id": {"s", name}, "LoadState": {"s", "loaded"}, "FragmentPath": {"s", unitDirectory + "/" + name},
			"DropInPaths": {"as", []string{}}, "NeedDaemonReload": {"b", false}, "ActiveState": {"s", "inactive"},
			"Job": {"(uo)", []any{0, "/"}}, "UnitFileState": {"s", "static"},
		}
	}
	m.put(j.Timer, "Unit", "ActiveState", "s", "active")
	m.put(j.Timer, "Unit", "UnitFileState", "s", "enabled")
	m.put(j.Timer, "Unit", "Triggers", "as", []string{j.Service})
	m.put(j.Timer, "Unit", "Conditions", "a(sbbsi)", [][]any{{"ConditionPathExists", false, true, m.s.StateDir + "/" + markerName(j), 0}})
	m.put(j.Service, "Unit", "TriggeredBy", "as", []string{j.Timer})
	m.props[j.Service+".Service"] = map[string]fakeProperty{"Type": {"s", "oneshot"}, "RemainAfterExit": {"b", false}, "Restart": {"s", "no"}}
	m.props[j.Timer+".Timer"] = map[string]fakeProperty{
		"Unit": {"s", j.Service}, "OnClockChange": {"b", false}, "OnTimezoneChange": {"b", false}, "WakeSystem": {"b", false},
		"AccuracyUSec": {"t", 60000000}, "RandomizedDelayUSec": {"t", 0}, "Persistent": {"b", true}, "NextElapseUSecRealtime": {"t", 1900000000000000},
		"NextElapseUSecMonotonic": {"t", 0}, "LastTriggerUSec": {"t", 1800000000000000},
	}
	now, _, _ := m.s.scheduleClock()
	scheduleHistory(t, m, now, time.Minute, 0)
	m.put(j.Timer, "Timer", "LastTriggerUSec", "t", 1800000000000000)
	m.reload()
	return m
}

func (m *fakeTimerManager) reload() {
	j := m.job
	path := j.Timer + ".d/" + overrideName
	b, err := os.ReadFile(m.unitPath(path))
	value := ctrl.Schedule{Kind: "daily", Hour: 3}
	drop := []string{}
	if err == nil {
		v, err := parseOverride(b)
		if err != nil {
			panic(err)
		}
		value = *v
		drop = append(drop, unitDirectory+"/"+path)
	}
	m.put(j.Timer, "Unit", "DropInPaths", "as", drop)
	m.put(j.Timer, "Unit", "NeedDaemonReload", "b", false)
	cal, mono := [][]any{}, [][]any{}
	if value.Kind == "interval" {
		us := uint64(value.Minutes) * 60000000
		mono = append(mono, []any{"OnUnitActiveUSec", us, 0}, []any{"OnActiveUSec", us, 0})
	} else {
		cal = append(cal, []any{"OnCalendar", strings.TrimPrefix(scheduleDirective(value), "OnCalendar="), 0})
	}
	m.put(j.Timer, "Timer", "TimersCalendar", "a(sst)", cal)
	m.put(j.Timer, "Timer", "TimersMonotonic", "a(stt)", mono)
}

func (m *fakeTimerManager) run(_ context.Context, bin string, args ...string) ([]byte, error) {
	if bin == "/usr/bin/busctl" && len(args) >= 8 && slices.Equal(args[:5], []string{"--system", "--json=short", "--no-pager", "get-property", "org.freedesktop.systemd1"}) {
		var unit string
		switch args[5] {
		case "/org/freedesktop/systemd1/unit/report_2etimer":
			unit = "report.timer"
		case "/org/freedesktop/systemd1/unit/report_2eservice":
			unit = "report.service"
		}
		props := m.props[unit+"."+strings.TrimPrefix(args[6], "org.freedesktop.systemd1.")]
		var b bytes.Buffer
		for _, name := range args[7:] {
			p, ok := props[name]
			if !ok {
				return nil, fmt.Errorf("missing fake property %s", name)
			}
			if err := json.NewEncoder(&b).Encode(p); err != nil {
				return nil, err
			}
		}
		return b.Bytes(), nil
	}
	if bin != "/usr/bin/systemctl" || len(args) < 5 || !slices.Equal(args[:4], []string{"--system", "--no-ask-password", "--no-pager", "--job-mode=fail"}) {
		panic("unexpected manager command")
	}
	verb := strings.Join(args[4:], " ")
	m.changes = append(m.changes, verb)
	if m.fail == verb {
		return nil, errors.New("simulated command failure")
	}
	switch verb {
	case "daemon-reload":
		m.reload()
	case "stop report.timer":
		m.put(m.job.Timer, "Unit", "ActiveState", "s", "inactive")
	case "start report.timer":
		if _, err := os.Stat(filepath.Join(m.s.root, m.s.StateDir, markerName(m.job))); errors.Is(err, os.ErrNotExist) {
			m.put(m.job.Timer, "Unit", "ActiveState", "s", "active")
		}
	case "--no-block start report.service":
		m.put(m.job.Service, "Unit", "ActiveState", "s", "activating")
	default:
		panic("unexpected mutation")
	}
	return nil, nil
}

func (m *fakeTimerManager) request(action string, v *ctrl.Schedule) ctrl.Request {
	now := time.Now().Unix()
	return ctrl.Request{ID: strings.Repeat("0", 32), Target: m.job.Target, IssuedAt: now, ExpiresAt: now + 120, Action: action, Schedule: v}
}

func (m *fakeTimerManager) apply(t *testing.T, action string, v *ctrl.Schedule, want string) {
	t.Helper()
	if got := m.s.Apply(t.Context(), m.job, m.request(action, v)); got != want {
		t.Fatalf("%s: got %s, want %s", action, got, want)
	}
}

func (m *fakeTimerManager) observe(t *testing.T) ctrl.Observation {
	t.Helper()
	o, err := m.s.Observe(t.Context(), m.job)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestSystemdPauseRescheduleResumeRestore(t *testing.T) {
	m := newTimerManager(t)
	before := m.observe(t)
	if before.Paused || !before.Enabled || before.NextAt != 1900000000 || before.LastAt != 1800000000 || before.TimeZone != "UTC" ||
		before.Effective != "OnCalendar=*-*-* 03:00:00, AccuracySec=1m0s, Persistent=yes" {
		t.Fatal(before)
	}
	m.apply(t, "pause", nil, "applied")
	paused := m.observe(t)
	if !paused.Paused || paused.PausedSince == 0 || !paused.Enabled || paused.NextAt != 0 {
		t.Fatal(paused)
	}
	// A later boot evaluates the same marker before starting an enabled timer.
	_, err := m.run(t.Context(), "/usr/bin/systemctl", "--system", "--no-ask-password", "--no-pager", "--job-mode=fail", "start", m.job.Timer)
	if err != nil {
		t.Fatal(err)
	}
	if o := m.observe(t); o.PausedSince != paused.PausedSince {
		t.Fatal(o)
	}
	m.apply(t, "run_now", nil, "denied")
	for _, v := range []ctrl.Schedule{{Kind: "interval", Minutes: 15}, {Kind: "daily", Hour: 4, Minute: 15}, {Kind: "weekly", Hour: 4, Minute: 30, Weekdays: []int{1, 7}}} {
		m.apply(t, "reschedule", &v, "applied")
		if o := m.observe(t); !sameSchedule(*o.Schedule, v) || !o.Paused {
			t.Fatal(o)
		}
	}
	m.apply(t, "resume", nil, "applied")
	if o := m.observe(t); o.Paused || !o.Enabled {
		t.Fatal(o)
	}
	if err = m.s.Restore(t.Context(), m.job); err != nil {
		t.Fatal(err)
	}
	if o := m.observe(t); o.Effective != before.Effective || o.Enabled != before.Enabled || o.Paused {
		t.Fatal(o)
	}
	if err = m.s.Restore(t.Context(), m.job); err != nil {
		t.Fatal(err)
	}
}

func TestSystemdRunChecksServiceAndQueue(t *testing.T) {
	m := newTimerManager(t)
	m.put(m.job.Service, "Unit", "Job", "(uo)", []any{12, "/org/freedesktop/systemd1/job/12"})
	m.apply(t, "run_now", nil, "busy")
	if len(m.changes) != 0 {
		t.Fatal(m.changes)
	}
	m.put(m.job.Service, "Unit", "Job", "(uo)", []any{0, "/"})
	m.apply(t, "run_now", nil, "applied")
	m.apply(t, "run_now", nil, "busy")
	if !m.observe(t).Running || len(m.changes) != 1 {
		t.Fatal(m.changes)
	}
}

func TestSystemdRejectsIncompatibleMappings(t *testing.T) {
	for _, p := range []struct {
		unit, iface, key, sig string
		value                 any
	}{
		{"report.timer", "Timer", "Unit", "s", "other.service"},
		{"report.timer", "Unit", "Triggers", "as", []string{"other.service"}},
		{"report.service", "Unit", "TriggeredBy", "as", []string{"report.timer", "other.path"}},
		{"report.timer", "Timer", "TimersMonotonic", "a(stt)", [][]any{{"OnBootUSec", 1000000, 0}}},
		{"report.timer", "Timer", "TimersCalendar", "a(sst)", [][]any{{"OnCalendar", "*-*-* 00:00:00 UTC", 0}}},
		{"report.timer", "Timer", "OnTimezoneChange", "b", true},
		{"report.timer", "Timer", "OnClockChange", "b", true},
		{"report.timer", "Unit", "Conditions", "a(sbbsi)", [][]any{{"ConditionPathExists", true, true, "/elsewhere", 0}}},
		{"report.timer", "Unit", "Id", "s", "alias.timer"},
		{"report.service", "Unit", "FragmentPath", "s", "/run/systemd/transient/report.service"},
		{"report.service", "Service", "RemainAfterExit", "b", true},
		{"report.timer", "Unit", "NeedDaemonReload", "b", true},
		{"report.service", "Unit", "DropInPaths", "as", []string{"/run/systemd/system/service.d/local.conf"}},
		{"report.timer", "Unit", "DropInPaths", "as", []string{"/etc/systemd/system/timer.d/extra.conf"}},
	} {
		t.Run(p.unit+p.key, func(t *testing.T) {
			m := newTimerManager(t)
			m.put(p.unit, p.iface, p.key, p.sig, p.value)
			if _, err := m.s.Observe(t.Context(), m.job); err == nil {
				t.Fatal("accepted mapping")
			}
			m.apply(t, "run_now", nil, "denied")
			if len(m.changes) != 0 {
				t.Fatal(m.changes)
			}
		})
	}
}

func TestSystemdLocalPinsAndPolicy(t *testing.T) {
	for _, which := range []string{"directory symlink", "unit symlink", "hard link", "writable parent", "foreign override", "new timer directive", "changed payload unit", "changed enabled state", "wrong owner"} {
		t.Run(which, func(t *testing.T) {
			m := newTimerManager(t)
			j := m.job
			m.apply(t, "pause", nil, "applied")
			count := len(m.changes)
			unit := m.unitPath(j.Service)
			drop := m.unitPath(j.Timer + ".d")
			var err error
			switch which {
			case "directory symlink":
				err = os.Rename(drop, drop+".old")
				if err == nil {
					err = os.Symlink(drop+".old", drop)
				}
			case "unit symlink":
				err = os.Rename(unit, unit+".old")
				if err == nil {
					err = os.Symlink(unit+".old", unit)
				}
			case "hard link":
				err = os.Link(unit, unit+".other")
			case "writable parent":
				err = os.Chmod(filepath.Dir(drop), 0777)
			case "foreign override":
				err = os.WriteFile(filepath.Join(drop, overrideName), []byte("[Timer]\nUnit=other.service\n"), 0600)
			case "new timer directive":
				err = os.WriteFile(m.unitPath(j.Timer), []byte("[Timer]\nOnClockChange=yes\n"), 0644)
			case "changed payload unit":
				err = os.WriteFile(unit, []byte("[Service]\nExecStart=/usr/bin/false\n"), 0644)
			case "changed enabled state":
				m.put(j.Timer, "Unit", "UnitFileState", "s", "disabled")
			case "wrong owner":
				m.s.uid++
			}
			if err != nil {
				t.Fatal(err)
			}
			m.apply(t, "resume", nil, "denied")
			if err = m.s.Restore(t.Context(), j); err == nil {
				t.Fatal("restore accepted changed mapping")
			}
			if len(m.changes) != count {
				t.Fatal(m.changes)
			}
		})
	}
	m := newTimerManager(t)
	m.apply(t, "reschedule", &ctrl.Schedule{Kind: "interval", Minutes: 1}, "denied")
	m.job.Forms = []string{"interval"}
	m.apply(t, "reschedule", &ctrl.Schedule{Kind: "daily"}, "denied")
	m.job.Actions = []string{"pause"}
	m.apply(t, "run_now", nil, "denied")
	r := m.request("pause", nil)
	r.Target = "another"
	if m.s.Apply(t.Context(), m.job, r) != "denied" {
		t.Fatal("wrong target")
	}
	r.Target = m.job.Target
	r.ExpiresAt = time.Now().Unix()
	if m.s.Apply(t.Context(), m.job, r) != "expired" {
		t.Fatal("expired")
	}
	m.job.Timer = "../report.timer"
	m.apply(t, "pause", nil, "denied")
	if len(m.changes) != 0 {
		t.Fatal(m.changes)
	}
}

func TestSystemdOfflineRestoreAfterInterruptedMutation(t *testing.T) {
	for _, verb := range []string{"stop report.timer", "daemon-reload"} {
		t.Run(verb, func(t *testing.T) {
			m := newTimerManager(t)
			m.fail = verb
			if verb == "daemon-reload" {
				m.apply(t, "reschedule", &ctrl.Schedule{Kind: "interval", Minutes: 30}, "uncertain")
			} else {
				m.apply(t, "pause", nil, "uncertain")
			}
			if _, err := m.s.Observe(t.Context(), m.job); err == nil {
				t.Fatal("confirmed interrupted change")
			}
			m.fail = ""
			if err := m.s.Restore(t.Context(), m.job); err != nil {
				t.Fatal(err)
			}
			if o := m.observe(t); o.Paused || o.Schedule.Hour != 3 || !o.Enabled {
				t.Fatal(o)
			}
		})
	}
}

func TestSystemdDisabledTimerRemainsDisabled(t *testing.T) {
	m := newTimerManager(t)
	m.put(m.job.Timer, "Unit", "UnitFileState", "s", "disabled")
	m.put(m.job.Timer, "Unit", "ActiveState", "s", "inactive")
	m.apply(t, "pause", nil, "applied")
	m.apply(t, "resume", nil, "applied")
	m.apply(t, "reschedule", &ctrl.Schedule{Kind: "daily", Hour: 5}, "applied")
	if err := m.s.Restore(t.Context(), m.job); err != nil {
		t.Fatal(err)
	}
	if o := m.observe(t); o.NextAt != 0 || o.Enabled || o.Paused || slices.Contains(m.changes, "start report.timer") {
		t.Fatal(o, m.changes)
	}
}

func TestSystemdCalendarDST(t *testing.T) {
	if _, err := os.Stat("/usr/bin/systemd-analyze"); err != nil {
		t.Skip("systemd-analyze unavailable")
	}
	for _, tc := range []struct{ base, want string }{
		{"2027-03-13 03:05:00", "Mon 2027-03-15 06:30:00 UTC"},
		{"2027-11-06 03:05:00", "Sun 2027-11-07 07:30:00 UTC"},
	} {
		dir := scheduleDirective(ctrl.Schedule{Kind: "daily", Hour: 2, Minute: 30})
		c := exec.CommandContext(t.Context(), "/usr/bin/systemd-analyze", "--no-pager", "--base-time="+tc.base, "calendar", strings.TrimPrefix(dir, "OnCalendar="))
		c.Env = []string{"LC_ALL=C", "TZ=America/New_York"}
		b, err := c.CombinedOutput()
		if err != nil || !bytes.Contains(b, []byte(tc.want)) {
			t.Fatalf("%v: %s", err, b)
		}
	}
	expr := "Mon..Wed,Fri *-*-* 04:30:00"
	if v, err := parseCalendar(expr); err != nil || !slices.Equal(v.Weekdays, []int{1, 2, 3, 5}) {
		t.Fatal(v, err)
	}
}

func TestSystemdInstalledUnitSyntax(t *testing.T) {
	if _, err := os.Stat("/usr/bin/systemd-analyze"); err != nil {
		t.Skip("systemd-analyze unavailable")
	}
	dir := t.TempDir()
	assets := filepath.Join("..", "..", "packaging", "automation-control")
	for _, name := range []string{"report.timer", "report.service", "almanaut-control.service"} {
		b, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "almanaut-control.service" {
			// Verify the unit without installing the helper. verify checks that
			// the executable exists but does not launch it.
			b = bytes.ReplaceAll(b, []byte("/usr/local/sbin/almanaut-control"), []byte("/usr/bin/true"))
		}
		if err = os.WriteFile(filepath.Join(dir, name), b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	drop := filepath.Join(dir, "report.timer.d")
	if err := os.Mkdir(drop, 0700); err != nil {
		t.Fatal(err)
	}
	for _, v := range []ctrl.Schedule{{Kind: "interval", Minutes: 25}, {Kind: "daily", Hour: 12}, {Kind: "weekly", Hour: 3, Weekdays: []int{2, 7}}} {
		b, err := overrideBytes(v)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(drop, overrideName), b, 0600); err != nil {
			t.Fatal(err)
		}
		c := exec.CommandContext(t.Context(), "/usr/bin/systemd-analyze", "--no-pager", "--man=no", "--generators=no", "--recursive-errors=no",
			"verify", filepath.Join(dir, "report.timer"), filepath.Join(dir, "report.service"), filepath.Join(dir, "almanaut-control.service"))
		c.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "SYSTEMD_UNIT_PATH=" + dir + ":/usr/lib/systemd/system"}
		out, err := c.CombinedOutput()
		if err != nil || bytes.Contains(out, []byte("Unknown key")) || bytes.Contains(out, []byte("Failed to parse")) {
			t.Fatalf("verify %s: %v: %s", v.Kind, err, out)
		}
	}
}

func TestSystemdHostZoneAndMonotonicDeadline(t *testing.T) {
	m := newTimerManager(t)
	zone := "America/New_York"
	zonePath := filepath.Join(m.s.root, "usr/share/zoneinfo", zone)
	if err := os.MkdirAll(filepath.Dir(zonePath), 0755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("/usr/share/zoneinfo/" + zone)
	if err != nil {
		t.Skip("zoneinfo unavailable")
	}
	if err = os.WriteFile(zonePath, b, 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(zonePath, filepath.Join(m.s.root, "etc/localtime")); err != nil {
		t.Fatal(err)
	}
	var ts unix.Timespec
	if err = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute).Unix()
	m.apply(t, "reschedule", &ctrl.Schedule{Kind: "interval", Minutes: 15}, "applied")
	m.put(m.job.Timer, "Timer", "NextElapseUSecRealtime", "t", 0)
	m.put(m.job.Timer, "Timer", "NextElapseUSecMonotonic", "t", ts.Nano()/1000+60000000)
	o := m.observe(t)
	if o.TimeZone != zone || o.NextAt < deadline-1 || o.NextAt > deadline+1 {
		t.Fatal(o)
	}
}

func TestSystemdRefusesUnclaimedFilesAndDiskRetarget(t *testing.T) {
	m := newTimerManager(t)
	b, err := overrideBytes(ctrl.Schedule{Kind: "daily", Hour: 1})
	if err != nil {
		t.Fatal(err)
	}
	override := m.unitPath(m.job.Timer + ".d/" + overrideName)
	if err = os.WriteFile(override, b, 0644); err != nil {
		t.Fatal(err)
	}
	m.apply(t, "reschedule", &ctrl.Schedule{Kind: "daily", Hour: 2}, "denied")
	if err = os.Remove(override); err != nil {
		t.Fatal(err)
	}
	timer := m.unitPath(m.job.Timer)
	b, err = os.ReadFile(timer)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.ReplaceAll(b, []byte("Unit=report.service"), []byte("Unit=other.service"))
	if err = os.WriteFile(timer, b, 0644); err != nil {
		t.Fatal(err)
	}
	m.apply(t, "pause", nil, "denied")
	if len(m.changes) != 0 {
		t.Fatal(m.changes)
	}
}

func TestSystemdPollingReceiptAndOfflineRestore(t *testing.T) {
	m := newTimerManager(t)
	f := setupFixture(t)
	token := f.config.Jobs[0].TokenFile
	b, err := os.ReadFile(filepath.Join("..", "..", "packaging", "automation-control", "config.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = ctrl.Decode(b, &f.config); err != nil {
		t.Fatal(err)
	}
	if err = f.config.validate(); err != nil {
		t.Fatal(err)
	}
	f.config.Jobs[0].TokenFile = token
	f.clock = time.Now()
	f.writeConfig(t)
	f.h.backend = m.s
	r := m.request("pause", nil)
	polls := 0
	f.serve(t, func(p ctrl.Poll, _ string) (int, ctrl.Reply, error) {
		polls++
		switch polls {
		case 1:
			if p.Receipt != nil || p.Observed.Paused {
				t.Fatal(p)
			}
			return 200, ctrl.Reply{Request: &r}, nil
		case 2:
			if p.Receipt == nil || p.Receipt.Code != "applied" || p.Receipt.ID != r.ID || !p.Observed.Paused {
				t.Fatal(p)
			}
		default:
			t.Fatal("unexpected poll")
		}
		return 200, ctrl.Reply{}, nil
	})
	if err = f.h.cycle(t.Context(), m.job.Target); err != nil {
		t.Fatal(err)
	}
	if polls != 2 || !slices.Equal(m.changes, []string{"stop report.timer"}) {
		t.Fatal(polls, m.changes)
	}
	f.h.client = nil
	if err = f.h.restore(t.Context(), m.job.Target); err != nil {
		t.Fatal(err)
	}
	if m.observe(t).Paused {
		t.Fatal("offline restore left timer paused")
	}
}

func TestUnsupportedAtomicRenameRefusesBeforeMutation(t *testing.T) {
	for _, flag := range []uint{unix.RENAME_EXCHANGE, unix.RENAME_NOREPLACE} {
		for _, location := range []string{"state", "drop-in"} {
			t.Run(fmt.Sprintf("%s-%d", location, flag), func(t *testing.T) {
				m := newTimerManager(t)
				state := filepath.Join(m.s.root, m.s.StateDir)
				drop := m.unitPath(m.job.Timer + ".d")
				directory := state
				if location == "drop-in" {
					directory = drop
				}
				dirInfo, err := os.Stat(directory)
				if err != nil {
					t.Fatal(err)
				}
				originalRename := timerRename
				t.Cleanup(func() { timerRename = originalRename })
				timerRename = func(a int, x string, b int, y string, flags uint) error {
					f, err := os.Stat(fmt.Sprintf("/proc/self/fd/%d", a))
					if err != nil {
						return err
					}
					if flags == flag && os.SameFile(dirInfo, f) {
						return unix.EOPNOTSUPP
					}
					return originalRename(a, x, b, y, flags)
				}
				m.apply(t, "reschedule", &ctrl.Schedule{Kind: "interval", Minutes: 45}, "denied")
				for _, dir := range []string{state, drop} {
					entries, err := os.ReadDir(dir)
					if err != nil || len(entries) != 0 {
						t.Fatalf("unexpected files in %s: %v, %v", dir, entries, err)
					}
				}
				if len(m.changes) != 0 {
					t.Fatal(m.changes)
				}
			})
		}
	}
}
