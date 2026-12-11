package gates_test

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// g5podEnv is the environment of the first container of pod name.
func (g *gateRig) g5podEnv(name string) map[string]string {
	g.t.Helper()
	env := map[string]string{}
	spec := g.cluster.podSpec(name)
	if spec == nil {
		g.t.Fatalf("pod %s has no spec", name)
	}
	for _, e := range spec["containers"].([]any)[0].(map[string]any)["env"].([]any) {
		m := e.(map[string]any)
		if v, ok := m["value"].(string); ok {
			env[m["name"].(string)] = v
		}
	}
	return env
}

// g5initEnv is the environment of init container name of pod pod.
func (g *gateRig) g5initEnv(pod, name string) map[string]string {
	g.t.Helper()
	env := map[string]string{}
	for _, c := range g.cluster.podSpec(pod)["initContainers"].([]any) {
		if c.(map[string]any)["name"] != name {
			continue
		}
		for _, e := range c.(map[string]any)["env"].([]any) {
			m := e.(map[string]any)
			if v, ok := m["value"].(string); ok {
				env[m["name"].(string)] = v
			}
		}
		return env
	}
	g.t.Fatalf("pod %s has no init container %s", pod, name)
	return nil
}

// g5commit moves the card's head to a commit that adds files.
func (g *gateRig) g5commit(files map[string]string) {
	g.t.Helper()
	g.head = g.fj.Commit(repoFull, "card", "more of the card's work", files)
}

// g5Plan6 is a plan of four test criteria, an invariant and a judgement.
func g5Plan6() factoryd.Plan {
	return gateRigCriteria(testCriterion("size_bound"), testCriterion("group_open"), testCriterion("door"), testCriterion("no_proof"),
		factoryd.PlanCriterion{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		factoryd.PlanCriterion{ID: "judged", Kind: factoryd.CriterionJudgement, Claim: "the page reads well"})
}

// g5Rows6 are the rows of g5Plan6: size_bound stored, group_open opened, door stored but flagged, no row for no_proof;
// the hold-out key_log stored, kept_out okayed with no test yet, never_red stored but flagged.
func g5Rows6() []factoryd.PlanProof {
	return []factoryd.PlanProof{
		{Idx: 1, Origin: factoryd.ProofOriginCriterion, Criterion: "size_bound", ID: "size_bound", Suite: "proofs/size_bound", Name: "TestSizeBound",
			Path: "proofs/size_bound/size_bound_test.go", Code: "package size_bound", State: factoryd.ProofStored},
		{Idx: 2, Origin: factoryd.ProofOriginCriterion, Criterion: "group_open", ID: "group_open", Suite: "./acceptance", Name: "TestGroupOpen",
			Path: "acceptance/group_open_test.go", Code: "package acceptance", State: factoryd.ProofOpened},
		{Idx: 3, Origin: factoryd.ProofOriginCriterion, Criterion: "door", ID: "door", Suite: "proofs/door", Name: "TestDoor",
			Path: "proofs/door/door_test.go", Code: "package door", State: factoryd.ProofStored, Flag: factoryd.ProofFlagUnrunnable},
		{Idx: 4, Origin: factoryd.ProofOriginHoldout, ID: "key_log", Suite: "proofs/key_log", Name: "TestKeyLog",
			Path: "proofs/key_log/key_log_test.go", Code: "package key_log", State: factoryd.ProofStored},
		{Idx: 5, Origin: factoryd.ProofOriginHoldout, ID: "kept_out", Claim: "a kept claim", State: factoryd.ProofOkayed},
		{Idx: 6, Origin: factoryd.ProofOriginHoldout, ID: "never_red", Claim: "A lock turn is never lost", Inputs: "one turn of key 9", Expected: "one log row",
			Suite: "proofs/never_red", Name: "TestNeverRed", Path: "proofs/never_red/never_red_test.go", Code: "package never_red",
			State: factoryd.ProofStored, Flag: factoryd.ProofFlagUnrunnable},
	}
}
