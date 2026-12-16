package controlhost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

var weekdays = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
var calendarPattern = regexp.MustCompile(`^(?:([A-Za-z.,]+) )?\*-\*-\* ([0-9]{2}):([0-9]{2}):00$`)

func parseCalendar(expr string) (ctrl.Schedule, error) {
	m := calendarPattern.FindStringSubmatch(expr)
	if m == nil {
		return ctrl.Schedule{}, errMapping
	}
	h, _ := strconv.Atoi(m[2])
	minute, _ := strconv.Atoi(m[3])
	v := ctrl.Schedule{Kind: "daily", Hour: h, Minute: minute}
	if m[1] != "" {
		v.Kind = "weekly"
		for _, span := range strings.Split(m[1], ",") {
			first, last, ok := strings.Cut(span, "..")
			if !ok {
				last = first
			}
			a, b := slices.Index(weekdays, first), slices.Index(weekdays, last)
			if a < 0 || b < a {
				return v, errMapping
			}
			for n := a; n <= b; n++ {
				v.Weekdays = append(v.Weekdays, n+1)
			}
		}
	}
	return v, v.Validate()
}

func scheduleDirective(v ctrl.Schedule) string {
	if v.Kind == "interval" {
		return fmt.Sprintf("OnActiveSec=%dmin\nOnUnitActiveSec=%dmin", v.Minutes, v.Minutes)
	}
	var days []string
	for _, d := range v.Weekdays {
		days = append(days, weekdays[d-1])
	}
	prefix := ""
	if len(days) > 0 {
		prefix = strings.Join(days, ",") + " "
	}
	return fmt.Sprintf("OnCalendar=%s*-*-* %02d:%02d:00", prefix, v.Hour, v.Minute)
}

func overrideBytes(v ctrl.Schedule) ([]byte, error) {
	b, err := json.Marshal(v) // MarshalJSON validates before indexing weekdays.
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "# Almanaut schedule %s\n[Timer]\nOnCalendar=\n%s\n", b, scheduleDirective(v)), nil
}

func parseOverride(b []byte) (*ctrl.Schedule, error) {
	line, _, _ := bytes.Cut(b, []byte("\n"))
	payload, ok := bytes.CutPrefix(line, []byte("# Almanaut schedule "))
	var v ctrl.Schedule
	if !ok || ctrl.Decode(payload, &v) != nil {
		return nil, errMapping
	}
	want, err := overrideBytes(v)
	if err != nil || !bytes.Equal(b, want) {
		return nil, errMapping
	}
	return &v, nil
}

// systemd normalizes all seven explicit weekdays to a daily expression.
func sameSchedule(a, b ctrl.Schedule) bool {
	if a.Kind == "weekly" && len(a.Weekdays) == 7 {
		a.Kind = "daily"
		a.Weekdays = nil
	}
	if b.Kind == "weekly" && len(b.Weekdays) == 7 {
		b.Kind = "daily"
		b.Weekdays = nil
	}
	return a.String() == b.String()
}
