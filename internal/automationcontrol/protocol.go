// Package automationcontrol defines the bounded poll protocol shared by the server
// and the systemd helper. The executable action vocabulary lives here.
package automationcontrol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const MaxBody = 16 << 10
const MaxLifetime = 2 * time.Minute

var targetPattern = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")

// ValidTarget accepts an opaque local key shared between the two configurations.
func ValidTarget(s string) bool { return targetPattern.MatchString(s) }

func ValidID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// SplitRequestID separates the recovery namespace from the original form ID.
func SplitRequestID(id string) (epoch, local string, ok bool) {
	if prefix, suffix, found := strings.Cut(id, "."); found {
		return prefix, suffix, ValidID(prefix) && ValidID(suffix)
	}
	return "", id, ValidID(id)
}

type Schedule struct {
	Kind     string `json:"kind"`
	Minutes  int    `json:"minutes,omitempty"`
	Hour     int    `json:"hour,omitempty"`
	Minute   int    `json:"minute,omitempty"`
	Weekdays []int  `json:"weekdays,omitempty"` // Monday = 1 through Sunday = 7
}

func (s Schedule) Validate() error {
	switch s.Kind {
	case "interval":
		if s.Minutes < 1 || s.Minutes > 10080 || s.Hour != 0 || s.Minute != 0 || len(s.Weekdays) != 0 {
			return errors.New("interval must be between 1 and 10080 minutes")
		}
	case "daily", "weekly":
		if s.Minutes != 0 || s.Hour < 0 || s.Hour > 23 || s.Minute < 0 || s.Minute > 59 {
			return errors.New("calendar time must be a local hour and minute")
		}
		if (s.Kind == "weekly") != (len(s.Weekdays) != 0) || len(s.Weekdays) > 7 {
			return errors.New("only weekly schedules require weekdays")
		}
		var seen [8]bool
		for _, d := range s.Weekdays {
			if d < 1 || d > 7 || seen[d] {
				return errors.New("weekdays must be distinct numbers from 1 through 7")
			}
			seen[d] = true
		}
	default:
		return errors.New("unsupported schedule kind")
	}
	return nil
}

// MarshalJSON includes both calendar components even at midnight. Presence
// distinguishes an explicit zero from an incomplete schedule.
func (s Schedule) MarshalJSON() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	fields := map[string]any{"kind": s.Kind}
	if s.Kind == "interval" {
		fields["minutes"] = s.Minutes
	} else {
		fields["hour"] = s.Hour
		fields["minute"] = s.Minute
		if s.Kind == "weekly" {
			fields["weekdays"] = s.Weekdays
		}
	}
	return json.Marshal(fields)
}

func (s *Schedule) UnmarshalJSON(data []byte) error {
	type plain Schedule
	var parsed plain
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	v := Schedule(parsed)
	if err := v.Validate(); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	keys := []string{"kind", "minutes"}
	if v.Kind != "interval" {
		keys = []string{"kind", "hour", "minute"}
	}
	if v.Kind == "weekly" {
		keys = append(keys, "weekdays")
	}
	if len(fields) != len(keys) {
		return errors.New("unexpected schedule fields")
	}
	for _, key := range keys {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" {
			return errors.New("incomplete schedule")
		}
	}
	*s = v
	return nil
}

// String formats the documented meaning of a schedule for an operator.
func (s Schedule) String() string {
	if s.Validate() != nil {
		return "Unknown"
	}
	if s.Kind == "interval" {
		return "Every " + strconv.Itoa(s.Minutes) + " minutes"
	}
	at := fmt.Sprintf("%02d:%02d", s.Hour, s.Minute)
	if s.Kind == "daily" {
		return "Daily at " + at
	}
	days := slices.Clone(s.Weekdays)
	slices.Sort(days)
	labels := make([]string, 0, len(days))
	for _, d := range days {
		labels = append(labels, time.Weekday(d % 7).String()[:3])
	}
	return strings.Join(labels, ", ") + " at " + at
}

type Request struct {
	ID        string    `json:"id"`
	Target    string    `json:"target"`
	Action    string    `json:"action"`
	Schedule  *Schedule `json:"schedule,omitempty"`
	IssuedAt  int64     `json:"issued_at"`
	ExpiresAt int64     `json:"expires_at"`
}

func (r Request) Validate(now time.Time) error {
	if _, _, ok := SplitRequestID(r.ID); !ok || !ValidTarget(r.Target) {
		return errors.New("invalid request identity")
	}
	// Check absolute bounds before subtraction, including at signed integer extremes.
	if r.IssuedAt < now.Add(-MaxLifetime).Unix() || r.IssuedAt > now.Add(5*time.Second).Unix() ||
		r.ExpiresAt <= now.Unix() || r.ExpiresAt <= r.IssuedAt || r.ExpiresAt > now.Add(MaxLifetime+5*time.Second).Unix() ||
		r.ExpiresAt-r.IssuedAt > int64(MaxLifetime/time.Second) {
		return errors.New("invalid request lifetime")
	}
	if r.Action == "reschedule" && r.Schedule != nil {
		return r.Schedule.Validate()
	}
	if r.Schedule != nil || (r.Action != "pause" && r.Action != "resume" && r.Action != "run_now") {
		return errors.New("invalid control action or schedule")
	}
	return nil
}

