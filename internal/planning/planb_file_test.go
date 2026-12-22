package planning_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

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
