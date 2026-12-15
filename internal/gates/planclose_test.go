package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const g3NoCriteriaWords = "Every card of this plan is done or closed, so the plan is closed."

func TestAPlanWithoutCriteriaClosesOnceEveryCardIsDoneOrClosed(t *testing.T) {
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "closed")
	g3Merge(r, "card-1")
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, kernel.EventPlanClosed); n != 1 {
		t.Fatalf("plan_closed recorded %d times, want 1", n)
	}
	if got := g3Open(r, g3PlanIssue(r)); got != "closed" {
		t.Fatalf("the plan's issue is %q, want closed", got)
	}
	c := g3IssueComments(r, g3PlanIssue(r))
	if len(c) != 1 || !strings.Contains(c[0], g3NoCriteriaWords) {
		t.Fatalf("comments = %q, want the closing words once", c)
	}
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, kernel.EventPlanClosed); n != 1 || len(g3IssueComments(r, g3PlanIssue(r))) != 1 {
		t.Errorf("the second pass closed or commented again: closes %d, comments %d", n, len(g3IssueComments(r, g3PlanIssue(r))))
	}
}

func TestAPlanUnderReplanNeitherClosesNorAsksUntilTheReplanFiles(t *testing.T) {
	for _, status := range []string{"queued", "done"} {
		r := newRig(t, nil)
		g3SeedNoCriteria(r, "done", "closed")
		g3Merge(r, "card-1")
		g3Set(r, g3Plan, status)
		g3TL(r, "replan", map[string]any{"origin": "cut", "card": "card-2"})
		r.runner.CriteriaPass(t.Context())
		if n := g3Count(r, g3Plan, kernel.EventPlanClosed); n != 0 {
			t.Fatalf("plan %s under replan: plan_closed %d times, want 0", status, n)
		}
	}
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "closed")
	g3Merge(r, "card-1")
	g3Set(r, g3Plan, "done")
	g3TL(r, "replan", map[string]any{"origin": "cut", "card": "card-2"})
	g3TL(r, "replanned", nil)
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, kernel.EventPlanClosed); n != 1 {
		t.Fatalf("once the replan filed: plan_closed %d times, want 1", n)
	}
}
