package web

import (
	"database/sql"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestAutomationListPriorityFilterAndPermissions(t *testing.T) {
	db := newWebTestDB(t)
	cfg := authedTestConfig(db, testLogger())
	cfg.AutomationControl = true
	h := New(cfg)
	reader := seedUserAndLogin(t, h, db, "reader", domain.RoleViewer)
	editor := seedUserAndLogin(t, h, db, "editor", domain.RoleEditor)
	jobs, runs := store.NewAutomationRepo(db), store.NewBackupRunRepo(db)
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-2 * time.Hour).Format(time.RFC3339)
	add := func(name, state string, interval int64, paused bool) int64 {
		t.Helper()
		id, err := jobs.Create(domain.Automation{Name: name, Notes: "night shift", SchedulerKind: "systemd", Enabled: true, ExpectedIntervalMinutes: interval})
		if err != nil {
			t.Fatal(err)
		}
		if state != "" {
			run := domain.BackupRun{AutomationID: id, RunID: "latest", Status: state}
			if state == "running" {
				run.StartedAt = recent
			} else {
				run.CompletedAt = recent
			}
			if err := store.WithTx(db, func(tx *sql.Tx) error {
				_, _, err := runs.RecordAutomationTx(tx, run, now)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if paused {
			observation := fmt.Sprintf(`{"paused":true,"paused_since":%d,"effective":"private-host-observation"}`, now.Unix())
			_, err := db.Exec(`INSERT INTO automation_control_grants (automation_id,token_hash,target,observation)
				VALUES (?,?,?,?)`, id, "digest-"+itoa(id), "private-target", observation)
			if err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	add("A waiting", "", 0, false)
	add("B running", "running", 0, false)
	add("C succeeded", "success", 0, false)
	add("D idle", "success", 1, true)
	add("E overdue", "running", 1, false)
	add("X check", "failed", 0, true)
	y := add("Y check", "failed", 0, false)
	add("Z check", "failed", 0, false)

	// Delayed delivery of an earlier successful run must not hide a failure.
	if err := store.WithTx(db, func(tx *sql.Tx) error {
		_, _, err := runs.RecordAutomationTx(tx, domain.BackupRun{AutomationID: y, RunID: "earlier", Status: "success", CompletedAt: now.Add(-24 * time.Hour).Format(time.RFC3339)}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	record := regexp.MustCompile(`<a href="/automations/[0-9]+(?:\?[^"]*)?">([^<]+)</a>`)
	readPage := func(query string, total int, names ...string) string {
		t.Helper()
		w := getWith(t, h, reader, "/automations?"+query)
		if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != strconv.Itoa(total) {
			t.Fatalf("list %q: HTTP %d, total %q", query, w.Code, w.Header().Get("X-Total-Count"))
		}
		body := w.Body.String()
		var got []string
		for _, m := range record.FindAllStringSubmatch(body, -1) {
			got = append(got, m[1])
		}
		if !slices.Equal(got, names) {
			t.Fatalf("list %q: rows %q, want %q", query, got, names)
		}
		for _, forbidden := range []string{"private-host-observation", "private-target", `id="bulkform"`, ">Edit</a>", ">Delete</button>", "+ New automation"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("reader saw %q", forbidden)
			}
		}
		return body
	}
	readPage("per_page=2", 8, "X check", "Y check")
	readPage("per_page=2&page=2", 8, "Z check", "E overdue")
	readPage("per_page=2&page=3", 8, "D idle", "A waiting")
	readPage("per_page=2&page=4", 8, "B running", "C succeeded")
	for _, tc := range []struct{ status, name, label string }{
		{"late", "E overdue", "Late"}, {"never", "A waiting", "Never reported"},
		{"running", "B running", "Running"}, {"success", "C succeeded", "Success"},
	} {
		body := readPage("status="+tc.status, 1, tc.name)
		if !strings.Contains(body, ">"+tc.label+"</span>") {
			t.Errorf("missing %s badge for %s", tc.label, tc.name)
		}
	}
	paused := readPage("status=paused", 2, "X check", "D idle")
	if strings.Contains(paused, "<td>Yes</td>") || !strings.Contains(paused, `badge-paused">Paused</span>`) {
		t.Error("paused jobs must show their confirmed state in the list")
	}

	filter := "q=night+shift&status=failed&per_page=1"
	body := readPage(filter+"&page=2", 3, "Y check")
	returnTo := "/automations?page=2&per_page=1&q=night+shift&status=failed"
	for _, want := range []string{
		`<option value="failed" selected>Failed</option>`,
		`/automations?page=3&per_page=1&q=night+shift&status=failed`,
		"?return_to=" + url.QueryEscape(returnTo),
		">Last run</th>", `datetime="` + recent + `"`, "2 h ago", "badge-warn",
	} {
		if !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("filtered page missing %q", want)
		}
	}
	readPage("status=failed&q=Y+check", 1, "Y check")
	readPage("q=never+reported", 1, "A waiting")
	readPage("q=paused", 2, "X check", "D idle")
	readPage("sort=Name&dir=asc&per_page=1", 8, "A waiting")
	if body := readPage("status=late&page=3", 1); !strings.Contains(body, "No records on this page.") {
		t.Error("out-of-range page lost its matching total")
	}
	if body := readPage("status=failed&q=waiting", 0); !strings.Contains(body, "No matching records.") || strings.Contains(body, "reporting guide") {
		t.Error("filtered results displayed the onboarding state")
	}
	if w := getWith(t, h, editor, "/automations?"+filter); w.Code != 200 || !strings.Contains(w.Body.String(), `id="bulkform"`) || !strings.Contains(w.Body.String(), "+ New automation") {
		t.Error("missing writer controls on filtered list")
	}
	cfg.AutomationControl = false
	h = New(cfg)
	readPage("status=paused", 0)
	readPage("status=late", 2, "D idle", "E overdue")
}

func TestAutomationListEmptyReportingGuide(t *testing.T) {
	db := newWebTestDB(t)
	h := newAuthedTestHandler(t, db)
	reader := seedUserAndLogin(t, h, db, "reader", domain.RoleViewer)
	body := getWith(t, h, reader, "/automations").Body.String()
	if !strings.Contains(body, "Automations track scheduled jobs on your hosts") || strings.Contains(body, "Add an automation") {
		t.Fatal("missing reader onboarding or an inappropriate create link")
	}
	link := regexp.MustCompile(`href="([^"]+)">reporting guide</a>`).FindStringSubmatch(body)
	if link == nil {
		t.Fatal("empty list has no reporting guide link")
	}
	target, err := url.Parse(link[1])
	if err != nil || target.IsAbs() || target.Fragment == "" {
		t.Fatalf("invalid in-app reporting guide link %q", link[1])
	}
	guide := getWith(t, h, reader, target.Path)
	for _, want := range []string{`id="` + target.Fragment + `"`, "automation-report", "POST /api/automations/{id}/runs", "completed_at"} {
		if guide.Code != 200 || !strings.Contains(guide.Body.String(), want) {
			t.Fatalf("reporting guide returned HTTP %d, missing %q", guide.Code, want)
		}
	}
}
