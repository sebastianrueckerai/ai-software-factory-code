package digest_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// An ask's step holds its five parts, the answer before the next ask, and its case with the
// case's steps. The answer of the first ask is not the next ask's.
func TestACardStepReturnsTheFivePartsAndTheAnswerOfAnAsk(t *testing.T) {
	g := newDigest(t, 100, nil)
	id := g.stepClimbed(factoryd.Case{TaskID: cardID, Kind: factoryd.CaseSessionCap, StateKey: "k1", Status: factoryd.CaseOpen, Problem: "Grant one more session?", OpenedAt: g.at(29)})
	g.event(30, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more session?", "comment": 27001, "case_id": id,
		"case_kind": string(factoryd.CaseSessionCap), "reason": "the card used its sessions", "ask": "Grant one more session?", "why": "The card used its 3 sessions.",
		"info": "Session 3 pushed nothing.", "recommendation": "Grant one session.", "choices": []any{"Grant one session", "Stop the card"}})
	g.caseStep(factoryd.CaseStep{CaseID: id, Rung: 3, Actor: "sebastian", Outcome: factoryd.StepInProgress})
	want := "#1410 step 2 of 2 at " + g.stepStamp(30) + "\n" +
		"   2 +0:30   ask                    → session_cap: Grant one more session?\n" +
		"Ask: Grant one more session?\n" +
		"Why: The card used its 3 sessions.\n" +
		"Info: Session 3 pushed nothing.\n" +
		"Recommendation: Grant one session.\n" +
		"Choices: Grant one session; Stop the card\n" +
		"Answer: none yet\n" +
		fmt.Sprintf("case %d session_cap, at_human\n", id) +
		" rung 2 by factoryd → handed_up\n" +
		" rung 3 by factoryd → in_progress\n" +
		" rung 3 by sebastian → in_progress\n"
	if open := g.stepStep(cardID, 2); open != want {
		t.Fatalf("CardStep of the open ask =\n%s\nwant\n%s", open, want)
	}
	g.event(40, factoryd.EventQuestionAnswered, "sebastian", map[string]any{"answer": "Grant one session", "comment": 27002})
	g.event(50, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more?", "comment": 27003,
		"case_kind": string(factoryd.CaseSessionCap), "reason": "the card used its sessions"})
	g.event(60, factoryd.EventQuestionAnswered, "anna", map[string]any{"answer": "Stop the card", "comment": 27004})
	answered := g.stepStep(cardID, 2)
	if !strings.Contains(answered, "\nAnswer by sebastian: Grant one session\n") || strings.Contains(answered, "anna") {
		t.Fatalf("CardStep of the answered ask =\n%s\nwant sebastian's answer, not the next ask's", answered)
	}
	stepContains(t, "CardStep of the second ask", g.stepStep(cardID, 4), "\nAsk: Card 1410 asks: grant one more?\nWhy: none\n", "\nAnswer by anna: Stop the card\n")
}

// At the session cap the console's answer is a grant: it answers the ask.
func TestACardStepShowsAGrantAsTheCapAsksAnswer(t *testing.T) {
	g := newDigest(t, 100, nil)
	g.event(30, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more session?", "comment": 27001,
		"case_kind": string(factoryd.CaseSessionCap), "reason": "the card used its sessions"})
	g.event(40, factoryd.EventSessionGranted, "sebastian", map[string]any{"comment": 27002})
	stepContains(t, "CardStep of the granted ask", g.stepStep(cardID, 2), "\nAnswer by sebastian: one more session granted\n")
}

