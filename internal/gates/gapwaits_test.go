package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestTheGapWaitsForASuccessorAndAsksOnceItEnds(t *testing.T) {
	r := g3Setup(t, "done")
	g3Set(r, "card-foundation", "failed")
	succ := factoryd.SuccessorID("card-foundation")
	g3Task(r, kernel.Task{ID: succ, Status: "running", Source: factoryd.SourceSuccessor, Parent: g3Plan, PlanKey: "foundation"})
	g3Put(r, "t-int", "review", factoryd.FactoryDecider,
		g3Verdict("c1", "review", "met", factoryd.CriterionTest),
		factoryd.CriterionVerdict{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "unmet", Evidence: "times out", Kind: factoryd.CriterionInvariant})
	r.runner.CriteriaPass(t.Context())
	if pending := g3Pending(r); len(pending) != 0 {
		t.Fatalf("a gap asked while the successor runs: %+v", pending)
	}
	g3Set(r, succ, "done")
	r.runner.CriteriaPass(t.Context())
	if pending := g3Pending(r); len(pending) != 1 || pending[0].Reason != g3GapPrefix+"c3" {
		t.Fatalf("pending = %+v, want the gap asked once the successor ended", pending)
	}
}

func TestAGrantedCardAnswersTheGapBeforeTheNextAsk(t *testing.T) {
	r := g3Setup(t, "done")
	ctx := t.Context()
	g3Put(r, "t-int", "review", factoryd.FactoryDecider,
		g3Verdict("c1", "review", "met", factoryd.CriterionTest),
		factoryd.CriterionVerdict{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "unmet", Evidence: "times out", Kind: factoryd.CriterionInvariant})
	rev := g3Revision(r)
	if _, err := r.pg.PutPlanCatches(ctx, g3Plan, rev, factoryd.CatchDelta, factoryd.FinderApprover, []string{"c3 grant 9"}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if pending := g3Pending(r); len(pending) != 0 {
		t.Fatalf("a gap asked beside an undrafted due: %+v", pending)
	}
	if _, err := r.pg.PutPlanCatches(ctx, g3Plan, rev, factoryd.CatchDeltaFiled, factoryd.FinderApprover, []string{"c3 grant 9"}); err != nil {
		t.Fatal(err)
	}
	g3Task(r, kernel.Task{ID: "card-delta", Status: "in-review", Source: factoryd.SourcePlan, Parent: g3Plan, PlanKey: "delta-1"})
	id, err := r.pg.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalCriteria, TaskID: g3Plan, Project: repoFull,
		Reason: g3GapPrefix + "c3"})
	if err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if pending := g3Pending(r); len(pending) != 0 {
		t.Fatalf("the ask stands beside a running card: %+v", pending)
	}
	approved, err := r.pg.ApprovalRequests(ctx, "approved")
	if err != nil {
		t.Fatal(err)
	}
	if len(approved) != 1 || approved[0].ID != id || approved[0].DecidedBy != factoryd.FactoryDecider ||
		!strings.Contains(approved[0].DecisionNote, "granted card answers") {
		t.Fatalf("approved = %+v, want ask %d withdrawn by factoryd", approved, id)
	}
	g3Set(r, "card-delta", "done")
	g3Merge(r, "card-delta")
	r.runner.CriteriaPass(ctx)
	if pending := g3Pending(r); len(pending) != 1 || pending[0].Reason != g3GapPrefix+"c3" {
		t.Fatalf("pending = %+v, want the gap asked again", pending)
	}
	if _, err := r.pg.PutPlanCatches(ctx, g3Plan, rev, factoryd.CatchDelta, factoryd.FinderApprover, []string{"c3 grant 10"}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if pending := g3Pending(r); len(pending) != 0 {
		t.Fatalf("the ask stands beside an undrafted due: %+v", pending)
	}
}
