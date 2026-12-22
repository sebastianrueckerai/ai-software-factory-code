package messenger_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// A case handed to rung 2 wakes one turn on the venue human's inbox, its
// birth kind case_climbed and the case named, and the cursor moves past the
// event. A reprocessed batch wakes once: the row read again, with the cursor
// set back, finds its mark standing. The same case handed to rung 2 again by a
// row of its own wakes a second time.
func TestAClimbedCaseWakesOneTurnOnceOnTheInbox(t *testing.T) {
	r := wakeNewRig(t, nil)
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

// heldStarter is the wake seam of a factoryd that stops during the turn: StartWake returns only once
// released.
type heldStarter struct{ called, release chan struct{} }

func (h heldStarter) StartWake(context.Context, string, string, int64, string, string, []string, ...int64) error {
	h.called <- struct{}{}
	<-h.release
	return errors.New("the process is gone")
}

// A wake turn's mark and cursor land when the turn ends, so a factoryd that stops during the turn leaves
// both behind: the next factoryd's Waker wakes the same case again at its first pass.
func TestAWakeTurnARestartCutWakesAgain(t *testing.T) {
	r := wakeNewRig(t, nil)
	climbed := wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	held := heldStarter{called: make(chan struct{}, 1), release: make(chan struct{})}
	gone := &messenger.Waker{Store: r.s, Start: held, Now: r.w.Now, Current: r.w.Current}
	t.Cleanup(func() {
		close(held.release)
		gone.Drain()
	})
	if err := gone.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-held.called

	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 || len(calls[0].cases) != 1 || !strings.Contains(calls[0].text, "Raise the month cap?") {
		t.Fatalf("the next factoryd's wakes = %+v, want one on the case", calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < climbed {
		t.Fatalf("the cursor %d stayed behind the climb %d", got, climbed)
	}
}

// A wake row a stopped factoryd left queued is its wake, which the next
// factoryd sends again from the same events: the row goes, so no turn reads
// the wake twice. A human's queued words and a landed wake stay.
func TestDropQueuedWakesLeavesTheHumansWordsAndLandedWakes(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	add := func(m messenger.ChatMessage) int64 {
		t.Helper()
		m.Conversation = 2
		id, err := s.AddChatMessage(ctx, "sf/wake", "sebastian", m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	orphan := add(messenger.ChatMessage{Role: "user", Content: "Wake: 1 case waits", Queued: true, BirthKind: "case_climbed"})
	human := add(messenger.ChatMessage{Role: "user", Content: "and the board?", Queued: true})
	landed := add(messenger.ChatMessage{Role: "user", Content: "Wake: 1 case waits", BirthKind: "case_climbed"})
	poke := add(messenger.ChatMessage{Role: "assistant", Kind: messenger.MessagePoke, TaskID: "t-1", BirthKind: "question_asked", Queued: true})

	n, err := s.DropQueuedWakes(ctx)
	if err != nil || n != 1 {
		t.Fatalf("DropQueuedWakes = %d, %v; want 1", n, err)
	}
	rows, err := s.ChatMessages(ctx, "sf/wake", "sebastian", 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, m := range rows {
		got = append(got, m.ID)
	}
	if len(got) != 3 || got[0] != human || got[1] != landed || got[2] != poke {
		t.Fatalf("rows left = %v; want [%d %d %d] (the orphan %d gone)", got, human, landed, poke, orphan)
	}
}
