package roll_test

import (
	"strings"
	"testing"
	"time"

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
