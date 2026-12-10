package roll_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	fix := w.Card(factoryd.Task{Source: factoryd.SourceMainFix, Status: "merged"})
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

func TestAGreenRunAtOrAfterThePausesRunEndsItWhileANewerRunWaits(t *testing.T) {
	w := mfNewWorld(t)
	c1, c2, c3 := w.Commit("one"), w.Commit("two"), w.Commit("three")
	green := w.Run("success", c1, mfJob("check", "success", 1, "ok"))
	red := w.Run("failure", c2, mfJob("check", "failure", 1, "boom"))
	w.PauseOf(red, c2, time.Now(), "", "")
	w.Run("running", c3, mfJob("check", "running", 1, ""))
	w.Polls(1)
	if _, ok := w.Pause(); !ok {
		t.Fatalf("a green run older than the pause's run (%d < %d) ended it", green.ID, red.ID)
	}
	w.Run("success", c2, mfJob("check", "success", 1, "ok"))
	w.Polls(1)
	if p, ok := w.Pause(); ok {
		t.Fatalf("pause %+v survived a green run at the pause's run, with a newer run still waiting", p)
	}
}

func TestAGreenRunEndsTheFixCardThatDidNotMerge(t *testing.T) {
	w := mfNewWorld(t)
	c1, c2 := w.Commit("one"), w.Commit("two")
	red := w.Run("failure", c1, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(factoryd.Task{Source: factoryd.SourceMainFix, Status: "running"})
	w.PauseOf(red, c1, time.Now(), fix.ID, "")
	green := w.Run("success", c2, mfJob("check", "success", 1, "ok"))
	w.Polls(1)
	is := w.Issue(fix.IssueNumber)
	want := "CI run " + strconv.FormatInt(green.Index, 10) + " on main, at commit " + c2[:7]
	if is.State != "closed" || len(is.Comments) != 1 || !strings.Contains(is.Comments[0].Body, want) ||
		!strings.Contains(is.Comments[0].Body, "the red this card was filed for is gone. Closing this issue.") {
		t.Fatalf("issue %q, comments %+v; want it closed with one comment starting %q", is.State, is.Comments, want)
	}
}
