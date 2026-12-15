package proofs_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// proverFiledRow is the row of entry e as the filing leaves it: filed, red.
func proverFiledRow(idx int, e factoryd.FiledProof) factoryd.PlanProof {
	return factoryd.PlanProof{Idx: idx, Round: 1, ID: e.Criterion, Origin: factoryd.ProofOriginCriterion, Criterion: e.Criterion, State: factoryd.ProofFiled,
		Path: e.Path, Suite: e.Suite, Name: e.Name, Code: e.Code, Artifact: e.Artifact, Result: "failed", Output: redOutput}
}

// rowsOf are plan1's rows as "id state result flag", sorted.
func (r *rig) rowsOf() []string {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), plan1)
	if err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for _, pp := range rows {
		got = append(got, pp.ID+" "+pp.State+" "+pp.Result+" "+pp.Flag)
	}
	slices.Sort(got)
	return got
}

func TestAFiledProversRowsAreStoredOnceWithTheirRunAtMain(t *testing.T) {
	r, _ := newProverRig(t)
	f := validFiling()
	r.seedProver(proverPlan(), "running", policy.ClassCoder, keyLog())
	held, err := r.pg.PlanProofs(context.Background(), plan1)
	if err != nil || len(held) != 1 {
		t.Fatalf("hold-out rows = %+v, %v", held, err)
	}
	hold := held[0]
	hold.State, hold.Path, hold.Suite, hold.Name, hold.Code = factoryd.ProofFiled, f[3].Path, f[3].Suite, f[3].Name, f[3].Code
	hold.Result, hold.Output, hold.Flag = "missing", "undefined: keys.Log", factoryd.ProofFlagUnrunnable
	if err := r.pg.FilePlanProofs(context.Background(), plan1, []factoryd.PlanProof{proverFiledRow(1, f[0]), proverFiledRow(2, f[2]), proverFiledRow(3, f[1]), hold}); err != nil {
		t.Fatal(err)
	}
	r.newProver("filed 4 proofs, filing 3")
	if err := r.reportProver(); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	if pods := r.cluster.created(); len(pods) != 0 {
		t.Fatalf("pods = %v, want none", pods)
	}
	want := []string{"door stored failed ", "key_log stored missing unrunnable", "reads_calm stored failed ", "size_bound stored failed "}
	if got := r.rowsOf(); !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	stored := r.eventsOf(kernel.EventProofsStored)
	if len(stored) != 1 {
		t.Fatalf("proofs_stored = %+v", stored)
	}
	b, _ := json.Marshal(stored[0].Detail)
	if want := `{"commit":"m0","flagged":[{"criterion":"holdout-4","flag":"unrunnable"}],` +
		`"prover":"t-prove","stored":["holdout-4","size_bound","reads_calm","door"]}`; string(b) != want {
		t.Fatalf("proofs_stored = %s, want %s", b, want)
	}
	if err := r.reportProver(); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if n := len(r.eventsOf(kernel.EventProofsStored)); n != 1 {
		t.Fatalf("proofs_stored %d after the retry; want one", n)
	}
}
