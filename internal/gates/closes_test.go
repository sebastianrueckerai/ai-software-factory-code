package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

func g3Open(r *rig, n int64) string {
	return r.fj.Issue(repoFull, n).State
}

func g3PlanIssue(r *rig) int64 {
	t, _, err := r.pg.Task(r.t.Context(), g3Plan)
	if err != nil {
		r.t.Fatal(err)
	}
	return t.IssueNumber
}

func TestAPlanWithEveryCriterionMetOrWaivedClosesOnceAndItsIssueCloses(t *testing.T) {
	r := g3Setup(t, "done")
	g3Put(r, "t-int", "review", kernel.FactoryDecider, gateresults.CriterionVerdict{Criterion: "c1", Verdict: "met", Kind: plans.CriterionTest})
	g3Put(r, "t-int", "approver", "sebastian",
		gateresults.CriterionVerdict{Criterion: "c2", Verdict: "met", Kind: plans.CriterionHuman},
		gateresults.CriterionVerdict{Criterion: "c3", Verdict: "waived", Kind: plans.CriterionInvariant})
	r.runner.CriteriaPass(t.Context())
	if got := g3Open(r, g3PlanIssue(r)); got != "closed" {
		t.Fatalf("the plan's issue is %q, want closed", got)
	}
	if n := g3Count(r, g3Plan, kernel.EventPlanClosed); n != 1 {
		t.Fatalf("plan_closed recorded %d times, want 1", n)
	}
	if n := strings.Count(g3Timeline(r, g3Plan), `"event":"`+kernel.EventPlanClosed+`"`); n != 1 {
		t.Fatalf("the timeline holds plan_closed %d times, want 1", n)
	}
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, kernel.EventPlanClosed); n != 1 {
		t.Errorf("the second pass recorded the close again: %d rows", n)
	}
}
