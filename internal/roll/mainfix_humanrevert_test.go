package roll_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func mfHumanRevertWorld(t *testing.T) *mfWorld {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	rev, _ := w.HumanRevert()
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), "", rev.ID)
	w.Run("success", w.Commit("fixed"), mfJob("check", "success", 1, "ok"))
	return w
}

func mfComments(w *mfWorld, n int64) []string {
	var out []string
	for _, c := range w.Issue(n).Comments {
		out = append(out, c.Body)
	}
	return out
}

func TestAGreenMainClosesAHumanRevertsPullRequestAfterOneComment(t *testing.T) {
	w := mfHumanRevertWorld(t)
	pr := w.Pulls()[0]
	w.Polls(1)
	cs := mfComments(w, pr.Number)
	if pr.State != "closed" || len(cs) != 1 || !strings.Contains(cs[0], ": main is green without this revert. Closing this pull request.") {
		t.Fatalf("pull request %q, comments %q; want it closed after one comment", pr.State, cs)
	}
	if _, ok := w.Pause(); ok {
		t.Fatal("the pause stands")
	}
}

func TestAHumanRevertsPullRequestIsCommentedBeforeItIsClosed(t *testing.T) {
	w := mfHumanRevertWorld(t)
	pr := w.Pulls()[0]
	w.FailOnce(func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments")
	})
	w.Polls(1)
	if _, ok := w.Pause(); !ok || pr.State != "open" || len(mfComments(w, pr.Number)) != 0 {
		t.Fatalf("after the refused comment: pause %v, pull request %q, comments %q; want it open, uncommented, the pause standing", ok, pr.State, mfComments(w, pr.Number))
	}
	w.Polls(1)
	if cs := mfComments(w, pr.Number); pr.State != "closed" || len(cs) != 1 {
		t.Fatalf("after the retry: pull request %q, comments %q; want it closed with one comment", pr.State, cs)
	}
}

func TestAHumanRevertsPullRequestIsCommentedOnceWhenItsCloseFails(t *testing.T) {
	w := mfHumanRevertWorld(t)
	pr := w.Pulls()[0]
	w.FailOnce(func(r *http.Request) bool {
		return r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/pulls/")
	})
	w.Polls(1)
	if _, ok := w.Pause(); !ok || pr.State != "open" || len(mfComments(w, pr.Number)) != 1 {
		t.Fatalf("after the refused close: pause %v, pull request %q, comments %q", ok, pr.State, mfComments(w, pr.Number))
	}
	w.Polls(1)
	if cs := mfComments(w, pr.Number); pr.State != "closed" || len(cs) != 1 {
		t.Fatalf("after the retry: pull request %q, comments %q; want it closed with no second comment", pr.State, cs)
	}
}

func TestAGreenMainLeavesARevertThatLandedAndAMergedPullRequestAlone(t *testing.T) {
	w := mfHumanRevertWorld(t)
	pr := w.Pulls()[0]
	w.F.Edit(func() { pr.Pull.Merged = true; pr.State = "closed" })
	w.Polls(1)
	if cs := mfComments(w, pr.Number); len(cs) != 0 {
		t.Fatalf("comments %q on a merged pull request", cs)
	}
}
