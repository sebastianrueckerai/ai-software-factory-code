package roll_test

import (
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
