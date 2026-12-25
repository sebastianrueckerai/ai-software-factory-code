package ladder_test

import (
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
func checkinAtRungTwo(t *testing.T, level, kind string) (*world, cases.Case) {
	t.Helper()
	w := newWorld(t)
	atLevel(w, level)
	issue := w.issueFor("t-run")
	w.card("t-run", "waiting-human", func(k *kernel.Task) { k.IssueNumber = issue })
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
	const reasons = "or name the hand-up's `reason`: `intent` when the human's words and the project's documents do not say what is wanted; " +
		"`money` when it needs more money than the policy lets the factory grant; `credential` when it needs a secret or an access the factory lacks"
	const closeYours = "`close` is yours to take at full auto: end the case with `answer` and it"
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
		{"a stage change", []string{"stage export added"}, "`" + plans.IntentKeep + "` is yours to take at full auto: end the case with `answer` and it"},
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
