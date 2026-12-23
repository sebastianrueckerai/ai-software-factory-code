package gates_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// This file runs over the criteria gate's rig (newGateRig and its cluster).

// A merged card built against door_open, which a replan replaced by
// door_open_twice: its citation works on door_open_twice, and the gate on
// the integration card judges door_open_twice by its test and holds no row
// of door_open.
func TestTheGateJudgesTheCriterionThatReplacedAMergedCardsCitation(t *testing.T) {
	twice := plans.PlanCriterion{ID: "door_open_twice", Kind: plans.CriterionTest, Claim: "a door opens twice for its key", Inputs: "two POST /doors/1/open with key 7",
		Expected: "200 twice", Suite: "internal/doors", Name: "TestDoorOpenTwice", Replaces: "door_open"}
	p := plans.Plan{Summary: "s", Criteria: []plans.PlanCriterion{twice}, Replaced: map[string]string{"door_open": "door_open_twice"}, Cards: []plans.PlanCard{
		{Key: "integ", Role: kernel.RoleIntegration, Title: "t", Brief: "b", Acceptance: []plans.PlanItem{{Criterion: "door_open_twice", Text: "TestDoorOpenTwice passes"}}},
		{Key: "sizes", Role: kernel.RoleFeature, Title: "t", Brief: "b", Acceptance: []plans.PlanItem{{Criterion: "door_open", Text: "TestDoorOpen in internal/doors: 200"}}},
	}}
	if !p.Cites(p.Cards[1], "door_open_twice") {
		t.Fatalf("the merged card's citation of door_open works on no criterion; want door_open_twice")
	}
	r := newGateRig(t, p)
	r.cluster.script(podRuns(proofLog(passCriterion(t, "door_open_twice", "TestDoorOpenTwice"))))
	if res, err := r.gate(); err != nil || len(res.Findings) != 0 || res.Escalate != "" {
		t.Fatalf("result = %+v, %v; want no finding and no ask", res, err)
	}
	want := []harness.Proof{{ID: "door_open_twice", Suite: "./internal/doors", Name: "TestDoorOpenTwice"}}
	var list []harness.Proof
	if len(r.worker.lists) != 1 || json.Unmarshal([]byte(r.worker.lists[0]), &list) != nil || !reflect.DeepEqual(list, want) {
		t.Fatalf("posted lists = %q, want %+v", r.worker.lists, want)
	}
	if rows := r.verdicts("t1"); len(rows) != 1 || rows[0].Criterion != "door_open_twice" || rows[0].Verdict != "met" {
		t.Fatalf("rows = %+v, want door_open_twice met alone", rows)
	}
}

// A proof stored for door_open is no proof of door_open_twice, which
// replaced it: the gate runs no test of door_open and holds
// door_open_twice unmet, here where no prover will store its proof.
func TestAProofOfAReplacedCriterionIsNoProofOfItsReplacement(t *testing.T) {
	twice := testCriterion("door_open_twice")
	twice.Replaces = "door_open"
	p := gateRigCriteria(twice)
	p.Replaced = map[string]string{"door_open": "door_open_twice"}
	p.Cards[0].Acceptance = []plans.PlanItem{{Criterion: "door_open_twice", Text: "the door opens twice"}}
	r := newGateRig(t, p, storedCriterion(1, "door_open"))
	res, err := r.gate()
	if err != nil || len(res.Findings) != 0 {
		t.Fatalf("result = %+v, %v; want no finding", res, err)
	}
	held := "Criterion door_open_twice has no stored proof: the policy has no prover class of session report, so no prover runs."
	if !slices.Equal(res.Card, []string{held}) {
		t.Errorf("card lines = %q, want %q", res.Card, held)
	}
	if rows := r.verdicts("t1"); len(rows) != 1 || rows[0].Criterion != "door_open_twice" || rows[0].Verdict != "unmet" || rows[0].Evidence != held {
		t.Errorf("rows = %+v, want door_open_twice unmet alone, held", rows)
	}
	if len(r.worker.lists) != 0 {
		t.Errorf("posted lists = %q, want none", r.worker.lists)
	}
}
