package planning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/monitor"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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
	want := []plans.ReplanStep{{Origin: kernel.ReplanCut, Card: "c", Work: "the card failed and its dependents wait on it", Stops: []string{"c"}, Revision: 2}}
	if got := x.steps("p"); len(got) != 1 || got[0].Origin != want[0].Origin || got[0].Card != "c" || got[0].Work != want[0].Work || !slices.Equal(got[0].Stops, want[0].Stops) {
		t.Fatalf("the plan's replan steps %+v, want the cut of c with the impasse's work", got)
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan", got)
	}
	if got := x.wf.reopened(); len(got) != 1 || got[0] != (replanReopen{ID: "p"}) {
		t.Fatalf("reopens %+v, want the plan's", got)
	}
	if n := len(x.stepsOf("c", "impasse")); n != 1 {
		t.Fatalf("the child's impasse steps: %d, want 1", n)
	}
}

// A failed plan has no planner above it: the impasse pass opens one case
// on the plan, keyed by the plan, whether or not a card waits on it, and
// its rung 0 starts the plan's last step again, once. Failed again, the
// plan's case waits for an answer: one case, however often the pass runs.
func TestAFailedPlanOpensOneCaseThatStartsItsLastStepAgain(t *testing.T) {
	for _, waits := range []bool{true, false} {
		t.Run(fmt.Sprintf("a card waits %v", waits), func(t *testing.T) {
			ctx := context.Background()
			x := replanWorld(t, "failed", 1)
			x.setStatus("s", "queued")
			if waits {
				if err := x.pg.AddTaskDeps(ctx, "s", []string{"p"}); err != nil {
					t.Fatal(err)
				}
			}
			fail := func() {
				x.setStatus("p", "failed")
				if err := x.tl.Append(ctx, "p", "final", map[string]any{"state": "failed", "reason": "request plan: forgejo GET: the answer is longer than its read limit"}); err != nil {
					t.Fatal(err)
				}
			}
			fail()
			x.runner.ImpassePass(ctx)
			if got := x.wf.reopened(); len(got) != 1 || got[0].ID != "p" || x.world.task("p").Status != "queued" {
				t.Fatalf("reopens %+v, plan %s; want the plan reopened, queued", got, x.world.task("p").Status)
			}
			if got := x.stepsOf("p", plans.StepPlanRetried); len(got) != 1 || got[0]["request"] != true {
				t.Fatalf("the plan's retries %v, want one that requests its revision", got)
			}
			all, err := x.pg.CasesOf(ctx, "p")
			if err != nil || len(all) != 1 || all[0].Kind != casekinds.CaseDependencyFailed || all[0].StateKey != "p" || all[0].Status != cases.CaseResolved {
				t.Fatalf("the plan's cases %+v, %v; want its own case, resolved by the retry", all, err)
			}
			fail()
			x.runner.ImpassePass(ctx)
			x.runner.ImpassePass(ctx)
			open, err := x.pg.OpenCasesOf(ctx, "p")
			if err != nil || len(open) != 1 || open[0].StateKey != "p" ||
				open[0].Problem != "This plan failed. Start its last step again, or end the plan?" {
				t.Fatalf("the plan's open cases %+v, %v; want its one case asking", open, err)
			}
			if all, err := x.pg.CasesOf(ctx, "p"); err != nil || len(all) != 2 {
				t.Fatalf("the plan's cases %+v, %v; want the resolved one and the open one", all, err)
			}
			if got := x.wf.reopened(); len(got) != 1 {
				t.Fatalf("reopens %+v, want no second retry by rung 0", got)
			}
		})
	}
}

// A plan that ended, or whose close stands while its card still reads
// failed, gets no case from the impasse pass.
func TestAnEndedOrClosedPlanGetsNoImpasseCase(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		closed       bool
	}{
		{"done", "done", false},
		{"closed", "closed", false},
		{"failed and closed", "failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			x := replanWorld(t, tc.status, 1)
			if tc.closed {
				x.closePlan("p")
			}
			x.runner.ImpassePass(ctx)
			if all, err := x.pg.CasesOf(ctx, "p"); err != nil || len(all) != 0 {
				t.Fatalf("the plan's cases %+v, %v; want none", all, err)
			}
			if got := x.wf.reopened(); len(got) != 0 {
				t.Fatalf("reopens %+v, want none", got)
			}
		})
	}
}

