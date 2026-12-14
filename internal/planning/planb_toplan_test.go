package planning_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// planbDirect files a running direct card by ana and a run of its workflow
// whose coding sessions end without a push after took each, counted in coded.
func (w *world) planbDirect(store factoryd.Store, took time.Duration, coded *atomic.Int32) (*planbRun, kernel.Task) {
	w.t.Helper()
	card := w.planbCard(kernel.Task{ID: "t-card", Status: "running", Track: "direct", Author: "ana", Objective: "Too big\n\nDo it all."})
	w.planbEarlier(card.ID)
	r := w.planbRunOver(card.ID, store)
	r.env.OnActivity(factoryd.ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(context.Context, factoryd.SessionInput) (factoryd.SessionResult, error) {
			coded.Add(1)
			return factoryd.SessionResult{Outcome: factoryd.OutcomeNoPush, SessionID: "s1", Summary: "no changes to push"}, nil
		}).After(took)
	return r, card
}

var planbTooBig = factoryd.TaskSignal{Author: "ana", Body: "too big"}

// planbSwitched checks that card t-card went plan-track: no more coding
// sessions than coded, one planner session, the plan's four cards filed, its
// issue labelled plan and the to_plan step on its timeline.
func planbSwitched(t *testing.T, w *world, r *planbRun, coded *atomic.Int32, wantCoded int32) {
	t.Helper()
	got := w.task("t-card")
	if got.Track != "plan" || got.Status != "done" || got.Usage.Attempts != 1 {
		t.Errorf("card %s %s with %d attempts, want plan done 1: the planner's session alone is counted", got.Track, got.Status, got.Usage.Attempts)
	}
	if coded.Load() != wantCoded || len(r.sessions) != 1 || len(r.sessions[0].Findings) != 0 {
		t.Errorf("coding sessions %d, planner sessions %+v; want %d coding and one planner session with no findings", coded.Load(), r.sessions, wantCoded)
	}
	cards, err := w.pg.PlanCards(context.Background(), "t-card")
	if err != nil || len(cards) != 4 {
		t.Errorf("plan cards %d (%v), want the plan's 4", len(cards), err)
	}
	if labels := w.f.Issue(repo, got.IssueNumber).Labels; !slices.Contains(labels, factoryd.LabelPlan) || slices.Contains(labels, factoryd.LabelAgent) {
		t.Errorf("issue labels %v, want plan in place of agent", labels)
	}
	if got := w.planbFinal("t-card"); got != "done: plan revision 2 filed 4 cards" {
		t.Errorf("final %q, want the plan's revision 2 filed with 4 cards", got)
	}
	steps := w.planbSteps("t-card", "to_plan")
	if len(steps) != 1 || steps[0]["reason"] != "too big" {
		t.Errorf("to_plan steps %v, want one with the reason too big", steps)
	}
}

// A direct card that gets to_plan before its first session turns
// plan-track as it runs and runs the plan loop: no coding session, one
// planner session, whose clean revision files its cards.
func TestBecomePlanSwitchesADirectCardOnTheSignalBeforeItsFirstSession(t *testing.T) {
	w := newWorld(t)
	var coded atomic.Int32
	r, _ := w.planbDirect(w.pg, 10*time.Minute, &coded)
	r.planner(5*time.Minute, r.planbStores(testPlan()))
	r.signalAfter(0, factoryd.SignalToPlan, planbTooBig)
	if final := r.run(); final != "done" {
		t.Fatalf("final %q, want done", final)
	}
	planbSwitched(t, w, r, &coded, 0)
}

// A direct card that gets to_plan between two sessions switches before the
// second: the session that ended without a push stays the only coding one.
func TestBecomePlanSwitchesADirectCardBetweenSessions(t *testing.T) {
	w := newWorld(t)
	var coded atomic.Int32
	r, _ := w.planbDirect(w.pg, 10*time.Minute, &coded)
	r.planner(5*time.Minute, r.planbStores(testPlan()))
	r.signalAfter(5*time.Minute, factoryd.SignalToPlan, planbTooBig)
	if final := r.run(); final != "done" {
		t.Fatalf("final %q, want done", final)
	}
	planbSwitched(t, w, r, &coded, 1)
}

// A refused switch is recorded with its reason and the direct card runs on:
// its session, no planner.
func TestBecomePlanRefusesAMergedCardAndItKeepsRunning(t *testing.T) {
	w := newWorld(t)
	var coded atomic.Int32
	r, card := w.planbDirect(w.pg, 10*time.Minute, &coded)
	if _, err := w.pg.DB().Exec(`UPDATE tasks SET merge_commit = 'abc123' WHERE id = $1`, card.ID); err != nil {
		t.Fatal(err)
	}
	r.planner(5*time.Minute, r.planbStores(testPlan()))
	r.signalAfter(30*time.Second, factoryd.SignalToPlan, planbTooBig)
	r.signalAfter(40*time.Minute, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "ana"})
	r.run()
	want := "Card #1 merged, so its work is on main: file a new card for what is still missing."
	steps := w.planbSteps(card.ID, "to_plan_refused")
	if len(steps) != 1 || steps[0]["reason"] != want {
		t.Errorf("to_plan_refused steps %v, want one with %q", steps, want)
	}
	if got := w.task(card.ID); got.Track != "direct" || coded.Load() < 1 || len(r.sessions) != 0 {
		t.Errorf("card on %s, %d coding sessions, %d planner sessions; want it direct, coding on, no planner", got.Track, coded.Load(), len(r.sessions))
	}
}

// planbSwitchFails is a store whose switch to the plan track fails for good.
type planbSwitchFails struct{ *factoryd.PGStore }

func (planbSwitchFails) SwitchToPlan(context.Context, string, []string) (bool, error) {
	return false, temporal.NewNonRetryableApplicationError("the database is gone", "terminal", nil)
}

// A BecomePlan that fails for good ends the task failed with its error.
func TestBecomePlanFailingForGoodFailsTheTask(t *testing.T) {
	w := newWorld(t)
	var coded atomic.Int32
	r, card := w.planbDirect(planbSwitchFails{w.pg}, 10*time.Minute, &coded)
	r.planner(5*time.Minute, r.planbStores(testPlan()))
	r.signalAfter(30*time.Second, factoryd.SignalToPlan, planbTooBig)
	if final := r.run(); final != "failed" {
		t.Fatalf("final %q, want failed", final)
	}
	if got := w.planbFinal(card.ID); got != "failed: become plan: the database is gone" {
		t.Errorf("final %q, want it to carry the activity's error", got)
	}
	if got := w.task(card.ID); got.Status != "failed" || got.Track != "direct" || len(r.sessions) != 0 {
		t.Errorf("card %s on %s, %d planner sessions; want failed, still direct, none", got.Status, got.Track, len(r.sessions))
	}
}
