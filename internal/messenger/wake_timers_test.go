package messenger_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Sixteen watches and timers are a project's cap: the seventeenth add is
// refused, an upsert of a watched card stays inside it, and a removed watch
// frees its slot. A card has one watcher: a second human's watch of it is
// refused naming the watcher, while the watcher's own moves to a new thread.
func TestAProjectHoldsSixteenWatchesAndTimersAndACardOneWatcher(t *testing.T) {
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
	if ok, err := r.s.RemoveChatWatch(t.Context(), "sf/wake", "sebastian", "t-0"); err != nil || !ok {
		t.Fatalf("the removal = %v, %v, want gone", ok, err)
	}
	if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", 1, r.clock.Add(2*time.Minute), "fits again", "", "time"); err != nil {
		t.Fatalf("the freed slot refused a timer: %v", err)
	}

	// one watch per card: another human's watch of a taken card is refused, the watcher's own moves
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
