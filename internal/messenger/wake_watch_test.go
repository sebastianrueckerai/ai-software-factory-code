package messenger_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A watched card's move wakes one turn on the watching thread at assisted. A
// second move inside a minute wakes nobody and a move after a minute wakes
// again. A manual project's watched card wakes nobody while its cursor still
// moves.
func TestAWatchedCardsMoveWakesItsThread(t *testing.T) {
	r := wakeNewRig(t, "wake", map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
		"manual":    {Repository: "sf/manual", Autonomy: policy.AutonomyManual, Notify: []string{"sebastian"}},
	})
	conv, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	manualConv, err := r.s.NewConversation(t.Context(), "sf/manual", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.AddChatWatch(t.Context(), "sf/manual", "sebastian", manualConv, "t-9"); err != nil {
		t.Fatal(err)
	}
	idManual := wakeMove(t, r.s, "sf/manual", "t-9", factoryd.ViaFactoryd)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes on the manual project, want 0: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/manual"); got < idManual {
		t.Fatalf("the manual cursor %d stayed behind its event %d", got, idManual)
	}
	id1 := wakeMove(t, r.s, "sf/wake", "t-1", factoryd.ViaFactoryd)
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != factoryd.WakeCard ||
		!strings.Contains(c.text, "t-1") {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d about t-1", c, conv)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < id1 {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id1)
	}
	id2 := wakeMove(t, r.s, "sf/wake", "t-1", factoryd.ViaFactoryd)
	r.drain(t)
	if calls = r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes after a second move inside a minute, want 1: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < id2 {
		t.Fatalf("the cursor %d stayed behind the second event %d", got, id2)
	}
	r.advance(61 * time.Second)
	wakeMove(t, r.s, "sf/wake", "t-1", factoryd.ViaFactoryd)
	r.drain(t)
	if calls = r.starter.recorded(); len(calls) != 2 {
		t.Fatalf("%d wakes after a minute, want 2: %+v", len(calls), calls)
	}
	if calls[1].birth != factoryd.WakeCard || calls[1].conversation != conv || !strings.Contains(calls[1].text, "t-1") {
		t.Fatalf("the second wake = %+v, want %s on %d about t-1", calls[1], factoryd.WakeCard, conv)
	}
}

// A due timer wakes one turn with its note on its own thread and the row is
// gone. The same pass wakes nobody again, a timer not yet due wakes nobody,
// and a row added later wakes when due.
func TestADueTimerFiresOnceOnItsThread(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	conv, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, r.clock.Add(-time.Minute), "Check the build.", "", "time"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, r.clock.Add(30*time.Minute), "Too early.", "", "time"); err != nil {
		t.Fatal(err)
	}
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != factoryd.WakeTimer ||
		!strings.Contains(c.text, "Check the build.") {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d carrying the note", c, conv)
	}
	r.drain(t)
	if calls = r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes after the row is gone, want 1: %+v", len(calls), calls)
	}
	r.advance(30 * time.Minute)
	wakeMove(t, r.s, "sf/wake", "t-1", factoryd.ViaFactoryd) // a move is not the timer's thread
	r.drain(t)
	calls = r.starter.recorded()
	if len(calls) != 2 {
		t.Fatalf("%d wakes at the second timer, want 2: %+v", len(calls), calls)
	}
	if calls[1].conversation != conv || calls[1].birth != factoryd.WakeTimer || !strings.Contains(calls[1].text, "Too early.") {
		t.Fatalf("the second wake = %+v, want %s on %d carrying the note", calls[1], factoryd.WakeTimer, conv)
	}
}

// A card's end deletes its watches and the timers bound to it, however the
// end was filed, and leaves the unbound timers alone; the card's later moves
// wake nobody.
func TestWatchesDieWithTheirCard(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	conv, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, r.clock.Add(30*time.Minute), "bound", "t-1", "time"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, r.clock.Add(time.Hour), "free", "", "time"); err != nil {
		t.Fatal(err)
	}
	idEnd, err := r.s.Record(t.Context(), kernel.Event{Repository: "sf/wake", TaskID: "t-1", Kind: factoryd.EventTaskEnded, Via: factoryd.ViaChat})
	if err != nil {
		t.Fatal(err)
	}
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes, want 0: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < idEnd {
		t.Fatalf("the cursor %d stayed behind the end %d", got, idEnd)
	}
	if ws, err := r.s.ChatWatchesFor(t.Context(), "sf/wake", "t-1"); err != nil || len(ws) != 0 {
		t.Fatalf("the watch lived on: %v, %d rows", err, len(ws))
	}
	due, err := r.s.DueChatTimers(t.Context(), "sf/wake", r.clock.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Note != "free" {
		t.Fatalf("the timers after the end = %+v, want only the unbound one", due)
	}
	wakeMove(t, r.s, "sf/wake", "t-1", factoryd.ViaFactoryd)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes on a dead watch, want 0: %+v", len(calls), calls)
	}
}

// A quiet day wakes nobody: no event and no due timer starts a turn.
func TestNoWakeWithoutAnEventOrATimer(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	for range 25 {
		r.advance(time.Hour)
		r.drain(t)
	}
	if calls := r.starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes in 25 quiet hours, want 0: %+v", len(calls), calls)
	}
}
