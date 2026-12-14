package planning_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// A round whose card was cut into a successor is over once the successor
// is done: the pass waits while it runs, then starts round 2.
func TestCriteriaPassFollowsACardsSuccessor(t *testing.T) {
	w := roundsDoneWorld(t)
	w.roundsSet("t-links-api", "failed")
	succ := factoryd.SuccessorID("t-links-api")
	if err := w.pg.CreateSuccessor(context.Background(), "t-links-api", kernel.Task{ID: succ, Kind: "agent", Track: "direct", Repository: repo, SHA: "abc123",
		Parent: "t-plan", Source: factoryd.SourceSuccessor, PlanKey: "links-api", PlanRevision: 1, IssueNumber: 21, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	w.runner.CriteriaPass(context.Background())
	if got := w.roundsReplans(); len(got) != 0 {
		t.Fatalf("while the successor runs: replan steps %q, want none", got)
	}
	w.roundsSet(succ, "done")
	w.runner.CriteriaPass(context.Background())
	if got := w.roundsReplans(); !slices.Equal(got, []string{roundsRoundTwoStep}) {
		t.Fatalf("after the successor is done: replan steps %q, want %q", got, roundsRoundTwoStep)
	}
}

const roundsPlanClosedComment = "The plan card was closed, so the plan is closed. Its merged cards stay on main."

// roundsComments are the bodies of the comments on the plan's issue.
func (w *world) roundsComments() []string {
	var out []string
	for _, c := range w.f.Issue(repo, 1).Comments {
		out = append(out, c.Body)
	}
	return out
}

// A plan whose issue a writer closed when its next round would start ends
// closed, though the webhook did not end it. Nothing starts, the issue
// stays closed, and the close check closes the group once.
func TestCriteriaPassEndsAPlanWhoseIssueIsClosed(t *testing.T) {
	for _, written := range []bool{false, true} {
		w := roundsDoneWorld(t)
		w.f.Close(repo, 1, "sebastian")
		if written {
			w.roundsAsk(map[string]any{"origin": factoryd.ReplanRound, "revision": 1, "round": 2})
		}
		before := len(w.roundsReplans())
		for pass := 0; pass < 2; pass++ {
			w.runner.CriteriaPass(context.Background())
		}
		if p := w.task("t-plan"); p.Status != "closed" || len(w.roundsReplans()) != before || len(w.roundsReopens()) != 0 || w.f.Issue(repo, 1).State != "closed" {
			t.Fatalf("step written %t: plan %s, replan steps %d, reopens %q, issue %s; want closed, %d, none, closed",
				written, p.Status, len(w.roundsReplans()), w.roundsReopens(), w.f.Issue(repo, 1).State, before)
		}
		if n, got := len(w.roundsSteps("plan_closed")), w.roundsComments(); n != 1 || !slices.Equal(got, []string{roundsPlanClosedComment}) {
			t.Fatalf("step written %t: plan_closed %d times, comments %q; want 1 and %q", written, n, got, roundsPlanClosedComment)
		}
	}
}

// Such a plan whose card a person closed is visited too, and closes: one
// plan_closed and the closed card's comment.
func TestCriteriaPassClosesAClosedPlanBetweenRounds(t *testing.T) {
	w := roundsWorld(t)
	for i, k := range []string{"foundation", "links-api", "redirects"} {
		w.roundsCardTask(k, int64(10+i), "done", "")
	}
	w.roundsSet("t-plan", "closed")
	w.runner.CriteriaPass(context.Background())
	w.runner.CriteriaPass(context.Background())
	if n, got := len(w.roundsSteps("plan_closed")), w.roundsComments(); n != 1 || !slices.Equal(got, []string{roundsPlanClosedComment}) {
		t.Fatalf("plan_closed %d times, comments %q; want 1 and %q", n, got, roundsPlanClosedComment)
	}
}

// The pass starts nothing while the plan's round or the plan itself is
// not done with it.
func TestCriteriaPassWaitsForTheRoundAndThePlan(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(*world){
		"the newest revision has no outline": func(w *world) {
			last, _ := w.roundsStored(0)
			last.Outline = nil
			raw, err := json.Marshal(last)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, "sha-2"); err != nil {
				t.Fatal(err)
			}
		},
		"redirects merged": func(w *world) { w.roundsSet("t-redirects", "merged") },
		"redirects failed": func(w *world) { w.roundsSet("t-redirects", "failed") },
		"every card closed": func(w *world) {
			for _, k := range []string{"foundation", "links-api", "redirects"} {
				w.roundsSet("t-"+k, "closed")
			}
		},
		"an open delta card": func(w *world) { w.roundsCardTask("fix", 30, "queued", "") },
		"the plan runs":      func(w *world) { w.roundsSet("t-plan", "running") },
		"the plan is queued": func(w *world) { w.roundsSet("t-plan", "queued") },
		"the plan is closed": func(w *world) { w.roundsSet("t-plan", "closed") },
		"a person's replan is pending": func(w *world) {
			w.roundsAsk(map[string]any{"origin": factoryd.ReplanPerson, "by": "sebastian", "revision": 1})
		},
		"the plan_closed row": func(w *world) {
			if _, err := w.pg.Record(ctx, kernel.Event{Repository: repo, TaskID: "t-plan", Kind: factoryd.EventPlanClosed, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := roundsDoneWorld(t)
			change(w)
			steps := len(w.roundsReplans())
			w.runner.CriteriaPass(ctx)
			if got := len(w.roundsReplans()); got != steps || len(w.roundsReopens()) != 0 {
				t.Fatalf("replan steps %d, want %d; reopens %q, want none", got, steps, w.roundsReopens())
			}
		})
	}
}

// While the project's queue pause names the plan, its own group revert
// runs, and the next round waits for its end; a pause of another plan does
// not hold it.
func TestCriteriaPassWaitsForThePlansRevert(t *testing.T) {
	for plan, want := range map[string][]string{"t-plan": nil, "t-other": {roundsRoundTwoStep}} {
		w := roundsDoneWorld(t)
		if ok, err := w.pg.PauseQueueForRevert(context.Background(), factoryd.QueuePause{Project: repo, Plan: plan, RevertTask: "t-revert"}); err != nil || !ok {
			t.Fatalf("pause: %t, %v", ok, err)
		}
		w.runner.CriteriaPass(context.Background())
		if got := w.roundsReplans(); !slices.Equal(got, want) || len(w.roundsReopens()) != len(want) {
			t.Fatalf("a pause of plan %s: replan steps %q, reopens %q; want %q and as many reopens", plan, got, w.roundsReopens(), want)
		}
	}
}

// A round step written whose reopen was lost is healed: the plan, still
// done, reopens, and no second step is written. A queued plan is left to
// its run.
func TestCriteriaPassReopensAfterAFailedReopen(t *testing.T) {
	for status, want := range map[string]int{"done": 1, "queued": 0} {
		w := roundsDoneWorld(t)
		w.roundsSet("t-plan", status)
		w.roundsAsk(map[string]any{"origin": factoryd.ReplanRound, "revision": 1, "round": 2})
		w.runner.CriteriaPass(context.Background())
		if got := w.task("t-plan").Status; got != "queued" || len(w.roundsReopens()) != want {
			t.Fatalf("plan %s: now %s with reopens %q; want queued and %d", status, got, w.roundsReopens(), want)
		}
		if got := w.roundsReplans(); !slices.Equal(got, []string{roundsRoundTwoStep}) {
			t.Fatalf("plan %s: replan steps %q, want %q", status, got, roundsRoundTwoStep)
		}
	}
}

// A human's replan of a plan whose round is complete files the next round
// and its step names it. The pass then adds no step and no reopen. A
// running round or a plan filed before rounds replans as before.
func TestReplanAfterACompleteRoundFilesTheNext(t *testing.T) {
	ctx := context.Background()
	ask := factoryd.ReplanAsk{By: "ana", Comment: "stats first"}
	w := roundsDoneWorld(t)
	if _, err := w.runner.Replan(ctx, "t-plan", ask); err != nil {
		t.Fatal(err)
	}
	want := `{"origin":"person","revision":1,"round":2}`
	if got := w.roundsReplans(); !slices.Equal(got, []string{want}) {
		t.Fatalf("replan steps %q, want %q", got, want)
	}
	w.roundsSet("t-plan", "done")
	w.runner.CriteriaPass(ctx)
	if got := w.roundsReplans(); !slices.Equal(got, []string{want}) || len(w.roundsReopens()) != 1 {
		t.Fatalf("after the pass: replan steps %q, reopens %q; want %q and the Replan's reopen alone", got, w.roundsReopens(), want)
	}

	for _, tc := range []struct {
		name  string
		build func(t *testing.T) *world
		round any
	}{
		{"redirects running", func(t *testing.T) *world {
			w := roundsDoneWorld(t)
			w.roundsSet("t-redirects", "running")
			return w
		}, nil},
		{"a last round 1 done", func(t *testing.T) *world {
			w := roundsLastRoundWorld(t)
			w.roundsMergeAll()
			return w
		}, 2.0},
		{"a plan filed before rounds", func(t *testing.T) *world {
			w := roundsLastRoundWorld(t)
			p, _ := w.roundsStored(1)
			p.Round, p.Outline = 0, nil
			for i := range p.Cards {
				p.Cards[i].Round = 0
			}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, "sha-2"); err != nil {
				t.Fatal(err)
			}
			w.roundsMergeAll()
			return w
		}, nil},
	} {
		w := tc.build(t)
		if _, err := w.runner.Replan(ctx, "t-plan", ask); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		steps := w.roundsSteps("replan")
		if len(steps) != 1 {
			t.Fatalf("%s: replan steps %v", tc.name, steps)
		}
		if round, ok := steps[0]["round"]; round != tc.round || ok != (tc.round != nil) {
			t.Fatalf("%s: the step's round %v (set %t), want %v", tc.name, round, ok, tc.round)
		}
	}
}
