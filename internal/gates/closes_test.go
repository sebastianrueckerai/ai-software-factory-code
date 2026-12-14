package gates_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const g3GapPrefix = "criteria not met once every card of the plan ended: "

// g3Pending are the pending approval requests.
func g3Pending(r *rig) []factoryd.ApprovalRequest {
	r.t.Helper()
	p, err := r.pg.ApprovalRequests(r.t.Context(), "pending")
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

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
	g3Put(r, "t-int", "review", kernel.FactoryDecider, factoryd.CriterionVerdict{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest})
	g3Put(r, "t-int", "approver", "sebastian",
		factoryd.CriterionVerdict{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "waived", Kind: factoryd.CriterionInvariant})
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

func TestAPlanWhoseCardsEndedWithCriteriaOpenAsksItsGapOnceAndAsksAgainWhenTheGapChanges(t *testing.T) {
	r := g3Setup(t, "done")
	g3Put(r, "t-int", "review", kernel.FactoryDecider,
		factoryd.CriterionVerdict{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest},
		factoryd.CriterionVerdict{Criterion: "c2", Evidence: "read it", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "unmet", Evidence: "times out", Fix: "planner", Kind: factoryd.CriterionInvariant})
	r.runner.CriteriaPass(t.Context())
	pending := g3Pending(r)
	if len(pending) != 1 || pending[0].Kind != factoryd.ApprovalCriteria || pending[0].TaskID != g3Plan {
		t.Fatalf("pending = %+v, want one criteria request of the plan", pending)
	}
	want := g3GapPrefix + "c2, c3"
	if pending[0].Reason != want {
		t.Errorf("reason = %q, want %q", pending[0].Reason, want)
	}
	var spec factoryd.CriteriaSpec
	if err := json.Unmarshal(pending[0].Spec, &spec); err != nil || spec.Task != "t-int" {
		t.Errorf("spec = %s (%v), want the integration card", pending[0].Spec, err)
	}
	r.runner.CriteriaPass(t.Context())
	if pending = g3Pending(r); len(pending) != 1 {
		t.Fatalf("the same gap asked again: %+v", pending)
	}
	if err := r.pg.DecideApproval(t.Context(), pending[0].ID, factoryd.ApprovalCriteria, "denied", "sebastian", want); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	if pending = g3Pending(r); len(pending) != 0 {
		t.Fatalf("the denied gap opened again: %+v", pending)
	}
	g3Put(r, "t-int", "approver", "sebastian", factoryd.CriterionVerdict{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman})
	r.runner.CriteriaPass(t.Context())
	if pending = g3Pending(r); len(pending) != 1 || pending[0].Reason != g3GapPrefix+"c3" {
		t.Fatalf("the changed gap did not ask: %+v", pending)
	}
}
