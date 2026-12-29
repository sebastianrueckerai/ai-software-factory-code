package planning_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A card that waits on two dependencies enters waiting-deps once, the next
// ask names the one left, each end signals the waiting card, and the last
// ask frees it with the wait's end on the timeline.
func TestDependenciesActivityFollowsTheWait(t *testing.T) {
	w := newWorld(t)
	w.withCompletion()
	ctx := context.Background()
	c := w.depsFile("t-c", "queued", "", "agent", "state/queued")
	a := w.depsFile("t-a", "running", "")
	b := w.depsFile("t-b", "running", "")
	if err := w.pg.AddTaskDeps(ctx, "t-c", []string{"t-b", "t-a"}); err != nil {
		t.Fatal(err)
	}
	if d := w.depsAsk("t-c"); !slices.Equal(d.Waiting, []int64{a.IssueNumber, b.IssueNumber}) || d.Ended != nil || d.Failed != nil || d.Hold != "" {
		t.Fatalf("first ask = %+v, want waiting on #%d and #%d only", d, a.IssueNumber, b.IssueNumber)
	}
	got := w.task("t-c")
	if got.Status != "waiting-deps" || got.Gate != gateresults.GateDependencies || !slices.Contains(w.f.Issue(repo, c.IssueNumber).Labels, "state/waiting-deps") {
		t.Fatalf("card = %s in gate %q, labels %v; want waiting-deps in gate dependencies", got.Status, got.Gate, w.f.Issue(repo, c.IssueNumber).Labels)
	}
	if err := w.activity(stepnames.ActivityFinish, nil, "t-a", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := w.wf.signalLines(); !slices.Equal(got, []string{"t-c dep_ended "}) {
		t.Fatalf("signals after #%d = %q, want dep_ended to the waiting card", a.IssueNumber, got)
	}
	if d := w.depsAsk("t-c"); !slices.Equal(d.Waiting, []int64{b.IssueNumber}) {
		t.Fatalf("second ask = %+v, want waiting on #%d", d, b.IssueNumber)
	}
	if err := w.activity(stepnames.ActivityFinish, nil, "t-b", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := w.wf.signalLines(); len(got) != 2 {
		t.Fatalf("signals after #%d = %q, want two", b.IssueNumber, got)
	}
	if d := w.depsAsk("t-c"); len(d.Waiting) != 0 || d.Ended != nil {
		t.Fatalf("third ask = %+v, want the card free to start", d)
	}
	if err := w.activity(stepnames.ActivitySetState, nil, "t-c", "running"); err != nil {
		t.Fatalf("waiting-deps to running: %v", err)
	}
	want := []string{fmt.Sprintf("dependencies_wait [%d %d]", a.IssueNumber, b.IssueNumber), "dependencies_done started"}
	if steps := w.depsSteps("t-c"); !slices.Equal(steps, want) {
		t.Fatalf("timeline = %q, want %q: the wait once and its end with its start", steps, want)
	}
}

// The heal pass signals dep_ended to a waiting card whose wait would end, and
// not to one still waiting. It starts the workflow of every waiting card.
func TestTheHealPassSignalsAWaitingCardWhoseWaitWouldEnd(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.depsLabels()
	for id, status := range map[string]string{"t-done": "done", "t-merged": "merged", "t-failed": "failed", "t-closed": "closed", "t-open": "running"} {
		w.depsFile(id, status, "")
	}
	for id, deps := range map[string][]string{"tw-free": {"t-done", "t-merged"}, "tw-failed": {"t-done", "t-failed"}, "tw-closed": {"t-done", "t-closed", "t-open"},
		"tw-waits": {"t-done", "t-open"}} {
		w.depsFile(id, "waiting-deps", "")
		if err := w.pg.AddTaskDeps(ctx, id, deps); err != nil {
			t.Fatal(err)
		}
	}
	in := &intake.Intake{Store: w.pg, Forgejo: w.fj, Workflows: healWorkflows{w.wf}, BotUser: botUser,
		Policy: func() policy.Tree { return w.version.Tree }, Projects: w.pg}
	intake.HealPass(ctx, w.pg, healWorkflows{w.wf}, in, nil, func(context.Context, string) (bool, error) { return false, nil }, nil)
	var signalled []string
	for _, s := range w.wf.signalLines() {
		if f := strings.Fields(s); len(f) >= 2 && f[1] == plans.SignalDepEnded {
			signalled = append(signalled, f[0])
		}
	}
	slices.Sort(signalled)
	if !slices.Equal(signalled, []string{"tw-closed", "tw-free"}) {
		t.Fatalf("dep_ended to %v, want tw-closed and tw-free", signalled)
	}
	started := w.wf.startedIDs()
	for _, id := range []string{"tw-free", "tw-failed", "tw-closed", "tw-waits"} {
		if !slices.Contains(started, id) {
			t.Fatalf("started = %v, want every waiting card's workflow", started)
		}
	}
}

// A card whose dependency merged starts at once, while main's run on that merge
// is still pending: the merge itself signals the waiting card and starts the
// queued one. The dependency stays merged until its chain covers it.
func TestTheMergeOfADependencyFreesItsDependents(t *testing.T) {
	w := newWorld(t)
	w.withCompletion()
	ctx := context.Background()
	w.depsFile("t-a", "running", "")
	w.depsFile("t-b", "queued", "")
	w.depsFile("t-c", "queued", "")
	for _, id := range []string{"t-b", "t-c"} {
		if err := w.pg.AddTaskDeps(ctx, id, []string{"t-a"}); err != nil {
			t.Fatal(err)
		}
	}
	if d := w.depsAsk("t-b"); len(d.Waiting) != 1 {
		t.Fatalf("before the merge the card waits on %v, want t-a", d.Waiting)
	}
	if err := w.pg.SetTaskPR(ctx, "t-a", 7); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.SetTaskMergeCommit(ctx, "t-a", "abc"); err != nil {
		t.Fatal(err)
	}
	before := len(w.wf.startedIDs())
	if err := w.activity(stepnames.ActivityFinish, nil, "t-a", "done", "pull request merged"); err != nil {
		t.Fatal(err)
	}
	if a := w.task("t-a"); a.Status != "merged" {
		t.Fatalf("the dependency is %s, want merged: no green run covers it", a.Status)
	}
	if got := w.wf.signalLines(); !slices.Contains(got, "t-b dep_ended ") {
		t.Fatalf("signals = %q, want dep_ended to the waiting card", got)
	}
	if got := w.wf.startedIDs()[before:]; !slices.Contains(got, "t-c") {
		t.Fatalf("started = %q, want the queued card started", got)
	}
	if d := w.depsAsk("t-b"); len(d.Waiting) != 0 || d.Ended != nil || d.Failed != nil {
		t.Fatalf("after the merge = %+v, want the card free to start", d)
	}
}
