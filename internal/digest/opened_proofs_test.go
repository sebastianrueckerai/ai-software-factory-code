package digest_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
