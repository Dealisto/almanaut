package web

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestAutomationAttentionPages(t *testing.T) {
	db := newWebTestDB(t)
	cfg := authedTestConfig(db, log.New(io.Discard, "", 0))
	cfg.AutomationControl = true
	h := New(cfg)
	viewer := seedUserAndLogin(t, h, db, "reader", domain.RoleViewer)
	get := func(path string) string {
		t.Helper()
		rec := getWith(t, h, viewer, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	if body := get("/checks"); !strings.Contains(body, "No failed or late automations.") {
		t.Fatal("missing empty automation check")
	}

	now := time.Now().UTC()
	old := now.Add(-2 * time.Hour)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	create := func(name string, enabled bool) int64 {
		t.Helper()
		id, err := store.NewAutomationRepo(db).Create(domain.Automation{
			Name: name, SchedulerKind: "systemd", Enabled: enabled, ExpectedIntervalMinutes: 60,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	report := func(id int64, status string, at time.Time) {
		t.Helper()
		when := at.Format(time.RFC3339Nano)
		start, end := "", when
		if status == "running" {
			start, end = when, ""
		}
		exec(`INSERT INTO automation_runs (automation_id,run_id,status,started_at,completed_at,received_at)
			VALUES (?,?,?,?,?,?)`, id, status, status, start, end, now.Format(time.RFC3339Nano))
	}
	pause := func(id int64, needsObservation bool) {
		t.Helper()
		exec(`INSERT INTO automation_control_grants (automation_id,token_hash,target,observation,needs_observation)
			VALUES (?,?,'test',?,?)`, id, itoa(id), fmt.Sprintf(`{"paused":true,"paused_since":%d}`, old.Unix()), needsObservation)
	}

	failed := create("Failed job", true)
	report(failed, "failed", now)
	pausedFailure := create("Failure during pause", true)
	exec("UPDATE automations SET alerts_enabled=1 WHERE id=?", pausedFailure)
	pause(pausedFailure, false)
	report(pausedFailure, "failed", now)
	missing := create("Missing first report", true)
	exec("UPDATE automations SET monitoring_since=? WHERE id=?", old.Format(time.RFC3339Nano), missing)
	stalled := create("Stalled job", true)
	report(stalled, "running", old)
	pause(stalled, true) // The host must confirm its pause again.
	pausedLate := create("Paused job", true)
	report(pausedLate, "failed", old)
	pause(pausedLate, false)
	report(create("Disabled job", false), "failed", now)
	recovered := create("Recovered job", true)
	report(recovered, "success", now)
	report(recovered, "failed", old) // An out-of-order report must not reopen the failure.
	create("Awaiting first report", true)

	assertGroup := func(body, title string, ids ...int64) {
		t.Helper()
		re := regexp.MustCompile(regexp.QuoteMeta(title) + `(?:</a>)?<span class="attn-count">(\d+)</span></(?:p|h3)>\s*<ul class="attn-list">(.*?)</ul>`)
		match := re.FindStringSubmatch(body)
		if len(match) != 3 || match[1] != fmt.Sprint(len(ids)) {
			t.Fatalf("wrong group count for %q: %v", title, match)
		}
		if links := strings.Count(match[2], "<li>"); links != len(ids) {
			t.Fatalf("%s: got %d links, want %d", title, links, len(ids))
		}
		for _, id := range ids {
			if !strings.Contains(match[2], fmt.Sprintf(`href="/automations/%d"`, id)) {
				t.Errorf("%s: missing job %d in %s", title, id, match[2])
			}
		}
	}
	dashboard := get("/")
	checks := get("/checks")
	for _, page := range []string{dashboard, checks} {
		assertGroup(page, "Failed automations", failed, pausedFailure)
		assertGroup(page, "Late automations", missing, stalled)
	}
	if strings.Count(dashboard, `href="/checks#automation-health"`) != 2 || !strings.Contains(checks, `id="automation-health"`) {
		t.Error("automation groups must link to the checks section")
	}
	// The unlinked jobs also contribute one existing inventory-health category.
	if !strings.Contains(dashboard, "<b>3</b><small>Categories to review") {
		t.Error("overview must count each nonempty category once")
	}
	cfg.AutomationControl = false
	h = New(cfg)
	assertGroup(get("/checks"), "Late automations", missing, stalled, pausedLate)
}
