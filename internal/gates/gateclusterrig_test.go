package gates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const g4Plan = "t-plan"

// g4Day is the day the plan's cards end on; g4At is an hour of it.
var g4Day = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func g4At(h, m int) time.Time {
	return g4Day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

// g4Rig is the rig with plan t-plan, done, whose revision holds two invariant criteria, c1 and c3,
// judged by the required checks of a head, and the cards the test files: "integ" is the plan's
// integration card, "found" a foundation card.
type g4Rig struct {
	*rig
}

// g4New files plan t-plan in status done with criteria c1 and c3 over an integration card and a
// foundation card, and no card yet.
func g4New(t *testing.T) *g4Rig { return g4NewIn(t, nil) }

// g4NewIn is g4New under a policy tree change edits before it is recorded.
func g4NewIn(t *testing.T, change func(*policy.Tree)) *g4Rig {
	t.Helper()
	g := &g4Rig{newRig(t, change)}
	if err := g.pg.CreateTask(t.Context(), kernel.Task{ID: g4Plan, Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: repoFull,
		Process: "maintenance", RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 2, CreatedAt: g4At(6, 0)}); err != nil {
		t.Fatal(err)
	}
	g.filePlan(g4Criteria())
	return g
}

// g4Criteria is two invariants, c1 and c3.
func g4Criteria() factoryd.Plan {
	return factoryd.Plan{Summary: "s", Cards: []factoryd.PlanCard{
		{Key: "foundation", Role: factoryd.RoleFoundation, Title: "t", Brief: "b"},
		{Key: "integ", Role: factoryd.RoleIntegration, Title: "t", Brief: "b"},
	}, Criteria: []factoryd.PlanCriterion{
		{ID: "c1", Kind: factoryd.CriterionInvariant, Claim: "the suite is green", Suite: "./..."},
		{ID: "c3", Kind: factoryd.CriterionInvariant, Claim: "the suite stays green", Suite: "./..."},
	}}
}

// filePlan files p as the next revision of plan t-plan.
func (g *g4Rig) filePlan(p factoryd.Plan) {
	g.t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(g.t.Context(), g4Plan, b, fmt.Sprintf("sha%d", time.Now().UnixNano())); err != nil {
		g.t.Fatal(err)
	}
}

// card files card id of plan t-plan under key, in status, ended at finished.
func (g *g4Rig) card(id, key, status string, finished time.Time) {
	g.t.Helper()
	task := kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: status, Repository: repoFull, Source: factoryd.SourcePlan, Parent: g4Plan, PlanKey: key,
		Objective: id, BudgetEUR: 5, RequiredCapabilities: []string{policy.ClassCoder}, CreatedAt: finished}
	if kernel.Final(status) || status == "merged" {
		task.FinishedAt = &finished
	}
	if err := g.pg.CreateTask(g.t.Context(), task); err != nil {
		g.t.Fatal(err)
	}
}

// integ files the integration card t-int in status; withPR gives it the rig's pull request, merged
// at the rig's head at 9:30 when status is done.
func (g *g4Rig) integ(status string, withPR bool) {
	g.t.Helper()
	g.card("t-int", "integ", status, g4At(10, 0))
	if withPR {
		exec(g.t, g.pg, `UPDATE tasks SET pr_number = $2 WHERE id = $1`, "t-int", g.pr)
	}
	if status == "done" {
		g.merged("t-int", g.head, g4At(9, 30))
	}
}

// checks sets the state of the one required check of the rig's head.
func (g *g4Rig) checks(state string) { g.fj.AddStatus(repoFull, g.head, "ci", state) }

// closePlan ends plan t-plan as closed, as a human closing its issue does.
func (g *g4Rig) closePlan() {
	g.t.Helper()
	exec(g.t, g.pg, `UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = $1`, g4Plan)
}

// merged makes card id hold a merge: its commit, and the record of its pull request merged at at, at
// head, whose criteria the gate judged an hour before.
func (g *g4Rig) merged(id, head string, at time.Time) {
	g.t.Helper()
	exec(g.t, g.pg, `UPDATE tasks SET merge_commit = $2 WHERE id = $1`, id, "mc-"+id)
	g.record(id, factoryd.EventCriteriaJudged, at.Add(-time.Hour), map[string]any{"pr": 9, "head": head})
	g.record(id, factoryd.EventPullRequestMerged, at, map[string]any{"pr": 9, "by": factoryd.MergeUser, "head": head})
}

// record stores an event of card id at at.
func (g *g4Rig) record(id, kind string, at time.Time, detail map[string]any) {
	g.t.Helper()
	if _, err := g.pg.Record(g.t.Context(), kernel.Event{Repository: repoFull, TaskID: id, Kind: kind, At: at, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: detail}); err != nil {
		g.t.Fatal(err)
	}
}

