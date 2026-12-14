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

// An issueless card ends as its close decides: the issue-less end still
// stores the card's state.
func TestFinishEndsAnIssuelessCard(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.IssueNumber = 0 })
	g.runAct(factoryd.ActivityFinish, cardID, "done", "the work was already on main")
	if status := cardStatus(t, g); status != "done" {
		t.Fatalf("status = %q, want done without an issue", status)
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
		if e.Kind != factoryd.EventTaskEnded {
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
	if ends, err := g.pg.TaskEventsOfKind(t.Context(), cardID, factoryd.EventTaskEnded, 5); err != nil || len(ends) != 0 {
		t.Fatalf("task_ended = %v, %v; want none until the chain covers the merge", ends, err)
	}
}

// A routine's card that ends ends the run that filed it, with the card's final state as its
// outcome and its spend as the run's cost; a later held run stands as it was.
func TestARoutineCardsEndEndsItsRun(t *testing.T) {
	g := bareWorld(t)
	due := g.start.Truncate(time.Minute)
	const project, routine = "app", "weekly-bump"
	filed, _, err := g.pg.BeginRoutineRun(t.Context(), factoryd.RoutineRun{Project: project, Routine: routine, Due: due.Add(-7 * 24 * time.Hour), Trigger: "cron"}, true)
	if err != nil {
		t.Fatal(err)
	}
	g.task(kernel.Task{ID: cardID, Kind: "agent", Repository: "sf/app", IssueNumber: 1, Source: factoryd.SourceRoutine, Status: "running",
		Track: policy.TrackDirect, BudgetEUR: 5, SpentEUR: 1.25, CreatedAt: g.start})
	if err := g.pg.RoutineRunFiled(t.Context(), project, routine, filed.Run, cardID, 1, ""); err != nil {
		t.Fatal(err)
	}
	held, _, err := g.pg.BeginRoutineRun(t.Context(), factoryd.RoutineRun{Project: project, Routine: routine, Due: due, Trigger: "cron"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.pg.EndRoutineRun(t.Context(), project, routine, held.Run, "held", "held: #1 is still open", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	g.fj.AddRepo("sf/app", map[string]string{"README.md": "# app\n"})
	g.fj.AddIssue("sf/app", "poster", "t", "b", "agent")
	g.runAct(factoryd.ActivityFinish, cardID, "failed", "the objective changed")
	runs, err := g.pg.RoutineRuns(t.Context(), project, routine, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	byRun := map[int]factoryd.RoutineRun{runs[0].Run: runs[0], runs[1].Run: runs[1]}
	if r := byRun[filed.Run]; r.Outcome != "failed" || r.Ended.IsZero() || r.CostEUR != 1.25 || r.TaskID != cardID {
		t.Fatalf("the filing run = %+v, want it ended failed at 1.25", r)
	}
	if r := byRun[held.Run]; r.Outcome != "held" || r.Note != "held: #1 is still open" || r.CostEUR != 0 {
		t.Fatalf("the held run = %+v, want it as it stood", r)
	}
}
