// Package controlhost implements the host's local automation control policy.
package controlhost

import (
	"errors"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

const (
	DefaultConfig = "/etc/almanaut-control/config.json"
	DefaultState  = "/var/lib/almanaut-control"
	pollPath      = "/api/automation-control/poll"
)

type Job struct {
	Target          string   `json:"target"`
	Timer           string   `json:"timer"`
	Service         string   `json:"service"`
	TokenFile       string   `json:"token_file"`
	Actions         []string `json:"actions"`
	Forms           []string `json:"forms,omitempty"`
	MinMinutes      int      `json:"min_minutes,omitempty"`
	MaxMinutes      int      `json:"max_minutes,omitempty"`
	CooldownSeconds int      `json:"cooldown_seconds"`
	AllowedWeekdays []int    `json:"allowed_weekdays,omitempty"`
	EarliestMinute  *int     `json:"earliest_minute,omitempty"`
	LatestMinute    *int     `json:"latest_minute,omitempty"`
}

type Config struct {
	ServerURL string `json:"server_url"`
	Jobs      []Job  `json:"jobs"`
}

func endpoint(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawPath != "" || strings.ContainsAny(origin, "?#%\\") || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("expected a server origin without credentials, path, query or fragment")
	}
	if u.Scheme != "https" {
		ip, err := netip.ParseAddr(u.Hostname())
		if u.Scheme != "http" || err != nil || !ip.IsLoopback() {
			return "", errors.New("HTTPS is required outside numeric loopback")
		}
	}
	u.Path = pollPath
	return u.String(), nil
}

var unitStem = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,119}$`)

func simpleUnit(name, suffix string) bool {
	stem, ok := strings.CutSuffix(name, suffix)
	return ok && unitStem.MatchString(stem)
}

func uniqueAllowed(values, allowed []string) bool {
	for i, v := range values {
		if !slices.Contains(allowed, v) || slices.Contains(values[:i], v) {
			return false
		}
	}
	return true
}

func (c Config) validate() error {
	if _, err := endpoint(c.ServerURL); err != nil {
		return err
	}
	if len(c.Jobs) == 0 || len(c.Jobs) > 64 {
		return errors.New("configure between one and 64 jobs")
	}
	seen := make(map[string]bool)
	for _, j := range c.Jobs {
		if !ctrl.ValidTarget(j.Target) || !simpleUnit(j.Timer, ".timer") || !simpleUnit(j.Service, ".service") ||
			!filepath.IsAbs(j.TokenFile) || filepath.Clean(j.TokenFile) != j.TokenFile {
			return errors.New("invalid job mapping")
		}
		for _, v := range []string{j.Target, j.Timer, j.Service, j.TokenFile} {
			if seen[v] {
				return errors.New("duplicate job mapping")
			}
			seen[v] = true
		}
		if len(j.Actions) == 0 || !uniqueAllowed(j.Actions, []string{"run_now", "pause", "resume", "reschedule"}) ||
			!uniqueAllowed(j.Forms, []string{"interval", "daily", "weekly"}) ||
			slices.Contains(j.Actions, "reschedule") != (len(j.Forms) > 0) || j.CooldownSeconds < 1 || j.CooldownSeconds > 86400 {
			return errors.New("invalid job action, schedule form or cooldown")
		}
		if err := j.validateCalendar(); err != nil {
			return err
		}
		if slices.Contains(j.Forms, "interval") {
			if j.MinMinutes < 1 || j.MaxMinutes > 10080 || j.MinMinutes > j.MaxMinutes {
				return errors.New("invalid interval bounds")
			}
		} else if j.MinMinutes != 0 || j.MaxMinutes != 0 {
			return errors.New("unexpected interval bounds")
		}
	}
	return nil
}

func (j Job) window() (int, int) {
	first, last := 0, 1439
	if j.EarliestMinute != nil {
		first = *j.EarliestMinute
	}
	if j.LatestMinute != nil {
		last = *j.LatestMinute
	}
	return first, last
}

func (j Job) validateCalendar() error {
	if !slices.Contains(j.Forms, "daily") && !slices.Contains(j.Forms, "weekly") &&
		(j.AllowedWeekdays != nil || j.EarliestMinute != nil || j.LatestMinute != nil) {
		return errors.New("calendar bounds require a calendar form")
	}
	first, last := j.window()
	if first < 0 || first > last || last > 1439 || j.AllowedWeekdays != nil && len(j.AllowedWeekdays) == 0 {
		return errors.New("invalid calendar bounds")
	}
	for i, d := range j.AllowedWeekdays {
		if d < 1 || d > 7 || slices.Contains(j.AllowedWeekdays[:i], d) {
			return errors.New("invalid allowed weekdays")
		}
	}
	return nil
}

func (j Job) permitsCalendar(s ctrl.Schedule) bool {
	first, last := j.window()
	minute := s.Hour*60 + s.Minute
	if minute < first || minute > last {
		return false
	}
	if j.AllowedWeekdays == nil {
		return true
	}
	if s.Kind == "daily" {
		return len(j.AllowedWeekdays) == 7
	}
	for _, d := range s.Weekdays {
		if !slices.Contains(j.AllowedWeekdays, d) {
			return false
		}
	}
	return true
}

func (c Config) job(target string) (Job, error) {
	for _, j := range c.Jobs {
		if j.Target == target {
			return j, nil
		}
	}
	return Job{}, errors.New("target is not configured")
}

func (j Job) check(r ctrl.Request, now time.Time) string {
	if r.Target != j.Target {
		return "denied"
	}
	if r.ExpiresAt <= now.Unix() {
		return "expired"
	}
	if r.Validate(now) != nil || !slices.Contains(j.Actions, r.Action) {
		return "denied"
	}
	if s := r.Schedule; s != nil {
		if !slices.Contains(j.Forms, s.Kind) || s.Kind == "interval" && (s.Minutes < j.MinMinutes || s.Minutes > j.MaxMinutes) || s.Kind != "interval" && !j.permitsCalendar(*s) {
			return "denied"
		}
	}
	return ""
}
