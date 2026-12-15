package web

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
	"github.com/go-chi/chi/v5"
)

func parseBackupExpectedInterval(get func(string) string) *int64 {
	raw := strings.TrimSpace(get("expected_interval_hours"))
	if raw == "" && get("backup_policy_present") != "1" {
		return nil
	}
	value, _ := strconv.ParseInt(raw, 10, 64) // parseInput validates malformed scalars.
	return &value
}

func backupRunsChildren(b domain.Backup, _ entityCatalog) (*childrenSection, error) {
	return &childrenSection{Title: "External backup job", Items: []childRef{{Label: "Reported runs and job health", Path: fmt.Sprintf("/backups/%d/runs", b.ID)}}}, nil
}

type backupRunsPageData struct {
	Title   string
	Backup  domain.Backup
	Runs    []domain.BackupRun
	State   string
	Message string
}

func backupRunsPage(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		backup, err := store.NewBackupRepo(db).Get(id)
		if err != nil {
			notFoundOrServerError(w, req, "backup", err)
			return
		}
		runs, err := store.NewBackupRunRepo(db).List(req.Context(), id)
		if err != nil {
			serverError(w, req, err)
			return
		}
		var latest *domain.BackupRun
		if len(runs) > 0 {
			latest = &runs[0]
		}
		state, message := domain.BackupRunHealth(backup, latest, time.Now())
		render(w, req, "backup_runs.html", backupRunsPageData{Title: "Backup job runs", Backup: backup, Runs: runs, State: state, Message: message})
	}
}

func backupRunsJSON(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid id")
			return
		}
		if _, err := store.NewBackupRepo(db).Get(id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "backup not found")
			} else {
				apiServerError(w, req, err)
			}
			return
		}
		runs, err := store.NewBackupRunRepo(db).List(req.Context(), id)
		if err != nil {
			apiServerError(w, req, err)
			return
		}
		writeJSON(w, http.StatusOK, runs)
	}
}

func restoreBackupPolicyDraft(current domain.Backup, draft *domain.Backup) {
	if draft.ExpectedIntervalHours == nil && current.ExpectedIntervalHours != nil {
		value := *current.ExpectedIntervalHours
		draft.ExpectedIntervalHours = &value
	}
}
