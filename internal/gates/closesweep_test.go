package gates_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g7criteria is a plan of three promises: a test, a human's read and an invariant.
func g7criteria() factoryd.Plan {
	return factoryd.Plan{Summary: "the plan", Cards: []factoryd.PlanCard{{Key: "card-1", Role: factoryd.RoleIntegration, Title: "Integration"}}, Criteria: []factoryd.PlanCriterion{
		{ID: "c1", Kind: factoryd.CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
		{ID: "c2", Kind: factoryd.CriterionHuman, Claim: "the feature reads well"},
		{ID: "c3", Kind: factoryd.CriterionInvariant, Suite: "./..."},
	}}
}

// g7hold files plan p on the rig: the plan card t-plan done with an open issue of its own,
// and one card key per status, card-1 first. g7merge gives card key's pull request the
// records of a merge at the head its criteria gate judged.
func g7hold(t *testing.T, r *rig, p factoryd.Plan, statuses ...string) int64 {
	t.Helper()
	ctx := t.Context()
	issue := r.fj.AddIssue(repoFull, "sebastian", "the plan", "")
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: repoFull,
		Source: "webhook", IssueNumber: issue.Number, BudgetEUR: 2, RequiredCapabilities: []string{policy.ClassCoder}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, "t-plan", b, "sha"); err != nil {
		t.Fatal(err)
	}
	for i, status := range statuses {
		id := fmt.Sprintf("card-%d", i+1)
		if err := r.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: status, Repository: repoFull,
			Parent: "t-plan", Source: factoryd.SourcePlan, PlanKey: id, BudgetEUR: 1, RequiredCapabilities: []string{policy.ClassCoder}}); err != nil {
			t.Fatal(err)
		}
	}
	return issue.Number
}

