package chain_test

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A pull request's row follows the newest run that carries it: an older
// run never takes it back, and a run the forge reports no number for keeps
// the number the row already has.
func TestACarryRowFollowsTheNewestRunAndKeepsItsForgeNumber(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	must(t, s.RecordChainRun(ctx, codeRepo, 7, "a1", 3356, 2260, "failure"))
	must(t, s.RecordChainRun(ctx, codeRepo, 7, "a0", 3300, 2200, "success"))
	if r := readRow(t, s, codeRepo, 7); r.sha != "a1" || r.run != 3356 || r.index != 2260 || r.status != "failure" {
		t.Fatalf("row after an older run %+v; want a1, run 3356 number 2260, failure", r)
	}
	must(t, s.RecordChainRun(ctx, codeRepo, 7, "a2", 3400, 0, "pending"))
	if r := readRow(t, s, codeRepo, 7); r.sha != "a2" || r.run != 3400 || r.index != 2260 || r.status != "pending" {
		t.Fatalf("row after a newer run without a number %+v; want a2, run 3400, number 2260 kept, pending", r)
	}
	must(t, s.RecordChainRun(ctx, codeRepo, 7, "a3", 3401, 2301, "success"))
	if r := readRow(t, s, codeRepo, 7); r.run != 3401 || r.index != 2301 {
		t.Fatalf("row after a newer run with a number %+v; want run 3401 number 2301", r)
	}
	if r := readRow(t, s, webRepo, 7); !r.missing {
		t.Fatalf("another repository's pull request 7 has a row: %+v", r)
	}
}

// The commits the refresh reads again are those with a pull request's row
// not yet green; the head row and other repositories do not count.
func TestTheUnsettledCommitsAreThoseWithACarryRowNotYetGreen(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	must(t, s.RecordChainRun(ctx, codeRepo, 1, "a1", 1, 0, "success"))
	must(t, s.RecordChainRun(ctx, codeRepo, 2, "b2", 2, 0, "failure"))
	must(t, s.RecordChainRun(ctx, codeRepo, 3, "c3", 3, 0, "pending"))
	must(t, s.RecordChainRun(ctx, codeRepo, 4, "c3", 3, 0, "pending"))
	must(t, s.RecordChainHead(ctx, codeRepo, "d4", 4, 0, "pending"))
	must(t, s.RecordChainRun(ctx, webRepo, 1, "e5", 5, 0, "failure"))
	must(t, s.RecordChainRun(ctx, codeRepo, 5, "f6", 6, 0, "failure"))

	got, err := s.UnsettledChainCommits(ctx, codeRepo, []string{"a1", "b2", "c3", "d4", "e5"})
	if want := map[string]bool{"b2": true, "c3": true}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("UnsettledChainCommits = %v, %v; want %v", got, err, want)
	}
}

// A run's status moves the rows of the pull requests it carries, never the
// head row nor another commit's rows; a row already at the status keeps its
// time.
func TestARefreshMovesOnlyTheCommitsPullRequestRows(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	must(t, s.RecordChainRun(ctx, codeRepo, 1, "a1", 10, 0, "pending"))
	must(t, s.RecordChainRun(ctx, codeRepo, 2, "a1", 10, 0, "failure"))
	must(t, s.RecordChainRun(ctx, codeRepo, 3, "b2", 11, 0, "pending"))
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 0, "pending"))
	before := readRow(t, s, codeRepo, 2)

	must(t, s.RefreshChainStatus(ctx, codeRepo, "a1", "failure"))
	if r := readRow(t, s, codeRepo, 1); r.status != "failure" {
		t.Fatalf("pr 1 is %q; want failure", r.status)
	}
	if r := readRow(t, s, codeRepo, 2); r.status != "failure" || !r.updated.Equal(before.updated) {
		t.Fatalf("pr 2 already failed is %q at %v; want it untouched at %v", r.status, r.updated, before.updated)
	}
	if r := readRow(t, s, codeRepo, 3); r.status != "pending" {
		t.Fatalf("another commit's pr 3 is %q; want pending", r.status)
	}
	if r := readRow(t, s, codeRepo, 0); r.status != "pending" {
		t.Fatalf("the head row is %q; want pending", r.status)
	}
}

// The issues a head carries are those of the cards whose pull request rides
// that commit, ascending and each once; the head row and a card without an
// issue add none.
func TestTheIssuesACommitCarriesAreItsCardsIssues(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	merged(t, s, "t-12", codeRepo, 12, 30)
	done := time.Now()
	file(t, s, kernel.Task{ID: "t-14", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "done", FinishedAt: &done, Repository: codeRepo, PRNumber: 14, IssueNumber: 21})
	merged(t, s, "t-13", codeRepo, 13, 21)
	merged(t, s, "t-15", codeRepo, 15, 0)
	merged(t, s, "t-16", codeRepo, 16, 40)
	merged(t, s, "t-web", webRepo, 12, 50)
	merged(t, s, "t-nopr", codeRepo, 0, 60)
	for _, pr := range []int64{12, 13, 14, 15} {
		must(t, s.RecordChainRun(ctx, codeRepo, pr, "c1", 9, 0, "failure"))
	}
	must(t, s.RecordChainRun(ctx, codeRepo, 16, "c0", 8, 0, "success"))
	must(t, s.RecordChainRun(ctx, webRepo, 12, "c1", 9, 0, "failure"))
	must(t, s.RecordChainHead(ctx, codeRepo, "c1", 9, 0, "failure"))

	got, err := s.ChainCarriedIssues(ctx, codeRepo, "c1")
	if err != nil || !slices.Equal(got, []int64{21, 30}) {
		t.Fatalf("ChainCarriedIssues = %v, %v; want [21 30]", got, err)
	}
	if got, err := s.ChainCarriedIssues(ctx, codeRepo, "none"); err != nil || len(got) != 0 {
		t.Fatalf("ChainCarriedIssues of an unknown commit = %v, %v; want none", got, err)
	}
}

// The merged cards without a carry row are listed by id, their merge
// commit recorded or not; a card the chain carries, one not merged, one
// without a pull request and another repository's are not.
func TestTheMergedCardsWithoutACarryRowAreListed(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	merged(t, s, "t-b", codeRepo, 12, 0)
	merged(t, s, "t-a", codeRepo, 13, 0)
	must(t, s.SetTaskMergeCommit(ctx, "t-a", "m13"))
	merged(t, s, "t-carried", codeRepo, 14, 0)
	must(t, s.RecordChainRun(ctx, codeRepo, 14, "c", 5, 0, "pending"))
	file(t, s, kernel.Task{ID: "t-open", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "in-review", Repository: codeRepo, PRNumber: 15})
	merged(t, s, "t-nopr", codeRepo, 0, 0)
	merged(t, s, "t-web", webRepo, 12, 0)

	got, err := s.UncarriedMerged(ctx, codeRepo)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, tk := range got {
		ids = append(ids, tk.ID)
	}
	if !slices.Equal(ids, []string{"t-a", "t-b"}) {
		t.Fatalf("UncarriedMerged = %v; want [t-a t-b]", ids)
	}
	if got[0].PRNumber != 13 || got[0].MergeCommit != "m13" {
		t.Fatalf("t-a read %+v; want pull request 13 and merge commit m13", got[0])
	}
}