// setStatus moves card id to status; an ended card ends at finished.
func (g *g4Rig) setStatus(id, status string, finished time.Time) {
	g.t.Helper()
	exec(g.t, g.pg, `UPDATE tasks SET status = $2, finished_at = CASE WHEN $2 IN ('done', 'failed', 'closed', 'merged') THEN $3::timestamptz END WHERE id = $1`, id, status, finished)
}

// revert marks card id reverted at at.
func (g *g4Rig) revert(id string, at time.Time) {
	g.t.Helper()
	exec(g.t, g.pg, `UPDATE tasks SET reverted_at = $2 WHERE id = $1`, id, at)
}

// verdicts puts gate rows, one per criterion of states ("met" or "unmet"), on card id.
func (g *g4Rig) rows(id string, c1, c3 string) {
	g.t.Helper()
	err := g.pg.PutCriteriaVerdicts(g.t.Context(), id, factoryd.CriteriaSourceGate, factoryd.FactoryDecider, []factoryd.CriterionVerdict{
		{Criterion: "c1", Verdict: c1, Kind: factoryd.CriterionInvariant}, {Criterion: "c3", Verdict: c3, Kind: factoryd.CriterionInvariant}})
	if err != nil {
		g.t.Fatal(err)
	}
}

// mainChecks sets the state of the one required check of main's head.
func (g *g4Rig) mainChecks(state string) {
	g.fj.AddStatus(repoFull, g.fj.Branch(repoFull, "main"), "ci", state)
}

// pass runs the criteria pass.
func (g *g4Rig) pass() { g.runner.CriteriaPass(g.t.Context()) }

// gatePass runs the criteria gate pass.
func (g *g4Rig) gatePass() { g.runner.CriteriaGatePass(g.t.Context()) }

// settle runs the pass, the gate pass and the pass again, n times.
func (g *g4Rig) settle(n int) {
	for range n {
		g.pass()
		g.gatePass()
		g.pass()
	}
}

// count is how many events of kind plan t-plan holds.
func (g *g4Rig) count(kind string) int {
	g.t.Helper()
	var n int
	if err := queryRow(g.t, g.pg.DB(), `SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, g4Plan, kind).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

// closed is how many plan_closed events plan t-plan holds.
func (g *g4Rig) closed() int { return g.count(factoryd.EventPlanClosed) }

// outcomes are the outcomes of the criteria gate's records on plan t-plan, oldest first, with the
// attempt each carries.
func (g *g4Rig) outcomes() []string {
	g.t.Helper()
	rows, err := g.pg.DB().QueryContext(g.t.Context(), `SELECT detail->>'outcome' || '#' || COALESCE(detail->>'attempt', '') FROM events
		WHERE task_id = $1 AND kind = $2 ORDER BY id`, g4Plan, factoryd.EventCriteriaGateRun)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// ran is the outcomes without the starts.
func (g *g4Rig) ran() []string {
	return slices.DeleteFunc(g.outcomes(), func(s string) bool { return strings.HasPrefix(s, "started#") })
}

// pending are the plan's pending approval requests.
func (g *g4Rig) pending() []factoryd.ApprovalRequest {
	g.t.Helper()
	out, err := g.pg.ApprovalRequests(context.Background(), "pending")
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

const g4Gap = "criteria not met once every card of the plan ended: "

// planTimeline is plan t-plan's timeline, one JSON line per step.
func (g *g4Rig) planTimeline() string {
	b, _ := g.objects.Get(g.t.Context(), "sessions/"+g4Plan+"/timeline.jsonl")
	return string(b)
}

// gateRuns are the details of the outcome records (not the starts) of the criteria gate on plan t-plan, oldest first.
func (g *g4Rig) gateRuns() []map[string]any {
	g.t.Helper()
	rows, err := g.pg.DB().QueryContext(g.t.Context(), `SELECT detail FROM events WHERE task_id = $1 AND kind = $2 AND detail->>'outcome' <> 'started' ORDER BY id`, g4Plan, factoryd.EventCriteriaGateRun)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var b []byte
		var m map[string]any
		if err := rows.Scan(&b); err != nil {
			g.t.Fatal(err)
		}
		if err := jsonUnmarshal(string(b), &m); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// mainHead is main's head.
func (g *g4Rig) mainHead() string { return g.fj.Branch(repoFull, "main") }

// base files the foundation card merged and the integration card in status, with the plan done.
func (g *g4Rig) base(status string, withPR bool) {
	g.t.Helper()
	g.card("card-foundation", "foundation", "done", g4At(9, 0))
	g.merged("card-foundation", "h1", g4At(9, 0))
	g.integ(status, withPR)
}

// timelineStep is the last step named step of plan id's timeline.
func (g *g4Rig) timelineStep(id, step string) map[string]any {
	g.t.Helper()
	b, _ := g.objects.Get(g.t.Context(), "sessions/"+id+"/timeline.jsonl")
	var last map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if err := jsonUnmarshal(line, &m); err == nil && m["step"] == step {
			last = m
		}
	}
	if last == nil {
		g.t.Fatalf("no %s step on %s's timeline: %s", step, id, b)
	}
	return last
}
