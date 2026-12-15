package controlhost

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func TestPollToFakeSystemManagerAndOfflineRestore(t *testing.T) {
	f := setupFixture(t)
	manager := newTimerManager(t)
	j := manager.job
	j.TokenFile = f.config.Jobs[0].TokenFile
	j.CooldownSeconds = 60
	request := manager.request("pause", nil)
	messages := make(chan ctrl.Poll, 2)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != pollPath || r.Header.Get("Authorization") != "Bearer almctl_fixture" {
			http.Error(w, "unexpected poll", http.StatusBadRequest)
			return
		}
		body, err := readBounded(r.Body, ctrl.MaxBody)
		var msg ctrl.Poll
		if err != nil || ctrl.Decode(body, &msg) != nil || msg.Validate() != nil {
			http.Error(w, "invalid poll", http.StatusBadRequest)
			return
		}
		messages <- msg
		var reply ctrl.Reply
		if msg.Receipt == nil {
			reply.Request = &request
		}
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	f.config = Config{ServerURL: server.URL, Jobs: []Job{j}}
	f.writeConfig(t)
	f.h.backend = manager.s
	f.h.now = time.Now
	f.h.client = newClient()
	t.Cleanup(f.h.client.CloseIdleConnections)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	f.h.client.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	if err := f.h.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	server.Close()
	if len(messages) != 2 {
		t.Fatalf("received %d polls", len(messages))
	}
	before, after := <-messages, <-messages
	if before.Observed == nil || !before.Observed.Enabled || before.Observed.Paused || before.Receipt != nil {
		t.Fatal("expected enabled timer in periodic observation")
	}
	if after.Observed == nil || !after.Observed.Paused || after.Observed.PausedSince <= 0 ||
		after.Receipt == nil || *after.Receipt != (ctrl.Receipt{ID: request.ID, Code: "applied"}) {
		t.Fatal("missing immediate observed pause and matching receipt")
	}
	if err := f.h.restore(t.Context(), j.Target); err != nil {
		t.Fatal(err)
	}
	if o := manager.observe(t); o.Paused || !o.Enabled {
		t.Fatal("local restore did not recover the original state")
	}
}
