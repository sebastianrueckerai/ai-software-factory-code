package forge_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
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
func TestMergePullRequestLandsTheHeadWithItsTrailers(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	f.AddToken("bot-tok", f.BotUser)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	head, n := branchPull(f, "sf/r", "factory/t1", map[string]string{"b.txt": "b\n"})

	a := forge.Attribution{Role: "merge", Task: "t1", Session: "s1", Human: "ada", Approver: "bob"}
	if err := c.MergePullRequest(ctx, "bot-tok", "sf", "r", n, head, a, "land it"); err != nil {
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

// The forge refuses a merge of a head that moved, of a closed or merged
// pull request and of one that conflicts, all as ErrRefused; a server
// failure is an error that is not a refusal.
func TestMergeRefusalsAreErrRefused(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	f.AddToken("bot-tok", f.BotUser)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n", "clash.txt": "base\n"})
	a := forge.Attribution{Role: "merge"}

	old, n := branchPull(f, "sf/r", "factory/t1", map[string]string{"b.txt": "b\n"})
	f.Commit("sf/r", "factory/t1", "moves", map[string]string{"b.txt": "b2\n"})
	if err := c.MergePullRequest(ctx, "bot-tok", "sf", "r", n, old, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a head that moved: %v, want ErrRefused", err)
	}
	if s, _ := c.PullRequestState(ctx, "sf", "r", n); s.Merged {
		t.Fatal("the refused merge merged")
	}

	if err := c.ClosePullRequest(ctx, "sf", "r", n); err != nil {
		t.Fatal(err)
	}
	if err := c.MergePullRequest(ctx, "bot-tok", "sf", "r", n, f.Branch("sf/r", "factory/t1"), a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a closed pull request: %v, want ErrRefused", err)
	}

	head, m := branchPull(f, "sf/r", "factory/t2", map[string]string{"clash.txt": "branch\n"})
	f.Commit("sf/r", "main", "main edits the same line", map[string]string{"clash.txt": "main\n"})
	if s, _ := c.PullRequestState(ctx, "sf", "r", m); s.Mergeable {
		t.Fatal("a conflicting pull request reads mergeable")
	}
	if err := c.MergePullRequest(ctx, "bot-tok", "sf", "r", m, head, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("a conflict: %v, want ErrRefused", err)
	}

	head, k := branchPull(f, "sf/r", "factory/t3", map[string]string{"c.txt": "c\n"})
	if err := c.MergePullRequest(ctx, "bot-tok", "sf", "r", k, head, a, "s"); err != nil {
		t.Fatal(err)
	}
	if err := c.MergePullRequest(ctx, "bot-tok", "sf", "r", k, head, a, "s"); !errors.Is(err, kube.ErrRefused) {
		t.Fatalf("an already merged pull request: %v, want ErrRefused", err)
	}

	head, j := branchPull(f, "sf/r", "factory/t4", map[string]string{"d.txt": "d\n"})
	f.Fail("POST /api/v1/repos/sf/r/pulls/"+itoa(j)+"/merge", http.StatusInternalServerError, `{"message":"boom"}`)
	err := c.MergePullRequest(ctx, "bot-tok", "sf", "r", j, head, a, "s")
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
	a := forge.Attribution{Role: "merge", Task: "t1"}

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

// Forgejo counts an approval of an older head that comes after the push, unless
// main ignores stale approvals. It judges the approvals before the head.
func TestAStaleApprovalCountsUnlessMainIgnoresIt(t *testing.T) {
	for _, ignores := range []bool{false, true} {
		f, c, head, n := landRig(t, nil)
		repo := f.Repo("sf/r")
		f.Edit(func() { repo.Protections["main"]["ignore_stale_approvals"] = ignores })
		moved := f.Commit("sf/r", "factory/t1", "moves", map[string]string{"b.txt": "b2\n"})
		if err := c.ApprovePullRequest(t.Context(), "gate-tok", "sf", "r", n, head, "late"); err != nil {
			t.Fatal(err)
		}
		want := "head out of date"
		if ignores {
			want = "Does not have enough approvals"
		}
		if err := c.MergePullRequest(t.Context(), "merge-tok", "sf", "r", n, head, forge.Attribution{}, "s"); !errors.Is(err, kube.ErrRefused) || !strings.Contains(err.Error(), want) {
			t.Errorf("ignores %v, the old head: %v, want %q", ignores, err, want)
		}
		if err := c.MergePullRequest(t.Context(), "merge-tok", "sf", "r", n, moved, forge.Attribution{}, "s"); (err == nil) == ignores {
			t.Errorf("ignores %v, the new head: %v", ignores, err)
		}
	}
}

// Forgejo takes a merge that names no head for a merge of any head, so none is
// sent.
func TestAMergeNamesItsHead(t *testing.T) {
	f, c, _, n := landRig(t, nil)
	if err := c.MergePullRequest(t.Context(), "merge-tok", "sf", "r", n, "", forge.Attribution{}, "s"); !errors.Is(err, kube.ErrRefused) || len(mergeCalls(f)) != 0 {
		t.Fatalf("err = %v, merges %v; want it refused and none sent", err, mergeCalls(f))
	}
}
