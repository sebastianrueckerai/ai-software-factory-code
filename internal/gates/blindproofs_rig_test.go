package gates_test

import (
	"cmp"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	g5sizeBoundCode = "package size_bound\n\nfunc TestSizeBound(t *testing.T) {}\n"
	g5sizeBoundMsg  = "Failed\n=== RUN   TestSizeBound\n    size_bound_test.go:12: want 3.75, got 3.5\n--- FAIL: TestSizeBound (0.00s)"
	g5sizeBoundText = "The criterion: A size over the bound is refused. Inputs: POST /api/sizes with 3.75 against a bound of 3.5. Expected: 400 and no row in the store."
	g5doorText      = "The criterion: A door opens for its key. Inputs: POST /doors/1/open with key 7. Expected: 200."
	g5keyLogText    = "The hold-out: Every key turn lands in the log. Inputs: three turns of key 7. Expected: three log rows."
	g5lateNoProof   = "Criterion no_proof has no stored proof: the policy has no prover class of session report, so no prover runs."
	g5lateJudged    = "Criterion judged has no stored proof: the policy has no prover class of session report, so no prover runs."
	g5openAdvice    = " It is open now. Commit the test below at %s and make it pass: fix the implementation, or the test where it is wrong, or raise the question on the card when the criterion cannot hold.\n"
)

// g5BlindPlan is a plan of four test criteria, an invariant and a judgement, whose claims the findings quote.
func g5BlindPlan() plans.Plan {
	return gateRigCriteria(
		plans.PlanCriterion{ID: "size_bound", Kind: plans.CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
			Expected: "400 and no row in the store"},
		plans.PlanCriterion{ID: "group_open", Kind: plans.CriterionTest, Claim: "A group opens at its hours", Inputs: "GET /groups/7 at 09:00", Expected: "200 and open true"},
		plans.PlanCriterion{ID: "door", Kind: plans.CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
		plans.PlanCriterion{ID: "no_proof", Kind: plans.CriterionTest, Claim: "c", Inputs: "i", Expected: "e"},
		plans.PlanCriterion{ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."},
		plans.PlanCriterion{ID: "judged", Kind: plans.CriterionJudgement, Claim: "j", Inputs: "i", Prompt: "p"},
	)
}

// g5BlindRows are the rows of g5BlindPlan: size_bound stored, group_open opened, door stored but flagged with its run at main,
// no row for no_proof; the hold-outs key_log and lock_log stored.
func g5BlindRows() []gateresults.PlanProof {
	return []gateresults.PlanProof{
		{Idx: 1, Origin: gateresults.ProofOriginCriterion, Criterion: "size_bound", ID: "size_bound", State: gateresults.ProofStored, Suite: "proofs/size_bound", Name: "TestSizeBound",
			Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5", Expected: "400 and no row in the store",
			Path: "proofs/size_bound/size_bound_test.go", Code: g5sizeBoundCode},
		{Idx: 2, Origin: gateresults.ProofOriginCriterion, Criterion: "group_open", ID: "group_open", State: gateresults.ProofOpened, Suite: "./acceptance", Name: "TestGroupOpen",
			Claim: "A group opens at its hours", Inputs: "GET /groups/7 at 09:00", Expected: "200 and open true",
			Path: "acceptance/group_open_test.go", Code: "package acceptance // group_open v1"},
		{Idx: 3, Origin: gateresults.ProofOriginCriterion, Criterion: "door", ID: "door", State: gateresults.ProofStored, Flag: factoryd.ProofFlagUnrunnable, Suite: "proofs/door", Name: "TestDoor",
			Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200",
			Path: "proofs/door/door_test.go", Code: "package door // flagged"},
		{Idx: 4, Origin: gateresults.ProofOriginHoldout, ID: "key_log", Claim: "Every key turn lands in the log", Inputs: "three turns of key 7", Expected: "three log rows",
			State: gateresults.ProofStored, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"},
		{Idx: 5, Origin: gateresults.ProofOriginHoldout, ID: "lock_log", Claim: "Each lock turn lands", Inputs: "one turn", Expected: "one row",
			State: gateresults.ProofStored, Suite: "proofs/lock_log", Name: "TestLockLog", Path: "proofs/lock_log/lock_log_test.go", Code: "package lock_log"},
	}
}

// g5ProofOpened are the proof_opened events of card id, oldest first, by their details.
func (g *gateRig) g5ProofOpened(id string) []map[string]any {
	g.t.Helper()
	events, err := g.pg.TaskEventsOfKind(g.t.Context(), id, kernel.EventProofOpened, 50)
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
