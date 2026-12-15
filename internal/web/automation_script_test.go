package web

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestPrivateScriptConsentVisibilityAndRevocation(t *testing.T) {
	db := newWebTestDB(t)
	var logs bytes.Buffer
	h := newAuthedTestHandlerWithLogger(t, db, log.New(&logs, "", 0))
	admin := seedUserAndLogin(t, h, db, "owner", domain.RoleAdmin)
	editor := seedUserAndLogin(t, h, db, "editor", domain.RoleEditor)
	viewer := seedUserAndLogin(t, h, db, "reader", domain.RoleViewer)
	id, err := store.NewAutomationRepo(db).Create(domain.Automation{Name: "Inventory refresh", SchedulerKind: "cron", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/automations/%d/script", id)
	get := func(c *http.Cookie, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	post := func(c *http.Cookie, action string, consent bool) *httptest.ResponseRecorder {
		t.Helper()
		token := csrfCookie(get(c, path).Result().Cookies())
		v := url.Values{"action": {action}, "csrf_token": {token.Value}}
		if consent {
			v.Set("acknowledge", "yes")
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(c)
		r.AddCookie(token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, c := range []*http.Cookie{editor, viewer} {
		if w := get(c, path); w.Code != 403 {
			t.Fatalf("role read status %d", w.Code)
		}
		if w := post(c, "enable", true); w.Code != 403 {
			t.Fatalf("role enable status %d", w.Code)
		}
	}
	if w := post(admin, "enable", false); w.Code != 400 {
		t.Fatalf("consent status %d", w.Code)
	}
	w := post(admin, "enable", true)
	token := regexp.MustCompile("alm_[a-zA-Z0-9_-]{43}").FindString(w.Body.String())
	if w.Code != 200 || token == "" {
		t.Fatal("missing one-time upload credential")
	}
	put := func(path, key, date, source string) int {
		r := httptest.NewRequest("PUT", "/api"+path, strings.NewReader(source))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("X-Captured-At", date)
		r.Header.Set("Content-Type", "text/plain")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	const canary = "private-canary-114"
	const source = "<script>example()</script>\n" + canary
	const date = "2025-07-19T10:30:00+02:00"
	if got := put(path, token, date, strings.Repeat("a", maxAutomationScript+1)); got != 413 {
		t.Fatalf("oversize %d", got)
	}
	if got := put(path, token, date, "\x00"); got != 400 {
		t.Fatalf("binary %d", got)
	}
	if got := put(path, token, date, source); got != 204 {
		t.Fatalf("upload %d", got)
	}
	if got := put(path, token, date, source); got != 204 {
		t.Fatalf("retry %d", got)
	}
	if got := put(path, token, date, "conflict"); got != 409 {
		t.Fatalf("timestamp conflict %d", got)
	}
	if got := put("/automations/999/script", token, date, source); got != 401 {
		t.Fatalf("wrong target %d", got)
	}
	if got := apiGet(t, h, token, "/api/automations"); got != 401 {
		t.Fatalf("upload key allowed inventory read: %d", got)
	}
	h = newAuthedTestHandlerWithLogger(t, db, log.New(&logs, "", 0))
	w = get(admin, path)
	for _, want := range []string{"&lt;script&gt;", canary, fmt.Sprintf("%x", sha256.Sum256([]byte(source))), "2025-07-19T08:30:00"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing escaped script, digest or capture time")
		}
	}
	if strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), source) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("private response exposes a credential, active markup or cacheable content")
	}
	for _, p := range []string{"/export", "/api/automations", "/api/automations/1", "/history", "/automations/1", "/api/search?q=" + canary} {
		rec := get(viewer, p)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), canary) || strings.Contains(rec.Body.String(), token) {
			t.Fatalf("public surface %s failed exclusion (HTTP %d)", p, rec.Code)
		}
	}
	if strings.Contains(logs.String(), canary) || strings.Contains(logs.String(), token) {
		t.Fatal("private content logged")
	}
	if w := post(admin, "disable", false); w.Code != 303 {
		t.Fatalf("disable %d", w.Code)
	}
	if got := put(path, token, date, source); got != 401 {
		t.Fatalf("revoked upload %d", got)
	}
	if w := get(admin, path); strings.Contains(w.Body.String(), canary) {
		t.Fatal("copy survived disable")
	}
}
