package chain_test

import (
	"context"
	"maps"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A merged card is covered once the newest green run sits at or after the
// run that first carried it, by the forge number of that green run. A green
// row no pull request rides covers what was carried before it, and an older
// green never unseats a newer one.
func TestAGreenRunCoversTheCardsCarriedAtOrBeforeIt(t *testing.T) {
	ctx := context.Background()
	s := factorydtest.Store(t, "chain")
	merged(t, s, "t-12", codeRepo, 12, 0)
	merged(t, s, "t-13", codeRepo, 13, 0)
	merged(t, s, "t-uncarried", codeRepo, 14, 0)
	file(t, s, kernel.Task{ID: "t-open", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "in-review", Repository: codeRepo, PRNumber: 15})
	must(t, s.RecordChainRun(ctx, codeRepo, 12, "c2", 61, 56, "failure"))
	must(t, s.RecordChainRun(ctx, codeRepo, 13, "e4", 63, 58, "pending"))
	must(t, s.RecordChainRun(ctx, codeRepo, 15, "c2", 61, 56, "failure"))
	must(t, s.RecordChainHead(ctx, codeRepo, "e4", 63, 58, "pending"))
	state := func() (int64, map[string]int64) {
		t.Helper()
		green, err := s.ChainGreen(ctx, codeRepo)
		if err != nil {
			t.Fatal(err)
		}
		covered, err := s.ChainCovered(ctx, codeRepo)
		if err != nil {
			t.Fatal(err)
		}
		return green, covered
	}
	if green, covered := state(); green != 0 || len(covered) != 0 {
		t.Fatalf("green %d, covered %v before any green; want none", green, covered)
	}

	must(t, s.RecordChainGreen(ctx, codeRepo, "d3", 62, 57))
	if green, covered := state(); green != 62 || !maps.Equal(covered, map[string]int64{"t-12": 57}) {
		t.Fatalf("green %d, covered %v; want run 62 covering t-12 at number 57", green, covered)
	}
	must(t, s.RecordChainGreen(ctx, codeRepo, "b1", 60, 55))
	if r := readRow(t, s, codeRepo, -1); r.run != 62 || r.sha != "d3" || r.status != "success" {
		t.Fatalf("green row after an older green %+v; want run 62 of d3", r)
	}

	must(t, s.RecordChainHead(ctx, codeRepo, "e4", 63, 58, "success"))
	if green, covered := state(); green != 63 || !maps.Equal(covered, map[string]int64{"t-12": 58, "t-13": 58}) {
		t.Fatalf("green %d, covered %v; want run 63 covering t-12 and t-13 at number 58", green, covered)
	}
	if green, err := s.ChainGreen(ctx, webRepo); err != nil || green != 0 {
		t.Fatalf("another repository's green = %d, %v; want 0", green, err)
	}
}
