package factoryd

import (
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// testProverClassYAML is the infra tree's prover class. The shared test
// policy has none, so the other tests' sweeps open no prover and their
// bounds read the limits alone.
const testProverClassYAML = `  prover:
    session: report
    models: [small, big]
    session_model: big
    supervisor_model: big
    time: {agent_time: 190m, check_in: 0s}
    tools: {file_proofs: {}, manual: {}}
`

// proverPolicy is version 7 of the test policy with the prover class.
func proverPolicy() policy.Version {
	v := testPolicyVersion()
	v.Tree = testTree(strings.Replace(testPolicyYAML, "\nprices:", "\n"+testProverClassYAML+"prices:", 1))
	return v
}

// proverPlan is the prover tests' plan: two test criteria, a judgement
// and an invariant; a foundation, a feature and the integration card.
func proverPlan() Plan {
	return Plan{
		Spec:    &Spec{Outcome: "Sizes over the bound are refused, and every key turn is logged.", Glossary: []string{"bound: the largest size a request may name"}},
		Summary: "s",
		Criteria: []PlanCriterion{
			{ID: "size_bound", Kind: CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
				Expected: "400 and no row in the store"},
			{ID: "door", Kind: CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
			{ID: "reads_calm", Kind: CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page with three sizes",
				Prompt: "Does the page read calm? Answer met or unmet."},
			{ID: "all_green", Kind: CriterionInvariant, Suite: "./..."},
		},
		Cards: []PlanCard{
			{Key: "foundation", Role: RoleFoundation, Title: "t",
				Brief: "Lay out internal/server.New, the Store interface in internal/store and the user a handler reads from auth.User."},
			{Key: "sizes", Role: RoleFeature, Title: "t", Brief: "b"},
			{Key: "integration", Role: RoleIntegration, Title: "t", Brief: "b"},
		},
	}
}

// keyLog is the plan's okayed hold-out.
func keyLog() PlanProof {
	return PlanProof{Idx: 4, Round: 1, ID: "key_log", Origin: ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: ProofOkayed}
}
