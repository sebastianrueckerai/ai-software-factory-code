package planning_test

import (
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestReplanStoppedWaitsForTheCardsAReplanStops(t *testing.T) {
	x := replanWorld(t, "queued", 1)
	if got := x.stopped(); !reflect.DeepEqual(got, factoryd.ReplanWait{Stopped: true}) {
		t.Fatalf("no replan pending: %+v; want stopped", got)
	}
	x.append("p", "replan", map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "too wide", "stops": []string{"c", "s"}})
	x.setStatus("s", "closed")
	want := factoryd.ReplanWait{Open: []string{"c"}, By: "ana", Comment: "too wide"}
	if got := x.stopped(); !reflect.DeepEqual(got, want) {
		t.Fatalf("c running: %+v; want %+v", got, want)
	}
	// a stop that merged meanwhile has its work on main, and a closing one is ending: neither holds the planner
	for _, status := range []string{"merged", "closing", "closed"} {
		x.setStatus("c", status)
		if got := x.stopped(); !reflect.DeepEqual(got, factoryd.ReplanWait{Stopped: true, By: "ana", Comment: "too wide"}) {
			t.Fatalf("c %s: %+v; want stopped with the note", status, got)
		}
	}
}

func TestReplanStoppedWaitsForTheStartedCardsTheNewestRevisionDrops(t *testing.T) {
	x := replanWorld(t, "running", 0)
	x.revisions(`{"cards":[{"key":"api"},{"key":"ui"}]}`, `{"cards":[{"key":"ui"}]}`)
	x.startedAt("c", 1)
	x.startedAt("s", 1)
	x.card("fix", "fix", 8, "running", 2)
	if got := x.stopped(); !reflect.DeepEqual(got, factoryd.ReplanWait{Open: []string{"c"}}) {
		t.Fatalf("api dropped and running: %+v; want c open", got)
	}
	x.setStatus("c", "closed")
	if got := x.stopped(); !reflect.DeepEqual(got, factoryd.ReplanWait{Stopped: true}) {
		t.Fatalf("the dropped card closed: %+v; want stopped", got)
	}
}

func TestReplanChildOfADroppedCardClosesItAndTakesNoStep(t *testing.T) {
	x := replanWorld(t, "done", 0)
	x.revisions(`{"cards":[{"key":"api"},{"key":"ui"}]}`, `{"cards":[{"key":"ui"}]}`)
	x.startedAt("c", 1)
	if got := x.child("c", "half the API"); got != (factoryd.ReplanChildResult{Reason: "the plan's revision 2 drops it"}) {
		t.Fatalf("ReplanChild = %+v, want closed for revision 2", got)
	}
	if p := x.task("p"); p.Status != "done" || len(x.steps("p")) != 0 || len(x.wf.reopened()) != 0 {
		t.Fatalf("plan %s, steps %+v, reopens %+v; want it done and untouched", p.Status, x.steps("p"), x.wf.reopened())
	}
	if n := len(x.lines("c", "replan_stop")); n != 1 || !reflect.DeepEqual(x.deps("s"), []string{"p"}) || !reflect.DeepEqual(x.issueDeps(3), []int64{1}) {
		t.Fatalf("replan_stop %d, s waits on %v, issue #3 on %v; want one stop and the waits on the plan", n, x.deps("s"), x.issueDeps(3))
	}
}

func TestReplanStoppedReadsAReplanAsPendingUntilARefusedSwitchOrTheRevisionEndsIt(t *testing.T) {
	for _, closer := range []string{"to_plan_refused", "replanned"} {
		t.Run(closer, func(t *testing.T) {
			x := replanWorld(t, "queued", 1)
			x.append("p", "replan", map[string]any{"origin": kernel.ReplanCut, "card": "c", "stops": []string{"c"}})
			if got := x.stopped(); !reflect.DeepEqual(got, factoryd.ReplanWait{Open: []string{"c"}}) {
				t.Fatalf("before %s: %+v; want c open", closer, got)
			}
			x.append("p", closer, map[string]any{"origin": kernel.ReplanCut, "card": "c"})
			if got := x.stopped(); !reflect.DeepEqual(got, factoryd.ReplanWait{Stopped: true}) {
				t.Fatalf("after %s: %+v; want stopped, nothing pending", closer, got)
			}
			x.append("p", "replan", map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "too wide", "stops": []string{"s"}, "revision": 1})
			want := factoryd.ReplanWait{Open: []string{"s"}, By: "ana", Comment: "too wide"}
			if got := x.stopped(); !reflect.DeepEqual(got, want) {
				t.Fatalf("a second replan after %s: %+v; want %+v", closer, got, want)
			}
		})
	}
}
