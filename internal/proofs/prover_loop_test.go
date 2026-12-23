package proofs_test

import (
	"fmt"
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

// The stop of 2026-12-23, by construction: the first stage stored its
// proofs, and the second owes ten. One call files the ten and refuses, by
// its own name, an entry of a stored proof, whose row it leaves as it was.
// The run at main stores the six tests that fail by assertion, each on its
// own, and sends back the four whose package does not build, as a test
// that names a function main lacks: the next session reads the store, the
// four findings and their tests, and owes those four alone. Once it files
// them the plan owes nothing more, and their run stores them.
func TestTenOwedProofsAreFiledAndStoredEachOnItsOwn(t *testing.T) {
	r, _ := newProverRig(t)
	rows := []gateresults.PlanProof{promise(1, "s01", true), promise(2, "s02", true)}
	var owed []string
	for idx := 3; idx <= 12; idx++ {
		id := fmt.Sprintf("p%02d", idx)
		owed = append(owed, id)
		rows = append(rows, promise(idx, id, false))
	}
	r.seedPlan(stagePlan(), "running", rows...)
	r.proverTask()
	stored := r.filedRows()["s01"]

	entries := []factoryd.FiledProof{filingEntry("s01", "TestS01")}
	for _, id := range owed {
		entries = append(entries, filingEntry(id, testName(id)))
	}
	want := factoryd.ProofsFiled{Filing: 1, Findings: []string{"file_proofs: s01: its proof is stored, so the plan owes none of it: leave it out"}, Filed: owed, Stored: 2}
	if got := r.file(entries); !reflect.DeepEqual(got, want) {
		t.Fatalf("the filing = %+v, want %+v", got, want)
	}
	if pp := r.filedRows()["s01"]; !reflect.DeepEqual(pp, stored) {
		t.Fatalf("s01 after its refused entry = %+v, want it as stored: %+v", pp, stored)
	}

	var ran []harness.ProofRun
	for i, id := range owed {
		entry := fmt.Sprintf("holdout-%d", i+3)
		if i < 6 {
			ran = append(ran, failedRun(t, entry, testName(id), "want 201, got 404"))
			continue
		}
		ran = append(ran, harness.ProofRun{ID: entry, Started: true, Exit: 1, Output: undefinedOut(id),
			Report: gz(t, junit(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/`+id+` [build failed]&#xA;</failure></testcase>`))})
	}
	r.cluster.script(runs(proofLines(ran...)))
	if got := r.runFiled(); got != (activityio.FiledRun{Again: true}) {
		t.Fatalf("the run at main = %+v, want the next session for the four sent back", got)
	}
	after := r.filedRows()
	if !reflect.DeepEqual(after["s01"], stored) || after["s02"].State != gateresults.ProofStored {
		t.Errorf("s01 and s02 after the run = %+v and %+v, want them as stored", after["s01"], after["s02"])
	}
	for i, id := range owed {
		state, result := gateresults.ProofStored, gateresults.ProofFailed
		if i >= 6 {
			state, result = gateresults.ProofFiled, gateresults.ProofMissing
		}
		if pp := after[id]; pp.State != state || pp.Result != result || pp.Flag != "" {
			t.Errorf("%s = %s %q flagged %q, want %s %q", id, pp.State, pp.Result, pp.Flag, state, result)
		}
	}

	s := r.filingSession()
	var head strings.Builder
	head.WriteString("The plan's store holds 8 of its 12 proofs: s01, s02, p03, p04, p05, p06, p07 and p08. It owes the 4 listed below.\n\n" +
		"These filed tests ran at main abcdef0 with results their kinds do not allow:\n")
	for _, id := range owed[6:] {
		head.WriteString("- Run 1 of 3. " + id + ": the run of " + testName(id) + ` at main abcdef0 has the result "missing": the report holds no test of that name, ` +
			"as when the package does not build. A proof of kind test must fail at main. Its output:\n```\n" + strings.TrimSuffix(undefinedOut(id), "\n") + "\n```\n" + openMiss + "\n")
	}
	head.WriteString("These tests are back in your clone at their paths: proofs/p09/p09_test.go, proofs/p10/p10_test.go, proofs/p11/p11_test.go and proofs/p12/p12_test.go. " +
		"Correct each test a finding names, then file it again.\n\n")
	guide := r.podEnv(s.pod)["REPORT_GUIDE"]
	if !strings.HasPrefix(guide, head.String()) {
		t.Fatalf("REPORT_GUIDE = %q, want it to open with\n%s", guide, head.String())
	}
	var listed []string
	for line := range strings.SplitSeq(guide, "\n") {
		if id, _, ok := strings.Cut(line, " (extra promise"); ok {
			listed = append(listed, strings.TrimPrefix(id, "- "))
		}
	}
	if !reflect.DeepEqual(listed, owed[6:]) {
		t.Fatalf("the guide lists %v, want the four still owed", listed)
	}

	want = factoryd.ProofsFiled{Filing: 2, Filed: owed[6:], Stored: 8}
	if got := r.file(entries[7:]); !reflect.DeepEqual(got, want) {
		t.Fatalf("the second session's filing = %+v, want %+v", got, want)
	}
	if err := s.end(); err != nil {
		t.Fatalf("the session's activity: %v", err)
	}
	ran = nil
	for i, id := range owed[6:] {
		ran = append(ran, failedRun(t, fmt.Sprintf("holdout-%d", i+9), testName(id), "want 201, got 404"))
	}
	r.cluster.script(runs(proofLines(ran...)))
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the second run at main = %+v, want it to store with nothing owed", got)
	}
	for id, pp := range r.filedRows() {
		if pp.State != gateresults.ProofStored {
			t.Errorf("%s = %s, want stored", id, pp.State)
		}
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
