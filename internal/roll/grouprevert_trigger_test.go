package roll_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The end of a human's off-main replan of the whole plan stops the plan's
// started cards as the replan's press does: the card whose open pull
// request is the plan's criteria-gate trigger is no stop and runs on, the
// other started card stops.
func TestTheRevertEndOfAnOffMainReplanSparesTheTrigger(t *testing.T) {
	e := newEndRig(t)
	ctx := t.Context()
	plan := `{"summary":"s","cards":[{"key":"api","role":"integration"},{"key":"ui","role":"feature"}],"criteria":[{"id":"k1","kind":"test"}]}`
	if _, err := e.s.AddPlanRevision(ctx, "p", json.RawMessage(plan), "sha-1"); err != nil {
		t.Fatal(err)
	}
	e.f.Commit(grRepo, "card-tr", "api", map[string]string{"api.go": "package api\n"})
	pr := e.f.AddPull(grRepo, "", "card-tr", "main", e.f.BotUser, "api")
	n := e.f.AddIssue(grRepo, e.f.BotUser, "ui", "").Number
	for _, k := range []kernel.Task{
		{ID: "tr", PlanKey: "api", IssueNumber: pr.Number, PRNumber: pr.Number},
		{ID: "n", PlanKey: "ui", IssueNumber: n},
	} {
		k.Kind, k.Track, k.Source, k.Parent, k.Repository, k.Status, k.RiskClass, k.BudgetEUR, k.Objective = "agent", policy.TrackDirect, kernel.SourcePlan, "p", grRepo, "queued", "standard", 1, "o"
		if err := e.s.CreateTask(ctx, k); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.DB().Exec(`UPDATE tasks SET status = 'running', plan_revision = 1 WHERE id = $1`, k.ID); err != nil {
			t.Fatal(err)
		}
	}
	e.land()
	e.endedAs("merged", 2*time.Minute)

	e.r.RevertPausePass(ctx)

	steps := e.steps("group_reverted")
	if len(steps) != 1 {
		t.Fatalf("group_reverted steps %v, want one", steps)
	}
	stops, _ := steps[0]["stops"].([]any)
	if !slices.Equal(stops, []any{"n"}) {
		t.Fatalf("the revert end's stops %v, want n alone", stops)
	}
	if tr, k := e.task("tr"), e.task("n"); tr.Status != "running" || k.Status != "closed" {
		t.Fatalf("tr %s, n %s; want the trigger running and n closed", tr.Status, k.Status)
	}
}
