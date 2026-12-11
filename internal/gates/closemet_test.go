package gates_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A gate run's met rows count for a close only while main still holds the work the run judged.
func TestACloseTakesNoMetFromARunThatMainNoLongerHolds(t *testing.T) {
	after := func(g *g4Rig) { g.revert("t-int", time.Now().Add(time.Hour)) }
	before := func(g *g4Rig) { g.revert("t-int", g4At(8, 0)) }
	late := func(g *g4Rig) {
		g.card("card-late", "late", "done", g4At(11, 0))
		g.merged("card-late", "hl", time.Now().Add(time.Hour))
	}
	for _, c := range []struct {
		name     string
		green    bool
		change   func(*g4Rig)
		by, note string
		approver bool
		want     error
		waived   int
	}{
		{"reverted after the run, an approver's close", false, after, "sebastian", "moved on", true, nil, 2},
		{"reverted after the run, a writer's close", true, after, "mallory", "", false, factoryd.ErrNotApprover, 0},
		{"a revert dated before the run, an approver's close", false, before, "sebastian", "moved on", true, nil, 2},
		{"a revert dated before the run, a writer's close", true, before, "mallory", "", false, factoryd.ErrNotApprover, 0},
		{"a card merged while the run ran, an approver's close", false, late, "sebastian", "moved on", true, nil, 2},
		{"nothing changed since the run, a writer's close", true, func(*g4Rig) {}, "mallory", "", false, nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.card("card-foundation", "foundation", "done", g4At(9, 0))
			g.merged("card-foundation", "h1", g4At(9, 0))
			g.integ("done", true)
			g.checks(map[bool]string{true: "success", false: "failure"}[c.green])
			g.pass()
			g.gatePass()
			if !c.green {
				g.pass()
			}
			if got := g.ran(); !slices.Equal(got, []string{"ran#1"}) || g.closed() != 0 {
				t.Fatalf("outcomes %v, closes %d; want one run and the plan open", got, g.closed())
			}
			g.closePlan()
			c.change(g)
			n, _, _, err := g.runner.CloseHeldPlan(t.Context(), g4Plan, c.by, c.note, c.approver)
			if !errors.Is(err, c.want) || n != c.waived {
				t.Fatalf("CloseHeldPlan = %d, %v; want %d waived, %v", n, err, c.waived, c.want)
			}
		})
	}
}
