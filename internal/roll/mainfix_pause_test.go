package roll_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestARedMainPausesTheQueueAndReRunsItsFailedJobsOnce(t *testing.T) {
	w := mfNewWorld(t)
	c1, c2 := w.Commit("one"), w.Commit("two")
	w.Run("success", c1, mfJob("check", "success", 1, "ok"))
	red := w.Run("failure", c2, mfJob("check", "failure", 1, "boom\n"), mfJob("image", "success", 1, "ok"))
	w.Polls(1)
	p, ok := w.Pause()
	if !ok || p.RunID != red.ID || p.SHA != c2 || p.FixTask != "" {
		t.Fatalf("pause %+v (%v), want the red run's pause with no card", p, ok)
	}
	if red.Jobs[0].Attempt != 2 || red.Jobs[1].Attempt != 1 {
		t.Fatalf("attempts %d and %d, want the failed job re-run once and the green one not", red.Jobs[0].Attempt, red.Jobs[1].Attempt)
	}
	if len(w.Issues()) != 0 {
		t.Fatalf("issues %d, want none while the re-run runs", len(w.Issues()))
	}
	w.Polls(1)
	if len(w.Issues()) != 0 || red.Jobs[0].Attempt != 2 {
		t.Fatalf("a poll with the re-run waiting changed things: attempt %d, %d issues", red.Jobs[0].Attempt, len(w.Issues()))
	}

	// the re-run is red too: the fix-forward card
	w.F.Edit(func() { red.Jobs[0].Status = "failure"; red.Status = "failure" })
	w.Status(c2, "ci / check (push)", "failure", red, 0)
	w.Polls(1)
	p, _ = w.Pause()
	fix := w.Task(p.FixTask)
	if fix.Source != factoryd.SourceMainFix || fix.Status != "queued" || fix.SHA != c2 || fix.Kind != "agent" {
		t.Fatalf("card %+v", fix)
	}
	is := w.Issues()
	if len(is) != 1 || !strings.HasPrefix(is[0].Title, "Fix the failing check ci / check (push) on main") {
		t.Fatalf("issues %d: %q", len(is), is[0].Title)
	}
	if !strings.Contains(is[0].Body, "The run: https://git.example/"+mfRepo+"/actions/runs/2.") || !strings.Contains(fix.Objective, "check, attempt 2:\n\n```\nboom") {
		t.Fatalf("issue %q, objective %q", is[0].Body, fix.Objective)
	}
}

func TestARedRunWithAJobStillRunningWaitsForItBeforeTheCard(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	red := w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, "boom"), mfJob("image", "running", 1, ""))
	w.Polls(1)
	p, ok := w.Pause()
	if !ok || p.FixTask != "" || red.Jobs[0].Attempt != 1 || len(w.Issues()) != 0 {
		t.Fatalf("pause %+v (%v), attempt %d, %d issues; want the pause alone while a job runs", p, ok, red.Jobs[0].Attempt, len(w.Issues()))
	}
}

func TestAPauseThatCannotNameItsCardIsFiledAgain(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	w.Run("failure", w.Commit("two"), mfJob("check", "failure", 2, "boom"))
	failing := true
	w.Hook().onPauseQueue = func(p factoryd.QueuePause) error {
		if failing && p.FixTask != "" {
			return errors.New("store down")
		}
		return nil
	}
	w.Polls(1)
	if p, _ := w.Pause(); p.FixTask != "" {
		t.Fatalf("pause %+v names a card the store refused", p)
	}
	failing = false
	w.Polls(1)
	if p, _ := w.Pause(); p.FixTask == "" {
		t.Fatalf("pause %+v, want the card named on the next poll", p)
	}
}

func TestACardThatCannotBeFiledForARedMainIsFiledByTheNextPoll(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	w.Run("failure", w.Commit("two"), mfJob("check", "failure", 2, "boom"))
	h := w.Hook()
	h.onCreateTask = func(kernel.Task) error { return errors.New("store down") }
	w.Polls(1)
	if p, ok := w.Pause(); !ok || p.FixTask != "" {
		t.Fatalf("pause %+v (%v), want the pause alone", p, ok)
	}
	h.onCreateTask = nil
	w.Polls(1)
	if p, _ := w.Pause(); p.FixTask == "" {
		t.Fatalf("pause %+v, want the card named on the next poll", p)
	}
}
