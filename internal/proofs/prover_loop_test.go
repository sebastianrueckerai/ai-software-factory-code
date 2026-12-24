package proofs_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// stagePlan is a plan in its second stage whose one test criterion a card
// carries, so the prover owes only the kept extra promises.
func stagePlan() plans.Plan {
	return plans.Plan{Summary: "s",
		Criteria: []plans.PlanCriterion{{ID: "crud", Kind: plans.CriterionTest, Claim: "boards are made and listed", Inputs: "two boards", Expected: "two rows",
			Suite: "./internal/server", Name: "TestBoardsCRUD"}},
		Cards: []plans.PlanCard{{Key: "integ", Role: kernel.RoleIntegration, Acceptance: []plans.PlanItem{{Criterion: "crud", Text: "crud"}}}}}
}

// promise is kept extra promise id at idx: okayed, or stored with the test
// the first stage's prover filed.
func promise(idx int, id string, stored bool) gateresults.PlanProof {
	pp := gateresults.PlanProof{Idx: idx, Round: 1, ID: id, Origin: gateresults.ProofOriginHoldout, Claim: "claim of " + id, Inputs: "inputs of " + id,
		Expected: "expected of " + id, State: gateresults.ProofOkayed}
	if stored {
		pp.State, pp.Path, pp.Suite, pp.Name, pp.Code = gateresults.ProofStored, "proofs/"+id+"/"+id+"_test.go", "./proofs/"+id, testName(id), "package "+id
	}
	return pp
}

// testName is the test of proof id: TestP09 for p09.
func testName(id string) string { return "Test" + strings.ToUpper(id[:1]) + id[1:] }

// undefinedOut is what go test prints for proof id's package, which names
// a function main lacks.
func undefinedOut(id string) string {
	return "# x/" + id + "\nproofs/" + id + "/" + id + "_test.go:9:2: undefined: board.Serialise\nFAIL\tx/" + id + " [build failed]\n"
}

