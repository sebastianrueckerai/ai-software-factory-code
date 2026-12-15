package roll_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// mfStillRed sets main red at bad with a failed fix card and a revert
// card merged at merge, and answers the world and the pause.
func mfStillRed(t *testing.T, fixStatus string, merge func(w *mfWorld) string) (*mfWorld, factoryd.QueuePause, kernel.Task, kernel.Task) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: fixStatus})
	rev := w.Card(kernel.Task{Source: kernel.SourceRevert, Status: "merged", MergeCommit: merge(w)})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, rev.ID)
	p, _ := w.Pause()
	return w, p, fix, rev
}

func TestARedAfterTheRevertMergedGoesToAHuman(t *testing.T) {
	var merged string
	w, pause, fix, rev := mfStillRed(t, "failed", func(w *mfWorld) string { merged = w.Commit("revert"); return merged })
	run := w.Run("failure", merged, mfJob("check", "failure", 1, "boom again"))
	w.Polls(2)
	got, _ := w.Pause()
	card := w.Task(got.FixTask)
	if got.RunID != run.ID || got.SHA != merged || !got.Since.Equal(pause.Since) || got.RevertTask != rev.ID ||
		card.Source != kernel.SourceStillRed || card.Kind != "human" || card.SHA != merged || card.ID == fix.ID {
		t.Fatalf("pause %+v, card %+v; want the pause on the new red run with the human card", got, card)
	}
	if !strings.HasPrefix(card.Objective, "Fix main by hand or revert the change, as main stays red after its remedy merged") ||
		!strings.Contains(card.Objective, "https://git.example/"+mfRepo+"/actions/runs/") {
		t.Fatalf("objective %q", card.Objective)
	}
	is := w.Issue(fix.IssueNumber)
	if is.State != "closed" || len(is.Comments) != 1 || !strings.Contains(is.Comments[0].Body, "Main is still red at commit "+merged[:7]+" after the revert #"+itoa(rev.IssueNumber)+" merged: the human card") {
		t.Fatalf("fix issue %q, comments %+v; want it closed naming the human card", is.State, is.Comments)
	}
	if len(w.Pulls()) != 0 {
		t.Fatalf("%d pull requests, want no further revert", len(w.Pulls()))
	}
}
