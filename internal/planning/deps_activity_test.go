package planning_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	if got.Status != "waiting-deps" || got.Gate != factoryd.GateDependencies || !slices.Contains(w.f.Issue(repo, c.IssueNumber).Labels, "state/waiting-deps") {
		t.Fatalf("card = %s in gate %q, labels %v; want waiting-deps in gate dependencies", got.Status, got.Gate, w.f.Issue(repo, c.IssueNumber).Labels)
	}
	if err := w.activity(factoryd.ActivityFinish, nil, "t-a", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := w.wf.signalLines(); !slices.Equal(got, []string{"t-c dep_ended "}) {
		t.Fatalf("signals after #%d = %q, want dep_ended to the waiting card", a.IssueNumber, got)
	}
	if d := w.depsAsk("t-c"); !slices.Equal(d.Waiting, []int64{b.IssueNumber}) {
		t.Fatalf("second ask = %+v, want waiting on #%d", d, b.IssueNumber)
	}
	if err := w.activity(factoryd.ActivityFinish, nil, "t-b", "done", "merged"); err != nil {
		t.Fatal(err)
	}
	if got := w.wf.signalLines(); len(got) != 2 {
		t.Fatalf("signals after #%d = %q, want two", b.IssueNumber, got)
	}
	if d := w.depsAsk("t-c"); len(d.Waiting) != 0 || d.Ended != nil {
		t.Fatalf("third ask = %+v, want the card free to start", d)
	}
	if err := w.activity(factoryd.ActivitySetState, nil, "t-c", "running"); err != nil {
		t.Fatalf("waiting-deps to running: %v", err)
	}
	want := []string{fmt.Sprintf("dependencies_wait [%d %d]", a.IssueNumber, b.IssueNumber), "dependencies_done started"}
	if steps := w.depsSteps("t-c"); !slices.Equal(steps, want) {
		t.Fatalf("timeline = %q, want %q: the wait once and its end with its start", steps, want)
	}
}

// A retry of Dependencies after the card's move to waiting-deps (its gate
// write failed) finishes the entry: the gate, the label and the wait's
// record, once.
func TestDependenciesActivityRetryFinishesTheEntry(t *testing.T) {
	w := newWorld(t)
	c := w.depsFile("t-c", "waiting-deps", "", "agent", "state/queued")
	a := w.depsFile("t-a", "running", "")
	if err := w.pg.AddTaskDeps(context.Background(), "t-c", []string{"t-a"}); err != nil {
		t.Fatal(err)
	}
	w.depsAsk("t-c")
	w.depsAsk("t-c")
	if got := w.task("t-c"); got.Gate != factoryd.GateDependencies || !slices.Contains(w.f.Issue(repo, c.IssueNumber).Labels, "state/waiting-deps") {
		t.Fatalf("card in gate %q with labels %v, want gate dependencies and state/waiting-deps", got.Gate, w.f.Issue(repo, c.IssueNumber).Labels)
	}
	if steps := w.depsSteps("t-c"); !slices.Equal(steps, []string{fmt.Sprintf("dependencies_wait [%d]", a.IssueNumber)}) {
		t.Fatalf("timeline = %q, want the wait recorded once", steps)
	}
}

// The activity names the first dependency that failed and has no
// replacement, then the next once the first is replaced; a replaced one
// waits as its replacement; a closed dependency beside a failed one sets
// both Ended and Failed.
func TestDependenciesActivityNamesTheFirstFailedOne(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.depsFile("t-c", "waiting-deps", "")
	a := w.depsFile("t-a", "failed", "")
	e := w.depsFile("t-e", "failed", "")
	b := w.depsFile("t-b", "running", "")
	dependOn := func(ids ...string) {
		t.Helper()
		if err := w.pg.AddTaskDeps(ctx, "t-c", ids); err != nil {
			t.Fatal(err)
		}
	}
	dependOn("t-a", "t-e", "t-b")
	replace := func(id string) int64 {
		t.Helper()
		old := w.task(id)
		n := kernel.Task{ID: factoryd.RetryID(id), Kind: "agent", Status: "queued", Track: "direct", Repository: repo,
			IssueNumber: w.f.AddIssue(repo, botUser, "retry of "+id, "").Number}
		if ok, err := w.pg.ReplaceCard(ctx, old.ID, "failed", n); !ok || err != nil {
			t.Fatalf("replace %s = %v, %v", id, ok, err)
		}
		return n.IssueNumber
	}
	dep := func(c kernel.Task, status string) *factoryd.Dependency {
		return &factoryd.Dependency{TaskID: c.ID, Issue: c.IssueNumber, Status: status}
	}
	same := func(got, want *factoryd.Dependency) bool {
		return got == nil && want == nil || got != nil && want != nil && *got == *want
	}
	var aNew, eNew int64
	x := w.depsFile("t-x", "closed", "")
	z := w.depsFile("t-z", "failed", "")
	for _, step := range []struct {
		name          string
		before        func()
		failed, ended *factoryd.Dependency
		waiting       func() []int64
	}{
		{"both failed", func() {}, dep(a, "failed"), nil, func() []int64 { return []int64{a.IssueNumber, e.IssueNumber, b.IssueNumber} }},
		{"the first replaced", func() { aNew = replace("t-a") }, dep(e, "failed"), nil, func() []int64 { return []int64{e.IssueNumber, b.IssueNumber, aNew} }},
		{"both replaced", func() { eNew = replace("t-e") }, nil, nil, func() []int64 { return []int64{b.IssueNumber, aNew, eNew} }},
		{"an edge to the replaced one again", func() { dependOn("t-a") }, nil, nil, func() []int64 { return []int64{a.IssueNumber, b.IssueNumber, aNew, eNew} }},
		{"a closed one beside a failed one", func() { dependOn("t-x", "t-z") }, dep(z, "failed"), dep(x, "closed"), func() []int64 { return nil }},
	} {
		step.before()
		d := w.depsAsk("t-c")
		want := step.waiting()
		if !same(d.Failed, step.failed) || !same(d.Ended, step.ended) || !slices.Equal(d.Waiting, want) {
			t.Fatalf("%s: Failed %+v, Ended %+v, Waiting %v; want Failed %+v, Ended %+v, Waiting %v",
				step.name, d.Failed, d.Ended, d.Waiting, step.failed, step.ended, want)
		}
	}
}

