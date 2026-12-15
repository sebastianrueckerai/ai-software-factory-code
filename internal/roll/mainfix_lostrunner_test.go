package roll_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// mfLostMain is main red at one commit whose one failed job, check, lost its
// runner, with a card waiting at the merge queue's head.
func mfLostMain(t *testing.T, log string) (*mfWorld, *forgetest.Run, kernel.Task) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	red := w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, log), mfJob("image", "success", 1, "ok"))
	w.Status(red.CommitSHA, "ci / check (push)", "failure", red, 0)
	w.Status(red.CommitSHA, "ci / image (push)", "success", red, 1)
	return w, red, w.Head()
}

func TestAJobThatLostItsRunnerIsReRunWithoutACardUntilTheReRunEnds(t *testing.T) {
	w, red, head := mfLostMain(t, mfRunnerLost)
	w.Polls(1)
	pause, ok := w.Pause()
	if !ok || pause.FixTask != "" || red.Jobs[0].Attempt != 2 || red.Jobs[1].Attempt != 1 || len(w.Issues()) != 1 {
		t.Fatalf("pause %+v (%v), attempts %d %d, %d issues; want the lost job re-run once and no card", pause, ok, red.Jobs[0].Attempt, red.Jobs[1].Attempt, len(w.Issues()))
	}
	w.F.Edit(func() { red.Jobs[0].Status = "running"; red.Status = "running" })
	w.Polls(2)
	if p, _ := w.Pause(); p.FixTask != "" || p.RevertTask != "" || red.Jobs[0].Attempt != 2 {
		t.Fatalf("pause %+v, attempt %d: a pause with the re-run running holds with no second re-run and no revert", p, red.Jobs[0].Attempt)
	}
	w.Finish(red, "success")
	w.Polls(1)
	if p, ok := w.Pause(); ok || w.WF.signals[len(w.WF.signals)-1] != head.ID+" "+factoryd.SignalQueueTurn {
		t.Fatalf("pause %+v (%v), signals %q; want it ended and the head woken", p, ok, w.WF.signals)
	}
}

func TestAReRunThatFailsAStepFilesTheFixCardAndTheBoundRevertsIt(t *testing.T) {
	w, red, _ := mfLostMain(t, mfRunnerLost)
	w.Polls(1)
	w.Finish(red, "failure", mfRunnerLost, "2026-01-01T00:05:00.0000000Z go test: FAIL\n")
	w.Status(red.CommitSHA, "ci / check (push)", "failure", red, 0)
	w.Polls(1)
	pause, _ := w.Pause()
	if card := w.Task(pause.FixTask); card.Source != kernel.SourceMainFix {
		t.Fatalf("card %+v, want the fix-forward card", card)
	}
	w.Age(mfBound + time.Minute)
	w.Polls(1)
	if p, _ := w.Pause(); p.RevertTask == "" || len(w.Pulls()) != 1 {
		t.Fatalf("pause %+v, %d pull requests; want the revert past the bound", p, len(w.Pulls()))
	}
}
