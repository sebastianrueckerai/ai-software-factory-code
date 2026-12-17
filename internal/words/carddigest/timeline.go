package carddigest

import "time"

// LadderBackoffMax is the longest backoff the refusal ladder waits. A
// provider_refused line whose backoff runs past it is the provider-limit
// wait's, whose BackoffS names the seconds from the refusal to the reset
// the provider set.
const LadderBackoffMax = 30 * time.Minute

// limitAhead reports whether a provider refusal at at, waiting backoff,
// is the provider-limit wait's — its backoff outlasts the ladder's longest
// — and its reset lies after now.
func limitAhead(at time.Time, backoff time.Duration, now time.Time) bool {
	return backoff > LadderBackoffMax && !at.IsZero() && now.Before(at.Add(backoff))
}

// FreezeSpan is one provider-limit freeze of a card's life: from the
// refusal that named a reset, to that reset.
type FreezeSpan struct {
	Since, Until time.Time `json:"-"`
}
