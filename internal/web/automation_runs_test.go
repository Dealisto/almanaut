package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func automationRunFixture(t *testing.T, db *sql.DB) string {
	t.Helper()
	id, err := store.NewAutomationRepo(db).Create(domain.Automation{Name: "Rotate files", SchedulerKind: "cron", Schedule: "@daily", Notes: "private fixture metadata"})
	if err != nil {
		t.Fatal(err)
	}
	return "/api/automations/" + itoa(id) + "/runs"
}

func automationRunRequest(h http.Handler, method, path, token string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAutomationRunReportLifecycle(t *testing.T) {
	h, db, events := newTestServerWHDB(t)
	path := automationRunFixture(t, db)
	token := mkToken(t, db, "reporter", domain.RoleEditor, domain.ScopeAutomationReport)
	start := `{"run_id":"<job>","status":"running","started_at":"2025-03-08T12:00:00+01:00"}`
	end := `{"run_id":"<job>","status":"success","completed_at":"2025-03-08T11:05:00Z"}`
	post := func(body string, want int) string {
		t.Helper()
		rec := automationRunRequest(h, "POST", path, token, strings.NewReader(body))
		if rec.Code != want {
			t.Fatalf("POST %s: %d want %d: %s", body, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	first := post(start, 201)
	if post(strings.Replace(start, "12:00:00+01:00", "11:00:00Z", 1), 200) != first {
		t.Fatal("start retry changed response")
	}
	post(strings.Replace(start, "12:00:00", "12:01:00", 1), 409)
	post(strings.Replace(end, "11:05:00", "10:59:59", 1), 409)
	final := post(end, 200)
	if post(start, 200) != final || post(end, 200) != final {
		t.Fatal("delayed retry regressed the final state")
	}
	post(strings.Replace(end, "success", "failed", 1), 409)
	got := getJSONResp(t, h, path)
	if got.Code != 200 || got.Body.String() != "["+final+"]" {
		t.Fatalf("list=%d %s", got.Code, got.Body)
	}
	var report map[string]string
	if err := json.Unmarshal([]byte(final), &report); err != nil || len(report) != 4 || report["status"] != "success" || report["started_at"] != "2025-03-08T11:00:00.000000000Z" {
		t.Fatalf("wire=%+v err=%v", report, err)
	}
	history, err := store.NewChangelogRepo(db).ListRecent(10)
	if err != nil || len(history) != 2 || len(events.all()) != 2 || history[0].Actor != "reporter" {
		t.Fatalf("history=%+v events=%+v err=%v", history, events.all(), err)
	}
	for _, event := range events.all() {
		if strings.Contains(string(event.Data), "private fixture metadata") {
			t.Fatalf("inventory included in report event: %s", event.Data)
		}
	}
	page := getBody(t, h, strings.TrimPrefix(path, "/api"))
	if !strings.Contains(page, "&lt;job&gt;") || strings.Contains(page, "<job>") || !strings.Contains(page, "success") {
		t.Fatal("run page missing escaped result")
	}
	// Terminal-only reports are valid even if network delivery reorders them.
	end = strings.ReplaceAll(end, "<job>", "next")
	start = strings.ReplaceAll(start, "<job>", "next")
	final = post(end, 201)
	if post(start, 200) != final {
		t.Fatal("delayed start changed terminal-only evidence")
	}
}

func TestAutomationRunReportAuthorization(t *testing.T) {
	db := newWebTestDB(t)
	h := newAuthedTestHandler(t, db)
	path := automationRunFixture(t, db)
	body := `{"run_id":"job","status":"running","started_at":"2025-03-08T12:00:00Z"}`
	if rec := automationRunRequest(h, "POST", path, "", strings.NewReader(body)); rec.Code != 401 {
		t.Fatalf("anonymous=%d", rec.Code)
	}
	for _, tc := range []struct {
		name  string
		role  domain.Role
		scope domain.Scope
		want  int
	}{
		{"viewer", domain.RoleViewer, domain.ScopeAutomationReport, 403}, {"readonly", domain.RoleEditor, domain.ScopeReadOnly, 403},
		{"agent", domain.RoleAdmin, domain.ScopeAgent, 403}, {"editor", domain.RoleEditor, domain.ScopeAutomationReport, 201},
		{"writer", domain.RoleEditor, domain.ScopeReadWrite, 200},
	} {
		token := mkToken(t, db, tc.name, tc.role, tc.scope)
		if rec := automationRunRequest(h, "POST", path, token, strings.NewReader(body)); rec.Code != tc.want {
			t.Fatalf("%s=%d want %d: %s", tc.name, rec.Code, tc.want, rec.Body)
		}
		if tc.name == "editor" {
			for _, target := range []struct{ method, path string }{{"GET", path}, {"GET", "/api/automations"}, {"GET", "/api/hosts"}, {"POST", "/api/hosts"}, {"POST", "/api/agent/report"}, {"POST", "/api/backups/1/runs"}, {"GET", "/metrics"}} {
				if rec := automationRunRequest(h, target.method, target.path, token, nil); rec.Code != 403 {
					t.Errorf("report token: %s %s=%d", target.method, target.path, rec.Code)
				}
			}
		}
	}
}

func TestAutomationRunReportRevalidates(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		status      int
	}{
		{"revoked", "DELETE FROM api_tokens", 401},
		{"expired", "UPDATE api_tokens SET expires_at='2000-01-01T00:00:00Z'", 401},
		{"demoted", "UPDATE users SET role='viewer'", 403},
		{"scope changed", "UPDATE api_tokens SET scope='read-only'", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, db, token := agentServer(t, domain.ScopeAutomationReport)
			path := automationRunFixture(t, db)
			body := &beforeBodyRead{Reader: strings.NewReader(`{"run_id":"first","status":"success","completed_at":"2025-01-01T00:00:00Z"}`), before: func() {
				if _, err := db.Exec(tc.query); err != nil {
					t.Fatal(err)
				}
			}}
			rec := automationRunRequest(h, "POST", path, token, body)
			runs, err := store.NewBackupRunRepo(db).LatestByAutomation(context.Background())
			if rec.Code != tc.status || err != nil || len(runs) != 0 {
				t.Fatalf("response=%d evidence=%+v err=%v", rec.Code, runs, err)
			}
			history, err := store.NewChangelogRepo(db).ListRecent(10)
			if err != nil || len(history) != 0 {
				t.Fatalf("history=%+v err=%v", history, err)
			}
		})
	}
}

func TestAutomationRunReportBoundaries(t *testing.T) {
	h, db, dispatcher := newOutboxWebServer(t, 1)
	path := automationRunFixture(t, db)
	token := mkToken(t, db, "limited", domain.RoleEditor, domain.ScopeAutomationReport)
	base := `{"run_id":"one","status":"running","started_at":"2025-01-01T00:00:00Z"}`
	if rec := automationRunRequest(h, "POST", path, "", strings.NewReader(base)); rec.Code != 401 {
		t.Fatalf("public inventory accepted anonymous report: %d", rec.Code)
	}
	for _, field := range []string{"message", "stdout", "stderr", "script", "size_bytes", "duration_seconds", "id", "automation_id", "received_at"} {
		body := strings.TrimSuffix(base, "}") + `,"` + field + `":"secret sentinel"}`
		rec := automationRunRequest(h, "POST", path, token, strings.NewReader(body))
		if rec.Code != 400 || strings.Contains(rec.Body.String(), "sentinel") {
			t.Errorf("field=%s response=%d %s", field, rec.Code, rec.Body)
		}
	}
	for _, bad := range []struct {
		body   string
		status int
	}{
		{base + " {}", 400},
		{strings.Replace(base, "started_at", "Started_At", 1), 400},
		{strings.TrimSuffix(base, "}") + `,"status":"running"}`, 400},
		{strings.TrimSuffix(base, "}") + `,"completed_at":null}`, 400},
		{strings.Repeat(" ", 16<<10) + base, 413},
		{`null`, 400},
	} {
		if rec := automationRunRequest(h, "POST", path, token, strings.NewReader(bad.body)); rec.Code != bad.status {
			t.Fatalf("bad report=%d want %d", rec.Code, bad.status)
		}
	}
	if rec := automationRunRequest(h, "POST", path, token, strings.NewReader(base)); rec.Code != 201 {
		t.Fatalf("start=%d %s", rec.Code, rec.Body)
	}
	terminal := `{"run_id":"one","status":"failed","completed_at":"2025-01-01T00:01:00Z"}`
	if rec := automationRunRequest(h, "POST", path, token, strings.NewReader(terminal)); rec.Code != 503 {
		t.Fatalf("queue=%d %s", rec.Code, rec.Body)
	}
	list, err := store.NewBackupRunRepo(db).LatestByAutomation(context.Background())
	if err != nil || len(list) != 1 || len(dispatcher.all()) != 1 {
		t.Fatalf("list=%+v events=%+v err=%v", list, dispatcher.all(), err)
	}
	for _, run := range list {
		if run.Status != "running" {
			t.Fatalf("rolled-back completion persisted: %+v", run)
		}
	}
	history, err := store.NewChangelogRepo(db).ListRecent(10)
	if err != nil || len(history) != 1 {
		t.Fatalf("history=%+v err=%v", history, err)
	}
}
