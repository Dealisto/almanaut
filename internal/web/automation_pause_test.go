package web

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

type pausePageFixture struct {
	db          *sql.DB
	handler     http.Handler
	id, pairing int64
	path        string
}

func newPausePageFixture(t *testing.T) pausePageFixture {
	t.Helper()
	db := newWebTestDB(t)
	cfg := authedTestConfig(db, testLogger())
	cfg.AutomationControl = true
	id, err := store.NewAutomationRepo(db).Create(domain.Automation{Name: "Fixture calendar", SchedulerKind: "systemd", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var pairing int64
	if err := db.QueryRow("INSERT INTO automation_control_grants(automation_id,target,token_hash) VALUES(?,'calendar','fixture-digest') RETURNING id", id).Scan(&pairing); err != nil {
		t.Fatal(err)
	}
	return pausePageFixture{db: db, handler: New(cfg), id: id, pairing: pairing, path: "/automations/" + itoa(id)}
}

func (f pausePageFixture) poll(t *testing.T, at time.Time, obs *ctrl.Observation) {
	t.Helper()
	if _, err := store.AcceptControlPoll(t.Context(), f.db, "fixture-digest", ctrl.Poll{Observed: obs}, func() time.Time { return at }); err != nil {
		t.Fatal(err)
	}
}

func TestStaleConfirmedPauseOnInventoryAndControl(t *testing.T) {
	f := newPausePageFixture(t)
	reader := seedUserAndLogin(t, f.handler, f.db, "reader", domain.RoleViewer)
	admin := seedUserAndLogin(t, f.handler, f.db, "owner", domain.RoleAdmin)
	last := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	obs := &ctrl.Observation{Paused: true, PausedSince: last.Add(-time.Hour).Unix(), TimeZone: "UTC"}
	f.poll(t, last, obs)
	f.poll(t, time.Now(), nil)

	check := func(wantStale bool) {
		t.Helper()
		for _, path := range []string{"/automations", f.path, f.path + "/control"} {
			user := reader
			if strings.HasSuffix(path, "/control") {
				user = admin
			}
			page := getWith(t, f.handler, user, path)
			body := strings.ToLower(page.Body.String())
			if page.Code != http.StatusOK || !strings.Contains(body, "paused") {
				t.Errorf("%s: missing confirmed pause, status %d", path, page.Code)
			}
			if strings.Contains(body, "not confirmed since") != wantStale {
				t.Errorf("%s: stale observation notice present=%v, want %v", path, !wantStale, wantStale)
			}
			if wantStale && !strings.Contains(body, strings.ToLower(controlTime(last.Unix()))) && !strings.Contains(body, strings.ToLower(last.Format(time.RFC3339))) {
				t.Errorf("%s: missing last confirmation time %s", path, last)
			}
		}
	}
	check(true)
	f.poll(t, time.Now(), obs)
	check(false)
}

func TestProtectedDetachRequiresSpecificWarning(t *testing.T) {
	for _, pending := range []bool{false, true} {
		state := "paused"
		if pending {
			state = "pending"
		}
		t.Run(state, func(t *testing.T) {
			f := newPausePageFixture(t)
			admin := seedUserAndLogin(t, f.handler, f.db, "owner", domain.RoleAdmin)
			if pending {
				err := store.WithTx(f.db, func(tx *sql.Tx) error {
					return store.ChangeControlTx(t.Context(), tx, store.ControlChange{
						AutomationID: f.id, PairingID: f.pairing, Actor: "owner", Action: "pause", RequestID: strings.Repeat("d", 32),
					}, time.Now())
				})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				f.poll(t, time.Now(), &ctrl.Observation{Paused: true, PausedSince: time.Now().Unix(), TimeZone: "UTC"})
			}
			path := f.path + "/control"
			page := getWith(t, f.handler, admin, path+"?action=revoke")
			body := strings.ToLower(page.Body.String())
			if page.Code != http.StatusOK || !strings.Contains(body, "host") || !strings.Contains(body, "remain paused") || !strings.Contains(body, `name="acknowledge_detach"`) {
				t.Error("missing specific acknowledgement that the host may remain paused")
			}
			form := url.Values{"action": {"revoke"}, "confirm": {"revoke"}, "pairing_id": {itoa(f.pairing)}}
			rec := csrfPostRec(t, f.handler, admin, path, form.Encode())
			if rec.Code != http.StatusBadRequest && rec.Code != http.StatusConflict {
				t.Errorf("ordinary revoke confirmation returned %d, want a warning", rec.Code)
			}
			s, err := store.AutomationControlSnapshot(t.Context(), f.db, f.id, time.Now())
			if err != nil || s.PairingID != f.pairing {
				t.Errorf("protected grant changed before warning acknowledgement: pairing=%d, err=%v", s.PairingID, err)
			}
		})
	}
}

func TestKnownPauseSurvivesAcknowledgedDetachUntilAdminClear(t *testing.T) {
	f := newPausePageFixture(t)
	reader := seedUserAndLogin(t, f.handler, f.db, "reader", domain.RoleViewer)
	operator := seedUserAndLogin(t, f.handler, f.db, "operator", domain.RoleEditor)
	admin := seedUserAndLogin(t, f.handler, f.db, "owner", domain.RoleAdmin)
	now := time.Now().UTC().Truncate(time.Second)
	f.poll(t, now, &ctrl.Observation{Paused: true, PausedSince: now.Add(-time.Hour).Unix(), TimeZone: "UTC"})
	path := f.path + "/control"
	revoke := url.Values{"action": {"revoke"}, "confirm": {"revoke"}, "pairing_id": {itoa(f.pairing)}, "acknowledge_detach": {"on"}}
	for _, role := range []*http.Cookie{reader, operator} {
		if rec := csrfPostRec(t, f.handler, role, path, revoke.Encode()); rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin detach returned %d", rec.Code)
		}
	}
	if rec := csrfPostRec(t, f.handler, admin, path, revoke.Encode()); rec.Code != http.StatusSeeOther {
		t.Fatalf("acknowledged detach returned %d", rec.Code)
	}

	var dbPath string
	if err := f.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&dbPath); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := authedTestConfig(db, testLogger())
	cfg.AutomationControl = true
	h := New(cfg)
	s, err := store.AutomationControlSnapshot(t.Context(), db, f.id, now)
	if err != nil || s.PairingID != 0 {
		t.Fatalf("grant still active after acknowledged detach: pairing=%d, err=%v", s.PairingID, err)
	}
	const retained = "last confirmed pause"
	expectRetained := func(want bool) {
		t.Helper()
		for _, page := range []string{"/automations", f.path} {
			rec := getWith(t, h, reader, page)
			// Cleared evidence must remain in the detail page's change history.
			status, _, _ := strings.Cut(rec.Body.String(), `<div id="activity"`)
			if rec.Code != http.StatusOK || strings.Contains(strings.ToLower(status), retained) != want {
				t.Errorf("%s: retained pause visible=%v, want %v (HTTP %d)", page, !want, want, rec.Code)
			}
		}
	}
	expectRetained(true)
	// The marker records the old host. A later inventory edit cannot discard it.
	job, err := store.NewAutomationRepo(db).Get(f.id)
	if err != nil {
		t.Fatal(err)
	}
	job.SchedulerKind = "cron"
	if err := store.NewAutomationRepo(db).Update(job); err != nil {
		t.Fatal(err)
	}
	expectRetained(true)
	clear := url.Values{"action": {"clear_pause"}, "confirm": {"clear_pause"}, "pairing_id": {itoa(f.pairing)}}
	for _, role := range []*http.Cookie{reader, operator} {
		if rec := csrfPostRec(t, h, role, path, clear.Encode()); rec.Code != http.StatusForbidden {
			t.Errorf("non-admin clear returned %d", rec.Code)
		}
	}
	expectRetained(true)
	if rec := csrfPostRec(t, h, admin, path, clear.Encode()); rec.Code != http.StatusSeeOther {
		t.Errorf("admin clear after scheduler edit returned %d", rec.Code)
	}
	expectRetained(false)
	events, err := store.NewChangelogRepo(db).ListForEntity("automation", f.id)
	if err != nil {
		t.Fatal(err)
	}
	var detach, cleared bool
	for _, event := range events {
		if event.Actor != "owner" {
			continue
		}
		for _, field := range event.Changes {
			detach = detach || strings.Contains(strings.ToLower(field.New), "revoke")
			cleared = cleared || strings.Contains(strings.ToLower(field.Field+" "+field.New), "clear")
		}
	}
	if !detach || !cleared {
		t.Errorf("missing administrator audit: revoke=%v, clear=%v", detach, cleared)
	}
}

