package gates_test

import (
	"errors"
	"slices"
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
	g3Put(r, "t-int", "gate", factoryd.FactoryDecider,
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

func TestAConfirmationByAPersonMeetsTheOpenCriteriaAndClosesThePlan(t *testing.T) {
	r := g3Setup(t, "done")
	ctx := t.Context()
	g3Put(r, "t-int", "review", factoryd.FactoryDecider,
		g3Verdict("c1", "review", "met", factoryd.CriterionTest),
		factoryd.CriterionVerdict{Criterion: "c2", Evidence: "read it", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "unmet", Evidence: "times out", Kind: factoryd.CriterionInvariant})
	r.runner.CriteriaPass(ctx)
	if pending := g3Pending(r); len(pending) != 1 || pending[0].TaskID != g3Plan {
		t.Fatalf("pending = %+v, want one criteria request of the plan", pending)
	}
	const line = "the pages read well and no endpoint times out"
	if n, err := factoryd.ConfirmDeliveredCriteria(ctx, r.pg, g3Plan, factoryd.ChatUser, line); !errors.Is(err, factoryd.ErrNotPerson) || n != 0 {
		t.Fatalf("the project agent's confirm = %d, %v; want 0, ErrNotPerson", n, err)
	}
	n, err := factoryd.ConfirmDeliveredCriteria(ctx, r.pg, g3Plan, "sebastian", line)
	if err != nil || n != 2 {
		t.Fatalf("confirm = %d, %v; want 2, nil", n, err)
	}
	for _, want := range []struct{ criterion, verdict string }{{"c2", "met"}, {"c3", "met"}} {
		var row factoryd.CriterionVerdict
		ok := false
		for _, v := range g3Rows(r, "t-int") {
			if v.Criterion == want.criterion && v.Source == factoryd.CriteriaSourceApprover {
				row, ok = v, true
			}
		}
		if !ok || row.Verdict != want.verdict || row.Evidence != line || row.DecidedBy != "sebastian" {
			t.Errorf("%s stands on %+v (found %t), want the approver's %s on %q", want.criterion, row, ok, want.verdict, line)
		}
	}
	r.runner.CriteriaPass(ctx)
	if pending := g3Pending(r); len(pending) != 0 {
		t.Fatalf("the request stayed open: %+v", pending)
	}
	approved, err := r.pg.ApprovalRequests(ctx, "approved")
	if err != nil {
		t.Fatal(err)
	}
	if len(approved) != 1 || approved[0].DecisionNote != "every criterion is met or waived" {
		t.Fatalf("approved = %+v, want the ask approved by the sweep", approved)
	}
	if _, closed, err := r.pg.PlanClosed(ctx, g3Plan); err != nil || !closed {
		t.Fatalf("the plan stayed open after the confirmation: %v", err)
	}
	if n, err := factoryd.ConfirmDeliveredCriteria(ctx, r.pg, g3Plan, "sebastian", "again"); err != nil || n != 0 {
		t.Errorf("confirm with nothing open = %d, %v; want 0, nil", n, err)
	}
}

func TestPlanDeliveredReadsACardThroughItsSuccessor(t *testing.T) {
	r := g3Setup(t, "done")
	ctx := t.Context()
	for _, tc := range []struct {
		name      string
		last      string
		successor string
		delivered bool
		open      string
	}{
		{"closed, no successor", "closed", "", true, ""},
		{"failed, no successor", "failed", "", false, "t-last"},
		{"running", "running", "", false, "t-last"},
		{"closed into a running successor", "closed", "running", false, factoryd.SuccessorID("t-last")},
		{"closed into a closed successor", "closed", "closed", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec(r.t, r.pg, `DELETE FROM tasks WHERE id IN ($1, $2)`, "t-last", factoryd.SuccessorID("t-last"))
			g3Task(r, kernel.Task{ID: "t-last", Status: tc.last, Source: factoryd.SourcePlan, Parent: g3Plan, PlanKey: "last"})
			if tc.successor != "" {
				g3Task(r, kernel.Task{ID: factoryd.SuccessorID("t-last"), Status: tc.successor, Source: factoryd.SourceSuccessor, Parent: g3Plan, PlanKey: "last"})
			}
			ok, open, err := factoryd.PlanDelivered(ctx, r.pg, g3Plan)
			if err != nil || ok != tc.delivered || open.ID != tc.open {
				t.Fatalf("PlanDelivered = %v, %q, %v; want %v, %q", ok, open.ID, err, tc.delivered, tc.open)
			}
		})
	}
}

func TestAStoreRefusesAWaiverOfACriterionThatStandsMetAlready(t *testing.T) {
	r := g3Setup(t, "done")
	ctx := t.Context()
	g3Put(r, "t-int", "review", factoryd.FactoryDecider, g3Verdict("c1", "review", "met", factoryd.CriterionTest))
	if err := factoryd.DecideCriterion(ctx, r.pg, g3Plan, "c1", "waived", "sebastian", "it holds"); !errors.Is(err, factoryd.ErrCriterionMet) {
		t.Fatalf("a waiver of a met criterion = %v, want ErrCriterionMet", err)
	}
	if rows := g3Rows(r, "t-int"); len(rows) != 1 {
		t.Errorf("the refused waiver wrote rows: %v", rows)
	}
	if err := factoryd.DecideCriterion(ctx, r.pg, g3Plan, "c3", "waived", "sebastian", "the timeout is the provider's SLA"); err != nil {
		t.Fatalf("a waiver of an open criterion = %v", err)
	}
	if rows := g3Rows(r, "t-int"); len(rows) != 2 {
		t.Errorf("rows = %v, want the open criterion's waiver beside the met row", rows)
	}
}

func TestAnApproversCloseWaivesOnlyWhatNothingSettlesOnMain(t *testing.T) {
	r := g3Setup(t, "closed")
	g3Unmerge(r, "t-int")
	ctx := t.Context()
	g3Merge(r, "card-foundation")
	g3Set(r, g3Plan, "failed")
	exec(r.t, r.pg, `UPDATE tasks SET track = 'plan' WHERE id = $1`, g3Plan)
	g3Put(r, "t-int", "gate", factoryd.FactoryDecider,
		g3Verdict("c1", "gate", "met", factoryd.CriterionTest),
		g3Verdict("c3", "gate", "met", factoryd.CriterionInvariant))
	g3RunsOnMain(r, []string{"c1", "c3"})
	rev, ok, err := r.pg.PlanRevision(ctx, g3Plan, 0)
	if err != nil || !ok {
		t.Fatal(err)
	}
	var p factoryd.Plan
	if err := unmarshalInto(rev.Plan, &p); err != nil {
		t.Fatal(err)
	}
	open, err := factoryd.PlanOpenCriteria(ctx, r.pg, g3Plan, p)
	if err != nil || len(open) != 1 || open[0].ID != "c2" {
		t.Fatalf("PlanOpenCriteria = %v, %v; want c2 alone, the human criterion", open, err)
	}
	n, _, _, err := r.runner.CloseHeldPlan(ctx, g3Plan, "sebastian", "moved on", true)
	if err != nil || n != 1 {
		t.Fatalf("CloseHeldPlan = %d, %v; want 1 waived and nil", n, err)
	}
	var waived []string
	for _, v := range g3Rows(r, "t-int") {
		if v.Source == factoryd.CriteriaSourceApprover && v.Verdict == "waived" {
			waived = append(waived, v.Criterion)
		}
	}
	if !slices.Equal(waived, []string{"c2"}) {
		t.Fatalf("waived %v, want c2 alone", waived)
	}
	if g3Count(r, g3Plan, factoryd.EventPlanClosed) != 1 {
		t.Errorf("plan_closed %d times, want 1", g3Count(r, g3Plan, factoryd.EventPlanClosed))
	}
}
