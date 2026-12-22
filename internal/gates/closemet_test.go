package gates_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// A gate run's met rows count for a close only while main still holds the work the run judged.
func TestACloseTakesNoMetFromARunThatMainNoLongerHolds(t *testing.T) {
	after := func(g *g4Rig) { g.revert("t-int", time.Now().Add(time.Hour)) }
	before := func(g *g4Rig) { g.revert("t-int", g4At(8, 0)) }
	for _, c := range []struct {
		name     string
		green    bool
		change   func(*g4Rig)
		by, note string
		approver bool
		want     error
		waived   int
	}{
		{"reverted after the run, an approver's close", false, after, "sebastian", "moved on", true, nil, 2},
		{"reverted after the run, a writer's close", true, after, "mallory", "", false, factoryd.ErrNotApprover, 0},
		{"a revert dated before the run, a writer's close", true, before, "mallory", "", false, factoryd.ErrNotApprover, 0},
		{"nothing changed since the run, a writer's close", true, func(*g4Rig) {}, "mallory", "", false, nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.card("card-foundation", "foundation", "done", g4At(9, 0))
			g.merged("card-foundation", "h1", g4At(9, 0))
			g.integ("done", true)
			g.checks(map[bool]string{true: "success", false: "failure"}[c.green])
			g.pass()
			g.gatePass()
			if !c.green {
				g.pass()
			}
			if got := g.ran(); !slices.Equal(got, []string{"ran#1"}) || g.closed() != 0 {
				t.Fatalf("outcomes %v, closes %d; want one run and the plan open", got, g.closed())
			}
			g.closePlan()
			c.change(g)
			n, _, _, err := g.runner.CloseHeldPlan(t.Context(), g4Plan, c.by, c.note, c.approver)
			if !errors.Is(err, c.want) || n != c.waived {
				t.Fatalf("CloseHeldPlan = %d, %v; want %d waived, %v", n, err, c.waived, c.want)
			}
		})
	}
}

// g4Staged is g4Criteria in stages one and two, cutting stage: the
// foundation and the integration card integ belong to stage one, the
// integration card integ2 to stage two, and both criteria came in with
// stage one.
func g4Staged(stage string) plans.Plan {
	p := g4Criteria()
	p.OrderWhy, p.Stage = "Stage two builds on stage one.", stage
	p.Stages = []plans.Stage{{ID: "one", Title: "One", Summary: "The first block."}, {ID: "two", Title: "Two", Summary: "The second block.", After: []string{"one"}}}
	for i := range p.Cards {
		p.Cards[i].Stage = "one"
	}
	for i := range p.Criteria {
		p.Criteria[i].Stage = "one"
	}
	if stage == "two" {
		p.Cards = append(p.Cards, plans.PlanCard{Key: "integ2", Role: kernel.RoleIntegration, Title: "t", Brief: "b", Stage: "two"})
	}
	return p
}

// Every criterion met on the running stage's integration card ends the
// stage: at stage one of two the plan goes back to its planner for stage
// two, once, and does not close; at stage two, the last, the plan closes.
func TestAMetStageStartsTheNextAndTheLastClosesThePlan(t *testing.T) {
	g := g4New(t)
	wf := &reopens{}
	g.cfg.Workflows = wf
	g.build()
	g.filePlan(g4Staged("one"))
	g.card("card-foundation", "foundation", "done", g4At(9, 0))
	g.merged("card-foundation", "h1", g4At(9, 0))
	g.integ("done", true)
	g.checks("success")
	g.settle(2)
	if g.closed() != 0 || g.count(kernel.EventStageStarted) != 1 {
		t.Fatalf("at stage one: closes %d, stage starts %d; want the plan open and stage two started once", g.closed(), g.count(kernel.EventStageStarted))
	}
	if p, _, _ := g.pg.Task(t.Context(), g4Plan); p.Status != "queued" || !slices.Equal(wf.ids, []string{g4Plan}) {
		t.Fatalf("the plan is %s at stage two's start, reopens %q; want it queued for its planner, its workflow reopened once", p.Status, wf.ids)
	}
	tl, _ := g.objects.Get(t.Context(), "sessions/"+g4Plan+"/timeline.jsonl")
	if n := strings.Count(string(tl), `"origin":"stage"`); n != 1 || !strings.Contains(string(tl), `"stage":"two"`) {
		t.Fatalf("the timeline holds %d stage turns, want one of stage two:\n%s", n, tl)
	}
	// stage two's revision filed its integration card, which merged and
	// whose gate judges both criteria again
	g.filePlan(g4Staged("two"))
	if err := g.runner.Timeline().Append(t.Context(), g4Plan, "replanned", map[string]any{"origin": kernel.ReplanStage, "stage": "two", "revision": 3}); err != nil {
		t.Fatal(err)
	}
	exec(t, g.pg, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, g4Plan)
	g.card("t-int2", "integ2", "done", g4At(11, 0))
	exec(t, g.pg, `UPDATE tasks SET pr_number = $2 WHERE id = $1`, "t-int2", g.pr)
	g.merged("t-int2", g.head, g4At(10, 30))
	g.settle(2)
	if g.closed() != 1 || g.count(kernel.EventStageStarted) != 1 {
		t.Fatalf("at stage two: closes %d, stage starts %d; want the plan closed and no further stage", g.closed(), g.count(kernel.EventStageStarted))
	}
	rows, err := g.pg.CriteriaVerdicts(t.Context(), "t-int2")
	if err != nil || len(rows) != 2 || rows[0].Verdict != "met" || rows[1].Verdict != "met" {
		t.Fatalf("stage two's integration card holds rows %+v (%v); want c1 and c3 met by its own gate", rows, err)
	}
}

// reopens records the workflows reopened.
type reopens struct {
	factoryd.Workflows
	ids []string
}

func (w *reopens) Reopen(_ context.Context, id, _ string, _ activityio.TaskSignal) error {
	w.ids = append(w.ids, id)
	return nil
}

// A stage turn whose step stands while its plan stayed done, its requeue
// failed, is requeued by the next pass: no second turn is written, and
// the plan goes back to its planner.
func TestAStageTurnWhoseRequeueFailedIsRequeued(t *testing.T) {
	g := g4New(t)
	wf := &reopens{}
	g.cfg.Workflows = wf
	g.build()
	g.filePlan(g4Staged("one"))
	g.card("card-foundation", "foundation", "done", g4At(9, 0))
	g.merged("card-foundation", "h1", g4At(9, 0))
	g.integ("done", true)
	g.checks("success")
	g.settle(2)
	// the requeue failed before the plan left done
	exec(t, g.pg, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, g4Plan)
	wf.ids = nil
	g.settle(1)
	if p, _, _ := g.pg.Task(t.Context(), g4Plan); p.Status != "queued" || !slices.Equal(wf.ids, []string{g4Plan}) {
		t.Fatalf("the plan is %s, reopens %q; want it queued for its planner again, its workflow reopened once", p.Status, wf.ids)
	}
	tl, _ := g.objects.Get(t.Context(), "sessions/"+g4Plan+"/timeline.jsonl")
	if n := strings.Count(string(tl), `"origin":"stage"`); n != 1 || g.count(kernel.EventStageStarted) != 1 {
		t.Fatalf("the timeline holds %d stage turns and %d stage_started rows, want one of each:\n%s", n, g.count(kernel.EventStageStarted), tl)
	}
}
