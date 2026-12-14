package digest_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// proofFreeze is a card whose session of attempt on minute 180 to 192 the provider refused with a limit that
// resets at +10:00, the grant of a session at +2:30 before it; now is the clock's minute.
func proofFreeze(t *testing.T, now int) *digestWorld {
	g := newDigest(t, now, nil)
	g.event(150, kernel.EventSessionGranted, "sebastian", map[string]any{"sessions": 1})
	g.session(180, 192, 1, string(factoryd.OutcomeProviderRefused))
	g.line(192, factoryd.StepProviderRefused, map[string]any{"status": 429, "reason": "provider limit for class big",
		"backoff_s": 24480, "words": "rate limit exceeded, resets at 17:04:50 UTC"})
	return g
}

// A fifth refusal backs off 30 m. The wait ages from the retry's due time, the refusal's line at +0:12 plus
// its 1800 s: 31 m after the line it is 1 m past due, inside the 30 m bound. 61 m after, it is 31 m past.
func TestProviderBackoffAgesFromTheDueRetry(t *testing.T) {
	for _, tc := range []struct {
		now  int
		want []factoryd.DigestFlag
	}{
		{43, nil},
		{73, []factoryd.DigestFlag{proofFlag("wait_over_bound", "provider_backoff since +0:42")}},
	} {
		t.Run(fmt.Sprintf("at +%d", tc.now), func(t *testing.T) {
			g := newDigest(t, tc.now, nil)
			g.session(10, 12, 5, string(factoryd.OutcomeProviderRefused))
			g.line(12, factoryd.StepProviderRefused, map[string]any{"status": 529, "reason": "overloaded", "backoff_s": 1800})
			if got := g.digest().Flags; !slices.Equal(got, tc.want) {
				t.Fatalf("Flags = %v, want %v", got, tc.want)
			}
		})
	}
}

// A named provider limit freezes the card for the interval its provider_refused line names: the wait is
// the provider's, so no wait flags inside it and a check-in the freeze refused flags nothing. Past the
// reset the ladder's own wait is the card's and the check-in outside the freeze flags.
// The owned wait itself has no exported reader; the flags are its only surface.
func TestADigestIsQuietInsideTheFreeze(t *testing.T) {
	for _, at := range []int{193, 300, 420, 599} {
		t.Run(fmt.Sprintf("at +%d", at), func(t *testing.T) {
			g := proofFreeze(t, at)
			g.line(300, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": factoryd.CheckinRefusedReason + "class frozen"})
			if got := g.digest().Flags; len(got) != 0 {
				t.Fatalf("Flags = %v, want none inside the freeze", got)
			}
		})
	}
	t.Run("past the reset", func(t *testing.T) {
		g := proofFreeze(t, 620)
		g.line(300, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": factoryd.CheckinRefusedReason + "class frozen"})
		g.line(610, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": factoryd.CheckinRefusedReason + "overloaded"})
		if want := []factoryd.DigestFlag{proofFlag("checkin_refused", "+10:10")}; !slices.Equal(g.digest().Flags, want) {
			t.Fatalf("Flags = %v, want the check-in outside the freeze to flag: %v", g.digest().Flags, want)
		}
	})
}

// A check-in the provider refused before the freeze arms still flags, since suppression is scoped to the
// freeze's interval. A session the freeze emptied without a push flags not, because the limit bought the quiet.
func TestACheckinRefusedBeforeTheFreezeFlags(t *testing.T) {
	g := newDigest(t, 300, nil)
	g.event(150, kernel.EventSessionGranted, "sebastian", map[string]any{"sessions": 1})
	g.line(160, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": factoryd.CheckinRefusedReason + "overloaded"})
	g.session(180, 192, 1, string(factoryd.OutcomeProviderRefused))
	g.line(192, factoryd.StepProviderRefused, map[string]any{"status": 429, "reason": "provider limit for class big",
		"backoff_s": 24480, "words": "rate limit exceeded, resets at 17:04:50 UTC"})
	if want := []factoryd.DigestFlag{proofFlag("checkin_refused", "+2:40")}; !slices.Equal(g.digest().Flags, want) {
		t.Fatalf("Flags = %v, want the check-in before the freeze to flag and the emptied session to flag nothing: %v", g.digest().Flags, want)
	}
}
