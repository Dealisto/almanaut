package web

import (
	"strconv"
	"time"
)

type automationStamp struct {
	UTC, Title, Relative string
}

// Stored reports use RFC3339 and observed timer events use Unix seconds.
func automationTime(value any) *automationStamp {
	var at time.Time
	switch v := value.(type) {
	case string:
		at, _ = time.Parse(time.RFC3339Nano, v)
	case int64:
		if v > 0 {
			at = time.Unix(v, 0)
		}
	}
	if at.IsZero() {
		return nil
	}
	at = at.UTC()
	return &automationStamp{at.Format(time.RFC3339), at.Format("2006-01-02 15:04:05 UTC"), relativeAutomationTime(at, time.Now())}
}

func relativeAutomationTime(at, now time.Time) string {
	seconds := at.Unix() - now.Unix()
	future := seconds > 0
	if seconds < 0 {
		seconds = -seconds
	}
	if seconds < 60 {
		if future {
			return "in less than 1 min"
		}
		return "just now"
	}
	count, unit := seconds/60, " min"
	if seconds >= 86400 {
		count, unit = seconds/86400, " d"
	} else if seconds >= 3600 {
		count, unit = seconds/3600, " h"
	}
	value := strconv.FormatInt(count, 10) + unit
	if future {
		return "in " + value
	}
	return value + " ago"
}

type automationBadge struct{ Label, Class string }

var automationBadges = map[string]automationBadge{
	"failed":  {"Failed", "badge-warn"},
	"late":    {"Late", "badge-pending"},
	"paused":  {"Paused", "badge-paused"},
	"running": {"Running", "badge-running"},
	"success": {"Success", "badge-ok"},
	"never":   {"Never reported", ""},
}
