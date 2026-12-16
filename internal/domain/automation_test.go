package domain

import "testing"

func TestAutomationValidation(t *testing.T) {
	host := int64(1)
	job := Automation{Name: "Refresh indexes", HostID: &host, Schedule: "@reboot"}
	for _, kind := range []string{"systemd", "cron", "proxmox", "other"} {
		job.SchedulerKind = kind
		for _, interval := range []int64{0, 1, 15, 10080, MaxAutomationIntervalMinutes} {
			job.ExpectedIntervalMinutes = interval
			if err := job.Validate(); err != nil {
				t.Fatalf("%s interval %d: %v", kind, interval, err)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*Automation)
	}{
		{"blank name", func(a *Automation) { a.Name = " " }},
		{"unknown scheduler", func(a *Automation) { a.SchedulerKind = "unknown" }},
		{"zero host", func(a *Automation) { a.HostID = new(int64) }},
		{"negative interval", func(a *Automation) { a.ExpectedIntervalMinutes = -1 }},
		{"excessive interval", func(a *Automation) { a.ExpectedIntervalMinutes = MaxAutomationIntervalMinutes + 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := job
			tc.change(&a)
			if a.Validate() == nil {
				t.Fatalf("accepted invalid automation: %+v", a)
			}
		})
	}
}
