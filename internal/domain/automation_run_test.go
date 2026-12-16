package domain

import (
	"testing"
	"time"
)

func TestAutomationRunHealth(t *testing.T) {
	// The clocks move forward during this two-minute interval.
	since := "2026-03-08T01:59:00-05:00"
	deadline, err := time.Parse(time.RFC3339, "2026-03-08T03:01:00-04:00")
	if err != nil {
		t.Fatal(err)
	}
	a := Automation{Enabled: true, ExpectedIntervalMinutes: 2, MonitoringSince: since}
	for _, tc := range []struct {
		run                       *BackupRun
		atDeadline, afterDeadline string
	}{
		{nil, "never", "late"},
		{&BackupRun{Status: "running", StartedAt: since}, "running", "late"},
		{&BackupRun{Status: "success", CompletedAt: since}, "success", "late"},
		{&BackupRun{Status: "failed", CompletedAt: since}, "failed", "late"},
	} {
		if got, _ := AutomationRunHealth(a, tc.run, deadline); got != tc.atDeadline {
			t.Errorf("at deadline: got %s want %s", got, tc.atDeadline)
		}
		if got, _ := AutomationRunHealth(a, tc.run, deadline.Add(time.Nanosecond)); got != tc.afterDeadline {
			t.Errorf("after deadline: got %s want %s", got, tc.afterDeadline)
		}
	}
	// An old run received immediately after registration is already overdue.
	a.MonitoringSince = deadline.Format(time.RFC3339)
	stalled := &BackupRun{Status: "running", StartedAt: since}
	if state, _ := AutomationRunHealth(a, stalled, deadline.Add(time.Second)); state != "late" {
		t.Fatal(state)
	}
	a.Enabled = false
	if state, _ := AutomationRunHealth(a, nil, deadline.Add(time.Hour)); state != "never" {
		t.Fatal(state)
	}
}

func TestNormalizeAutomationRun(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, "2026-01-15T12:00:00Z")
	valid := BackupRun{RunID: "job-1", Status: "running", StartedAt: "2026-01-15T08:00:00.1234-04:00"}
	run, err := NormalizeAutomationRun(valid, now)
	if err != nil || run.StartedAt != "2026-01-15T12:00:00.123400000Z" {
		t.Fatalf("normalized=%+v err=%v", run, err)
	}
	for _, mutate := range []func(*BackupRun){
		func(r *BackupRun) { r.StartedAt = "" },
		func(r *BackupRun) { r.StartedAt = "2026-01-15T12:05:00.000000001Z" },
		func(r *BackupRun) { r.CompletedAt = r.StartedAt },
		func(r *BackupRun) { r.Status = "pending" },
		func(r *BackupRun) { r.Status = "success" },
		func(r *BackupRun) { r.Status = "failed"; r.CompletedAt = "2026-01-15T11:59:00Z" },
		func(r *BackupRun) { r.Message = "output" },
	} {
		run := valid
		mutate(&run)
		if _, err := NormalizeAutomationRun(run, now); err == nil {
			t.Errorf("accepted invalid report %+v", run)
		}
	}
}
