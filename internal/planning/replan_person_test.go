package planning_test

import (
	"reflect"
	"slices"

	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const replanWhy = "stopped for the replan of plan #1"

// A press on a plan whose replan is pending adds nothing to it: it is
// refused with who asked, when and the first line of the note, and the
// fitting action. Nothing reopens and no step is written, so a failed
// plan's run never replays the earlier note for the later press.
func TestAPressOnAPendingReplanIsRefusedWithItsState(t *testing.T) {
	const asked = `a replan asked by sebastian at 2026-12-22 22:20 UTC ("One change only, and the rest stays.")`
	for _, tc := range []struct{ status, want string }{
		{"failed", "Plan #1 failed with " + asked + " still pending, so this press adds nothing to it. Its case in Needs you starts the plan's last step again (Retry) or ends the plan (Close)."},
		{"running", "Plan #1 is being replanned for " + asked + ", so this press adds nothing to it. To change what the planner does, message its session (tell_card), or wait for its revision and replan then."},
	} {
		t.Run(tc.status, func(t *testing.T) {
			x := replanWorld(t, tc.status, 1)
			x.putTimeline("p", `{"step":"replan","origin":"person","by":"sebastian","comment":"One change only, and the rest stays.\nThe criterion keeps its id.","revision":1,"time":"2026-12-22T22:20:55Z"}`+"\n")
			if _, err := x.replan("p", factoryd.ReplanAsk{By: "controller", Comment: "This replan only clears the failed state."}); err == nil || err.Error() != tc.want {
				t.Fatalf("the press: %v, want %q", err, tc.want)
			}
			if got := x.wf.reopened(); len(got) != 0 {
				t.Fatalf("reopens %+v, want none", got)
			}
			if got := x.steps("p"); len(got) != 1 || got[0].By != "sebastian" {
				t.Fatalf("the plan's replan steps %+v, want sebastian's alone", got)
			}
		})
	}
}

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
