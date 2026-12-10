package messenger_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A wake whose venue is gone is not a failure to retry: the watch row goes
// with the thread, the cursor moves past the move, and a later climbed case on
// the same project still wakes.
func TestAGoneVenueDropsItsWatch(t *testing.T) {
	r := wakeNewRig(t, "wake_venue", nil)
	conv, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
		t.Fatal(err)
	}
	r.starter.gone = map[int64]bool{conv: true}
	wakeMove(t, r.s, "sf/wake", "t-1", "board")
	r.drain(t)
	if ws, err := r.s.ChatWatchesFor(t.Context(), "sf/wake", "t-1"); err != nil {
		t.Fatal(err)
	} else if len(ws) != 0 {
		t.Fatalf("the watch outlived its venue: %+v", ws)
	}
	wakeClimb(t, r.s, "sf/wake", "t-1", "Where does the cache live?")
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 2 || calls[1].birth != factoryd.EventCaseClimbed {
		t.Fatalf("the wakes are %+v, want the refused card wake then case_climbed", calls)
	}
}

// A due timer on a gone venue drops its row instead of holding the cooldown:
// the sweep does not retry it.
func TestAGoneVenueDropsItsTimer(t *testing.T) {
	r := wakeNewRig(t, "wake_venue", map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
	})
	conv, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, r.clock.Add(-time.Minute), "Check the mirror.", "", "time"); err != nil {
		t.Fatal(err)
	}
	r.starter.gone = map[int64]bool{conv: true}
	r.drain(t)
	r.advance(2 * time.Minute)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes, want 1 (the refused timer wake, never retried): %+v", len(calls), calls)
	}
}
