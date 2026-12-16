package controlhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"golang.org/x/sys/unix"
)

const managerTimeout = 15 * time.Second

type Systemd struct {
	StateDir string
	// Tests use an isolated filesystem and a simulated manager.
	root          string
	uid           uint32
	command       func(context.Context, string, ...string) ([]byte, error)
	deadlineClock func() (time.Time, uint64, error)
}

func validSystemdMapping(j Job) bool {
	return ctrl.ValidTarget(j.Target) && simpleUnit(j.Timer, ".timer") && simpleUnit(j.Service, ".service")
}

type boundedOutput []byte

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > 65536-len(*b) {
		return 0, errors.New("system manager output too large")
	}
	*b = append(*b, p...)
	return len(p), nil
}

func (s Systemd) run(ctx context.Context, cmd string, args ...string) ([]byte, error) {
	if s.command != nil {
		return s.command(ctx, cmd, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, managerTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, cmd, args...)
	c.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	var out boundedOutput
	c.Stdout = &out
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("system manager command failed: %w", err)
	}
	return out, nil
}

type property struct {
	name, signature string
	value           any
}

func unitBusPath(name string) string {
	var b strings.Builder
	b.WriteString("/org/freedesktop/systemd1/unit/")
	for i, c := range []byte(name) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' && i > 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	return b.String()
}

func (s Systemd) properties(ctx context.Context, unit, iface string, props ...property) error {
	args := []string{"--system", "--json=short", "--no-pager", "get-property", "org.freedesktop.systemd1", unitBusPath(unit), "org.freedesktop.systemd1." + iface}
	for _, p := range props {
		args = append(args, p.name)
	}
	b, err := s.run(ctx, "/usr/bin/busctl", args...)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	for _, p := range props {
		var v struct {
			Type string
			Data json.RawMessage
		}
		if dec.Decode(&v) != nil || v.Type != p.signature || bytes.Equal(v.Data, []byte("null")) || json.Unmarshal(v.Data, p.value) != nil {
			return fmt.Errorf("invalid system manager property %s", p.name)
		}
	}
	if dec.Decode(new(any)) != io.EOF {
		return errMapping
	}
	return nil
}

type busTuple []json.RawMessage

func (t busTuple) unpack(dst ...any) bool {
	if len(t) != len(dst) {
		return false
	}
	for i, d := range dst {
		if bytes.Equal(t[i], []byte("null")) || json.Unmarshal(t[i], d) != nil {
			return false
		}
	}
	return true
}

type unitInfo struct {
	id, load, fragment, active, enabled string
	dropins, triggers                   []string
	transaction                         busTuple
	stale                               bool
}

func (s Systemd) readUnit(ctx context.Context, name, triggerKey string) (unitInfo, error) {
	var u unitInfo
	err := s.properties(ctx, name, "Unit",
		property{"Id", "s", &u.id}, property{"LoadState", "s", &u.load}, property{"FragmentPath", "s", &u.fragment},
		property{"DropInPaths", "as", &u.dropins}, property{"NeedDaemonReload", "b", &u.stale},
		property{"ActiveState", "s", &u.active}, property{"UnitFileState", "s", &u.enabled}, property{"Job", "(uo)", &u.transaction},
		property{triggerKey, "as", &u.triggers})
	if err != nil {
		return u, err
	}
	if u.id != name || u.load != "loaded" || u.fragment != unitDirectory+"/"+name {
		return u, errMapping
	}
	return u, nil
}

func (u unitInfo) busy() bool {
	var id uint32
	var path string
	return !u.transaction.unpack(&id, &path) || id != 0
}

type timerInfo struct {
	unit                                      string
	calendar, monotonic                       []busTuple
	clockChange, zoneChange, wake, persistent bool
	randomDelay, accuracy                     uint64
	nextReal, nextMono, last                  uint64
}

func (s Systemd) readTimer(ctx context.Context, j Job) (timerInfo, error) {
	var t timerInfo
	err := s.properties(ctx, j.Timer, "Timer",
		property{"Unit", "s", &t.unit}, property{"TimersCalendar", "a(sst)", &t.calendar}, property{"TimersMonotonic", "a(stt)", &t.monotonic},
		property{"OnClockChange", "b", &t.clockChange}, property{"OnTimezoneChange", "b", &t.zoneChange}, property{"WakeSystem", "b", &t.wake},
		property{"AccuracyUSec", "t", &t.accuracy}, property{"RandomizedDelayUSec", "t", &t.randomDelay}, property{"Persistent", "b", &t.persistent},
		property{"NextElapseUSecRealtime", "t", &t.nextReal}, property{"NextElapseUSecMonotonic", "t", &t.nextMono}, property{"LastTriggerUSec", "t", &t.last})
	return t, err
}

