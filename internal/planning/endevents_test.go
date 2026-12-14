package planning_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A card's finish records its end once, whatever often the finish runs, and
// a plan whose cards are all done records the plan's own end once and closes
// its issue: the factory says one end where one happened.
func TestAFinishRecordsItsEndOnceAndADonePlanClosesOnce(t *testing.T) {
	w := newWorld(t)
	w.withCompletion()
	ctx := w.t.Context()
	planIssue := w.f.AddIssue(repo, botUser, "the plan", "two cards")
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec",
		Repository: repo, IssueNumber: planIssue.Number, Source: factoryd.SourcePlan})
	child := func(id, key string) kernel.Task {
		is := w.f.AddIssue(repo, botUser, "card "+id, "work of "+id, "agent")
		return w.create(kernel.Task{ID: id, Kind: "agent", Status: "running", Track: policy.TrackDirect, Process: "spec",
			Repository: repo, IssueNumber: is.Number, Parent: "t-plan", PlanKey: key, Source: factoryd.SourcePlan, BudgetEUR: 2})
	}
	a, b := child("t-a", "k1"), child("t-b", "k2")

	ended := func(id string) int {
		t.Helper()
		rows, err := w.pg.TaskEventsOfKind(ctx, id, factoryd.EventTaskEnded, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	planned := func() int {
		t.Helper()
		rows, err := w.pg.TaskEventsOfKind(ctx, "t-plan", factoryd.EventAllChildrenDone, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}

	if err := w.activity(factoryd.ActivityFinish, nil, "t-a", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := ended("t-a"); got != 1 {
		t.Fatalf("%d task_ended rows after the first finish, want one", got)
	}
	if err := w.activity(factoryd.ActivityFinish, nil, "t-a", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := ended("t-a"); got != 1 {
		t.Fatalf("%d task_ended rows after the retried finish, want one", got)
	}
	if got := planned(); got != 0 {
		t.Fatalf("%d all_children_done rows with one card open, want none", got)
	}

	if err := w.activity(factoryd.ActivityFinish, nil, "t-b", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := planned(); got != 1 {
		t.Fatalf("%d all_children_done rows with both cards done, want one", got)
	}
	if is := w.f.Issue(repo, planIssue.Number); is.State != "open" || !slices.ContainsFunc(is.Comments, func(c forgetest.Comment) bool {
		return strings.Contains(c.Body, "All 2 cards of this plan are done.")
	}) {
		t.Fatalf("the plan's issue stands %s with %d comments, want it open with the all-children comment", is.State, len(is.Comments))
	}
	for _, c := range []kernel.Task{a, b} {
		if is := w.f.Issue(repo, c.IssueNumber); is.State != "closed" {
			t.Fatalf("card %s's issue stands %s, want closed by its done end", c.ID, is.State)
		}
	}
	if err := w.activity(factoryd.ActivityFinish, nil, "t-b", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := planned(); got != 1 {
		t.Fatalf("%d all_children_done rows after the retried finish, want one", got)
	}
}
