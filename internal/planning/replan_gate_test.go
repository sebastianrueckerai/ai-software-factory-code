package planning_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// gateCriteriaPlan is a plan with three criteria (a test, a human and an
// invariant) and the foundation and integration cards.
func gateCriteriaPlan() factoryd.Plan {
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

// gateWorld is plan p (issue 10, one session used, one revision of the
// criteria plan filed, its criteria unsettled) in status, its re-cut
// integration card c (issue 11, revision 1) in review holding pull request
// 12, which is open on the forge.
func gateWorld(t *testing.T, status string) *world {
	t.Helper()
	ctx := context.Background()
	w := newWorld(t)
	w.depsLabels()
	for range 9 {
		w.f.AddIssue(repo, "alice", "filler", "")
	}
	w.f.AddIssue(repo, botUser, "Plan", "the plan", factoryd.LabelPlan, "state/"+status)
	w.f.AddIssue(repo, botUser, "Integration", "the integration card", "agent", "state/in-review")
	head := w.f.Commit(repo, "factory/t-c", "the card's work", map[string]string{"c.go": "package main\n"})
	if pr := w.f.AddPull(repo, "", "factory/t-c", "main", botUser, "Integration"); pr.Number != 12 {
		t.Fatalf("the pull request opened as #%d, want #12", pr.Number)
	}
	w.create(kernel.Task{ID: "p", Kind: "agent", Track: policy.TrackPlan, Source: "webhook", Repository: repo, IssueNumber: 10,
		Status: status, BudgetEUR: 5, Usage: kernel.TaskUsage{Attempts: 1}})
	b, err := json.Marshal(gateCriteriaPlan())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AddPlanRevision(ctx, "p", b, "sha-1"); err != nil {
		t.Fatal(err)
	}
	w.create(kernel.Task{ID: "c", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "p", Repository: repo,
		PlanKey: "integration", PlanRevision: 1, IssueNumber: 11, Status: "in-review", PRNumber: 12, SHA: head})
	w.putTimeline("p", "")
	w.putTimeline("c", "")
	w.withCompletion()
	return w
}

// gateCardAlive fails the test when card c is not still in review or its
// pull request was closed.
func (w *world) gateCardAlive() {
	w.t.Helper()
	if c := w.task("c"); c.Status != "in-review" {
		w.t.Fatalf("the card %s, want still in review", c.Status)
	}
	if w.f.Issue(repo, 12).State != "open" {
		w.t.Fatal("pull request 12 closed")
	}
}

// stepsNamed are task id's timeline lines of step, oldest first.
func (w *world) stepsNamed(id, step string) []map[string]any {
	w.t.Helper()
	var out []map[string]any
	for _, e := range w.depsTimeline(id) {
		if e["step"] == step {
			out = append(out, e)
		}
	}
	return out
}

func mustContain(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("%s lacks %q: %s", what, want, text)
		}
	}
}

// No replan origin but a person's stops a card that holds the gate-trigger
// pull request. A person's Replan press and the check-in's ReplanChild cut
// leave the card alive in review and refuse naming the pull request and the
// gate. A person-origin replan naming the card stops it.
func TestReplanSparesTheGateTriggerCard(t *testing.T) {
	ctx := context.Background()

	w := gateWorld(t, "done")
	note, err := w.runner.Replan(ctx, "p", factoryd.ReplanAsk{By: "sebastian", Comment: "the round changed"})
	if err != nil {
		t.Fatalf("the plan's replan: %v", err)
	}
	mustContain(t, "the plan's replan answer", note, "pull request #12", "criteria-gate trigger", "merge press", "no card stops")
	w.gateCardAlive()
	if n := len(w.stepsNamed("c", "replan_stop")); n != 0 {
		t.Fatalf("the spared card's replan_stop steps: %d, want none", n)
	}

	w = gateWorld(t, "done")
	got, err := w.runner.ReplanChild(ctx, "c", "the round changed")
	if err != nil || got.Reason != "" {
		t.Fatalf("ReplanChild = %+v, %v; want a refusal", got, err)
	}
	mustContain(t, "ReplanChild's refusal", got.Refused, "pull request #12", "criteria-gate trigger", "merge press")
	w.gateCardAlive()
	if n := len(w.stepsNamed("c", "replan_stop")); n != 0 {
		t.Fatalf("the refused cut's replan_stop steps: %d, want none", n)
	}

	w = gateWorld(t, "done")
	note, err = w.runner.Replan(ctx, "c", factoryd.ReplanAsk{By: "sebastian", Comment: "stop this card for the new round"})
	if err != nil {
		t.Fatalf("the person's replan naming the card: %v", err)
	}
	if c := w.task("c"); c.Status != "closed" {
		t.Fatalf("the named card %s, want closed at the person's ask", c.Status)
	}
	if want := "Plan #10 goes back to the planner: 1 card stops, and its work stays on its branch."; note != want {
		t.Fatalf("the person's stop note = %q, want %q", note, want)
	}
	if w.f.Issue(repo, 12).State != "closed" {
		t.Fatal("the stopped card's pull request stays open")
	}
}

