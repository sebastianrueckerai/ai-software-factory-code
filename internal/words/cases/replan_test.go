package cases_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A plan that has not filed its cards has nothing to send back to its
// planner: the replan answer refuses and names the session it needs, and
// a done plan takes it.
func TestAPlanThatFiledNoCardsRefusesTheReplanAndNamesItsSession(t *testing.T) {
	replan, ok := cases.ActionByName(cases.ActReplan)
	if !ok {
		t.Fatal("no replan action")
	}
	unfiled := cases.CaseFacts{Kind: casekinds.CaseSessionCap, Planner: true, Plan: "t-plan", PlanIssue: 1, PlanStatus: "waiting-human"}
	got := replan.Applies(unfiled, cases.Resolution{})
	if !strings.Contains(got, "has not filed its cards yet") || !strings.Contains(got, "`extend`") {
		t.Errorf("an unfiled plan: Applies = %q, want the refusal naming `extend`", got)
	}
	filed := unfiled
	filed.PlanStatus = "done"
	if got := replan.Applies(filed, cases.Resolution{}); got != "" {
		t.Errorf("a done plan: Applies = %q, want it taken", got)
	}
}

// A drop that names no extra promise on a plan whose replan is pending
// says that the plan is back at its planner already, as no replan is on
// offer there, and settle keeps the promises.
func TestADropThatNamesNoneOnAPlanAtItsPlannerSaysSo(t *testing.T) {
	drop, _ := cases.ActionByName(cases.ActDropPromise)
	f := cases.CaseFacts{Kind: casekinds.CaseMonitorFlag, Flag: "proof_cannot_pass", Holdouts: []int{15, 23, 26}, Planner: true, Plan: "t-plan", PlanIssue: 1, PlanStatus: "running"}
	want := "`drop_promise` drops for good the extra promises whose numbers `holdouts` lists, and this answer lists none: list those to drop among holdout 15, holdout 23 and holdout 26; " +
		"`settle` keeps them all and ends the ask; a replan is pending, so the plan is back at its planner already"
	if got := drop.Applies(f, cases.Resolution{Action: cases.ActDropPromise}); got != want {
		t.Errorf("Applies = %q, want %q", got, want)
	}
	if got := drop.Applies(f, cases.Resolution{Action: cases.ActDropPromise, Args: map[string]any{"holdouts": []any{15.0, 26.0}}}); got != "" {
		t.Errorf("a drop of holdout 15 and 26: Applies = %q, want it taken", got)
	}
}
