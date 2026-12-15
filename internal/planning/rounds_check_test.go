package planning_test

import (
	"context"

	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A plan whose round is done and whose outline still holds parts goes
// back to its planner for the next round, its counters at zero and its
// workflow reopened. A second pass does nothing.
func TestCriteriaPassStartsTheNextRound(t *testing.T) {
	w := roundsDoneWorld(t)
	for pass := 1; pass <= 2; pass++ {
		w.runner.CriteriaPass(context.Background())
		if got := w.roundsReplans(); !slices.Equal(got, []string{roundsRoundTwoStep}) {
			t.Fatalf("pass %d: replan steps %q, want %q", pass, got, roundsRoundTwoStep)
		}
		if p := w.task("t-plan"); p.Status != "queued" || p.Usage != (kernel.TaskUsage{}) || p.FinishedAt != nil {
			t.Fatalf("pass %d: plan %s with usage %+v, finished %v; want queued with none", pass, p.Status, p.Usage, p.FinishedAt)
		}
		if got := w.roundsReopens(); !slices.Equal(got, []string{"t-plan reopen "}) {
			t.Fatalf("pass %d: reopens %q, want t-plan's alone", pass, got)
		}
	}
	if is := w.f.Issue(repo, 1); is.State != "open" {
		t.Fatalf("the plan's issue %s, want left open as it was", is.State)
	}
}