// A pull request read that fails at the guard's decision refuses the replan
// naming the unreadable pull request and stops no card. A retry with the
// read landing proceeds.
func TestAFailedPullRequestReadRefusesTheReplan(t *testing.T) {
	ctx := context.Background()
	w := gateWorld(t, "done")
	const read = "/api/v1/repos/linkshort/linkshort/pulls/12"
	w.f.Fail("GET "+read, http.StatusInternalServerError, `{"message":"down"}`)

	if _, err := w.runner.Replan(ctx, "p", factoryd.ReplanAsk{By: "sebastian", Comment: "the round changed"}); err == nil || !strings.Contains(err.Error(), "pull request #12") {
		t.Fatalf("the plan's replan on a failed read = %v, want the refusal naming the unreadable pull request", err)
	}
	got, err := w.runner.ReplanChild(ctx, "c", "the round changed")
	if err != nil || got.Reason != "" || !strings.Contains(got.Refused, "pull request #12") {
		t.Fatalf("ReplanChild on a failed read = %+v, %v; want a refusal naming the unreadable pull request", got, err)
	}
	w.gateCardAlive()
	if n := len(w.stepsNamed("c", "replan_stop")); n != 0 {
		t.Fatalf("a failed read left replan_stop steps: %d, want none", n)
	}
	if steps := w.stepsNamed("p", "replan"); len(steps) != 0 {
		t.Fatalf("a failed read wrote the plan's replan steps %v, want none", steps)
	}

	w.f.Unhandle("GET " + read)
	note, err := w.runner.Replan(ctx, "p", factoryd.ReplanAsk{By: "sebastian", Comment: "the round changed"})
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	mustContain(t, "the retry's note", note, "pull request #12", "merge press")
	w.gateCardAlive()
}

// A human presses Replan naming a card that holds the plan's criteria-gate
// trigger. The card stops and the replan files the named revision before the
// card's end.
func TestAPersonsReplanFilesTheRevisionBeforeTheCardEnds(t *testing.T) {
	ctx := context.Background()
	w := gateWorld(t, "done")
	b, err := json.Marshal(gateCriteriaPlan())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AddPlanRevision(ctx, "p", b, "sha-2"); err != nil {
		t.Fatal(err)
	}
	note, err := w.runner.Replan(ctx, "c", factoryd.ReplanAsk{By: "ana", Comment: "re-file the integration"})
	if err != nil {
		t.Fatalf("Replan naming the card: %v", err)
	}
	if c := w.task("c"); c.Status != "closed" {
		t.Fatalf("the card %s, want the person's replan to stop it", c.Status)
	}
	filed, ok, err := w.pg.PlanRevision(ctx, "p", 2)
	if err != nil || !ok || filed.Revision != 2 {
		t.Fatalf("revision 2 = %+v, %v, %v; want it filed", filed, ok, err)
	}
	if want := "Plan #10 goes back to the planner: 1 card stops, and its work stays on its branch."; note != want {
		t.Fatalf("the press's note %q, want %q", note, want)
	}
	if steps := w.stepsNamed("p", "replan"); len(steps) != 1 {
		t.Fatalf("the plan's replan steps %v, want the press's one step", steps)
	}
	fin := w.stepsNamed("c", "final")
	if len(fin) != 1 {
		t.Fatalf("the card's final steps: %d, want one", len(fin))
	}
	end, err := time.Parse(time.RFC3339Nano, fin[0]["time"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if filed.CreatedAt.After(end) {
		t.Fatalf("revision 2 filed at %v, the card's end at %v; want the filing first", filed.CreatedAt, end)
	}
}
