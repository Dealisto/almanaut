package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
	"github.com/Dealisto/almanaut/internal/webhook"
	"github.com/go-chi/chi/v5"
)

// Only these fields cross the automation reporting boundary, in either direction.
type automationRunReport struct {
	RunID       string `json:"run_id"`
	Status      string `json:"status"`
	StartedAt   string `json:"started_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
}

func automationReport(run domain.BackupRun) automationRunReport {
	return automationRunReport{RunID: run.RunID, Status: run.Status, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt}
}

func decodeJobRun(raw []byte, kind string, id int64) (domain.BackupRun, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if kind == "automation" {
		return decodeAutomationRun(decoder, id)
	}
	var backup struct {
		automationRunReport
		DurationSeconds *int64 `json:"duration_seconds"`
		SizeBytes       *int64 `json:"size_bytes"`
		Message         string `json:"message"`
	}
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&backup); err != nil {
		return domain.BackupRun{}, errors.New("invalid backup run JSON: " + err.Error())
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return domain.BackupRun{}, errors.New("exactly one JSON report is required")
	}
	return domain.BackupRun{BackupID: id, RunID: backup.RunID, Status: backup.Status,
		StartedAt: backup.StartedAt, CompletedAt: backup.CompletedAt,
		DurationSeconds: backup.DurationSeconds, SizeBytes: backup.SizeBytes, Message: backup.Message}, nil
}

// Decode exact field names and reject duplicates, including contradictory statuses
// in the same report. All four values, when present, are nonempty strings.
func decodeAutomationRun(dec *json.Decoder, id int64) (domain.BackupRun, error) {
	run := domain.BackupRun{AutomationID: id}
	invalid := errors.New("invalid automation run JSON")
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return run, invalid
	}
	fields := map[string]*string{"run_id": &run.RunID, "status": &run.Status, "started_at": &run.StartedAt, "completed_at": &run.CompletedAt}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return run, invalid
		}
		name, _ := key.(string)
		field := fields[name]
		if field == nil || *field != "" {
			return run, invalid
		}
		if err := dec.Decode(field); err != nil || *field == "" {
			return run, invalid
		}
	}
	if token, err = dec.Token(); err != nil || token != json.Delim('}') {
		return run, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return run, errors.New("exactly one JSON report is required")
	}
	return run, nil
}

func reportJobRun(deps handlerDeps, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		requiredScope := domain.ScopeReadWrite
		if kind == "automation" {
			scope, _ := tokenScopeFrom(req.Context())
			user, ok := userFrom(req.Context())
			if !ok || !user.Role.CanWrite() || (scope != domain.ScopeAutomationReport && scope != domain.ScopeReadWrite) {
				forbidden(w, req)
				return
			}
			requiredScope = scope
		}
		id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid id")
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, 16<<10)
		raw, req, ok := readAPIBody(w, req, "invalid "+kind+" run report", requiredScope)
		if !ok {
			return
		}
		run, err := decodeJobRun(raw, kind, id)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		now := time.Now().UTC()
		timestamp := now.Format(time.RFC3339)
		var event webhook.Event
		var disposition store.RunDisposition
		err = store.WithTxContext(req.Context(), deps.db, func(tx *sql.Tx) error {
			repo := store.NewBackupRunRepo(deps.db)
			var err error
			if kind == "backup" {
				var created bool
				run, created, err = repo.RecordTx(tx, run, now)
				if created {
					disposition = store.RunCreated
				}
			} else {
				run, disposition, err = repo.RecordAutomationTx(tx, run, now)
			}
			if err != nil || disposition == store.RunDuplicate {
				return err
			}
			label, data, err := jobRunEventData(deps.db, tx, run)
			if err != nil {
				return err
			}
			changes := []domain.FieldChange{{Field: "reported_run", New: run.RunID}, {Field: "reported_status", New: run.Status}}
			if run.Status == "running" {
				changes = append(changes, domain.FieldChange{Field: "started_at", New: run.StartedAt})
			} else {
				changes = append(changes, domain.FieldChange{Field: "completed_at", New: run.CompletedAt})
			}
			who := actor(req)
			if err := deps.changelog.WithTx(tx).Create(store.ChangeEvent{EntityType: kind, EntityID: id, Label: label, Action: domain.ActionUpdate, Actor: who, CreatedAt: timestamp, Changes: changes}); err != nil {
				return err
			}
			event, err = webhook.NewEvent(kind, id, webhook.ActionUpdated, who, timestamp, data)
			if err != nil {
				return err
			}
			return webhook.Stage(tx, webhook.ForTransaction(tx, deps.webhooks), event)
		})
		if err != nil {
			switch {
			case kind == "automation" && errors.Is(err, store.ErrBackupRunTooOld):
				writeJSONError(w, http.StatusConflict, "report predates the retained automation history window")
			case errors.Is(err, store.ErrBackupRunConflict), errors.Is(err, store.ErrBackupRunTooOld):
				writeJSONError(w, http.StatusConflict, err.Error())
			case errors.Is(err, store.ErrNotFound):
				writeJSONError(w, http.StatusNotFound, kind+" not found")
			case constraintError(err) != nil:
				writeJSONError(w, http.StatusBadRequest, constraintError(err).Error())
			default:
				apiServerError(w, req, err)
			}
			return
		}
		if disposition != store.RunDuplicate {
			deps.webhooks.Dispatch(event)
		}
		status := http.StatusOK
		if disposition == store.RunCreated {
			status = http.StatusCreated
		}
		if kind == "automation" {
			writeJSON(w, status, automationReport(run))
		} else {
			writeJSON(w, status, run)
		}
	}
}

func jobRunEventData(db *sql.DB, tx *sql.Tx, run domain.BackupRun) (label string, data any, err error) {
	if run.AutomationID != 0 {
		automation, err := store.NewAutomationRepo(db).GetTx(tx, run.AutomationID)
		return automation.Name, struct {
			Run automationRunReport `json:"reported_run"`
		}{automationReport(run)}, err
	}
	backup, err := store.NewBackupRepo(db).GetTx(tx, run.BackupID)
	return backup.Source, struct {
		domain.Backup
		Run domain.BackupRun `json:"reported_run"`
	}{backup, run}, err
}
