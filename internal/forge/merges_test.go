package forge_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// branchPull makes branch off main with files and opens a pull request of
// it on repo full as the bot.
func branchPull(f *forgetest.Forgejo, full, branch string, files map[string]string) (head string, number int64) {
	head = f.Commit(full, branch, "work on "+branch, files)
	return head, f.AddPull(full, "", branch, "main", f.BotUser, branch).Number
}

// A merge lands the head on main, with the attribution as trailers of the
// merge commit, and the pull request reads merged afterwards.
func TestMergePullRequestAsBotLandsTheHeadWithItsTrailers(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	head, n := branchPull(f, "sf/r", "factory/t1", map[string]string{"b.txt": "b\n"})

	a := factoryd.Attribution{Role: "merge", Task: "t1", Session: "s1", Human: "ada", Approver: "bob"}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", n, head, a, "land it"); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.File("sf/r", "main", "b.txt"); !ok || got != "b\n" {
		t.Fatalf("main b.txt = %q, %v", got, ok)
	}
	msg := f.Message("sf/r", f.Branch("sf/r", "main"))
	for _, want := range []string{"land it\n", "Factory-Role: merge", "Factory-Task: t1", "Factory-Session: s1", "Requested-by: ada", "Approved-by: bob"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("merge message %q lacks %q", msg, want)
		}
	}
	s, _ := c.PullRequestState(ctx, "sf", "r", n)
	if !s.Merged || s.State != "closed" {
		t.Fatalf("state %+v", s)
	}
}

func TestAttributionMessageNamesOnlyTheTrailersGiven(t *testing.T) {
	cases := []struct {
		a    factoryd.Attribution
		want string
	}{
		{factoryd.Attribution{}, "s\n"},
		{factoryd.Attribution{Role: "merge", Task: "t1"}, "s\n\nFactory-Role: merge\nFactory-Task: t1\n"},
		{factoryd.Attribution{Human: "ada", Approver: "bob"}, "s\n\nRequested-by: ada\nApproved-by: bob\n"},
		{factoryd.Attribution{Role: "r", Task: "t", Session: "x", Human: "h", Approver: "a"},
			"s\n\nFactory-Role: r\nFactory-Task: t\nFactory-Session: x\nRequested-by: h\nApproved-by: a\n"},
	}
	for _, tc := range cases {
		if got := tc.a.Message("s"); got != tc.want {
			t.Errorf("%+v: message %q, want %q", tc.a, got, tc.want)
		}
	}
}

// The forge refuses a merge of a head that moved, of a closed or merged
// pull request and of one that conflicts, all as ErrRefused; a server
// failure is an error that is not a refusal.
func TestMergeRefusalsAreErrRefused(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n", "clash.txt": "base\n"})
	a := factoryd.Attribution{Role: "merge"}

	old, n := branchPull(f, "sf/r", "factory/t1", map[string]string{"b.txt": "b\n"})
	f.Commit("sf/r", "factory/t1", "moves", map[string]string{"b.txt": "b2\n"})
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", n, old, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a head that moved: %v, want ErrRefused", err)
	}
	if s, _ := c.PullRequestState(ctx, "sf", "r", n); s.Merged {
		t.Fatal("the refused merge merged")
	}

	if err := c.ClosePullRequest(ctx, "sf", "r", n); err != nil {
		t.Fatal(err)
	}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", n, f.Branch("sf/r", "factory/t1"), a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a closed pull request: %v, want ErrRefused", err)
	}

	head, m := branchPull(f, "sf/r", "factory/t2", map[string]string{"clash.txt": "branch\n"})
	f.Commit("sf/r", "main", "main edits the same line", map[string]string{"clash.txt": "main\n"})
	if s, _ := c.PullRequestState(ctx, "sf", "r", m); s.Mergeable {
		t.Fatal("a conflicting pull request reads mergeable")
	}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", m, head, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a conflict: %v, want ErrRefused", err)
	}

	head, k := branchPull(f, "sf/r", "factory/t3", map[string]string{"c.txt": "c\n"})
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", k, head, a, "s"); err != nil {
		t.Fatal(err)
	}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", k, head, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("an already merged pull request: %v, want ErrRefused", err)
	}

	head, j := branchPull(f, "sf/r", "factory/t4", map[string]string{"d.txt": "d\n"})
	f.Fail("POST /api/v1/repos/sf/r/pulls/"+itoa(j)+"/merge", http.StatusInternalServerError, `{"message":"boom"}`)
	err := c.MergePullRequestAsBot(ctx, "sf", "r", j, head, a, "s")
	if err == nil || errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a server failure: %v, want an error that is not ErrRefused", err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Where main requires an approval, the merge as the merge user is refused
