package proofs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A session with less time left than a run at main needs to start and report is told so, and
// the filing does not count.
func TestAFilingBeforeTheSessionsEndLeavesNoTimeForARunAtMain(t *testing.T) {
	r := newRig(t, false)
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	text := string(files[policy.FilePolicy])
	if !strings.Contains(text, "  agent_time: 20m") {
		t.Fatal("the test policy's agent time changed")
	}
	files[policy.FilePolicy] = []byte(strings.Replace(text, "  agent_time: 20m", "  agent_time: 1m", 1))
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory}}
	v, _, err := r.pg.RecordPolicy(context.Background(), "short", tree)
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.Policy = func() policy.Version { return v }
	r.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	r.build()
	r.worker = newWorkerEndpoint(t, r.runner)
	r.filingSeed()
	s := r.filingSession()
	defer s.end()
	var got factoryd.ProofsFiled
	await(t, "the live session", func() bool {
		var err error
		if got, err = r.runner.FileProofs(context.Background(), r.prover(), filingValid()); err != nil {
			t.Fatal(err)
		}
		return len(got.Findings) != 1 || got.Findings[0] != noSession
	})
	if len(got.Findings) != 1 || !strings.HasPrefix(got.Findings[0], "file_proofs: the session ends in ") ||
		!strings.HasSuffix(got.Findings[0], ", before a run at main could start and report: end the session") || got.Filing != 0 || got.Left != 3 {
		t.Fatalf("got %+v", got)
	}
	if n := len(r.worker.lists); n != 0 {
		t.Fatalf("%d lists posted, want none", n)
	}
}
