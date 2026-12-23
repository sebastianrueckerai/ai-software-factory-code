package gates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// owedPlanRows are twelve kept extra promises, idx 1 to 12, the first
// stored of them stored with their tests, the rest okayed with none.
func owedPlanRows(stored int) []gateresults.PlanProof {
	var rows []gateresults.PlanProof
	for idx := 1; idx <= 12; idx++ {
		id := fmt.Sprintf("p%02d", idx)
		pp := gateresults.PlanProof{Idx: idx, Round: 1, Origin: gateresults.ProofOriginHoldout, ID: id, Claim: "claim of " + id, Inputs: "inputs", Expected: "expected",
			State: gateresults.ProofOkayed}
		if idx <= stored {
			pp.State, pp.Suite, pp.Name, pp.Path, pp.Code = gateresults.ProofStored, "proofs/"+id, "TestP"+id[1:], "proofs/"+id+"/"+id+"_test.go", "package "+id
		}
		rows = append(rows, pp)
	}
	return rows
}

// owedRig is a gate rig whose plan carries one test a card writes, crud,
// and keeps twelve extra promises, stored of them stored, with its prover
// t-prover at status, for the plan's revision 1.
func owedRig(t *testing.T, stored int, status string) *gateRig {
	t.Helper()
	r := newGateRigIn(t, true, gateRigCriteria(carriedCriterion("crud", "internal/server", "TestCRUD")), owedPlanRows(stored)...)
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-prover", Kind: "agent", Track: policy.TrackDirect, Status: status, Repository: repoFull,
		Process: "maintenance", Parent: gateRigPlan, Source: kernel.SourceProver, RequiredCapabilities: []string{policy.ClassProver}, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskPlanRevision(ctx, "t-prover", 1); err != nil {
		t.Fatal(err)
	}
	return r
}

// posted are the entry ids of the gate's one posted list.
func (g *gateRig) posted() []string {
	g.t.Helper()
	if len(g.worker.lists) != 1 {
		g.t.Fatalf("posted lists = %q, want one", g.worker.lists)
	}
	var list []harness.Proof
	if err := json.Unmarshal([]byte(g.worker.lists[0]), &list); err != nil {
		g.t.Fatal(err)
	}
	var ids []string
	for _, e := range list {
		ids = append(ids, e.ID)
	}
	return ids
}

// The gate reads the plan's owed proofs, the list the prover files
// against. With 4 of its 12 proofs owed and its prover running, the gate
// runs no test and waits, naming the count; once that prover has ended
// for good (a human closed it), it runs the 8 stored and the carried test
// and holds each owed promise as a line for the human, which says why no
// test of it came. With nothing owed it runs every stored proof though the
// prover still runs.
func TestTheGateWaitsWhileItsPlanOwesProofsItsProverMayStore(t *testing.T) {
	r := owedRig(t, 8, "running")
	res, err := r.gate()
	if want := "The plan's prover t-prover owes 4 of the plan's 12 proofs.\nIt is queued, running or waiting for an answer on its own card. Answer once it has stored them or ended."; err != nil || res.Escalate != want {
		t.Fatalf("the gate while the prover runs = %+v, %v; want the ask %q", res, err, want)
	}
	if len(r.worker.lists) != 0 {
		t.Fatalf("posted lists = %q, want none while the prover runs", r.worker.lists)
	}

	if err := r.pg.EndClosed(context.Background(), "t-prover", []string{"running"}, "closed by sebastian; the prover ended with 4 of the plan's 12 proofs not stored"); err != nil {
		t.Fatal(err)
	}
	runs := []harness.ProofRun{passCriterion(t, "crud", "TestCRUD")}
	for idx := 1; idx <= 8; idx++ {
		runs = append(runs, passCriterion(t, fmt.Sprintf("holdout-%d", idx), fmt.Sprintf("TestP%02d", idx)))
	}
	r.cluster.script(podRuns(proofLog(runs...)))
	res, err = r.gate()
	var card []string
	for idx := 9; idx <= 12; idx++ {
		card = append(card, fmt.Sprintf("Extra promise holdout-%d has no stored test: the plan's prover t-prover ended closed without it.", idx))
	}
	if err != nil || res.Escalate != "" || len(res.Findings) != 0 || !slices.Equal(res.Card, card) {
		t.Fatalf("the gate once the prover ended = %+v, %v; want no ask, no finding and the card lines %q", res, err, card)
	}
	want := []string{"crud", "holdout-1", "holdout-2", "holdout-3", "holdout-4", "holdout-5", "holdout-6", "holdout-7", "holdout-8"}
	if got := r.posted(); !slices.Equal(got, want) {
		t.Errorf("posted %v, want %v", got, want)
	}

	all := owedRig(t, 12, "running")
	for idx := 9; idx <= 12; idx++ {
		runs = append(runs, passCriterion(t, fmt.Sprintf("holdout-%d", idx), fmt.Sprintf("TestP%02d", idx)))
	}
	all.cluster.script(podRuns(proofLog(runs...)))
	res, err = all.gate()
	if err != nil || res.Escalate != "" || len(res.Findings) != 0 || len(res.Card) != 0 {
		t.Fatalf("the gate with nothing owed = %+v, %v; want no ask, no finding and no card line", res, err)
	}
	if got := all.posted(); len(got) != 13 || got[0] != "crud" || got[12] != "holdout-12" {
		t.Errorf("posted %v, want crud and the twelve stored promises", got)
	}
}
