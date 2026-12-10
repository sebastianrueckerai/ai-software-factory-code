package chain_test

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// The chain's head is the newest run any row of the repository records, 0
// with none.
func TestTheChainHeadIsTheNewestRunOfTheRepository(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	if head, err := s.ChainHead(ctx, codeRepo); err != nil || head != 0 {
		t.Fatalf("ChainHead of no rows = %d, %v; want 0", head, err)
	}
	must(t, s.RecordChainRun(ctx, codeRepo, 7, "a1", 61, 0, "success"))
	must(t, s.RecordChainHead(ctx, codeRepo, "a2", 64, 0, "pending"))
	must(t, s.RecordChainRun(ctx, codeRepo, 8, "a1", 62, 0, "success"))
	must(t, s.RecordChainRun(ctx, webRepo, 1, "w1", 90, 0, "success"))
	if head, err := s.ChainHead(ctx, codeRepo); err != nil || head != 64 {
		t.Fatalf("ChainHead = %d, %v; want 64", head, err)
	}
}

// The rows whose forge number is still unknown are listed by repository,
// ascending; setting a run's number fills every row of that run.
func TestTheRowsWithoutAForgeNumberAreListedAndSet(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	must(t, s.RecordChainRun(ctx, codeRepo, 7, "a1", 3356, 0, "success"))
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 3356, 0, "success"))
	must(t, s.RecordChainRun(ctx, codeRepo, 8, "a2", 3400, 0, "pending"))
	must(t, s.RecordChainRun(ctx, codeRepo, 9, "a0", 3300, 2200, "success"))
	must(t, s.RecordChainRun(ctx, webRepo, 1, "w1", 12, 0, "success"))
	must(t, s.RecordChainRun(ctx, webRepo, 2, "w0", 0, 0, "pending"))

	got, err := s.UnmappedChainRuns(ctx)
	want := map[string][]int64{codeRepo: {3356, 3356, 3400}, webRepo: {12}}
	if err != nil || !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("UnmappedChainRuns = %v, %v; want %v", got, err, want)
	}
	must(t, s.SetChainRunIndex(ctx, codeRepo, 3356, 2260))
	got, err = s.UnmappedChainRuns(ctx)
	want = map[string][]int64{codeRepo: {3400}, webRepo: {12}}
	if err != nil || !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("UnmappedChainRuns after the set = %v, %v; want %v", got, err, want)
	}
	for _, pr := range []int64{7, 0} {
		if r := readRow(t, s, codeRepo, pr); r.index != 2260 {
			t.Fatalf("row of pr %d has number %d; want 2260", pr, r.index)
		}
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

// Of the commits asked, those that are a card's merge commit map to its
// pull request, whatever the card's status; a card without a pull request
// and another repository's card do not.
func TestAMergeCommitMapsToItsCardsPullRequest(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	merged(t, s, "t-12", codeRepo, 12, 0)
	file(t, s, factoryd.Task{ID: "t-14", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "in-review", Repository: codeRepo, PRNumber: 14})
	file(t, s, factoryd.Task{ID: "t-none", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "queued", Repository: codeRepo})
	merged(t, s, "t-web", webRepo, 3, 0)
	for id, sha := range map[string]string{"t-12": "m12", "t-14": "m14", "t-none": "m0", "t-web": "mw"} {
		must(t, s.SetTaskMergeCommit(ctx, id, sha))
	}
	got, err := s.MergedCardCommits(ctx, codeRepo, []string{"m12", "m14", "m0", "mw", "other"})
	if want := map[string]int64{"m12": 12, "m14": 14}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("MergedCardCommits = %v, %v; want %v", got, err, want)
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
	file(t, s, factoryd.Task{ID: "t-open", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "in-review", Repository: codeRepo, PRNumber: 15})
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

// The issues a head carries are those of the cards whose pull request rides
// that commit, ascending and each once; the head row and a card without an
// issue add none.
func TestTheIssuesACommitCarriesAreItsCardsIssues(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	merged(t, s, "t-12", codeRepo, 12, 30)
	done := time.Now()
	file(t, s, factoryd.Task{ID: "t-14", Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "done", FinishedAt: &done, Repository: codeRepo, PRNumber: 14, IssueNumber: 21})
	merged(t, s, "t-13", codeRepo, 13, 21)
	merged(t, s, "t-15", codeRepo, 15, 0)
	merged(t, s, "t-16", codeRepo, 16, 40)
	merged(t, s, "t-web", webRepo, 12, 50)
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
