package gates_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAGrantFilesOneDueForEachOpenCriterionAndNothingOnceTheyAreSettled(t *testing.T) {
	r := g3Setup(t, "done")
	ctx := t.Context()
	g3Put(r, "t-int", "review", kernel.FactoryDecider, factoryd.CriterionVerdict{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest})
	n, err := factoryd.GrantCriteria(ctx, r.pg, g3Plan, "sebastian", 7)
	if err != nil || n != 2 {
		t.Fatalf("grant = %d, %v; want 2 (c2, c3), nil", n, err)
	}
	if got := g3Catches(r, factoryd.CatchDelta); !slices.Equal(got, []string{"c2 grant 7", "c3 grant 7"}) {
		t.Errorf("dues = %v, want c2 grant 7 and c3 grant 7", got)
	}
	cs, _ := r.pg.PlanCatches(ctx, g3Plan)
	for _, c := range cs {
		if c.Finder != factoryd.FinderApprover {
			t.Errorf("catch %+v found by %q, want the approver", c, c.Finder)
		}
	}
	g3Put(r, "t-int", "approver", "sebastian",
		factoryd.CriterionVerdict{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "waived", Kind: factoryd.CriterionInvariant})
	if n, err = factoryd.GrantCriteria(ctx, r.pg, g3Plan, "sebastian", 8); err != nil || n != 0 {
		t.Fatalf("second grant = %d, %v; want 0, nil", n, err)
	}
	if got := g3Catches(r, factoryd.CatchDelta); len(got) != 2 {
		t.Errorf("a grant of nothing filed dues: %v", got)
	}
}

func TestAGrantCountsTheOpenCriteriaAsTheCloseDoesSoAReviewRowOnAnUnmergedCardSettlesNothing(t *testing.T) {
	r := g3Setup(t, "done")
	g3Unmerge(r, "t-int")
	g3Put(r, "t-int", "review", kernel.FactoryDecider, factoryd.CriterionVerdict{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest})
	if n, err := factoryd.GrantCriteria(t.Context(), r.pg, g3Plan, "sebastian", 7); err != nil || n != 3 {
		t.Fatalf("grant = %d, %v; want 3 (c1, c2, c3), nil", n, err)
	}
}
