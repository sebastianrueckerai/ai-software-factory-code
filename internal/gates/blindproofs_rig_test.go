package gates_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	g5sizeBoundCode = "package size_bound\n\nfunc TestSizeBound(t *testing.T) {}\n"
	g5sizeBoundMsg  = "Failed\n=== RUN   TestSizeBound\n    size_bound_test.go:12: want 3.75, got 3.5\n--- FAIL: TestSizeBound (0.00s)"
	g5sizeBoundText = "The criterion: A size over the bound is refused. Inputs: POST /api/sizes with 3.75 against a bound of 3.5. Expected: 400 and no row in the store."
	g5doorText      = "The criterion: A door opens for its key. Inputs: POST /doors/1/open with key 7. Expected: 200."
	g5keyLogText    = "The hold-out: Every key turn lands in the log. Inputs: three turns of key 7. Expected: three log rows."
	g5lateNoProof   = "Criterion no_proof has no stored proof: the prover filed before a later revision added it."
	g5lateJudged    = "Criterion judged has no stored proof: the prover filed before a later revision added it."
	g5openAdvice    = " It is open now. Commit the test below at %s and make it pass: fix the implementation, or the test where it is wrong, or raise the question on the card when the criterion cannot hold.\n"
)

// g5sizeBoundFail is the red JUnit report of TestSizeBound, whose message reads g5sizeBoundMsg.
func g5sizeBoundFail() string {
	return proofJunit(`<testcase name="TestSizeBound"><failure message="Failed">=== RUN   TestSizeBound&#xA;    size_bound_test.go:12: want 3.75, got 3.5&#xA;--- FAIL: TestSizeBound (0.00s)</failure></testcase>`)
}

// g5BlindPlan is a plan of four test criteria, an invariant and a judgement, whose claims the findings quote.
func g5BlindPlan() factoryd.Plan {
	return gateRigCriteria(
		factoryd.PlanCriterion{ID: "size_bound", Kind: factoryd.CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
			Expected: "400 and no row in the store"},
		factoryd.PlanCriterion{ID: "group_open", Kind: factoryd.CriterionTest, Claim: "A group opens at its hours", Inputs: "GET /groups/7 at 09:00", Expected: "200 and open true"},
		factoryd.PlanCriterion{ID: "door", Kind: factoryd.CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
		factoryd.PlanCriterion{ID: "no_proof", Kind: factoryd.CriterionTest, Claim: "c", Inputs: "i", Expected: "e"},
		factoryd.PlanCriterion{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		factoryd.PlanCriterion{ID: "judged", Kind: factoryd.CriterionJudgement, Claim: "j", Inputs: "i", Prompt: "p"},
	)
}

// g5BlindRows are the rows of g5BlindPlan: size_bound stored, group_open opened, door stored but flagged with its run at main,
// no row for no_proof; the hold-outs key_log and lock_log stored.
func g5BlindRows() []factoryd.PlanProof {
	return []factoryd.PlanProof{
		{Idx: 1, Origin: factoryd.ProofOriginCriterion, Criterion: "size_bound", ID: "size_bound", State: factoryd.ProofStored, Suite: "proofs/size_bound", Name: "TestSizeBound",
			Path: "proofs/size_bound/size_bound_test.go", Code: g5sizeBoundCode},
		{Idx: 2, Origin: factoryd.ProofOriginCriterion, Criterion: "group_open", ID: "group_open", State: factoryd.ProofOpened, Suite: "./acceptance", Name: "TestGroupOpen",
			Path: "acceptance/group_open_test.go", Code: "package acceptance // group_open v1"},
		{Idx: 3, Origin: factoryd.ProofOriginCriterion, Criterion: "door", ID: "door", State: factoryd.ProofStored, Flag: factoryd.ProofFlagUnrunnable, Suite: "proofs/door", Name: "TestDoor",
			Path: "proofs/door/door_test.go", Code: "package door // flagged"},
		{Idx: 4, Origin: factoryd.ProofOriginHoldout, ID: "key_log", Claim: "Every key turn lands in the log", Inputs: "three turns of key 7", Expected: "three log rows",
			State: factoryd.ProofStored, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"},
		{Idx: 5, Origin: factoryd.ProofOriginHoldout, ID: "lock_log", Claim: "Each lock turn lands", Inputs: "one turn", Expected: "one row",
			State: factoryd.ProofStored, Suite: "proofs/lock_log", Name: "TestLockLog", Path: "proofs/lock_log/lock_log_test.go", Code: "package lock_log"},
	}
}

// g5Finding is the builder's finding for an opened proof of label: why it opened, where to commit its test, its claim text, its code and its output.
func g5Finding(label, why, path, text, name, suite, code, output string) string {
	s := label + ": " + why + "." + fmt.Sprintf(g5openAdvice, path) + text + "\n" + name + " in " + suite + ":\n```\n" + strings.TrimRight(code, "\n") + "\n```"
	if output != "" {
		s += "\nIts output:\n```\n" + strings.TrimRight(output, "\n") + "\n```"
	}
	return s
}

// g5ProofOpened are the proof_opened events of card id, oldest first, by their details.
func (g *gateRig) g5ProofOpened(id string) []map[string]any {
	g.t.Helper()
	events, err := g.pg.TaskEventsOfKind(g.t.Context(), id, factoryd.EventProofOpened, 50)
	if err != nil {
		g.t.Fatal(err)
	}
	slices.SortFunc(events, func(a, b kernel.Event) int { return cmp.Compare(a.ID, b.ID) })
	var out []map[string]any
	for _, e := range events {
		out = append(out, e.Detail)
	}
	return out
}

func (g *gateRig) g5proofRows() []factoryd.PlanProof {
	g.t.Helper()
	rows, err := g.pg.PlanProofs(g.t.Context(), gateRigPlan)
	if err != nil {
		g.t.Fatal(err)
	}
	return rows
}
