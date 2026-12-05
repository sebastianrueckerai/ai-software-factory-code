package factoryd

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// readPointer names a session's transcript read by the session and its n.
func readPointer(session string, n int) string { return fmt.Sprintf("read %s n %d", session, n) }

func TestCardStepReturnsASessionsStepsForASessionLine(t *testing.T) {
	g := skeletonRig(t)
	got, err := g.r.CardStep(context.Background(), "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	want := "#1410 step 2 of 8 at 2026-11-01 00:41:00 UTC\n" +
		"   2 +0:41   session 1 small        → pushed a1b2c3d, 0.41 EUR, 23 calls\n" +
		"session s-1-41, 3 timeline lines:\n" +
		" +0:41   line 1  session_start: attempt 1, model factory/small\n" +
		" +0:55   line 2  session_end: attempt 1, model factory/small, outcome pushed, started 2026-11-01T00:41:00Z, summary done\n" +
		" +0:55   line 3  pushed: branch factory/t1410, commit a1b2c3d4e5f6a7b8\n" +
		"transcript: read s-1-41 n 1\n"
	if got != want {
		t.Fatalf("CardStep =\n%s\nwant\n%s", got, want)
	}
	third, err := g.r.CardStep(context.Background(), "t1410", 8, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if !strings.HasSuffix(third, "\ntranscript: read s-5-600 n 3\n") {
		t.Fatalf("CardStep of the card's third session =\n%s\nwant its read with n 3", third)
	}
	none, err := g.r.CardStep(context.Background(), "t1410", 8, "card", func(string, int) string { return "" })
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if strings.Contains(none, "transcript:") {
		t.Fatalf("CardStep with no read to name =\n%s\nwant no transcript line", none)
	}
}

// A prover's session step points at no transcript: it holds the plan's
// blind proofs.
func TestCardStepPointsAtNoTranscriptOfAProver(t *testing.T) {
	g := newDigestRig(func(t *Task) { t.Source, t.Parent, t.IssueNumber = SourceProver, "t-plan", 0 })
	id := g.session(t, 1, 5, 1, "reported")
	got, err := g.r.CardStep(context.Background(), "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if !strings.Contains(got, "session "+id+", 2 timeline lines:") || strings.Contains(got, "transcript:") {
		t.Fatalf("CardStep =\n%s\nwant the session's lines and no transcript line", got)
	}
}

func TestCardStepReturnsTheFivePartsAndTheAnswerForAnAskLine(t *testing.T) {
	ctx := context.Background()
	g := newDigestRig(nil)
	g.event(30, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more session?", "comment": 27001,
		"case_kind": string(CaseSessionCap), "reason": "the card used its sessions", "ask": "Grant one more session?", "why": "The card used its 3 sessions.",
		"info": "Session 3 pushed nothing.", "recommendation": "Grant one session.", "choices": []any{"Grant one session", "Stop the card"}})
	g.store.cases = []Case{{ID: 1, TaskID: "t1410", Kind: CaseSessionCap, StateKey: "k1", Status: CaseAtHuman, CommentID: 27001}}
	g.store.caseSteps = map[int64][]CaseStep{1: {{ID: 1, CaseID: 1, Rung: 3, Actor: "sebastian", Outcome: StepInProgress}}}
	open, err := g.r.CardStep(ctx, "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	want := "#1410 step 2 of 2 at 2026-11-01 00:30:00 UTC\n" +
		"   2 +0:30   ask                    → session_cap: Grant one more session?\n" +
		"Ask: Grant one more session?\n" +
		"Why: The card used its 3 sessions.\n" +
		"Info: Session 3 pushed nothing.\n" +
		"Recommendation: Grant one session.\n" +
		"Choices: Grant one session; Stop the card\n" +
		"Answer: none yet\n" +
		"case 1 session_cap, at_human\n" +
		" rung 3 by sebastian → in_progress\n"
	if open != want {
		t.Fatalf("CardStep of the open ask =\n%s\nwant\n%s", open, want)
	}
	g.event(40, EventQuestionAnswered, "sebastian", map[string]any{"answer": "Grant one session", "comment": 27002})
	g.event(50, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more?", "comment": 27003,
		"case_kind": string(CaseSessionCap), "reason": "the card used its sessions"})
	g.event(60, EventQuestionAnswered, "anna", map[string]any{"answer": "Stop the card", "comment": 27004})
	answered, err := g.r.CardStep(ctx, "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if !strings.Contains(answered, "\nAnswer by sebastian: Grant one session\n") || strings.Contains(answered, "anna") {
		t.Fatalf("CardStep of the answered ask =\n%s\nwant sebastian's answer, not the next ask's", answered)
	}
	second, err := g.r.CardStep(ctx, "t1410", 4, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if !strings.Contains(second, "\nAsk: Card 1410 asks: grant one more?\nWhy: none\n") || !strings.Contains(second, "\nAnswer by anna: Stop the card\n") {
		t.Fatalf("CardStep of the second ask =\n%s\nwant its question as the ask and anna's answer", second)
	}
}

// At the session cap the console's answer is a grant: it answers the ask.
func TestCardStepShowsAGrantAsTheCapAsksAnswer(t *testing.T) {
	g := newDigestRig(nil)
	g.event(30, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more session?", "comment": 27001,
		"case_kind": string(CaseSessionCap), "reason": "the card used its sessions"})
	g.event(40, EventSessionGranted, "sebastian", map[string]any{"comment": 27002})
	got, err := g.r.CardStep(context.Background(), "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if !strings.Contains(got, "\nAnswer by sebastian: one more session granted\n") {
		t.Fatalf("CardStep of the granted ask =\n%s\nwant the grant as its answer", got)
	}
}

// Plan questions are asked in a batch with no comment: each finds its own
// answer by revision and index past its siblings, and its case by kind and
// words, the newest opened by the time it was asked.
func TestCardStepShowsAPlanQuestionsAnswerAndCase(t *testing.T) {
	ctx := context.Background()
	g := newDigestRig(nil)
	g.event(30, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which database?", "choices": []any{"Postgres", "SQLite"},
		"revision": 1, "index": 1})
	g.event(30, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which cache?", "revision": 1, "index": 2})
	g.event(40, EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 1, "index": 2, "answer": "Redis"})
	g.event(41, EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 1, "index": 1, "answer": "Postgres"})
	g.event(50, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which database?", "revision": 2, "index": 1})
	answered := &CaseResolution{By: "sebastian", Rung: 3, Action: "answer"}
	g.store.cases = []Case{
		{ID: 7, TaskID: "t1410", Kind: CasePlanQuestion, StateKey: "k@r1", Status: CaseResolved, Problem: "Which database?",
			OpenedAt: digestAt(30), Resolution: answered},
		{ID: 8, TaskID: "t1410", Kind: CasePlanQuestion, StateKey: "c@r1", Status: CaseResolved, Problem: "Which cache?",
			OpenedAt: digestAt(30), Resolution: answered},
		{ID: 9, TaskID: "t1410", Kind: CasePlanQuestion, StateKey: "k@r2", Status: CaseAtHuman, Problem: "Which database?", OpenedAt: digestAt(50)},
	}
	g.store.caseSteps = map[int64][]CaseStep{7: {{ID: 1, CaseID: 7, Rung: 3, Actor: FactoryDecider, Outcome: StepResolved}}}
	first, err := g.r.CardStep(ctx, "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if want := "\nChoices: Postgres; SQLite\nAnswer by sebastian: Postgres\ncase 7 plan_question, resolved by sebastian: answer\n rung 3 by factoryd → resolved\n"; !strings.HasSuffix(first, want) {
		t.Fatalf("CardStep of the first question =\n%s\nwant it to end\n%s", first, want)
	}
	second, err := g.r.CardStep(ctx, "t1410", 3, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if want := "\nAnswer by sebastian: Redis\ncase 8 plan_question, resolved by sebastian: answer\n"; !strings.HasSuffix(second, want) {
		t.Fatalf("CardStep of the second question =\n%s\nwant it to end\n%s", second, want)
	}
	again, err := g.r.CardStep(ctx, "t1410", 6, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if want := "\nAnswer: none yet\ncase 9 plan_question, at_human\n"; !strings.HasSuffix(again, want) {
		t.Fatalf("CardStep of revision 2's question =\n%s\nwant it to end\n%s", again, want)
	}
}

func TestCardStepRefusesAnUnknownStep(t *testing.T) {
	g := skeletonRig(t)
	for _, n := range []int{0, 9} {
		_, err := g.r.CardStep(context.Background(), "t1410", n, "card", readPointer)
		if want := "#1410 has steps 1 to 8; card numbers them"; err == nil || err.Error() != want {
			t.Fatalf("CardStep(%d) error = %v, want %q", n, err, want)
		}
	}
}

// A check-in line with no record states no calls and no cost: the line
// does not hold them.
func TestCardStepStatesNoCallsForACheckinWithoutARecord(t *testing.T) {
	g := newDigestRig(nil)
	g.line(t, 10, "checkin", map[string]any{"round": 1, "decision": CheckHandover, "moment": CheckInGate,
		"verdicts": map[string]CheckVerdict{findingA: {State: CheckConfirmed}}})
	got, err := g.r.CardStep(context.Background(), "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if want := "\nmoment gate, decision handover\n- " + idA + " confirmed: " + findingA + "\n"; !strings.HasSuffix(got, want) {
		t.Fatalf("CardStep =\n%s\nwant it to end\n%s", got, want)
	}
}

// A check-in whose record holds no decision was cut: its line in the
// digest and its step's header say so with the line's decision, the
// detail states the line's decision, and the cut stays flagged.
func TestCardStepKeepsTheLinesDecisionOverAnEmptyRecord(t *testing.T) {
	g := newDigestRig(nil)
	g.line(t, 10, "checkin", map[string]any{"round": 1, "decision": CheckHandover, "moment": CheckInGate,
		"record": CheckInRecord{Moment: CheckInGate, ToolCalls: 2}})
	got, err := g.r.CardStep(context.Background(), "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if want := "\n   2 +0:10   checkin gate           → cut, handover\nmoment gate, decision handover, 2 tool calls, 0.00 EUR\n"; !strings.Contains(got, want) {
		t.Fatalf("CardStep =\n%s\nwant it to hold\n%s", got, want)
	}
	if r := g.digest(t).Render(); !strings.Contains(r, "flags: checkin_cut(+0:10)") {
		t.Fatalf("Render =\n%s\nwant the cut flagged", r)
	}
}

// Each kind's detail is its source row in full: the card row for the
// filing, the timeline line for a gate and a check-in, the event for an
// answer.
func TestCardStepReturnsEachKindsSource(t *testing.T) {
	g := skeletonRig(t)
	for _, tc := range []struct {
		n    int
		want []string
	}{
		{1, []string{"\nfiled by planner, size medium, budget 5.00 EUR\n", "\nplan #1344 session-metrics, revision 2\n",
			"\ndepends on #1402 (done)\n"}},
		{3, []string{"\nfindings:\n- " + idA + " " + findingA + "\n- " + idB + " " + findingB + "\n", "\nsummary: two reads miss the repository\n",
			"\nverdict: concerns\n"}},
		{4, []string{"\nmoment gate, decision handover, 4 tool calls, 0.00 EUR\n", "\n- " + idA + " confirmed: " + findingA + "\n"}},
		{6, []string{"\nanswer: Grant one session\ncomment: 27002\n"}},
	} {
		got, err := g.r.CardStep(context.Background(), "t1410", tc.n, "card", readPointer)
		if err != nil {
			t.Fatalf("CardStep(%d): %v", tc.n, err)
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Fatalf("CardStep(%d) =\n%s\nwant it to hold\n%s", tc.n, got, w)
			}
		}
	}
}

// An ask's answer line reads the rows that end its case: the card's own
// ask passes a monitor's ask and withdrawal beside it to its answer and
// stops at its own next ask, a monitor's ask passes an answer on the card
// to its own withdrawal, and an ask with no case that follows a monitor's
// ask passes that monitor's withdrawal. A plan question passes its
// revision's other asks to its answer and stops at a later revision.
func TestAskAnswerReadsTheRowsOfItsCase(t *testing.T) {
	ev := func(kind, actor string, detail map[string]any) Event {
		return Event{Kind: kind, Actor: actor, Detail: detail}
	}
	own := ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Use a replica?", "case_id": float64(5)})
	plain := ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which file?"})
	flagged := ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "The monitor flagged this card.", "case_id": float64(12),
		"case_kind": string(CaseMonitorFlag)})
	withdrawn := ev(EventQuestionWithdrawn, FactoryDecider, map[string]any{"case_id": float64(12), "reason": "the wait ended"})
	webhook := ev(EventQuestionAnswered, "sebastian", map[string]any{"answer": "use it", "comment": float64(77)})
	for _, tt := range []struct {
		name string
		rows []Event
		ask  int
		want string
	}{
		{"the card's own ask", []Event{own, flagged, withdrawn, webhook}, 0, "Answer by sebastian: use it"},
		{"the card's own ask before its next", []Event{own, flagged, ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which port?", "case_id": float64(6)}), webhook},
			0, "Answer: none"},
		{"a monitor's ask", []Event{flagged, webhook, withdrawn}, 0, "Withdrawn: the wait ended"},
		{"an ask with no case", []Event{plain, webhook}, 0, "Answer by sebastian: use it"},
		{"an ask with no case after a monitor's", []Event{flagged, plain, withdrawn, webhook}, 1, "Answer by sebastian: use it"},
		{"a plan question past its revision's other asks", []Event{ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which DB?", "revision": float64(2), "index": float64(1)}), ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which cache?", "revision": float64(2), "index": float64(2)}),
			ev(EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": float64(2), "index": float64(1), "answer": "Postgres"})}, 0, "Answer by sebastian: Postgres"},
		{"the card's own ask past a plan question", []Event{plain, ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which DB?", "revision": float64(2), "index": float64(1)}), webhook},
			0, "Answer by sebastian: use it"},
		{"a plan question before a later revision", []Event{ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which DB?", "revision": float64(2), "index": float64(1)}), ev(EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which DB now?", "revision": float64(3), "index": float64(1)})}, 0, "Answer: none"},
	} {
		if got := askAnswer(tt.rows, tt.ask); got != tt.want {
			t.Errorf("%s: askAnswer = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// A filing's entry the timeline logs by its id alone, a criterion beside a
// hold-out's path, reads so in the detail with its result at main; an
// entry that names no criterion reads as one, with no result.
func TestCardStepShowsAProofsEntryByItsIDAlone(t *testing.T) {
	g := planRig(t, proverPlan())
	g.event(40, EventProofsFiled, FactoryDecider, map[string]any{"prover": "t-prove", "filing": 1,
		"proofs":   []map[string]any{{"criterion": "door", "outcome": "failed"}, {}, {"criterion": "holdout-4", "outcome": "missing"}},
		"refusals": []string{"file_proofs: an entry names no criterion or hold-out of this plan"}})
	d := g.digest(t)
	if len(d.Steps) != 2 {
		t.Fatalf("Steps = %+v, want filed and the filing", d.Steps)
	}
	if got, want := d.Steps[1].Outcome, "filing 1: 1 failed at main, 1 missing at main, 1 refused"; got != want {
		t.Fatalf("step 2 outcome = %q, want %q", got, want)
	}
	got, err := g.r.CardStep(context.Background(), "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	want := "prover t-prove, filing 1\ndoor failed at main\n(no criterion)\nholdout-4 missing at main\n" +
		"refused: file_proofs: an entry names no criterion or hold-out of this plan\n"
	if !strings.HasSuffix(got, "→ filing 1: 1 failed at main, 1 missing at main, 1 refused\n"+want) {
		t.Fatalf("CardStep =\n%s\nwant it to end\n%s", got, want)
	}
}

// The case line of a case the factory closed says why after its action.
func TestCardStepNamesWhyTheFactoryClosedACase(t *testing.T) {
	g := newDigestRig(nil)
	g.event(30, EventQuestionAsked, FactoryDecider, map[string]any{"question": "The month cap stops the card.", "case_id": 7517})
	g.store.cases = []Case{{ID: 7517, TaskID: "t1410", Kind: CaseMonthCap, StateKey: "k1", Status: CaseResolved, Problem: "the month cap stops the card",
		OpenedAt: digestAt(30), Resolution: &CaseResolution{By: FactoryDecider, Rung: 0, Action: "resume", Reason: "the month cap's count was reset at 07:30 UTC by sebastian"}}}
	got, err := g.r.CardStep(context.Background(), "t1410", 2, "card", readPointer)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if want := "\ncase 7517 month_cap, resolved by factoryd: resume because the month cap's count was reset at 07:30 UTC by sebastian\n"; !strings.Contains(got, want) {
		t.Fatalf("CardStep =\n%s\nwant it to hold%s", got, want)
	}
}
