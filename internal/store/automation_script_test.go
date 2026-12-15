package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
)

func TestPrivateCopyFollowsConsentAndInventoryIdentity(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	repo := NewAutomationRepo(db)
	job := domain.Automation{Name: "Daily export", SchedulerKind: "systemd", ScriptPath: "/opt/jobs/export"}
	id, err := repo.Create(job)
	if err != nil {
		t.Fatal(err)
	}
	job.ID = id
	const key = "test-upload-digest"
	enable := func() {
		t.Helper()
		ok, err := EnableAutomationScript(ctx, db, id, key)
		if err != nil || !ok {
			t.Fatalf("enable %t %v", ok, err)
		}
		if err := PutAutomationScript(ctx, db, id, key, "2026-01-01T00:00:00.000000000Z", "sample", "sensitive fixture"); err != nil {
			t.Fatal(err)
		}
	}
	checkRevoked := func() {
		t.Helper()
		ok, err := CanUploadAutomationScript(ctx, db, id, key)
		if err != nil || ok {
			t.Fatalf("revoked upload check %t %v", ok, err)
		}
		// The uploader was authenticated before ingestion. Consent changed before commit.
		err = PutAutomationScript(ctx, db, id, key, "2026-01-02T00:00:00.000000000Z", "sample", "sensitive fixture")
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("credential survived change: %v", err)
		}
		s, err := AutomationScriptForAdmin(ctx, db, id)
		if err != nil || s.Enabled || s.Source != "" {
			t.Fatalf("private copy survived change: %v", err)
		}
	}
	enable()
	job.Notes = "Reviewed"
	if err := repo.Update(job); err != nil {
		t.Fatal(err)
	}
	s, err := AutomationScriptForAdmin(ctx, db, id)
	if err != nil || !s.Enabled || s.Source != "sensitive fixture" {
		t.Fatalf("unrelated edit lost copy: %v", err)
	}
	job.ScriptPath = "/opt/jobs/updated-export"
	if err := repo.Update(job); err != nil {
		t.Fatal(err)
	}
	checkRevoked()
	enable()
	snap, err := Export(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := Import(db, snap); err != nil {
		t.Fatal(err)
	}
	checkRevoked()
}
