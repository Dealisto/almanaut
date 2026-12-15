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

func TestDisabledControlRecovery(t *testing.T) {
	for _, state := range []string{"pending", "paused"} {
		t.Run(state, func(t *testing.T) {
			f := newPausePageFixture(t)
			admin := seedUserAndLogin(t, f.handler, f.db, "keeper", domain.RoleAdmin)
			editor := seedUserAndLogin(t, f.handler, f.db, "editor", domain.RoleEditor)
			host, err := store.NewHostRepo(f.db).Create(domain.Host{Name: "Test host", Type: "vm"})
			if err != nil {
				t.Fatal(err)
			}
			// Binding a different host invalidates the original, unprotected pairing.
			if _, err := f.db.Exec("UPDATE automations SET host_id=? WHERE id=?", host, f.id); err != nil {
				t.Fatal(err)
			}
			if err := f.db.QueryRow("INSERT INTO automation_control_grants(automation_id,target,token_hash) VALUES(?,'calendar','fixture-digest') RETURNING id", f.id).Scan(&f.pairing); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if state == "pending" {
				err := store.WithTx(f.db, func(tx *sql.Tx) error {
					return store.ChangeControlTx(t.Context(), tx, store.ControlChange{
						AutomationID: f.id, PairingID: f.pairing, Actor: "keeper", Action: "pause", RequestID: strings.Repeat("c", 32),
					}, now)
				})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				f.poll(t, now, &ctrl.Observation{Paused: true, PausedSince: now.Unix(), TimeZone: "UTC", Schedule: &ctrl.Schedule{Kind: "daily", Hour: 2}})
			}

			cfg := authedTestConfig(f.db, testLogger())
			cfg.AutomationControl = false
			h := New(cfg)
			path := f.path + "/control"
			replacement := func() *httptest.ResponseRecorder {
				asAdmin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r.AddCookie(admin)
					h.ServeHTTP(w, r)
				})
				return uploadImport(t, asAdmin, "version: 1\nhosts: []\n", true)
			}
			for _, record := range []string{f.path, "/hosts/" + itoa(host)} {
				if w := csrfPostRec(t, h, admin, record+"/delete", ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Timer control") {
					t.Fatalf("protected deletion of %s: HTTP %d, missing recovery instructions", record, w.Code)
				}
			}
			if w := replacement(); w.Code >= 500 || !strings.Contains(w.Body.String(), `href="`+path+`"`) {
				t.Errorf("replacement import: HTTP %d, missing recovery link for the blocking timer", w.Code)
			}
			onlyRecovery := func(action string) {
				t.Helper()
				w := getWith(t, h, admin, path+"?action=run_now")
				body := w.Body.String()
				if w.Code != http.StatusOK || !strings.Contains(body, `name="action" value="`+action+`"`) {
					t.Errorf("disabled recovery for %s: HTTP %d, missing %s form", state, w.Code, action)
				}
				for _, text := range []string{`href="?action=`, `href="` + path + "?action=", `value="pair"`, `value="sync_documentation"`, `name="request_id"`} {
					if strings.Contains(body, text) {
						t.Errorf("disabled recovery page offers %s", text)
					}
				}
				detail := getWith(t, h, admin, f.path)
				if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), `href="`+path+`"`) || strings.Contains(detail.Body.String(), path+"?action=") {
					t.Errorf("detail missing a usable recovery link for %s", action)
				}
				if w := getWith(t, h, editor, path); w.Code != http.StatusForbidden {
					t.Errorf("editor GET recovery = %d", w.Code)
				}
				if w := getWith(t, h, editor, f.path); strings.Contains(w.Body.String(), `href="`+path+`"`) {
					t.Error("editor detail offers admin recovery")
				}
			}
			guardedPost := func(action string) *httptest.ResponseRecorder {
				t.Helper()
				form := url.Values{"action": {action}, "confirm": {action}, "pairing_id": {itoa(f.pairing)}, "acknowledge_detach": {"on"}}
				if w := csrfPostRec(t, h, editor, path, form.Encode()); w.Code != http.StatusForbidden {
					t.Errorf("editor %s = %d", action, w.Code)
				}
				r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.AddCookie(admin)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					t.Errorf("%s without CSRF = %d", action, w.Code)
				}
				return csrfPostRec(t, h, admin, path, form.Encode())
			}
			onlyRecovery("revoke")
			for _, action := range []string{"pair", "run_now", "pause", "resume", "reschedule", "sync_documentation"} {
				form := url.Values{"action": {action}, "confirm": {action}, "pairing_id": {itoa(f.pairing)}, "request_id": {strings.Repeat("a", 32)},
					"target": {"test"}, "kind": {"interval"}, "minutes": {"30"}}
				if w := csrfPostRec(t, h, admin, path, form.Encode()); w.Code != http.StatusNotFound {
					t.Errorf("disabled %s = %d, want closed route", action, w.Code)
				}
			}
			if w := automationRunRequest(h, http.MethodPost, "/api/automation-control/poll", "almctl_fixture", strings.NewReader("{}")); w.Code != http.StatusNotFound {
				t.Errorf("disabled helper poll returned %d", w.Code)
			}
			if w := csrfPostRec(t, h, admin, path, "action=revoke&confirm=revoke&pairing_id="+itoa(f.pairing)); w.Code != http.StatusConflict {
				t.Errorf("detach without warning acknowledgement = %d", w.Code)
			}
			w := guardedPost("revoke")
			if w.Code != http.StatusSeeOther {
				t.Fatalf("guarded detach returned %d", w.Code)
			}
			checkRedirect := func(w *httptest.ResponseRecorder) {
				t.Helper()
				to := w.Header().Get("Location")
				if page := getWith(t, h, admin, to); page.Code != http.StatusOK {
					t.Errorf("recovery redirected to %s, HTTP %d", to, page.Code)
				}
			}
			checkRedirect(w)
			if state == "paused" {
				onlyRecovery("clear_pause")
				if w := replacement(); w.Code >= 500 || !strings.Contains(w.Body.String(), "retained pause") || !strings.Contains(w.Body.String(), `href="`+path+`"`) {
					t.Fatalf("replacement import lost the retained pause warning, HTTP %d", w.Code)
				}
				if w := csrfPostRec(t, h, admin, path, "action=clear_pause&pairing_id="+itoa(f.pairing)); w.Code != http.StatusBadRequest {
					t.Errorf("clear without verification = %d", w.Code)
				}
				w := guardedPost("clear_pause")
				if w.Code != http.StatusSeeOther {
					t.Fatalf("guarded clear returned %d", w.Code)
				}
				checkRedirect(w)
			}
			if w := getWith(t, h, admin, path); w.Code != http.StatusNotFound {
				t.Errorf("ordinary control page after recovery = %d", w.Code)
			}
			if w := replacement(); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/data?imported=1" {
				t.Errorf("replacement import after recovery = %d", w.Code)
			}
		})
	}
}

