package controlhost

import (
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func sampleJob() Job {
	return Job{Target: "archive", Timer: "archive.timer", Service: "archive.service", TokenFile: "/etc/control/token",
		Actions: []string{"pause", "resume", "run_now", "reschedule"}, Forms: []string{"weekly", "daily", "interval"},
		MinMinutes: 15, MaxMinutes: 1440, CooldownSeconds: 60}
}

func TestRejectAmbiguousOrigins(t *testing.T) {
	for _, s := range []string{"http://localhost", "http://127.1", "http://2130706433", "http://203.0.113.1", "https://user@remote.example", "https://remote.example/api", "https://remote.example?", "https://remote.example/#x", "ftp://127.0.0.1", "http://[::1%25eth0]", "//remote.example", "http://127.0.0.1:/"} {
		if _, err := endpoint(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"https://inventory.example", "http://127.0.0.1:6553", "http://[::1]/"} {
		if _, err := endpoint(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestLocalMappingPolicy(t *testing.T) {
	validate := func(jobs ...Job) error {
		return (Config{ServerURL: "https://inventory.example", Jobs: jobs}).validate()
	}
	j := sampleJob()
	if err := validate(j); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Job){
		"target":     func(j *Job) { j.Target = "../x" },
		"timer":      func(j *Job) { j.Timer = "-archive.timer" },
		"service":    func(j *Job) { j.Service = "x@name.service" },
		"path":       func(j *Job) { j.TokenFile = "/etc/../token" },
		"action":     func(j *Job) { j.Actions = []string{"start"} },
		"forms":      func(j *Job) { j.Forms = []string{"cron"} },
		"cooldown":   func(j *Job) { j.CooldownSeconds = 0 },
		"minutes":    func(j *Job) { j.MinMinutes = j.MaxMinutes + 1 },
		"days":       func(j *Job) { j.AllowedWeekdays = []int{7, 7} },
		"empty days": func(j *Job) { j.AllowedWeekdays = []int{} },
		"window":     func(j *Job) { j.EarliestMinute = new(1439); j.LatestMinute = new(0) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := j
			change(&bad)
			if validate(bad) == nil {
				t.Fatal("invalid mapping accepted")
			}
		})
	}
	for _, field := range []string{"target", "timer", "service", "token"} {
		b := j
		b.Target = "other"
		b.Timer = "other.timer"
		b.Service = "other.service"
		b.TokenFile = "/etc/other-token"
		switch field {
		case "target":
			b.Target = j.Target
		case "timer":
			b.Timer = j.Timer
		case "service":
			b.Service = j.Service
		case "token":
			b.TokenFile = j.TokenFile
		}
		if validate(j, b) == nil {
			t.Errorf("duplicate %s accepted", field)
		}
	}
}

func TestLocalScheduleBounds(t *testing.T) {
	j := sampleJob()
	j.AllowedWeekdays = []int{6, 7}
	j.EarliestMinute = new(120)
	j.LatestMinute = new(240)
	now := time.Unix(5000, 0)
	r := ctrl.Request{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Target: j.Target, Action: "reschedule", IssuedAt: 5000, ExpiresAt: 5050}
	for _, tc := range []struct {
		s  ctrl.Schedule
		ok bool
	}{
		{ctrl.Schedule{Kind: "weekly", Hour: 2, Weekdays: []int{6, 7}}, true},
		{ctrl.Schedule{Kind: "weekly", Hour: 4, Weekdays: []int{7}}, true},
		{ctrl.Schedule{Kind: "weekly", Hour: 4, Minute: 1, Weekdays: []int{6}}, false},
		{ctrl.Schedule{Kind: "weekly", Hour: 1, Minute: 59, Weekdays: []int{6}}, false},
		{ctrl.Schedule{Kind: "weekly", Hour: 3, Weekdays: []int{5, 7}}, false},
		{ctrl.Schedule{Kind: "daily", Hour: 3}, false},
		{ctrl.Schedule{Kind: "interval", Minutes: 15}, true},
		{ctrl.Schedule{Kind: "interval", Minutes: 14}, false},
		{ctrl.Schedule{Kind: "interval", Minutes: 1441}, false},
	} {
		r.Schedule = &tc.s
		if allowed := j.check(r, now) == ""; allowed != tc.ok {
			t.Errorf("%v allowed=%v", tc.s, allowed)
		}
	}
	r.Schedule = &ctrl.Schedule{Kind: "daily", Hour: 3}
	j.AllowedWeekdays = []int{7, 6, 5, 4, 3, 2, 1}
	if j.check(r, now) != "" {
		t.Fatal("daily within seven allowed days refused")
	}
	j.Forms = []string{"weekly"}
	if j.check(r, now) == "" {
		t.Fatal("unauthorized form accepted")
	}
}
