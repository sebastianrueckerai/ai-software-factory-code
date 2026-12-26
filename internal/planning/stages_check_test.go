package planning_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A plan of one stage whose cards merged has no stage ahead: the criteria
// pass starts no stage turn, the plan card stays done and its workflow is
// not reopened, pass after pass.
func TestAPlanOfOneStageStartsNoStageTurn(t *testing.T) {
	w := stagesDoneWorld(t)
	for pass := 1; pass <= 2; pass++ {
		w.runner.CriteriaPass(context.Background())
		if got := w.stagesReplans(); len(got) != 0 {
			t.Fatalf("pass %d: replan steps %q, want none", pass, got)
		}
		if p := w.task("t-plan"); p.Status != "done" {
			t.Fatalf("pass %d: plan %s, want done", pass, p.Status)
		}
		if got := w.stagesReopens(); len(got) != 0 {
			t.Fatalf("pass %d: reopens %q, want none", pass, got)
		}
	}
}

// The end of a plan's card starts the criteria pass at once, which finds
// the end of its stage; the end of a card of no plan starts none.
func TestTheEndOfAPlansCardWakesTheCriteriaPass(t *testing.T) {
	w := stagesWorld(t)
	w.withCompletion()
	var woken []string
	w.runner.WakePass = func(name string) { woken = append(woken, name) }
	w.stagesCardTask("foundation", 10, "running", "")
	w.create(kernel.Task{ID: "t-lone", Kind: "agent", Track: policy.TrackDirect, Repository: repo, IssueNumber: 11, Status: "running", BudgetEUR: 2, Objective: "Alone."})
	for _, c := range []struct {
		id   string
		want []string
	}{{"t-lone", nil}, {"t-foundation", []string{factoryd.PassCriteria}}} {
		if err := w.activity(stepnames.ActivityFinish, nil, c.id, "done", "merged"); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(woken, c.want) {
			t.Fatalf("passes woken after the end of %s: %q, want %q", c.id, woken, c.want)
		}
	}
}
