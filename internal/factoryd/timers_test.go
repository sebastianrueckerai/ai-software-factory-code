package factoryd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The timers and watches (the concept's timers section): a member's
// thread stores its own subscriptions, the Waker fires them, and they die
// with their card. These tests run on the store beside the wake tests'
// rig.

// wakeMove records a card's move, its status change, of task on
// repository, via chat when the agent itself did it, and returns the
// event's id.
func wakeMove(t *testing.T, s *PGStore, repository, task, via string) int64 {
	t.Helper()
	id, err := s.Record(t.Context(), Event{Repository: repository, TaskID: task, Kind: EventTaskStatus, Via: via})
	if err != nil {
		t.Fatalf("record the move: %v", err)
	}
	return id
}

// A watched card's move wakes one turn on the watching thread at assisted. A second move inside
// a minute wakes nobody and a move after a minute wakes again. A manual project's watched card
// wakes nobody while its cursor still moves.
func TestWatchedCardWakesAtAssistedOnItsThread(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
		"manual":    {Repository: "sf/manual", Autonomy: policy.AutonomyManual, Notify: []string{"sebastian"}},
	})
	conv, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	manualConv, err := s.NewConversation(t.Context(), "sf/manual", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddChatWatch(t.Context(), "sf/manual", "sebastian", manualConv, "t-9"); err != nil {
		t.Fatal(err)
	}
	idManual := wakeMove(t, s, "sf/manual", "t-9", ViaFactoryd)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes on the manual project, want 0: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, s, "sf/manual"); got < idManual {
		t.Fatalf("the manual cursor %d stayed behind its event %d", got, idManual)
	}
	id1 := wakeMove(t, s, "sf/wake", "t-1", ViaFactoryd)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != "wake_card" ||
		!strings.Contains(c.text, "t-1") {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d about t-1", c, conv)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < id1 {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id1)
	}
	id2 := wakeMove(t, s, "sf/wake", "t-1", ViaFactoryd)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls = starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes after a second move inside a minute, want 1: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < id2 {
		t.Fatalf("the cursor %d stayed behind the second event %d", got, id2)
	}
	*clock = clock.Add(61 * time.Second)
	wakeMove(t, s, "sf/wake", "t-1", ViaFactoryd)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls = starter.recorded(); len(calls) != 2 {
		t.Fatalf("%d wakes after a minute, want 2: %+v", len(calls), calls)
	}
	if calls[1].birth != "wake_card" || calls[1].conversation != conv || !strings.Contains(calls[1].text, "t-1") {
		t.Fatalf("the second wake = %+v, want wake_card on %d about t-1", calls[1], conv)
	}
}

// A due timer wakes one turn with its note on its own thread and the row is gone. The same pass
// wakes nobody again, a timer not yet due wakes nobody, and a row added later wakes when due.
func TestTimerFiresOnceOnItsThread(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	conv, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, clock.Add(-time.Minute), "Check the build.", "", "time"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, clock.Add(30*time.Minute), "Too early.", "", "time"); err != nil {
		t.Fatal(err)
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != "wake_timer" ||
		!strings.Contains(c.text, "Check the build.") {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d carrying the note", c, conv)
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls = starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes after the row is gone, want 1: %+v", len(calls), calls)
	}
	*clock = clock.Add(30 * time.Minute)
	wakeMove(t, s, "sf/wake", "t-1", ViaFactoryd) // a move is not the timer's thread
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls = starter.recorded()
	if len(calls) != 2 {
		t.Fatalf("%d wakes at the second timer, want 2: %+v", len(calls), calls)
	}
	if calls[1].conversation != conv || calls[1].birth != "wake_timer" || !strings.Contains(calls[1].text, "Too early.") {
		t.Fatalf("the second wake = %+v, want wake_timer on %d carrying the note", calls[1], conv)
	}
}

