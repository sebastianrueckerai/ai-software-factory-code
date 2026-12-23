package proofs_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

func atMainPlan() plans.Plan {
	test := func(id string) plans.PlanCriterion {
		return plans.PlanCriterion{ID: id, Kind: plans.CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id}
	}
	item := func(id string) plans.PlanItem { return plans.PlanItem{Criterion: id, Text: "the item of " + id} }
	return plans.Plan{Summary: "s",
		Criteria: []plans.PlanCriterion{test("size_bound"), test("group_open"), test("door"), {ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."}},
		Cards: []plans.PlanCard{
			{Key: "base", Role: kernel.RoleFoundation, Acceptance: []plans.PlanItem{{Text: "the contracts compile"}}},
			{Key: "sizes", Role: kernel.RoleFeature, Acceptance: []plans.PlanItem{item("size_bound")}},
			{Key: "doors", Role: kernel.RoleFeature, Acceptance: []plans.PlanItem{item("door")}},
			{Key: "integ", Role: kernel.RoleIntegration, Acceptance: []plans.PlanItem{item("size_bound")}},
		}}
}

func atMainRows() []gateresults.PlanProof {
	return []gateresults.PlanProof{
		{Idx: 1, Origin: gateresults.ProofOriginCriterion, Criterion: "size_bound", ID: "size_bound", State: gateresults.ProofStored, Suite: "proofs/size_bound", Name: "TestSizeBound",
			Claim: "claim of size_bound", Inputs: "inputs of size_bound", Expected: "expected of size_bound", Path: "proofs/size_bound/size_bound_test.go", Code: "package size_bound"},
		{Idx: 2, Origin: gateresults.ProofOriginCriterion, Criterion: "door", ID: "door", State: gateresults.ProofStored, Suite: "proofs/door", Name: "TestDoor",
			Claim: "claim of door", Inputs: "inputs of door", Expected: "expected of door", Path: "proofs/door/door_test.go", Code: "package door"},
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
	var got gateresults.ProofsAtMain
	if err := val.Get(&got); err != nil {
		t.Fatal(err)
	}
	main := r.fj.Branch(r.repo, "main")
	want := gateresults.ProofsAtMain{Head: main, Met: true, Reason: "proofs met at " + textutil.ShortSHA(main) + ": size_bound"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if len(r.posted()) != 1 {
		t.Fatalf("lists = %q", r.posted())
	}
}
