package planning_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// stageCards are plan id's cards by key.
func (w *world) stageCards(id string) map[string]kernel.Task {
	w.t.Helper()
	cards, err := w.pg.PlanCards(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]kernel.Task{}
	for _, c := range cards {
		out[c.PlanKey] = c
	}
	return out
}

// A confirmed stage's cards file on the stage's branch, a retry stays there, and the last card alone
// merges into main. Its merge brings the work of every card of the stage to main with one commit.
func TestAStagesCardsFileOnItsBranchAndLandWithItsLastCard(t *testing.T) {
	w := newWorld(t)
	w.withCompletion()
	p := w.newPlanTask("alice")
	n := p.store(testPlan())
	w.confirmSpec(p.id, n)
	w.mustRequest(p.id, n)
	branch := "stage-" + p.id + "-r1"
	cards := w.stageCards(p.id)
	if len(cards) != len(testPlan().Cards) {
		t.Fatalf("%d cards filed, want %d", len(cards), len(testPlan().Cards))
	}
	for key, c := range cards {
		into := branch
		if key == "integration" {
			into = "main"
		}
		if c.BaseBranch() != branch || c.MergesInto() != into {
			t.Errorf("card %s starts at %s and merges into %s, want %s and %s", key, c.BaseBranch(), c.MergesInto(), branch, into)
		}
	}
	w.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, cards["links-api"].ID)
	if _, err := w.runner.RetryCard(t.Context(), cards["links-api"].ID, "alice"); err != nil {
		t.Fatal(err)
	}
	retry := w.task(plans.RetryID(cards["links-api"].ID))
	if retry.BaseBranch() != branch || retry.Integration {
		t.Errorf("the retry starts at %s, integration %t; want %s and false", retry.BaseBranch(), retry.Integration, branch)
	}
	for _, id := range []string{cards["foundation"].ID, retry.ID, cards["redirects"].ID} {
		w.exec(`UPDATE tasks SET status = 'merged', merge_commit = 'on-the-branch', pr_number = 5, finished_at = now() WHERE id = $1`, id)
	}
	last := cards["integration"].ID
	w.exec(`UPDATE tasks SET status = 'in-review', merge_commit = 'the-stages-merge', pr_number = 9 WHERE id = $1`, last)
	if err := w.activity(stepnames.ActivityFinish, nil, last, "done", "merged"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{cards["foundation"].ID, retry.ID, cards["redirects"].ID, last} {
		if c := w.task(id); c.OffMain() || c.MergeCommit != "the-stages-merge" || c.Status != w.task(last).Status {
			t.Errorf("card %s is %s on %s by %s; want it on main by the stage's merge, as the last card", c.PlanKey, c.Status, c.BaseBranch(), c.MergeCommit)
		}
	}
	if _, open, err := w.pg.StageBranch(t.Context(), p.id); err != nil || open {
		t.Errorf("the stage's branch is still open: %t, %v", open, err)
	}
}
