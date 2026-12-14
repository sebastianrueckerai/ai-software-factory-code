package gates_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const g3NoCriteriaWords = "Every card of this plan is done or closed, so the plan is closed."

// g3FailPATCH fails the first n closes of the plan's issue.
func g3FailPATCH(r *rig, n int) {
	r.t.Helper()
	r.fj.FailTimes(fmt.Sprintf("PATCH /api/v1/repos/%s/issues/%d", repoFull, g3PlanIssue(r)), n, http.StatusInternalServerError, `{"message":"boom"}`)
}

func TestAPlanWithoutCriteriaClosesOnceEveryCardIsDoneOrClosed(t *testing.T) {
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "closed")
	g3Merge(r, "card-1")
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 1 {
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
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 1 || len(g3IssueComments(r, g3PlanIssue(r))) != 1 {
		t.Errorf("the second pass closed or commented again: closes %d, comments %d", n, len(g3IssueComments(r, g3PlanIssue(r))))
	}
}

func TestAFailedIssueCloseLeavesTheCloseStandingForTheHealPass(t *testing.T) {
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "done")
	g3Merge(r, "card-1")
	g3FailPATCH(r, 1)
	g3Set(r, g3Plan, "failed")
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 1 || g3Open(r, g3PlanIssue(r)) != "open" {
		t.Fatalf("a failed close: plan_closed %d times, issue %s; want the close recorded and the issue open",
			n, g3Open(r, g3PlanIssue(r)))
	}
	g3Backdate(r, g3Plan, factoryd.EventPlanClosed)
	r.runner.CriteriaPass(t.Context())
	if got := g3Open(r, g3PlanIssue(r)); got != "closed" {
		t.Fatalf("the heal pass left the issue %q, want closed", got)
	}
}

