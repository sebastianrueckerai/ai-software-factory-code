package gates_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
			if err := g.runner.Timeline().Append(t.Context(), g4Plan, "replan", map[string]any{"origin": factoryd.ReplanCut, "card": "t-int"}); err != nil {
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

// An integration card whose work reached main through no pull request of its own leaves the
// criteria to one gate run on main's head, and its rows close the plan with no ask. A merged card
// keeps the gate on its head.
func TestAnIntegrationCardThatPushedNothingLeavesTheCriteriaToTheGateOnMain(t *testing.T) {
	failedIntoDone := func(g *g4Rig) {
		g.integ("failed", false)
		fin := g4At(11, 0)
		if err := g.pg.CreateTask(t.Context(), kernel.Task{ID: factoryd.SuccessorID("t-int"), Kind: "agent", Track: "direct", Status: "done", Repository: repoFull, Source: factoryd.SourceSuccessor,
			Parent: g4Plan, PlanKey: "integ", Objective: "o", BudgetEUR: 5, PRNumber: 12, MergeCommit: "m0", RequiredCapabilities: []string{policy.ClassCoder}, CreatedAt: fin, FinishedAt: &fin}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name   string
		card   func(*g4Rig)
		onPR   bool
		closes int
		runs   int
	}{
		{"closed, no pull request", func(g *g4Rig) { g.integ("closed", false) }, false, 1, 1},
		{"closed, its pull request unmerged", func(g *g4Rig) {
			g.integ("closed", false)
			exec(g.t, g.pg, `UPDATE tasks SET pr_number = 2085 WHERE id = 't-int'`)
		}, false, 1, 1},
		{"done, no pull request", func(g *g4Rig) { g.card("t-int", "integ", "done", g4At(10, 0)) }, false, 1, 1},
		{"failed into a done successor", failedIntoDone, false, 1, 1},
		{"done, its pull request merged", func(g *g4Rig) { g.integ("done", true) }, true, 1, 1},
		{"running", func(g *g4Rig) { g.integ("running", false) }, false, 0, 0},
		{"failed, no successor", func(g *g4Rig) { g.integ("failed", false) }, false, 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.card("card-foundation", "foundation", "done", g4At(9, 0))
			g.merged("card-foundation", "h1", g4At(9, 0))
			c.card(g)
			g.checks("success")
			g.mainChecks("success")
			g.settle(1)
			if g.closed() != c.closes || len(g.pending()) != 0 {
				t.Fatalf("closes %d, pending %+v; want %d closes and no ask", g.closed(), g.pending(), c.closes)
			}
			runs := g.gateRuns()
			if len(runs) != c.runs {
				t.Fatalf("runs %v, want %d", runs, c.runs)
			}
			if c.runs == 0 {
				return
			}
			pr, head := float64(0), g.mainHead()
			if c.onPR {
				pr, head = float64(g.pr), g.head
			}
			if runs[0]["outcome"] != "ran" || runs[0]["pr"] != pr || runs[0]["commit"] != head || runs[0]["task"] != "t-int" {
				t.Fatalf("run %v, want one on t-int with pr %v at %s", runs[0], pr, head)
			}
		})
	}
}

// The gate on main's head keeps its attempts: running checks record pending and spend none, and a
// gate that errors is cut twice before the criteria_rerun ask opens.

// g4Second files plan t-plan2, done, with a merged foundation card and a closed integration card.
func g4Second(g *g4Rig) {
	g.t.Helper()
	ctx := context.Background()
	if err := g.pg.CreateTask(ctx, kernel.Task{ID: "t-plan2", Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: repoFull,
		Process: "maintenance", RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 2, CreatedAt: g4At(6, 0)}); err != nil {
		g.t.Fatal(err)
	}
	b, err := json.Marshal(g4Criteria())
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(ctx, "t-plan2", b, "sha-plan2"); err != nil {
		g.t.Fatal(err)
	}
	for id, key := range map[string]string{"t-plan2-foundation": "foundation", "t-int2": "integ"} {
		status := "done"
		if key == "integ" {
			status = "closed"
		}
		fin := g4At(9, 0)
		if err := g.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: status, Repository: repoFull, Source: factoryd.SourcePlan, Parent: "t-plan2",
			PlanKey: key, Objective: id, BudgetEUR: 5, CeilingEUR: 6, RequiredCapabilities: []string{policy.ClassCoder}, CreatedAt: fin, FinishedAt: &fin}); err != nil {
			g.t.Fatal(err)
		}
	}
	g.merged("t-plan2-foundation", "h2", g4At(9, 0))
}

// A pass with less time left than a whole gate run starts no second run: the plan stays queued and
// runs on the next pass.
func TestAGatePassWithLessTimeThanARunStartsNoSecondRun(t *testing.T) {
	g := g4New(t)
	g.base("closed", false)
	g4Second(g)
	g.mainChecks("success")
	g.pass()
	short, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	g.runner.CriteriaGatePass(short)
	var plans []string
	runsOf := func() []string {
		plans = nil
		rows, err := g.pg.DB().QueryContext(t.Context(), `SELECT task_id FROM events WHERE kind = $1 AND detail->>'outcome' = 'ran' ORDER BY id`, factoryd.EventCriteriaGateRun)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			plans = append(plans, id)
		}
		return plans
	}
	if got := runsOf(); !slices.Equal(got, []string{"t-plan"}) {
		t.Fatalf("a pass of a minute ran %v, want t-plan alone", got)
	}
	g.gatePass()
	if got := runsOf(); !slices.Equal(got, []string{"t-plan", "t-plan2"}) {
		t.Errorf("the next pass ran %v, want t-plan2 after t-plan", got)
	}
}
