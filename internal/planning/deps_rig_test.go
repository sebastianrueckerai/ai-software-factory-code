package planning_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// depsFile files a direct agent card of linkshort in status with its issue
// on Forgejo, labelled labels, and returns the card as the store holds it.
func (w *world) depsFile(id, status, key string, labels ...string) kernel.Task {
	w.t.Helper()
	w.depsLabels()
	is := w.f.AddIssue(repo, botUser, "card "+id, "work of "+id, labels...)
	return w.create(kernel.Task{ID: id, Kind: "agent", Status: status, Track: policy.TrackDirect, Process: "spec", Repository: repo,
		IssueNumber: is.Number, PlanKey: key, Source: kernel.SourcePlan, BudgetEUR: 2})
}

// depsLabels creates the labels factoryd keeps on every project's repository.
func (w *world) depsLabels() {
	w.t.Helper()
	if _, err := w.fj.EnsureLabels(context.Background(), "linkshort", "linkshort", factoryd.BootLabels); err != nil {
		w.t.Fatal(err)
	}
}

// depsSteps are task id's dependency steps: the wait with its issues, the
// end with whether it carries the wait's start.
func (w *world) depsSteps(id string) []string {
	w.t.Helper()
	var out []string
	for _, e := range w.timeline(id) {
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

// depsAsk runs the Dependencies activity for card id.
func (w *world) depsAsk(id string) plans.DepState {
	w.t.Helper()
	var d plans.DepState
	if err := w.activity(plans.ActivityDependencies, &d, id); err != nil {
		w.t.Fatalf("Dependencies(%s): %v", id, err)
	}
	return d
}

const (
	retryTitle = "Links API"
	retryBody  = "Card links-api of plan #1 (2 of 4), filed for sebastian. Written by the planner.\n\n" +
		"POST /api/links creates a link.\n\nDirectories (guidance, not a boundary): none\nDepends on: #4 (foundation)\nAcceptance:\n" +
		"- POST /api/links answers 201"
	// retryReplacement is RetryID("t-a"), derived once by hand from sha256("retry t-a").
	retryReplacement = "t-33198a8c2c69"
)

// retryWorld is plan t-plan (#1) on linkshort with its cards: the
// foundation t-f (#4) done, A t-a (#5, links-api) failed with the reason
// "wall-clock cap reached" and its branch at the fork, depending on the
// foundation, and B t-b (#6, redirects) waiting on A. Issues up to #8
// exist, so a replacement files #9. tweak changes each card before it is
// stored.
func retryWorld(t *testing.T, tweak ...func(*kernel.Task)) *world {
	t.Helper()
	ctx := context.Background()
	w := newWorld(t)
	w.depsLabels()
	for n := 1; n <= 8; n++ {
		w.f.AddIssue(repo, "alice", fmt.Sprintf("issue %d", n), "")
	}
	w.f.AddRepo(botUser+"/linkshort", map[string]string{"main.go": "package main\n"})
	w.f.Commit(botUser+"/linkshort", "factory/t-a", "A's work", map[string]string{"a.go": "package main\n"})
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan, Process: "spec", Repository: repo,
		IssueNumber: 1, Author: "alice", Objective: "Link shortener\n\nBuild a link shortener."})
	card := func(id string, n int64, status, key, objective string) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Status: status, Track: policy.TrackDirect, Process: "spec", Repository: repo,
			IssueNumber: n, Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: key, Priority: 2, RiskClass: "standard", BudgetEUR: 2,
			Author: "sebastian", AuthorWriter: true, SHA: "b0", Objective: objective}
	}
	for _, c := range []kernel.Task{card("t-f", 4, "done", "foundation", "Foundation"),
		card("t-a", 5, "failed", "links-api", retryTitle+"\n\n"+retryBody), card("t-b", 6, "waiting-deps", "redirects", "Redirects")} {
		for _, f := range tweak {
			f(&c)
		}
		w.create(c)
	}
	if err := w.pg.AddTaskDeps(ctx, "t-a", []string{"t-f"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AddTaskDeps(ctx, "t-b", []string{"t-a"}); err != nil {
		t.Fatal(err)
	}
	w.putTimeline("t-a", `{"step":"final","state":"failed","reason":"wall-clock cap reached"}`+"\n")
	return w
}

// issueCommentsOn are the bodies of the comments on issue n of linkshort.
func (w *world) issueCommentsOn(n int64) []string {
	var out []string
	for _, c := range w.f.Issue(repo, n).Comments {
		out = append(out, c.Body)
	}
	return out
}

// cardsByKey are the plan t-plan's cards by key.
func (w *world) cardsByKey() map[string]kernel.Task {
	w.t.Helper()
	cards, err := w.pg.PlanCards(context.Background(), "t-plan")
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]kernel.Task{}
	for _, c := range cards {
		out[c.PlanKey] = c
	}
	return out
}

// healWorkflows are the recording workflows with the runs a heal pass lists:
// none running.
type healWorkflows struct{ *workflows }

func (healWorkflows) RunningRuns(context.Context) ([]activityio.RunningRun, error) { return nil, nil }
