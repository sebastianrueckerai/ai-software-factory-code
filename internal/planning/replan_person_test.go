package planning_test

import (
	"context"
	"reflect"
	"slices"

	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const replanWhy = "stopped for the replan of plan #1"

// A press on a plan whose replan is pending adds nothing to it: it is
// refused with who asked, when and the first line of the note, and the
// fitting action. Nothing reopens and no step is written, so a failed
// plan's run never replays the earlier note for the later press.
func TestAPressOnAPendingReplanIsRefusedWithItsState(t *testing.T) {
	const asked = `a replan asked by sebastian at 2026-12-22 22:20 UTC ("One change only, and the rest stays.")`
	for _, tc := range []struct{ status, want string }{
		{"failed", "Plan #1 failed with " + asked + " still pending, so this press adds nothing to it. Retry on the plan's card starts its last step again; Close ends the plan."},
		{"running", "Plan #1 is being replanned for " + asked + ", so this press adds nothing to it. To change what the planner does, message its session (tell_card), or wait for its revision and replan then."},
	} {
		t.Run(tc.status, func(t *testing.T) {
			x := replanWorld(t, tc.status, 1)
			x.putTimeline("p", `{"step":"replan","origin":"person","by":"sebastian","comment":"One change only, and the rest stays.\nThe criterion keeps its id.","revision":1,"time":"2026-12-22T22:20:55Z"}`+"\n")
			if _, err := x.replan("p", factoryd.ReplanAsk{By: "controller", Comment: "This replan only clears the failed state."}); err == nil || err.Error() != tc.want {
				t.Fatalf("the press: %v, want %q", err, tc.want)
			}
			if got := x.wf.reopened(); len(got) != 0 {
				t.Fatalf("reopens %+v, want none", got)
			}
			if got := x.steps("p"); len(got) != 1 || got[0].By != "sebastian" {
				t.Fatalf("the plan's replan steps %+v, want sebastian's alone", got)
			}
		})
	}
}

// A replan stops the one card its ask names. A replan of the plan stops
// none: its planner decides on each running card.
func TestAReplanStopsOnlyTheCardItNames(t *testing.T) {
	for _, tc := range []struct {
		name, on, note string
		stops, waits   []string // the closed cards; what s waits on after
	}{
		{"the plan", "p", "Plan #1 goes back to the planner: no card stops.", nil, []string{"c", "w"}},
		{"one card", "w", "Plan #1 goes back to the planner: 1 card stops, and its work stays on its branch.", []string{"w"}, []string{"c", "p"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := replanWorld(t, "done", 2)
			x.startCards()
			if got, err := x.replan(tc.on, factoryd.ReplanAsk{By: "ana", Comment: "too wide"}); err != nil || got != tc.note {
				t.Fatalf("Replan = %q, %v; want %q", got, err, tc.note)
			}
			want := []plans.ReplanStep{{Origin: kernel.ReplanPerson, By: "ana", Comment: "too wide", Stops: tc.stops, Revision: 2}}
			if got := x.steps("p"); !reflect.DeepEqual(got, want) {
				t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
			}
			if p := x.task("p"); p.Status != "queued" || p.Usage != (kernel.TaskUsage{}) || p.FinishedAt != nil {
				t.Fatalf("plan %s with usage %+v, finished %v; want queued with none", p.Status, p.Usage, p.FinishedAt)
			}
			if got := x.wf.reopened(); !reflect.DeepEqual(got, []replanReopen{{ID: "p"}}) {
				t.Fatalf("reopens %+v, want p's without a signal", got)
			}
			for id, ran := range map[string]string{"c": "running", "w": "waiting-human", "s": "waiting-deps", "m": "merged", "x": "closing"} {
				if slices.Contains(tc.stops, id) {
					ran = "closed"
					if state, reason := x.finalReason(id); state != "closed" || reason != replanWhy {
						t.Errorf("%s final %q %q; want closed with %q", id, state, reason, replanWhy)
					}
				}
				if k := x.task(id); k.Status != ran {
					t.Errorf("%s %s, want %s", id, k.Status, ran)
				}
			}
			if got := x.deps("s"); !slices.Equal(got, tc.waits) {
				t.Errorf("s waits on %v, want %v", got, tc.waits)
			}
			if len(tc.stops) > 0 {
				calls := x.f.Calls()
				queued, moved := replanCallAt(calls, "PUT /api/v1/repos/linkshort/linkshort/issues/1/labels"), replanCallAt(calls, "POST /api/v1/repos/linkshort/linkshort/issues/3/dependencies")
				if queued < 0 || moved < 0 || queued > moved {
					t.Errorf("the plan's state label at call %d, #3's wait on #1 at %d; want the reopen first", queued, moved)
				}
			}
		})
	}
}

// An off-main replan stops every started open card, for main loses the work
// they build on: its step names both before the revert of the merged one.
func TestAnOffMainReplanStopsEveryStartedCard(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	x.exec(`UPDATE tasks SET merge_commit = $1 WHERE id = 'm'`, x.f.Commit(repo, "main", "docs", map[string]string{"docs.md": "d\n"}))
	if _, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "start again", OffMain: true}); err != nil {
		t.Fatal(err)
	}
	if got := x.steps("p"); len(got) != 1 || !got[0].OffMain || !slices.Equal(got[0].Stops, []string{"c", "w"}) {
		t.Fatalf("the plan's replan steps %+v, want one off main that stops c and w", got)
	}
}

