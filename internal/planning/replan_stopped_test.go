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