func TestDisabledControlGatesOrdinaryPairing(t *testing.T) {
	f := newPausePageFixture(t)
	admin := seedUserAndLogin(t, f.handler, f.db, "keeper", domain.RoleAdmin)
	h := New(authedTestConfig(f.db, testLogger()))
	path := f.path + "/control"
	if w := getWith(t, h, admin, path); w.Code != http.StatusNotFound {
		t.Errorf("disabled ordinary pairing GET = %d", w.Code)
	}
	if w := getWith(t, h, admin, f.path); strings.Contains(w.Body.String(), `href="`+path+`"`) {
		t.Error("ordinary pairing offers recovery")
	}
	form := "action=revoke&confirm=revoke&acknowledge_detach=on&pairing_id=" + itoa(f.pairing)
	if w := csrfPostRec(t, h, admin, path, form); w.Code != http.StatusNotFound {
		t.Errorf("disabled ordinary pairing revoke = %d", w.Code)
	}
	// A saved marker from an earlier host permits clearing that marker only.
	if _, err := f.db.Exec(`INSERT INTO automation_retained_pauses(grant_id,automation_id,target,host_label,since,observed_at,actor)
		VALUES(?,?,?,?,?,?,?)`, f.pairing+1, f.id, "old", "Test host", 100, 200, "keeper"); err != nil {
		t.Fatal(err)
	}
	w := getWith(t, h, admin, path)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `value="clear_pause"`) || strings.Contains(w.Body.String(), `value="revoke"`) {
		t.Errorf("ordinary pairing alongside a saved marker: HTTP %d, expected only clear", w.Code)
	}
	if w := csrfPostRec(t, h, admin, path, form); w.Code != http.StatusNotFound {
		t.Errorf("saved marker exposed ordinary pairing revoke: %d", w.Code)
	}
	s, err := store.AutomationControlSnapshot(t.Context(), f.db, f.id, time.Now())
	if err != nil || s.PairingID != f.pairing {
		t.Fatalf("ordinary pairing changed: %d, %v", s.PairingID, err)
	}
}
