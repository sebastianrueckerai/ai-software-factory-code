package gates_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const g4Delta = "delta-00000001"

// A card that ends after the gate's last run makes the gate due again on main. Each state of the
// cards keeps the attempt bound: a gate that errors runs twice for that state and then asks.
func TestACardThatEndsAfterTheGateMakesItDueAgainOnMain(t *testing.T) {
	deltaRunning := func(g *g4Rig) { g.card("t-delta", g4Delta, "running", g4At(11, 0)) }
	deltaDone := func(g *g4Rig) { g.setStatus("t-delta", "done", g4At(12, 0)) }
	integRunning := func(g *g4Rig) { g.setStatus("t-int", "running", g4At(11, 0)) }
	integClosed := func(g *g4Rig) { g.setStatus("t-int", "closed", g4At(12, 0)) }
	// its gate met the criteria at its own pull request's head, which never merged
	integFailsAgain := func(g *g4Rig) {
		g.rows("t-int", "met", "met")
		g.setStatus("t-int", "failed", g4At(12, 0))
		exec(g.t, g.pg, `UPDATE tasks SET pr_number = 31 WHERE id = $1`, "t-int")
	}
	for _, c := range []struct {
		name          string
		integration   string
		running, ends func(*g4Rig)
		fail          bool
		outcomes      []string
		closes        int
	}{
		{"a delta card done with nothing pushed", "closed", deltaRunning, deltaDone, false, []string{"ran#1", "ran#1"}, 1},
		{"the failed integration card retried", "failed", integRunning, integClosed, false, []string{"ran#1", "ran#1"}, 1},
		{"the failed integration card retried, failing again", "failed", integRunning, integFailsAgain, false, []string{"ran#1", "ran#1"}, 1},
		{"bounded per state", "closed", deltaRunning, deltaDone, true, []string{"ran#1", "cut#1", "cut#2"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.card("card-foundation", "foundation", "done", g4At(9, 0))
			g.merged("card-foundation", "h1", g4At(9, 0))
			g.card("t-int", "integ", c.integration, g4At(10, 0))
			g.mainChecks("failure")
			g.settle(1)
			if p := g.pending(); len(p) != 1 || p[0].Reason != g4Gap+"c1, c3" {
				t.Fatalf("after the first run: pending %+v, want the gap ask on c1, c3", p)
			}
			c.running(g)
			g.pass()
			c.ends(g)
			if c.fail {
				g.fj.Fail("GET /api/v1/repos/{owner}/{repo}/commits/{ref}/status", 500, `{"message":"down"}`)
			} else {
				g.mainChecks("success")
			}
			for range 4 {
				g.settle(1)
			}
			if got := g.ran(); !slices.Equal(got, c.outcomes) || g.closed() != c.closes {
				t.Fatalf("outcomes %v, closes %d; want %v and %d", got, g.closed(), c.outcomes, c.closes)
			}
		})
	}
}

// The mark a run records names the plan's revision, and each card's status, end and revert.
func TestARunRecordsTheCardsAndRevisionItJudged(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("success")
	g.mainChecks("success")
	g.pass()
	g.gatePass()
	g.revert("t-int", g4At(11, 0))
	g.pass()
	g.gatePass()
	p := g4Criteria()
	p.Criteria = append(p.Criteria, factoryd.PlanCriterion{ID: "c4", Kind: factoryd.CriterionInvariant, Claim: "the suite is still green", Suite: "./..."})
	g.filePlan(p)
	g.pass()
	g.gatePass()
	var marks []string
	for _, r := range g.gateRuns() {
		marks = append(marks, fmt.Sprint(r["cards"]))
	}
	const cards = "card-foundation:done@2026-10-01T09:00:00Z t-int:done@2026-10-01T10:00:00Z"
	want := []string{"rev 1 " + cards, "rev 1 " + cards + " reverted", "rev 2 " + cards + " reverted"}
	if !slices.Equal(marks, want) {
		t.Fatalf("marks %q, want %q", marks, want)
	}
}

var _ = time.Now
