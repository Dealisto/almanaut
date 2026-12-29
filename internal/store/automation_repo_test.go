package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"go.yaml.in/yaml/v3"
)

func TestAutomationMonitoringWindow(t *testing.T) {
	db := newTestDB(t)
	repo := NewAutomationRepo(db)
	a := domain.Automation{Name: "Refresh indexes", SchedulerKind: "systemd", Enabled: true, AlertsEnabled: true, ExpectedIntervalMinutes: 15}
	id, err := repo.Create(a)
	if err != nil {
		t.Fatal(err)
	}
	a.ID = id
	for _, tc := range []struct {
		name                          string
		wasEnabled, alertsWereEnabled bool
		enabled, alertsEnabled        bool
		interval                      int64
		reset                         bool
	}{
		{"documentation", true, true, true, true, 15, false},
		{"disable alerts", true, true, true, false, 15, false},
		{"reactivate alerts", true, false, true, true, 15, true},
		{"pause", true, true, false, true, 15, false},
		{"resume", false, true, true, true, 15, true},
		{"new interval", true, true, true, true, 10080, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const previous = "2020-01-02T03:04:05Z"
			if _, err := db.Exec("UPDATE automations SET monitoring_since=?, enabled=?, alerts_enabled=?, expected_interval_minutes=15 WHERE id=?",
				previous, tc.wasEnabled, tc.alertsWereEnabled, id); err != nil {
				t.Fatal(err)
			}
			next := a
			next.Notes = "Updated note"
			next.Enabled, next.AlertsEnabled, next.ExpectedIntervalMinutes = tc.enabled, tc.alertsEnabled, tc.interval
			next.MonitoringSince = "ignored on writes"
			if err := repo.Update(next); err != nil {
				t.Fatal(err)
			}
			got, err := repo.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			if instant, err := time.Parse(time.RFC3339Nano, got.MonitoringSince); err != nil || instant.Location() != time.UTC || (got.MonitoringSince != previous) != tc.reset {
				t.Fatalf("monitoring_since=%q, want UTC with reset=%t", got.MonitoringSince, tc.reset)
			}
		})
	}
	if err := repo.Delete(id); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
	if err := repo.Update(a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update after delete: %v", err)
	}
}

func TestAutomationSnapshot(t *testing.T) {
	db := newTestDB(t)
	hosts := NewHostRepo(db)
	host, err := hosts.Create(domain.Host{Name: "Worker", Type: "vm"})
	if err != nil {
		t.Fatal(err)
	}
	repo := NewAutomationRepo(db)
	job := domain.Automation{Name: "Refresh indexes", Description: "Rebuild the local index", HostID: &host, SchedulerKind: "cron",
		Schedule: "*/15 * * * *", Enabled: true, ScriptPath: "/opt/jobs/refresh", Notes: "Runs after sync", AlertsEnabled: true, ExpectedIntervalMinutes: 15}
	job.ID, err = repo.Create(job)
	if err != nil {
		t.Fatal(err)
	}
	const oldWindow = "2020-01-02T03:04:05Z"
	if _, err := db.Exec("UPDATE automations SET monitoring_since=? WHERE id=?", oldWindow, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRelationshipRepo(db).Create(domain.Relationship{FromType: "automation", FromID: job.ID, Kind: "runs on", ToType: "host", ToID: host}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Version != snapshotVersion || !reflect.DeepEqual(snap.Automations, []domain.Automation{job}) {
		t.Fatalf("unexpected v%d export: %+v", snap.Version, snap.Automations)
	}
	raw, err := yaml.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), oldWindow) || strings.Contains(string(raw), "monitoring_since") {
		t.Fatal("export includes the monitoring window")
	}
	var decoded Snapshot
	if err := yaml.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := Import(db, decoded); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, got.MonitoringSince); err != nil || got.MonitoringSince == oldWindow {
		t.Fatalf("restored monitoring window %q", got.MonitoringSince)
	}
	got.MonitoringSince = ""
	if !reflect.DeepEqual(got, job) {
		t.Fatalf("restored inventory = %+v, want %+v", got, job)
	}
	rels, err := NewRelationshipRepo(db).List()
	if err != nil || !reflect.DeepEqual(rels, snap.Relationships) {
		t.Fatalf("restored relationships = %+v, error=%v", rels, err)
	}
	missing := host + 1
	decoded.Automations[0].HostID = &missing
	var invalid *ImportValidationError
	if err := Import(db, decoded); !errors.As(err, &invalid) {
		t.Fatalf("invalid host reference should reject import, got %v", err)
	}
	got, err = repo.Get(job.ID)
	if err != nil || got.HostID == nil || *got.HostID != host {
		t.Fatalf("invalid import changed stored record: %+v error=%v", got, err)
	}
	if err := hosts.Delete(host); err != nil {
		t.Fatal(err)
	}
	got, err = repo.Get(job.ID)
	if err != nil || got.HostID != nil {
		t.Fatalf("expected unassigned job after deleting host: %+v error=%v", got, err)
	}
}

func TestAutomationImportFromOlderVersions(t *testing.T) {
	db := newTestDB(t)
	repo := NewAutomationRepo(db)
	for version := 1; version <= 4; version++ {
		if _, err := repo.Create(domain.Automation{Name: "Existing", SchedulerKind: "other"}); err != nil {
			t.Fatal(err)
		}
		input := Snapshot{Version: version}
		if version >= 2 {
			input.HostTypes = domain.DefaultHostTypes()
		}
		if err := Import(db, input); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if count, err := repo.Count(); err != nil || count != 0 {
			t.Fatalf("v%d restored count = %d, error=%v", version, count, err)
		}
	}
}