// until a human with write access approves the head, and an approval of a
// head that has since moved does not count.
func TestMergeWithATokenNeedsTheApprovalOfTheHead(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	f.AddUser("factory-merge", "pw")
	f.AddToken("merge-tok", "factory-merge")
	f.Grant("sf/r", "factory-merge", "write")
	f.AddUser("ada", "pw")
	f.AddToken("ada-tok", "ada")
	f.Grant("sf/r", "ada", "write")
	rule := f.Repo("sf/r")
	f.Edit(func() {
		rule.Protections["main"] = map[string]any{"required_approvals": float64(1), "dismiss_stale_approvals": true}
	})
	head, n := branchPull(f, "sf/r", "factory/t1", map[string]string{"b.txt": "b\n"})
	a := factoryd.Attribution{Role: "merge", Task: "t1"}

	if err := c.MergePullRequest(ctx, "merge-tok", "sf", "r", n, head, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("without approval: %v, want ErrRefused", err)
	}
	if err := c.ApprovePullRequest(ctx, "ada-tok", "sf", "r", n, head, "looks right"); err != nil {
		t.Fatal(err)
	}
	reviews := f.Issue("sf/r", n).Pull.Reviews
	if len(reviews) != 1 || reviews[0].User != "ada" || reviews[0].State != "APPROVED" || reviews[0].CommitID != head || reviews[0].Body != "looks right" {
		t.Fatalf("reviews %+v", reviews)
	}

	moved := f.Commit("sf/r", "factory/t1", "moves", map[string]string{"b.txt": "b2\n"})
	if err := c.MergePullRequest(ctx, "merge-tok", "sf", "r", n, moved, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("an approval of an older head: %v, want ErrRefused", err)
	}
	if err := c.ApprovePullRequest(ctx, "ada-tok", "sf", "r", n, moved, "again"); err != nil {
		t.Fatal(err)
	}
	if err := c.MergePullRequest(ctx, "merge-tok", "sf", "r", n, moved, a, "s"); err != nil {
		t.Fatal(err)
	}
	s, _ := c.PullRequestState(ctx, "sf", "r", n)
	if !s.Merged || s.MergedBy != "factory-merge" {
		t.Fatalf("state %+v, want merged by factory-merge", s)
	}
}

// A user the approver token does not know cannot approve, and a merge
// whitelist keeps a user off the merge.
func TestApproveAndMergeNeedTheirUsers(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	f.AddUser("other", "pw")
	f.AddToken("other-tok", "other")
	f.Grant("sf/r", "other", "write")
	rule := f.Repo("sf/r")
	f.Edit(func() {
		rule.Protections["main"] = map[string]any{"enable_merge_whitelist": true, "merge_whitelist_usernames": []any{f.BotUser}}
	})
	head, n := branchPull(f, "sf/r", "factory/t1", map[string]string{"b.txt": "b\n"})
	if err := c.MergePullRequest(ctx, "other-tok", "sf", "r", n, head, factoryd.Attribution{}, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a user off the whitelist: %v, want ErrRefused", err)
	}
	if err := c.ApprovePullRequest(ctx, "no-such-token", "sf", "r", n, head, "x"); err == nil {
		t.Fatal("an unknown token approved")
	}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", n, head, factoryd.Attribution{}, "s"); err != nil {
		t.Fatalf("the whitelisted bot: %v", err)
	}
}

