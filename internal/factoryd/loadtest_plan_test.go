package factoryd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// TestCannedPlanPassesItsDoors runs the fake provider's canned plan parts
// through the doors storePlan runs a first filing through: each part at its
// step's door, the assembled plan under the spec process's shape, the bounds
// and the cards' briefs, and the canned proofs through the file_proofs door
// of that plan's criteria. The fake provider takes a plan's name from the
// namer's first fact, so that line is pinned here too.
func TestCannedPlanPassesItsDoors(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "fake-provider", "testdata")
	shape := policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}
	path := []string{stepPlanSpec, stepPlanCriteria, stepPlanCards}
	parts := map[string]json.RawMessage{}
	for _, step := range path {
		part, err := os.ReadFile(filepath.Join(dir, plannerTools[step]+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if found := new(Runner).partDoor(step, part, shape, replanState{}); len(found) > 0 {
			t.Fatalf("%s: %s", step, strings.Join(found, "; "))
		}
		parts[step] = part
	}
	p, err := assemblePlan(path, nil, parts)
	if err != nil {
		t.Fatal(err)
	}
	p.Round = filingRound(ReplanStep{}, nil)
	for i := range p.Cards {
		p.Cards[i].Round = p.Round
	}
	p, found := judgePlan(p, shape, policy.Limits{}, nil)
	found = append(found, PromiseBounds(p.Criteria)...)
	found = append(found, questionBounds(p.Questions)...)
	found = append(found, replanFindings(replanState{}, p)...)
	if len(found) > 0 {
		t.Fatalf("the plan: %s", strings.Join(found, "; "))
	}
	if refused, err := planBriefs(p.Cards, briefRefs{}, 1); err != nil || len(refused) > 0 {
		t.Fatalf("the briefs: %v %v", refused, err)
	}
	for _, c := range p.Cards {
		if c.Unchecked {
			t.Fatalf("card %s: its brief is stamped unchecked", c.Key)
		}
	}
	if facts := nameFacts("Load test plan 3", "outcome", "summary", nil); !strings.HasPrefix(facts, "Issue title: Load test plan 3\n") {
		t.Fatalf("the namer's facts no longer open with the issue title: %q", facts)
	}
	proofs := canned[[]FiledProof](t, dir, "file_proofs")
	due := proofsDue(p, nil)
	if found := checkProofs(due, proofs); len(found) > 0 {
		t.Fatalf("file_proofs: %s", found[0].text)
	}
	other := slices.Clone(proofs)
	other[0].Artifact = "verdict.txt"
	if found := checkProofs(due, other); len(found) != 1 || !strings.Contains(found[0].text, "load_file_lines or load_file_lines.<ext>") {
		t.Fatalf("an artifact not named after its criterion: %v", found)
	}
}

// canned is the fake provider's canned answer name.json, decoded into T
// with a field T lacks refused.
func canned[T any](t *testing.T, dir, name string) T {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var v T
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}
