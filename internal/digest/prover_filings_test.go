package digest_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestTheDigestShowsTheProversFilingsAndTheStore(t *testing.T) {
	g := proofPlanWorld(t, 120, proofProverPlan(), proofProofRow(1, "size_bound", factoryd.ProofStored), proofProofRow(2, "door", factoryd.ProofStored),
		proofProofRow(3, "reads_calm", factoryd.ProofStored), proofStoredKeyLog())
	g.event(40, kernel.EventProofsFiled, kernel.FactoryDecider, proofDetail(t, `{"prover": "t-prove", "filing": 1,
		"proofs": [{"criterion": "size_bound", "path": "proofs/size_bound/size_bound_test.go", "suite": "./proofs/size_bound", "name": "TestSizeBound"},
			{"criterion": "holdout-4"}],
		"refusals": ["file_proofs: no proof for reads_calm", "file_proofs: no proof for door"]}`))
	g.event(45, kernel.EventProofsFiled, kernel.FactoryDecider, proofDetail(t, `{"prover": "t-prove", "filing": 2,
		"proofs": [{"criterion": "size_bound", "path": "proofs/size_bound/size_bound_test.go", "suite": "./proofs/size_bound", "name": "TestSizeBound", "outcome": "failed"},
			{"criterion": "door", "path": "proofs/door/door_test.go", "suite": "./proofs/door", "name": "TestDoor", "outcome": "missing"},
			{"criterion": "reads_calm", "path": "proofs/reads_calm/reads_calm_test.go", "suite": "./proofs/reads_calm", "name": "TestReadsCalm", "outcome": "passed"},
			{"criterion": "holdout-4", "outcome": "failed"}],
		"refusals": []}`))
	g.event(60, kernel.EventProofsStored, kernel.FactoryDecider, proofDetail(t, `{"prover": "t-prove", "commit": "m0", "stored": ["size_bound", "door", "reads_calm", "holdout-4"],
		"flagged": [{"criterion": "door", "flag": "unrunnable"}]}`))

	d := g.digest()
	want := []factoryd.DigestStep{
		{Kind: "proofs", Actor: "prover", Outcome: "filing 1: 2 refused"},
		{Kind: "proofs", Actor: "prover", Outcome: "filing 2: 2 failed at main, 1 missing at main, 1 passed at main"},
		{Kind: "proofs", Actor: "factoryd", Outcome: "4 stored, 1 flagged unrunnable"},
	}
	if len(d.Steps) != 4 || d.Steps[0].Kind != "filed" {
		t.Fatalf("Steps = %+v, want filed and three proofs steps", d.Steps)
	}
	for i, w := range want {
		if s := d.Steps[i+1]; s.Kind != w.Kind || s.Actor != w.Actor || s.Outcome != w.Outcome {
			t.Fatalf("step %d = %+v, want %+v", i+2, s, w)
		}
	}
	render := d.Render()
	for _, w := range []string{"#1410 · plan #1410 size-doors · proofs 4 of 4 stored · budget", "   2 +0:40   proofs by prover       → filing 1: 2 refused\n",
		"   4 +1:00   proofs by factoryd     → 4 stored, 1 flagged unrunnable\n"} {
		if !strings.Contains(render, w) {
			t.Fatalf("Render =\n%s\nwant it to hold %q", render, w)
		}
	}
	// surfaces[n] is CardStep(n)
	surfaces := []string{render}
	for n := range len(d.Steps) {
		surfaces = append(surfaces, g.proofStep(n+1))
	}
	for n, wants := range map[int][]string{
		2: {"\nprover t-prove, filing 1\n", "\nsize_bound: TestSizeBound in ./proofs/size_bound at proofs/size_bound/size_bound_test.go\n",
			"\nholdout-4\n", "\nrefused: file_proofs: no proof for reads_calm\n", "\nrefused: file_proofs: no proof for door\n"},
		3: {"\nprover t-prove, filing 2\n", "\nreads_calm passed at main: TestReadsCalm in ./proofs/reads_calm at proofs/reads_calm/reads_calm_test.go\n",
			"\nholdout-4 failed at main\n"},
		4: {"\nprover t-prove at m0\n", "\nsize_bound stored\n", "\ndoor stored, flagged unrunnable\n", "\nholdout-4 stored\n"},
	} {
		for _, w := range wants {
			if !strings.Contains(surfaces[n], w) {
				t.Fatalf("CardStep(%d) =\n%s\nwant it to hold %q", n, surfaces[n], w)
			}
		}
	}
	if strings.Contains(surfaces[3], "refused:") || strings.Contains(surfaces[4], "{") {
		t.Fatalf("CardStep(3) =\n%s\nCardStep(4) =\n%s\nwant no refusal in a clean filing and no raw detail", surfaces[3], surfaces[4])
	}
	for _, surface := range surfaces {
		for _, hidden := range []string{"key_log", "Every key turn", "package "} {
			if strings.Contains(surface, hidden) {
				t.Fatalf("a digest surface holds %q:\n%s", hidden, surface)
			}
		}
	}
}
