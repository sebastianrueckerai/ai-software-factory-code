package gates_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g3OffMain seeds the criteria plan with its integration card closed and unmerged, its
// foundation card done, and gate rows that met c1 and c3 at the card's head: the rows judge
// no head on main.
func g3OffMain(t *testing.T) *rig {
	t.Helper()
	r := g3Setup(t, "closed")
	g3Unmerge(r, "t-int")
	g3Merge(r, "card-foundation")
	g3Put(r, "t-int", "gate", kernel.FactoryDecider,
		g3Verdict("c1", "gate", "met", factoryd.CriterionTest),
		g3Verdict("c3", "gate", "met", factoryd.CriterionInvariant))
	return r
}

func TestTheProductionHoldReadsRowsOffMainAsOpenUntilARunOnMainSettlesThem(t *testing.T) {
	r := g3OffMain(t)
	ctx := t.Context()
	rev, ok, err := r.pg.PlanRevision(ctx, g3Plan, 0)
	if err != nil || !ok {
		t.Fatalf("plan revision: %v %v", ok, err)
	}
	var p factoryd.Plan
	if err := unmarshalInto(rev.Plan, &p); err != nil {
		t.Fatal(err)
	}
	g3Put(r, "t-int", "approver", "sebastian", g3Verdict("c2", "approver", "met", factoryd.CriterionHuman))
	open, err := factoryd.PlanOpenCriteria(ctx, r.pg, g3Plan, p)
	if err != nil || len(open) != 2 || open[0].ID != "c1" || open[1].ID != "c3" {
		t.Fatalf("open = %v, %v; want c1 and c3 (c2 has the approver's met row)", open, err)
	}
	g3RunsOnMain(r, []string{"c1", "c3"})
	if open, err = factoryd.PlanOpenCriteria(ctx, r.pg, g3Plan, p); err != nil || len(open) != 0 {
		t.Fatalf("after the run on main: open = %v, %v; want none", open, err)
	}
}
