package web

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
	"github.com/go-chi/chi/v5"
)

type automationRunsData struct {
	Title              string
	Automation         domain.Automation
	Runs               []domain.BackupRun
	State, Description string
}

func loadAutomationRuns(req *http.Request, db *sql.DB, id int64) (automationRunsData, error) {
	data := automationRunsData{Title: "Automation runs"}
	var err error
	data.Automation, err = store.NewAutomationRepo(db).Get(id)
	if err != nil {
		return data, err
	}
	data.Runs, err = store.NewBackupRunRepo(db).ListByAutomation(req.Context(), id)
	return data, err
}

func automationRunsPage(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		data, err := loadAutomationRuns(req, db, id)
		if err != nil {
			notFoundOrServerError(w, req, "automation", err)
			return
		}
		var latest *domain.BackupRun
		if len(data.Runs) > 0 {
			latest = &data.Runs[0]
		}
		data.State, data.Description = domain.AutomationRunHealth(data.Automation, latest, time.Now())
		render(w, req, "automation_runs.html", data)
	}
}

func automationRunsJSON(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid id")
			return
		}
		data, err := loadAutomationRuns(req, db, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "automation not found")
			} else {
				apiServerError(w, req, err)
			}
			return
		}
		reports := make([]automationRunReport, 0, len(data.Runs))
		for _, run := range data.Runs {
			reports = append(reports, automationReport(run))
		}
		writeJSON(w, http.StatusOK, reports)
	}
}
