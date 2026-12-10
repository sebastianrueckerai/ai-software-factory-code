package forge_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var sfr = factoryd.Repo{Owner: "sf", Name: "r"}

// A pull request opens from a branch of the repository itself, reads back
// with its numbers, branches and body, and lists as open.
func TestPullRequestOpensAndReadsBack(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	head := f.Commit("sf/r", "factory/t1", "work", map[string]string{"b.txt": "b\n"})

	pr, err := c.CreatePullRequest(ctx, "sf", "r", "factory/t1", "main", "Add b", "Closes #3")
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.PullRequestRef{Number: 1, Title: "Add b", URL: "https://git.example/sf/r/pulls/1", Head: "factory/t1", HeadRepo: "sf/r",
		HeadSHA: head, State: "open", Base: "main", Mergeable: true, MergeBase: f.Branch("sf/r", "main"), Body: "Closes #3"}
	if pr.Number != 1 || pr.Title != want.Title || pr.Head != want.Head || pr.HeadRepo != want.HeadRepo || pr.HeadSHA != head ||
		pr.State != "open" || pr.Base != "main" || pr.Body != "Closes #3" {
		t.Fatalf("created %+v, want %+v", pr, want)
	}
	if !strings.HasSuffix(pr.URL, "/sf/r/pulls/1") {
		t.Fatalf("URL %q", pr.URL)
	}

	got, err := c.PullRequestState(ctx, "sf", "r", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Number != 1 || got.HeadSHA != head || got.State != "open" || got.Merged || !got.Mergeable || got.MergeBase != want.MergeBase || got.Body != "Closes #3" {
		t.Fatalf("state %+v, want %+v", got, want)
	}
	if !got.MergedAt.IsZero() || got.MergedBy != "" || got.MergeCommit != "" {
		t.Fatalf("an open pull request carries merge facts: %+v", got)
	}

	open, err := c.OpenPullRequests(ctx, "sf", "r")
	if err != nil || len(open) != 1 || open[0].Number != 1 || open[0].Head != "factory/t1" {
		t.Fatalf("open = %+v, %v", open, err)
	}
}

// A pull request from a branch that does not exist is not found, and no
// pull request exists after.
func TestPullRequestOfAMissingBranchIsRefused(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	_, err := c.CreatePullRequest(ctx, "sf", "r", "factory/none", "main", "T", "")
	if !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("err = %v, want not found", err)
	}
	if open, _ := c.OpenPullRequests(ctx, "sf", "r"); len(open) != 0 {
		t.Fatalf("open = %+v", open)
	}
}

// A response without a pull number is an error, not an empty reference.
func TestPullRequestAnswerWithoutANumberIsAnError(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	f.Handle("POST /api/v1/repos/sf/r/pulls", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"html_url":"u"}`))
	})
	if _, err := c.CreatePullRequest(context.Background(), "sf", "r", "h", "main", "T", ""); err == nil || !strings.Contains(err.Error(), "no pull number") {
		t.Fatalf("err = %v, want the missing number named", err)
	}
	f.Handle("GET /api/v1/repos/sf/r/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"number":`))
	})
	if _, err := c.PullRequestState(context.Background(), "sf", "r", 7); err == nil || !strings.Contains(err.Error(), "pull request sf/r #7") {
		t.Fatalf("err = %v, want the unreadable answer named", err)
	}
}

// The branch is found by its head repository: a pull request from a
// stranger's fork of the same branch name is not the factory's.
func TestFindOpenPullRequestForBranchMatchesTheHeadRepository(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	if err := c.EnsureFork(ctx, sfr); err != nil {
		t.Fatal(err)
	}
	fork := c.Fork(sfr)
	f.Commit(fork.String(), "factory/t1", "fork work", map[string]string{"f.txt": "f\n"})
	f.Commit("sf/r", "factory/other", "other", map[string]string{"o.txt": "o\n"})
	f.Commit("sf/r", "factory/t1", "same name, own repo", map[string]string{"s.txt": "s\n"})
	f.AddPull("sf/r", "", "factory/other", "main", f.BotUser, "other")
	own := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "own")
	forked := f.AddPull("sf/r", fork.String(), "factory/t1", "main", f.BotUser, "forked")

	got, err := c.FindOpenPullRequestForBranch(ctx, "sf", "r", fork, "factory/t1")
	if err != nil || got == nil || got.Number != forked.Number || got.HeadRepo != fork.String() || got.HeadSHA != f.Branch(fork.String(), "factory/t1") {
		t.Fatalf("fork match = %+v, %v; want #%d", got, err, forked.Number)
	}
	got, err = c.FindOpenPullRequestForBranch(ctx, "sf", "r", sfr, "factory/t1")
	if err != nil || got == nil || got.Number != own.Number {
		t.Fatalf("own match = %+v, %v; want #%d", got, err, own.Number)
	}
	got, err = c.FindOpenPullRequestForBranch(ctx, "sf", "r", fork, "factory/other")
	if err != nil || got != nil {
		t.Fatalf("no match = %+v, %v; want nil, nil", got, err)
	}
}

