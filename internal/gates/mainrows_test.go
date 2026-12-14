package gates_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A revert the pass marks after the gate's run makes the gate due again on main, where its rows decide.

// The integration card's rows count as main's only when its pull request merged at the head its
// gate judged and no card of the plan changed main after. Any other state runs the gate on main.
func TestTheIntegrationCardsRowsCountForMainOnlyWhenTheJudgedHeadMerged(t *testing.T) {
	for _, c := range []struct {
		name, judged, merged string
		revertedAfter        bool
		runs                 int
	}{
		{"merged at the judged head", "h1", "h1", false, 0},
		{"main moved under the merge ask", "h1", "h2", false, 1},
		{"a human merged another head", "h1", "h3", false, 1},
		{"the gate read another head's checks", "", "h1", false, 1},
		{"a card of the plan reverted after the merge", "h1", "h1", true, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.card("card-foundation", "foundation", "done", g4At(9, 0))
			g.merged("card-foundation", "h0", g4At(9, 0))
			g.card("t-int", "integ", "done", g4At(10, 0))
			exec(g.t, g.pg, `UPDATE tasks SET pr_number = $2, merge_commit = 'mc' WHERE id = $1`, "t-int", g.pr)
			g.record("t-int", kernel.EventCriteriaJudged, g4At(8, 30), map[string]any{"pr": 9, "head": c.judged})
			g.record("t-int", kernel.EventPullRequestMerged, g4At(9, 30), map[string]any{"pr": 9, "by": factoryd.MergeUser, "head": c.merged})
			if c.revertedAfter {
				g.revert("card-foundation", g4At(10, 30))
			}
			g.rows("t-int", "met", "met")
			g.mainChecks("failure")
			g.pass()
			g.gatePass()
			g.pass()
			runs := g.gateRuns()
			if len(runs) != c.runs {
				t.Fatalf("runs %v, want %d", runs, c.runs)
			}
			if c.runs == 0 {
				if g.closed() != 1 {
					t.Fatalf("closes %d, want the plan closed on the rows", g.closed())
				}
				return
			}
			if runs[0]["pr"] != float64(0) || runs[0]["commit"] != g.mainHead() {
				t.Errorf("run %v, want the one on main's head %s", runs[0], g.mainHead())
			}
			if p := g.pending(); g.closed() != 0 || len(p) != 1 || p[0].Reason != g4Gap+"c1, c3" {
				t.Fatalf("closes %d, pending %+v; want the plan open and the gap ask on c1, c3", g.closed(), p)
			}
		})
	}
}

// A run on main that is cut on its head read has withdrawn the rows that judged no head on main;
// the pass visits the plan again and the second run's rows close it.
func TestAPlanWhoseRowsWereWithdrawnIsVisitedAndClosesOnTheSecondRun(t *testing.T) {
	g := g4New(t)
	g.base("closed", false)
	g.rows("t-int", "met", "met")
	g.mainChecks("success")
	g.fj.FailTimes("GET /api/v1/repos/{owner}/{repo}/branches/{branch}", 1, 404, `{"message":"gone"}`)
	g.settle(1)
	if got := g.ran(); !slices.Equal(got, []string{"cut#1"}) {
		t.Fatalf("the first run: outcomes %v, want one cut", got)
	}
	if rows, _ := g.pg.CriteriaVerdicts(t.Context(), "t-int"); len(rows) != 0 || g.closed() != 0 {
		t.Fatalf("rows %+v, closes %d; want the closed card's rows withdrawn", rows, g.closed())
	}
	g.settle(1)
	if got := g.ran(); !slices.Equal(got, []string{"cut#1", "ran#2"}) || g.closed() != 1 {
		t.Fatalf("outcomes %v, closes %d; want the second run on main and the plan closed", got, g.closed())
	}
}

var _ = time.Now
