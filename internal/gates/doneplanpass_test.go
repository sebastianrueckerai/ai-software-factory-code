package gates_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The gate runs for a done plan at rest, and only then: not under a replan, not once a person
// closed the plan after it was queued.
func TestTheGateRunsOnlyForADonePlanAtRest(t *testing.T) {
	for _, c := range []struct {
		name    string
		prepare func(*g4Rig)
		after   func(*g4Rig) // between the queueing and the gate pass
	}{
		{"under a replan", func(g *g4Rig) {
			if err := g.runner.Timeline().Append(t.Context(), g4Plan, "replan", map[string]any{"origin": kernel.ReplanCut, "card": "t-int"}); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"closed after it was queued", nil, func(g *g4Rig) { g.closePlan() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4Funded(t, 5, 5)
			if c.prepare != nil {
				c.prepare(g)
			}
			g.pass()
			if c.after != nil {
				c.after(g)
			}
			g.gatePass()
			g.pass()
			if got := g.outcomes(); len(got) != 0 || len(g.pending()) != 0 || g.budget("t-int") != 5 {
				t.Errorf("records %v, pending %+v, budget %.2f; want no run, no raise and no ask", got, g.pending(), g.budget("t-int"))
			}
		})
	}
}

// A plan card a human closes while the gate runs on main leaves no row and no merge. The run on
// record brings the sweep back, nothing holds production and the plan closes.

// The gate on main's head keeps its attempts: running checks record pending and spend none, and a
// gate that errors is cut twice before the criteria_rerun ask opens.
