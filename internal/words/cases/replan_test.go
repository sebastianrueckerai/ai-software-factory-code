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
