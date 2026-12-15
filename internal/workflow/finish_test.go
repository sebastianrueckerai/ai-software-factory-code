package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The end is stored once and the cleanups follow: the issue closes with
// the card, and a second Finish answers clean.
func TestFinishStoresTheEndAndClosesTheIssue(t *testing.T) {
	g := newCardWorld(t, nil)
	g.runAct(factoryd.ActivityFinish, cardID, "done", "pull request merged")
	if status := cardStatus(t, g); status != "done" {
		t.Fatalf("status = %q, want done", status)
	}
	issue := g.fj.Issue("sf/app", 1)
	if issue == nil || issue.State != "closed" {
		t.Fatalf("issue = %v, want it closed with the card", issue)
	}
	// the end is idempotent: the second run answers clean
	g.runAct(factoryd.ActivityFinish, cardID, "done", "pull request merged")
}

// A failed card's open pull request closes with the card.
func TestFinishClosesTheOpenPullRequestOfAFailedCard(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.Status = "in-review" })
	fork := g.fj.AddRepo("factory-agent/factory-t1900", map[string]string{"README.md": "# the fork\n"})
	fork.Collaborators[g.fj.BotUser] = "write"
	sha := g.fj.Commit("factory-agent/factory-t1900", "factory/t1900", "the card's work", map[string]string{"app/app.go": "package app\n"})
	pr := g.fj.AddPull("sf/app", "factory-agent/factory-t1900", "factory/t1900", "main", "factory-agent", "the card's pull request")
	pr.Pull.HeadSHA = sha
	g.runAct(factoryd.ActivityFinish, cardID, "failed", "the objective changed")
	if fresh := g.fj.Issue("sf/app", pr.Number); fresh == nil || fresh.Pull == nil || fresh.Pull.Merged {
		t.Fatalf("pull request = %v, want it closed with the failed card", fresh)
	}
	if status := cardStatus(t, g); status != "failed" {
		t.Fatalf("status = %q, want failed", status)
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
	g.runAct(factoryd.ActivityFinish, cardID, "done", "pull request merged by factory-merge")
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

// A failed card's end carries the reason its issue comment gives, so the poke
// that tells the human names it.
func TestAFailedCardsPokeNamesItsReason(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.Objective = "Add a make check target\n\nand wire it into CI" })
	const reason = "policy: policy version 669: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml"
	g.runAct(factoryd.ActivityFinish, cardID, "failed", reason)
	events, err := g.pg.TaskEvents(t.Context(), cardID, 10)
	if err != nil {
		t.Fatal(err)
	}
	task, _, _ := g.pg.Task(t.Context(), cardID)
	for _, e := range events {
		if e.Kind != kernel.EventTaskEnded {
			continue
		}
		m, ok := factoryd.PokeOf(e, task, kernel.Task{})
		if !ok || !strings.Contains(m.Content, "failed: policy version 669: risk class forbidden is forbidden to agents") {
			t.Fatalf("the poke = %+v, %t; want it to name the reason without the gate's code word", m, ok)
		}
		return
	}
	t.Fatalf("events %+v hold no task_ended row", events)
}
