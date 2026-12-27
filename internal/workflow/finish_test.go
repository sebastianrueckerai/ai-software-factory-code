package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The end is stored once and the cleanups follow: the issue closes with
// the card, and a second Finish answers clean.
func TestFinishStoresTheEndAndClosesTheIssue(t *testing.T) {
	g := newCardWorld(t, nil)
	g.runAct(stepnames.ActivityFinish, cardID, "done", "pull request merged")
	if status := cardStatus(t, g); status != "done" {
		t.Fatalf("status = %q, want done", status)
	}
	issue := g.fj.Issue("sf/app", 1)
	if issue == nil || issue.State != "closed" {
		t.Fatalf("issue = %v, want it closed with the card", issue)
	}
	// the end is idempotent: the second run answers clean
	g.runAct(stepnames.ActivityFinish, cardID, "done", "pull request merged")
}

// A failed update card has no retry, so its issue closes with it, with the
// reason said once. Another failed card's issue stays open for its retry.
func TestAFailedUpdateCardClosesItsIssue(t *testing.T) {
	for source, state := range map[string]string{kernel.SourceBump: "closed", kernel.SourceWebhook: "open"} {
		t.Run(source, func(t *testing.T) {
			g := newCardWorld(t, func(task *kernel.Task) { task.Source = source })
			g.runAct(stepnames.ActivityFinish, cardID, "failed", "the store lacks go1.26.11")
			is := g.fj.Issue("sf/app", 1)
			if status := cardStatus(t, g); status != "failed" || is.State != state || len(is.Comments) != 1 {
				t.Errorf("card %s, issue %s with %d comments; want failed, %s and the reason once", status, is.State, len(is.Comments), state)
			}
		})
	}
}

// Under a project's chain a card whose pull request merged ends merged, not done: it stands
// with its merge commit and no end stored, until a green run covers the merge.
func TestACardMergedUnderAChainEndsMergedAndNotDone(t *testing.T) {
	g := &workflowWorld{world: newWorld(t, func(tr *policy.Tree) {
		p := tr.Projects["app"]
		p.Chain.Mode = policy.ChainModeRun
		tr.Projects["app"] = p
	}), start: time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)}
	g.fj.AddRepo("sf/app", map[string]string{"README.md": "# app\n"}).Collaborators[g.fj.BotUser] = "write"
	g.fj.AddIssue("sf/app", "poster", "the card's title", "the card's body", "agent")
	g.fj.Commit("sf/app", "card", "the work", map[string]string{"a.go": "package a\n"})
	pr := g.fj.AddPull("sf/app", "sf/app", "card", "main", "factory-agent", "the card")
	pr.Pull.Merged, pr.Pull.MergeCommit, pr.Pull.MergedBy = true, "m7", "factory-merge"
	g.task(kernel.Task{ID: cardID, Kind: "agent", Repository: "sf/app", IssueNumber: 1, Source: "webhook", Status: "in-review",
		Track: policy.TrackDirect, BudgetEUR: 5, PRNumber: pr.Number, CreatedAt: g.start})
	g.runAct(stepnames.ActivityFinish, cardID, "done", "pull request merged by factory-merge")
	task, _, err := g.pg.Task(t.Context(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "merged" || task.MergeCommit != "m7" {
		t.Fatalf("status %q, merge commit %q; want merged at m7", task.Status, task.MergeCommit)
	}
	if ends, err := g.pg.TaskEventsOfKind(t.Context(), cardID, kernel.EventTaskEnded, 5); err != nil || len(ends) != 0 {
		t.Fatalf("task_ended = %v, %v; want none until the chain covers the merge", ends, err)
	}
}

func cardStatus(t *testing.T, g *workflowWorld) string {
	t.Helper()
	task, _, err := g.pg.Task(t.Context(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	return task.Status
}
