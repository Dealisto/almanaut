package web

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
	"github.com/Dealisto/almanaut/internal/webhook"
)

const controlPrefix = "almctl_"

func automationControlPoll(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := bearerToken(r)
		if !ok || !strings.HasPrefix(raw, controlPrefix) {
			writeJSONError(w, 401, "invalid control credential")
			return
		}
		hash := hashToken(raw)
		var paired bool
		if err := db.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM automation_control_grants WHERE token_hash=?)", hash).Scan(&paired); err != nil {
			apiServerError(w, r, err)
			return
		}
		if !paired {
			writeJSONError(w, 401, "invalid control credential")
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			writeJSONError(w, 415, "expected application/json")
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ctrl.MaxBody))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeJSONError(w, 413, "poll exceeds size limit")
			} else {
				writeJSONError(w, 400, "unreadable poll")
			}
			return
		}
		var p ctrl.Poll
		if ctrl.Decode(b, &p) != nil || p.Validate() != nil {
			writeJSONError(w, 400, "invalid control poll")
			return
		}
		reply, err := store.AcceptControlPoll(r.Context(), db, hash, p, time.Now)
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeJSONError(w, 401, "invalid control credential")
		case errors.Is(err, store.ErrControlConflict):
			writeJSONError(w, 409, "unrecognized or conflicting receipt")
		case err != nil:
			apiServerError(w, r, err)
		default:
			writeJSON(w, 200, reply)
		}
	}
}

func controlTime(ts int64) string {
	if ts == 0 {
		return "Unavailable"
	}
	return time.Unix(ts, 0).UTC().Format("2006-01-02 15:04:05 UTC")
}

type controlForm struct {
	Action, Label, Confirmation, Kind string
}

var controlForms = []controlForm{
	{Action: "pause", Label: "Pause", Confirmation: "Stop future timer activations, including after reboot."},
	{Action: "resume", Label: "Resume", Confirmation: "If the timer was active before the pause, resuming reactivates it and the job may run immediately. A persistent calendar timer can catch up on a missed run."},
	{Action: "run_now", Label: "Run now", Confirmation: "Start the mapped service once if it is idle."},
	{Action: "reschedule", Label: "Change schedule", Confirmation: "Replace the timer schedule with the selected schedule."},
}

type controlPageData struct {
	store.ControlSnapshot
	Title, Credential, RequestID, ObservedAge     string
	SelectedAction, SyncVersion                   string
	Forms                                         []controlForm
	Weekdays                                      map[int]string
	Offline, ScheduleDrift, EnabledDrift, CanSync bool
	RecoveryOnly                                  bool
}