// A failed card no live card waits on needs nothing of the impasse pass,
// so the pass reads none of its timeline.
func TestTheImpassePassReadsNoTimelineOfAFailedCardNothingWaitsOn(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.setStatus("c", "failed")
	x.setStatus("s", "done")
	x.setStatus("d", "closed")
	before := len(x.s3.Requests())
	x.runner.ImpassePass(context.Background())
	if got := x.s3.Requests()[before:]; len(got) != 0 {
		t.Fatalf("the pass sent %d object store requests, the first %s %s; want none", len(got), got[0].Method, got[0].Key)
	}
	if n := len(x.stepsOf("c", "impasse")); n != 0 {
		t.Fatalf("the card's impasse steps: %d, want none", n)
	}
}

// A plan's failed leaf, whose work nobody waits on, is a case at the human
// until retry or close: the impasse pass cuts nothing, the ask names the
// card and the two fitting answers, and the plan ends once its cards are
// done or closed: plan_closed stands and the card stays done, as every
// close factoryd makes of a finished plan leaves it. Its other card merged,
// so the plan holds production and the sweep reads it.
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
			w.create(kernel.Task{ID: "c", Kind: "agent", Track: policy.TrackDirect, Source: kernel.SourcePlan, Parent: "p",
				Repository: repo, PlanKey: "links-api", IssueNumber: 5, Status: "failed",
				Objective: "Mind the links api\n\nIts card failed before it started."})
			w.create(kernel.Task{ID: "d", Kind: "agent", Track: policy.TrackDirect, Source: kernel.SourcePlan, Parent: "p",
				Repository: repo, PlanKey: "redirects", IssueNumber: 6, Status: "done", Objective: "Redirects\n\nServe the redirects."})
			if err := w.pg.SetTaskMergeCommit(ctx, "d", "m-d"); err != nil {
				t.Fatal(err)
			}
			if _, err := w.pg.AddPlanRevision(ctx, "p", json.RawMessage(`{"cards":[{"key":"links-api","role":"feature"},{"key":"redirects","role":"feature"}]}`), "sha-1"); err != nil {
				t.Fatal(err)
			}
			x.putTimeline("p", "")
			x.putTimeline("c", "")
			x.runner.ImpassePass(ctx)
			if got := x.steps("p"); len(got) != 0 {
				t.Fatalf("the plan's replan steps %+v, want no cut for a leaf nobody waits on", got)
			}
			x.runner.CriteriaPass(ctx)
			open, err := w.pg.OpenCasesOf(ctx, "p")
			if err != nil {
				t.Fatal(err)
			}
			if len(open) != 1 || open[0].Kind != casekinds.CaseDependencyFailed || open[0].StateKey != "c" ||
				open[0].Status != cases.CaseOpen ||
				open[0].Problem != "A card of this plan failed. Try it again, or end it so the plan goes on?" {
				t.Fatalf("the plan's cases %+v, want the failed card's ask at the human", open)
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
				x.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, plans.RetryID("c"))
				x.runner.CriteriaPass(ctx)
				if got := x.steps("p"); len(got) != 0 {
					t.Fatalf("the plan's replan steps %+v, want none: no stage is ahead", got)
				}
			case "close":
				if err := (&intake.Intake{Store: w.pg}).CloseCard(ctx, "c", "ana"); err != nil {
					t.Fatal(err)
				}
				x.runner.CriteriaPass(ctx)
			}
			if _, closed, err := w.pg.PlanClosed(ctx, "p"); err != nil || !closed || x.world.task("p").Status != "done" {
				t.Fatalf("after the %s the plan is %s, closed %v (%v); want plan_closed on a done card", answer, x.world.task("p").Status, closed, err)
			}
			var state string
			if err := w.pg.DB().QueryRowContext(ctx, `SELECT status FROM cases WHERE task_id = 'p'`).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != cases.CaseWithdrawn {
				t.Fatalf("the case is %s, want it withdrawn", state)
			}
		})
	}
}