func g7merge(t *testing.T, r *rig, id string) {
	t.Helper()
	fin := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	exec(t, r.pg, `UPDATE tasks SET merge_commit = 'abc', finished_at = $2 WHERE id = $1`, id, fin)
	if _, err := r.pg.Record(t.Context(), kernel.Event{Repository: repoFull, TaskID: id, Kind: factoryd.EventCriteriaJudged, At: fin.Add(-time.Hour), Detail: map[string]any{"head": "h-" + id}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.Record(t.Context(), kernel.Event{Repository: repoFull, TaskID: id, Kind: factoryd.EventPullRequestMerged, At: fin, Detail: map[string]any{"by": factoryd.MergeUser, "head": "h-" + id}}); err != nil {
		t.Fatal(err)
	}
}

func g7unmerge(t *testing.T, r *rig, id string) {
	t.Helper()
	exec(t, r.pg, `UPDATE tasks SET merge_commit = '' WHERE id = $1`, id)
	exec(t, r.pg, `DELETE FROM events WHERE task_id = $1 AND kind = $2`, id, factoryd.EventPullRequestMerged)
}

// g7holds files the same shape twice, for the check against the Close.
func g7holds(t *testing.T, status, merge string) (*rig, *rig) {
	t.Helper()
	build := func() *rig {
		r := newRig(t, nil)
		g7hold(t, r, g7criteria(), status)
		switch merge {
		case "none":
			g7unmerge(t, r, "card-1")
		case "reverted":
			exec(t, r.pg, `UPDATE tasks SET reverted_at = now() WHERE id = 'card-1'`)
		}
		return r
	}
	return build(), build()
}

// g7backdate puts t-plan's plan_closed row a lifetime ago, so the sweep may finish it now.
func g7backdate(t *testing.T, r *rig) {
	t.Helper()
	exec(t, r.pg, `UPDATE events SET at = now() - interval '2 minutes' WHERE task_id = 't-plan' AND kind = 'plan_closed'`)
}

// g7closes are t-plan's plan_closed event rows.
func g7closes(t *testing.T, r *rig) []kernel.Event {
	t.Helper()
	rows, err := r.pg.TaskEventsOfKind(t.Context(), "t-plan", factoryd.EventPlanClosed, 10)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// g7held are t-plan's held-plan cases, oldest first.
func g7held(t *testing.T, r *rig) []factoryd.Case {
	t.Helper()
	cases, err := r.pg.CasesOf(t.Context(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	var out []factoryd.Case
	for _, c := range cases {
		if c.Kind == factoryd.CasePlanHeld {
			out = append(out, c)
		}
	}
	return out
}

func g7status(t *testing.T, r *rig, id string) kernel.Task {
	t.Helper()
	task, ok, err := r.pg.Task(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("task %s: %v, %v", id, ok, err)
	}
	return task
}

func TestAnApproversCloseWaivesOpenPromisesAndTheSweepEndsThePlanOnItsIssue(t *testing.T) {
	r := newRig(t, nil)
	issue := g7hold(t, r, g7criteria(), "done")
	g7merge(t, r, "card-1")
	if _, _, _, err := r.runner.CloseHeldPlan(t.Context(), "t-plan", "mallory", "why", false); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("a writer's close: %v, want ErrNotApprover", err)
	}
	if _, _, _, err := r.runner.CloseHeldPlan(t.Context(), "t-plan", factoryd.ChatUser, "why", true); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("the project agent's close: %v, want ErrNotApprover", err)
	}
	if err := r.runner.CheckClosePlan(t.Context(), "t-plan", factoryd.ChatUser, "why", true); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("the check of the agent's close: %v, want ErrNotApprover", err)
	}
	if err := r.runner.CheckClosePlan(t.Context(), "t-plan", "sebastian", "why", true); err != nil {
		t.Fatalf("the check of an approver's close: %v", err)
	}
	if len(g7closes(t, r)) != 0 {
		t.Fatalf("%d plan_closed rows after refused closes, want none", len(g7closes(t, r)))
	}
	n, words, merged, err := r.runner.CloseHeldPlan(t.Context(), "t-plan", "sebastian", "moved on", true)
	rows, _ := r.pg.CriteriaVerdicts(t.Context(), "card-1")
	if err != nil || n != 3 || len(rows) != 3 {
		t.Fatalf("CloseHeldPlan = %d, %v, rows %d; want 3 waived on the plan card", n, err, len(rows))
	}
	if want := "closed by sebastian: moved on; its merged cards stay on main"; words != want || !merged {
		t.Fatalf("words %q merged %t, want %q and true", words, merged, want)
	}
	g7backdate(t, r)
	if len(g7closes(t, r)) != 1 {
		t.Fatalf("plan_closed rows %d, want 1", len(g7closes(t, r)))
	}
	for _, row := range rows {
		if row.Verdict != "waived" || row.Source != factoryd.CriteriaSourceApprover || row.Evidence != "moved on" {
			t.Fatalf("row %+v, want the approver's waiver for moved on", row)
		}
	}
	r.runner.CriteriaPass(t.Context())
	plan := g7status(t, r, "t-plan")
	if plan.Status != "closed" || plan.ClosingReason != "closed by sebastian: moved on; its merged cards stay on main" || r.fj.Issue(repoFull, issue).State != "closed" {
		t.Fatalf("plan %q for %q, issue %s; want closed for the words", plan.Status, plan.ClosingReason, r.fj.Issue(repoFull, issue).State)
	}
	comments := r.fj.Issue(repoFull, issue).Comments
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "closed by sebastian: moved on") {
		t.Fatalf("comments %v, want the closing words once", comments)
	}
}

func TestTheSweepEndsAHeldPlanWhoseEveryPromiseWasSettledAndWithdrawsItsAsk(t *testing.T) {
	r := newRig(t, nil)
	g7hold(t, r, g7criteria(), "done")
	g7merge(t, r, "card-1")
	exec(t, r.pg, `UPDATE tasks SET status = 'closed' WHERE id = 't-plan'`)
	r.runner.CriteriaPass(t.Context())
	if len(g7held(t, r)) != 1 {
		t.Fatalf("asks %+v, want the hold's ask", g7held(t, r))
	}
	rows := []factoryd.CriterionVerdict{
		{Criterion: "c1", Verdict: "waived", Evidence: "moved", Kind: factoryd.CriterionTest},
		{Criterion: "c2", Verdict: "waived", Evidence: "moved", Kind: factoryd.CriterionHuman},
		{Criterion: "c3", Verdict: "waived", Evidence: "moved", Kind: factoryd.CriterionInvariant}}
	if err := r.pg.PutCriteriaVerdicts(t.Context(), "card-1", factoryd.CriteriaSourceApprover, "sebastian", rows); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	if len(g7closes(t, r)) != 1 {
		t.Fatalf("plan_closed rows %d, want the factory's close", len(g7closes(t, r)))
	}
	for _, c := range g7held(t, r) {
		if c.Status == factoryd.CaseOpen || c.Status == factoryd.CaseAtHuman {
			t.Fatalf("the held ask %d stands %s on the closed plan", c.ID, c.Status)
		}
	}
}

func TestAPlanHoldingAMergeByARowAloneRefusesAWriter(t *testing.T) {
	r := newRig(t, nil)
	g7hold(t, r, g7criteria(), "done")
	g7unmerge(t, r, "card-1")
	if merged, err := r.pg.PlanMerged(t.Context(), "t-plan"); err != nil || merged {
		t.Fatalf("PlanMerged with no commit and no row = %t, %v; want false", merged, err)
	}
	if _, err := r.pg.Record(t.Context(), kernel.Event{Repository: repoFull, TaskID: "card-1", Kind: factoryd.EventPullRequestMerged}); err != nil {
		t.Fatal(err)
	}
	if merged, err := r.pg.PlanMerged(t.Context(), "t-plan"); err != nil || !merged {
		t.Fatalf("PlanMerged with a pull_request_merged row = %t, %v; want true", merged, err)
	}
	if _, _, _, err := r.runner.CloseHeldPlan(t.Context(), "t-plan", "mallory", "why", false); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("a writer's Close: %v, want ErrNotApprover", err)
	}
	if err := r.runner.CheckClosePlan(t.Context(), "t-plan", "mallory", "why", false); !errors.Is(err, factoryd.ErrNotApprover) {
		t.Fatalf("a writer's check: %v, want ErrNotApprover", err)
	}
}

