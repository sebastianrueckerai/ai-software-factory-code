package ladder_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// checkinAtRungTwo is a check-in's hand-up of reason kind on live card
// t-run, at rung 2 with its step in progress, the project at level.
func checkinAtRungTwo(t *testing.T, level, kind string, change ...func(*kernel.Task)) (*world, cases.Case) {
	t.Helper()
	w := newWorld(t)
	atLevel(w, level)
	issue := w.issueFor("t-run")
	w.card("t-run", "waiting-human", append([]func(*kernel.Task){func(k *kernel.Task) { k.IssueNumber = issue }}, change...)...)
	c, _, err := w.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-run", Repository: demoRepo, Kind: casekinds.CaseCheckinHuman, StateKey: "checkin-1",
		Facts: map[string]any{"reason_kind": kind, "reason": "check-in: the card's objective and the plan's spec disagree"}})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE cases SET owner_rung = 2 WHERE id = $1`, c.ID)
	if _, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	return w, c
}

// A goal conflict the check-in names is the project agent's at full auto:
// its statement offers it the case's actions. Below full auto it stays
// the human's by its kind.
func TestAGoalConflictIsTheAgentsAtFullAuto(t *testing.T) {
	const human = "This ask is the human's by its kind (the check-in names a goal conflict)"
	for level, refused := range map[string]bool{policy.AutonomyFullAuto: false, policy.AutonomyAssisted: true} {
		w, c := checkinAtRungTwo(t, level, sessionfacts.CheckGoalConflict)
		got, err := w.r.RungTwoStatement(t.Context(), c.ID, w.pg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, human) != refused {
			t.Errorf("at %s the statement holds %q: %v, want %v\n%s", level, human, !refused, refused, got)
		}
	}
}

// At full auto a hand-up of a decision that is rung 2's names a reason of
// the closed list and recommends no answer rung 2 takes itself; a case
// only a human decides passes as before, and below full auto every
// hand-up does. Code reads the reason's value alone.
func TestAHandUpAtFullAutoNamesWhyAHumanMustDecide(t *testing.T) {
	const yours = "At full auto this decision is yours: end the case with `answer` and one of "
	const reasons = ", or name the hand-up's `reason`"
	const closeYours = "`close` is yours to take at full auto: end the case with `answer` and that action"
	for _, tc := range []struct {
		name, level, kind string
		rec               factoryd.RungTwoRecommendation
		prefix, suffix    string
	}{
		{"no reason", policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{}, yours, reasons},
		{"a reason off the list", policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{Reason: "unsure"}, yours, reasons},
		{"intent", policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{Reason: factoryd.HandUpIntent}, "", ""},
		{"money", policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{Reason: factoryd.HandUpMoney}, "", ""},
		{"credential", policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{Reason: factoryd.HandUpCredential}, "", ""},
		{"an action rung 2 takes, with a reason", policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict,
			factoryd.RungTwoRecommendation{Action: cases.ActClose, Reason: factoryd.HandUpIntent}, closeYours, closeYours},
		{"a turn that gave no judgment", policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{Unjudged: true}, "", ""},
		{"access the factory lacks", policy.AutonomyFullAuto, sessionfacts.CheckAccess, factoryd.RungTwoRecommendation{}, "", ""},
		{"below full auto", policy.AutonomyAssisted, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{}, "", ""},
		{"below full auto, an action rung 2 takes", policy.AutonomyAssisted, sessionfacts.CheckGoalConflict, factoryd.RungTwoRecommendation{Action: cases.ActClose}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, c := checkinAtRungTwo(t, tc.level, tc.kind)
			handled, err := w.r.HandUpRung2(t.Context(), "t-run", c.ID, "The objective and the spec disagree on the store.", tc.rec, nil)
			switch {
			case tc.prefix == "" && (err != nil || handled != c.ID):
				t.Fatalf("the hand-up = %d, %v; want case %d handed up", handled, err, c.ID)
			case tc.prefix != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.prefix) || !strings.HasSuffix(err.Error(), tc.suffix)):
				t.Fatalf("the hand-up = %d, %v; want the refusal %q … %q", handled, err, tc.prefix, tc.suffix)
			}
			var own cases.CaseStep
			for _, s := range w.steps(c.ID) {
				if s.Rung == 2 {
					own = s
				}
			}
			if handedUp := own.Outcome == cases.StepHandedUp; handedUp != (tc.prefix == "") || handedUp && own.Reason != tc.rec.Reason {
				t.Fatalf("rung 2's step %+v, want it handed up with reason %q: %v", own, tc.rec.Reason, tc.prefix == "")
			}
		})
	}
}

// At full auto a plan question's answer is rung 2's own unless its change
// changes the spec's outcome: recommending its choice is refused, and on an
// outcome change the hand-up passes.
func TestAHandUpOfAPlanQuestionAtFullAuto(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  []string
		refusal string
	}{
		{"a stage change", []string{"stage export added"}, "`" + plans.IntentKeep + "` is yours to take at full auto: end the case with `answer` and that action"},
		{"an outcome change", []string{plans.OutcomeChanged, "stage export added"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			atLevel(w, policy.AutonomyFullAuto)
			issue := w.issueFor("t-plan")
			w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track, k.IssueNumber = policy.TrackPlan, issue })
			w.planRevisions("t-plan", 1)
			w.ask("t-plan", factoryd.PlanQuestionRow(plans.PlanQuestion{Kind: plans.QuestionIntent, Text: "The change widens what was asked. Keep the change?",
				Choices: []string{plans.IntentKeep, plans.IntentUndo}, Recommended: plans.IntentKeep, Change: tc.change}, 1, 1))
			open := w.openCases("t-plan")
			if len(open) != 1 {
				t.Fatalf("open cases %+v, want the intent question's", open)
			}
			if _, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: open[0].ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
				t.Fatal(err)
			}
			_, err := w.r.HandUpRung2(t.Context(), "t-plan", open[0].ID, "The change adds a stage.", factoryd.RungTwoRecommendation{Action: plans.IntentKeep}, nil)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.refusal {
				t.Fatalf("the hand-up = %q, want %q", got, tc.refusal)
			}
		})
	}
}

// The project agent's answer of an action that cannot be undone runs on
// its call with confirm: the first acts on nothing, leaves the case open
// at rung 2 and says what it does, that it cannot be undone, how to do it
// and the case's other answers; the call with confirm closes the card. An
// answer that can be undone acts on its first call, and confirm on one is
// ignored. A human's close acts on its first press.
func TestAnAnswerThatCannotBeUndoneRunsOnItsConfirmedCall(t *testing.T) {
	agent := func(action string, confirm bool, args map[string]any) factoryd.ActInput {
		return factoryd.ActInput{TaskID: "t-run", By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: !confirm,
			Res: cases.Resolution{Action: action, Args: args, Note: "The objective wins."}}
	}
	w, c := checkinAtRungTwo(t, policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict)
	card := w.taskNow("t-run")
	in := agent(cases.ActClose, false, nil)
	in.CaseID = c.ID
	held := w.act(in)
	want := fmt.Sprintf("Nothing is done yet. Answering the check-in with a human on #%d (`case_id %d`) with `close` does this: "+
		"Ends the card and closes its issue. Nothing more runs. It cannot be undone. To do it, send this `answer` again with `confirm: true`. "+
		"If you meant another outcome, the case's other answers are ", card.IssueNumber, c.ID)
	if !held.Held || !strings.HasPrefix(held.Text, want) || !strings.Contains(held.Text, "`note`") || strings.Contains(held.Text[len(want):], "`close`") {
		t.Fatalf("the unconfirmed close = %+v, want it held with %q…, `note` among the other answers and `close` not", held, want)
	}
	issue := func() string { return w.fj.Issue(demoRepo, card.IssueNumber).State }
	if k := w.caseByID(c.ID); k.Status != cases.CaseOpen || k.OwnerRung != 2 || issue() != "open" {
		t.Fatalf("after the unconfirmed close the case is %s at rung %d and the issue %s, want the case open at rung 2 and the issue open", k.Status, k.OwnerRung, issue())
	}
	in.Hold = false
	closed := fmt.Sprintf("Closed #%d.", card.IssueNumber)
	if out := w.act(in); out.Held || len(out.Did) != 1 || out.Did[0].Result != closed || w.caseByID(c.ID).Status != cases.CaseResolved || issue() != "closed" {
		t.Fatalf("the confirmed close = %+v, the case %s, the issue %s; want %q, the case resolved and the issue closed", out, w.caseByID(c.ID).Status, issue(), closed)
	}

	w, c = checkinAtRungTwo(t, policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict)
	in = agent(cases.ActNote, true, nil)
	in.CaseID = c.ID
	if out := w.act(in); out.Held || out.Text != fmt.Sprintf("The note is on the check-in with a human on #%d (`case_id %d`), which stays open.", w.taskNow("t-run").IssueNumber, c.ID) {
		t.Fatalf("the note with confirm = %+v, want it noted as without", out)
	}
	in = agent(cases.ActExtend, false, map[string]any{"sessions": 1})
	in.CaseID = c.ID
	if out := w.act(in); out.Held || out.Drawn.Sessions != 1 {
		t.Fatalf("the unconfirmed extend = %+v, want 1 session drawn", out)
	}

	w, c = checkinAtRungTwo(t, policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict)
	card = w.taskNow("t-run")
	if out := w.act(factoryd.ActInput{TaskID: "t-run", CaseID: c.ID, By: "sebastian", Via: kernel.ViaConsole, Rung: 3, Res: cases.Resolution{Action: cases.ActClose}}); out.Held ||
		w.caseByID(c.ID).Status != cases.CaseResolved || w.fj.Issue(demoRepo, card.IssueNumber).State != "closed" {
		t.Fatalf("the human's close = %+v, want the case resolved and the issue closed", out)
	}
}

// A held answer says what its action does on its case, as the case's face
// says it: on a card with no issue, close ends the card and closes none,
// though the action's own row says it closes the card's issue.
func TestAHeldAnswerSaysWhatItsActionDoesOnItsCase(t *testing.T) {
	w, c := checkinAtRungTwo(t, policy.AutonomyFullAuto, sessionfacts.CheckGoalConflict, func(k *kernel.Task) { k.IssueNumber = 0 })
	held := w.act(factoryd.ActInput{TaskID: "t-run", CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: true,
		Res: cases.Resolution{Action: cases.ActClose, Note: "The objective wins."}})
	if want := "with `close` does this: Ends the card. Nothing more runs. It cannot be undone."; !held.Held || !strings.Contains(held.Text, want) {
		t.Fatalf("the unconfirmed close = %+v, want it held with %q", held, want)
	}
}

// The project agent's unconfirmed replan of a plan's card says, in the
// words of the replan's result, which plan goes back and that the
// named card stops, not the other running one, and stops neither; the
// confirmed replan's result says the same.
func TestAnUnconfirmedReplanNamesThePlanAndTheCardsItStops(t *testing.T) {
	w := newWorld(t)
	atLevel(w, policy.AutonomyFullAuto)
	plan := w.task("t-plan", "done", func(k *kernel.Task) { k.Track, k.IssueNumber = policy.TrackPlan, w.issueFor("t-plan") })
	for _, k := range []struct{ id, status, key string }{{"t-a", "waiting-human", "a"}, {"t-b", "running", "b"}} {
		w.task(k.id, k.status, func(t *kernel.Task) {
			t.Source, t.Parent, t.PlanKey, t.PlanRevision, t.IssueNumber = kernel.SourcePlan, plan.ID, k.key, 1, w.issueFor(k.id)
		})
	}
	c, _, err := w.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-a", Repository: demoRepo, Kind: casekinds.CaseCheckinHuman, StateKey: "checkin-1",
		Facts: map[string]any{"reason_kind": sessionfacts.CheckGoalConflict, "reason": "check-in: the card's objective and the plan's spec disagree"}})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE cases SET owner_rung = 2 WHERE id = $1`, c.ID)
	if _, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	out := w.act(factoryd.ActInput{TaskID: "t-a", CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: true, Res: cases.Resolution{Action: cases.ActReplan}})
	want := fmt.Sprintf(" does this: Plan #%d goes back to the planner: 1 card stops, and its work stays on its branch. It cannot be undone.", plan.IssueNumber)
	if !out.Held || !strings.Contains(out.Text, want) {
		t.Fatalf("the unconfirmed replan = %+v, want it held with %q", out, want)
	}
	if a, b := w.taskNow("t-a"), w.taskNow("t-b"); a.Status != "waiting-human" || b.Status != "running" || w.caseByID(c.ID).Status != cases.CaseOpen {
		t.Fatalf("after the unconfirmed replan the cards are %s and %s, the case %s; want them as they were and the case open", a.Status, b.Status, w.caseByID(c.ID).Status)
	}
	out = w.act(factoryd.ActInput{TaskID: "t-a", CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Res: cases.Resolution{Action: cases.ActReplan}})
	if done := strings.TrimPrefix(strings.TrimSuffix(want, " It cannot be undone."), " does this: "); out.Held || !strings.HasSuffix(out.Text, "“Send back to the planner”. "+done) {
		t.Fatalf("the confirmed replan = %+v, want its result to end with %q", out, done)
	}
}

// taskNow is card id as the store holds it now.
func (w *world) taskNow(id string) kernel.Task {
	w.t.Helper()
	k, _, err := w.pg.Task(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return k
}
