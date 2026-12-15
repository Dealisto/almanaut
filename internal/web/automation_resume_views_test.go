package web

import (
	"database/sql"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestAutomationResumeGraceOnInventoryAndHealthPages(t *testing.T) {
	db := newWebTestDB(t)
	cfg := authedTestConfig(db, testLogger())
	cfg.AutomationControl = true
	h := New(cfg)
	reader := seedUserAndLogin(t, h, db, "reader", domain.RoleViewer)

	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-72 * time.Hour)
	reportAt := start.Add(time.Hour)
	pauseAt := reportAt.Add(time.Hour)
	seed := func(name string, hasReport bool, resumeAt time.Time) string {
		t.Helper()
		id, err := store.NewAutomationRepo(db).Create(domain.Automation{
			Name: name, SchedulerKind: "systemd", Enabled: true, ExpectedIntervalMinutes: 60,
		})
		if err != nil {
			t.Fatal(err)
		}
		digest := "test-grant-" + itoa(id)
		err = store.WithTx(db, func(tx *sql.Tx) error {
			// Creation uses the database clock. Backdate only the original window.
			if _, err := tx.Exec("UPDATE automations SET monitoring_since=? WHERE id=?", start.Format(time.RFC3339), id); err != nil {
				return err
			}
			if hasReport {
				run := domain.BackupRun{AutomationID: id, RunID: "before-pause", Status: "success", CompletedAt: reportAt.Format(time.RFC3339)}
				if _, _, err := store.NewBackupRunRepo(db).RecordAutomationTx(tx, run, reportAt); err != nil {
					return err
				}
			}
			return store.ChangeControlTx(t.Context(), tx, store.ControlChange{
				AutomationID: id, Actor: "keeper", Action: "pair", Target: "timer", TokenHash: digest,
			}, start)
		})
		if err != nil {
			t.Fatal(err)
		}
		poll := func(at time.Time, observed ctrl.Observation) {
			t.Helper()
			_, err := store.AcceptControlPoll(t.Context(), db, digest, ctrl.Poll{Observed: &observed}, func() time.Time { return at })
			if err != nil {
				t.Fatalf("poll for %s at %s: %v", name, at, err)
			}
		}
		active := ctrl.Observation{Enabled: true, TimeZone: "UTC"}
		poll(pauseAt, ctrl.Observation{Paused: true, PausedSince: pauseAt.Unix(), TimeZone: "UTC"})
		poll(resumeAt, active)
		poll(now, active) // A subsequent active poll must not renew an expired interval.
		return "/automations/" + itoa(id)
	}

	// The jobs in grace sort first by name, so alphabetic order alone cannot pass.
	recent := now.Add(-15 * time.Minute)
	expired := now.Add(-2 * time.Hour)
	archive := seed("Archive logs", true, recent)
	collect := seed("Collect metrics", false, recent)
	rebuild := seed("Rebuild index", true, expired)
	verify := seed("Verify snapshots", false, expired)

	get := func(t *testing.T, path string) string {
		t.Helper()
		w := getWith(t, h, reader, path)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: HTTP %d", path, w.Code)
		}
		return w.Body.String()
	}
	record := regexp.MustCompile(`<a href="(/automations/[0-9]+)(?:\?[^"]*)?">`)
	paths := func(body string) []string {
		var result []string
		for _, match := range record.FindAllStringSubmatch(body, -1) {
			result = append(result, match[1])
		}
		return result
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{rebuild, verify, archive, collect}},
		{"?status=late", []string{rebuild, verify}},
		{"?status=success", []string{archive}},
		{"?status=never", []string{collect}},
	} {
		t.Run("inventory"+tc.query, func(t *testing.T) {
			path := "/automations" + tc.query
			w := getWith(t, h, reader, path)
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s: HTTP %d", path, w.Code)
			}
			if got := w.Header().Get("X-Total-Count"); got != strconv.Itoa(len(tc.want)) {
				t.Errorf("GET %s: total %q, want %d", path, got, len(tc.want))
			}
			if got := paths(w.Body.String()); !slices.Equal(got, tc.want) {
				t.Errorf("GET %s: records %v, want %v", path, got, tc.want)
			}
		})
	}

	lateGroup := regexp.MustCompile(`(?s)Late automations(?:</a>)?<span class="attn-count">([0-9]+)</span>.*?<ul class="attn-list">(.*?)</ul>`)
	for _, path := range []string{"/", "/checks"} {
		t.Run("attention"+path, func(t *testing.T) {
			group := lateGroup.FindStringSubmatch(get(t, path))
			if group == nil {
				t.Fatalf("GET %s: missing Late automations group", path)
			}
			got := paths(group[2])
			if group[1] != "2" || len(got) != 2 || !slices.Contains(got, rebuild) || !slices.Contains(got, verify) {
				t.Errorf("GET %s: late count %s, links %v; want only %s and %s", path, group[1], got, rebuild, verify)
			}
		})
	}

	heading := regexp.MustCompile(`<h2 id="automation-status-heading">Status <span [^>]*>([^<]+)</span></h2>`)
	for _, tc := range []struct {
		path, state string
		hasReport   bool
	}{
		{archive, "Success", true}, {collect, "Never reported", false},
		{rebuild, "Late", true}, {verify, "Late", false},
	} {
		t.Run("detail"+tc.path, func(t *testing.T) {
			body := get(t, tc.path)
			match := heading.FindStringSubmatch(body)
			if match == nil || match[1] != tc.state {
				t.Errorf("GET %s: status heading %q, want %q", tc.path, match, tc.state)
			}
			if tc.hasReport {
				if !strings.Contains(body, `datetime="`+reportAt.Format(time.RFC3339)+`"`) ||
					!regexp.MustCompile(`<dt>Last result</dt><dd><span [^>]*>Success</span></dd>`).MatchString(body) {
					t.Error("detail lost the pre-resume run time or its successful result")
				}
			} else if !strings.Contains(body, "<dt>Last run</dt><dd>Never reported</dd>") ||
				!strings.Contains(body, "<dt>Last result</dt><dd>No result yet</dd>") {
				t.Error("detail showed a run or result for a job without reports")
			}
		})
	}
}
