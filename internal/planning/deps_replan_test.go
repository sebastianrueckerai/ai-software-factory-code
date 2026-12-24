package planning_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// depsDelegate files t-w, a card the agent of card parent delegated, in
// waiting-deps on parent, its issue on Forgejo depending on parent's.
func (w *world) depsDelegate(parent kernel.Task) kernel.Task {
	w.t.Helper()
	ctx := context.Background()
	is := w.f.AddIssue(repo, botUser, "card t-w", "work of t-w", "agent", "state/waiting-deps")
	d := w.create(kernel.Task{ID: "t-w", Kind: "agent", Status: "waiting-deps", Track: policy.TrackDirect, Process: "spec", Repository: repo,
		IssueNumber: is.Number, Source: kernel.SourceDelegate, Parent: parent.ID, BudgetEUR: 2})
	if err := w.pg.AddTaskDeps(ctx, d.ID, []string{parent.ID}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.fj.AddIssueDependency(ctx, kernel.Repo{Owner: "linkshort", Name: "linkshort"}, d.IssueNumber, parent.IssueNumber); err != nil {
		w.t.Fatal(err)
	}
	return d
}

// A card that waits on a card a replan stopped asks no one while the
// replan runs: the planner has not filed the card that may carry the work
// on. Once the revision files, the old card's replanned step names that
// card, and the wait moves to it: in the store, on the issues and in a
// dependency_set row that says why. The filing wakes the waiting card.
func TestAWaitOnACardAReplanStoppedMovesToTheCardThatCarriesItOn(t *testing.T) {
	ctx := context.Background()
	w := stagesContinuing(t, 5)
	ui := w.cardsByKey()["ui"]
	tl := w.runner.Timeline()
	if err := tl.Append(ctx, ui.ID, "final", map[string]any{"state": "closed", "reason": "stopped for the replan of plan #1"}); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, "t-plan", stagesReplanStep, map[string]any{"origin": kernel.ReplanCut, "card": "t-plan", "work": "the half", "revision": 1,
		"stops": []string{ui.ID}}); err != nil {
		t.Fatal(err)
	}
	// the ui card's issue, #31, exists as the issue the ask names
	for w.f.AddIssue(repo, "alice", "an issue", "").Number < 31 {
	}
	wait := w.depsDelegate(ui)
	if d := w.depsAsk(wait.ID); !slices.Equal(d.Waiting, []int64{31}) || d.Ended != nil {
		t.Fatalf("the ask while the replan runs = %+v, want waiting on #31 and nothing ended", d)
	}
	ui2 := w.stagesContinueFromUi(t, nil)
	if !slices.Contains(w.wf.signalLines(), "t-w dep_ended ") {
		t.Fatalf("signals after the filing %q, want dep_ended to t-w", w.wf.signalLines())
	}
	if d := w.depsAsk(wait.ID); !slices.Equal(d.Waiting, []int64{ui2.IssueNumber}) || d.Ended != nil {
		t.Fatalf("the ask after the filing = %+v, want waiting on #%d, ui2", d, ui2.IssueNumber)
	}
	deps, err := w.pg.Dependencies(ctx, wait.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].TaskID != ui2.ID {
		t.Fatalf("t-w's edges %+v, want ui2's alone", deps)
	}
	on, err := w.fj.IssueDependencies(ctx, "linkshort", "linkshort", wait.IssueNumber)
	if err != nil {
		t.Fatal(err)
	}
	r := kernel.Repo{Owner: "linkshort", Name: "linkshort"}
	if !forge.DependsOnIssue(on, r, ui2.IssueNumber) || forge.DependsOnIssue(on, r, 31) {
		t.Fatalf("t-w's issue depends on %+v, want #%d and not #31", on, ui2.IssueNumber)
	}
	rows, err := w.pg.TaskEvents(ctx, wait.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	var set []map[string]any
	for _, e := range rows {
		if e.Kind == kernel.EventDependencySet {
			set = append(set, e.Detail)
		}
	}
	want := []map[string]any{{"depends_on": ui2.ID, "removed": false, "in_place_of": float64(31), "reason": "revision 2 of plan #1 carries its work on"}}
	if !reflect.DeepEqual(set, want) {
		t.Fatalf("t-w's dependency_set rows %v, want %v", set, want)
	}
}

// depsCarried is plan t-plan (#1) with its closed card t-d (#2, key api),
// t-n (#3, key api-2) in status carry, and t-w (#4), which waits on t-d,
// with planTimeline and timeline as the plan's and t-d's timelines.
func depsCarried(t *testing.T, plan, carry, planTimeline, timeline string) *world {
	t.Helper()
	w := newWorld(t)
	w.depsLabels()
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: repo, IssueNumber: 1})
	w.setStatus("t-plan", plan)
	w.f.AddIssue(repo, "alice", "Plan", "")
	for _, c := range []struct {
		id, key, status string
	}{{"t-d", "api", "closed"}, {"t-n", "api-2", carry}} {
		is := w.f.AddIssue(repo, botUser, "card "+c.id, "")
		w.create(kernel.Task{ID: c.id, Kind: "agent", Status: "running", Track: policy.TrackDirect, Process: "spec", Repository: repo,
			IssueNumber: is.Number, Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: c.key, BudgetEUR: 2})
		w.setStatus(c.id, c.status)
	}
	w.putTimeline("t-plan", planTimeline)
	w.putTimeline("t-d", timeline)
	w.depsDelegate(w.task("t-d"))
	return w
}

