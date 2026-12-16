package web

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestAutomationDetailStartsWithOperationalStatus(t *testing.T) {
	db := newWebTestDB(t)
	cfg := authedTestConfig(db, nil)
	cfg.AutomationControl = true
	h := New(cfg)
	admin := seedUserAndLogin(t, h, db, "keeper", domain.RoleAdmin)
	reader := seedUserAndLogin(t, h, db, "guest", domain.RoleViewer)
	id, err := store.NewAutomationRepo(db).Create(domain.Automation{Name: "Index", Enabled: true, SchedulerKind: "systemd", Schedule: "Daily at 03:00"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/automations/" + itoa(id)
	page := func(c *http.Cookie) string {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(c)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("detail status %d", w.Code)
		}
		return w.Body.String()
	}
	body := page(admin)
	if !strings.Contains(body, "Never reported") || !strings.Contains(body, "Pair a host helper") || strings.Contains(body, "?action=pause") {
		t.Fatal("unpaired state or entry point missing")
	}
	now := time.Now().UTC()
	err = store.WithTx(db, func(tx *sql.Tx) error {
		_, _, err := store.NewBackupRunRepo(db).RecordAutomationTx(tx, domain.BackupRun{AutomationID: id, RunID: "r1", Status: "success", CompletedAt: now.Format(time.RFC3339)}, now)
		if err != nil {
			return err
		}
		return store.ChangeControlTx(t.Context(), tx, store.ControlChange{AutomationID: id, Actor: "keeper", Action: "pair", Target: "index", TokenHash: "test-digest"}, now)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.AcceptControlPoll(t.Context(), db, "test-digest", ctrl.Poll{Observed: &ctrl.Observation{Enabled: true, Schedule: &ctrl.Schedule{Kind: "daily", Hour: 5}, Effective: "Daily at 05:00", TimeZone: "UTC", NextAt: now.Add(time.Hour).Unix()}}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	body = page(admin)
	panelPos := strings.Index(body, "automation-overview")
	connPos := strings.Index(body, "<h2>Connected to")
	if panelPos < 0 || connPos <= panelPos {
		t.Fatal("operational summary must precede connections")
	}
	for _, want := range []string{"Run history", "Last result", "Success", "Next run", "differs from the documented schedule", "Daily at 05:00", "?action=pause", "?action=run_now", "?action=reschedule"} {
		if !strings.Contains(body[panelPos:connPos], want) {
			t.Errorf("missing summary field %q", want)
		}
	}
	if strings.Contains(body[connPos:], path+"/runs") {
		t.Error("run history presented as a relationship")
	}
	if strings.Contains(page(reader), "/control?action=") {
		t.Error("viewer can see control actions")
	}
}

func TestAutomationRelativeTime(t *testing.T) {
	now := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)
	for offset, want := range map[time.Duration]string{-2 * time.Hour: "2 h ago", -time.Minute: "1 min ago", 0: "just now", 20 * time.Second: "in less than 1 min", 3 * time.Hour: "in 3 h", 48 * time.Hour: "in 2 d"} {
		if got := relativeAutomationTime(now.Add(offset), now); got != want {
			t.Errorf("%v: got %q want %q", offset, got, want)
		}
	}
	a := automationTime("2026-03-08T03:00:00-04:00")
	b := automationTime(now.Unix())
	if a == nil || b == nil || a.UTC != b.UTC || a.Title != "2026-03-08 07:00:00 UTC" || automationTime(int64(0)) != nil {
		t.Fatal("unexpected timestamp conversion")
	}
}