// A card's end deletes its watches and the timers bound to it, however
// the end was filed, and leaves the unbound timers alone; the card's
// later moves wake nobody.
func TestWatchesDieWithTheCard(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	conv, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, clock.Add(30*time.Minute), "bound", "t-1", "time"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, clock.Add(time.Hour), "free", "", "time"); err != nil {
		t.Fatal(err)
	}
	idEnd, err := s.Record(t.Context(), Event{Repository: "sf/wake", TaskID: "t-1", Kind: EventTaskEnded, Via: ViaChat})
	if err != nil {
		t.Fatal(err)
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes, want 0: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < idEnd {
		t.Fatalf("the cursor %d stayed behind the end %d", got, idEnd)
	}
	if ws, err := s.ChatWatchesFor(t.Context(), "sf/wake", "t-1"); err != nil || len(ws) != 0 {
		t.Fatalf("the watch lived on: %v, %d rows", err, len(ws))
	}
	due, err := s.DueChatTimers(t.Context(), "sf/wake", clock.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Note != "free" {
		t.Fatalf("the timers after the end = %+v, want only the unbound one", due)
	}
	wakeMove(t, s, "sf/wake", "t-1", ViaFactoryd)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes on a dead watch, want 0: %+v", len(calls), calls)
	}
}

// A timer's wake states what its note cannot know, the open asks of its
// thread: none, then the ask row and its age once one stands open.
func TestTimerStatesTheOpenAsksOfItsThread(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	ctx := t.Context()
	conv, err := s.NewConversation(ctx, "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	fired := 0
	fire := func() string {
		t.Helper()
		if _, err := s.AddChatTimer(ctx, "sf/wake", "sebastian", conv, clock.Add(-time.Minute), "Check the Go pin", "", "time"); err != nil {
			t.Fatal(err)
		}
		if err := drainPass(t, w); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		calls := starter.recorded()
		if len(calls) != fired+1 {
			t.Fatalf("%d wakes, want %d", len(calls), fired+1)
		}
		fired++
		return calls[fired-1].text
	}
	const charge = "Timer: Check the Go pin. Run the check it stood for, then set a new timer if the thing still needs watching. "
	if got, want := fire(), charge+"Open asks of this thread: none."; got != want {
		t.Fatalf("the wake with no ask =\n%s\nwant\n%s", got, want)
	}
	*clock = clock.Add(30 * time.Minute)
	id, err := s.AddChatMessage(ctx, "sf/wake", "sebastian", ChatMessage{Role: "assistant", Kind: MessageAsk,
		Content: "Keep the file or move the line?", Choices: []string{"keep the file", "move the line"}, Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE chat_messages SET at = $1 WHERE id = $2`, clock.Add(-3*time.Hour), id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatMessage(ctx, "sf/wake", "sebastian", ChatMessage{Role: "assistant", Content: "The ask waits.", Conversation: conv}); err != nil {
		t.Fatal(err)
	}
	if got, want := fire(), fmt.Sprintf("%sOpen asks of this thread: row %d asked 3 h ago.", charge, id); got != want {
		t.Fatalf("the wake with an open ask =\n%s\nwant\n%s", got, want)
	}
	// the human's typed answer settles it
	*clock = clock.Add(30 * time.Minute)
	if _, err := s.AddChatMessage(ctx, "sf/wake", "sebastian", ChatMessage{Role: "user", Content: "move the line", Conversation: conv}); err != nil {
		t.Fatal(err)
	}
	if got, want := fire(), charge+"Open asks of this thread: none."; got != want {
		t.Fatalf("the wake after the answer =\n%s\nwant\n%s", got, want)
	}
}

// threadReads counts a Waker's reads of a thread's rows.
type threadReads struct {
	WakeStore
	n *int
}

func (r threadReads) ChatMessages(ctx context.Context, repository, login string, conversation int64, limit int) ([]ChatMessage, error) {
	*r.n++
	return r.WakeStore.ChatMessages(ctx, repository, login, conversation, limit)
}

// A timer that waits for the human fires only once its thread's ask closed by a row that started
// no turn. If its time passed with the ask open, it goes with no wake. A human's row that
// starts a turn takes that thread's human-waiting timers and no other thread's.
func TestATimerThatWaitsForTheHumanFiresOnlyOnAnAskClosedWithNoTurn(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	reads := 0
	w.Store = threadReads{WakeStore: s, n: &reads}
	ctx := t.Context()
	at := func(id int64, when time.Time) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `UPDATE chat_messages SET at = $1 WHERE id = $2`, when, id); err != nil {
			t.Fatal(err)
		}
	}
	asked := func(conv int64) int64 {
		t.Helper()
		id, err := s.AddChatMessage(ctx, "sf/wake", "sebastian", ChatMessage{Role: "assistant", Kind: MessageAsk,
			Content: "Keep the file or move the line?", Choices: []string{"keep the file", "move the line"}, Conversation: conv})
		if err != nil {
			t.Fatal(err)
		}
		at(id, clock.Add(-3*time.Hour))
		return id
	}
	timers := func(conv int64) []string {
		t.Helper()
		rows, err := s.db.QueryContext(ctx, `SELECT note FROM chat_timers WHERE repository = 'sf/wake' AND conversation = $1 ORDER BY id`, conv)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var notes []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			notes = append(notes, n)
		}
		return notes
	}
	conv, err := s.NewConversation(ctx, "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	ask := asked(conv)
	if _, err := s.AddChatTimer(ctx, "sf/wake", "sebastian", conv, clock.Add(-2*time.Minute), "Read the answer", "", WaitsHuman); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatTimer(ctx, "sf/wake", "sebastian", conv, clock.Add(-time.Minute), "Check the build", "t-1", WaitsTime); err != nil {
		t.Fatal(err)
	}
	const charge = "Timer: %s. Run the check it stood for, then set a new timer if the thing still needs watching. "
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 || calls[0].text != fmt.Sprintf(charge, "Check the build")+fmt.Sprintf("Open asks of this thread: row %d asked 3 h ago.", ask) ||
		len(calls[0].cards) != 1 || calls[0].cards[0] != "t-1" {
		t.Fatalf("the wakes while the ask stands open = %+v, want the card's timer alone, carrying t-1", calls)
	}
	if got := timers(conv); len(got) != 0 || reads != 1 {
		t.Fatalf("after the pass the thread holds the timers %q and the pass read %d threads, want none, and the card timer's thread once", got, reads)
	}

	if _, err := s.AddChatTimer(ctx, "sf/wake", "sebastian", conv, clock.Add(30*time.Minute), "Read the press", "", WaitsHuman); err != nil {
		t.Fatal(err)
	}
	other, err := s.NewConversation(ctx, "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	asked(other)
	if _, err := s.AddChatTimer(ctx, "sf/wake", "sebastian", other, clock.Add(30*time.Minute), "Read the words", "", WaitsHuman); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatTimer(ctx, "sf/wake", "sebastian", other, clock.Add(30*time.Minute), "Check the roll", "", WaitsTime); err != nil {
		t.Fatal(err)
	}
	if err := s.DropHumanTimers(ctx, "sf/wake", "sebastian", other); err != nil {
		t.Fatal(err)
	}
	if got, kept := timers(other), timers(conv); len(got) != 1 || got[0] != "Check the roll" || len(kept) != 1 || kept[0] != "Read the press" {
		t.Fatalf("after the human's words in the other thread its timers are %q and this thread's %q, want the time's alone there and this thread's untouched", got, kept)
	}
	press, err := s.AddChatMessage(ctx, "sf/wake", "sebastian", ChatMessage{Role: "user", Content: "keep the file", Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	at(press, clock.Add(-20*time.Minute))
	*clock = clock.Add(31 * time.Minute)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls = starter.recorded()
	want := fmt.Sprintf(charge, "Read the press") +
		fmt.Sprintf("It waited for the human's answer to the ask of row %d, asked 3 h ago: row %d answered it 51 min ago with “keep the file”.", ask, press)
	if len(calls) != 2 || calls[1].text != want || calls[1].cards != nil {
		t.Fatalf("the wake after the press = %+v, want\n%s\nwith no card", calls, want)
	}
}

// A thread holds one timer per card: a timer that names the card replaces
// the thread's earlier one and answers its note, whatever either waits for.
// Another thread's timer on the card and the thread's timers that name no
// card stay, and the replaced slot is inside the cap.
func TestATimerOnACardReplacesTheThreadsTimerOnIt(t *testing.T) {
	_, s, _, clock := newWakeRig(t, nil)
	add := func(conv int64, note, taskID, waits string) string {
		t.Helper()
		replaced, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, clock.Add(time.Hour), note, taskID, waits)
		if err != nil {
			t.Fatalf("add %q: %v", note, err)
		}
		return replaced
	}
	for i := range 13 {
		add(1, fmt.Sprintf("free %d", i), "", WaitsTime)
	}
	if got := add(1, "Check the merge.", "t-1", WaitsTime); got != "" {
		t.Fatalf("the first timer on t-1 replaced %q, want none", got)
	}
	add(2, "Other thread.", "t-1", WaitsTime)
	add(1, "Other card.", "t-2", WaitsTime)
	if got := add(1, "Read the answer.", "t-1", WaitsHuman); got != "Check the merge." {
		t.Fatalf("the second timer on t-1 replaced %q, want the first's note", got)
	}
	if got := add(1, "Check the roll.", "t-1", WaitsTime); got != "Read the answer." {
		t.Fatalf("the third timer on t-1 at the cap replaced %q, want the second's note", got)
	}
	rows, err := s.db.QueryContext(t.Context(), `SELECT conversation, task_id, note, waits_for FROM chat_timers WHERE task_id IS NOT NULL ORDER BY conversation, task_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var conv int64
		var task, note, waits string
		if err := rows.Scan(&conv, &task, &note, &waits); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d %s %s %s", conv, task, note, waits))
	}
	want := []string{"1 t-1 Check the roll. time", "1 t-2 Other card. time", "2 t-1 Other thread. time"}
	if !slices.Equal(got, want) {
		t.Fatalf("the bound timers = %q, want %q", got, want)
	}
	if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, clock.Add(time.Hour), "One too many.", "t-3", WaitsTime); !errors.Is(err, ErrChatWakeCap) {
		t.Fatalf("a timer on a new card at the cap = %v, want the cap", err)
	}
}

// A timer waits for time or human alone: the column's check refuses
// any other value and stores no row.
func TestATimerWaitsForAKnownThing(t *testing.T) {
	_, s, _, clock := newWakeRig(t, nil)
	for _, waits := range TimerWaits {
		if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, clock.Add(time.Minute), "n", "", waits); err != nil {
			t.Fatalf("a timer that waits for %s: %v", waits, err)
		}
	}
	for _, waits := range []string{"later", "card"} {
		_, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, clock.Add(time.Minute), "n", "t-1", waits)
		if err == nil || !strings.Contains(err.Error(), "chat_timers_waits_for_check") {
			t.Fatalf("a timer that waits for %s = %v, want the column's check", waits, err)
		}
	}
	var n int
	if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM chat_timers WHERE waits_for NOT IN ('time', 'human')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows wait for another thing (%v), want none", n, err)
	}
}

