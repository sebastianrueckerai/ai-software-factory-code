package proofs_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// scripted decodes the fake provider's canned answer name into v.
func scripted(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "fake-provider", "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// The fake provider's prover files the tests it writes through the real
// filing check, with the extra promise a human kept and without it, each
// proof's code as the sandbox's proxy reads it from its path.
func TestTheScriptedProverFilesWhatTheCheckAccepts(t *testing.T) {
	var criteria []plans.PlanCriterion
	scripted(t, "put_criterion", &criteria)
	var kept struct{ Holdouts []gateresults.PlanProof }
	scripted(t, "holdouts", &kept)
	for _, c := range []struct {
		files, filing string
		rows          []gateresults.PlanProof
	}{
		{"proof_files", "file_proofs", nil},
		{"proof_files_holdout", "file_proofs_holdout", []gateresults.PlanProof{{Idx: 1, Round: 1, Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed,
			ID: kept.Holdouts[0].ID, Claim: kept.Holdouts[0].Claim, Inputs: kept.Holdouts[0].Inputs, Expected: kept.Holdouts[0].Expected}}},
	} {
		var files []struct{ Path, Code string }
		scripted(t, c.files, &files)
		var filed struct{ Proofs []factoryd.FiledProof }
		scripted(t, c.filing, &filed)
		for i, p := range filed.Proofs {
			for _, f := range files {
				if f.Path == p.Path {
					filed.Proofs[i].Code = f.Code
				}
			}
		}
		r := newRig(t, false)
		r.seedPlan(plans.Plan{Summary: "s", Criteria: criteria}, "running", c.rows...)
		r.proverTask()
		got := r.file(filed.Proofs)
		if len(got.Findings) > 0 {
			t.Errorf("%s: refused %q", c.filing, got.Findings)
		}
	}
}