func (t timerInfo) schedule() (ctrl.Schedule, string, error) {
	var base, expr string
	var next uint64
	if !t.clockChange && !t.zoneChange && !t.wake && t.randomDelay == 0 && t.accuracy <= math.MaxInt64/1000 {
		switch {
		case len(t.calendar) == 1 && len(t.monotonic) == 0:
			if t.calendar[0].unpack(&base, &expr, &next) && base == "OnCalendar" {
				v, err := parseCalendar(expr)
				return v, "OnCalendar=" + expr, err
			}
		case len(t.calendar) == 0 && len(t.monotonic) == 2:
			entries := map[string]uint64{}
			for _, m := range t.monotonic {
				var usec uint64
				if !m.unpack(&base, &usec, &next) {
					return ctrl.Schedule{}, "", errMapping
				}
				entries[base] = usec
			}
			n := entries["OnUnitActiveUSec"]
			if n > 0 && n == entries["OnActiveUSec"] && n%60000000 == 0 && n <= 10080*60000000 {
				v := ctrl.Schedule{Kind: "interval", Minutes: int(n / 60000000)}
				return v, strings.ReplaceAll(scheduleDirective(v), "\n", ", "), nil
			}
		}
	}
	return ctrl.Schedule{}, "", errMapping
}

func hostZone(root string) (string, error) {
	p := filepath.Join(root, "/etc/localtime")
	resolved, err := filepath.EvalSymlinks(p)
	if errors.Is(err, os.ErrNotExist) {
		if _, lerr := os.Lstat(p); errors.Is(lerr, os.ErrNotExist) {
			return "UTC", nil
		}
	}
	if err != nil {
		return "", err
	}
	zones := filepath.Join(root, "/usr/share/zoneinfo") + "/"
	zone, ok := strings.CutPrefix(resolved, zones)
	if !ok || zone == "" {
		return "", errors.New("localtime must identify the host zoneinfo entry")
	}
	return zone, nil
}

func epochUSec(v uint64) int64 {
	if v == math.MaxUint64 {
		return 0
	}
	return int64(v / 1000000)
}

func (t timerInfo) nextAt() (int64, error) {
	if t.nextMono == 0 || t.nextMono == math.MaxUint64 {
		return epochUSec(t.nextReal), nil
	}
	var mono unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &mono); err != nil {
		return 0, err
	}
	n := time.Now().UnixMicro() - mono.Nano()/1000
	if t.nextMono > math.MaxInt64 || n < 0 || int64(t.nextMono) > math.MaxInt64-n {
		return 0, errMapping
	}
	return (n + int64(t.nextMono)) / 1000000, nil
}

func (s Systemd) checkGuard(ctx context.Context, j Job) error {
	var conditions []busTuple
	err := s.properties(ctx, j.Timer, "Unit", property{"Conditions", "a(sbbsi)", &conditions})
	if err != nil {
		return err
	}
	var name, path string
	var trigger, negate bool
	var result int
	if len(conditions) != 1 || !conditions[0].unpack(&name, &trigger, &negate, &path, &result) ||
		name != "ConditionPathExists" || trigger || !negate || path != filepath.Join(s.StateDir, markerName(j)) {
		return errMapping
	}
	return nil
}

func (s Systemd) checkService(ctx context.Context, j Job) error {
	var typ, restart string
	var remain bool
	if err := s.properties(ctx, j.Service, "Service", property{"Type", "s", &typ}, property{"RemainAfterExit", "b", &remain}, property{"Restart", "s", &restart}); err != nil {
		return err
	}
	if typ != "oneshot" || remain || restart != "no" {
		return errMapping
	}
	return nil
}

func checkUnits(j Job, t, u unitInfo) error {
	if !slices.Equal(t.triggers, []string{j.Service}) || !slices.Equal(u.triggers, []string{j.Timer}) ||
		len(u.dropins) != 0 || u.stale || (t.enabled != "enabled" && t.enabled != "disabled") ||
		(u.enabled != "disabled" && u.enabled != "static") {
		return errMapping
	}
	return nil
}