// Sixteen watches and timers are a project's cap: the seventeenth add is
// refused naming the cap, an upsert of a watched card stays inside it,
// and a removed watch frees its slot.
func TestTimerCapRefuses(t *testing.T) {
	_, s, _, clock := newWakeRig(t, nil)
	for i := range 8 {
		if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", 1, fmt.Sprintf("t-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 8 {
		if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, clock.Add(time.Duration(i)*time.Minute), "n", "", "time"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", 1, "t-0"); err != nil {
		t.Fatalf("the upsert of a watched card is inside the cap: %v", err)
	}
	_, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, clock.Add(time.Minute), "one too many", "", "time")
	if !errors.Is(err, ErrChatWakeCap) {
		t.Fatalf("the seventeenth add = %v, want the cap", err)
	}
	if !strings.Contains(err.Error(), "16 of 16") {
		t.Fatalf("the cap's refusal does not name the count: %v", err)
	}
	if ok, err := s.RemoveChatWatch(t.Context(), "sf/wake", "sebastian", "t-0"); err != nil || !ok {
		t.Fatalf("the removal = %v, %v, want gone", ok, err)
	}
	if _, err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, clock.Add(2*time.Minute), "fits again", "", "time"); err != nil {
		t.Fatalf("the freed slot refused a timer: %v", err)
	}
}