func automationControlPage(db *sql.DB, deps handlerDeps, rs resource[domain.Automation], enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := scriptID(r)
		if id <= 0 {
			http.Error(w, "invalid automation ID", http.StatusBadRequest)
			return
		}
		var token string
		if r.Method == http.MethodPost {
			var err error
			action := r.PostForm.Get("action")
			if !enabled && action != "revoke" && action != "clear_pause" {
				http.NotFound(w, r)
				return
			}
			if action == "sync_documentation" {
				err = syncControlDocumentation(r, db, deps, rs, id)
			} else {
				token, err = changeAutomationControl(r, db, id, !enabled)
			}
			switch {
			case errors.Is(err, errControlAdmin), errors.Is(err, store.ErrControlAdmin):
				http.Error(w, "administrator required", http.StatusForbidden)
				return
			case errors.Is(err, store.ErrControlDetach):
				http.Error(w, err.Error(), http.StatusConflict)
				return
			case errors.Is(err, store.ErrControlInput):
				http.Error(w, "invalid action, confirmation or schedule", http.StatusBadRequest)
				return
			case errors.Is(err, store.ErrControlConflict):
				http.Error(w, "the pairing or request changed; reload timer control", http.StatusConflict)
				return
			case err != nil:
				notFoundOrServerError(w, r, "automation", err)
				return
			case !enabled:
				http.Redirect(w, r, rs.basePath()+"/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
				return
			case token == "":
				http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
				return
			}
		}
		now := time.Now()
		s, err := store.AutomationControlSnapshot(r.Context(), db, id, now)
		if err != nil {
			notFoundOrServerError(w, r, "automation", err)
			return
		}
		if !enabled {
			if !s.RequiresDetachAcknowledgement && s.Automation.RetainedPause.PairingID == 0 {
				http.NotFound(w, r)
				return
			}
			render(w, r, "automation_control.html", controlPageData{ControlSnapshot: s, Title: "Timer control recovery", RecoveryOnly: true})
			return
		}
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			serverError(w, r, err)
			return
		}
		data := controlPageData{ControlSnapshot: s, Title: "Timer control", Credential: token, RequestID: hex.EncodeToString(nonce[:]),
			Forms: controlForms, Weekdays: map[int]string{1: "Monday", 2: "Tuesday", 3: "Wednesday", 4: "Thursday", 5: "Friday", 6: "Saturday", 7: "Sunday"},
			Offline: s.LastPoll == 0 || now.Sub(time.Unix(s.LastPoll, 0)) > domain.AutomationObservationFreshness}
		for _, f := range controlForms {
			if r.URL.Query().Get("action") == f.Action {
				data.SelectedAction = f.Action
			}
		}
		if o := s.Observed; o != nil {

			data.ObservedAge = now.Sub(time.Unix(s.ObservedAt, 0)).Round(time.Second).String()
			data.ScheduleDrift = s.ScheduleDiffers()
			data.EnabledDrift = s.EnablementDiffers()
			data.CanSync = data.ScheduleDrift && o.Schedule != nil && o.Schedule.Validate() == nil && !s.NeedsObservation && s.ObservedAt > 0 && now.Unix() >= s.ObservedAt && now.Sub(time.Unix(s.ObservedAt, 0)) <= domain.AutomationObservationFreshness
			if data.CanSync {
				data.SyncVersion = controlSyncVersion(s.PairingID, s.ObservedAt, s.Automation.Schedule, o)
			}
		}
		render(w, r, "automation_control.html", data)
	}
}

// Bind the form to both sides of the comparison, including the pairing and observation.
func controlSyncVersion(pairing, observedAt int64, documented string, observation *ctrl.Observation) string {
	b, _ := json.Marshal(struct {
		Pairing, ObservedAt int64
		Documented          string
		Observation         *ctrl.Observation
	}{pairing, observedAt, documented, observation})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func syncControlDocumentation(r *http.Request, db *sql.DB, deps handlerDeps, rs resource[domain.Automation], id int64) error {
	pairing, err := strconv.ParseInt(r.PostForm.Get("pairing_id"), 10, 64)
	if err != nil || pairing <= 0 || r.PostForm.Get("sync_version") == "" {
		return store.ErrControlInput
	}
	u, ok := userFrom(r.Context())
	if !ok {
		return errControlAdmin
	}
	var events []webhook.Event
	err = store.WithTxContext(r.Context(), db, func(tx *sql.Tx) error {
		var current domain.User
		var err error
		if hash, ok := r.Context().Value(sessionTokenCtxKey{}).(string); ok {
			current, err = store.NewSessionRepo(db).WithTx(tx).UserByToken(hash, nowRFC3339())
		} else {
			current, err = store.NewUserRepo(db).WithTx(tx).Get(u.ID)
		}
		if errors.Is(err, store.ErrNotFound) {
			return errControlAdmin
		}
		if err != nil {
			return err
		}
		if current.ID != u.ID || current.Role != domain.RoleAdmin {
			return errControlAdmin
		}
		a, err := store.NewAutomationRepo(db).GetTx(tx, id)
		if err != nil {
			return err
		}
		var actualPairing, observedAt int64
		var raw string
		var needs, active bool
		err = tx.QueryRowContext(r.Context(), `SELECT id,observed_at,observation,needs_observation, EXISTS(SELECT 1 FROM automation_control_requests WHERE grant_id=automation_control_grants.id AND state IN ('queued','dispatched')) FROM automation_control_grants WHERE automation_id=?`, id).Scan(&actualPairing, &observedAt, &raw, &needs, &active)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrControlConflict
		}
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		var observation ctrl.Observation
		if actualPairing != pairing || needs || active || observedAt <= 0 || observedAt > now || now-observedAt > 300 || ctrl.Decode([]byte(raw), &observation) != nil || observation.Validate() != nil || observation.Schedule == nil || controlSyncVersion(actualPairing, observedAt, a.Schedule, &observation) != r.PostForm.Get("sync_version") {
			return store.ErrControlConflict
		}
		old := a
		a.Schedule = observation.Schedule.String()
		if err := store.NewAutomationRepo(db).UpdateTx(tx, a); err != nil {
			return err
		}
		return rs.recordUpdateTx(tx, deps, old, a, current.Username, &events)
	})
	if err == nil {
		deps.webhooks.Dispatch(events...)
	}
	return err
}

