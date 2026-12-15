package messenger_test

import (
	"strings"
	"testing"
	"time"
)

// A second wake inside ten seconds of the last one does not start and the
// cursor waits; eleven seconds later it starts.
func TestASecondWakeInsideTheTurnGapWaits(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	capped := wakeCursorOf(t, r.s, "sf/wake")
	id := wakeClimb(t, r.s, "sf/wake", "t-2", "Fund the build?")
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes inside the turn mark, want 1: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got != capped {
		t.Fatalf("the cursor moved to %d while capped at %d", got, capped)
	}
	r.advance(11 * time.Second)
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 2 || !strings.Contains(calls[1].text, "Fund the build?") {
		t.Fatalf("the second wake after the mark = %+v", calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < id {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id)
	}
}