func TestProtectedDetachAcrossInventoryRoutes(t *testing.T) {
	for _, route := range []string{"edit", "api", "bulk", "csv import", "csv review", "inventory import", "delete", "host delete"} {
		t.Run(route, func(t *testing.T) {
			f := newPausePageFixture(t)
			host, err := store.NewHostRepo(f.db).Create(domain.Host{Name: "Fixture host", Type: "vm"})
			if err != nil {
				t.Fatal(err)
			}
			if route == "host delete" {
				// Establish this fixture's identity before publishing a pause.
				job, err := store.NewAutomationRepo(f.db).Get(f.id)
				if err != nil {
					t.Fatal(err)
				}
				job.HostID = &host
				if err := store.NewAutomationRepo(f.db).Update(job); err != nil {
					t.Fatal(err)
				}
				if err := f.db.QueryRow("INSERT INTO automation_control_grants(automation_id,target,token_hash) VALUES(?,'calendar','fixture-digest') RETURNING id", f.id).Scan(&f.pairing); err != nil {
					t.Fatal(err)
				}
			}
			admin := seedUserAndLogin(t, f.handler, f.db, "owner", domain.RoleAdmin)
			uploadHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.AddCookie(admin)
				f.handler.ServeHTTP(w, r)
			})
			now := time.Now()
			observePause := func() {
				f.poll(t, now, &ctrl.Observation{Paused: true, PausedSince: now.Unix(), TimeZone: "UTC"})
			}
			csv := "id,name,scheduler_kind,script_path\n" + itoa(f.id) + ",Fixture calendar,systemd,/fixtures/updated\n"
			var preview string
			if route == "csv review" {
				preview = csvReviewToken(t, uploadCSVPreview(t, uploadHandler, "automation", csv, "patch"))
			}
			observePause()
			var response *httptest.ResponseRecorder
			switch route {
			case "edit":
				response = csrfPostRec(t, f.handler, admin, f.path, "name=Fixture+calendar&scheduler_kind=cron")
			case "api":
				token := mkToken(t, f.db, "inventory-fixture", domain.RoleAdmin, domain.ScopeReadWrite)
				response = automationRunRequest(f.handler, http.MethodPut, "/api"+f.path, token, strings.NewReader(`{"name":"Fixture calendar","scheduler_kind":"cron"}`))
			case "bulk":
				response = csrfPostRec(t, f.handler, admin, "/automations/bulk", "ids="+itoa(f.id)+"&action=set-field&field=script_path&value=updated")
			case "csv import":
				response = uploadCSV(t, uploadHandler, "automation", csv)
			case "csv review":
				response = confirmCSVPreview(t, uploadHandler, preview)
			case "inventory import":
				response = uploadImport(t, uploadHandler, "version: 1\nhosts: []\n", true)
			case "delete":
				response = csrfPostRec(t, f.handler, admin, f.path+"/delete", "")
			case "host delete":
				response = csrfPostRec(t, f.handler, admin, "/hosts/"+itoa(host)+"/delete", "")
			}
			if response.Code >= 500 || !strings.Contains(strings.ToLower(response.Body.String()), "detach") {
				t.Errorf("protected mutation needs an actionable detach warning (HTTP %d)", response.Code)
			}
			s, err := store.AutomationControlSnapshot(t.Context(), f.db, f.id, now)
			if err != nil || s.PairingID != f.pairing || s.Observed == nil || !s.Observed.Paused {
				t.Errorf("protected pause or pairing changed, pairing=%d err=%v", s.PairingID, err)
			}
		})
	}
}

