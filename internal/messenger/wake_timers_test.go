package messenger_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// wakeTimerAsk adds the ask row "Keep the file or move the line?" to conv,
// dated at.
func wakeTimerAsk(t *testing.T, s *factoryd.PGStore, conv int64, at time.Time) int64 {
	t.Helper()
	id, err := s.AddChatMessage(t.Context(), "sf/wake", "sebastian", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk,
		Content: "Keep the file or move the line?", Choices: []string{"keep the file", "move the line"}, Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	wakeDate(t, s, id, at)
	return id
}

// wakeDate sets the time of chat row id. No exported method backdates a row.
func wakeDate(t *testing.T, s *factoryd.PGStore, id int64, at time.Time) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(), `UPDATE chat_messages SET at = $1 WHERE id = $2`, at, id); err != nil {
		t.Fatal(err)
	}
}

// wakeThreadReads counts a Waker's reads of a thread's rows.
type wakeThreadReads struct {
	factoryd.WakeStore
	n *int
}

func (r wakeThreadReads) ChatMessages(ctx context.Context, repository, login string, conversation int64, limit int) ([]factoryd.ChatMessage, error) {
	*r.n++
	return r.WakeStore.ChatMessages(ctx, repository, login, conversation, limit)
}

// wakeNotes lists the notes of conv's timers, oldest first.
func wakeNotes(t *testing.T, s *factoryd.PGStore, conv int64) []string {
	t.Helper()
	rows, err := s.DB().QueryContext(t.Context(), `SELECT note FROM chat_timers WHERE repository = 'sf/wake' AND conversation = $1 ORDER BY id`, conv)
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

// A timer that waits for the human fires only once its thread's ask closed by
// a row that started no turn. If its time passed with the ask open, it goes
// with no wake. A human's row that starts a turn takes that thread's
// human-waiting timers and no other thread's.
func TestATimerThatWaitsForTheHumanFiresOnlyOnAnAskClosedWithNoTurn(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	reads := 0
	r.w.Store = wakeThreadReads{WakeStore: r.s, n: &reads}
	ctx := t.Context()
	conv, err := r.s.NewConversation(ctx, "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	ask := wakeTimerAsk(t, r.s, conv, r.clock.Add(-3*time.Hour))
	if _, err := r.s.AddChatTimer(ctx, "sf/wake", "sebastian", conv, r.clock.Add(-2*time.Minute), "Read the answer", "", factoryd.WaitsHuman); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddChatTimer(ctx, "sf/wake", "sebastian", conv, r.clock.Add(-time.Minute), "Check the build", "t-1", factoryd.WaitsTime); err != nil {
		t.Fatal(err)
	}
	const charge = "Timer: %s. Run the check it stood for, then set a new timer if the thing still needs watching. "
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 || calls[0].text != fmt.Sprintf(charge, "Check the build")+fmt.Sprintf("Open asks of this thread: row %d asked 3 h ago.", ask) ||
		len(calls[0].cards) != 1 || calls[0].cards[0] != "t-1" {
		t.Fatalf("the wakes while the ask stands open = %+v, want the card's timer alone, carrying t-1", calls)
	}
	if got := wakeNotes(t, r.s, conv); len(got) != 0 || reads != 1 {
		t.Fatalf("after the pass the thread holds the timers %q and the pass read %d threads, want none, and the card timer's thread once", got, reads)
	}
	if _, err := r.s.AddChatTimer(ctx, "sf/wake", "sebastian", conv, r.clock.Add(30*time.Minute), "Read the press", "", factoryd.WaitsHuman); err != nil {
		t.Fatal(err)
	}
	other, err := r.s.NewConversation(ctx, "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	wakeTimerAsk(t, r.s, other, r.clock.Add(-3*time.Hour))
	if _, err := r.s.AddChatTimer(ctx, "sf/wake", "sebastian", other, r.clock.Add(30*time.Minute), "Read the words", "", factoryd.WaitsHuman); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddChatTimer(ctx, "sf/wake", "sebastian", other, r.clock.Add(30*time.Minute), "Check the roll", "", factoryd.WaitsTime); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DropHumanTimers(ctx, "sf/wake", "sebastian", other); err != nil {
		t.Fatal(err)
	}
	if got, kept := wakeNotes(t, r.s, other), wakeNotes(t, r.s, conv); len(got) != 1 || got[0] != "Check the roll" || len(kept) != 1 || kept[0] != "Read the press" {
		t.Fatalf("after the human's words in the other thread its timers are %q and this thread's %q, want the time's alone there and this thread's untouched", got, kept)
	}
	press, err := r.s.AddChatMessage(ctx, "sf/wake", "sebastian", factoryd.ChatMessage{Role: "user", Content: "keep the file", Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	wakeDate(t, r.s, press, r.clock.Add(-20*time.Minute))
	r.advance(31 * time.Minute)
	r.drain(t)
	calls = r.starter.recorded()
	want := fmt.Sprintf(charge, "Read the press") +
		fmt.Sprintf("It waited for the human's answer to the ask of row %d, asked 3 h ago: row %d answered it 51 min ago with “keep the file”.", ask, press)
	if len(calls) != 2 || calls[1].text != want || calls[1].cards != nil {
		t.Fatalf("the wake after the press = %+v, want\n%s\nwith no card", calls, want)
	}
}

// A thread holds one timer per card: a timer that names the card replaces the
// thread's earlier one and answers its note, whatever either waits for.
// Another thread's timer on the card and the thread's timers that name no
// card stay, and the replaced slot is inside the cap.
func TestATimerOnACardReplacesTheThreadsTimerOnIt(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	add := func(conv int64, note, taskID, waits string) string {
		t.Helper()
		replaced, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, r.clock.Add(time.Hour), note, taskID, waits)
		if err != nil {
			t.Fatalf("add %q: %v", note, err)
		}
		return replaced
	}
	for i := range 13 {
		add(1, fmt.Sprintf("free %d", i), "", factoryd.WaitsTime)
	}
	if got := add(1, "Check the merge.", "t-1", factoryd.WaitsTime); got != "" {
		t.Fatalf("the first timer on t-1 replaced %q, want none", got)
	}
	add(2, "Other thread.", "t-1", factoryd.WaitsTime)
	add(1, "Other card.", "t-2", factoryd.WaitsTime)
	if got := add(1, "Read the answer.", "t-1", factoryd.WaitsHuman); got != "Check the merge." {
		t.Fatalf("the second timer on t-1 replaced %q, want the first's note", got)
	}
	if got := add(1, "Check the roll.", "t-1", factoryd.WaitsTime); got != "Read the answer." {
		t.Fatalf("the third timer on t-1 at the cap replaced %q, want the second's note", got)
	}
	rows, err := r.s.DB().QueryContext(t.Context(), `SELECT conversation, task_id, note, waits_for FROM chat_timers WHERE task_id IS NOT NULL ORDER BY conversation, task_id`)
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
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, r.clock.Add(time.Hour), "One too many.", "t-3", factoryd.WaitsTime); !errors.Is(err, factoryd.ErrChatWakeCap) {
		t.Fatalf("a timer on a new card at the cap = %v, want the cap", err)
	}
}

// Sixteen watches and timers are a project's cap: the seventeenth add is
// refused naming the cap, an upsert of a watched card stays inside it, and a
// removed watch frees its slot.
func TestTheSeventeenthWatchOrTimerIsRefused(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	for i := range 8 {
		if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", 1, fmt.Sprintf("t-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 8 {
		if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, r.clock.Add(time.Duration(i)*time.Minute), "n", "", "time"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", 1, "t-0"); err != nil {
		t.Fatalf("the upsert of a watched card is inside the cap: %v", err)
	}
	_, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, r.clock.Add(time.Minute), "one too many", "", "time")
	if !errors.Is(err, factoryd.ErrChatWakeCap) {
		t.Fatalf("the seventeenth add = %v, want the cap", err)
	}
	if !strings.Contains(err.Error(), "16 of 16") {
		t.Fatalf("the cap's refusal does not name the count: %v", err)
	}
	if ok, err := r.s.RemoveChatWatch(t.Context(), "sf/wake", "sebastian", "t-0"); err != nil || !ok {
		t.Fatalf("the removal = %v, %v, want gone", ok, err)
	}
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, r.clock.Add(2*time.Minute), "fits again", "", "time"); err != nil {
		t.Fatalf("the freed slot refused a timer: %v", err)
	}
}

// wakeFailingCursor makes one repository's cursor read fail, so its pass
// errors after its timer fired.
type wakeFailingCursor struct {
	factoryd.WakeStore
	repository string
}

func (f wakeFailingCursor) WakeCursor(ctx context.Context, repository string) (int64, error) {
	if repository == f.repository {
		return 0, fmt.Errorf("the cursor is down")
	}
	return f.WakeStore.WakeCursor(ctx, repository)
}

// One project's failing pass holds only that project back: the sweep logs its
// error and the other projects' timers still fire.
func TestOneProjectsFailingPassHoldsOnlyThatProjectBack(t *testing.T) {
	r := wakeNewRig(t, "wake", map[string]policy.ProjectConfig{
		"one": {Repository: "sf/one", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
		"two": {Repository: "sf/two", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
	})
	r.w.Store = wakeFailingCursor{WakeStore: r.w.Store, repository: "sf/one"}
	for _, repository := range []string{"sf/one", "sf/two"} {
		if _, err := r.s.NewConversation(t.Context(), repository, "sebastian"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.s.AddChatTimer(t.Context(), repository, "sebastian", 1, r.clock.Add(-time.Minute), "Check.", "", "time"); err != nil {
			t.Fatal(err)
		}
	}
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 2 {
		t.Fatalf("%d timer wakes, want 2: %+v", len(calls), calls)
	}
}

// One watch per card: a second human's watch of a taken card refuses and names
// the watcher, while the watcher's own row still moves to a new thread of
// theirs.
func TestAWatchBelongsToOneHumanPerCard(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	seb, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := r.s.NewConversation(t.Context(), "sf/wake", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", seb, "t-1"); err != nil {
		t.Fatal(err)
	}
	err = r.s.AddChatWatch(t.Context(), "sf/wake", "bob", bob, "t-1")
	var taken *factoryd.WatchTakenError
	if !errors.As(err, &taken) || taken.Login != "sebastian" {
		t.Fatalf("bob's watch of a taken card returned %v, want WatchTakenError naming sebastian", err)
	}
	seb2, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", seb2, "t-1"); err != nil {
		t.Fatalf("the watcher's own re-watch: %v", err)
	}
	if w, err := r.s.ChatWatchesFor(t.Context(), "sf/wake", "t-1"); err != nil || len(w) != 1 || w[0].Conversation != seb2 {
		t.Fatalf("the watch after the re-watch: %v %+v", err, w)
	}
}
