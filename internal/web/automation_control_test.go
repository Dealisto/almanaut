package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestAutomationControlBrowserAndPoll(t *testing.T) {
	db := newWebTestDB(t)
	var logs bytes.Buffer
	cfg := authedTestConfig(db, log.New(&logs, "", 0))
	h := New(cfg)
	admin := seedUserAndLogin(t, h, db, "operator", domain.RoleAdmin)
	editor := seedUserAndLogin(t, h, db, "editor", domain.RoleEditor)
	reader := seedUserAndLogin(t, h, db, "reader", domain.RoleViewer)
	id, err := store.NewAutomationRepo(db).Create(domain.Automation{Name: "Index refresh", SchedulerKind: "systemd", Schedule: "Daily at 02:00", ScriptPath: "/private/job", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	path := "/automations/" + itoa(id) + "/control"
	const pollPath = "/api/automation-control/poll"
	get := func(cookie *http.Cookie, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	csrf := csrfCookie(get(admin, "/automations").Result().Cookies())
	post := func(cookie *http.Cookie, fields url.Values, withCSRF bool) *httptest.ResponseRecorder {
		if withCSRF {
			fields.Set("csrf_token", csrf.Value)
		} else {
			fields.Del("csrf_token")
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(fields.Encode()))
		r.AddCookie(cookie)
		r.AddCookie(csrf)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	poll := func(token string, body io.Reader, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", pollPath, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.AddCookie(admin) // a valid browser session cannot substitute for this grant
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("poll = %d, want %d: %s", w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	pair := url.Values{"action": {"pair"}, "confirm": {"pair"}, "target": {"nightly"}}
	if w := get(admin, path); w.Code != 404 {
		t.Fatalf("disabled page %d", w.Code)
	}
	poll("", strings.NewReader("{}"), 404)
	cfg.AutomationControl = true
	h = New(cfg)
	for _, c := range []*http.Cookie{editor, reader} {
		if w := get(c, path); w.Code != 403 {
			t.Fatalf("non-admin read %d", w.Code)
		}
		if w := post(c, pair, true); w.Code != 403 {
			t.Fatalf("non-admin pair %d", w.Code)
		}
	}
	if w := post(admin, pair, false); w.Code != 403 {
		t.Fatalf("no CSRF %d", w.Code)
	}
	pair.Set("confirm", "run_now")
	if w := post(admin, pair, true); w.Code != 400 {
		t.Fatalf("wrong confirmation %d", w.Code)
	}
	pair.Set("confirm", "pair")
	if w := get(nil, path); w.Code != 303 {
		t.Fatalf("anonymous read %d", w.Code)
	}
	idCron, err := store.NewAutomationRepo(db).Create(domain.Automation{Name: "Cron job", SchedulerKind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	systemdPath := path
	path = "/automations/" + itoa(idCron) + "/control"
	if w := post(admin, pair, true); w.Code != 400 {
		t.Fatalf("cron pairing %d", w.Code)
	}
	path = systemdPath
	w := post(admin, pair, true)
	token := regexp.MustCompile(`almctl_[A-Za-z0-9_-]{43}`).FindString(w.Body.String())
	if w.Code != 200 || token == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing protected one-time credential (%d)", w.Code)
	}
	if w := post(admin, pair, true); w.Code != 409 || strings.Contains(w.Body.String(), token) {
		t.Fatalf("duplicate pairing %d", w.Code)
	}
	var stored string
	if err := db.QueryRow("SELECT token_hash FROM automation_control_grants").Scan(&stored); err != nil || stored != hashToken(token) {
		t.Fatal("expected only credential digest", err)
	}
	page := get(admin, path).Body.String()
	if strings.Contains(page, token) || !strings.Contains(page, "Helper offline") || !strings.Contains(page, "Persistent calendar timer") {
		t.Fatal("unexpected paired page")
	}
	field := func(name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(page)
		if len(m) != 2 {
			t.Fatalf("missing form field %s", name)
		}
		return m[1]
	}
	grant, reqID := field("pairing_id"), field("request_id")
	for _, action := range []string{"revoke", "pause", "resume", "run_now", "reschedule"} {
		fields := url.Values{"action": {action}, "pairing_id": {grant}, "request_id": {reqID}}
		if w := post(admin, fields, true); w.Code != 400 {
			t.Fatalf("unconfirmed %s: %d", action, w.Code)
		}
		fields.Set("confirm", action)
		if w := post(editor, fields, true); w.Code != 403 {
			t.Fatalf("editor %s: %d", action, w.Code)
		}
		if w := post(admin, fields, false); w.Code != 403 {
			t.Fatalf("missing CSRF %s: %d", action, w.Code)
		}
	}
	for _, p := range []string{"/api/hosts", "/api/automations", "/metrics"} {
		if got := apiGet(t, h, token, p); got != 401 {
			t.Fatalf("control credential at %s = %d", p, got)
		}
	}
	for _, scope := range []domain.Scope{domain.ScopeReadWrite, domain.ScopeAutomationReport, domain.ScopeAgent} {
		generic := mkToken(t, db, string(scope), domain.RoleAdmin, scope)
		poll(generic, strings.NewReader("{}"), 401)
	}
	poll("", strings.NewReader("{}"), 401)
	upload, _ := newAPIToken()
	if _, err := store.EnableAutomationScript(t.Context(), db, id, hashToken(upload)); err != nil {
		t.Fatal(err)
	}
	poll(upload, strings.NewReader("{}"), 401)
	poll(token, strings.NewReader(`{"action":"pause"}`), 400)
	poll(token, strings.NewReader(`{"observed":{}}`), 400)
	poll(token, strings.NewReader(strings.Repeat(" ", ctrl.MaxBody)+"{}"), 413)
	if got := strings.TrimSpace(poll(token, strings.NewReader("{}"), 200)); got != "{}" {
		t.Fatal("unexpected automatic work", got)
	}
	fields := url.Values{"action": {"pause"}, "confirm": {"pause"}, "pairing_id": {grant}, "request_id": {reqID}}
	if w := post(admin, fields, true); w.Code != 303 {
		t.Fatalf("enqueue %d: %s", w.Code, w.Body)
	}
	var reply ctrl.Reply
	raw := poll(token, strings.NewReader("{}"), 200)
	if err := ctrl.Decode([]byte(raw), &reply); err != nil || reply.Request == nil || reply.Request.ID != reqID || reply.Request.Action != "pause" || reply.Request.Target != "nightly" || reply.Request.Validate(time.Now()) != nil {
		t.Fatalf("bad wire reply %s", raw)
	}
	if again := poll(token, strings.NewReader("{}"), 200); again != raw {
		t.Fatal("redelivery changed request")
	}
	for _, secret := range []string{"operator", token, "Index refresh", "/private/job"} {
		if strings.Contains(raw, secret) {
			t.Fatal("private data on wire")
		}
	}
	if s := get(admin, "/automations").Body.String(); strings.Contains(s, "Paused since") {
		t.Fatal("unconfirmed pause in inventory")
	}
	stamp := time.Now().Unix()
	obs := ctrl.Observation{Enabled: true, Paused: true, PausedSince: stamp, TimeZone: "Etc/UTC", Effective: "<private-observation>", LastAt: stamp - 300, Schedule: &ctrl.Schedule{Kind: "daily", Hour: 3}}
	ack := ctrl.Poll{Observed: &obs, Receipt: &ctrl.Receipt{ID: reqID, Code: "applied"}}
	b, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(poll(token, bytes.NewReader(b), 200)); got != "{}" {
		t.Fatal("unexpected work after receipt")
	}
	poll(token, bytes.NewReader(b), 200)
	if w := post(admin, fields, true); w.Code != 303 {
		t.Fatalf("form retry %d", w.Code)
	}
	poll(token, strings.NewReader(fmt.Sprintf(`{"receipt":{"id":%q,"code":"failed"}}`, reqID)), 409)
	h = New(cfg)
	page = get(admin, path).Body.String()
	for _, want := range []string{"Helper online", "&lt;private-observation&gt;", "Paused since " + controlTime(stamp) + " by operator", "differs from the documented schedule", controlTime(obs.LastAt), "Etc/UTC"} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %q on control page", want)
		}
	}
	list := get(reader, "/automations").Body.String()
	for _, want := range []string{`class="badge badge-paused">Paused</span>`, "Paused since <time", `datetime="` + time.Unix(stamp, 0).UTC().Format(time.RFC3339) + `"`, "by operator"} {
		if !strings.Contains(list, want) {
			t.Fatalf("confirmed pause missing %q on inventory list", want)
		}
	}
	history := get(admin, "/history").Body.String()
	for _, want := range []string{"applied", reqID, "operator", "queued", "dispatched"} {
		if !strings.Contains(history, want) {
			t.Fatalf("missing %q in audit", want)
		}
	}
	for _, p := range []string{"/history", "/api/automations", "/export", "/api/search?q=private-observation"} {
		response := get(reader, p)
		if response.Code != 200 {
			t.Fatalf("read %s: %d", p, response.Code)
		}
		body := response.Body.String()
		if strings.Contains(body, token) || strings.Contains(body, stored) || strings.Contains(body, "<private-observation>") || strings.Contains(body, "&lt;private-observation&gt;") {
			t.Fatalf("private observation/credential at %s", p)
		}
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "private-observation") {
		t.Fatal("logged private data")
	}
	fields.Set("request_id", field("request_id"))
	fields.Set("action", "run_now")
	fields.Set("confirm", "run_now")
	if w := post(admin, fields, true); w.Code != 303 {
		t.Fatalf("enqueue run %d", w.Code)
	}
	revoke := url.Values{"action": {"revoke"}, "confirm": {"revoke"}, "pairing_id": {grant}}
	poll(token, &beforeBodyRead{Reader: strings.NewReader("{}"), before: func() {
		if w := post(admin, revoke, true); w.Code != 303 {
			t.Fatalf("revoke %d", w.Code)
		}
	}}, 401)
	poll(token, bytes.NewReader(b), 401)
	if s := get(admin, "/history").Body.String(); !strings.Contains(s, "abandoned") || !strings.Contains(s, "revoke") {
		t.Fatal("missing revocation or abandoned request audit")
	}
	if w := post(admin, pair, true); w.Code != 200 {
		t.Fatalf("re-pair %d", w.Code)
	}
	if w := post(admin, fields, true); w.Code != 409 {
		t.Fatalf("old form reached new pairing: %d", w.Code)
	}
}

func TestAutomationControlScheduleForms(t *testing.T) {
	for _, tc := range []struct{ form, want string }{
		{"kind=interval&minutes=10080", "Every 10080 minutes"},
		{"kind=daily&hour=0&minute=0", "Daily at 00:00"},
		{"kind=weekly&weekdays=7&weekdays=1&hour=1&minute=30", "Mon, Sun at 01:30"},
		{"kind=daily&hour=2", ""},
		{"kind=weekly&hour=2&minute=30", ""},
		{"kind=weekly&weekdays=1&weekdays=1&hour=2&minute=30", ""},
		{"kind=interval&minutes=10081", ""},
		{"kind=interval&minutes=weekly", ""},
	} {
		fields, err := url.ParseQuery(tc.form)
		if err != nil {
			t.Fatal(err)
		}
		s, err := controlSchedule(fields)
		if tc.want == "" {
			if err == nil {
				t.Fatalf("accepted invalid schedule: %s", tc.form)
			}
		} else if err != nil || s.String() != tc.want {
			t.Fatalf("schedule %s: %v %v", tc.form, s, err)
		}
	}
}