func TestMetPromisesWaitForARunningCard(t *testing.T) {
	r := newRig(t, nil)
	issue := g7hold(t, r, g7criteria(), "done", "running")
	g7merge(t, r, "card-1")
	rows := []factoryd.CriterionVerdict{
		{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest},
		{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman},
		{Criterion: "c3", Verdict: "met", Kind: factoryd.CriterionInvariant}}
	if err := r.pg.PutCriteriaVerdicts(t.Context(), "card-1", "review", factoryd.FactoryDecider, rows); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	if len(g7closes(t, r)) != 0 {
		t.Fatalf("plan_closed recorded with card-2 running")
	}
	exec(t, r.pg, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 'card-2'`)
	r.runner.CriteriaPass(t.Context())
	if len(g7closes(t, r)) != 1 {
		t.Fatalf("plan_closed rows %d once card-2 ended, want 1", len(g7closes(t, r)))
	}
	if c := r.fj.Issue(repoFull, issue).Comments; !slices.ContainsFunc(c, func(x forgetest.Comment) bool {
		return strings.Contains(x.Body, "Every criterion of this plan is met or waived")
	}) {
		t.Fatalf("comments %v, want the met close's words", c)
	}
}

func TestTheHeldAskGivesWayToANewSetAndASettledAskHoldsThePlanOpen(t *testing.T) {
	r := newRig(t, nil)
	g7hold(t, r, g7criteria(), "done")
	g7merge(t, r, "card-1")
	exec(t, r.pg, `UPDATE tasks SET status = 'closed' WHERE id = 't-plan'`)
	r.runner.CriteriaPass(t.Context())
	if len(g7held(t, r)) != 1 {
		t.Fatalf("asks %+v, want the hold's ask of 3", g7held(t, r))
	}
	if err := r.pg.PutCriteriaVerdicts(t.Context(), "card-1", factoryd.CriteriaSourceApprover, "sebastian",
		[]factoryd.CriterionVerdict{{Criterion: "c1", Verdict: "waived", Evidence: "moved", Kind: factoryd.CriterionTest}}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	held := g7held(t, r)
	live := 0
	var open []any
	for _, c := range held {
		if c.Status == factoryd.CaseAtHuman {
			live++
			open = c.Facts["open"].([]any)
		}
	}
	if live != 1 || len(held) != 2 || len(open) != 2 {
		t.Fatalf("asks %+v, want the one live ask of 2 open promises of 3", held)
	}
	var id int64
	for _, c := range held {
		if c.Status == factoryd.CaseAtHuman {
			id = c.ID
		}
	}
	if _, err := r.runner.Act(t.Context(), factoryd.ActInput{TaskID: "t-plan", CaseID: id, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3, Res: factoryd.Resolution{Action: factoryd.ActSettle}}); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(t.Context())
	live, closes := 0, len(g7closes(t, r))
	for _, c := range g7held(t, r) {
		if c.Status == factoryd.CaseAtHuman {
			live++
		}
	}
	if live != 0 || closes != 0 {
		t.Fatalf("%d live asks and %d plan_closed rows after the settle, want the ask settled and the plan held", live, closes)
	}
}

func TestTheFinishOfACloseRetriesAfterAFailedComment(t *testing.T) {
	r := newRig(t, nil)
	issue := g7hold(t, r, g7criteria(), "done")
	g7merge(t, r, "card-1")
	if _, _, _, err := r.runner.CloseHeldPlan(t.Context(), "t-plan", "sebastian", "moved on", true); err != nil {
		t.Fatal(err)
	}
	g7backdate(t, r)
	r.fj.FailTimes("GET /api/v1/repos/"+repoFull+"/issues/"+fmt.Sprint(issue)+"/comments", 1, 500, `{"message":"blip"}`)
	r.runner.CriteriaPass(t.Context())
	if plan := g7status(t, r, "t-plan"); plan.Status == "closed" || len(r.fj.Issue(repoFull, issue).Comments) != 0 {
		t.Fatalf("the finish went past its failed comment: %q, comments %v", plan.Status, r.fj.Issue(repoFull, issue).Comments)
	}
	r.runner.CriteriaPass(t.Context())
	plan := g7status(t, r, "t-plan")
	comments := r.fj.Issue(repoFull, issue).Comments
	if plan.Status != "closed" || len(comments) != 1 || !strings.Contains(comments[0].Body, "closed by sebastian: moved on") {
		t.Fatalf("the next pass: %q, comments %v; want the words once and the plan closed", plan.Status, comments)
	}
}