// failedCardPlan is done plan p without criteria, whose one card c failed.
func failedCardPlan(t *testing.T) *replanFx {
	t.Helper()
	ctx := context.Background()
	x := replanBase(t)
	w := x.world
	w.f.Issue(repo, 1).Labels = append(w.f.Issue(repo, 1).Labels, "plan", "state/done")
	w.f.Issue(repo, 5).Labels = append(w.f.Issue(repo, 5).Labels, "agent", "state/failed")
	w.create(kernel.Task{ID: "p", Kind: "agent", Track: policy.TrackPlan, Source: "webhook", Repository: repo,
		IssueNumber: 1, Status: "done", BudgetEUR: 5})
	w.create(kernel.Task{ID: "c", Kind: "agent", Track: policy.TrackDirect, Source: kernel.SourcePlan, Parent: "p",
		Repository: repo, PlanKey: "links-api", IssueNumber: 5, Status: "failed",
		Objective: "Mind the links api\n\nIts card failed before it started."})
	if _, err := w.pg.AddPlanRevision(ctx, "p", json.RawMessage(`{"cards":[{"key":"links-api","role":"feature"}]}`), "sha-1"); err != nil {
		t.Fatal(err)
	}
	x.putTimeline("p", "")
	x.putTimeline("c", "")
	return x
}

// A plan without criteria whose one card failed and none merged is read by
// the sweep all the same: its failed card is a case at the human.
func TestAFailedCardOfAPlanWithoutCriteriaOrMergeIsACase(t *testing.T) {
	ctx := context.Background()
	x := failedCardPlan(t)
	w := x.world
	x.runner.CriteriaPass(ctx)
	open, err := w.pg.OpenCasesOf(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].Kind != casekinds.CaseDependencyFailed || open[0].StateKey != "c" ||
		open[0].Problem != "A card of this plan failed. Try it again, or end it so the plan goes on?" {
		t.Fatalf("the plan's cases %+v, want the failed card's ask at the human", open)
	}
}

// The store fails after the plan's case on its failed card opened and before
// a rung has it. The close check finds the case asked and leaves it, so the
// case keeps a wake, and the case-wake pass brings it to its judge.
func TestAPlansCaseWhoseTripFailedAfterItOpenedReachesItsJudge(t *testing.T) {
	ctx := t.Context()
	x := failedCardPlan(t)
	w := x.world
	x.exec(`CREATE FUNCTION no_step() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'down'; END $$`)
	x.exec(`CREATE TRIGGER no_step BEFORE INSERT ON case_steps FOR EACH ROW EXECUTE FUNCTION no_step()`)
	t.Cleanup(func() { x.exec(`DROP FUNCTION IF EXISTS no_step CASCADE`) })
	x.runner.CriteriaPass(ctx)
	x.exec(`DROP FUNCTION no_step CASCADE`)
	x.runner.CriteriaPass(ctx)
	theCase := func() (cases.Case, int) {
		t.Helper()
		open, err := w.pg.OpenCasesOf(ctx, "p")
		if err != nil || len(open) != 1 {
			t.Fatalf("the plan's cases %+v, %v; want one", open, err)
		}
		steps, err := w.pg.CaseSteps(ctx, open[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		return open[0], len(steps)
	}
	if c, steps := theCase(); c.Status != cases.CaseOpen || c.OwnerRung != 0 || steps != 0 {
		t.Fatalf("the case is %s at rung %d with %d steps, want it open with no rung at work", c.Status, c.OwnerRung, steps)
	}
	m := &monitor.Monitor{Store: w.pg, Runner: x.runner, Now: func() time.Time { return time.Now().Add(2 * time.Minute) }}
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	if c, steps := theCase(); c.Status != cases.CaseAtHuman && c.OwnerRung == 0 || steps == 0 {
		t.Fatalf("the case is %s at rung %d with %d steps, want a rung or the human to have it", c.Status, c.OwnerRung, steps)
	}
}
