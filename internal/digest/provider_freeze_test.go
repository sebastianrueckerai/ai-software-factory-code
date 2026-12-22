package digest_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// proofFreeze is a card whose session of attempt on minute 180 to 192 the provider refused with a limit that
// resets at minute 600, the grant of a session at minute 150 before it; now is the clock's minute.
func proofFreeze(t *testing.T, now int) *digestWorld {
	g := newDigest(t, now, nil)
	g.event(150, kernel.EventSessionGranted, "sebastian", map[string]any{"sessions": 1})
	g.session(180, 192, 1, string(activityio.OutcomeProviderRefused))
	g.line(192, cardfaces.StepProviderRefused, map[string]any{"status": 429, "reason": "provider limit for class big",
		"backoff_s": 24480, "words": "rate limit exceeded, resets at 17:04:50 UTC"})
	return g
}

// A named provider limit freezes the card for the interval its provider_refused line names: the wait is
// the provider's, so no wait flags inside it and a check-in the freeze refused flags nothing. Past the
// reset the ladder's own wait is the card's and the check-in outside the freeze flags.
// The owned wait itself has no exported reader; the flags are its only surface.
func TestADigestIsQuietInsideTheFreeze(t *testing.T) {
	for _, at := range []int{193, 300, 420, 599} {
		t.Run(fmt.Sprintf("at +%d", at), func(t *testing.T) {
			g := proofFreeze(t, at)
			g.line(300, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": sessionfacts.CheckinRefusedReason + "class frozen"})
			if got := g.digest().Flags; len(got) != 0 {
				t.Fatalf("Flags = %v, want none inside the freeze", got)
			}
		})
	}
	t.Run("past the reset", func(t *testing.T) {
		g := proofFreeze(t, 620)
		g.line(300, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": sessionfacts.CheckinRefusedReason + "class frozen"})
		g.line(610, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": sessionfacts.CheckinRefusedReason + "overloaded"})
		if want := []carddigest.DigestFlag{{Name: "checkin_refused", Detail: carddigest.ClockText(g.at(610))}}; !slices.Equal(g.digest().Flags, want) {
			t.Fatalf("Flags = %v, want the check-in outside the freeze to flag: %v", g.digest().Flags, want)
		}
	})
}