// A dependency that failed keeps the card waiting, with no human card, until
// the failed card is retried, and a closed one ends the wait. A card a human
// was asked about before goes back to the wait.
func TestAFailedDependencyKeepsTheCardWaiting(t *testing.T) {
	for _, status := range []string{"queued", "waiting-human"} {
		t.Run(status, func(t *testing.T) {
			w := newWorld(t)
			ctx := context.Background()
			w.depsFile("t-c", status, "", "agent")
			a := w.depsFile("t-a", "failed", "links")
			if err := w.pg.AddTaskDeps(ctx, "t-c", []string{"t-a"}); err != nil {
				t.Fatal(err)
			}
			if d := w.depsAsk("t-c"); !slices.Equal(d.Waiting, []int64{a.IssueNumber}) || d.Ended != nil {
				t.Fatalf("failed dependency: %+v, want waiting on #%d and none ended", d, a.IssueNumber)
			}
			if got := w.task("t-c"); got.Status != "waiting-deps" || got.Gate != factoryd.GateDependencies {
				t.Fatalf("card %s in gate %q, want waiting-deps in gate dependencies", got.Status, got.Gate)
			}
			if err := w.pg.EndClosed(ctx, "t-a", []string{"failed"}, "issue closed"); err != nil {
				t.Fatal(err)
			}
			want := factoryd.Dependency{TaskID: "t-a", Issue: a.IssueNumber, Key: "links", Status: "closed"}
			if d := w.depsAsk("t-c"); d.Ended == nil || *d.Ended != want {
				t.Fatalf("closed dependency: Ended = %+v, want %+v", d.Ended, want)
			}
		})
	}
}

// The heal pass signals dep_ended to a waiting card whose wait would end, and
// not to one still waiting. It starts the workflow of every waiting card.
func TestTheHealPassSignalsAWaitingCardWhoseWaitWouldEnd(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.depsLabels()
	for id, status := range map[string]string{"t-done": "done", "t-failed": "failed", "t-closed": "closed", "t-open": "running"} {
		w.depsFile(id, status, "")
	}
	for id, deps := range map[string][]string{"tw-free": {"t-done"}, "tw-failed": {"t-done", "t-failed"}, "tw-closed": {"t-done", "t-closed", "t-open"},
		"tw-waits": {"t-done", "t-open"}} {
		w.depsFile(id, "waiting-deps", "")
		if err := w.pg.AddTaskDeps(ctx, id, deps); err != nil {
			t.Fatal(err)
		}
	}
	in := &factoryd.Intake{Store: w.pg, Forgejo: w.fj, Workflows: healWorkflows{w.wf}, BotUser: botUser,
		Policy: func() policy.Tree { return w.version.Tree }, Projects: w.pg}
	factoryd.HealPass(ctx, w.pg, healWorkflows{w.wf}, in, nil, func(context.Context, string) (bool, error) { return false, nil }, nil)
	var signalled []string
	for _, s := range w.wf.signalLines() {
		if f := strings.Fields(s); len(f) >= 2 && f[1] == factoryd.SignalDepEnded {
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

// A dependency that ended closed ends the wait with the question of the
// closed one, and the card in waiting-deps goes to a human on it.
func TestAClosedDependencyOpensTheCardToAHuman(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.depsFile("t-c", "waiting-deps", "")
	a := w.depsFile("t-a", "closed", "links-api")
	w.depsFile("t-b", "running", "")
	if err := w.pg.AddTaskDeps(ctx, "t-c", []string{"t-a", "t-b"}); err != nil {
		t.Fatal(err)
	}
	want := factoryd.Dependency{TaskID: "t-a", Issue: a.IssueNumber, Key: "links-api", Status: "closed"}
	if d := w.depsAsk("t-c"); d.Ended == nil || *d.Ended != want {
		t.Fatalf("Ended = %+v, want %+v", d.Ended, want)
	}
	stop := factoryd.DepEndedReason(want)
	in := stop.Input()
	in.TaskID = "t-c"
	var out factoryd.TripOutcome
	if err := w.activity(factoryd.ActivityOpenTrip, &out, in); err != nil {
		t.Fatal(err)
	}
	// rung 2 hands the question up: the card waits on the person
	if _, err := w.runner.HandUpRung2(ctx, "t-c", out.CaseID, "", factoryd.RungTwoRecommendation{}, nil); err != nil {
		t.Fatalf("waiting-deps to waiting-human: %v", err)
	}
	if got := w.task("t-c"); got.Status != "waiting-human" {
		t.Fatalf("the card is %s, want waiting-human", got.Status)
	}
}
