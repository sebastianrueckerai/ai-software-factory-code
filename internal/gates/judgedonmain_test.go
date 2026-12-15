package gates_test

import (
	"testing"
	"time"
)

// g4Judges settles plan t-plan with met rows on t-int and a red main, then runs the passes: the
// plan closes on the rows alone when they judge main, else the gate runs on main and finds it red.
func (g *g4Rig) judges() (onMain bool) {
	g.t.Helper()
	g.rows("t-int", "met", "met")
	g.mainChecks("failure")
	g.pass()
	g.gatePass()
	g.pass()
	runs := g.gateRuns()
	switch {
	case g.closed() == 1 && len(runs) == 0:
		return true
	case g.closed() == 0 && len(runs) == 1:
		return false
	}
	g.t.Fatalf("closes %d, runs %v; want the plan closed on the rows alone or one run on main and the plan open", g.closed(), runs)
	return false
}

// The integration card's rows judge main only if no card of the plan merged or was reverted after
// it, by merge time and not by finish time.
func TestTheIntegrationCardsRowsJudgeMainByMergeTimesAndReverts(t *testing.T) {
	at := func(h int) *time.Time { v := g4At(h, 0); return &v }
	for _, c := range []struct {
		name                        string
		merged, finished, reverted  *time.Time
		integrationReverted, onMain bool
	}{
		{"a card merged before, done after", at(8), at(11), nil, false, true},
		{"a card merged after", at(10), at(10), nil, false, false},
		{"a card merged before, reverted after", at(8), at(8), at(10), false, false},
		{"the integration card reverted", at(8), at(8), nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.card("card-foundation", "foundation", "done", *c.finished)
			g.merged("card-foundation", "h1", *c.merged)
			if c.reverted != nil {
				g.revert("card-foundation", *c.reverted)
			}
			g.integ("done", true)
			if c.integrationReverted {
				g.revert("t-int", g4At(10, 0))
			}
			if got := g.judges(); got != c.onMain {
				t.Fatalf("rows judge main = %v, want %v", got, c.onMain)
			}
		})
	}
}
