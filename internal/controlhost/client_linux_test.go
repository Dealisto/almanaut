package controlhost

import (
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func TestTLSRequiresTrustedServerAndHostname(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "POST" || r.URL.Path != pollPath || r.Header.Get("Authorization") != "Bearer sample-grant" {
			t.Error("wrong poll endpoint or credential")
		}
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	client := newClient()
	defer client.CloseIdleConnections()
	tr := client.Transport.(*http.Transport)
	if tr.Proxy != nil {
		t.Fatal("helper honors proxy settings")
	}
	if _, err := poll(t.Context(), client, server.URL, "sample-grant", ctrl.Poll{}); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	tr.TLSClientConfig.RootCAs.AddCert(server.Certificate())
	if _, err := poll(t.Context(), client, server.URL, "sample-grant", ctrl.Poll{}); err != nil {
		t.Fatal(err)
	}
	client.CloseIdleConnections()
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.ServerName = "different.example"
	if _, err := poll(t.Context(), client, server.URL, "sample-grant", ctrl.Poll{}); err == nil {
		t.Fatal("hostname mismatch accepted")
	}
	if requests.Load() != 1 {
		t.Fatal("bearer reached an unverified peer")
	}
}

func TestRedirectNeverForwardsGrant(t *testing.T) {
	var visits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { visits.Add(1) }))
	defer other.Close()
	for _, location := range []string{other.URL + "/receive", "/receive"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != pollPath {
				visits.Add(1)
			}
			http.Redirect(w, r, location, http.StatusTemporaryRedirect)
		}))
		c := newClient()
		if _, err := poll(t.Context(), c, server.URL, "grant", ctrl.Poll{}); err == nil {
			t.Error("redirect accepted")
		}
		c.CloseIdleConnections()
		server.Close()
	}
	if visits.Load() != 0 {
		t.Fatal("helper followed server redirect")
	}
}

func TestStrictBoundedReplies(t *testing.T) {
	const request = `{"id":"00000000000000000000000000000001","target":"archive","action":"run_now","issued_at":5,"expires_at":60}`
	for _, body := range []string{`{"path":"/bin/tool"}`, `{"Request":` + request + `}`, `{"request":` + request + `,"request":` + request + `}`,
		`{"request":{"action":"run_now"}}`, `{"request":null}`, `{}{}`, strings.Repeat(" ", ctrl.MaxBody) + "{}"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		c := newClient()
		if _, err := poll(t.Context(), c, server.URL, "grant", ctrl.Poll{}); err == nil {
			t.Error("malformed reply accepted")
		}
		c.CloseIdleConnections()
		server.Close()
	}
}
