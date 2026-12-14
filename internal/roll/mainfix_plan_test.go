package roll_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAPlansPauseOfTheQueueIsKeptAsItStoodAndListed(t *testing.T) {
	w := mfNewWorld(t)
	ctx := context.Background()
	since := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	plan := factoryd.QueuePause{Project: "sf/a", RunID: 7, SHA: "abc", Since: since, RevertTask: "t-rev", Plan: "plan-x", Reverts: []string{"t-1", "t-2"}}
	if wrote, err := w.S.PauseQueueForRevert(ctx, plan); err != nil || !wrote {
		t.Fatalf("plan pause: %v %v", wrote, err)
	}
	if wrote, err := w.S.PauseQueueForRevert(ctx, factoryd.QueuePause{Project: "sf/a", Plan: "plan-y", RevertTask: "t-other"}); err != nil || wrote {
		t.Fatalf("a second plan pause on the project wrote %v (%v), want it refused", wrote, err)
	}
	if wrote, err := w.S.PauseQueue(ctx, factoryd.QueuePause{Project: "sf/a", RunID: 99, SHA: "red", Since: since.Add(time.Hour), FixTask: "t-fix"}); err != nil || wrote {
		t.Fatalf("a red's pause on a plan's wrote %v (%v), want it left", wrote, err)
	}
	if wrote, err := w.S.PauseQueueForRevert(ctx, factoryd.QueuePause{Project: "sf/b", Plan: "plan-z", RevertTask: "t-b"}); err != nil || !wrote {
		t.Fatalf("plan pause of b: %v %v", wrote, err)
	}
	if wrote, err := w.S.PauseQueue(ctx, factoryd.QueuePause{Project: "sf/c", RunID: 3, SHA: "red", Since: since, FixTask: "t-fix"}); err != nil || !wrote {
		t.Fatalf("a red's pause on c: %v %v", wrote, err)
	}
	got, ok, err := w.S.QueuePause(ctx, "sf/a")
	if err != nil || !ok || got.RunID != 7 || got.SHA != "abc" || got.FixTask != "" || !got.Since.Equal(since) || got.Plan != "plan-x" || !slices.Equal(got.Reverts, []string{"t-1", "t-2"}) {
		t.Fatalf("pause of a %+v (%v, %v), want the plan's as it stood", got, ok, err)
	}
	plans, err := w.S.PlanQueuePauses(ctx)
	if err != nil || len(plans) != 2 || plans[0].Project != "sf/a" || plans[1].Project != "sf/b" || plans[1].Reverts != nil {
		t.Fatalf("plan pauses %+v (%v), want a and b but not the red's c", plans, err)
	}
	if err := w.S.ClearRevertPause(ctx, "sf/a", "t-wrong"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := w.S.QueuePause(ctx, "sf/a"); !ok {
		t.Fatal("a pause of another revert was cleared")
	}
	if err := w.S.ClearRevertPause(ctx, "sf/a", "t-rev"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := w.S.QueuePause(ctx, "sf/a"); ok {
		t.Fatal("the pause of the revert stands after its clear")
	}
}

func TestARedMainFilesNothingWhileAPlanPausesTheQueue(t *testing.T) {
	for _, c := range []struct {
		name string
		hide bool
	}{
		{"the plan's pause is read", false},
		{"the plan's pause comes after the read", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := mfNewWorld(t)
			w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
			red := w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, "boom"))
			if _, err := w.S.PauseQueueForRevert(context.Background(), factoryd.QueuePause{Project: mfRepo, RunID: 1, SHA: "x", Since: time.Now(), RevertTask: "t-rev", Plan: "plan-x"}); err != nil {
				t.Fatal(err)
			}
			if c.hide {
				reads := 0
				w.Hook().onQueuePause = func() (bool, error) { reads++; return reads == 1, nil }
			}
			w.Polls(2)
			p, _ := w.Pause()
			if p.Plan != "plan-x" || p.FixTask != "" || red.Jobs[0].Attempt != 1 || len(w.Issues()) != 0 {
				t.Fatalf("pause %+v, attempt %d, %d issues; want the plan's pause alone and nothing filed", p, red.Jobs[0].Attempt, len(w.Issues()))
			}
		})
	}
}

func TestAGreenMainLeavesAPlansPauseToThePlan(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	if _, err := w.S.PauseQueueForRevert(context.Background(), factoryd.QueuePause{Project: mfRepo, RunID: 1, SHA: "x", Since: time.Now(), RevertTask: "t-rev", Plan: "plan-x"}); err != nil {
		t.Fatal(err)
	}
	w.Polls(1)
	if _, ok := w.Pause(); !ok {
		t.Fatal("main's green ended a plan's pause")
	}
}

func TestAQuietMainAndAYoungRedChangeNothing(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("running", w.Commit("one"), mfJob("check", "running", 1, ""))
	w.Polls(1)
	if _, ok := w.Pause(); ok || len(w.Issues()) != 0 {
		t.Fatalf("a main with only a running run paused or filed (%d issues)", len(w.Issues()))
	}
	red := w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "running"})
	w.PauseOf(red, red.CommitSHA, time.Now().Add(-time.Minute), fix.ID, "")
	w.Polls(2)
	if p, _ := w.Pause(); p.RevertTask != "" || len(w.Pulls()) != 0 || w.Issue(fix.IssueNumber).State != "open" {
		t.Fatalf("pause %+v, %d pull requests: a red inside its bound waits for the fix", p, len(w.Pulls()))
	}
}

func TestACancelledRunPausesOnlyForAPauseWithoutACard(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	cancelled := w.Run("cancelled", w.Commit("two"), mfJob("check", "cancelled", 1, "stopped"))
	w.Polls(1)
	if _, ok := w.Pause(); ok {
		t.Fatal("a cancelled run alone paused the queue")
	}
	w.PauseOf(cancelled, cancelled.CommitSHA, time.Now(), "", "")
	w.Polls(1)
	if cancelled.Jobs[0].Attempt != 2 {
		t.Fatalf("attempt %d: the pause on the cancelled run itself with no card is worked as a red", cancelled.Jobs[0].Attempt)
	}
}

func TestAStoreThatFailsLeavesThePauseForTheNextPoll(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, "boom"))
	w.Hook().onQueuePause = func() (bool, error) { return false, errors.New("store down") }
	w.Polls(1)
	if _, ok := w.Pause(); ok {
		t.Fatal("a red paused while the store could not read the pause")
	}
}
