package messenger_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// No ask wakes the agent: the Waker reads none of a factory card's, a month
// cap's, a chat budget's, a plan's or factoryd's own human card's. Each climbs
// to rung 2 on its own or reaches the human. The cursor stays where the
// Waker's own rows leave it.
func TestNoAskWakesTheAgent(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	before := wakeCursorOf(t, r.s, "sf/wake")
	for _, detail := range []map[string]any{
		{"ask": "3 rolls failed since the last one merged. Retry the roll?", "source": factoryd.SourceRollFailed},
		{"ask": "The month cap is reached. Raise it?", "source": factoryd.SourceMonthCap},
		{"ask": "The judgment budget of 50.00 EUR for 2026-11 is spent: raise it?", "source": factoryd.SourceChatBudget},
		{"question": "Confirmation of the spec and the criteria of plan revision 6", "revision": 6, "index": 1, "kind": factoryd.QuestionConfirmation,
			"settled": "the same plan as revision 5, confirmed there"},
		{"question": "Which database?", "revision": 6, "index": 2, "choices": []string{"Postgres", "SQLite"}},
		{"question": "Which queue?", "revision": 6, "index": 3, "case_id": 31, "case_kind": string(factoryd.CasePlanQuestion), "comment": 501},
		{"ask": "3 rolls failed since the last one merged. Retry the roll?", "source": factoryd.SourceRollFailed, "held": true},
		{"ask": "Use a replica?", "comment": 27247},
	} {
		if _, err := r.s.Record(t.Context(), kernel.Event{Repository: "sf/wake", TaskID: "t-ask", Kind: factoryd.EventQuestionAsked, Via: factoryd.ViaFactoryd, Detail: detail}); err != nil {
			t.Fatal(err)
		}
		r.drain(t)
		if calls := r.starter.recorded(); len(calls) != 0 || wakeCursorOf(t, r.s, "sf/wake") != before {
			t.Fatalf("%v: wakes %+v, cursor %d; want none and the cursor at %d", detail, calls, wakeCursorOf(t, r.s, "sf/wake"), before)
		}
	}
}

// A wake that fails leaves the cursor behind and cools the project down a
// minute; inside the cooldown no new start, after it the same cause starts.
func TestAFailedTurnRetriesAfterTheCooldown(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	r.starter.setErr(errors.New("the wake did not run"))
	id := wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d starts, want the one failed start", len(calls))
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got >= id {
		t.Fatalf("the cursor moved to %d past the unhandled event %d", got, id)
	}
	if keys := wakeKeys(t, r.s, "sf/wake"); !slices.Contains(keys, "cooldown") {
		t.Fatalf("no cooldown mark among %v", keys)
	}
	r.advance(30 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d starts inside the cooldown, want 1", len(calls))
	}
	r.advance(31 * time.Second)
	r.starter.setErr(nil)
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 2 || !strings.Contains(calls[1].text, "Raise the month cap?") {
		t.Fatalf("the retry after the cooldown = %+v", calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < id {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id)
	}
}