func TestAPlanWaitsForItsLeafsSuccessorAndClosesOnceItIsDone(t *testing.T) {
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "failed")
	g3Merge(r, "card-1")
	succ := factoryd.SuccessorID("card-2")
	g3Task(r, kernel.Task{ID: succ, Status: "running", Source: factoryd.SourceSuccessor, Parent: g3Plan, PlanKey: "card-2"})
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 0 {
		t.Fatalf("while the successor runs: plan_closed %d times, want 0", n)
	}
	g3Set(r, succ, "done")
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 1 {
		t.Fatalf("after the successor is done: plan_closed %d times, want 1", n)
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
		if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 0 {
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
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 1 {
		t.Fatalf("once the replan filed: plan_closed %d times, want 1", n)
	}
}

func TestAPlanWithLaterRoundsStaysOpenUntilItsLastRound(t *testing.T) {
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "done")
	g3Merge(r, "card-1")
	p := factoryd.Plan{Summary: "the plan", Round: 1, Outline: []string{"more"}}
	if _, err := r.pg.AddPlanRevision(t.Context(), g3Plan, g3json(t, p), "sha-2"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 0 {
		t.Fatalf("round 1 of more closed: %d rows", n)
	}
	p = factoryd.Plan{Summary: "the plan", Round: 1}
	if _, err := r.pg.AddPlanRevision(t.Context(), g3Plan, g3json(t, p), "sha-3"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 1 {
		t.Fatalf("the last round: plan_closed %d times, want 1", n)
	}
}

func TestAPlanCardClosedWithOpenCriteriaAndAMergedCardKeepsItsHold(t *testing.T) {
	r := g3Setup(t, "done")
	g3Set(r, g3Plan, "closed")
	g3Put(r, "t-int", "review", factoryd.FactoryDecider, factoryd.CriterionVerdict{Criterion: "c1", Verdict: "unmet", Evidence: "x", Kind: factoryd.CriterionTest})
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 0 || len(g3Pending(r)) != 0 {
		t.Fatalf("a closed plan with c1 unmet: closes %d, pending %+v; want no close and no question", n, g3Pending(r))
	}
}

func TestAFailedPlansGapAskSurvivesItsCardCloseUntilAnApproversCloseEndsIt(t *testing.T) {
	r := g3Setup(t, "done")
	g3Set(r, g3Plan, "failed")
	exec(r.t, r.pg, `UPDATE tasks SET track = 'plan' WHERE id = $1`, g3Plan)
	g3Put(r, "t-int", "review", factoryd.FactoryDecider,
		factoryd.CriterionVerdict{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest},
		factoryd.CriterionVerdict{Criterion: "c2", Evidence: "read it", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "unmet", Evidence: "times out", Kind: factoryd.CriterionInvariant})
	r.runner.CriteriaPass(t.Context())
	if pending := g3Pending(r); len(pending) != 1 || pending[0].Kind != factoryd.ApprovalCriteria {
		t.Fatalf("the failed plan's gap: pending %+v, want the criteria approval", pending)
	}
	if err := r.pg.EndClosed(t.Context(), g3Plan, []string{"failed"}, "closed in Forgejo by sebastian"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 0 || len(g3Pending(r)) != 1 {
		t.Fatalf("after the card's close: closes %d, pending %+v; want none and the ask standing", n, g3Pending(r))
	}
	n, _, _, err := r.runner.CloseHeldPlan(t.Context(), g3Plan, "sebastian", "moved on", true)
	if err != nil || n != 2 {
		t.Fatalf("an approver's Close = %d, %v; want 2 waived (c2 and c3; c1 stands met)", n, err)
	}
	pending := g3Pending(r)
	approved, err := r.pg.ApprovalRequests(t.Context(), "approved")
	if err != nil {
		t.Fatal(err)
	}
	if g3Count(r, g3Plan, factoryd.EventPlanClosed) != 1 || len(pending) != 0 || len(approved) != 1 || approved[0].DecidedBy != "sebastian" {
		t.Fatalf("after the Close: closes %d, pending %+v, approved %+v; want 1, none, the ask approved by sebastian",
			g3Count(r, g3Plan, factoryd.EventPlanClosed), pending, approved)
	}
}

// g3FailPlanClosedRows makes the store refuse every new plan_closed events row until the
// returned undo drops the rule.
func g3FailPlanClosedRows(r *rig) func() {
	r.t.Helper()
	exec(r.t, r.pg, `CREATE FUNCTION g3_no_plan_closed() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'the events row is down'; END $$`)
	exec(r.t, r.pg, `CREATE TRIGGER g3_no_plan_closed BEFORE INSERT ON events
		FOR EACH ROW WHEN (NEW.kind = 'plan_closed') EXECUTE FUNCTION g3_no_plan_closed()`)
	return func() {
		exec(r.t, r.pg, `DROP TRIGGER g3_no_plan_closed ON events`)
		exec(r.t, r.pg, `DROP FUNCTION g3_no_plan_closed`)
	}
}

func TestACloseWhoseEventsRowFailsRecordsNothingUntilTheNextPassClosesAgain(t *testing.T) {
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "closed")
	g3Set(r, g3Plan, "failed")
	g3Merge(r, "card-1")
	undo := g3FailPlanClosedRows(r)
	r.runner.CriteriaPass(t.Context())
	undo()
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 0 {
		t.Fatalf("a failed events row still recorded: %d rows", n)
	}
	if got := g3Open(r, g3PlanIssue(r)); got != "closed" || len(g3IssueComments(r, g3PlanIssue(r))) != 1 {
		t.Fatalf("after the failed row: issue %s, comments %d; want the issue closed with its words once",
			got, len(g3IssueComments(r, g3PlanIssue(r))))
	}
	r.runner.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, factoryd.EventPlanClosed); n != 1 || g3Open(r, g3PlanIssue(r)) != "closed" {
		t.Fatalf("the next pass: plan_closed %d, issue %s; want the close written and the issue closed",
			n, g3Open(r, g3PlanIssue(r)))
	}
	c := g3IssueComments(r, g3PlanIssue(r))
	if len(c) != 1 || !strings.Contains(c[0], g3NoCriteriaWords) {
		t.Errorf("comments = %q, want the closing words once", c)
	}
}