const (
	depsFinal   = `{"step":"final","state":"closed","reason":"stopped for the replan of plan #1"}` + "\n"
	depsPending = `{"step":"replan","origin":"person","by":"ana","revision":1,"stops":["t-d"],"time":"2026-12-24T14:03:00Z"}` + "\n"
	depsInto3   = `{"step":"replanned","revision":2,"verdict":"changed","into":3}` + "\n"
)

// A closed dependency that no replan carries on ends the wait, and the
// card asks: one closed by no replan, one whose replan's revision filed
// with no card that carries it on (named on the dependency, for the
// card's question), one whose plan failed or closed while its replan was
// pending, one whose replan was withdrawn, and one whose carrying card
// ended closed in turn. A carrying card that is done frees the card. A
// pending replan of a running plan that stopped it keeps the card
// waiting, its row naming the revision it waits for and the plan's ask
// when the plan waits on a human.
func TestAClosedDependencyEndsTheWaitUnlessAPendingReplanStoppedIt(t *testing.T) {
	d := plans.Dependency{TaskID: "t-d", Issue: 2, Key: "api", Status: "closed"}
	for _, tc := range []struct {
		name, plan, carry, planTimeline, timeline string
		ended                                     *plans.Dependency
		line                                      string
	}{
		{"closed by no replan", "running", "running", "", depsFinal, &d, ""},
		{"its revision carries it on in no card", "running", "running", depsPending + `{"step":"replanned","revision":2}` + "\n",
			depsFinal + `{"step":"replanned","revision":2,"verdict":"dropped"}` + "\n",
			&plans.Dependency{TaskID: "t-d", Issue: 2, Key: "api", Status: "closed", Replan: &plans.DepReplan{Plan: 1, Revision: 2}}, ""},
		{"a pending replan of a closed plan", "closed", "running", depsPending, depsFinal, &d, ""},
		{"a pending replan of a failed plan", "failed", "running", depsPending, depsFinal, &d, ""},
		{"a withdrawn replan", "running", "running", depsPending + `{"step":"to_plan_refused","reason":"the switch is refused"}` + "\n", depsFinal, &d, ""},
		{"a carrying card that ended closed", "running", "closed", "", depsFinal + depsInto3,
			&plans.Dependency{TaskID: "t-n", Issue: 3, Key: "api-2", Status: "closed"}, ""},
		{"a carrying card that is done", "running", "done", "", depsFinal + depsInto3, nil, ""},
		{"a pending replan that stopped it", "running", "running", depsPending, depsFinal, nil, "waits for the revision of plan #1 that replaces #2"},
		{"a pending replan whose plan asks", "waiting-human", "running", depsPending, depsFinal, nil,
			"waits for the revision of plan #1 that replaces #2, and plan #1 waits on a human's answer to its ask"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := depsCarried(t, tc.plan, tc.carry, tc.planTimeline, tc.timeline)
			got := w.depsAsk("t-w")
			switch {
			case tc.ended != nil && (got.Ended == nil || !reflect.DeepEqual(*got.Ended, *tc.ended)):
				t.Fatalf("the ask = %+v, want %+v ended", got, *tc.ended)
			case tc.ended == nil && got.Ended != nil:
				t.Fatalf("the ask = %+v ended %+v, want no end", got, *got.Ended)
			case tc.line != "" && !slices.Equal(got.Waiting, []int64{2}):
				t.Fatalf("the ask = %+v, want waiting on #2", got)
			case tc.line == "" && tc.ended == nil && len(got.Waiting) != 0:
				t.Fatalf("the ask = %+v, want the card free", got)
			}
			if row := w.task("t-w"); row.QueueReason != tc.line {
				t.Fatalf("t-w's row says %q, want %q", row.QueueReason, tc.line)
			}
		})
	}
}