// Plan questions are asked in a batch with no comment, by rows that name no case: each finds its
// own answer by revision and index past its siblings, and its case by kind and words, the newest
// opened by the time it was asked.
func TestACardStepShowsAPlanQuestionsAnswerAndCase(t *testing.T) {
	g := newDigest(t, 100, nil)
	g.stepRow(30, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Which database?", "choices": []any{"Postgres", "SQLite"}, "revision": 1, "index": 1})
	g.stepRow(30, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Which cache?", "revision": 1, "index": 2})
	g.stepRow(40, factoryd.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 1, "index": 2, "answer": "Redis"})
	g.stepRow(41, factoryd.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 1, "index": 1, "answer": "Postgres"})
	g.stepRow(50, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Which database?", "revision": 2, "index": 1})
	answered := &factoryd.CaseResolution{By: "sebastian", Rung: 3, Action: "answer"}
	db := g.caseRow(factoryd.Case{TaskID: cardID, Kind: factoryd.CasePlanQuestion, StateKey: "k@r1", Status: factoryd.CaseResolved, Problem: "Which database?",
		OpenedAt: g.at(30), Resolution: answered})
	cache := g.caseRow(factoryd.Case{TaskID: cardID, Kind: factoryd.CasePlanQuestion, StateKey: "c@r1", Status: factoryd.CaseResolved, Problem: "Which cache?",
		OpenedAt: g.at(30), Resolution: answered})
	again := g.caseRow(factoryd.Case{TaskID: cardID, Kind: factoryd.CasePlanQuestion, StateKey: "k@r2", Status: factoryd.CaseAtHuman, Problem: "Which database?", OpenedAt: g.at(50)})
	g.caseStep(factoryd.CaseStep{CaseID: db, Rung: 3, Actor: factoryd.FactoryDecider, Outcome: factoryd.StepResolved})
	for _, tc := range []struct {
		n    int
		want string
	}{
		{2, fmt.Sprintf("\nChoices: Postgres; SQLite\nAnswer by sebastian: Postgres\ncase %d plan_question, resolved by sebastian: answer\n rung 3 by factoryd → resolved\n", db)},
		{3, fmt.Sprintf("\nAnswer by sebastian: Redis\ncase %d plan_question, resolved by sebastian: answer\n", cache)},
		{6, fmt.Sprintf("\nAnswer: none yet\ncase %d plan_question, at_human\n", again)},
	} {
		if got := g.stepStep(cardID, tc.n); !strings.HasSuffix(got, tc.want) {
			t.Fatalf("CardStep(%d) =\n%s\nwant it to end\n%s", tc.n, got, tc.want)
		}
	}
}

// The case line of a case the factory closed says why after its action.
func TestACardStepNamesWhyTheFactoryClosedACase(t *testing.T) {
	g := newDigest(t, 100, nil)
	id := g.caseRow(factoryd.Case{TaskID: cardID, Kind: factoryd.CaseMonthCap, StateKey: "k1", Status: factoryd.CaseResolved, Problem: "the month cap stops the card", OpenedAt: g.at(30),
		Resolution: &factoryd.CaseResolution{By: factoryd.FactoryDecider, Rung: 0, Action: "resume", Reason: "the month cap's count was reset at 07:30 UTC by sebastian"}})
	g.stepRow(30, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "The month cap stops the card.", "case_id": id})
	want := fmt.Sprintf("\ncase %d month_cap, resolved by factoryd: resume because the month cap's count was reset at 07:30 UTC by sebastian\n", id)
	stepContains(t, "CardStep", g.stepStep(cardID, 2), want)
}

// An ask's answer line reads the rows that end its case. The card's own ask passes a monitor's
// rows beside it and stops at its own next ask, and a plan question passes its revision's other
// asks and stops at a later revision.
func TestAnAsksAnswerReadsTheRowsOfItsCase(t *testing.T) {
	asked := func(detail map[string]any) stepEvent {
		return stepEvent{factoryd.EventQuestionAsked, factoryd.FactoryDecider, detail}
	}
	planAsk := func(question string, revision, index int) stepEvent {
		return asked(map[string]any{"question": question, "revision": revision, "index": index})
	}
	own := asked(map[string]any{"question": "Use a replica?", "case_id": 5})
	plain := asked(map[string]any{"question": "Which file?"})
	flagged := asked(map[string]any{"question": "The monitor flagged this card.", "case_id": 12, "case_kind": string(factoryd.CaseMonitorFlag)})
	withdrawn := stepEvent{factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider, map[string]any{"case_id": 12, "reason": "the wait ended"}}
	webhook := stepEvent{factoryd.EventQuestionAnswered, "sebastian", map[string]any{"answer": "use it", "comment": 77}}
	g := bareDigest(t, 100)
	for i, tc := range []struct {
		name string
		rows []stepEvent
		ask  int
		want string
	}{
		{"the card's own ask", []stepEvent{own, flagged, withdrawn, webhook}, 0, "Answer by sebastian: use it"},
		{"the card's own ask before its next", []stepEvent{own, flagged, asked(map[string]any{"question": "Which port?", "case_id": 6}), webhook}, 0, "Answer: none"},
		{"a monitor's ask", []stepEvent{flagged, webhook, withdrawn}, 0, "Withdrawn: the wait ended"},
		{"an ask with no case", []stepEvent{plain, webhook}, 0, "Answer by sebastian: use it"},
		{"an ask with no case after a monitor's", []stepEvent{flagged, plain, withdrawn, webhook}, 1, "Answer by sebastian: use it"},
		{"a plan question past its revision's other asks", []stepEvent{planAsk("Which DB?", 2, 1), planAsk("Which cache?", 2, 2),
			{factoryd.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 2, "index": 1, "answer": "Postgres"}}}, 0, "Answer by sebastian: Postgres"},
		{"the card's own ask past a plan question", []stepEvent{plain, planAsk("Which DB?", 2, 1), webhook}, 0, "Answer by sebastian: use it"},
		{"a plan question before a later revision", []stepEvent{planAsk("Which DB?", 2, 1), planAsk("Which DB now?", 3, 1)}, 0, "Answer: none"},
	} {
		id := fmt.Sprintf("t-ask-%d", i)
		g.task(kernel.Task{ID: id, Kind: "agent", Repository: "sf/app", IssueNumber: int64(2000 + i), Status: "running", CreatedAt: g.start})
		for m, e := range tc.rows {
			g.stepRowOf(id, 10+m, e.kind, e.actor, e.detail)
		}
		d, err := g.r.CardDigest(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		var asks []int
		for _, s := range d.Steps {
			if s.Kind == "ask" {
				asks = append(asks, s.N)
			}
		}
		got, err := g.r.CardStep(t.Context(), id, asks[tc.ask], "card", stepRead)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "\n"+tc.want) {
			t.Errorf("%s: CardStep =\n%s\nwant a line starting %q", tc.name, got, tc.want)
		}
	}
}
