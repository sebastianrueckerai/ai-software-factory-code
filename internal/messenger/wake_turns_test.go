package messenger_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A wake turn runs on its own goroutine, so Pass returns while it runs.
// Another project's timer fires in the same pass, the running wake's timer
// row stands, and no second wake of that project starts.
func TestAPassReturnsWhileAWakeTurnRuns(t *testing.T) {
	r := wakeNewRig(t, "wake_turns", map[string]policy.ProjectConfig{
		"a-proj": {Repository: "sf/a", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
		"b-proj": {Repository: "sf/b", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
	})
	for _, c := range []struct{ repo, note string }{{"sf/a", "Check A."}, {"sf/b", "Check B."}} {
		conv, err := r.s.NewConversation(t.Context(), c.repo, "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.s.AddChatTimer(t.Context(), c.repo, "sebastian", conv, r.clock.Add(-time.Minute), c.note, "", "time"); err != nil {
			t.Fatal(err)
		}
	}
	r.starter.block, r.starter.release = "a-proj", make(chan struct{})
	pass := make(chan error, 1)
	go func() { pass <- r.w.Pass(t.Context()) }()
	select {
	case err := <-pass:
		if err != nil {
			t.Fatalf("Pass: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Pass waited for the wake turn to run")
	}
	wakeEventually(t, "both projects' wakes started", func() bool { return len(r.starter.recorded()) == 2 })
	if due, err := r.s.DueChatTimers(t.Context(), "sf/a", *r.clock); err != nil || len(due) != 1 {
		t.Fatalf("a's due timers = %v, %v, want its row while its wake runs", due, err)
	}
	wakeEventually(t, "b's timer row gone with its wake turn", func() bool {
		due, err := r.s.DueChatTimers(t.Context(), "sf/b", *r.clock)
		return err == nil && len(due) == 0
	})
	// a pass while a's turn flies leaves a alone
	if err := r.w.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls := r.starter.recorded(); len(calls) != 2 {
		t.Fatalf("%d wakes after a second pass, want the same two: %+v", len(calls), calls)
	}
	close(r.starter.release)
	r.w.Drain()
	if due, err := r.s.DueChatTimers(t.Context(), "sf/a", *r.clock); err != nil || len(due) != 0 {
		t.Fatalf("a's due timers = %v, %v, want none once its wake ran", due, err)
	}
}

// A second wake inside ten seconds of the last one does not start and the
// cursor waits; eleven seconds later it starts.
func TestASecondWakeInsideTheTurnGapWaits(t *testing.T) {
	r := wakeNewRig(t, "wake_turns", nil)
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
