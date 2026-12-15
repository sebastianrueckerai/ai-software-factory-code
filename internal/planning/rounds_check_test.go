package planning_test

import (
	"context"
	"encoding/json"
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
			w.roundsAsk(map[string]any{"origin": kernel.ReplanRound, "revision": 1, "round": 2})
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
			w.roundsAsk(map[string]any{"origin": kernel.ReplanPerson, "by": "sebastian", "revision": 1})
		},
		"the plan_closed row": func(w *world) {
			if _, err := w.pg.Record(ctx, kernel.Event{Repository: repo, TaskID: "t-plan", Kind: kernel.EventPlanClosed, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd}); err != nil {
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
