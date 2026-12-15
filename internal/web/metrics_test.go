package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestMetricsEndpoint(t *testing.T) {
	h, db := newTestServerDockerDB(t, fakeScanner{})
	hosts := store.NewHostRepo(db)
	if _, err := hosts.Create(domain.Host{Name: "up-1", Type: "vm", Status: "running"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := hosts.Create(domain.Host{Name: "down-1", Type: "vm", Status: "down"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.NewAutomationRepo(db).Create(domain.Automation{Name: "Index refresh", SchedulerKind: "cron"}); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(5 * 24 * time.Hour).Format("2006-01-02")
	if _, err := store.NewCertificateRepo(db).Create(domain.Certificate{Subject: "x", ExpiresOn: soon}); err != nil {
		t.Fatalf("create cert: %v", err)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content-type = %q", ct)
	}
	body := rec.Body.String()
	wants := []string{
		"# TYPE almanaut_entities_total gauge",
		`almanaut_entities_total{type="host"} 2`,
		`almanaut_entities_total{type="account"} 0`,
		`almanaut_entities_total{type="automation"} 1`,
		"# TYPE almanaut_hosts_down_total gauge",
		"almanaut_hosts_down_total 1",
		"almanaut_certificates_expiring_total 1",
		"almanaut_relationships_total 0",
		"almanaut_services_without_backup_total 0",
	}
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("metrics body missing %q\n---\n%s", w, body)
		}
	}
}

// TestMetricsBearerTokenAllowed verifies that with auth enabled a Prometheus
// scraper reaches /metrics with an API bearer token.
func TestMetricsBearerTokenAllowed(t *testing.T) {
	h, _, raw := apiAuthServer(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("bearer /metrics = %d, want 200 (body %s)", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "almanaut_entities_total") {
		t.Errorf("metrics body missing almanaut_entities_total:\n%s", rec.Body)
	}
}

// TestMetricsSessionCookieAllowed verifies a logged-in browser can still view
// /metrics via its session cookie (apiAuth's GET fallback).
func TestMetricsSessionCookieAllowed(t *testing.T) {
	h, session := authTestServer(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.AddCookie(session)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("session-cookie /metrics = %d, want 200", rec.Code)
	}
}

// TestMetricsNoCredentials401 verifies an unauthenticated scrape gets a 401 JSON
// error (not a redirect to /login), which is the correct machine-facing response.
func TestMetricsNoCredentials401(t *testing.T) {
	h, _, _ := apiAuthServer(t)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth /metrics = %d, want 401", rec.Code)
	}
}

// TestMetricsErrorReturns500 verifies a repo failure surfaces as a 500 with
// no partial metrics body, rather than a truncated 200.
func TestMetricsErrorReturns500(t *testing.T) {
	h, db := newTestServerDockerDB(t, fakeScanner{})

	if _, err := db.Exec("DROP TABLE hosts"); err != nil {
		t.Fatalf("drop hosts: %v", err)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "almanaut_entities_total") {
		t.Errorf("body should not contain a partial metrics line: %s", rec.Body.String())
	}
}
