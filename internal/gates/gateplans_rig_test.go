package gates_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const g3Plan = "t-plan"

// g3CriteriaPlan is a plan whose criteria are a test one (c1), a human one (c2) and an
// invariant one (c3), and whose cards are foundation and integration.
func g3CriteriaPlan() factoryd.Plan {
	return factoryd.Plan{
		Summary: "the plan",
		Criteria: []factoryd.PlanCriterion{
			{ID: "c1", Kind: factoryd.CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
			{ID: "c2", Kind: factoryd.CriterionHuman, Claim: "the feature reads well"},
			{ID: "c3", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: "feature", Title: "Foundation", Directories: []string{"a"}},
			{Key: "integration", Role: factoryd.RoleIntegration, Title: "Integration", Directories: []string{"a"}},
		},
	}
}

// g3Seed replaces the rig's card by plan t-plan with revision p and its issue on the Forgejo,
// in status status; it files no card.
func g3Seed(r *rig, p factoryd.Plan, status string) {
	r.t.Helper()
	exec(r.t, r.pg, `DELETE FROM tasks`)
	b, err := json.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	issue := r.fj.AddIssue(repoFull, r.fj.BotUser, "the plan", "the plan body")
	g3Task(r, kernel.Task{ID: g3Plan, Status: status, Source: factoryd.SourceChat, IssueNumber: issue.Number})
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
	g3Task(r, kernel.Task{ID: id, Status: status, Source: factoryd.SourcePlan, Parent: g3Plan, PlanKey: key})
}

// g3Merge gives card id a merge commit and the records of a pull request that merged at
// the head its criteria gate judged an hour before.
func g3Merge(r *rig, id string) {
	r.t.Helper()
	at := time.Now().Add(-48 * time.Hour)
	exec(r.t, r.pg, `UPDATE tasks SET merge_commit = 'abc' WHERE id = $1`, id)
	g3Judged(r, id, at.Add(-time.Hour), "h-"+id)
	g3Event(r, id, factoryd.EventPullRequestMerged, at, map[string]any{"by": factoryd.MergeUser, "head": "h-" + id})
}

// g3Judged records that card id's criteria gate judged head at at.
func g3Judged(r *rig, id string, at time.Time, head string) {
	r.t.Helper()
	g3Event(r, id, factoryd.EventCriteriaJudged, at, map[string]any{"head": head})
}

func g3Event(r *rig, id, kind string, at time.Time, detail map[string]any) {
	r.t.Helper()
	if _, err := r.pg.Record(r.t.Context(), kernel.Event{TaskID: id, Repository: repoFull, Kind: kind, At: at, Detail: detail}); err != nil {
		r.t.Fatal(err)
	}
}

// g3Put stores rows as source's on card id.
func g3Put(r *rig, id, source, by string, rows ...factoryd.CriterionVerdict) {
	r.t.Helper()
	if err := r.pg.PutCriteriaVerdicts(r.t.Context(), id, source, by, rows); err != nil {
		r.t.Fatal(err)
	}
}

// g3Rows are card id's verdict rows by criterion, then source.
func g3Rows(r *rig, id string) []factoryd.CriterionVerdict {
	r.t.Helper()
	rows, err := r.pg.CriteriaVerdicts(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	slices.SortFunc(rows, func(a, b factoryd.CriterionVerdict) int {
		return cmpStr(a.Criterion+"/"+a.Source, b.Criterion+"/"+b.Source)
	})
	return rows
}

func cmpStr(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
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

// g3Unmerge removes the records of card id's merge.
func g3Unmerge(r *rig, id string) {
	r.t.Helper()
	exec(r.t, r.pg, `UPDATE tasks SET merge_commit = '' WHERE id = $1`, id)
	exec(r.t, r.pg, `DELETE FROM events WHERE task_id = $1 AND kind = $2`, id, factoryd.EventPullRequestMerged)
}

// g3Dues are the details of the plan's delta catches of kind kind.
func g3Catches(r *rig, kind string) []string {
	r.t.Helper()
	cs, err := r.pg.PlanCatches(r.t.Context(), g3Plan)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		if c.Kind == kind {
			out = append(out, c.Detail)
		}
	}
	return out
}

// nowish is a time a day ago.
func (r *rig) nowish() time.Time { return time.Now().Add(-24 * time.Hour) }

// g3Set moves task id to status, ending it when the status is final.
func g3Set(r *rig, id, status string) {
	r.t.Helper()
	if slices.Contains(factoryd.FinalStatuses, status) {
		exec(r.t, r.pg, `UPDATE tasks SET status = $1, finished_at = COALESCE(finished_at, now()) WHERE id = $2`, status, id)
		return
	}
	exec(r.t, r.pg, `UPDATE tasks SET status = $1 WHERE id = $2`, status, id)
}

// g3Revision is the plan's newest revision number.
func g3Revision(r *rig) int {
	r.t.Helper()
	rev, ok, err := r.pg.PlanRevision(r.t.Context(), g3Plan, 0)
	if err != nil || !ok {
		r.t.Fatalf("plan revision: %v %v", ok, err)
	}
	return rev.Revision
}

// g3SeedNoCriteria replaces the tasks by plan t-plan without criteria, its issue open, and
// one card per status named card-1, card-2, ...
func g3SeedNoCriteria(r *rig, statuses ...string) {
	r.t.Helper()
	g3Seed(r, factoryd.Plan{Summary: "the plan"}, "done")
	for i, status := range statuses {
		g3Card(r, fmt.Sprintf("card-%d", i+1), fmt.Sprintf("card-%d", i+1), status)
	}
}

// g3TL appends a timeline step of the plan over the rig's object store.
func g3TL(r *rig, step string, detail map[string]any) {
	r.t.Helper()
	tl := factoryd.Timeline{Objects: r.objects}
	if err := tl.Append(r.t.Context(), g3Plan, step, detail); err != nil {
		r.t.Fatal(err)
	}
}

// g3RunsOnMain records a criteria gate run on main's head that met ids, for the plan as it
// stands: started, then ran.
func g3RunsOnMain(r *rig, met []string) {
	r.t.Helper()
	mark := g3Mark(r)
	g3Event(r, g3Plan, factoryd.EventCriteriaGateRun, r.nowish().Add(-time.Hour), map[string]any{"task": "t-int", "outcome": "started", "attempt": 1, "cards": mark})
	detail := map[string]any{"task": "t-int", "pr": int64(0), "commit": "m1", "outcome": "ran", "attempt": 1, "cards": mark}
	if met != nil {
		detail["met"] = strings.Join(met, " ")
	}
	g3Event(r, g3Plan, factoryd.EventCriteriaGateRun, r.nowish().Add(-30*time.Minute), detail)
}

// g3json marshals p.
func g3json(t *testing.T, p factoryd.Plan) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// g3IssueComments are the bodies of the comments on issue n, oldest first.
func g3IssueComments(r *rig, n int64) []string {
	r.t.Helper()
	var out []string
	for _, c := range r.fj.Issue(repoFull, n).Comments {
		out = append(out, c.Body)
	}
	return out
}

// g3Backdate moves task id's events of kind two minutes back, so the minute pass reads them.
func g3Backdate(r *rig, id, kind string) {
	r.t.Helper()
	exec(r.t, r.pg, `UPDATE events SET at = now() - interval '2 minutes' WHERE task_id = $1 AND kind = $2`, id, kind)
}

// unmarshalInto reads plan JSON into p.
func unmarshalInto(b []byte, p *factoryd.Plan) error { return jsonUnmarshal(string(b), p) }

// mustTask is task id, which must exist.
func mustTask(t *testing.T, r *rig, id string) kernel.Task {
	t.Helper()
	tk, ok, err := r.pg.Task(r.t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("task %s: %v %v", id, ok, err)
	}
	return tk
}
