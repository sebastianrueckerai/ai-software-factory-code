package gates_test

import (
	"slices"
	"sync"
	"testing"
)

// A pass in the middle of a gate run decides nothing on the rows of the
// moment: it closes no plan and opens no ask while the run is going, and the
// run's own outcome then decides.
func TestAPassMidRunDecidesNothingOnTheRowsOfTheMoment(t *testing.T) {
	g := g4Funded(t, 5, 5)
	g.checks("failure")
	g.fj.FailTimes(g4StatusRoute, 1, 500, `{"message":"cut"}`)
	g.settle(1)
	if got := g.ran(); !slices.Equal(got, []string{"cut#1"}) || len(g.pending()) != 0 {
		t.Fatalf("outcomes %v, pending %+v; want one cut run and no ask yet", got, g.pending())
	}
	var once sync.Once
	g.fj.Before(g4StatusRoute, func(int) {
		once.Do(func() {
			g.rows("t-int", "met", "met")
			g.pass()
			if g.closed() != 0 || len(g.pending()) != 0 {
				t.Errorf("mid-run: closes %d, pending %+v; want the plan left alone", g.closed(), g.pending())
			}
			exec(g.t, g.pg, `DELETE FROM criteria_verdicts WHERE task_id = 't-int' AND criterion_id = 'c3'`)
			g.checks("success")
		})
	})
	g.settle(2)
	if got := g.outcomes(); !slices.Equal(got, []string{"started#1", "cut#1", "started#2", "ran#2"}) {
		t.Fatalf("outcomes %v, want the cut then the ran on attempt 2", got)
	}
	if g.closed() != 1 || len(g.pending()) != 0 {
		t.Errorf("closes %d, pending %+v; want the plan closed by the run's rows with no ask", g.closed(), g.pending())
	}
}
