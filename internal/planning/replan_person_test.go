package planning_test

import (
	"reflect"
	"slices"
	"strings"

	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const replanWhy = "stopped for the replan of plan #1"

func TestReplanOfAPlanStopsItsStartedOpenCards(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	got, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "too wide"})
	if want := "Plan #1 goes back to the planner: 2 cards stop, and their work stays on their branches."; err != nil || got != want {
		t.Fatalf("Replan = %q, %v; want %q", got, err, want)
	}
	want := []plans.ReplanStep{{Origin: kernel.ReplanPerson, By: "ana", Comment: "too wide", Stops: []string{"c", "w"}, Revision: 2}}
	if got := x.steps("p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
	}
	if got := intentOf(t, x.world, "p"); len(got) != 1 || got[0].Kind != plans.IntentComment || got[0].Author != "ana" || got[0].Text != "too wide" || !strings.HasPrefix(got[0].Ref, "replan ") {
		t.Fatalf("the plan's intent %+v, want ana's comment", got)
	}
	if p := x.task("p"); p.Status != "queued" || p.Usage != (kernel.TaskUsage{}) || p.FinishedAt != nil {
		t.Fatalf("plan %s with usage %+v, finished %v; want queued with none", p.Status, p.Usage, p.FinishedAt)
	}
	if got := x.wf.reopened(); !reflect.DeepEqual(got, []replanReopen{{ID: "p"}}) {
		t.Fatalf("reopens %+v, want p's without a signal", got)
	}
	for _, id := range []string{"c", "w"} {
		if state, reason := x.finalReason(id); x.task(id).Status != "closed" || state != "closed" || reason != replanWhy {
			t.Fatalf("%s %s, final %q %q; want closed with %q", id, x.task(id).Status, state, reason, replanWhy)
		}
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan in place of c and w", got)
	}
	if s, m, k := x.task("s"), x.task("m"), x.task("x"); s.Status != "waiting-deps" || m.Status != "merged" || k.Status != "closing" {
		t.Fatalf("s %s, m %s, x %s; want the unstarted, the merged and the closing card untouched", s.Status, m.Status, k.Status)
	}
	calls := x.f.Calls()
	queued, moved := replanCallAt(calls, "PUT /api/v1/repos/linkshort/linkshort/issues/1/labels"), replanCallAt(calls, "POST /api/v1/repos/linkshort/linkshort/issues/3/dependencies")
	if queued < 0 || moved < 0 || queued > moved {
		t.Fatalf("the plan's state label at call %d, #3's wait on #1 at %d; want the reopen first", queued, moved)
	}
}
