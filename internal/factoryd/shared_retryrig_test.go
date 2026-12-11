package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// depSteps are task id's dependency steps: the wait with its issues, the
// end with whether it carries the wait's start.
func depSteps(t *testing.T, objects *fakeObjectStore, id string) []string {
	t.Helper()
	b, err := objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		switch e["step"] {
		case "dependencies_wait":
			out = append(out, fmt.Sprintf("dependencies_wait %v", e["on"]))
		case "dependencies_done":
			if _, ok := e["started"]; ok {
				out = append(out, "dependencies_done started")
			} else {
				out = append(out, "dependencies_done")
			}
		}
	}
	return out
}

// A dependency that ended closed opens the card with the reason: an
// answer starts the card with the reason as a finding, a close ends it
// closed.

// newRetryRig is plan t-plan (#1) on linkshort with its cards: the
// foundation t-f (#4) done, A t-a (#5, links-api) failed with the reason
// "wall-clock cap reached" and its branch at c7, depending on the
// foundation, and B t-b (#6, redirects) waiting on A; issues up to #8
// exist.
func newRetryRig(t *testing.T) (*Runner, *fakeStore, *fakeObjectStore, *planForgejo, *fakeWorkflows) {
	t.Helper()
	ctx := context.Background()
	r, store, objects, fj := newPlanRunner(t, testPlan())
	for n := int64(2); n <= 8; n++ {
		fj.issues[n] = &planIssue{title: fmt.Sprintf("issue %d", n), poster: "factory-agent", state: "open"}
	}
	fj.next = 8
	fj.branches = map[string]string{"main": "m1", "factory/t-a": "c7"}
	card := func(id string, n int64, status, key, objective string) Task {
		return Task{ID: id, Kind: "agent", Status: status, Track: policy.TrackDirect, Process: "spec", Repository: "linkshort/linkshort",
			IssueNumber: n, Source: SourcePlan, Parent: "t-plan", PlanKey: key, Priority: 2, RiskClass: "standard", BudgetEUR: 2,
			Author: "sebastian", AuthorWriter: true, SHA: "b0", Objective: objective}
	}
	for _, c := range []Task{card("t-f", 4, "done", "foundation", "Foundation"), card("t-a", 5, "failed", "links-api", retryCard),
		card("t-b", 6, "waiting-deps", "redirects", "Redirects")} {
		if err := store.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	store.AddTaskDeps(ctx, "t-a", []string{"t-f"})
	store.AddTaskDeps(ctx, "t-b", []string{"t-a"})
	objects.Put(ctx, "sessions/t-a/timeline.jsonl", []byte(`{"step":"final","state":"failed","reason":"wall-clock cap reached"}`+"\n"))
	wf := &fakeWorkflows{}
	r.cfg.Workflows = wf
	return r, store, objects, fj, wf
}

// Retrying failed card A files its replacement with A's plan, key, process, priority, author and
// base on a new issue. It takes A's key, dependencies and dependents, copies its branch, starts it,
// wakes the dependents and closes A's issue as the bot.

// retryTitle and retryBody are linkshort's card links-api of plan t-plan
// (#1), as fileChildren files it; retryCard its objective.
const (
	retryTitle = "Links API"
	retryBody  = "Card links-api of plan #1 (2 of 4), filed for sebastian. Written by the planner.\n\n" +
		"POST /api/links creates a link.\n\nDirectories (guidance, not a boundary): none\nDepends on: #4 (foundation)\nAcceptance:\n" +
		"- POST /api/links answers 201"
	retryCard = retryTitle + "\n\n" + retryBody
)