// The open list is read to its last page.
func TestOpenPullRequestsReadEveryPage(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	f.MaxItems, f.DefaultItems = 2, 2
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	for _, b := range []string{"b1", "b2", "b3", "b4", "b5"} {
		f.Commit("sf/r", b, b, map[string]string{b + ".txt": b + "\n"})
		f.AddPull("sf/r", "", b, "main", f.BotUser, b)
	}
	open, err := c.OpenPullRequests(ctx, "sf", "r")
	if err != nil || len(open) != 5 {
		t.Fatalf("open = %d, %v; want 5", len(open), err)
	}
	seen := map[int64]bool{}
	for _, p := range open {
		seen[p.Number] = true
	}
	if len(seen) != 5 {
		t.Fatalf("numbers repeat: %+v", open)
	}
}

// A closed pull request is found by its head whatever its state, a missing
// one is nil without an error, and the last closed one of a poster wins.
func TestFindClosedAndMergedPullRequests(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	f.Commit("sf/r", "factory/t1", "w1", map[string]string{"b.txt": "b\n"})
	first := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "first")

	if err := c.ClosePullRequest(ctx, "sf", "r", first.Number); err != nil {
		t.Fatal(err)
	}
	got, err := c.FindPullRequestByHead(ctx, "sf", "r", "main", sfr, "factory/t1")
	if err != nil || got == nil || got.Number != first.Number || got.State != "closed" || got.Merged {
		t.Fatalf("by head = %+v, %v; want #%d closed, not merged", got, err, first.Number)
	}
	got, err = c.FindPullRequestByHead(ctx, "sf", "r", "main", sfr, "factory/none")
	if err != nil || got != nil {
		t.Fatalf("by missing head = %+v, %v; want nil, nil", got, err)
	}
	got, err = c.FindPullRequestByHead(ctx, "sf", "r", "other-base", sfr, "factory/t1")
	if err != nil || got != nil {
		t.Fatalf("by head on another base = %+v, %v; want nil, nil", got, err)
	}

	// a second pull request from the same branch, closed later, is the last closed
	if err := c.ReopenPullRequest(ctx, "sf", "r", first.Number); err != nil {
		t.Fatal(err)
	}
	if err := c.ClosePullRequest(ctx, "sf", "r", first.Number); err != nil {
		t.Fatal(err)
	}
	f.Commit("sf/r", "factory/t2", "w2", map[string]string{"c.txt": "c\n"})
	second := f.AddPull("sf/r", "", "factory/t2", "main", f.BotUser, "second")
	if err := c.ClosePullRequest(ctx, "sf", "r", second.Number); err != nil {
		t.Fatal(err)
	}
	last, err := c.LastClosedPullRequestFrom(ctx, "sf", "r", f.BotUser, sfr, "factory/t1")
	if err != nil || last == nil || last.Number != first.Number || last.State != "closed" {
		t.Fatalf("last closed from t1 = %+v, %v; want #%d", last, err, first.Number)
	}
	last, err = c.LastClosedPullRequestFrom(ctx, "sf", "r", f.BotUser, sfr, "factory/t2")
	if err != nil || last == nil || last.Number != second.Number {
		t.Fatalf("last closed from t2 = %+v, %v; want #%d", last, err, second.Number)
	}
	if last, err = c.LastClosedPullRequestFrom(ctx, "sf", "r", f.BotUser, sfr, "factory/none"); err != nil || last != nil {
		t.Fatalf("last closed from none = %+v, %v", last, err)
	}
	if last, err = c.LastClosedPullRequestFrom(ctx, "sf", "r", "stranger", sfr, "factory/t2"); err != nil || last != nil {
		t.Fatalf("last closed of another poster = %+v, %v", last, err)
	}
}

