package digest_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// proofOpen is the gate_criteria entry of the opened proof group_open: red, or green with its file changed.
func proofOpen(changed bool) map[string]any {
	p := map[string]any{"id": "group_open", "kind": factoryd.CriterionTest, "suite": "./acceptance", "name": "TestGroupOpen", "outcome": "failed", "met": false,
		"state": "open", "path": "acceptance/group_open_test.go", "line": "criterion group_open: TestGroupOpen in ./acceptance failed"}
	if changed {
		p["changed"], p["met"], p["outcome"], p["line"] = true, true, "passed", "criterion group_open: TestGroupOpen in ./acceptance passed"
	}
	return p
}

func TestTheDigestFlagsTheOpenedProofs(t *testing.T) {
	run := func(g *digestWorld, m int, commit string, changed bool) {
		g.line(m, "gate_criteria", map[string]any{"pr": 12, "commit": commit, "proofs": []map[string]any{proofOpen(changed)}})
	}
	for _, tc := range []struct {
		name string
		runs func(g *digestWorld)
		want []factoryd.DigestFlag
	}{
		{"red at two heads", func(g *digestWorld) {
			run(g, 30, "c1c1c1c1c1", false)
			run(g, 35, "c2c2c2c2c2", false)
		}, []factoryd.DigestFlag{proofFlag("opened_proof_red_twice", "group_open")}},
		{"red at one head", func(g *digestWorld) { run(g, 30, "c1c1c1c1c1", false) }, nil},
		{"red twice at one head", func(g *digestWorld) {
			run(g, 30, "c1c1c1c1c1", false)
			run(g, 35, "c1c1c1c1c1", false)
		}, nil},
		{"changed in the newest run", func(g *digestWorld) { run(g, 30, "c1c1c1c1c1", true) },
			[]factoryd.DigestFlag{proofFlag("opened_proof_changed", "group_open acceptance/group_open_test.go")}},
		{"changed only in an older run", func(g *digestWorld) {
			run(g, 30, "c1c1c1c1c1", true)
			run(g, 35, "c2c2c2c2c2", false)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, 40, nil)
			tc.runs(g)
			if got := g.digest().Flags; !slices.Equal(got, tc.want) {
				t.Fatalf("flags = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// At the approval a promise no row holds flags when a run of the factory can check it, such as group_open.
// A promise a human judges on the merge's own pages does not flag, nor one at another gate or on a non-integration card.
func TestTheDigestFlagsACriterionNoRowHolds(t *testing.T) {
	var rows []factoryd.CriterionVerdict
	for _, c := range proofPlan().Criteria {
		if c.ID == "pages_ok" || c.ID == "group_open" {
			continue
		}
		rows = append(rows, factoryd.CriterionVerdict{Criterion: c.ID, Verdict: "met", Kind: c.Kind})
	}
	for _, tc := range []struct {
		key, gate string
		want      []factoryd.DigestFlag
	}{
		{"integ", factoryd.GateApproval, []factoryd.DigestFlag{proofFlag("criterion_unproven", "group_open")}},
		{"integ", factoryd.GateReview, nil},
		{"sizes", factoryd.GateApproval, nil},
	} {
		t.Run(tc.key+" at "+tc.gate, func(t *testing.T) {
			g := proofKeyCard(t, 40, tc.key, func(c *kernel.Task) { c.Status, c.Gate = "in-review", tc.gate })
			if err := g.pg.PutCriteriaVerdicts(t.Context(), cardID, factoryd.CriteriaSourceGate, factoryd.FactoryDecider, rows); err != nil {
				t.Fatal(err)
			}
			if _, err := g.pg.PutPlanProofs(t.Context(), "plan1", 1, []factoryd.PlanProof{{Idx: 1, Origin: factoryd.ProofOriginCriterion, Criterion: "group_open", ID: "group_open",
				State: factoryd.ProofStored, Suite: "proofs/group_open", Name: "TestGroupOpen", Path: "proofs/group_open/group_open_test.go", Code: "package group_open"}}); err != nil {
				t.Fatal(err)
			}
			if got := g.digest().Flags; !slices.Equal(got, tc.want) {
				t.Fatalf("flags = %+v, want %+v", got, tc.want)
			}
		})
	}
}
