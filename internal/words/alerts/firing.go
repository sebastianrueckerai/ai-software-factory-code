package alerts

import (
	"slices"
	"time"
)

// RunnerRule starts the name of an alert on runner pods that do not start, and
// NoRoomWords and MainRoomWords end it where no node has room for them.
const (
	RunnerRule    = "CI runner pods do not start: "
	NoRoomWords   = "no node has room for them"
	MainRoomWords = "main's check or images wait for room"
)

// ProjectPrefix starts the fingerprint of the alert on a project whose file is
// gone: its removal deletes the project's repository, so no agent does it.
const ProjectPrefix = "project/"

// cardHolds are how long a firing of a rule waits for its clear before it
// files a card. Each firing still counts (Firing).
var cardHolds = map[string]time.Duration{
	RunnerRule + NoRoomWords:     15 * time.Minute,
	RunnerRule + MainRoomWords:   15 * time.Minute,
	"Chain poller stopped":       5 * time.Minute,
	"Forgejo 5xx rate above 5 %": 10 * time.Minute,
}

// CardHold is how long a firing of rule waits for its clear before it files a
// card, 0 for a rule that files at once.
func CardHold(rule string) time.Duration { return cardHolds[rule] }

// waits are how long the factory looks away from a case of a rule once the
// project agent found that its cause ends by itself.
var waits = map[string]time.Duration{
	RunnerRule + NoRoomWords:                time.Hour,
	RunnerRule + MainRoomWords:              time.Hour,
	"CNPG instance not ready for 5 minutes": 15 * time.Minute,
	"A node is not ready or gone":           15 * time.Minute,
	"Factory telemetry stopped":             15 * time.Minute,
	"Chain poller stopped":                  15 * time.Minute,
	"Forgejo 5xx rate above 5 %":            15 * time.Minute,
}

// Wait is how long the choice to wait lasts on rule, 0 for a rule that does
// not offer it.
func Wait(rule string) time.Duration { return waits[rule] }

// DoneWait is how long an alert of rule has to clear after a human did the
// work.
func DoneWait(rule string) time.Duration {
	if w := Wait(rule); w > 0 {
		return w
	}
	return 15 * time.Minute
}

// Firing is one firing of an alert, held ones too: Cause tells the causes of
// one rule's events apart, "" for a rule that clears. Analysis is the card
// that looks for the cause of the rule's repetition, on the firing it was
// filed for.
type Firing struct {
	ID                                   int64
	Repository, Rule, Cause, Fingerprint string
	Event                                bool
	StartedAt                            time.Time
	EndedAt                              *time.Time
	Analysis                             string
}

// RepeatWindow is how far back the firings of a rule count, and EpisodeGap the
// pause after which a firing is an episode of its own.
const (
	RepeatWindow = 7 * 24 * time.Hour
	EpisodeGap   = time.Hour
)

// The bound past which a rule's firings are work: either of the two.
const (
	RepeatEpisodes = 3
	RepeatMinutes  = 60
)

// Repeat is how often a rule fired in a window: its episodes, the minutes in
// which a series of it fired, and each span that it fired without a pause.
type Repeat struct {
	Episodes, Minutes int
	Spans             []Span
}

// Span is one stretch of time in which a rule fired.
type Span struct{ From, To time.Time }

// CountRepeat counts firings between from and to. Series that fire at the same
// time are one span. An event has a start alone, so its minutes are 0.
func CountRepeat(firings []Firing, from, to time.Time) Repeat {
	firings = slices.Clone(firings)
	slices.SortFunc(firings, func(a, b Firing) int { return a.StartedAt.Compare(b.StartedAt) })
	var r Repeat
	var total time.Duration
	for _, f := range firings {
		s := Span{f.StartedAt, to}
		switch {
		case f.Event:
			s.To = s.From
		case f.EndedAt != nil && f.EndedAt.Before(to):
			s.To = *f.EndedAt
		}
		if s.From.Before(from) {
			s.From = from
		}
		if s.To.Before(s.From) || s.From.After(to) || f.Event && f.StartedAt.Before(from) {
			continue
		}
		last := len(r.Spans) - 1
		if last >= 0 && !s.From.After(r.Spans[last].To) {
			if s.To.After(r.Spans[last].To) {
				total += s.To.Sub(r.Spans[last].To)
				r.Spans[last].To = s.To
			}
			continue
		}
		if last < 0 || s.From.Sub(r.Spans[last].To) >= EpisodeGap {
			r.Episodes++
		}
		r.Spans, total = append(r.Spans, s), total+s.To.Sub(s.From)
	}
	r.Minutes = int(total / time.Minute)
	return r
}

// Passes reports whether r reached the bound, or twice seen where a human
// decided to live with the count seen.
func (r Repeat) Passes(seen Repeat) bool {
	return r.Episodes >= max(RepeatEpisodes, 2*seen.Episodes) || r.Minutes >= max(RepeatMinutes, 2*seen.Minutes)
}