// buildFailedRun is the run of test name of proof id, entry entry, whose
// package does not build: it calls a function main lacks.
func buildFailedRun(t *testing.T, entry, id string) harness.ProofRun {
	return harness.ProofRun{ID: entry, Started: true, Exit: 1, Output: undefinedOut(id),
		Report: gz(t, junit(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/`+id+` [build failed]&#xA;</failure></testcase>`))}
}

// The prover of 2026-12-24, by construction: main holds the foundation
// card alone, and the plan owes five extra promises. Of their tests one
// fails, one passes, as the foundation built what it asserts, and three do
// not build, as they call functions a later card adds. One run at main
// stores all five, each with its result, and the plan owes the prover
// nothing more: no next session, no test back in a clone.
func TestFiveTestsAtAMainOfTheFoundationAreStoredAfterOneRunEachWithItsOutcome(t *testing.T) {
	r, _ := newProverRig(t)
	ids := []string{"h1", "h2", "h3", "h4", "h5"}
	var rows []gateresults.PlanProof
	var entries []factoryd.FiledProof
	for i, id := range ids {
		rows = append(rows, promise(i+1, id, false))
		entries = append(entries, filingEntry(id, testName(id)))
	}
	r.seedPlan(stagePlan(), "running", rows...)
	r.proverTask()
	if got, want := r.file(entries), (factoryd.ProofsFiled{Filing: 1, Filed: ids}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the filing = %+v, want %+v", got, want)
	}
	r.cluster.script(runs(proofLines(failedRun(t, "holdout-1", "TestH1", "want 3 cards, got 0"), passedRun(t, "holdout-2", "TestH2"),
		buildFailedRun(t, "holdout-3", "h3"), buildFailedRun(t, "holdout-4", "h4"), buildFailedRun(t, "holdout-5", "h5"))))
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main = %+v, want it to store all five with nothing owed", got)
	}
	after := r.filedRows()
	for _, tc := range []struct{ id, result string }{{"h1", "failed"}, {"h2", "passed"}, {"h3", "missing"}, {"h4", "missing"}, {"h5", "missing"}} {
		if pp := after[tc.id]; pp.State != gateresults.ProofStored || pp.Result != tc.result {
			t.Errorf("%s = %s %q, want stored %q", tc.id, pp.State, pp.Result, tc.result)
		}
	}
	if got := after["h3"].Output; got != undefinedOut("h3") {
		t.Errorf("h3's output = %q, want the compiler's errors", got)
	}
	if len(r.worker.lists) != 1 {
		t.Errorf("runs at main = %d, want one", len(r.worker.lists))
	}
	ran := r.ranAtMain()
	if len(ran) != 1 {
		t.Fatalf("runs at main on the timeline = %d, want one", len(ran))
	}
	if got, want := outcomes(t, ran[0]), map[string]string{"holdout-1": "failed", "holdout-2": "passed", "holdout-3": "missing", "holdout-4": "missing", "holdout-5": "missing"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the run's outcomes = %v, want %v", got, want)
	}
	if got := filingJSON(t, ran[0].Detail["refusals"]); got != "[]" {
		t.Errorf("the run's refusals = %s, want none", got)
	}
	stored, err := r.pg.TaskEventsOfKind(t.Context(), r.plan(), kernel.EventProofsStored, 10)
	if err != nil || len(stored) != 1 {
		t.Fatalf("proofs_stored events = %d, %v, want one", len(stored), err)
	}
	if got := filingJSON(t, stored[0].Detail["stored"]); got != `["holdout-1","holdout-2","holdout-3","holdout-4","holdout-5"]` {
		t.Errorf("stored = %s, want the five", got)
	}
	var all []gateresults.PlanProof
	for _, pp := range after {
		all = append(all, pp)
	}
	if guide := factoryd.ProverGuide(stagePlan(), all, nil); strings.Contains(guide, "(extra promise") {
		t.Errorf("the prover's guide lists an owed proof:\n%s", guide)
	}
}

// A proof proves one definition: once a replan changes the expected
// numbers of a criterion whose proof is stored, the plan owes that
// criterion again. The prover's next filing of it is taken, as a filing
// of a proof that still stands is refused, and the filing leaves the
// plan owing nothing.
func TestAReplanThatChangesAStoredCriterionOwesItsProofAgain(t *testing.T) {
	r := newRig(t, false)
	p := filingPlan()
	var rows []gateresults.PlanProof
	for i, c := range p.Criteria[:4] {
		rows = append(rows, gateresults.PlanProof{Idx: i + 10, Round: 1, ID: c.ID, Origin: gateresults.ProofOriginCriterion, Criterion: c.ID,
			Claim: c.Claim, Inputs: c.Inputs, Expected: c.Expected, State: gateresults.ProofStored,
			Path: "proofs/" + c.ID + "/" + c.ID + "_test.go", Suite: "./proofs/" + c.ID, Name: "Test" + c.ID, Code: "package " + c.ID})
	}
	key := filingKeyLog()
	key.State, key.Path, key.Suite, key.Name, key.Code = gateresults.ProofStored, "proofs/key_log/key_log_test.go", "./proofs/key_log", "TestKeyLog", "package key_log"
	r.seedPlan(p, "running", append(rows, key)...)
	r.proverTask()
	if got, want := r.file([]factoryd.FiledProof{filingEntry("door", "TestDoor")}), (factoryd.ProofsFiled{Filing: 1,
		Findings: []string{"file_proofs: door: its proof is stored, so the plan owes none of it: leave it out"}, Stored: 5}); !reflect.DeepEqual(got, want) {
		t.Fatalf("a filing of a standing proof = %+v, want %+v", got, want)
	}
	p.Criteria[1].Expected = "403 for a key of another door"
	if _, err := r.pg.AddPlanRevision(t.Context(), r.plan(), mustMarshal(p), "sha2"); err != nil {
		t.Fatal(err)
	}
	if got, want := r.file([]factoryd.FiledProof{filingEntry("door", "TestDoor")}), (factoryd.ProofsFiled{Filing: 2, Filed: []string{"door"}, Stored: 4}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the filing after the replan = %+v, want %+v", got, want)
	}
	if pp := r.filedRows()["door"]; pp.State != gateresults.ProofFiled || pp.Expected != "403 for a key of another door" || pp.Round != 2 {
		t.Fatalf("door after its new filing = %s, expected %q, round %d; want filed for revision 2's definition", pp.State, pp.Expected, pp.Round)
	}
}
