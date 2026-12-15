package messenger_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The card's own ask and a monitor's reach the inbox in one pass. The monitor's
// withdrawal names its case, so it settles that row alone, and another monitor's
// ask moves on.
func TestTheInboxSettlesAMonitorsAskByItsCase(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("sebastian"))
	ctx, s := r.ctx, r.s
	r.task(kernel.Task{ID: "t-1", Kind: "agent", Repository: "sf/code", IssueNumber: 603, Status: "waiting-human", Objective: "Session store", Track: "direct"})
	r.pass()
	const flagged = "This card's run has not moved or answered for more than 30 minutes. Rescue the work into a new card?"
	flag, _, err := s.OpenCase(ctx, factoryd.Case{TaskID: "t-1", Repository: "sf/code", Kind: factoryd.CaseMonitorFlag, StateKey: "wait_over_bound|x", Problem: flagged})
	if err != nil {
		t.Fatal(err)
	}
	// the flag's face follows rung 2's hand-up, which passes it through the door
	if _, err := s.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: flag.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: factoryd.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	record := func(kind string, detail map[string]any) {
		t.Helper()
		r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", IssueNumber: 603, Kind: kind, Detail: detail})
	}
	record(kernel.EventQuestionAsked, map[string]any{"question": "Use a replica?"})
	record(kernel.EventQuestionAsked, map[string]any{"question": flagged, "case_id": flag.ID, "case_kind": string(factoryd.CaseMonitorFlag)})
	r.pass()
	record(kernel.EventQuestionWithdrawn, map[string]any{"case_id": flag.ID, "case_kind": string(factoryd.CaseMonitorFlag), "reason": "the wait ended"})
	r.pass()
	events, err := s.TaskEvents(ctx, "t-1", 500)
	if err != nil {
		t.Fatal(err)
	}
	rows := r.inbox("sf/code", "sebastian")
	asks, err := s.ChatAsks(ctx, "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if want := "The flag on #603 (Session store) needs you no more: the wait ended."; len(rows) != 3 || len(asks) != 3 || rows[2].Content != want {
		t.Fatalf("the inbox = %+v, asks %+v; want the two asks and the withdrawal %q", rows, asks, want)
	}
	askRows := make([]factoryd.ChatMessage, len(asks))
	for i, a := range asks {
		askRows[i] = a.ChatMessage
	}
	for read, got := range map[string][]factoryd.ChatMessage{"ChatMessages": rows[:2], "ChatAsks": askRows[:2]} {
		var words []string
		for _, m := range got {
			words = append(words, factoryd.SettleOf(m, events, "waiting-human", false).Word)
		}
		if !slices.Equal(words, []string{"", "withdrawn"}) {
			t.Fatalf("%s: the asks settle as %q, want the card's own open and the monitor's withdrawn", read, words)
		}
	}

	// on the card once it ended, the monitor's ask that asks its issue
	// closed stays open until a row names its case, and another monitor's
	// ask moves on
	if _, err := s.DB().Exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-1'`); err != nil {
		t.Fatal(err)
	}
	var faced []int64
	flagAsks := map[string]string{"issue_open_after_end": "This card ended, and its issue is still open. Close the issue?", "checkin_cut": "This card's last session went unjudged because its check ended early."}
	for _, flag := range []string{"issue_open_after_end", "checkin_cut"} {
		c, _, err := s.OpenCase(ctx, factoryd.Case{TaskID: "t-1", Repository: "sf/code", Kind: factoryd.CaseMonitorFlag, StateKey: flag + "|x", Problem: flagAsks[flag]})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: factoryd.StepHandedUp}); err != nil {
			t.Fatal(err)
		}
		faced = append(faced, c.ID)
		record(kernel.EventQuestionAsked, map[string]any{"question": flagAsks[flag], "case_id": c.ID, "case_kind": string(factoryd.CaseMonitorFlag), "flag": flag})
	}
	endedWords := func() []string {
		t.Helper()
		r.pass()
		rows := r.inbox("sf/code", "sebastian")
		if len(rows) < 5 {
			t.Fatalf("the inbox = %+v; want the two asks as its fourth and fifth rows", rows)
		}
		events, err := s.TaskEvents(ctx, "t-1", 500)
		if err != nil {
			t.Fatal(err)
		}
		var words []string
		for _, m := range rows[3:5] {
			words = append(words, factoryd.SettleOf(m, events, "done", false).Word)
		}
		return words
	}
	if words := endedWords(); !slices.Equal(words, []string{"", "moved on"}) {
		t.Fatalf("the ended card's monitor asks settle as %q, want the issue's open and the other moved on", words)
	}
	record(kernel.EventQuestionWithdrawn, map[string]any{"case_id": faced[0], "reason": "the issue is closed"})
	if words := endedWords(); !slices.Equal(words, []string{"withdrawn", "moved on"}) {
		t.Fatalf("after the issue's withdrawal the asks settle as %q, want the issue's withdrawn", words)
	}
}
