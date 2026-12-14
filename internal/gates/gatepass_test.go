package gates_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	g4StatusRoute = "GET /api/v1/repos/{owner}/{repo}/commits/{ref}/status"
	g4PullRoute   = "GET /api/v1/repos/{owner}/{repo}/pulls/{n}"
	g4NoRoom      = "the card's ceiling left no room for the gate"
)

// g4Funded is a done plan whose integration card (the rig's pull request, merged, green) holds
// budget and spent.
func g4Funded(t *testing.T, budget, spent float64) *g4Rig {
	t.Helper()
	g := g4New(t)
	g.base("done", true)
	g.checks("success")
	exec(t, g.pg, `UPDATE tasks SET budget_eur = $2, spent_eur = $3, ceiling_eur = 10 WHERE id = $1`, "t-int", budget, spent)
	return g
}

func g4NoCeiling(g *g4Rig) { exec(g.t, g.pg, `UPDATE tasks SET ceiling_eur = NULL WHERE id = 't-int'`) }

// budget is card id's budget.
func (g *g4Rig) budget(id string) float64 {
	g.t.Helper()
	task, ok, err := g.pg.Task(g.t.Context(), id)
	if err != nil || !ok {
		g.t.Fatal(ok, err)
	}
	return task.BudgetEUR
}

// A done plan whose gate-judged criteria hold no row waits for the gate instead of asking. The
// gate runs on the integration card with the policy's reserve free, raised by what its spend left
// short of it, and its rows close the plan with no ask.
func TestTheCriteriaGateRunsOnTheReserveItRaises(t *testing.T) {
	for _, c := range []struct {
		name          string
		spent, budget float64
	}{
		{"spent", 5, 5.4},
		{"part left, under the reserve", 4.8, 5.2},
		{"budget left", 1, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4Funded(t, 5, c.spent)
			g.pass()
			if p := g.pending(); len(p) != 0 || len(g.outcomes()) != 0 {
				t.Fatalf("before the gate pass: pending %+v, outcomes %v; want the plan waiting", p, g.outcomes())
			}
			g.gatePass()
			g.pass()
			g.gatePass()
			if got := g.ran(); !slices.Equal(got, []string{"ran#1"}) {
				t.Fatalf("outcomes %v, want one run", got)
			}
			if got := g.budget("t-int"); got != c.budget {
				t.Errorf("budget %.2f, want %.2f", got, c.budget)
			}
			if p := g.pending(); len(p) != 0 || g.closed() != 1 {
				t.Errorf("pending %+v, closes %d; want the plan closed with no ask", p, g.closed())
			}
		})
	}
}

// A gate that outlives the pass's context finishes and writes its rows all the same.
func TestAGateThatOutlivesThePassStillWritesItsRows(t *testing.T) {
	g := g4Funded(t, 5, 1)
	pass, cancel := context.WithCancel(t.Context())
	defer cancel()
	g.fj.Before(g4StatusRoute, func(int) { cancel() })
	g.pass()
	g.runner.CriteriaGatePass(pass)
	g.pass()
	if p := g.pending(); len(p) != 0 || g.closed() != 1 || !slices.Equal(g.ran(), []string{"ran#1"}) {
		t.Errorf("pending %+v, closes %d, outcomes %v; want the plan closed by the late gate", p, g.closed(), g.ran())
	}
}

// A gate pass makes the runs, opens the ask and leaves the budget that a cut, unrecorded or
// unreadable gate calls for. A cut gate runs once more, then the human is asked, and the card's
// ceiling bounds the reserve it raises.
func TestTheGatePassRunsAndAsksOnWhatTheRunLeaves(t *testing.T) {
	dropGateRecords := func(g *g4Rig, all bool) {
		cond := `NEW.kind = '` + kernel.EventCriteriaGateRun + `'`
		if !all {
			cond += ` AND NEW.detail->>'outcome' <> 'started'`
		}
		exec(g.t, g.pg, `CREATE OR REPLACE FUNCTION g4_drop() RETURNS trigger AS $$ BEGIN RETURN NULL; END $$ LANGUAGE plpgsql`)
		exec(g.t, g.pg, `CREATE TRIGGER g4_drop BEFORE INSERT ON events FOR EACH ROW WHEN (`+cond+`) EXECUTE FUNCTION g4_drop()`)
		g.t.Cleanup(func() { _, _ = g.pg.DB().ExecContext(context.Background(), `DROP TRIGGER IF EXISTS g4_drop ON events`) })
	}
	statusDown := func(g *g4Rig) { g.fj.Fail(g4StatusRoute, 500, `{"message":"down"}`) }
	for _, c := range []struct {
		name         string
		spent        float64
		arrange      func(*g4Rig)
		settles      int
		outcomes     []string // the records of the gate, starts included
		asks         int
		kind, reason string
		budget       float64
	}{
		{"cut twice", 5, statusDown, 4, []string{"started#1", "cut#1", "started#2", "cut#2"}, 1, factoryd.ApprovalCriteriaRerun, "", 5.4},
		{"a lost outcome is a cut", 5, func(g *g4Rig) { statusDown(g); dropGateRecords(g, false) }, 5, []string{"started#1", "started#2"}, 1, factoryd.ApprovalCriteriaRerun, "", 5.4},
		{"an unrecorded start runs no gate", 5, func(g *g4Rig) { statusDown(g); dropGateRecords(g, true) }, 2, nil, 0, "", "", 5.4},
		{"a card ceiling with no room", 5, func(g *g4Rig) {
			exec(g.t, g.pg, `UPDATE tasks SET ceiling_eur = 5.2, issue_number = 2 WHERE id = 't-int'`)
		}, 1, []string{"no_room#1"}, 1, "", g4NoRoom, 5},
		{"the policy ceiling, none left", 5, g4NoCeiling, 1, []string{"no_room#1"}, 1, "", g4NoRoom, 5},
		{"the policy ceiling, the reserve left", 4.6, g4NoCeiling, 1, []string{"started#1", "ran#1"}, 0, "", "", 5},
		{"an overspent card gets the reserve", 5.3, nil, 1, []string{"started#1", "ran#1"}, 0, "", "", 5.7},
		{"a Forgejo server error reads no head", 5, func(g *g4Rig) { g.fj.Fail(g4PullRoute, 500, `{"message":"down"}`) }, 4, nil, 0, "", "", 5},
		{"a missing pull request is cut", 5, func(g *g4Rig) { g.fj.Fail(g4PullRoute, 404, `{"message":"gone"}`) }, 4, []string{"cut#1", "cut#2"}, 1, factoryd.ApprovalCriteriaRerun, "", 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4Funded(t, 5, c.spent)
			if c.arrange != nil {
				c.arrange(g)
			}
			for i := range c.settles {
				g.settle(1)
				if c.name == "cut twice" && i == 0 && len(g.pending()) != 0 {
					t.Fatalf("asked after the first cut: %+v", g.pending())
				}
			}
			p := g.pending()
			if got := g.outcomes(); !slices.Equal(got, c.outcomes) || len(p) != c.asks {
				t.Fatalf("records %v, pending %+v; want %v and %d asks", got, p, c.outcomes, c.asks)
			}
			if c.asks == 1 && (c.kind != "" && p[0].Kind != c.kind || !strings.Contains(p[0].Reason, c.reason)) {
				t.Errorf("ask %+v, want kind %q naming %q", p[0], c.kind, c.reason)
			}
			if got := g.budget("t-int"); got != c.budget {
				t.Errorf("budget %.2f, want %.2f", got, c.budget)
			}
		})
	}
}

var _ = fmt.Sprint