// A move whose issue call fails after its new edge keeps the old edge, so
// the next read moves it again whole: one edge on the carrying card, the
// issue on its issue alone, and one dependency_set row. The line that said
// the card waits for the revision goes with the wait.
func TestAMoveThatStoppedPartWayRunsAgainWhole(t *testing.T) {
	ctx := context.Background()
	w := depsCarried(t, "running", "running", depsPending, depsFinal)
	if d := w.depsAsk("t-w"); !slices.Equal(d.Waiting, []int64{2}) || w.task("t-w").QueueReason == "" {
		t.Fatalf("the ask while the replan runs = %+v with row %q, want waiting on #2 with the revision's line", d, w.task("t-w").QueueReason)
	}
	w.putTimeline("t-plan", depsPending+`{"step":"replanned","revision":2}`+"\n")
	w.putTimeline("t-d", depsFinal+depsInto3)
	w.f.FailTimes("POST /api/v1/repos/linkshort/linkshort/issues/4/dependencies", 1, http.StatusInternalServerError, `{"message":"down"}`)
	var d plans.DepState
	if err := w.activity(plans.ActivityDependencies, &d, "t-w"); err == nil {
		t.Fatalf("the ask with Forgejo down = %+v, want its error", d)
	}
	if deps, _ := w.pg.Dependencies(ctx, "t-w"); len(deps) != 2 {
		t.Fatalf("t-w's edges after the failure %+v, want the old beside the new", deps)
	}
	if d := w.depsAsk("t-w"); !slices.Equal(d.Waiting, []int64{3}) || d.Ended != nil {
		t.Fatalf("the ask after the failure = %+v, want waiting on #3", d)
	}
	deps, err := w.pg.Dependencies(ctx, "t-w")
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].TaskID != "t-n" {
		t.Fatalf("t-w's edges %+v, want t-n's alone", deps)
	}
	on, err := w.fj.IssueDependencies(ctx, "linkshort", "linkshort", 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(on) != 1 || on[0].Number != 3 {
		t.Fatalf("t-w's issue depends on %+v, want #3 alone", on)
	}
	rows, err := w.pg.TaskEvents(ctx, "t-w", 100)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range rows {
		if e.Kind == kernel.EventDependencySet {
			n++
		}
	}
	if n != 1 || w.task("t-w").QueueReason != "" {
		t.Fatalf("%d dependency_set rows and row %q, want one and no line", n, w.task("t-w").QueueReason)
	}
}
