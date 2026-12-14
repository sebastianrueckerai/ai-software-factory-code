package gates_test

import (
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// TestTheTestsAHumanAskedForRunOncePerAsk: a criteria_rerun ask the human answers with
// run_criteria files the ask on the plan and queues its tests; a second ask while they are
// queued is refused, and the pass runs them once.
func TestTheTestsAHumanAskedForRunOncePerAsk(t *testing.T) {
	r := g3Setup(t, "done")
	r.fj.AddStatus(repoFull, r.base, "ci / check", "success")
	spec, err := json.Marshal(factoryd.CriteriaSpec{Task: "t-int", Criteria: []string{"c1"}, Runnable: []string{"c1"}, Open: []string{"c1"}})
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.pg.OpenApproval(t.Context(), factoryd.ApprovalRequest{Kind: factoryd.ApprovalCriteriaRerun, TaskID: g3Plan, Project: repoFull, Spec: spec, Reason: "criteria never judged"})
	if err != nil {
		t.Fatal(err)
	}
	exec(r.t, r.pg, `UPDATE approval_requests SET created_at = now() - interval '2 minutes' WHERE id = $1`, id)
	if _, err := r.pg.ReconcileCases(t.Context(), repoFull); err != nil {
		t.Fatal(err)
	}
	cases, err := r.pg.CasesOf(t.Context(), g3Plan)
	if err != nil {
		t.Fatal(err)
	}
	ask := func() error {
		_, err := r.runner.Act(t.Context(), factoryd.ActInput{TaskID: g3Plan, CaseID: cases[0].ID, By: "sebastian", Via: kernel.ViaConsole, Rung: 3,
			Res: factoryd.Resolution{Action: factoryd.ActRunCriteria}})
		return err
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	asked := g3RunsOf(r, g3Plan, "asked")
	if len(asked) != 1 || asked[0]["by"] != "sebastian" {
		t.Fatalf("asked runs %+v, want one naming who asked", asked)
	}
	// the tests are queued: a second ask is refused
	if err := ask(); err == nil {
		t.Fatal("the second ask stood, want it refused while the tests are queued")
	}
	r.runner.CriteriaGatePass(t.Context())
	if n := len(g3RunsOf(r, g3Plan, "started")); n != 1 {
		t.Fatalf("%d runs started, want the asked tests run once", n)
	}
}
