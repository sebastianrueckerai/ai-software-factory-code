package textutil

import (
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