var errControlAdmin = errors.New("administrator required")

func changeAutomationControl(r *http.Request, db *sql.DB, id int64, recoveryOnly bool) (string, error) {
	form := r.PostForm
	c := store.ControlChange{AutomationID: id, AcknowledgeDetach: form.Get("acknowledge_detach") == "on", Action: form.Get("action"), RequestID: form.Get("request_id"), Target: form.Get("target")}
	if c.Action == "" || form.Get("confirm") != c.Action {
		return "", store.ErrControlInput
	}
	var token string
	if c.Action == "pair" {
		raw, err := newSessionToken()
		if err != nil {
			return "", err
		}
		token = controlPrefix + raw
		c.TokenHash = hashToken(token)
	} else {
		pairing, err := strconv.ParseInt(form.Get("pairing_id"), 10, 64)
		if err != nil || pairing <= 0 {
			return "", store.ErrControlInput
		}
		c.PairingID = pairing
	}
	if c.Action == "reschedule" {
		s, err := controlSchedule(form)
		if err != nil {
			return "", err
		}
		c.Schedule = s
	}
	u, ok := userFrom(r.Context())
	if !ok {
		return "", errControlAdmin
	}
	err := store.WithTxContext(r.Context(), db, func(tx *sql.Tx) error {
		var current domain.User
		var err error
		if hash, ok := r.Context().Value(sessionTokenCtxKey{}).(string); ok {
			current, err = store.NewSessionRepo(db).WithTx(tx).UserByToken(hash, nowRFC3339())
		} else {
			current, err = store.NewUserRepo(db).WithTx(tx).Get(u.ID)
		}
		if errors.Is(err, store.ErrNotFound) {
			return errControlAdmin
		}
		if err != nil {
			return err
		}
		if current.ID != u.ID || current.Role != domain.RoleAdmin {
			return errControlAdmin
		}
		if recoveryOnly {
			protected, retained, err := store.NewAutomationRepo(db).WithTx(tx).RecoveryPairings(id)
			if err != nil {
				return err
			}
			if !(c.Action == "revoke" && c.PairingID == protected || c.Action == "clear_pause" && c.PairingID == retained) {
				return store.ErrNotFound
			}
		}
		c.Actor = current.Username
		return store.ChangeControlTx(r.Context(), tx, c, time.Now())
	})
	return token, err
}

func controlSchedule(form url.Values) (*ctrl.Schedule, error) {
	s := ctrl.Schedule{Kind: form.Get("kind")}
	var err error
	switch s.Kind {
	case "interval":
		s.Minutes, err = strconv.Atoi(form.Get("minutes"))
	case "daily", "weekly":
		s.Hour, err = strconv.Atoi(form.Get("hour"))
		if err == nil {
			s.Minute, err = strconv.Atoi(form.Get("minute"))
		}
		for _, d := range form["weekdays"] {
			day, err := strconv.Atoi(d)
			if err != nil {
				return nil, store.ErrControlInput
			}
			s.Weekdays = append(s.Weekdays, day)
		}
	}
	if err != nil || s.Validate() != nil {
		return nil, store.ErrControlInput
	}
	return &s, nil
}
