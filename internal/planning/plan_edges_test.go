package planning_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func (w *world) planCard(id, status, key string, issue int64, kind string, deps ...string) {
	w.t.Helper()
	w.create(kernel.Task{ID: id, Kind: kind, Status: status, Track: policy.TrackDirect, Repository: repo, IssueNumber: issue,
		PlanKey: key, Source: factoryd.SourcePlan, Parent: "t-plan", BudgetEUR: 1})
	if len(deps) > 0 {
		if err := w.pg.AddTaskDeps(context.Background(), id, deps); err != nil {
			w.t.Fatal(err)
		}
	}
}

// A card that takes another's place in a plan takes its key, its dependencies and its
// dependents in one write, so no waiting card is left on a card that no longer works the
// plan: a successor of a running card, and an agent card handed a human card's place.
func TestACardInAPlansPlaceTakesItsKeyAndItsEdges(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: repo, IssueNumber: 1, Source: factoryd.SourceWebhook, BudgetEUR: 1})
	w.planCard("t-f", "done", "foundation", 4, "agent")
	w.planCard("t-a", "running", "links", 5, "agent", "t-f")
	w.planCard("t-h", "waiting-human", "approval", 6, "human", "t-f")
	w.planCard("t-b", "waiting-deps", "redirects", 7, "agent", "t-a", "t-h")

	succ := kernel.Task{ID: factoryd.SuccessorID("t-a"), Status: "queued", Track: policy.TrackDirect, BudgetEUR: 1, Repository: repo, Kind: "agent",
		Source: factoryd.SourceSuccessor, Parent: "t-plan", PlanKey: "links", PlanRevision: 2}
	if err := w.pg.CreateSuccessor(ctx, "t-a", succ); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.SetTaskIssue(ctx, succ.ID, 9); err != nil {
		t.Fatal(err)
	}
	if got, err := w.pg.Dependencies(ctx, succ.ID); err != nil || !slices.Equal(got, []factoryd.Dependency{{TaskID: "t-f", Issue: 4, Key: "foundation", Status: "done"}}) {
		t.Fatalf("the successor depends on %+v, %v; want foundation", got, err)
	}
	if got, err := w.pg.OpenDependencies(ctx, "t-b"); err != nil || !slices.ContainsFunc(got, func(d factoryd.Dependency) bool { return d.TaskID == succ.ID && d.Issue == 9 }) || slices.ContainsFunc(got, func(d factoryd.Dependency) bool { return d.TaskID == "t-a" }) {
		t.Fatalf("t-b waits on %+v, %v; want the successor #9 in place of t-a", got, err)
	}
	if got, err := w.pg.Dependents(ctx, "t-a"); err != nil || len(got) != 0 {
		t.Fatalf("t-a keeps the dependents %+v, %v; want none", got, err)
	}
	if a := w.task("t-a"); a.Status != "running" || a.PlanKey != "links" {
		t.Fatalf("t-a is %s with key %q; want it left running with its own key", a.Status, a.PlanKey)
	}
	if err := w.pg.CreateSuccessor(ctx, "t-a", succ); err == nil {
		t.Fatal("a second insert of the successor's id passed")
	}

	agent := kernel.Task{ID: "t-ha", Status: "queued", Kind: "agent", Track: policy.TrackDirect, BudgetEUR: 1, Repository: repo, IssueNumber: 10,
		Source: factoryd.SourcePlan, Parent: "t-plan", PlanKey: "approval"}
	if ok, err := w.pg.ReplaceCard(ctx, "t-h", "failed", agent); ok || err != nil {
		t.Fatalf("a retry's replace of a card waiting on a human = %v, %v; want refused", ok, err)
	}
	if ok, err := w.pg.ReplaceCard(ctx, "t-h", "waiting-human", agent); !ok || err != nil {
		t.Fatalf("the hand-over = %v, %v; want done", ok, err)
	}
	if h := w.task("t-h"); h.PlanKey != "" {
		t.Fatalf("t-h keeps the key %q; want none", h.PlanKey)
	}
	if got, err := w.pg.OpenDependencies(ctx, "t-b"); err != nil || !slices.ContainsFunc(got, func(d factoryd.Dependency) bool { return d.TaskID == "t-ha" }) || slices.ContainsFunc(got, func(d factoryd.Dependency) bool { return d.TaskID == "t-h" }) {
		t.Fatalf("t-b waits on %+v, %v; want the agent card in the human card's place", got, err)
	}
}

// A card's plan revision is stamped once: the revision its work
// runs against stays what it was, a prover's stamp follows its round, and an amended brief
// replaces the stored one.
func TestACardsPlanRevisionIsPinnedOnceStampedAndItsBriefIsAmended(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: repo, IssueNumber: 1, Source: factoryd.SourceWebhook, BudgetEUR: 1})
	w.planCard("t-fresh", "queued", "redirects", 3, "agent")
	w.create(kernel.Task{ID: "t-prover", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Repository: repo, IssueNumber: 4, Source: factoryd.SourceProver, Parent: "t-plan", BudgetEUR: 1})
	stamp := func(id string, rev int) int {
		t.Helper()
		if err := w.pg.SetTaskPlanRevision(ctx, id, rev); err != nil {
			t.Fatal(err)
		}
		return w.task(id).PlanRevision
	}
	if got := stamp("t-fresh", 3); got != 3 {
		t.Fatalf("the first stamp = %d, want 3", got)
	}
	if got := stamp("t-fresh", 4); got != 3 {
		t.Fatalf("a second stamp moved the card to %d, want it pinned at 3", got)
	}
	for _, round := range []int{1, 2} {
		if got := stamp("t-prover", round); got != round {
			t.Fatalf("the prover's stamp = %d, want its round %d", got, round)
		}
	}
	if err := w.pg.UpdatePlanCardBrief(ctx, "t-fresh", kernel.Task{Objective: "Redirects\n\nThe amended brief.", Image: "browser", Rung: factoryd.RungFrontier}); err != nil {
		t.Fatal(err)
	}
	if got := w.task("t-fresh"); got.Objective != "Redirects\n\nThe amended brief." || got.Image != "browser" || got.Rung != factoryd.RungFrontier {
		t.Fatalf("the brief = %q, image %q, rung %q; want the amended one", got.Objective, got.Image, got.Rung)
	}
}