// UpdatePullRequest merges main into the branch on the bot's fork as the
// bot: the branch moves to a merge commit of its old head and main, a
// second update of an up-to-date branch moves nothing, and a conflict is
// ErrUpdateConflict with the branch where it was.
func TestUpdatePullRequestMergesMainIntoTheForkBranch(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n", "clash.txt": "base\n"})
	if err := c.EnsureFork(ctx, sfr); err != nil {
		t.Fatal(err)
	}
	fork := c.Fork(sfr)
	branchHead := f.Commit(fork.String(), "task-1", "feature", map[string]string{"feature.txt": "f\n"})
	pr, err := c.CreatePullRequest(ctx, "sf", "r", fork.Owner+":task-1", "main", "Task 1", "")
	if err != nil {
		t.Fatal(err)
	}
	mainHead := f.Commit("sf/r", "main", "other work", map[string]string{"other.txt": "o\n"})

	if err := c.UpdatePullRequest(ctx, "sf", "r", pr.Number); err != nil {
		t.Fatal(err)
	}
	after, _ := c.PullRequestState(ctx, "sf", "r", pr.Number)
	if after.HeadSHA == branchHead || after.HeadSHA != f.Branch(fork.String(), "task-1") {
		t.Fatalf("head %s, branch %s, was %s", after.HeadSHA, f.Branch(fork.String(), "task-1"), branchHead)
	}
	if parents := f.Parents(fork.String(), after.HeadSHA); len(parents) != 2 || parents[0] != branchHead || parents[1] != mainHead {
		t.Fatalf("parents %v, want [%s %s]", parents, branchHead, mainHead)
	}
	if !after.Mergeable || after.MergeBase != mainHead {
		t.Fatalf("after the update %+v, want mergeable on base %s", after, mainHead)
	}
	if err := c.UpdatePullRequest(ctx, "sf", "r", pr.Number); err != nil {
		t.Fatalf("an up-to-date update: %v", err)
	}
	if again, _ := c.PullRequestState(ctx, "sf", "r", pr.Number); again.HeadSHA != after.HeadSHA {
		t.Fatalf("an up-to-date update moved the head to %s", again.HeadSHA)
	}

	f.Commit("sf/r", "main", "main's line", map[string]string{"clash.txt": "main\n"})
	branch := f.Commit(fork.String(), "task-1", "branch's line", map[string]string{"clash.txt": "branch\n"})
	if err := c.UpdatePullRequest(ctx, "sf", "r", pr.Number); !errors.Is(err, factoryd.ErrUpdateConflict) {
		t.Fatalf("a conflict: %v, want ErrUpdateConflict", err)
	}
	if got := f.Branch(fork.String(), "task-1"); got != branch {
		t.Fatalf("the conflicting update moved the branch to %s from %s", got, branch)
	}

	if err := c.ClosePullRequest(ctx, "sf", "r", pr.Number); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdatePullRequest(ctx, "sf", "r", pr.Number); err == nil || errors.Is(err, factoryd.ErrUpdateConflict) {
		t.Fatalf("a closed pull request updated: %v", err)
	}
	if err := c.UpdatePullRequest(ctx, "sf", "r", 99); err == nil {
		t.Fatal("a missing pull request updated")
	}
}

