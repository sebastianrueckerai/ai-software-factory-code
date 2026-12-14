package ladder_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// criteriaCase files a done plan whose criteria request waits and lets the heal open its
// case, as the close check does for a plan whose events writer missed it.
func (w *world) criteriaCase(taskID string) (int64, factoryd.Case) {
	w.t.Helper()
	w.task(taskID, "done", func(c *kernel.Task) { c.Track = "plan"; c.Source = "" })
	w.exec(`UPDATE tasks SET finished_at = now() WHERE id = $1`, taskID)
	spec, _ := json.Marshal(factoryd.CriteriaSpec{Task: taskID})
	id, err := w.pg.OpenApproval(w.t.Context(), factoryd.ApprovalRequest{Kind: factoryd.ApprovalCriteria, TaskID: taskID, Project: demoRepo, Spec: spec, Reason: "criteria not met: c1"})
	if err != nil {
		w.t.Fatal(err)
	}
	w.backdateApproval(id)
	if rep, err := w.pg.ReconcileCases(w.t.Context(), demoRepo); err != nil || rep.Opened != 1 {
		w.t.Fatalf("the heal = %+v, %v; want the criteria case opened", rep, err)
	}
	var caseID int64
	if err := w.queryRow(`SELECT id FROM cases WHERE task_id = $1 AND kind = 'plan_criteria' AND status = 'open'`, taskID).Scan(&caseID); err != nil {
		w.t.Fatal(err)
	}
	return id, w.caseByID(caseID)
}

// A criteria case ends with its request however the request ends: restart_plan's work
// closes the plan and Act resolves the case once under that name, the plan's own close
// outside Act ends it too, and a granted request leaves no second case for the heal.
func TestACriteriaCaseEndsWithItsRequest(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()

	_, c := w.criteriaCase("t-restart")
	w.act(factoryd.ActInput{TaskID: "t-restart", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActRestartPlan, Note: "split it in two"},
		Work: func(ctx context.Context) (int64, error) {
			return 0, w.pg.ClosePlanWithWaivers(factoryd.LeaveCaseToAct(ctx), "t-restart", "sebastian", func(context.Context) (factoryd.PlanClose, error) {
				return factoryd.PlanClose{Home: "t-restart", Words: "Closed by sebastian: split it in two"}, nil
			})
		}})
	got := w.caseByID(c.ID)
	var status string
	if err := w.queryRow(`SELECT status FROM approval_requests WHERE task_id = 't-restart' AND kind = 'criteria'`).Scan(&status); err != nil || status != "approved" {
		t.Fatalf("the request is %q, %v; want it decided by the plan's close", status, err)
	}
	if got.Status != factoryd.CaseResolved || got.Resolution == nil || got.Resolution.Action != factoryd.ActRestartPlan || got.Resolution.By != "sebastian" {
		t.Fatalf("the case is %s %+v; want it resolved once as restart_plan by sebastian", got.Status, got.Resolution)
	}

	_, outside := w.criteriaCase("t-outside")
	if err := w.pg.ClosePlanWithWaivers(ctx, "t-outside", "sebastian", func(context.Context) (factoryd.PlanClose, error) {
		return factoryd.PlanClose{Home: "t-outside", Words: "Closed by sebastian."}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(outside.ID); got.Status != factoryd.CaseResolved {
		t.Fatalf("the case is %s after the plan's own close, want it resolved", got.Status)
	}

	id, grant := w.criteriaCase("t-grant")
	w.act(factoryd.ActInput{TaskID: "t-grant", CaseID: grant.ID, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActGrantCriteria},
		Work: func(ctx context.Context) (int64, error) {
			return 0, w.pg.DecideApproval(factoryd.LeaveCaseToAct(ctx), id, factoryd.ApprovalCriteria, "approved", "sebastian", "one more bounded card")
		}})
	if got := w.caseByID(grant.ID); got.Status != factoryd.CaseResolved || got.Resolution == nil || got.Resolution.Action != factoryd.ActGrantCriteria {
		t.Fatalf("the case is %s %+v; want it resolved by the grant", got.Status, got.Resolution)
	}
	if rep, err := w.pg.ReconcileCases(ctx, demoRepo); err != nil || rep.Opened != 0 {
		t.Fatalf("the heal after the grant = %+v, %v; want no second case", rep, err)
	}
}

// A merge request whose case an answer resolved without deciding the request gets its case
// again from the heal: the human is not left with a request nobody asks about.
func TestAMergeRequestWhoseCaseWasAnsweredWithoutDecidingGetsItsCaseAgain(t *testing.T) {
	for _, res := range []factoryd.Resolution{
		{Action: factoryd.ActContinue, Note: "look at the flaky test first"},
		{Action: factoryd.ActResume},
	} {
		t.Run(res.Action, func(t *testing.T) {
			w := newWorld(t)
			w.task("t-merge", "waiting-agent", func(c *kernel.Task) { c.Source = ""; c.BudgetEUR = 5 })
			id := w.openMerge("t-merge", "abc1479")
			w.backdateApproval(id)
			if rep, err := w.pg.ReconcileCases(t.Context(), demoRepo); err != nil || rep.Opened != 1 {
				t.Fatalf("the heal = %+v, %v; want the merge's case opened", rep, err)
			}
			c := w.caseByID(mergeID(t, w, id))
			w.act(factoryd.ActInput{TaskID: "t-merge", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaChat, Rung: 3, Res: res})
			rep, err := w.pg.ReconcileCases(t.Context(), demoRepo)
			open, _ := w.pg.OpenCasesOf(t.Context(), "t-merge")
			if err != nil || rep.Opened != 1 || !slices.ContainsFunc(open, func(k factoryd.Case) bool { return k.Kind == factoryd.CaseMergeApproval }) {
				t.Fatalf("the heal after %s = %+v, %v, live %+v; want the request's case opened again", res.Action, rep, err, open)
			}
		})
	}
}
