package gates_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// g7DoorOpen is a carried test criterion: it names its suite and its test.
func g7DoorOpen() plans.PlanCriterion {
	return plans.PlanCriterion{ID: "door_open", Kind: plans.CriterionTest, Claim: "a door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200",
		Suite: "internal/doors", Name: "TestDoorOpen"}
}

// This file runs over the criteria gate's rig of group g7Gate (newGateRigIn and its cluster).

func TestAStoredProofRowMeetsACarriedCriterionWithoutRunningItsNamedTest(t *testing.T) {
	c := g7DoorOpen()
	row := gateresults.PlanProof{Idx: 1, Round: 1, Origin: gateresults.ProofOriginCriterion, Criterion: "door_open", ID: "door_open", State: gateresults.ProofStored,
		Claim: c.Claim, Inputs: c.Inputs, Expected: c.Expected, Suite: "proofs/door", Name: "TestDoorHeld", Path: "proofs/door/door_test.go", Code: "package door\n"}
	r := newGateRigIn(t, true, gateRigCriteria(g7DoorOpen()), row)
	r.cluster.script(podRuns(proofLog(passCriterion(t, "door_open", "TestDoorHeld"))))
	res, err := r.gate()
	if err != nil || len(res.Findings) != 0 || len(res.Card) != 0 || res.Escalate != "" || res.Skipped != "" {
		t.Fatalf("result = %+v, %v; want no finding, no card line and no ask", res, err)
	}
	want := []harness.Proof{{ID: "door_open", Suite: "./proofs/door", Name: "TestDoorHeld", File: &harness.ProofFile{Path: "proofs/door/door_test.go", Content: "package door\n"}}}
	var list []harness.Proof
	if len(r.worker.lists) != 1 || json.Unmarshal([]byte(r.worker.lists[0]), &list) != nil || !reflect.DeepEqual(list, want) {
		t.Fatalf("posted lists = %q, want the row's own test run blind with its file and no run of TestDoorOpen in ./internal/doors: %+v", r.worker.lists, want)
	}
	rows := r.verdicts("t1")
	if len(rows) != 1 || rows[0].Criterion != "door_open" || rows[0].Verdict != "met" {
		t.Fatalf("rows = %+v, want door_open met", rows)
	}
	if !slices.ContainsFunc(r.comments(), func(c string) bool { return strings.Contains(c, "1 of 1 criteria met") }) {
		t.Fatalf("comments = %q, want the 1 of 1 line", r.comments())
	}
}
