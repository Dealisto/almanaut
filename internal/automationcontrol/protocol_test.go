package automationcontrol

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestScheduleWireForms(t *testing.T) {
	for _, s := range []Schedule{{Kind: "daily"}, {Kind: "weekly", Weekdays: []int{7, 1}, Hour: 4, Minute: 30}, {Kind: "interval", Minutes: 10080}} {
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var got Schedule
		if err := Decode(data, &got); err != nil || !reflect.DeepEqual(got, s) {
			t.Errorf("schedule %s: got %+v, %v", data, got, err)
		}
	}
	for _, input := range []string{
		`{"kind":"daily","hour":0}`, `{"kind":"daily","hour":24,"minute":0}`, `{"kind":"daily","hour":null,"minute":30}`,
		`{"kind":"weekly","weekdays":[1,1],"hour":0,"minute":0}`, `{"kind":"weekly","weekdays":[8],"hour":0,"minute":0}`,
		`{"kind":"interval","minutes":0}`, `{"kind":"interval","minutes":10081}`, `{"kind":"interval","minutes":1,"hour":0}`,
		`{"kind":"interval","minutes":1,"minutes":1}`, `{"Kind":"interval","minutes":1}`,
		`{"kind":"daily","hour":1,"minute":2,"unit":"other"}`, `{"kind":"interval","minutes":1.2}`,
	} {
		var got Schedule
		if err := Decode([]byte(input), &got); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestControlLifetimeAndActions(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base := Request{ID: strings.Repeat("a1", 16), Action: "pause", Target: "daily_1", IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 120}
	for _, action := range []string{"pause", "resume", "run_now", "reschedule"} {
		r := base
		r.Action = action
		if action == "reschedule" {
			r.Schedule = &Schedule{Kind: "daily", Hour: 3}
		}
		if err := r.Validate(now); err != nil {
			t.Errorf("%s: %v", action, err)
		}
	}
	for _, mutate := range []func(*Request){
		func(r *Request) { r.Action = "start_other" }, func(r *Request) { r.Action = "reschedule" }, func(r *Request) { r.Schedule = &Schedule{Kind: "interval", Minutes: 1} },
		func(r *Request) { r.Target = "../daily" }, func(r *Request) { r.ID = "short" }, func(r *Request) { r.ExpiresAt = now.Unix() },
		func(r *Request) { r.ExpiresAt++ }, func(r *Request) { r.IssuedAt = now.Unix() + 10 },
		func(r *Request) { r.IssuedAt = math.MinInt64; r.ExpiresAt = math.MaxInt64 },
	} {
		r := base
		mutate(&r)
		if err := r.Validate(now); err == nil {
			t.Errorf("accepted invalid request %+v", r)
		}
	}
}

func TestControlDecodeIsBoundedAndReplacesState(t *testing.T) {
	r := Reply{Request: &Request{Action: "pause"}}
	if err := Decode([]byte("{}"), &r); err != nil || r.Request != nil {
		t.Fatalf("idle reply retained a previous request: %+v %v", r, err)
	}
	for _, raw := range [][]byte{
		[]byte(`{"request":null}`), []byte(`{} {}`), []byte(`{"request":{"id":"x"}}`), []byte(`{"request":{}}`),
		[]byte(`{"args":[]}`), []byte(`{"request":true}`), bytes.Repeat([]byte{' '}, MaxBody+1), {0xff},
	} {
		if err := Decode(raw, &r); err == nil {
			t.Errorf("accepted invalid %d-byte reply", len(raw))
		}
	}
}

func TestPollOnlyAcceptsBoundedObservationsAndOutcomes(t *testing.T) {
	id := strings.Repeat("7", 32)
	for _, code := range []string{"applied", "denied", "busy", "expired", "uncertain", "failed", "schedule_too_soon"} {
		r := Receipt{ID: id, Code: code}
		if err := r.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	valid := Observation{Enabled: true, Effective: "daily at 03:00", TimeZone: "Europe/Paris"}
	p := Poll{Observed: &valid, Receipt: &Receipt{ID: id, Code: "applied"}}
	wire, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var got Poll
	if err := Decode(wire, &got); err != nil || got.Validate() != nil {
		t.Fatalf("invalid round trip %s: %v", wire, err)
	}
	for _, mutate := range []func(*Observation){
		func(o *Observation) { o.Paused = true }, func(o *Observation) { o.PausedSince = 100 }, func(o *Observation) { o.TimeZone = "" }, func(o *Observation) { o.NextAt = -1 },
		func(o *Observation) { o.Effective = strings.Repeat("a", 513) }, func(o *Observation) { o.Effective = "line\nbreak" },
		func(o *Observation) { o.Schedule = &Schedule{Kind: "unknown"} },
	} {
		o := valid
		mutate(&o)
		if o.Validate() == nil {
			t.Errorf("invalid observation accepted")
		}
	}
	p.Receipt.Code = "arbitrary"
	if p.Validate() == nil {
		t.Fatal("undefined outcome accepted")
	}
}
