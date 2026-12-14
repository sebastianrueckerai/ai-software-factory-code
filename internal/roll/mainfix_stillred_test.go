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
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: fixStatus})
	rev := w.Card(kernel.Task{Source: factoryd.SourceRevert, Status: "merged", MergeCommit: merge(w)})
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
		card.Source != factoryd.SourceStillRed || card.Kind != "human" || card.SHA != merged || card.ID == fix.ID {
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

func TestARedAfterTheFixMergedLeavesTheFixCardsIssueAlone(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	merged := w.Commit("fix")
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "merged", MergeCommit: merged})
	w.PauseOf(red, bad, time.Now(), fix.ID, "")
	w.Run("failure", merged, mfJob("check", "failure", 1, "boom again"))
	w.Polls(1)
	got, _ := w.Pause()
	if card := w.Task(got.FixTask); card.Source != factoryd.SourceStillRed {
		t.Fatalf("pause %+v, card %+v; want the human card", got, card)
	}
	if is := w.Issue(fix.IssueNumber); is.State != "open" || len(is.Comments) != 0 {
		t.Fatalf("the merged fix's issue is %q with %d comments, want it left", is.State, len(is.Comments))
	}
}

func TestARedAtThePausesOwnCommitOrBeforeTheRemedysRunWaits(t *testing.T) {
	for _, c := range []struct {
		name string
		red  func(w *mfWorld, bad, merged string) string
	}{
		{"at the pause's own commit", func(w *mfWorld, bad, merged string) string { return bad }},
		{"pushed by hand before the revert's run", func(w *mfWorld, bad, merged string) string { return w.Commit("by hand") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			var bad, merged string
			w, pause, _, _ := mfStillRed(t, "failed", func(w *mfWorld) string { merged = w.Commit("revert"); return merged })
			bad = pause.SHA
			hand := c.red(w, bad, merged)
			t.Logf("bad %s merged %s hand %s", bad[:7], merged[:7], hand[:7])
			w.Run("failure", hand, mfJob("check", "failure", 1, "boom"))
			w.Polls(2)
			got, _ := w.Pause()
			if got.FixTask != pause.FixTask || got.RunID != pause.RunID || len(w.Pulls()) != 0 || len(w.Issues()) != 2 {
				t.Fatalf("pause %+v vs %+v, %d pull requests, %d issues; want the pause as it stood", got, pause, len(w.Pulls()), len(w.Issues()))
			}
		})
	}
}

func TestARedAfterARevertMergedUnderK8sAloneIsTheRemedysRed(t *testing.T) {
	var tested string
	w, _, fix, _ := mfStillRed(t, "failed", func(w *mfWorld) string {
		tested = w.Commit("tested")
		return w.Write("k8s/factoryd.yaml", "image: new")
	})
	// the k8s-only commit starts no run: the run of the commit below it stands for it
	w.Run("failure", tested, mfJob("check", "failure", 1, "boom again"))
	w.Polls(1)
	got, _ := w.Pause()
	if card := w.Task(got.FixTask); card.Source != factoryd.SourceStillRed || w.Issue(fix.IssueNumber).State != "closed" {
		t.Fatalf("pause %+v, card %+v; want the human card", got, card)
	}
}

func TestAHumanCardOfThePauseIsLeftToThePerson(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	card := w.Card(kernel.Task{Source: factoryd.SourceStillRed, Kind: "human", Track: "", Status: "waiting-human"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), card.ID, "")
	w.Run("failure", w.Commit("other"), mfJob("check", "failure", 1, "boom"))
	w.Polls(2)
	if got, _ := w.Pause(); got.FixTask != card.ID || got.RevertTask != "" || len(w.Pulls()) != 0 {
		t.Fatalf("pause %+v, %d pull requests; want the person's card to stand with no revert", got, len(w.Pulls()))
	}
}
