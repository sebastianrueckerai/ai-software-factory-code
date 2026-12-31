package messenger_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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

// A case handed to rung 2's wake again before its first row woke anyone is one ask of the batch:
// the wake counts it once, names it once, and marks both rows, so a batch read again wakes nothing.
func TestACaseClimbedTwiceInOneBatchWakesAsOneAsk(t *testing.T) {
	r := wakeNewRig(t, nil)
	first, id := wakeClimbCase(t, r.s, "sf/wake", "t-1", "Approve the merge?", casekinds.CaseMergeApproval)
	if _, err := r.s.Record(t.Context(), kernel.Event{Repository: "sf/wake", TaskID: "t-1", Kind: kernel.EventCaseClimbed, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail: map[string]any{"case_id": id, "rung": 2, "kind": string(casekinds.CaseMergeApproval), "problem": "Approve the merge?"}}); err != nil {
		t.Fatal(err)
	}
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 || len(calls[0].cases) != 1 || calls[0].cases[0] != id {
		t.Fatalf("the wakes = %+v, want one about case %d", calls, id)
	}
	if !strings.HasPrefix(calls[0].text, "Wake: 1 case waits for the factory agent: ") || strings.Count(calls[0].text, "Approve the merge?") != 1 {
		t.Fatalf("the wake's text = %q, want the one case counted and named once", calls[0].text)
	}
	wakeSetCursor(t, r.s, "sf/wake", first-1)
	r.advance(11 * time.Second)
	r.drain(t)
	if n := len(r.starter.recorded()); n != 1 {
		t.Fatalf("%d wakes after the batch read again, want 1", n)
	}
}

// A case's wake states its turn's time on its first line: limits.case_turn_time,
// 10m when the policy names none.
func TestACaseWakeStatesItsTurnsTime(t *testing.T) {
	for _, c := range []struct {
		turn time.Duration
		line string
	}{{0, "This turn has 10m; past it, its last call may only end the case."}, {7 * time.Minute, "This turn has 7m; past it, its last call may only end the case."}} {
		r := wakeNewRig(t, nil)
		r.w.Current = func() policy.Version {
			return policy.Version{Tree: policy.Tree{Projects: wakeProject(), Document: policy.Document{Limits: policy.Limits{CaseTurnTime: c.turn}}}}
		}
		wakeClimbCase(t, r.s, "sf/wake", "t-1", "Approve the merge?", casekinds.CaseMergeApproval)
		r.drain(t)
		calls := r.starter.recorded()
		if len(calls) != 1 {
			t.Fatalf("%d wakes, want 1", len(calls))
		}
		first, _, _ := strings.Cut(calls[0].text, "\n")
		if !strings.HasPrefix(first, "Wake: 1 case waits for the factory agent: ") || !strings.HasSuffix(first, ". "+c.line) {
			t.Errorf("the wake's first line = %q, want it to end on %q", first, c.line)
		}
	}
}

// The wake on a human card's question names the calls that end its case,
// by the choices rung 2 may take and those a human alone takes; a card
// with no choice gets the common end.
func TestTheWakeSaysHowACardsChoiceIsAnswered(t *testing.T) {
	noted, park := cases.QuestionChoice{Value: "noted", Label: "Noted"}, cases.QuestionChoice{Value: "park", Label: "Not now"}
	const returned = "An alert fires\n" + factoryd.AlertReturned + " A note closed an earlier case of it on 29 December at 03:12 UTC: Noted."
	for name, tc := range map[string]struct {
		takes, humans []cases.QuestionChoice
		end           string
		statement     string
	}{
		"an alert that returned after a note": {nil, []cases.QuestionChoice{noted, park},
			"End case %d with one call: `hand_up` with `case_id` %d. Put the cause of the alert and the change that removes it in `found`, and recommend no choice.\n", returned},
		"both": {[]cases.QuestionChoice{noted}, []cases.QuestionChoice{park},
			"End case %d in one of two ways. Call `answer` with `case_id` %d, a choice's value as `choice` and your note as `text`. Or call `hand_up` with `case_id` %d and a choice's value as the recommended answer. Only a human takes these choices: `park` (Not now).\n", "An alert fires"},
		"a human's alone": {nil, []cases.QuestionChoice{park},
			"End case %d with one call: `hand_up` with `case_id` %d and a choice's value as the recommended answer. Only a human takes these choices: `park` (Not now).\n", "An alert fires"},
		"no choice": {nil, nil, "End case %d with answer and its case_id, or with hand_up, its case_id and the recommended action.\n", "An alert fires"},
	} {
		t.Run(name, func(t *testing.T) {
			r := wakeNewRig(t, nil)
			r.w.Statement = func(context.Context, int64) (string, error) { return tc.statement, nil }
			r.w.Choices = func(context.Context, int64) (takes, humans []cases.QuestionChoice, err error) {
				return tc.takes, tc.humans, nil
			}
			_, id := wakeClimbCase(t, r.s, "sf/wake", "t-1", "An alert fires", casekinds.CaseHumanCard)
			r.drain(t)
			calls := r.starter.recorded()
			if want := strings.ReplaceAll(tc.end, "%d", strconv.FormatInt(id, 10)); len(calls) != 1 || !strings.Contains(calls[0].text+"\n", "\n"+want) {
				t.Fatalf("the wakes %+v, want one that ends %q", calls, want)
			}
		})
	}
}
