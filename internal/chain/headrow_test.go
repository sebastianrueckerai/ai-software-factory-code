package chain_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
)

// The head row holds the commit's newest verdict: an older run never
// unseats it, and the verdict it already carries leaves its time alone.
func TestTheHeadRowHoldsTheNewestVerdictAndKeepsItsTime(t *testing.T) {
	ctx := context.Background()
	s := factorydtest.Store(t, "chain")
	if _, _, ok, err := s.ChainHeadRow(ctx, codeRepo); err != nil || ok {
		t.Fatalf("ChainHeadRow of no row = %v, %v; want none", ok, err)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 100, "pending"))
	first := readRow(t, s, codeRepo, 0)
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 0, "pending"))
	if r := readRow(t, s, codeRepo, 0); !r.updated.Equal(first.updated) || r.index != 100 {
		t.Fatalf("row after the same verdict %+v; want it untouched since %v at number 100", r, first.updated)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a0", 9, 90, "success"))
	if sha, status, ok, err := s.ChainHeadRow(ctx, codeRepo); err != nil || !ok || sha != "a1" || status != "pending" {
		t.Fatalf("ChainHeadRow after an older run = %q %q %v %v; want a1 pending", sha, status, ok, err)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 0, "failure"))
	if r := readRow(t, s, codeRepo, 0); r.status != "failure" || r.index != 100 || r.updated.Before(first.updated) {
		t.Fatalf("row after the run's verdict %+v; want failure, number 100 kept", r)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a2", 11, 101, "success"))
	if sha, status, ok, err := s.ChainHeadRow(ctx, codeRepo); err != nil || !ok || sha != "a2" || status != "success" {
		t.Fatalf("ChainHeadRow after a new commit = %q %q %v %v; want a2 success", sha, status, ok, err)
	}
	if _, _, ok, _ := s.ChainHeadRow(ctx, webRepo); ok {
		t.Fatal("another repository reads a head row")
	}
}