// Closing, reopening and editing the body each change the pull request
// and nothing else.
func TestClosePullRequestReopenAndEditTheBody(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	f.Commit("sf/r", "factory/t1", "w", map[string]string{"b.txt": "b\n"})
	pr := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "Title")

	if err := c.ClosePullRequest(ctx, "sf", "r", pr.Number); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.PullRequestState(ctx, "sf", "r", pr.Number); s.State != "closed" || s.Merged {
		t.Fatalf("after close %+v", s)
	}
	if open, _ := c.OpenPullRequests(ctx, "sf", "r"); len(open) != 0 {
		t.Fatalf("a closed pull request is listed open: %+v", open)
	}
	if err := c.ReopenPullRequest(ctx, "sf", "r", pr.Number); err != nil {
		t.Fatal(err)
	}
	if err := c.EditPullRequestBody(ctx, "sf", "r", pr.Number, "new body"); err != nil {
		t.Fatal(err)
	}
	s, err := c.PullRequestState(ctx, "sf", "r", pr.Number)
	if err != nil || s.State != "open" || s.Body != "new body" || s.Title != "Title" {
		t.Fatalf("after reopen and edit %+v, %v", s, err)
	}
	if err := c.ClosePullRequest(ctx, "sf", "r", 99); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("close of a missing pull request: %v", err)
	}
	if err := c.ReopenPullRequest(ctx, "sf", "r", 99); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("reopen of a missing pull request: %v", err)
	}
	if err := c.EditPullRequestBody(ctx, "sf", "r", 99, "x"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("edit of a missing pull request: %v", err)
	}
	if _, err := c.PullRequestState(ctx, "sf", "r", 99); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("state of a missing pull request: %v", err)
	}
}

// A pull request whose head sits on the bot's fork reads its head
// repository, and merges report who merged it, when, and the commit.
func TestPullRequestFromAForkAndItsMergeFacts(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	if err := c.EnsureFork(ctx, sfr); err != nil {
		t.Fatal(err)
	}
	fork := c.Fork(sfr)
	f.Commit(fork.String(), "factory/t1", "w", map[string]string{"b.txt": "b\n"})
	pr, err := c.CreatePullRequest(ctx, "sf", "r", fork.Owner+":factory/t1", "main", "From the fork", "")
	if err != nil {
		t.Fatal(err)
	}
	if pr.HeadRepo != fork.String() || pr.Head != "factory/t1" {
		t.Fatalf("created %+v, want head repo %s", pr, fork)
	}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", pr.Number, pr.HeadSHA, factoryd.Attribution{Role: "merge"}, "merge it"); err != nil {
		t.Fatal(err)
	}
	s, err := c.PullRequestState(ctx, "sf", "r", pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	if s.State != "closed" || !s.Merged || s.MergedBy != f.BotUser || s.MergeCommit != f.Branch("sf/r", "main") || s.MergedAt.IsZero() || s.HeadRepo != fork.String() {
		t.Fatalf("merged state %+v; main is %s", s, f.Branch("sf/r", "main"))
	}
}

// The commits of a pull request carry their message and the author's
// login, or the commit's own name when the forge knows no account.
func TestPullCommitsNameTheirAuthors(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	one := f.Commit("sf/r", "factory/t1", "first\n\nbody", map[string]string{"b.txt": "b\n"})
	two := f.Commit("sf/r", "factory/t1", "second", map[string]string{"c.txt": "c\n"})
	pr := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "T")

	commits, err := c.PullCommits(ctx, "sf", "r", pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	var shas, msgs []string
	for _, k := range commits {
		shas = append(shas, k.SHA)
		msgs = append(msgs, k.Commit.Message)
	}
	slices.Sort(shas)
	if want := []string{one, two}; !slices.Equal(shas, sortedCopy(want)) {
		t.Fatalf("commits %v, want %v", shas, want)
	}
	if !slices.ContainsFunc(msgs, func(m string) bool { return strings.HasPrefix(m, "first") }) {
		t.Fatalf("messages %q lack the first", msgs)
	}

	for _, k := range commits {
		if k.Author() != "forgetest" {
			t.Fatalf("author of %s = %q, want the commit's own name forgetest", k.SHA, k.Author())
		}
	}

	f.Handle("GET /api/v1/repos/sf/r/pulls/9/commits", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") != "1" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`[{"sha":"c1","commit":{"message":"m","author":{"name":"Ada"}},"author":{"login":"ada"}},{"sha":"c2","commit":{"message":"m","author":{"name":"Bob"}},"author":null}]`))
	})
	commits, err = c.PullCommits(ctx, "sf", "r", 9)
	if err != nil || len(commits) != 2 || commits[0].Author() != "ada" || commits[1].Author() != "Bob" {
		t.Fatalf("commits %+v, %v; want the login ada, then the name Bob", commits, err)
	}
}