// A roll branch cut behind main merges when main moved on in other files,
// and keeps both changes; when main changed the same lines of its file, or
// an adjacent one, the pull request reads not mergeable and the merge is
// refused.
func TestRollBranchCutBehindMain(t *testing.T) {
	pins := "old\nb\nc\nd\ne\nf\n"
	for _, tc := range []struct {
		name      string
		main      map[string]string
		mergeable bool
	}{
		{"another file", map[string]string{"other.txt": "a card merged after the rolled commit\n"}, true},
		{"the same line", map[string]string{"pins.txt": "hand-rolled\nb\nc\nd\ne\nf\n"}, false},
		{"an adjacent line", map[string]string{"pins.txt": "old\nb-edited\nc\nd\ne\nf\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, c := newForge(t)
			newRepo(t, f, "sf/r", map[string]string{"pins.txt": pins})
			head, n := branchPull(f, "sf/r", "roll", map[string]string{"pins.txt": "new\nb\nc\nd\ne\nf\n"})
			f.Commit("sf/r", "main", "a card merges", tc.main)

			s, err := c.PullRequestState(ctx, "sf", "r", n)
			if err != nil || s.Mergeable != tc.mergeable {
				t.Fatalf("mergeable = %v, %v; want %v", s.Mergeable, err, tc.mergeable)
			}
			err = c.MergePullRequestAsBot(ctx, "sf", "r", n, head, factoryd.Attribution{Role: "merge", Task: "t-roll"}, "roll")
			if !tc.mergeable {
				if !errors.Is(err, kube.ErrRefused) {
					t.Fatalf("merge: %v, want ErrRefused", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := f.File("sf/r", "main", "pins.txt"); got != "new\nb\nc\nd\ne\nf\n" {
				t.Fatalf("pins.txt = %q", got)
			}
			if got, _ := f.File("sf/r", "main", "other.txt"); got != "a card merged after the rolled commit\n" {
				t.Fatalf("other.txt = %q", got)
			}
		})
	}
}

// The mergeable flag follows main: true when filed, false after main
// takes a conflicting line, true again once main takes the branch's line.
func TestMergeableFollowsAPushToTheBase(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"clash.txt": "base\n"})
	if err := c.EnsureFork(ctx, sfr); err != nil {
		t.Fatal(err)
	}
	fork := c.Fork(sfr)
	f.Commit(fork.String(), "task-1", "branch", map[string]string{"clash.txt": "branch\n"})
	pr, err := c.CreatePullRequest(ctx, "sf", "r", fork.Owner+":task-1", "main", "T", "")
	if err != nil || !pr.Mergeable {
		t.Fatalf("filed %+v, %v; want mergeable", pr, err)
	}
	f.Commit("sf/r", "main", "main's line", map[string]string{"clash.txt": "main\n"})
	if s, _ := c.PullRequestState(ctx, "sf", "r", pr.Number); s.Mergeable {
		t.Fatal("still mergeable after the conflicting push to main")
	}
	f.Commit("sf/r", "main", "main takes the branch's line", map[string]string{"clash.txt": "branch\n"})
	if s, _ := c.PullRequestState(ctx, "sf", "r", pr.Number); !s.Mergeable {
		t.Fatal("not mergeable after main took the branch's line")
	}
}

// postContents sends one multi-file change to the contents route as the bot.
func postContents(t *testing.T, f *forgetest.Forgejo, full string, body map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, f.URL+"/api/v1/repos/"+full+"/contents", bytes.NewReader(b))
	req.SetBasicAuth(f.BotUser, f.BotPassword)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("contents change answered %d", resp.StatusCode)
	}
}

// A conflict that main loses by deleting the clashing file clears too, as
// the old suite's real-Forgejo test does. How fast Forgejo recomputes is not
// observable on a fake.
func TestMergeableAfterAPushToTheBaseThatDeletesTheFile(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	if err := c.EnsureFork(ctx, sfr); err != nil {
		t.Fatal(err)
	}
	fork := c.Fork(sfr)
	f.Commit(fork.String(), "task-1", "branch", map[string]string{"clash.txt": "the branch's line\n"})
	pr, err := c.CreatePullRequest(ctx, "sf", "r", fork.Owner+":task-1", "main", "T", "")
	if err != nil || !pr.Mergeable {
		t.Fatalf("filed %+v, %v; want mergeable", pr, err)
	}
	f.Commit("sf/r", "main", "main's line", map[string]string{"clash.txt": "main's line\n"})
	if s, _ := c.PullRequestState(ctx, "sf", "r", pr.Number); s.Mergeable {
		t.Fatal("still mergeable after the conflicting push to main")
	}
	_, sha, err := c.FileContent(ctx, "sf", "r", "main", "clash.txt")
	if err != nil {
		t.Fatal(err)
	}
	postContents(t, f, "sf/r", map[string]any{"branch": "main", "message": "delete",
		"files": []map[string]string{{"operation": "delete", "path": "clash.txt", "sha": sha}}})
	if s, _ := c.PullRequestState(ctx, "sf", "r", pr.Number); !s.Mergeable {
		t.Fatal("not mergeable after main deleted the clashing file")
	}
}

