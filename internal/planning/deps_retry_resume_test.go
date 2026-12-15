package planning_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// racingBoard holds the first read of the issue board until a second read is
// answered too, so two presses that retry at once both search a board that
// carries no marker, the race the failed card's retry lock ends. A first
// read whose twin never comes, the second press refused without listing,
// passes after a pause.
type racingBoard struct {
	next            http.RoundTripper
	mu              sync.Mutex
	held            bool
	arrived, second chan struct{}
}

func (b *racingBoard) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := b.next.RoundTrip(r)
	if err != nil || r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/issues") || r.URL.Query().Get("page") != "1" {
		return res, err
	}
	b.mu.Lock()
	first := !b.held
	b.held = true
	if first {
		close(b.arrived)
	} else {
		close(b.second)
	}
	b.mu.Unlock()
	if first {
		select {
		case <-b.second:
		case <-time.After(3 * time.Second):
		}
	}
	return res, nil
}

// Two presses that retry the same failed card at the same moment file one
// issue and start one workflow: a press holds the card's retry lock end to
// end, so the second waits and then reads the first's retried step.
func TestConcurrentRetriesFileOneIssue(t *testing.T) {
	ctx := context.Background()
	w := retryWorld(t)
	board := &racingBoard{next: http.DefaultTransport, arrived: make(chan struct{}), second: make(chan struct{})}
	w.fj.HTTP = &http.Client{Transport: board}
	out := make([]int64, 2)
	errs := make([]error, 2)
	var presses sync.WaitGroup
	presses.Add(2)
	press := func(i int) {
		go func() {
			defer presses.Done()
			out[i], errs[i] = w.runner.RetryCard(ctx, "t-a", "alice")
		}()
	}
	press(0)
	<-board.arrived
	press(1)
	presses.Wait()
	if n := w.retryMarkers("t-a"); n != 1 || w.f.Issue(repo, 10) != nil || w.task(retryReplacement).IssueNumber != 9 {
		t.Fatalf("%d issues with the marker, a #10 %v, the replacement on #%d; want one, no #10, #9", n, w.f.Issue(repo, 10) != nil, w.task(retryReplacement).IssueNumber)
	}
	var won, refused int
	for i, err := range errs {
		var no factoryd.ErrNoRetry
		switch {
		case err == nil && out[i] == 9:
			won++
		case errors.As(err, &no) && err.Error() == "Card #5 was already retried.":
			refused++
		default:
			t.Errorf("press %d = #%d, %v", i, out[i], err)
		}
	}
	if won != 1 || refused != 1 {
		t.Fatalf("%d presses filed, %d refused; want one of each", won, refused)
	}
	if !slices.Equal(w.wf.startedIDs(), []string{retryReplacement}) || w.f.Issue(repo, 5).State != "closed" {
		t.Fatalf("started %q, #5 %s; want the replacement started once, #5 closed", w.wf.startedIDs(), w.f.Issue(repo, 5).State)
	}
}