func sortedCopy(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

// The files of a pull request read page by page, with their line counts.
func TestPullRequestFilesReadEveryPage(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	f.MaxItems, f.DefaultItems = 2, 2
	newRepo(t, f, "sf/r", map[string]string{"keep.txt": "k\n", "gone.txt": "1\n2\n3\n"})
	f.Commit("sf/r", "factory/t1", "w", map[string]string{"keep.txt": "k\nmore\nlines\n", "new/a.go": "a\n", "new/b.go": "b\nb\n"})
	pr := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "T")

	files, err := c.PullRequestFiles(ctx, "sf", "r", pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]int{}
	for _, fl := range files {
		got[fl.Filename] = [2]int{fl.Additions, fl.Deletions}
	}
	want := map[string][2]int{"keep.txt": {2, 0}, "new/a.go": {1, 0}, "new/b.go": {2, 0}}
	if len(files) != 3 || got["keep.txt"] != want["keep.txt"] || got["new/a.go"] != want["new/a.go"] || got["new/b.go"] != want["new/b.go"] {
		t.Fatalf("files %+v, want %v", files, want)
	}
}

// A rename carries its previous path and its line counts (one line of five
// changed: 1 added, 1 deleted), an added file an empty previous path.
func TestPullRequestFilesAnswerPreviousNamesAndLines(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	old := "name: ci\non: [push]\njobs:\n  a:\n    steps: [1]\n"
	newRepo(t, f, "sf/r", map[string]string{".forgejo/workflows/ci.yml": old})
	_, sha, err := c.FileContent(ctx, "sf", "r", "main", ".forgejo/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	postContents(t, f, "sf/r", map[string]any{"branch": "main", "new_branch": "factory/t1", "message": "w", "files": []map[string]string{
		{"operation": "delete", "path": ".forgejo/workflows/ci.yml", "sha": sha},
		{"operation": "create", "path": "ci.yml", "content": enc(strings.Replace(old, "[1]", "[2]", 1))},
		{"operation": "create", "path": "k8s/x.yaml", "content": enc("x\n")},
	}})
	pr := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "T")
	files, err := c.PullRequestFiles(ctx, "sf", "r", pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(files, func(a, b factoryd.PRFile) int { return strings.Compare(a.Filename, b.Filename) })
	want := []factoryd.PRFile{{Filename: "ci.yml", PreviousFilename: ".forgejo/workflows/ci.yml", Additions: 1, Deletions: 1}, {Filename: "k8s/x.yaml", Additions: 1}}
	if !slices.Equal(files, want) {
		t.Fatalf("files = %+v, want %+v", files, want)
	}
}

// Three open pull requests over pages of two: each is found, so the one on
// the second page is too, whatever the listing's order.
func TestFindOpenPullRequestForBranchReadsEveryPage(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	f.MaxItems, f.DefaultItems = 2, 2
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	numbers := map[string]int64{}
	for _, b := range []string{"b1", "b2", "b3"} {
		f.Commit("sf/r", b, b, map[string]string{b + ".txt": b + "\n"})
		numbers[b] = f.AddPull("sf/r", "", b, "main", f.BotUser, b).Number
	}
	for b, n := range numbers {
		got, err := c.FindOpenPullRequestForBranch(ctx, "sf", "r", sfr, b)
		if err != nil || got == nil || got.Number != n {
			t.Errorf("%s: match = %+v, %v; want #%d", b, got, err, n)
		}
	}
}