type Observation struct {
	Enabled     bool      `json:"enabled"`
	Paused      bool      `json:"paused"`
	Running     bool      `json:"running"`
	PausedSince int64     `json:"paused_since,omitempty"`
	Schedule    *Schedule `json:"schedule,omitempty"`
	Effective   string    `json:"effective"`
	TimeZone    string    `json:"time_zone"`
	NextAt      int64     `json:"next_at"`
	LastAt      int64     `json:"last_at"`
}

func (o Observation) Validate() error {
	if o.Schedule != nil {
		if err := o.Schedule.Validate(); err != nil {
			return err
		}
	}
	if o.Paused != (o.PausedSince > 0) || o.PausedSince < 0 || o.NextAt < 0 || o.LastAt < 0 ||
		o.PausedSince > 253402300799 || o.NextAt > 253402300799 || o.LastAt > 253402300799 {
		return errors.New("invalid observation times")
	}
	if len(o.Effective) > 512 || strings.IndexFunc(o.Effective, unicode.IsControl) >= 0 || o.TimeZone == "" ||
		len(o.TimeZone) > 100 || strings.IndexFunc(o.TimeZone, unicode.IsControl) >= 0 {
		return errors.New("invalid timer description or time zone")
	}
	return nil
}

const ScheduleTooSoon = "schedule_too_soon"

type Receipt struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

func (r Receipt) Validate() error {
	if _, _, ok := SplitRequestID(r.ID); !ok {
		return errors.New("invalid receipt ID")
	}
	switch r.Code {
	case "applied", "denied", "busy", "expired", "uncertain", "failed", ScheduleTooSoon:
		return nil
	default:
		return errors.New("invalid receipt outcome")
	}
}

type Poll struct {
	Epoch    string       `json:"epoch,omitempty"`
	Observed *Observation `json:"observed,omitempty"`
	Receipt  *Receipt     `json:"receipt,omitempty"`
}

func (p Poll) Validate() error {
	if p.Epoch != "" && !ValidID(p.Epoch) {
		return errors.New("invalid recovery epoch")
	}
	if p.Receipt != nil {
		if err := p.Receipt.Validate(); err != nil {
			return err
		}
	}
	if p.Observed != nil {
		return p.Observed.Validate()
	}
	return nil
}

type Reply struct {
	Request *Request `json:"request,omitempty"`
}

// Decode enforces exact member names, presence, uniqueness and structural
// types before decoding. The declared schema bounds nesting. Raw input is
// never included in an error returned to a peer.
func Decode(data []byte, dst any) error {
	t := reflect.TypeOf(dst)
	if t == nil || t.Kind() != reflect.Pointer || reflect.ValueOf(dst).IsNil() || t.Elem().Kind() != reflect.Struct ||
		len(data) > MaxBody || !utf8.Valid(data) {
		return errors.New("invalid control message")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := checkValue(dec, t.Elem()); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected trailing control data")
	}
	clean := reflect.New(t.Elem())
	if err := json.Unmarshal(data, clean.Interface()); err != nil {
		return errors.New("invalid control field value")
	}
	reflect.ValueOf(dst).Elem().Set(clean.Elem())
	return nil
}

func checkValue(dec *json.Decoder, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	token, err := dec.Token()
	if err != nil {
		return errors.New("incomplete control message")
	}
	invalid := errors.New("invalid control field")
	switch t.Kind() {
	case reflect.Struct:
		if token != json.Delim('{') {
			return invalid
		}
		type member struct {
			typ      reflect.Type
			optional bool
		}
		fields := make(map[string]member, t.NumField())
		for _, f := range reflect.VisibleFields(t) {
			key, options, _ := strings.Cut(f.Tag.Get("json"), ",")
			if key != "" && key != "-" {
				fields[key] = member{f.Type, options == "omitempty"}
			}
		}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return invalid
			}
			key, _ := k.(string)
			ft, ok := fields[key]
			if !ok {
				return errors.New("unexpected or duplicate control field")
			}
			if err := checkValue(dec, ft.typ); err != nil {
				return err
			}
			delete(fields, key)
		}
		for _, f := range fields {
			if !f.optional {
				return errors.New("missing control field")
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return invalid
		}
	case reflect.Slice:
		if token != json.Delim('[') {
			return invalid
		}
		for dec.More() {
			if err := checkValue(dec, t.Elem()); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return invalid
		}
	case reflect.String:
		if _, ok := token.(string); !ok {
			return invalid
		}
	case reflect.Int, reflect.Int64:
		n, ok := token.(json.Number)
		if !ok {
			return invalid
		}
		if _, err := n.Int64(); err != nil {
			return invalid
		}
	case reflect.Bool:
		if _, ok := token.(bool); !ok {
			return invalid
		}
	default:
		return invalid
	}
	return nil
}
