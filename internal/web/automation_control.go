package web

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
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

func automationPauseNotice(a domain.Automation) string {
	var notices []string
	if a.PausedSince > 0 {
		notice := "Paused since " + controlTime(a.PausedSince) + " by " + a.PausedBy
		if a.PauseObservedAt < time.Now().Add(-domain.AutomationObservationFreshness).Unix() {
			notice += ". Paused, not confirmed since " + controlTime(a.PauseObservedAt) + "."
		}
		notices = append(notices, notice)
	}
	if p := a.RetainedPause; p.PairingID != 0 {
		notices = append(notices, "Last confirmed pause on the detached host began "+controlTime(p.Since)+" by "+p.Actor+". Last observed "+controlTime(p.ObservedAt)+".")
	}
	return strings.Join(notices, " ")
}

type controlForm struct {
	Action, Label, Confirmation, Kind string
}

var controlForms = []controlForm{
	{Action: "pause", Label: "Pause", Confirmation: "Stop future timer activations, including after reboot."},
	{Action: "resume", Label: "Resume", Confirmation: "Reactivate the timer. A Persistent calendar timer may immediately trigger a missed run."},
	{Action: "run_now", Label: "Run now", Confirmation: "Start the mapped service once if it is idle."},
	{Action: "reschedule", Kind: "interval", Label: "Set interval", Confirmation: "Replace the timer schedule with this interval."},
	{Action: "reschedule", Kind: "daily", Label: "Set daily schedule", Confirmation: "Replace the timer schedule with this daily time."},
	{Action: "reschedule", Kind: "weekly", Label: "Set weekly schedule", Confirmation: "Replace the timer schedule with these days and time."},
}

type controlPageData struct {
	store.ControlSnapshot
	Title, Credential, RequestID, ObservedAge, PauseNotice string
	Forms                                                  []controlForm
	Weekdays                                               map[int]string
	Offline, ScheduleDrift, EnabledDrift                   bool
}

func automationControlPage(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := scriptID(r)
		if id <= 0 {
			http.Error(w, "invalid automation ID", http.StatusBadRequest)
			return
		}
		var token string
		if r.Method == http.MethodPost {
			var err error
			token, err = changeAutomationControl(r, db, id)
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
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			serverError(w, r, err)
			return
		}
		data := controlPageData{ControlSnapshot: s, Title: "Timer control", Credential: token, RequestID: hex.EncodeToString(nonce[:]),
			Forms: controlForms, Weekdays: map[int]string{1: "Monday", 2: "Tuesday", 3: "Wednesday", 4: "Thursday", 5: "Friday", 6: "Saturday", 7: "Sunday"},
			Offline: s.LastPoll == 0 || now.Sub(time.Unix(s.LastPoll, 0)) > domain.AutomationObservationFreshness}
		if o := s.Observed; o != nil {
			if o.Paused && !s.NeedsObservation {
				data.PauseNotice = automationPauseNotice(domain.Automation{PausedSince: o.PausedSince, PausedBy: s.PausedBy, PauseObservedAt: s.ObservedAt})
			}
			data.ObservedAge = now.Sub(time.Unix(s.ObservedAt, 0)).Round(time.Second).String()
			documented := strings.TrimSpace(s.Automation.Schedule)
			data.ScheduleDrift = !strings.EqualFold(documented, strings.TrimSpace(o.Effective))
			if o.Schedule != nil && strings.EqualFold(documented, o.Schedule.String()) {
				data.ScheduleDrift = false
			}
			data.EnabledDrift = s.Automation.Enabled != o.Enabled
		}
		render(w, r, "automation_control.html", data)
	}
}

var errControlAdmin = errors.New("administrator required")

func changeAutomationControl(r *http.Request, db *sql.DB, id int64) (string, error) {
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
