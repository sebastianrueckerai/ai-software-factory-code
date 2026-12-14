package chain_test

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A merged card is covered once the newest green run sits at or after the
// run that first carried it, by the forge number of that green run. A green
// row no pull request rides covers what was carried before it, and an older
// green never unseats a newer one.
func TestAGreenRunCoversTheCardsCarriedAtOrBeforeIt(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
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

// The issues a stalled head holds are those of every merged card no green
// covers, carried or not, ascending.
func TestTheHeldIssuesAreTheMergedCardsNoGreenCovers(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	merged(t, s, "t-green", codeRepo, 1, 11)
	merged(t, s, "t-red", codeRepo, 2, 12)
	merged(t, s, "t-pending", codeRepo, 3, 13)
	merged(t, s, "t-uncarried", codeRepo, 5, 15)
	merged(t, s, "t-noissue", codeRepo, 6, 0)
	file(t, s, kernel.Task{ID: "t-open", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "in-review", Repository: codeRepo, PRNumber: 7, IssueNumber: 17})
	merged(t, s, "t-web", webRepo, 2, 22)
	must(t, s.RecordChainRun(ctx, codeRepo, 1, "a1", 10, 0, "success"))
	must(t, s.RecordChainRun(ctx, codeRepo, 2, "b2", 11, 0, "failure"))
	must(t, s.RecordChainRun(ctx, codeRepo, 3, "c3", 12, 0, "pending"))
	must(t, s.RecordChainRun(ctx, codeRepo, 6, "c3", 12, 0, "pending"))

	got, err := s.ChainHeldIssues(ctx, codeRepo)
	if err != nil || !slices.Equal(got, []int64{12, 13, 15}) {
		t.Fatalf("ChainHeldIssues = %v, %v; want [12 13 15]", got, err)
	}
}

// The chain card of a source is the repository's newest card of it,
// whatever its status; another source or repository does not count.
func TestTheChainCardIsTheNewestOfItsSource(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	old := time.Now().Add(-time.Hour)
	for _, tk := range []kernel.Task{
		{ID: "t-old", Kind: "human", Status: "done", FinishedAt: &old, CreatedAt: old, Repository: codeRepo, Source: factoryd.SourceChainStall, IssueNumber: 5},
		{ID: "t-new", Kind: "human", Status: "waiting-human", Repository: codeRepo, Source: factoryd.SourceChainStall, IssueNumber: 6},
		{ID: "t-repair", Kind: "agent", Status: "queued", Repository: codeRepo, Source: factoryd.SourceChainRepair, IssueNumber: 7, BudgetEUR: 1, Track: "direct"},
		{ID: "t-web", Kind: "human", Status: "waiting-human", Repository: webRepo, Source: factoryd.SourceChainStall, IssueNumber: 8},
	} {
		file(t, s, tk)
	}
	for source, want := range map[string]string{factoryd.SourceChainStall: "t-new", factoryd.SourceChainRepair: "t-repair"} {
		if c, ok, err := s.ChainCard(ctx, codeRepo, source); err != nil || !ok || c.ID != want {
			t.Fatalf("ChainCard(%s) = %s %v %v; want %s", source, c.ID, ok, err, want)
		}
	}
	if c, ok, err := s.ChainCard(ctx, webRepo, factoryd.SourceChainRepair); err != nil || ok {
		t.Fatalf("ChainCard of a repository without a repair card = %s %v %v; want none", c.ID, ok, err)
	}
}
