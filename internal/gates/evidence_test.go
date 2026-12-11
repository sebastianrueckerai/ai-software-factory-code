package gates_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// The gate's row reads back in its parts through the one reader: its state, and its line without the state and the
// criterion's lead. A row another writer wrote reads whole.
func TestTheGateEvidenceOfARowReadsBackInItsParts(t *testing.T) {
	plan := gateRigCriteria(testCriterion("size_bound"), testCriterion("group_open"), g5Carry("moved", "p", "TestMoved"))
	r := newGateRig(t, plan,
		storedCriterion(1, "size_bound"),
		factoryd.PlanProof{Idx: 2, Origin: factoryd.ProofOriginCriterion, Criterion: "group_open", ID: "group_open", State: factoryd.ProofOpened, Suite: "./acceptance",
			Name: "TestGroupOpen", Path: "acceptance/group_open_test.go", Code: "package acceptance"})
	r.g5commit(map[string]string{"acceptance/group_open_test.go": "package acceptance"})
	r.cluster.script(proofsRuns(proofLog(
		failCriterion(t, "size_bound", "Testsize_bound", "want 1 over, got 0"),
		passCriterion(t, "group_open", "TestGroupOpen"),
		harness.ProofRun{ID: "moved", Started: true, Exit: 1, Report: proofGzip(t, proofJunit(`<testcase name="TestOther"></testcase>`))},
	)))
	if _, err := r.gate(); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"size_bound": {"blind", "Testsize_bound in ./proofs/size_bound failed: Failed want 1 over, got 0"},
		"group_open": {"open", "TestGroupOpen in ./acceptance passed"},
		"moved":      {"", "no test TestMoved in ./p"},
	}
	rows := r.verdicts("t1")
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v", rows)
	}
	for _, row := range rows {
		state, line := factoryd.GateEvidence(row.Criterion, row.Evidence)
		if w := want[row.Criterion]; state != w[0] || line != w[1] {
			t.Errorf("%q reads %q, %q; want %q, %q", row.Evidence, state, line, w[0], w[1])
		}
	}
	if state, line := factoryd.GateEvidence("pages_ok", "the help page names no panel"); state != "" || line != "the help page names no panel" {
		t.Errorf("a human's row reads %q, %q", state, line)
	}
}

// The model review of an integration card reads its plan's opened proofs: each with its path, and its original when the
// pull request's file at the path is not the original or there is none.
