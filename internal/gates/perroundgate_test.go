package gates_test

import (
	"slices"
	"testing"
)

// A later round's integration card has its own gate run: round 1's run on
// t-int does not stand for round 2's card on the same key.
func TestEachRoundsIntegrationCardRunsItsOwnGate(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("failure")
	g.settle(1)
	if got := g.ran(); !slices.Equal(got, []string{"ran#1"}) || g.closed() != 0 {
		t.Fatalf("round 1: outcomes %v, closes %d; want one run and the plan open", got, g.closed())
	}
	exec(g.t, g.pg, `DELETE FROM criteria_verdicts WHERE task_id = 't-int'`)
	exec(g.t, g.pg, `DELETE FROM tasks WHERE id = 't-int'`)
	exec(g.t, g.pg, `DELETE FROM approval_requests WHERE task_id = 't-plan'`)
	g.card("t-int2", "integ", "done", g4At(11, 0))
	exec(g.t, g.pg, `UPDATE tasks SET pr_number = $2 WHERE id = $1`, "t-int2", g.pr)
	g.merged("t-int2", g.head, g4At(11, 0))
	exec(g.t, g.pg, `UPDATE tasks SET status = 'done', finished_at = $2::timestamptz WHERE id = $1`, g4Plan, g4At(12, 0))
	g.checks("success")
	g.settle(2)
	var tasks []string
	for _, run := range g.gateRuns() {
		if run["outcome"] == "ran" {
			tasks = append(tasks, run["task"].(string))
		}
	}
	if !slices.Equal(tasks, []string{"t-int", "t-int2"}) {
		t.Errorf("round 2: the runs ran on %v, want t-int then t-int2 once", tasks)
	}
	if g.closed() != 1 || len(g.pending()) != 0 {
		t.Errorf("closes %d, pending %+v; want the plan closed once by round 2's rows with no ask", g.closed(), g.pending())
	}
}
