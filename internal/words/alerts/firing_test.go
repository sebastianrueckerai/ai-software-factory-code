package alerts_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

func at(stamp string) time.Time {
	t, err := time.Parse("2006-01-02T15:04:05", stamp)
	if err != nil {
		panic(err)
	}
	return t
}

func fired(from, to string) alerts.Firing {
	f := alerts.Firing{StartedAt: at(from)}
	if to != "" {
		end := at(to)
		f.EndedAt = &end
	}
	return f
}

// Firings less than an hour apart are one episode, and series that fire at the
// same time are one span: eight series of one burst count once. A firing that
// began before the window counts from the window's start, one that still fires to
// now.
func TestFiringsCountAsEpisodesAndMinutes(t *testing.T) {
	from, to := at("2026-12-20T00:00:00"), at("2026-12-27T00:00:00")
	burst := make([]alerts.Firing, 8)
	for i := range burst {
		burst[i] = fired("2026-12-22T10:00:00", "2026-12-22T10:04:00")
	}
	event := func(stamp string) alerts.Firing { return alerts.Firing{Event: true, StartedAt: at(stamp)} }
	for name, tc := range map[string]struct {
		firings           []alerts.Firing
		episodes, minutes int
		passes            bool
	}{
		"a burst of 8 series":           {burst, 1, 4, false},
		"59 minutes apart":              {[]alerts.Firing{fired("2026-12-22T10:00:00", "2026-12-22T10:04:00"), fired("2026-12-22T11:03:00", "2026-12-22T11:05:00")}, 1, 6, false},
		"60 minutes apart":              {[]alerts.Firing{fired("2026-12-22T10:00:00", "2026-12-22T10:04:00"), fired("2026-12-22T11:04:00", "2026-12-22T11:05:00")}, 2, 5, false},
		"overlapping series":            {[]alerts.Firing{fired("2026-12-22T10:00:00", "2026-12-22T10:10:00"), fired("2026-12-22T10:05:00", "2026-12-22T10:20:00")}, 1, 20, false},
		"59 minutes long":               {[]alerts.Firing{fired("2026-12-22T10:00:00", "2026-12-22T10:59:59")}, 1, 59, false},
		"60 minutes long":               {[]alerts.Firing{fired("2026-12-22T10:00:00", "2026-12-22T11:00:00")}, 1, 60, true},
		"from before the window":        {[]alerts.Firing{fired("2026-12-19T23:00:00", "2026-12-20T00:10:00")}, 1, 10, false},
		"still firing":                  {[]alerts.Firing{fired("2026-12-26T23:30:00", "")}, 1, 30, false},
		"three events":                  {[]alerts.Firing{event("2026-12-21T03:00:00"), event("2026-12-22T03:00:00"), event("2026-12-23T03:00:00")}, 3, 0, true},
		"an event before the window":    {[]alerts.Firing{event("2026-12-19T03:00:00")}, 0, 0, false},
		"two events within the hour":    {[]alerts.Firing{event("2026-12-21T03:00:00"), event("2026-12-21T03:30:00")}, 1, 0, false},
		"ended before the window began": {[]alerts.Firing{fired("2026-12-19T10:00:00", "2026-12-19T10:30:00")}, 0, 0, false},
	} {
		got := alerts.CountRepeat(tc.firings, from, to)
		if got.Episodes != tc.episodes || got.Minutes != tc.minutes || got.Passes(alerts.Repeat{}) != tc.passes {
			t.Errorf("%s: %d episodes, %d minutes, passes %v; want %d, %d, %v", name, got.Episodes, got.Minutes, got.Passes(alerts.Repeat{}), tc.episodes, tc.minutes, tc.passes)
		}
	}
}

// Where a human decided to live with 4 episodes of 30 minutes, the next
// analysis comes at 8 episodes or at 60 minutes, and after 2 episodes of 50
// minutes at 4 episodes or 100 minutes.
func TestALivedWithRepetitionComesBackAtTwiceItsCount(t *testing.T) {
	for _, tc := range []struct {
		seen, now alerts.Repeat
		passes    bool
	}{
		{alerts.Repeat{Episodes: 4, Minutes: 30}, alerts.Repeat{Episodes: 7, Minutes: 59}, false},
		{alerts.Repeat{Episodes: 4, Minutes: 30}, alerts.Repeat{Episodes: 8, Minutes: 59}, true},
		{alerts.Repeat{Episodes: 4, Minutes: 30}, alerts.Repeat{Episodes: 7, Minutes: 60}, true},
		{alerts.Repeat{Episodes: 2, Minutes: 50}, alerts.Repeat{Episodes: 3, Minutes: 99}, false},
		{alerts.Repeat{Episodes: 2, Minutes: 50}, alerts.Repeat{Episodes: 4, Minutes: 99}, true},
		{alerts.Repeat{Episodes: 2, Minutes: 50}, alerts.Repeat{Episodes: 3, Minutes: 100}, true},
	} {
		if got := tc.now.Passes(tc.seen); got != tc.passes {
			t.Errorf("%+v after %+v: passes %v, want %v", tc.now, tc.seen, got, tc.passes)
		}
	}
}
