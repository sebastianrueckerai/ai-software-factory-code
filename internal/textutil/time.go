package textutil

import (
	"fmt"
	"strings"
	"time"
)

// RFC3339 is t in UTC as RFC 3339 with nanoseconds.
func RFC3339(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// DurationText is d, whole minutes, as Go prints a duration less its zero
// units: 35m, 1h30m, 2h.
func DurationText(d time.Duration) string {
	s := d.String()
	if m, ok := strings.CutSuffix(s, "m0s"); ok {
		s = m + "m"
	}
	if h, ok := strings.CutSuffix(s, "h0m"); ok {
		s = h + "h"
	}
	return s
}

// Ago is d as a status line says it: whole minutes under an hour ("5 min
// ago"), whole hours from one on ("3 h ago").
func Ago(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%d h ago", int(d.Hours()))
}
