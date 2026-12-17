package proofs_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

func atMainPlan() factoryd.Plan {
	test := func(id string) factoryd.PlanCriterion {
		return factoryd.PlanCriterion{ID: id, Kind: factoryd.CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id}
	}
	item := func(id string) factoryd.PlanItem { return factoryd.PlanItem{Criterion: id, Text: "the item of " + id} }
	return factoryd.Plan{Summary: "s",
		Criteria: []factoryd.PlanCriterion{test("size_bound"), test("group_open"), test("door"), {ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."}},
		Cards: []factoryd.PlanCard{
			{Key: "base", Role: kernel.RoleFoundation, Acceptance: []factoryd.PlanItem{{Text: "the contracts compile"}}},
			{Key: "sizes", Role: kernel.RoleFeature, Acceptance: []factoryd.PlanItem{item("size_bound")}},
			{Key: "doors", Role: kernel.RoleFeature, Acceptance: []factoryd.PlanItem{item("door")}},
			{Key: "integ", Role: kernel.RoleIntegration, Acceptance: []factoryd.PlanItem{item("size_bound")}},
		}}
}

func atMainRows() []factoryd.PlanProof {
	return []factoryd.PlanProof{
		{Idx: 1, Origin: factoryd.ProofOriginCriterion, Criterion: "size_bound", ID: "size_bound", State: factoryd.ProofStored, Suite: "proofs/size_bound", Name: "TestSizeBound",
			Path: "proofs/size_bound/size_bound_test.go", Code: "package size_bound"},
		{Idx: 2, Origin: factoryd.ProofOriginCriterion, Criterion: "door", ID: "door", State: factoryd.ProofStored, Suite: "proofs/door", Name: "TestDoor",
			Path: "proofs/door/door_test.go", Code: "package door"},
	}
}

func TestACardClosesOnAFullPassAtMain(t *testing.T) {
	r := newRig(t, false)
	r.seedPlan(atMainPlan(), "running", atMainRows()...)
	r.cardOf("c-"+r.task, "sizes", "running")
	r.cluster.script(runs(proofLines(passedRun(t, "size_bound", "TestSizeBound"))))
	val, err := r.activity(context.Background(), stepnames.ActivityProofsAtMain, "c-"+r.task)
	if err != nil {
		t.Fatal(err)
	}
	var got factoryd.ProofsAtMain
	if err := val.Get(&got); err != nil {
		t.Fatal(err)
	}
	main := r.fj.Branch(r.repo, "main")
	want := factoryd.ProofsAtMain{Head: main, Met: true, Reason: "proofs met at " + textutil.ShortSHA(main) + ": size_bound"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if len(r.posted()) != 1 {
		t.Fatalf("lists = %q", r.posted())
	}
}