// One project's failing pass holds only that project back: the sweep
// logs its error and the other projects' timers still fire.
func TestWakerPassIsolatesProjects(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, map[string]policy.ProjectConfig{
		"one": {Repository: "sf/one", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
		"two": {Repository: "sf/two", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
	})
	w.Store = failingCursor{WakeStore: w.Store, repository: "sf/one"}
	for _, repository := range []string{"sf/one", "sf/two"} {
		if _, err := s.NewConversation(t.Context(), repository, "sebastian"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddChatTimer(t.Context(), repository, "sebastian", 1, clock.Add(-time.Minute), "Check.", "", "time"); err != nil {
			t.Fatal(err)
		}
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass returned %v, want nil: one project's error is not the sweep's", err)
	}
	if calls := starter.recorded(); len(calls) != 2 {
		t.Fatalf("%d timer wakes, want 2: %+v", len(calls), calls)
	}
}

// One watch per card: a second member's watch of a taken card refuses
// and names the watcher, while the watcher's own row still moves to a
// new thread of theirs.
func TestWatchOnePerCard(t *testing.T) {
	_, s, _, _ := newWakeRig(t, nil)
	seb, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.NewConversation(t.Context(), "sf/wake", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", seb, "t-1"); err != nil {
		t.Fatal(err)
	}
	err = s.AddChatWatch(t.Context(), "sf/wake", "bob", bob, "t-1")
	var taken *WatchTakenError
	if !errors.As(err, &taken) || taken.Login != "sebastian" {
		t.Fatalf("bob's watch of a taken card returned %v, want WatchTakenError naming sebastian", err)
	}
	seb2, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", seb2, "t-1"); err != nil {
		t.Fatalf("the watcher's own re-watch: %v", err)
	}
	if w, err := s.ChatWatchesFor(t.Context(), "sf/wake", "t-1"); err != nil || len(w) != 1 || w[0].Conversation != seb2 {
		t.Fatalf("the watch after the re-watch: %v %+v", err, w)
	}
}

// A project at autonomous with no event, timer or watch is never woken,
// however many hours pass.
func TestNoWakeWithoutAnEventOrTimer(t *testing.T) {
	w, _, starter, clock := newWakeRig(t, nil)
	for range 25 {
		*clock = clock.Add(time.Hour)
		if err := drainPass(t, w); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	}
	if calls := starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes in 25 quiet hours, want 0: %+v", len(calls), calls)
	}
}

