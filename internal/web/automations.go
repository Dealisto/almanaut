package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func automationResource(automations *store.AutomationRepo, hosts *store.HostRepo, controlEnabled bool) resource[domain.Automation] {
	const hostName = "COALESCE((SELECT name FROM hosts WHERE id=e.host_id), '')"
	return resource[domain.Automation]{
		name: "automations", sing: "automation", title: "Automations", heading: "Automation",
		search: []string{"e.name", "e.description", hostName, "e.scheduler_kind", "e.schedule", "e.script_path", "e.notes"},
		query: inventoryQuery("automations", "e.name", "e.name",
			sqlField("Description", "e.description"), sqlField("Host", hostName),
			sqlField("Scheduler", "e.scheduler_kind"), sqlField("Schedule", "e.schedule"),
			sqlField("Enabled", "CASE WHEN e.enabled THEN 'yes' ELSE 'no' END"),
			sqlField("Script path", "e.script_path"), sqlField("Expected interval (minutes)", "e.expected_interval_minutes"),
			sqlField("Alerts", "CASE WHEN e.alerts_enabled THEN 'yes' ELSE 'no' END"),
		),
		repo: automations, parse: parseAutomation,
		label: func(a domain.Automation) string { return a.Name },
		id:    func(a domain.Automation) int64 { return a.ID },
		setID: func(a *domain.Automation, id int64) { a.ID = id },
		notes: func(a domain.Automation) string { return a.Notes },
		fields: func(a domain.Automation) []fieldRow {
			return []fieldRow{
				{"Description", a.Description}, {"Scheduler", a.SchedulerKind}, {"Schedule", a.Schedule},
				{"Enabled", yesNo(a.Enabled)}, {"Script path", a.ScriptPath},
				{"Expected interval (minutes)", strconv.FormatInt(a.ExpectedIntervalMinutes, 10)}, {"Alerts", yesNo(a.AlertsEnabled)},
			}
		},
		children: func(a domain.Automation, cat entityCatalog) (*childrenSection, error) {
			items := []childRef{{Label: "Reported runs and job health", Path: cat.path("automation", a.ID) + "/runs"}}
			if a.HostID != nil {
				host, err := hosts.Get(*a.HostID)
				if err == nil {
					items = append(items, childRef{Label: "Host: " + host.Name, Path: cat.path("host", host.ID)})
				} else if !errors.Is(err, store.ErrNotFound) {
					return nil, err
				}
			}
			section := &childrenSection{Title: "Job details", Items: items}
			if controlEnabled {
				if err := automations.LoadPause(&a); err != nil {
					return nil, err
				}
				section.PauseNotice = automationPauseNotice(a)
			}
			if controlEnabled && (a.SchedulerKind == "systemd" || a.RetainedPause.PairingID != 0) {
				section.ControlPath = cat.path("automation", a.ID) + "/control"
			}
			return section, nil
		},
		loadExtras: func() (map[string]any, error) {
			list, err := hosts.List()
			if err != nil {
				return nil, err
			}
			return map[string]any{"Hosts": list, "Kinds": domain.SchedulerKinds, "MaxInterval": domain.MaxAutomationIntervalMinutes}, nil
		},
		decorateList: func(ctx context.Context, tx *sql.Tx, items []domain.Automation, ids []int64) error {
			latest, err := store.AutomationPageRuns(ctx, tx, ids)
			if err != nil {
				return err
			}
			if controlEnabled {
				if err := store.AutomationPagePauses(ctx, tx, ids, items); err != nil {
					return err
				}
			}
			now := time.Now()
			for i, a := range items {
				items[i].RunState, _ = domain.AutomationRunHealth(a, latest[a.ID], now)
			}
			return nil
		},
		newItem:  domain.Automation{Enabled: true, SchedulerKind: "systemd"},
		listTmpl: "automations.html", formTmpl: "automation_form.html",
	}
}

func parseAutomation(get func(string) string, id int64) domain.Automation {
	var hostID *int64
	if raw := strings.TrimSpace(get("host_id")); raw != "" {
		value, _ := strconv.ParseInt(raw, 10, 64)
		hostID = &value
	}
	interval, _ := strconv.ParseInt(get("expected_interval_minutes"), 10, 64)
	return domain.Automation{
		ID: id, Name: strings.TrimSpace(get("name")), Description: get("description"), HostID: hostID,
		SchedulerKind: get("scheduler_kind"), Schedule: get("schedule"), Enabled: parseFormBool(get("enabled")),
		ScriptPath: get("script_path"), Notes: get("notes"), ExpectedIntervalMinutes: interval,
		AlertsEnabled: parseFormBool(get("alerts_enabled")),
	}
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

// Deleting a host clears its automations' optional reference. Record those
// changes alongside the host deletion, including in bulk operations.
func hostAutomationEffects(automations *store.AutomationRepo, rs resource[domain.Automation]) func(*sql.Tx, *domain.Host, *domain.Host) (mutationEffects, error) {
	return func(tx *sql.Tx, old, next *domain.Host) (mutationEffects, error) {
		if old == nil || next != nil {
			return nil, nil
		}
		before, err := automations.WithTx(tx).ForHost(old.ID)
		if err != nil {
			return nil, fmt.Errorf("load automations for host %d: %w", old.ID, err)
		}
		return recordRelatedUpdates(tx, rs, before), nil
	}
}
