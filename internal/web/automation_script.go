package web

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/Dealisto/almanaut/internal/store"
	"github.com/go-chi/chi/v5"
)

const maxAutomationScript = 64 << 10

func scriptID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	return id
}

func privateScript(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := scriptID(r)
		token := ""
		if r.Method == http.MethodPost {
			switch r.PostFormValue("action") {
			case "enable":
				if r.PostFormValue("acknowledge") != "yes" {
					http.Error(w, "confirm the script privacy warning", 400)
					return
				}
				raw, err := newAPIToken()
				if err != nil {
					serverError(w, r, err)
					return
				}
				created, err := store.EnableAutomationScript(r.Context(), db, id, hashToken(raw))
				if err != nil {
					serverError(w, r, err)
					return
				}
				if created {
					token = raw
				}
			case "disable":
				if err := store.DisableAutomationScript(r.Context(), db, id); err != nil {
					serverError(w, r, err)
					return
				}
				http.Redirect(w, r, r.URL.Path+"?disabled=1", http.StatusSeeOther)
				return
			default:
				http.Error(w, "invalid action", 400)
				return
			}
		}
		script, err := store.AutomationScriptForAdmin(r.Context(), db, id)
		if err != nil {
			notFoundOrServerError(w, r, "automation", err)
			return
		}
		render(w, r, "automation_script.html", struct {
			store.AutomationScript
			Title              string
			ID                 int64
			UploadToken        string
			ShowCleanupPending bool
		}{script, "Private script copy", id, token, r.URL.Query().Get("disabled") == "1" && !script.Enabled && script.CleanupPending})
	}
}

func uploadPrivateScript(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := scriptID(r)
		raw, ok := bearerToken(r)
		if !ok {
			writeJSONError(w, 401, "upload credential required")
			return
		}
		hash := hashToken(raw)
		allowed, err := store.CanUploadAutomationScript(r.Context(), db, id, hash)
		if err != nil {
			apiServerError(w, r, err)
			return
		}
		if !allowed {
			writeJSONError(w, 401, "invalid upload credential")
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "text/plain" {
			writeJSONError(w, 415, "expected text/plain")
			return
		}
		captured, err := time.Parse(time.RFC3339Nano, r.Header.Get("X-Captured-At"))
		if err != nil || captured.After(time.Now().Add(5*time.Minute)) {
			writeJSONError(w, 400, "invalid capture timestamp")
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			var large *http.MaxBytesError
			if errors.As(err, &large) {
				writeJSONError(w, 413, "script exceeds 64 KiB")
			} else {
				writeJSONError(w, 400, "could not read script")
			}
			return
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			writeJSONError(w, 400, "expected UTF-8 text")
			return
		}
		sum := sha256.Sum256(b)
		err = store.PutAutomationScript(r.Context(), db, id, hash, captured.UTC().Format("2006-01-02T15:04:05.000000000Z"), hex.EncodeToString(sum[:]), string(b))
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeJSONError(w, 401, "invalid upload credential")
		case errors.Is(err, store.ErrOlderScriptCopy):
			writeJSONError(w, 409, "a newer or conflicting copy has already been received")
		case err != nil:
			apiServerError(w, r, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