// failingCursor makes one repository's cursor read fail, so its pass errors
// after its timer fired.
type failingCursor struct {
	WakeStore
	repository string
}

func (f failingCursor) WakeCursor(ctx context.Context, repository string) (int64, error) {
	if repository == f.repository {
		return 0, fmt.Errorf("the cursor is down")
	}
	return f.WakeStore.WakeCursor(ctx, repository)
}

// The removal narrows a table the release before wrote: a timer that
// waited for its card waits for its time, of a thread's timers on one card
// the newest stays, and the timers that name no card all stay.
func TestTheTimerRemovalLeavesOneTimerPerThreadAndCard(t *testing.T) {
	_, s, _, clock := newWakeRig(t, nil)
	ctx := t.Context()
	if _, err := s.db.ExecContext(ctx, `DROP INDEX chat_timers_thread_card;
		ALTER TABLE chat_timers DROP CONSTRAINT chat_timers_waits_for_check;
		ALTER TABLE chat_timers ADD CONSTRAINT chat_timers_waits_for_check CHECK (waits_for IN ('card', 'time', 'human'))`); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		conv              int64
		note, task, waits string
	}{
		{1, "old t-1", "t-1", "card"}, {1, "new t-1", "t-1", "human"}, {2, "t-1 elsewhere", "t-1", "card"},
		{1, "free a", "", "time"}, {1, "free b", "", "time"},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO chat_timers (repository, login, conversation, due_at, note, task_id, waits_for)
			VALUES ('sf/wake', 'sebastian', $1, $2, $3, nullif($4, ''), $5)`, r.conv, clock.Add(time.Hour), r.note, r.task, r.waits); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.ReadFile("../schema/migrations/factoryd/20261210120100_chat_timer_card_removal.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, string(file)); err != nil {
		t.Fatalf("the removal: %v", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT conversation, coalesce(task_id, ''), note, waits_for FROM chat_timers ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var conv int64
		var task, note, waits string
		if err := rows.Scan(&conv, &task, &note, &waits); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d %s %s %s", conv, task, note, waits))
	}
	want := []string{"1 t-1 new t-1 human", "2 t-1 t-1 elsewhere time", "1  free a time", "1  free b time"}
	if !slices.Equal(got, want) {
		t.Fatalf("the timers after the removal = %q, want %q", got, want)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO chat_timers (repository, login, conversation, due_at, note, task_id, waits_for)
		VALUES ('sf/wake', 'sebastian', 1, now(), 'second t-1', 't-1', 'time')`); err == nil || !strings.Contains(err.Error(), "chat_timers_thread_card") {
		t.Fatalf("a second timer of thread 1 on t-1 = %v, want the unique index", err)
	}
}