// The merged pull requests of the closed list: the merged ones only, with
// their merge commit and head, the last updated first; a closed one that
// never merged is left out.
func TestRecentMergedPullRequestsListsTheMergedOnes(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	a := factoryd.Attribution{Role: "merge"}
	h1, n1 := branchPull(f, "sf/r", "b1", map[string]string{"b1.txt": "1\n"})
	h2, n2 := branchPull(f, "sf/r", "b2", map[string]string{"b2.txt": "2\n"})
	_, n3 := branchPull(f, "sf/r", "b3", map[string]string{"b3.txt": "3\n"})
	if got, err := c.RecentMergedPullRequests(ctx, "sf", "r"); err != nil || len(got) != 0 {
		t.Fatalf("before any merge: %+v, %v", got, err)
	}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", n1, h1, a, "one"); err != nil {
		t.Fatal(err)
	}
	m1 := f.Branch("sf/r", "main")
	if err := c.ClosePullRequest(ctx, "sf", "r", n3); err != nil {
		t.Fatal(err)
	}
	if err := c.MergePullRequestAsBot(ctx, "sf", "r", n2, h2, a, "two"); err != nil {
		t.Fatal(err)
	}
	m2 := f.Branch("sf/r", "main")

	got, err := c.RecentMergedPullRequests(ctx, "sf", "r")
	if err != nil || len(got) != 2 {
		t.Fatalf("merged = %+v, %v; want two", got, err)
	}
	if got[0].Number != n2 || got[0].Title != "b2" || got[0].MergeCommit != m2 || got[0].HeadSHA != h2 || got[0].Base != "main" || got[0].MergedAt.IsZero() {
		t.Fatalf("first %+v, want #%d merged at %s", got[0], n2, m2)
	}
	if got[1].Number != n1 || got[1].MergeCommit != m1 || got[1].HeadSHA != h1 {
		t.Fatalf("second %+v, want #%d merged at %s", got[1], n1, m1)
	}
	if !got[0].MergedAt.After(got[1].MergedAt) {
		t.Fatalf("merge times %s, %s", got[0].MergedAt, got[1].MergedAt)
	}

	since, err := c.MergedPullRequestsSince(ctx, "sf", "r", got[0].MergedAt)
	if err != nil || len(since) != 1 || since[0].Number != n2 {
		t.Fatalf("since the second merge: %+v, %v; want #%d", since, err, n2)
	}
	all, err := c.MergedPullRequestsSince(ctx, "sf", "r", got[1].MergedAt)
	if err != nil || len(all) != 2 || all[0].Number != n2 || all[1].Number != n1 {
		t.Fatalf("since the first merge: %+v, %v", all, err)
	}
}

// The closed list is read page by page until one page's pull request was
// last updated before the cut, and a failing page is an error.
func TestMergedPullRequestsSinceReadsPagesUntilTheCut(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	f.MaxItems, f.DefaultItems = 1, 1
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	a := factoryd.Attribution{Role: "merge"}
	var merged []factoryd.PullRequestRef
	for _, b := range []string{"b1", "b2", "b3"} {
		h, n := branchPull(f, "sf/r", b, map[string]string{b + ".txt": b + "\n"})
		if err := c.MergePullRequestAsBot(ctx, "sf", "r", n, h, a, b); err != nil {
			t.Fatal(err)
		}
		s, _ := c.PullRequestState(ctx, "sf", "r", n)
		merged = append(merged, s)
	}
	got, err := c.MergedPullRequestsSince(ctx, "sf", "r", merged[0].MergedAt)
	if err != nil || len(got) != 3 {
		t.Fatalf("every merge since the first: %+v, %v", got, err)
	}
	f.Fail("GET /api/v1/repos/sf/r/pulls", http.StatusInternalServerError, `{"message":"down"}`)
	if _, err := c.MergedPullRequestsSince(ctx, "sf", "r", merged[0].MergedAt); err == nil {
		t.Fatal("a failing list read as empty")
	}
	if _, err := c.RecentMergedPullRequests(ctx, "sf", "r"); err == nil {
		t.Fatal("a failing list read as empty")
	}
}