func TestUnconfirmedPauseAfterDeliveredChange(t *testing.T) {
	for _, outcome := range []string{"timed_out", "authorization_lost_after_delivery"} {
		t.Run(outcome, func(t *testing.T) {
			f := newPausePageFixture(t)
			admin := seedUserAndLogin(t, f.handler, f.db, "reviewer", domain.RoleAdmin)
			seedUserAndLogin(t, f.handler, f.db, "issuer", domain.RoleAdmin)
			now := time.Now().UTC().Truncate(time.Second)
			last := now.Add(-72 * time.Hour)
			if _, err := f.db.Exec("UPDATE automations SET expected_interval_minutes=60, alerts_enabled=1, monitoring_since=? WHERE id=?", last.Format(time.RFC3339), f.id); err != nil {
				t.Fatal(err)
			}
			f.poll(t, last, &ctrl.Observation{Paused: true, PausedSince: last.Add(-time.Hour).Unix(), TimeZone: "UTC"})
			err := store.WithTx(f.db, func(tx *sql.Tx) error {
				return store.ChangeControlTx(t.Context(), tx, store.ControlChange{
					AutomationID: f.id, PairingID: f.pairing, Actor: "issuer", Action: "resume", RequestID: strings.Repeat("b", 32),
				}, last)
			})
			if err != nil {
				t.Fatal(err)
			}
			f.poll(t, last, nil)
			if outcome == "authorization_lost_after_delivery" {
				if _, err := f.db.Exec("UPDATE users SET role='viewer' WHERE username='issuer'"); err != nil {
					t.Fatal(err)
				}
				f.poll(t, last.Add(time.Second), nil)
			}
			f.poll(t, now, nil)
			s, err := store.AutomationControlSnapshot(t.Context(), f.db, f.id, now)
			if err != nil || len(s.Recent) != 1 || s.Recent[0].State != outcome || !s.NeedsObservation {
				t.Fatalf("unexpected request outcome: %v, %v", s.Recent, err)
			}
			page := func(path string) string {
				t.Helper()
				w := getWith(t, f.handler, admin, path)
				if w.Code != http.StatusOK {
					t.Fatalf("GET %s: %d", path, w.Code)
				}
				return w.Body.String()
			}
			for _, path := range []string{"/automations?status=paused", "/automations?status=late", f.path, f.path + "/control"} {
				body := page(path)
				if !strings.Contains(body, "Paused, not confirmed since") || !strings.Contains(body, `datetime="`+last.Format(time.RFC3339)+`"`) {
					t.Errorf("GET %s lost the last confirmed pause or its timestamp", path)
				}
			}
			checkAttention := func(group string) {
				t.Helper()
				for _, path := range []string{"/", "/checks"} {
					body := page(path)
					for _, title := range []string{group, "Silent automation helpers"} {
						_, after, found := strings.Cut(body, title)
						items, _, _ := strings.Cut(after, "</ul>")
						if !found || !strings.Contains(items, `href="`+f.path+`"`) {
							t.Errorf("GET %s missing %s link to %s", path, title, f.path)
						}
					}
					if path == "/" && !strings.Contains(body, `href="/checks#automation-health">Silent automation helpers</a>`) {
						t.Error("dashboard missing helper-silence link to checks")
					}
				}
			}
			checkAttention("Late automations")
			err = store.WithTx(f.db, func(tx *sql.Tx) error {
				_, _, err := store.NewBackupRunRepo(f.db).RecordAutomationTx(tx, domain.BackupRun{AutomationID: f.id, RunID: "reported-failure", Status: "failed", CompletedAt: now.Format(time.RFC3339)}, now)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			checkAttention("Failed automations")
			if body := page("/automations?status=failed"); !strings.Contains(body, "Paused, not confirmed since") || !strings.Contains(body, ">Failed</span>") {
				t.Error("failed run and last known pause must both be visible")
			}
			f.poll(t, now, &ctrl.Observation{Enabled: true, TimeZone: "UTC"})
			if strings.Contains(page("/checks"), "Silent automation helpers") || strings.Contains(page(f.path), "Paused, not confirmed since") {
				t.Error("fresh active observation did not clear pause and silence")
			}
		})
	}
}
