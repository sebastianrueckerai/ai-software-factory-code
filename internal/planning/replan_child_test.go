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
	want := []factoryd.ReplanStep{{Origin: factoryd.ReplanCut, Card: "c", Work: "w", Stops: []string{"c"}, Revision: 2}}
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

func TestReplanChildRetryHealsAReopenThatFailed(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.wf.fails = 1
	if got, err := x.tryChild("c", "w"); err == nil {
		t.Fatalf("the cut answered %+v with its reopen failed", got)
	}
	if p := x.task("p"); p.Status != "queued" || len(x.wf.reopened()) != 0 {
		t.Fatalf("plan %s, reopens %+v; want queued with no run", p.Status, x.wf.reopened())
	}
	if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Reason: "stopped for the replan of plan #1"}) {
		t.Fatalf("the retry's answer %+v, want the join", got)
	}
	if got := x.wf.reopened(); len(got) != 1 || got[0] != (replanReopen{ID: "p"}) {
		t.Fatalf("reopens %+v, want p's", got)
	}
	if got := x.steps("p"); len(got) != 1 {
		t.Fatalf("the plan's replan steps %+v, want the first alone", got)
	}
}

func TestReplanChildMovesTheWaitsWithForgejoDown(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.f.Fail("POST /api/v1/repos/linkshort/linkshort/issues/3/dependencies", 500, `{"message":"down"}`)
	if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Reason: "cut: plan #1 replans its work"}) {
		t.Fatalf("answer %+v, want the cut", got)
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan", got)
	}
}

func TestReplanChildRefusesAClosedPlanAndAFailedPlanWithoutARevision(t *testing.T) {
	for name, tc := range map[string]struct {
		status    string
		revisions int
		closed    bool
		want      string
	}{
		"closed": {"done", 2, true, "Plan #1 is closed, so this card's work cannot go back to its planner: answer to go on with the card, or close it."},
		"failed": {"failed", 0, false, "Plan #1 is failed, so this card's work cannot go back to its planner: answer to go on with the card, or close it."},
	} {
		t.Run(name, func(t *testing.T) {
			x := replanWorld(t, tc.status, tc.revisions)
			if tc.closed {
				x.closePlan("p")
			}
			if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Refused: tc.want}) {
				t.Fatalf("answer %+v, want the refusal %q", got, tc.want)
			}
			if n := len(x.lines("c", "replan_stop")); n != 0 {
				t.Fatalf("the child's replan_stop steps: %d, want none", n)
			}
			if got := x.deps("s"); !slices.Equal(got, []string{"c"}) {
				t.Fatalf("s waits on %v, want c still", got)
			}
			if p := x.task("p"); p.Status != tc.status || len(x.steps("p")) != 0 || len(x.wf.reopened()) != 0 {
				t.Fatalf("plan %s, steps %+v, reopens %+v; want it untouched", p.Status, x.steps("p"), x.wf.reopened())
			}
		})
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

func TestReplanChildCutsAFailedPlanThatStoredARevision(t *testing.T) {
	x := replanWorld(t, "failed", 2)
	if got := x.child("c", "w"); got != (factoryd.ReplanChildResult{Reason: "cut: plan #1 replans its work"}) {
		t.Fatalf("answer %+v, want the cut", got)
	}
	want := []factoryd.ReplanStep{{Origin: factoryd.ReplanCut, Card: "c", Work: "w", Stops: []string{"c"}, Revision: 2}}
	if got := x.steps("p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
	}
	if p := x.task("p"); p.Status != "queued" {
		t.Fatalf("plan %s, want queued", p.Status)
	}
}
