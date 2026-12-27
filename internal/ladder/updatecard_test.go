package ladder_test

import (
	"reflect"
	"strings"
	"testing"

	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// updateCard is a live update card with its issue.
func (w *world) updateCard() kernel.Task {
	w.t.Helper()
	issue := w.issueFor("t-up")
	w.card("t-up", "in-review", func(t *kernel.Task) { t.Source, t.IssueNumber = kernel.SourceBump, issue })
	t, _, err := w.pg.Task(w.t.Context(), "t-up")
	if err != nil {
		w.t.Fatal(err)
	}
	return t
}

// closedByFactory checks that card t closed on its issue and faces no human:
// no ask, no wait for one, no live case. again says the move is left to the
// next run, why what the drop says of its cause.
func (w *world) closedByFactory(t kernel.Task, again bool, why string) {
	w.t.Helper()
	is := w.fj.Issue(demoRepo, t.IssueNumber)
	if is.State != "closed" || len(is.Comments) != 1 || strings.Contains(is.Comments[0].Body, "tries the same version again") != again {
		w.t.Errorf("issue %+v, want it closed with one comment, the version tried again %v", is, again)
	}
	want := map[string]any{}
	if again {
		want["Again"] = true
	}
	if why != "" {
		want["Why"] = why
	}
	if asks, ends := w.eventRows(kernel.EventQuestionAsked), w.eventRows(kernel.EventBumpClosed); len(asks) != 0 || len(ends) != 1 || !reflect.DeepEqual(ends[0]["close"], want) {
		w.t.Errorf("%d asks, closes %v: want no ask and one close %v", len(asks), ends, want)
	}
	now, _, err := w.pg.Task(w.t.Context(), t.ID)
	if err != nil || now.Status != "in-review" {
		w.t.Errorf("the card is %s (%v), want it where its run closes it", now.Status, err)
	}
	open, err := w.pg.OpenCasesOf(w.t.Context(), t.ID)
	if err != nil || len(open) != 0 {
		w.t.Errorf("open cases %+v (%v), want none", open, err)
	}
}

// A stop no rung solved closes an update card where any other card faces a
// human. A cause outside the card leaves its move to the next run, and a
// stop of its own does not.
func TestAnUpdateCardClosesInsteadOfAskingAHuman(t *testing.T) {
	for kind, again := range map[casekinds.CaseKind]bool{
		casekinds.CaseSessionCap: false, casekinds.CaseMergeApproval: false, casekinds.CaseAgentEscalate: false, casekinds.CaseCheckinHuman: false,
		casekinds.CaseContentFilter: false, casekinds.CasePolicyClass: false, casekinds.CaseOther: false, casekinds.CaseBudgetFloor: false,
		casekinds.CaseProviderRefused: true, casekinds.CaseNoAnswer: true, casekinds.CasePodNeverStarted: true, casekinds.CaseImageWait: true,
		casekinds.CasePlatformFault: true, casekinds.CaseDayCap: true, casekinds.CaseMonthCap: true, casekinds.CaseProjectCap: true,
	} {
		t.Run(string(kind), func(t *testing.T) {
			w := newWorld(t)
			atLevel(w, policy.AutonomyFullAuto)
			card := w.updateCard()
			c := w.openCase(kind, card.ID, "the stop")
			if _, err := w.r.Climb(t.Context(), card, c, cases.CaseFacts{}, 2, "rung 2 did not solve it"); err != nil {
				t.Fatal(err)
			}
			why := ""
			if kind == casekinds.CasePolicyClass {
				why = "the policy keeps a human on that change"
			}
			w.closedByFactory(card, again, why)
		})
	}
}

// A monitor flag stops nothing: its case ends with no ask, and the update
// card goes on.
func TestAFlagOnAnUpdateCardAsksNoHumanAndClosesNothing(t *testing.T) {
	w := newWorld(t)
	card := w.updateCard()
	c := w.openCase(casekinds.CaseMonitorFlag, card.ID, "the flag")
	if _, err := w.r.Climb(t.Context(), card, c, cases.CaseFacts{}, 2, "rung 2 did not solve it"); err != nil {
		t.Fatal(err)
	}
	open, err := w.pg.OpenCasesOf(t.Context(), card.ID)
	if is := w.fj.Issue(demoRepo, card.IssueNumber); err != nil || len(open) != 0 || is.State == "closed" || len(w.eventRows(kernel.EventQuestionAsked)) != 0 {
		t.Errorf("open cases %+v (%v), issue %s: want the flag ended and the card open", open, err, is.State)
	}
}

// An agent's request for information goes to the issue's author with no
// climb, and an update card's author is the factory: the card closes there.
func TestAnUpdateCardsRequestForInformationClosesIt(t *testing.T) {
	w := newWorld(t)
	card := w.updateCard()
	env := new(testsuite.WorkflowTestSuite).NewTestActivityEnvironment()
	w.r.RegisterActivities(env)
	if _, err := env.ExecuteActivity(stepnames.ActivityRequestInfo, card.ID, "Which version do you use?"); err != nil {
		t.Fatal(err)
	}
	w.closedByFactory(card, false, "")
}

// Where the autonomy level gives merges to a human, that human approves an
// update as any other change: the card waits, open. At full auto a class
// the policy keeps with a human closes it, and the drop says so.
func TestAHumansMergeApprovalKeepsTheUpdateCardWaiting(t *testing.T) {
	facts := cases.CaseFacts{RiskClass: "policy", HumanClasses: []string{"policy"}}
	for _, level := range []string{policy.AutonomyManual, policy.AutonomyAssisted, policy.AutonomyAutonomous, policy.AutonomyFullAuto} {
		t.Run(level, func(t *testing.T) {
			w := newWorld(t)
			atLevel(w, level)
			if level == policy.AutonomyAutonomous {
				w.reTree(func(tree *policy.Tree) {
					p := tree.Projects[demoProject]
					p.MergeRule = policy.MergeHuman
					tree.Projects[demoProject] = p
				})
			}
			card := w.updateCard()
			c := w.openCase(casekinds.CaseMergeApproval, card.ID, "the merge")
			if _, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepHandedUp, Found: "merge it"}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.r.Climb(t.Context(), card, c, facts, 2, "merge it"); err != nil {
				t.Fatal(err)
			}
			if level == policy.AutonomyFullAuto {
				w.closedByFactory(card, false, "the policy keeps a human on that change")
				return
			}
			if is, now := w.fj.Issue(demoRepo, card.IssueNumber), w.caseByID(c.ID); is.State == "closed" || now.Status != cases.CaseAtHuman || len(w.eventRows(kernel.EventBumpClosed)) != 0 {
				t.Errorf("issue %s, case %s: want the card open and the approval at the human", is.State, now.Status)
			}
		})
	}
}
