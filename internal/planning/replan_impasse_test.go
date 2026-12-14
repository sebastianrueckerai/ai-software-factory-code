package planning_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// impasse is the world with c failed and s, its waiting dependent, queued: the dead card whose
// dependents would wait forever.
func replanImpasse(t *testing.T) *replanFx {
	t.Helper()
	x := replanWorld(t, "done", 2)
	x.setStatus("c", "failed")
	x.setStatus("s", "queued")
	return x
}

func TestImpassePassSendsAFailedCardWithLiveDependentsToItsPlanner(t *testing.T) {
	x := replanImpasse(t)
	x.runner.ImpassePass(context.Background())
	want := []factoryd.ReplanStep{{Origin: factoryd.ReplanCut, Card: "c", Work: "the card failed and its dependents wait on it", Stops: []string{"c"}, Revision: 2}}
	if got := x.steps("p"); len(got) != 1 || got[0].Origin != want[0].Origin || got[0].Card != "c" || got[0].Work != want[0].Work || !slices.Equal(got[0].Stops, want[0].Stops) {
		t.Fatalf("the plan's replan steps %+v, want the cut of c with the impasse's work", got)
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan", got)
	}
	if got := x.wf.reopened(); len(got) != 1 || got[0] != (replanReopen{ID: "p"}) {
		t.Fatalf("reopens %+v, want the plan's", got)
	}
	if n := len(x.lines("c", "impasse")); n != 1 {
		t.Fatalf("the child's impasse steps: %d, want 1", n)
	}
}

func TestImpassePassFiresOncePerCard(t *testing.T) {
	x := replanImpasse(t)
	x.runner.ImpassePass(context.Background())
	x.runner.ImpassePass(context.Background())
	if got := x.steps("p"); len(got) != 1 {
		t.Fatalf("the plan's replan steps after the second pass: %+v, want the first alone", got)
	}
	if got := x.wf.reopened(); len(got) != 1 {
		t.Fatalf("reopens after the second pass: %+v, want one", got)
	}
}

func TestImpassePassLeavesAFailureWithoutLiveDependentsAlone(t *testing.T) {
	x := replanImpasse(t)
	x.exec(`DELETE FROM task_deps WHERE task_id IN ('s', 'd')`)
	x.runner.ImpassePass(context.Background())
	if got := x.steps("p"); len(got) != 0 {
		t.Fatalf("the plan's replan steps %+v, want none", got)
	}
	if got := x.wf.reopened(); len(got) != 0 {
		t.Fatalf("reopens %+v, want none", got)
	}
	if n := len(x.lines("c", "impasse")); n != 0 {
		t.Fatalf("the child's impasse steps: %d, want none", n)
	}
}

// A plan's failed leaf, whose work nobody waits on, is a case at the human
// until retry or close: the impasse pass cuts nothing, the ask names the
// card and the two fitting answers, and the plan ends once its cards are
// done or closed.
func TestAPlansFailedLeafIsACaseAtTheHumanUntilRetryOrClose(t *testing.T) {
	ctx := context.Background()
	for _, answer := range []string{"retry", "close"} {
		t.Run(answer, func(t *testing.T) {
			x := replanBase(t)
			w := x.world
			w.f.Issue(repo, 1).Labels = append(w.f.Issue(repo, 1).Labels, "plan", "state/done")
			w.f.Issue(repo, 5).Labels = append(w.f.Issue(repo, 5).Labels, "agent", "state/failed")
			w.create(kernel.Task{ID: "p", Kind: "agent", Track: policy.TrackPlan, Source: "webhook", Repository: repo,
				IssueNumber: 1, Status: "done", BudgetEUR: 5})
			w.create(kernel.Task{ID: "c", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "p",
				Repository: repo, PlanKey: "links-api", IssueNumber: 5, Status: "failed",
				Objective: "Mind the links api\n\nIts card failed before it started."})
			if _, err := w.pg.AddPlanRevision(ctx, "p", json.RawMessage(`{"outline":["the next part"],"cards":[{"key":"links-api","role":"feature"}]}`), "sha-1"); err != nil {
				t.Fatal(err)
			}
			x.putTimeline("p", nil)
			x.putTimeline("c", nil)
			x.runner.ImpassePass(ctx)
			if got := x.steps("p"); len(got) != 0 {
				t.Fatalf("the plan's replan steps %+v, want no cut for a leaf nobody waits on", got)
			}
			x.runner.CriteriaPass(ctx)
			cases, err := w.pg.OpenCasesOf(ctx, "p")
			if err != nil {
				t.Fatal(err)
			}
			if len(cases) != 1 || cases[0].Kind != factoryd.CaseDependencyFailed || cases[0].StateKey != "c" ||
				cases[0].Status != factoryd.CaseOpen ||
				cases[0].Problem != "A card of this plan failed. Try it again, or end it so the plan goes on?" {
				t.Fatalf("the plan's cases %+v, want the failed card's ask at the human", cases)
			}
			switch answer {
			case "retry":
				if _, err := x.runner.RetryCard(ctx, "c", "ana"); err != nil {
					t.Fatal(err)
				}
				x.runner.CriteriaPass(ctx)
				if status := x.world.task("p").Status; status != "done" {
					t.Fatalf("the plan is %s while the replacement runs, want it done", status)
				}
				x.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, factoryd.RetryID("c"))
				x.runner.CriteriaPass(ctx)
				// the round the failed card blocked is complete, so the
				// sweep files the plan's next round instead of closing it
				if status := x.world.task("p").Status; status != "queued" {
					t.Fatalf("after the retry the plan is %s, want it requeued for its next round", status)
				}
				if got := x.steps("p"); len(got) != 1 || got[0].Origin != factoryd.ReplanRound {
					t.Fatalf("the plan's replan steps %+v, want its next round's", got)
				}
			case "close":
				if err := (&factoryd.Intake{Store: w.pg}).CloseCard(ctx, "c", "ana"); err != nil {
					t.Fatal(err)
				}
				x.runner.CriteriaPass(ctx)
				if status := x.world.task("p").Status; status != "closed" {
					t.Fatalf("after the close the plan is %s, want it closed", status)
				}
			}
			var state string
			if err := w.pg.DB().QueryRowContext(ctx, `SELECT status FROM cases WHERE task_id = 'p'`).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != factoryd.CaseWithdrawn {
				t.Fatalf("the case is %s, want it withdrawn", state)
			}
		})
	}
}
