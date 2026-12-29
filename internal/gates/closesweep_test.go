package gates_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// g7backdate puts t-plan's plan_closed row a lifetime ago, so the sweep may finish it now.
func g7backdate(t *testing.T, r *rig) {
	t.Helper()
	exec(t, r.pg, `UPDATE events SET at = now() - interval '2 minutes' WHERE task_id = 't-plan' AND kind = 'plan_closed'`)
}

// g7closes are t-plan's plan_closed event rows.
func g7closes(t *testing.T, r *rig) []kernel.Event {
	t.Helper()
	rows, err := r.pg.TaskEventsOfKind(t.Context(), g3Plan, kernel.EventPlanClosed, 10)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func g7status(t *testing.T, r *rig, id string) kernel.Task {
	t.Helper()
	task, ok, err := r.pg.Task(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("task %s: %v, %v", id, ok, err)
	}
	return task
}

func TestAnApproversCloseWaivesOpenPromisesAndTheSweepEndsThePlanOnItsIssue(t *testing.T) {
	r := g3Setup(t, "done")
	issue := g3PlanIssue(r)
	if _, _, _, err := r.runner.CloseHeldPlan(t.Context(), g3Plan, "mallory", "why", false); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("a writer's close: %v, want ErrNotApprover", err)
	}
	if _, _, _, err := r.runner.CloseHeldPlan(t.Context(), g3Plan, kernel.ChatUser, "why", true); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("the project agent's close: %v, want ErrNotApprover", err)
	}
	if err := r.runner.CheckClosePlan(t.Context(), g3Plan, kernel.ChatUser, "why", true); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("the check of the agent's close: %v, want ErrNotApprover", err)
	}
	if err := r.runner.CheckClosePlan(t.Context(), g3Plan, "sebastian", "why", true); err != nil {
		t.Fatalf("the check of an approver's close: %v", err)
	}
	if len(g7closes(t, r)) != 0 {
		t.Fatalf("%d plan_closed rows after refused closes, want none", len(g7closes(t, r)))
	}
	n, words, merged, err := r.runner.CloseHeldPlan(t.Context(), g3Plan, "sebastian", "moved on", true)
	rows, _ := r.pg.CriteriaVerdicts(t.Context(), "t-int")
	if err != nil || n != 3 || len(rows) != 3 {
		t.Fatalf("CloseHeldPlan = %d, %v, rows %d; want 3 waived on the plan card", n, err, len(rows))
	}
	if want := "closed by sebastian: moved on; its merged cards stay on main"; words != want || !merged {
		t.Fatalf("words %q merged %t, want %q and true", words, merged, want)
	}
	// state/closed is added and taken off again, so the repository has the label
	for _, l := range []string{"plan", "state/closed", "state/done"} {
		r.fj.Label(repoFull, issue, "sebastian", l, true)
	}
	r.fj.Label(repoFull, issue, "sebastian", "state/closed", false)
	g7backdate(t, r)
	if len(g7closes(t, r)) != 1 {
		t.Fatalf("plan_closed rows %d, want 1", len(g7closes(t, r)))
	}
	for _, row := range rows {
		if row.Verdict != "waived" || row.Source != factoryd.CriteriaSourceApprover || row.Evidence != "moved on" {
			t.Fatalf("row %+v, want the approver's waiver for moved on", row)
		}
	}
	r.runner.CriteriaPass(t.Context())
	plan := g7status(t, r, g3Plan)
	if plan.Status != "closed" || plan.ClosingReason != "closed by sebastian: moved on; its merged cards stay on main" || r.fj.Issue(repoFull, issue).State != "closed" {
		t.Fatalf("plan %q for %q, issue %s; want closed for the words", plan.Status, plan.ClosingReason, r.fj.Issue(repoFull, issue).State)
	}
	comments := r.fj.Issue(repoFull, issue).Comments
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "closed by sebastian: moved on") {
		t.Fatalf("comments %v, want the closing words once", comments)
	}
	if got := r.fj.Issue(repoFull, issue).Labels; !slices.Equal(got, []string{"plan", "state/closed"}) {
		t.Fatalf("the plan's issue is labelled %q, want plan and state/closed", got)
	}
}

// A done plan whose repository Forgejo no longer has ends closed at once,
// and the case of its wait on a failed card ends with it, so no retry of
// the check and no open case outlives the plan.
func TestAPlanWhoseRepositoryIsGoneEndsClosedWithItsCases(t *testing.T) {
	r := g3Setup(t, "done")
	issue := g3PlanIssue(r)
	c, _, err := r.pg.OpenCase(t.Context(), cases.Case{TaskID: g3Plan, Repository: repoFull, Kind: casekinds.CaseDependencyFailed, StateKey: "card-foundation", Problem: "A card of this plan failed."})
	if err != nil {
		t.Fatal(err)
	}
	r.fj.Fail(fmt.Sprintf("GET /api/v1/repos/%s/issues/%d", repoFull, issue), http.StatusNotFound, "")
	r.fj.Fail("GET /api/v1/repos/"+repoFull, http.StatusNotFound, "")
	r.runner.CriteriaPass(t.Context())
	if got := g7status(t, r, g3Plan).Status; got != "closed" {
		t.Fatalf("the plan is %q, want closed", got)
	}
	if _, err := r.pg.ReconcileCases(t.Context(), repoFull); err != nil {
		t.Fatal(err)
	}
	if got, err := r.pg.CaseByID(t.Context(), c.ID); err != nil || got.Status != cases.CaseWithdrawn {
		t.Fatalf("the case is %q (%v), want withdrawn", got.Status, err)
	}
}

// A done plan stays done while its repository stands: a 404 on its issue
// alone, a refused token or a forbidden read is no end of the plan.
func TestAPlanWhoseIssueReadFailsWhileItsRepositoryStandsStaysDone(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := g3Setup(t, "done")
			r.fj.Fail(fmt.Sprintf("GET /api/v1/repos/%s/issues/%d", repoFull, g3PlanIssue(r)), status, "")
			r.runner.CriteriaPass(t.Context())
			if got := g7status(t, r, g3Plan).Status; got != "done" {
				t.Fatalf("the plan is %q after a %d on its issue, want done", got, status)
			}
		})
	}
}
