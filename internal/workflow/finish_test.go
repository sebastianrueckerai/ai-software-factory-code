package workflow_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	g := newCardWorld(t, func(task *factoryd.Task) { task.Status = "in-review" })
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

// An issueless card ends as its close decides: the issue-less end still
// stores the card's state.
func TestFinishEndsAnIssuelessCard(t *testing.T) {
	g := newCardWorld(t, func(task *factoryd.Task) { task.IssueNumber = 0 })
	g.runAct(factoryd.ActivityFinish, cardID, "done", "the work was already on main")
	if status := cardStatus(t, g); status != "done" {
		t.Fatalf("status = %q, want done without an issue", status)
	}
}

// A failed card's end carries the reason its issue comment gives, so the poke
// that tells the human names it.
func TestAFailedCardsPokeNamesItsReason(t *testing.T) {
	g := newCardWorld(t, func(task *factoryd.Task) { task.Objective = "Add a make check target\n\nand wire it into CI" })
	const reason = "policy: policy version 669: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml"
	g.runAct(factoryd.ActivityFinish, cardID, "failed", reason)
	events, err := g.pg.TaskEvents(t.Context(), cardID, 10)
	if err != nil {
		t.Fatal(err)
	}
	task, _, _ := g.pg.Task(t.Context(), cardID)
	for _, e := range events {
		if e.Kind != factoryd.EventTaskEnded {
			continue
		}
		m, ok := factoryd.PokeOf(e, task, factoryd.Task{})
		if !ok || !strings.Contains(m.Content, "failed: policy version 669: risk class forbidden is forbidden to agents") {
			t.Fatalf("the poke = %+v, %t; want it to name the reason without the gate's code word", m, ok)
		}
		return
	}
	t.Fatalf("events %+v hold no task_ended row", events)
}
