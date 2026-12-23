package planning_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// A plan whose request of its stored revision failed starts that step again
// on its retry: the run requests the revision and files its cards, and no
// planner session runs.
func TestARetriedPlanRequestsTheRevisionWhoseRequestFailed(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	plan := w.planbPlanTask("alice")
	w.planbEarlier(plan.ID)
	n := w.planbAdd(plan.ID, testPlan(), "")
	w.setStatus(plan.ID, "failed")
	if err := w.runner.Timeline().Append(ctx, plan.ID, "final", map[string]any{"state": "failed",
		"reason": "request plan: forgejo GET /api/v1/repos/sf/linkshort/issues/1/comments: the answer is longer than its read limit of 1048576 bytes"}); err != nil {
		t.Fatal(err)
	}
	if issue, err := w.runner.RetryCard(ctx, plan.ID, "ana"); err != nil || issue != plan.IssueNumber || w.task(plan.ID).Status != "queued" {
		t.Fatalf("retry: issue %d, %v, plan %s; want the plan's own issue, queued", issue, err, w.task(plan.ID).Status)
	}
	r := w.planbRunOf(plan.ID)
	r.planner(planbSessionTime, func(planbSession) plans.PlanResult {
		t.Error("a planner session ran")
		return plans.PlanResult{}
	})
	if final := r.run(); final != "done" {
		t.Fatalf("final %q, want done", final)
	}
	if got, want := w.planbFinal(plan.ID), fmt.Sprintf("done: plan revision %d filed 4 cards", n); got != want {
		t.Fatalf("final %q, want %q", got, want)
	}
	if _, err := w.runner.RetryCard(ctx, plan.ID, "ana"); err == nil || err.Error() != fmt.Sprintf("Plan #%d did not fail: it is done. Ask for changes to it (`request_changes`), or replan it (`replan`).", plan.IssueNumber) {
		t.Fatalf("a retry of the done plan: %v", err)
	}
}

// A revision whose cards form a cycle files none. The refusal is commented once
// and recorded, no request opens, and the next session gets it as a finding.
func TestRequestPlanRefusesACycleAndTheNextSessionGetsItAsAFinding(t *testing.T) {
	cycle := "plan: the dependencies form a cycle: links-api -> redirects -> links-api"
	t.Run("the activity", func(t *testing.T) {
		w := newWorld(t)
		plan := w.planbPlanTask("alice")
		w.planbEarlier(plan.ID)
		p := testPlan()
		p.Cards[1].DependsOn = []string{"redirects"}
		n := w.planbAdd(plan.ID, p, "")
		for range 2 {
			if ref := w.mustRequest(plan.ID, n); !slices.Equal(ref.Refused, []string{cycle}) || len(ref.Filed) != 0 || ref.Revision != n {
				t.Fatalf("ref %+v", ref)
			}
		}
		is := w.f.Issue(repo, plan.IssueNumber)
		want := fmt.Sprintf("Revision %d files no cards. The planner was told:\n\n- %s", n, cycle)
		if len(is.Comments) != 1 || is.Comments[0].Body != want || w.f.Issue(repo, plan.IssueNumber+1) != nil || len(w.wf.startedIDs()) != 0 {
			t.Errorf("comments %v, issue after the plan %v, started %v; want the one comment %q and no card filed", w.planbComments(plan), w.f.Issue(repo, plan.IssueNumber+1), w.wf.startedIDs(), want)
		}
		approvals, _ := w.pg.ApprovalRequests(context.Background(), "pending")
		if got := w.task(plan.ID); len(approvals) != 0 || got.Status != "running" {
			t.Errorf("approvals %+v, plan task %s; want none, running", approvals, got.Status)
		}
		if steps := w.planbPlanSteps(plan.ID); len(steps) != 0 {
			t.Errorf("steps %v, want none", steps)
		}
		refused, err := w.pg.TaskEventsOfKind(context.Background(), plan.ID, kernel.EventPlanRefused, 5)
		if err != nil || len(refused) != 2 {
			t.Fatalf("plan_refused rows %+v, %v; want two, one a request", refused, err)
		}
		for _, e := range refused {
			if e.Detail["step"] != "filing" || fmt.Sprint(e.Detail["findings"]) != fmt.Sprint([]string{cycle}) {
				t.Errorf("plan_refused row %v, want the filing's step and the cycle", e.Detail)
			}
		}
	})
	t.Run("the workflow", func(t *testing.T) {
		w := newWorld(t)
		plan := w.planbPlanTask("alice")
		w.planbEarlier(plan.ID)
		p := testPlan()
		p.Cards[1].DependsOn = []string{"redirects"}
		r := w.planbRunOf(plan.ID)
		r.planner(planbSessionTime, r.planbStores(p), r.planbStores(planbPlanN(2)))
		if final := r.run(); final != "done" {
			t.Fatalf("final %q, want done", final)
		}
		if got := w.planbFinal(plan.ID); got != "done: plan revision 3 filed 4 cards" {
			t.Errorf("final %q", got)
		}
		if want := [][]string{nil, {cycle}}; !planbEqual(r.planbGiven(), want) {
			t.Errorf("planner sessions were given %q, want %q", r.planbGiven(), want)
		}
		if got := w.planbAsks(plan.ID); len(got) != 0 {
			t.Errorf("questions put to a human %q, want none", got)
		}
	})
}
