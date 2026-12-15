package web

import (
	"bytes"
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
	"github.com/Dealisto/almanaut/internal/webhook"
)

func TestAutomationCatalogFields(t *testing.T) {
	rs := automationResource(nil, nil, false)
	fields := []string{"id", "name", "description", "host_id", "scheduler_kind", "schedule", "script_path", "notes", "enabled", "alerts_enabled", "expected_interval_minutes"}
	csv := csvFields(rs.newItem)
	schema := rs.apiResource().Schema.Properties
	if len(csv) != len(fields) || len(schema.keys) != len(fields)+1 || schema.vals["custom_fields"] == nil {
		t.Fatalf("unexpected CSV or OpenAPI fields: %v / %v", csv, schema.keys)
	}
	for _, key := range fields {
		if !csv[key] || schema.vals[key] == nil {
			t.Errorf("missing catalog field %q", key)
		}
	}
	if !schema.vals["host_id"].Nullable || slices.Contains(rs.stringFields(), "monitoring_since") {
		t.Fatal("incorrect nullable host or runtime bulk field")
	}

	host := int64(7)
	current := domain.Automation{ID: 4, Name: "Refresh", HostID: &host, Enabled: true, AlertsEnabled: true, ExpectedIntervalMinutes: 15, SchedulerKind: "cron", Schedule: "*/15 * * * *"}
	patched, err := rs.csvPreviewItem(csvInputRecord{ID: current.ID, Fields: map[string]string{"notes": "Updated"}}, current, csvPatch)
	want := current
	want.Notes = "Updated"
	if err != nil || !reflect.DeepEqual(patched, want) {
		t.Fatalf("CSV patch = %+v, error=%v", patched, err)
	}
	cleared, err := rs.csvPreviewItem(csvInputRecord{ID: current.ID, Fields: map[string]string{"host_id": "", "alerts_enabled": "false"}}, current, csvPatch)
	if err != nil || cleared.HostID != nil || cleared.AlertsEnabled {
		t.Fatalf("CSV clear = %+v, error=%v", cleared, err)
	}
}

func TestAutomationCatalogUnlinksHostWithHistory(t *testing.T) {
	db := newWebTestDB(t)
	hosts, jobs := store.NewHostRepo(db), store.NewAutomationRepo(db)
	d := handlerDeps{db: db, changelog: store.NewChangelogRepo(db), webhooks: webhook.Noop{}}
	host := domain.Host{Name: "Worker", Type: "vm"}
	var err error
	host.ID, err = hosts.Create(host)
	if err != nil {
		t.Fatal(err)
	}
	rs := automationResource(jobs, hosts, false)
	id, err := jobs.Create(domain.Automation{Name: "Refresh", HostID: &host.ID, SchedulerKind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	var events []webhook.Event
	err = store.WithTx(db, func(tx *sql.Tx) error {
		record, err := hostAutomationEffects(jobs, rs)(tx, &host, nil)
		if err != nil {
			return err
		}
		if err := hosts.DeleteTx(tx, host.ID); err != nil {
			return err
		}
		return record.apply(d, "operator", &events)
	})
	if err != nil {
		t.Fatal(err)
	}
	history, err := d.changelog.ListForEntity("automation", id)
	want := []domain.FieldChange{{Field: "host_id", Old: itoa(host.ID)}}
	if err != nil || len(history) != 1 || history[0].Actor != "operator" || !reflect.DeepEqual(history[0].Changes, want) {
		t.Fatalf("host unlink history=%+v error=%v", history, err)
	}
	if len(events) != 1 || events[0].ID != id || events[0].Type != "automation" || events[0].Action != webhook.ActionUpdated || bytes.Contains(events[0].Data, []byte("monitoring_since")) {
		t.Fatalf("unexpected host unlink events: %+v", events)
	}
}

func TestAutomationCatalogForm(t *testing.T) {
	id := int64(19)
	rs := automationResource(nil, nil, false)
	for _, tc := range []struct {
		name   string
		hostID *int64
		hosts  []domain.Host
		want   string
	}{
		{"unassigned", nil, nil, `<option value="">None</option>`},
		{"assigned", &id, []domain.Host{{ID: id, Name: "Worker <2>"}}, `<option value="19" selected>Worker &lt;2&gt;</option>`},
		{"removed during edit", &id, nil, `<option value="19" selected>host:19 (unavailable)</option>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := rs.newItem
			item.HostID = tc.hostID
			item.ExpectedIntervalMinutes = 10080
			d := formData[domain.Automation]{Item: item, Extras: map[string]any{"Hosts": tc.hosts, "Kinds": domain.SchedulerKinds, "MaxInterval": domain.MaxAutomationIntervalMinutes}}
			var buf bytes.Buffer
			form, err := pages[rs.formTmpl].Clone()
			if err != nil {
				t.Fatal(err)
			}
			if err := form.ExecuteTemplate(&buf, "content", d); err != nil {
				t.Fatal(err)
			}
			for _, expected := range []string{tc.want, `value="10080"`, `value="systemd" selected`, `name="enabled" checked`} {
				if !strings.Contains(buf.String(), expected) {
					t.Fatalf("form missing %q: %s", expected, buf.String())
				}
			}
		})
	}
}