// A replan that names a card cut into a successor stops the successor,
// which carries the card's key on.
func TestAReplanOfACutCardStopsItsSuccessor(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	next := activityio.SuccessorID("c")
	x.world.create(kernel.Task{ID: next, Kind: "agent", Track: policy.TrackDirect, Source: kernel.SourceSuccessor, Parent: "p", Repository: repo,
		PlanKey: "api", IssueNumber: 8, Status: "queued", PlanRevision: 1})
	x.setStatus(next, "running")
	x.putTimeline(next, "")
	x.setStatus("c", "closed")
	if _, err := x.replan("c", factoryd.ReplanAsk{By: "ana", Comment: "too wide"}); err != nil {
		t.Fatal(err)
	}
	if got := x.steps("p"); len(got) != 1 || !slices.Equal(got[0].Stops, []string{next}) || x.task(next).Status != "closed" {
		t.Fatalf("the plan's replan steps %+v, the successor %s; want it stopped", got, x.task(next).Status)
	}
}

// A plan's card that never started waits while its plan's replan is
// pending, so the planner may still change it, and starts once the revision
// filed. A plan that failed there keeps it until its own case is answered.
// A card that started before passes.
func TestACardWaitsForItsPlansPendingReplan(t *testing.T) {
	const step = `{"step":"replan","origin":"person","by":"ana","comment":"too wide","revision":1,"time":"2026-12-24T07:12:31Z"}` + "\n"
	for _, tc := range []struct{ name, plan, timeline, want string }{
		{"pending", "running", step, "waits on #1, the plan, whose planner writes a new revision"},
		{"failed", "failed", step, "waits on #1, the plan, which failed: the plan's card asks"},
		{"filed", "done", step + `{"step":"replanned","revision":2}` + "\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := replanWorld(t, tc.plan, 1)
			x.putTimeline("p", tc.timeline)
			x.card("new", "db", 5, "queued", 0)
			b := factoryd.BoundedWorkflows{Workflows: x.wf, Store: x.pg, Timelines: x.objects, Policy: func() policy.Tree { return policy.Tree{} }}
			if err := b.Start(context.Background(), "new"); err != nil {
				t.Fatal(err)
			}
			if k := x.task("new"); k.QueueReason != tc.want || (k.AdmittedAt != nil) != (tc.want == "") {
				t.Fatalf("new: reason %q, admitted %v; want reason %q", k.QueueReason, k.AdmittedAt, tc.want)
			}
		})
	}
}
