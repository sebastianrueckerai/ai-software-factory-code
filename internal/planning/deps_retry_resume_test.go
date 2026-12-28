package planning_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A retry that stops at a failed Forgejo call after its transaction is
// finished by the next retry, which finds the replacement by its id. One
// issue is filed, the branch is copied once, the old issue is commented once
// and closed, and a third retry is refused.
func TestRetryResumesAfterAFailedStep(t *testing.T) {
	const base = "/api/v1/repos/linkshort/linkshort/issues/"
	for name, pattern := range map[string]string{
		"labels":  "PUT " + base + "9/labels",
		"comment": "POST " + base + "5/comments",
		"close":   "PATCH " + base + "5",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := retryWorld(t)
			w.f.Fail(pattern, http.StatusInternalServerError, `{"message":"down"}`)
			if _, err := w.runner.RetryCard(ctx, "t-a", "alice"); err == nil || errors.As(err, new(factoryd.ErrNoRetry)) {
				t.Fatalf("first retry: %v, want it stopped by Forgejo", err)
			}
			d, _ := w.pg.Dependencies(ctx, "t-b")
			if got := w.task(retryReplacement); got.IssueNumber != 9 || len(d) != 1 || d[0].TaskID != retryReplacement || w.f.Issue(repo, 5).State == "closed" {
				t.Fatalf("after the failed step: replacement on #%d, B waits on %+v, #5 %s; want #9, the replacement, #5 open",
					got.IssueNumber, d, w.f.Issue(repo, 5).State)
			}
			w.f.Unhandle(pattern)
			copied, wasCopied := branchHead(t, w, "factory/"+retryReplacement)
			if wasCopied {
				copied = w.f.Commit(botUser+"/linkshort", "factory/"+retryReplacement, "newer", map[string]string{"b.go": "package main\n"})
			}
			if issue, err := w.runner.RetryCard(ctx, "t-a", "alice"); err != nil || issue != 9 {
				t.Fatalf("second retry = %d, %v; want #9", issue, err)
			}
			head, ok := branchHead(t, w, "factory/"+retryReplacement)
			if !ok || wasCopied && head != copied {
				t.Fatalf("branch of the replacement at %q (%v), want one, and %q kept once copied", head, ok, copied)
			}
			if w.f.Issue(repo, 10) != nil || !slices.Equal(w.f.Issue(repo, 9).Labels, []string{"agent", "state/queued"}) ||
				w.f.Issue(repo, 5).State != "closed" || !slices.Equal(w.issueCommentsOn(5), []string{"Retried as #9."}) {
				t.Fatalf("after the second retry: a #10 %v, #9 labels %v, #5 %s with %q",
					w.f.Issue(repo, 10) != nil, w.f.Issue(repo, 9).Labels, w.f.Issue(repo, 5).State, w.issueCommentsOn(5))
			}
			var no factoryd.ErrNoRetry
			if _, err := w.runner.RetryCard(ctx, "t-a", "alice"); !errors.As(err, &no) || err.Error() != "Card #5 was already retried." {
				t.Fatalf("third retry: %v, want already retried", err)
			}
		})
	}
}

func branchHead(t *testing.T, w *world, branch string) (string, bool) {
	t.Helper()
	sha, err := w.fj.BranchHeadSHA(context.Background(), botUser, "linkshort", branch)
	return sha, err == nil
}

// The retry of a card of late findings is one too, so its merge files no
// further card.
func TestARetryOfACardOfLateFindingsIsOne(t *testing.T) {
	w := retryWorld(t)
	w.putTimeline("t-a", `{"step":"late_findings","of":"t0"}`+"\n")
	if _, err := w.runner.RetryCard(t.Context(), "t-a", "alice"); err != nil {
		t.Fatal(err)
	}
	if tl, err := w.objects.Get(t.Context(), "sessions/"+retryReplacement+"/timeline.jsonl"); err != nil || !strings.Contains(string(tl), `"step":"late_findings"`) || !strings.Contains(string(tl), `"of":"t0"`) {
		t.Fatalf("the replacement's timeline %s, %v; want late_findings of t0", tl, err)
	}
}
