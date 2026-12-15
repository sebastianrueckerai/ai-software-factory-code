package planning_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestReplanChildCutsItsPlanAndASecondCutJoinsIt(t *testing.T) {
	x := replanWorld(t, "done", 2)
	if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Reason: "cut: plan #1 replans its work"}) {
		t.Fatalf("answer %+v, want the cut", got)
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan", got)
	}
	if got := x.deps("d"); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("the delegated d waits on %v, want c still", got)
	}
	if got, want := x.issueDeps(3), []int64{1}; !slices.Equal(got, want) {
		t.Fatalf("issue #3 waits on %v, want %v", got, want)
	}
	if got, want := x.issueDeps(4), []int64{2}; !slices.Equal(got, want) {
		t.Fatalf("issue #4 waits on %v, want %v", got, want)
	}
	want := []factoryd.ReplanStep{{Origin: kernel.ReplanCut, Card: "c", Work: "w", Stops: []string{"c"}, Revision: 2}}
	if got := x.steps("p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
	}
	p := x.task("p")
	if p.Status != "queued" || p.Usage != (kernel.TaskUsage{}) || p.FinishedAt != nil {
		t.Fatalf("plan %s with usage %+v, finished %v; want queued with none", p.Status, p.Usage, p.FinishedAt)
	}
	if got := x.wf.reopened(); len(got) != 1 || got[0] != (replanReopen{ID: "p"}) {
		t.Fatalf("reopens %+v, want p's without a signal", got)
	}
	if n := len(x.lines("c", "replan_stop")); n != 1 {
		t.Fatalf("the child's replan_stop steps: %d, want 1", n)
	}

	if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Reason: "stopped for the replan of plan #1"}) {
		t.Fatalf("the second answer %+v, want the join", got)
	}
	if got := len(x.steps("p")); got != 1 {
		t.Fatalf("the plan's replan steps after the second call: %d, want the first alone", got)
	}
	if got := len(x.wf.reopened()); got != 2 {
		t.Fatalf("reopens after the second call: %d, want two: the join of a queued plan reopens it again", got)
	}
}

func TestReplanChildRefusalOfAFailedCardSaysRetryOrClose(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.closePlan("p")
	x.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = 'c'`)
	want := "Plan #1 is closed, so this card's work cannot go back to its planner: retry the card on the board, or close it."
	if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Refused: want}) {
		t.Fatalf("answer %+v, want the refusal %q", got, want)
	}
}
