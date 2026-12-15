package messenger_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A case handed to rung 2 wakes one turn on the venue human's inbox, its
// birth kind case_climbed and the case named, and the cursor moves past the
// event. A reprocessed batch wakes once: the row read again, with the cursor
// set back, finds its mark standing. The same case handed to rung 2 again by a
// row of its own wakes a second time.
func TestAClimbedCaseWakesOneTurnOnceOnTheInbox(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	first := wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	conv, err := r.s.EnsureInbox(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != kernel.EventCaseClimbed ||
		!strings.Contains(c.text, "Raise the month cap?") || len(c.cases) != 1 {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d about the one case", c, conv)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < first {
		t.Fatalf("the cursor %d stayed behind the event %d", got, first)
	}

	wakeSetCursor(t, r.s, "sf/wake", first-1)
	r.advance(11 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes after the replay, want 1: %+v", len(calls), calls)
	}
	again := wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	wakeSetCursor(t, r.s, "sf/wake", first-1)
	r.advance(11 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 2 || len(calls[1].cases) != 1 {
		t.Fatalf("%d wakes, want a second one on the case: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < again {
		t.Fatalf("the cursor %d stayed behind the second climb %d", got, again)
	}
}
