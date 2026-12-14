package messenger_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The wake text lists each case with its card ref and reads the problem its
// climb carries; no rule of the old prose follows it.
func TestTheWakeTextNamesTheCardsOfItsCases(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	if err := r.s.CreateTask(t.Context(), kernel.Task{ID: "t-1", Kind: "agent", Status: "waiting-human",
		Repository: "sf/wake", IssueNumber: 40, Objective: "Use a replica?", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	wakeClimb(t, r.s, "sf/wake", "t-1", "Use a replica?")
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	text := calls[0].text
	for _, want := range []string{
		"Wake: 1 case waits for the factory agent: #40.",
		"#40: Use a replica?",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the wake text %q misses %q", text, want)
		}
	}
	for _, gone := range []string{"Settle what", "Read each card", "already answered", "a human"} {
		if strings.Contains(text, gone) {
			t.Fatalf("the wake text %q still holds %q", text, gone)
		}
	}
}

// A case whose statement offers extend ends with give_room beside answer. A
// case that offers none, or names extend as not offered, ends with answer as
// before.
func TestTheWakeNamesGiveRoomWhereTheCaseOffersRoom(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	statements := map[string]string{
		"Grant the cap?":    "Case: the session cap\n- extend\n- close",
		"Fund the build?":   "Case: the budget floor\n- extend, with money false: with money true, the project has 0.00 EUR left this month\n- close",
		"Merge the branch?": "Case: a question\n- extend: not offered: this card asked a question, not for room\n- close",
	}
	ids := map[string]int64{}
	byID := map[int64]string{}
	for i, problem := range []string{"Grant the cap?", "Fund the build?", "Merge the branch?"} {
		_, caseID := wakeClimbCase(t, r.s, "sf/wake", fmt.Sprintf("t-%d", i+1), problem, factoryd.CaseOther)
		ids[problem], byID[caseID] = caseID, problem
	}
	r.w.Statement = func(_ context.Context, id int64) (string, error) { return statements[byID[id]], nil }
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	room := "End case %d with give_room for more room, with answer and its case_id for its other actions, or with attach_analysis, its case_id and the recommended action."
	plain := "End case %d with answer and its case_id, or with attach_analysis, its case_id and the recommended action."
	for problem, end := range map[string]string{"Grant the cap?": room, "Fund the build?": room, "Merge the branch?": plain} {
		if want := fmt.Sprintf(end, ids[problem]); !strings.Contains(calls[0].text, want) {
			t.Errorf("the wake for %q lacks %q:\n%s", problem, want, calls[0].text)
		}
	}
}

// The wake line counts cases in the singular and the plural: one case waits,
// two cases wait, then the cards they wait on, whose task ids the wake
// carries typed for its turn and the inbox.
func TestTheWakeTextCountsItsCases(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	wakeClimb(t, r.s, "sf/wake", "t-2", "Fund the build?")
	wakeClimb(t, r.s, "sf/wake", "t-3", "Merge the branch?")
	r.advance(11 * time.Second)
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 2 {
		t.Fatalf("%d wakes, want 2: %+v", len(calls), calls)
	}
	for i, want := range []string{
		"Wake: 1 case waits for the factory agent: t-1.",
		"Wake: 2 cases wait for the factory agent: t-2, t-3.",
	} {
		if !strings.HasPrefix(calls[i].text, want) {
			t.Fatalf("wake %d's text %q does not open %q", i, calls[i].text, want)
		}
	}
	for i, want := range [][]string{{"t-1"}, {"t-2", "t-3"}} {
		if !slices.Equal(calls[i].cards, want) {
			t.Errorf("wake %d carries the cards %q, want %q", i, calls[i].cards, want)
		}
	}
}

// The marks and the cursor are rows, so a restart changes nothing: what one
// Waker handled stays handled, and what it left blocked still starts.
func TestTheMarksSurviveARestart(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	wakeClimb(t, r.s, "sf/wake", "t-2", "Fund the build?")
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes, want the one before the restart", len(calls))
	}
	second := &wakeStarter{}
	w2 := &factoryd.Waker{Store: r.s, Start: second, Now: r.w.Now, Current: r.w.Current}
	r.advance(11 * time.Second)
	if err := w2.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	w2.Drain()
	calls := second.recorded()
	if len(calls) != 1 || !strings.Contains(calls[0].text, "Fund the build?") ||
		strings.Contains(calls[0].text, "Raise the month cap?") {
		t.Fatalf("the restart's wake = %+v, want only the blocked case", calls)
	}
}
