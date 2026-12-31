package roll_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

func TestAScheduledRunIsNotMainsCI(t *testing.T) {
	w := mfNewWorld(t)
	c1, c2 := w.Commit("one"), w.Commit("two")
	w.Run("success", c1, mfJob("check", "success", 1, "ok"))
	night := w.Run("failure", c2, mfJob("check", "failure", 1, "boom"))
	w.F.Edit(func() { night.TriggerEvent = "schedule" })
	w.Polls(2)
	if p, ok := w.Pause(); ok || len(w.Issues()) != 0 {
		t.Fatalf("pause %+v (%v), %d issues; want none: the red run is a scheduled run", p, ok, len(w.Issues()))
	}
}

// The newest run is a tag's that is named main: its red pauses nothing, and
// under its green main stays red.
func TestARunOfATagNamedMainIsNotMainsCI(t *testing.T) {
	w := mfNewWorld(t)
	c1 := w.Commit("one")
	w.Run("success", c1, mfJob("check", "success", 1, "ok"))
	tag := func(status string) {
		run := w.Run(status, c1, mfJob("check", status, 1, "tag"))
		w.F.Edit(func() { run.EventPayload = `{"ref":"refs/tags/main"}` })
	}
	tag("failure")
	w.Polls(2)
	if p, ok := w.Pause(); ok {
		t.Fatalf("pause %+v for the tag's red run, want none", p)
	}
	red := w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, "boom"))
	tag("success")
	w.Polls(1)
	if p, ok := w.Pause(); !ok || p.RunID != red.ID {
		t.Fatalf("pause %+v (%v), want main's red run %d under the tag's green one", p, ok, red.ID)
	}
}

func TestAGreenRunEndsTheRedMainCard(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "closed"})
	w.PauseOf(red, bad, time.Now().Add(-3*time.Hour), fix.ID, "")
	w.Polls(1)
	p, _ := w.Pause()
	redMain := w.Task(p.FixTask)
	w.Run("success", w.Commit("fixed"), mfJob("check", "success", 1, "ok"))
	w.Polls(1)
	if p, ok := w.Pause(); ok {
		t.Fatalf("pause %+v, want it ended by the green run", p)
	}
	events, err := w.S.IntakeEvents(context.Background(), redMain.ID)
	if err != nil || !cases.BotCloseRecorded(events, redMain) {
		t.Fatalf("events %+v (%v), want the red main card's close recorded", events, err)
	}
}

// A run that skipped its tests for main's newer head ended green and tested
// nothing: the pause and its card stay. The first run that tested its commit
// ends both.
func TestARunThatSkippedItsTestsEndsNoPause(t *testing.T) {
	w := mfNewWorld(t)
	w.TestContext("ci / check (push)")
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
	passed := w.Commit("passed")
	w.Run("success", passed, mfJob("check", "skipped", 1, ""))
	w.F.AddStatus(mfRepo, passed, "ci / check (push)", "skipped")
	head := w.Commit("head")
	next := w.Run("running", head, mfJob("check", "running", 1, ""))
	w.Polls(2)
	if p, ok := w.Pause(); !ok || p.FixTask != fix.ID {
		t.Fatalf("pause %+v (%v), want it kept with card %s: the green run tested nothing", p, ok, fix.ID)
	}
	w.Finish(next, "success")
	w.F.AddStatus(mfRepo, head, "ci / check (push)", "success")
	w.Polls(1)
	if p, ok := w.Pause(); ok {
		t.Fatalf("pause %+v, want it ended by the run that tested main's head", p)
	}
}
