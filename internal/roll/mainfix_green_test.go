package roll_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAScheduledRunIsNotMainsCI(t *testing.T) {
	w := mfNewWorld(t)
	c1, c2 := w.Commit("one"), w.Commit("two")
	w.Run("success", c1, mfJob("check", "success", 1, "ok"))
	night := w.Run("failure", c2, mfJob("check", "failure", 1, "boom"))
	w.F.Edit(func() { night.TriggerEvent = "schedule" })
	w.Polls(2)
	if p, ok := w.Pause(); ok || len(w.Issues()) != 0 {
		t.Fatalf("pause %+v (%v), %d issues; want none: the red run is the nightly schedule", p, ok, len(w.Issues()))
	}
}

func TestAGreenRunEndsThePauseAndWakesTheQueueHead(t *testing.T) {
	w := mfNewWorld(t)
	c1, c2 := w.Commit("one"), w.Commit("two")
	red := w.Run("failure", c1, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "merged"})
	w.PauseOf(red, c1, time.Now().Add(-time.Hour), fix.ID, "")
	head := w.Head()
	w.Run("success", c2, mfJob("check", "success", 1, "ok"))
	w.Polls(1)
	if p, ok := w.Pause(); ok {
		t.Fatalf("pause %+v survived the green run", p)
	}
	if !slices.Contains(w.WF.signals, head.ID+" "+factoryd.SignalQueueTurn) {
		t.Fatalf("signals %q, want the waiting head woken", w.WF.signals)
	}
	if is := w.Issue(fix.IssueNumber); is.State != "open" || len(is.Comments) != 0 {
		t.Fatalf("the fix card's issue %q has %d comments: the card ends with its merge", is.State, len(is.Comments))
	}
}

func TestAGreenRunEndsAnAgentRevertThatDidNotMerge(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "closed"})
	rev := w.Card(kernel.Task{Source: kernel.SourceRevert, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-3*time.Hour), fix.ID, rev.ID)
	w.Run("success", w.Commit("fixed"), mfJob("check", "success", 1, "ok"))
	w.Polls(1)
	is := w.Issue(rev.IssueNumber)
	if is.State != "closed" || len(is.Comments) != 1 || !strings.Contains(is.Comments[0].Body, ": main is green without this revert. Closing this issue.") {
		t.Fatalf("revert issue %q, comments %+v", is.State, is.Comments)
	}
}
