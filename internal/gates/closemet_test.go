package gates_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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

// A stage that ended while main is red starts the next one only once main is
// green, since its cards would start on a broken tree.
func TestTheNextStageWaitsForAGreenMain(t *testing.T) {
	g := g4New(t)
	g.cfg.Workflows = &reopens{}
	g.build()
	g.filePlan(g4Staged("one"))
	g.card("card-foundation", "foundation", "done", g4At(9, 0))
	g.merged("card-foundation", "h1", g4At(9, 0))
	g.integ("done", true)
	g.checks("success")
	if ok, err := g.pg.PauseQueue(t.Context(), cases.QueuePause{Project: repoFull, RunID: 7, SHA: "bad", Since: time.Now()}); err != nil || !ok {
		t.Fatalf("pause = %v, %v", ok, err)
	}
	g.settle(2)
	if n := g.count(kernel.EventStageStarted); n != 0 || g.closed() != 0 {
		t.Fatalf("on a red main: %d stage starts, %d closes; want none", n, g.closed())
	}
	if err := g.pg.ClearQueuePause(t.Context(), repoFull); err != nil {
		t.Fatal(err)
	}
	g.settle(1)
	if n := g.count(kernel.EventStageStarted); n != 1 {
		t.Fatalf("on the green main: %d stage starts, want one", n)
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

// A replan a human or the project agent asks for is refused from the end
// of a stage's last card until the factory acted on it: while the gate is
// due, and while every criterion is met and stage two's start is next. It
// is taken while a card is open and once the gate left a criterion unmet,
// which the factory asks about. A replan of factoryd's own is never held.
func TestAReplanWaitsWhileThePlansStageEnds(t *testing.T) {
	const (
		judging = "Every card of stage 1 of plan #N has ended, and the factory judges the stage's criteria now. It starts stage 2 by itself once every criterion is met or waived, and asks about a criterion that is not met. Read the plan again in a few minutes."
		settled = "Every criterion of stage 1 of plan #N is met or waived, and the factory starts stage 2 by itself now. Read the plan again in a few minutes."
	)
	judged := func(g *g4Rig) { g.pass(); g.gatePass() }
	for _, c := range []struct {
		name, last, checks string
		by                 string
		before             func(*g4Rig)
		phase, want        string
	}{
		{"a card is open", "running", "success", kernel.ChatUser, func(*g4Rig) {}, "", ""},
		{"the gate is due", "done", "success", kernel.ChatUser, func(*g4Rig) {}, factoryd.StageJudging, judging},
		{"the gate is due and a human asks", "done", "success", "sebastian", func(*g4Rig) {}, factoryd.StageJudging, judging},
		{"the gate is due and factoryd asks", "done", "success", kernel.FactoryDecider, func(*g4Rig) {}, factoryd.StageJudging, ""},
		{"a granted card is still to draft", "done", "success", kernel.ChatUser, func(g *g4Rig) {
			if n, err := factoryd.GrantCriteria(g.t.Context(), g.pg, g4Plan, "sebastian", 7); err != nil || n != 2 {
				g.t.Fatalf("the grant covers %d criteria (%v), want 2", n, err)
			}
		}, "", ""},
		{"every criterion is met", "done", "success", kernel.ChatUser, judged, factoryd.StageSettled, settled},
		{"a criterion is not met", "done", "failure", kernel.ChatUser, judged, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.cfg.Workflows = &reopens{}
			g.build()
			g.filePlan(g4Staged("one"))
			g.card("card-foundation", "foundation", "done", g4At(9, 0))
			g.merged("card-foundation", "h1", g4At(9, 0))
			g.integ(c.last, true)
			g.checks(c.checks)
			c.before(g)
			issue := g.fj.AddIssue(repoFull, "alice", "the plan", "")
			exec(t, g.pg, `UPDATE tasks SET issue_number = $2 WHERE id = $1`, g4Plan, issue.Number)
			plan, _, err := g.pg.Task(t.Context(), g4Plan)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.ReplaceAll(c.want, "#N", fmt.Sprintf("#%d", issue.Number))
			end, err := g.runner.StageEnd(t.Context(), plan)
			if err != nil || end.Phase != c.phase {
				t.Fatalf("the stage's end is %+v (%v), want phase %q", end, err, c.phase)
			}
			_, err = g.runner.Replan(t.Context(), g4Plan, factoryd.ReplanAsk{By: c.by, Comment: "go on"})
			tl, _ := g.objects.Get(t.Context(), "sessions/"+g4Plan+"/timeline.jsonl")
			steps := strings.Count(string(tl), `"origin":"person"`)
			if c.want == "" {
				if err != nil || steps != 1 {
					t.Fatalf("the replan: %v with %d replan steps, want it taken with one", err, steps)
				}
				return
			}
			var no plans.ErrNoReplan
			if !errors.As(err, &no) || string(no) != want || steps != 0 {
				t.Fatalf("the replan: %v with %d replan steps, want no step and %q", err, steps, want)
			}
		})
	}
}

// Once stage two's revision filed its cards, stage one's end is handled:
// a replan in the middle of stage two is taken. The end of the last stage
// names the plan's close.
func TestAReplanIsTakenAgainInTheNextStage(t *testing.T) {
	g := g4New(t)
	g.cfg.Workflows = &reopens{}
	g.build()
	g.filePlan(g4Staged("two"))
	g.card("card-foundation", "foundation", "done", g4At(9, 0))
	g.merged("card-foundation", "h1", g4At(9, 0))
	g.integ("done", true)
	g.card("t-int2", "integ2", "running", g4At(11, 0))
	plan, _, _ := g.pg.Task(t.Context(), g4Plan)
	if end, err := g.runner.StageEnd(t.Context(), plan); err != nil || end.Phase != "" {
		t.Fatalf("the end of stage two with its card open is %+v (%v), want none", end, err)
	}
	if _, err := g.runner.Replan(t.Context(), g4Plan, factoryd.ReplanAsk{By: kernel.ChatUser, Comment: "cut it smaller"}); err != nil {
		t.Fatalf("a replan in the middle of stage two: %v", err)
	}
	last := factoryd.StageEnd{Phase: factoryd.StageSettled, Plan: 41, At: 2, Of: 2}.Refusal()
	if want := "Every criterion of stage 2 of plan #41 is met or waived, and the factory closes the plan by itself now. Read the plan again in a few minutes."; last == nil || last.Error() != want {
		t.Fatalf("the refusal at the last stage: %v, want %q", last, want)
	}
}

// The criteria pass that finds the gate due starts the gate pass at once,
// and wakes it no more once the gate ran.
func TestTheCloseCheckWakesTheGatePass(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("failure")
	var woken []string
	g.runner.WakePass = func(name string) { woken = append(woken, name) }
	g.pass()
	if !slices.Equal(woken, []string{factoryd.PassCriteriaGate}) {
		t.Fatalf("passes woken %q, want the gate pass once", woken)
	}
	g.gatePass()
	g.pass()
	if !slices.Equal(woken, []string{factoryd.PassCriteriaGate}) {
		t.Fatalf("passes woken after the gate ran %q, want no further one", woken)
	}
}
