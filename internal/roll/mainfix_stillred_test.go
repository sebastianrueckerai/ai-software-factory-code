package roll_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A repair card that merged while main stays red at its merge files the
// red main card, which the pause takes on the new red run.
func TestARedAfterTheRepairCardMergedFilesTheRedMainCard(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	merged := w.Commit("repair")
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "merged", MergeCommit: merged})
	w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
	first, _ := w.Pause()
	since := first.Since
	w.Polls(1)
	if p, _ := w.Pause(); p.FixTask != fix.ID {
		t.Fatalf("pause %+v, want it to wait for main's run at the repair's merge", p)
	}
	run := w.Run("failure", merged, mfJob("check", "failure", 1, "boom again"))
	w.Polls(2)
	got, _ := w.Pause()
	card := w.Task(got.FixTask)
	if got.RunID != run.ID || got.SHA != merged || !got.Since.Equal(since) || card.Source != kernel.SourceStillRed || card.Kind != "human" || card.SHA != merged {
		t.Fatalf("pause %+v, card %+v; want the pause on the new red run with the red main card", got, card)
	}
	if !strings.Contains(card.Objective, "failed after the repair card #"+itoa(fix.IssueNumber)+" merged. The run: https://git.example/"+mfRepo+"/actions/runs/"+itoa(run.Index)) {
		t.Fatalf("objective %q", card.Objective)
	}
	if is := w.Issue(fix.IssueNumber); len(is.Comments) != 0 || len(w.Pulls()) != 0 {
		t.Fatalf("repair issue comments %+v, %d pull requests; want neither", is.Comments, len(w.Pulls()))
	}
}
