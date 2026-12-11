package gates_test

import (
	"testing"
)

// A close reads what the gate's run left met on main, by the run's start: a
// card of the plan merged after the start ends it, and the open criteria are
// the close's to waive.

// While main holds what the run judged, the gate's met rows keep theirs out
// of the close: the criterion no row settles is waived alone.
func TestACloseWaivesOnlyWhatNoRowSettles(t *testing.T) {
	g := g4Mixed(t)
	g.checks("success")
	g.settle(1)
	n, _, _, err := g.runner.CloseHeldPlan(t.Context(), g4Plan, "sebastian", g4Note, true)
	if err != nil || n != 1 {
		t.Fatalf("CloseHeldPlan = %d, %v; want the human criterion alone waived", n, err)
	}
}
