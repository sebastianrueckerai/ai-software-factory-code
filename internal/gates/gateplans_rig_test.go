package gates_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const g3Plan = "t-plan"

// g3CriteriaPlan is a plan whose criteria are a test one (c1), a human one (c2) and an
// invariant one (c3), and whose cards are foundation and integration.
func g3CriteriaPlan() plans.Plan {
	return plans.Plan{
		Summary: "the plan",
		Criteria: []plans.PlanCriterion{
			{ID: "c1", Kind: plans.CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
			{ID: "c2", Kind: plans.CriterionHuman, Claim: "the feature reads well"},
			{ID: "c3", Kind: plans.CriterionInvariant, Suite: "./..."},
		},
		Cards: []plans.PlanCard{
			{Key: "foundation", Role: "feature", Title: "Foundation", Directories: []string{"a"}},
			{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration", Directories: []string{"a"}},
		},
	}
}

// g3Seed replaces the rig's card by plan t-plan with revision p and its issue on the Forgejo,
// in status status; it files no card.
func g3Seed(r *rig, p plans.Plan, status string) {
	r.t.Helper()
	exec(r.t, r.pg, `DELETE FROM tasks`)
	b, err := json.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	issue := r.fj.AddIssue(repoFull, r.fj.BotUser, "the plan", "the plan body")
	g3Task(r, kernel.Task{ID: g3Plan, Status: status, Source: kernel.SourceChat, IssueNumber: issue.Number})
	exec(r.t, r.pg, `UPDATE tasks SET track = 'plan' WHERE id = $1`, g3Plan)
	if _, err := r.pg.AddPlanRevision(r.t.Context(), g3Plan, b, "sha"); err != nil {
		r.t.Fatal(err)
	}
}

// g3Task stores a task of the rig's repository; an ended one carries its finish.
func g3Task(r *rig, t kernel.Task) {
	r.t.Helper()
	t.Kind, t.Track, t.Repository, t.BudgetEUR = "agent", "direct", repoFull, 5
	if t.Objective == "" {
		t.Objective = "the card " + t.ID
	}
	if slices.Contains(factoryd.FinalStatuses, t.Status) && t.FinishedAt == nil {
		at := time.Now().Add(-48 * time.Hour)
		t.FinishedAt = &at
	}
	if err := r.pg.CreateTask(r.t.Context(), t); err != nil {
		r.t.Fatal(err)
	}
}

// g3Card files card key of plan t-plan under id in status status.
func g3Card(r *rig, id, key, status string) {
	r.t.Helper()
	g3Task(r, kernel.Task{ID: id, Status: status, Source: kernel.SourcePlan, Parent: g3Plan, PlanKey: key})
}

// g3Merge gives card id a merge commit and the records of a pull request that merged at
// the head its criteria gate judged an hour before.
func g3Merge(r *rig, id string) {
	r.t.Helper()
	at := time.Now().Add(-48 * time.Hour)
	exec(r.t, r.pg, `UPDATE tasks SET merge_commit = 'abc' WHERE id = $1`, id)
	g3Judged(r, id, at.Add(-time.Hour), "h-"+id)
	g3Event(r, id, kernel.EventPullRequestMerged, at, map[string]any{"by": gateresults.MergeUser, "head": "h-" + id})
}

// g3Judged records that card id's criteria gate judged head at at.
func g3Judged(r *rig, id string, at time.Time, head string) {
	r.t.Helper()
	g3Event(r, id, kernel.EventCriteriaJudged, at, map[string]any{"head": head})
}

func g3Event(r *rig, id, kind string, at time.Time, detail map[string]any) {
	r.t.Helper()
	if _, err := r.pg.Record(r.t.Context(), kernel.Event{TaskID: id, Repository: repoFull, Kind: kind, At: at, Detail: detail}); err != nil {
		r.t.Fatal(err)
	}
}

// g3Put stores rows as source's on card id.
func g3Put(r *rig, id, source, by string, rows ...gateresults.CriterionVerdict) {
	r.t.Helper()
	if err := r.pg.PutCriteriaVerdicts(r.t.Context(), id, source, by, rows); err != nil {
		r.t.Fatal(err)
	}
}

// g3Setup is the criteria plan with its foundation card done and its integration card in
// status; a done integration card is merged.
func g3Setup(t *testing.T, status string) *rig {
	t.Helper()
	r := newRig(t, nil)
	g3Seed(r, g3CriteriaPlan(), "done")
	g3Card(r, "card-foundation", "foundation", "done")
	g3Card(r, "t-int", "integration", status)
	if status == "done" {
		g3Merge(r, "t-int")
	}
	return r
}

// g3Events are the kinds of card id's events, oldest first.
func g3Events(r *rig, id string) []string {
	r.t.Helper()
	rows, err := r.pg.DB().QueryContext(r.t.Context(), `SELECT kind FROM events WHERE task_id = $1 ORDER BY id`, id)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}

// g3Count counts card id's events of kind.
func g3Count(r *rig, id, kind string) int {
	n := 0
	for _, k := range g3Events(r, id) {
		if k == kind {
			n++
		}
	}
	return n
}

// g3Timeline is card id's timeline, one JSON line per step.
func g3Timeline(r *rig, id string) string {
	b, _ := r.objects.Get(r.t.Context(), "sessions/"+id+"/timeline.jsonl")
	return string(b)
}
