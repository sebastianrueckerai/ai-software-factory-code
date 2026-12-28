package planning_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
		{"pending", "running", step, "waits on #1, the plan: its new revision is not filed yet"},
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

// planReads counts the reads of a plan's timeline, and fails them when err
// is set.
type planReads struct {
	factoryd.Workflows
	n   int
	err error
}

func (r *planReads) Get(context.Context, string) ([]byte, error) {
	r.n++
	return []byte(`{"step":"replan","origin":"person","revision":1,"time":"2026-12-24T07:12:31Z"}` + "\n"), r.err
}

// One pull of the queue reads a plan's timeline once for all its cards. A
// read that fails keeps each card queued, and its reason says so.
func TestAPullReadsAPlansTimelineOnce(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "waits on #1, the plan: its new revision is not filed yet"},
		{errors.New("no route"), "waits on #1, the plan: the factory could not read its record and tries again each minute"},
	} {
		x := replanWorld(t, "running", 1)
		x.card("new", "db", 5, "queued", 0)
		x.card("next", "web", 6, "queued", 0)
		reads := &planReads{err: tc.err}
		b := factoryd.BoundedWorkflows{Workflows: x.wf, Store: x.pg, Timelines: reads, Policy: func() policy.Tree { return policy.Tree{} }}
		factoryd.PullQueued(t.Context(), x.pg, b)
		if a, c := x.task("new").QueueReason, x.task("next").QueueReason; a != tc.want || c != tc.want || reads.n != 1 {
			t.Errorf("reasons %q and %q after %d reads, want %q twice after 1", a, c, reads.n, tc.want)
		}
	}
}

// A press that stopped after its replan step left the plan done, and its
// cards that never started waiting. The minute pass carries the step out
// once the press had its time: the plan goes back to its planner, or its
// revert starts.
func TestTheReplanPassCarriesOutAStrandedReplan(t *testing.T) {
	step := func(at time.Time, more string) string {
		return `{"step":"replan","origin":"person","by":"ana","comment":"too wide","revision":2` + more + `,"time":"` + at.UTC().Format(time.RFC3339) + `"}` + "\n"
	}
	old := time.Now().Add(-10 * time.Minute)
	for _, tc := range []struct {
		name, timeline string
		standing       cases.QueuePause // the pause before the pass
		reopened       bool
		paused         string // the plan whose pause stands after it
	}{
		{"a replan", step(old, ""), cases.QueuePause{}, true, ""},
		{"one off main", step(old, `,"off_main":true`), cases.QueuePause{}, false, "p"},
		{"a press a moment ago", step(time.Now(), ""), cases.QueuePause{}, false, ""},
		{"a stage's start", strings.Replace(step(old, ""), "person", "stage", 1), cases.QueuePause{}, false, ""},
		{"one whose own pause stands", step(old, ""), cases.QueuePause{Plan: "p", RevertTask: "t-revert"}, false, "p"},
		{"one off main while another plan's pause stands", step(old, `,"off_main":true`), cases.QueuePause{Plan: "other", RevertTask: "t-revert"}, false, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := replanWorld(t, "done", 2)
			x.startCards()
			x.exec(`UPDATE tasks SET merge_commit = $1 WHERE id = 'm'`, x.f.Commit(repo, "main", "docs", map[string]string{"docs.md": "d\n"}))
			x.version.Tree.Projects = map[string]policy.ProjectConfig{"linkshort": {Repository: repo}}
			x.putTimeline("p", tc.timeline)
			if tc.standing.Plan != "" {
				tc.standing.Project, tc.standing.Since, tc.standing.Reverts = repo, time.Now(), []string{"m"}
				if ok, err := x.pg.PauseQueueForRevert(t.Context(), tc.standing); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			x.runner.ReplanPass(t.Context())
			if got := x.wf.reopened(); (len(got) == 1 && got[0].ID == "p") != tc.reopened {
				t.Errorf("reopens %+v, want p's %v", got, tc.reopened)
			}
			if pause, _, err := x.pg.QueuePause(t.Context(), repo); err != nil || pause.Plan != tc.paused {
				t.Errorf("the merge queue paused for %q, %v; want %q", pause.Plan, err, tc.paused)
			}
			tl, err := x.objects.Get(t.Context(), "sessions/p/timeline.jsonl")
			if err != nil || strings.Contains(string(tl), "off_main_failed") {
				t.Errorf("the replan ended: %s, %v", tl, err)
			}
		})
	}
}

// Under the pause of a part's move the minute pass leaves a stranded replan
// as it is, and carries it out once the move's card ends.
func TestTheReplanPassWaitsForAPartsPause(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	x.version.Tree.Projects = map[string]policy.ProjectConfig{"linkshort": {Repository: repo}}
	x.putTimeline("p", `{"step":"replan","origin":"person","by":"ana","revision":2,"time":"`+time.Now().UTC().Add(-10*time.Minute).Format(time.RFC3339)+`"}`+"\n")
	x.runner.Placer = &factoryd.Placer{Pauses: x.pg}
	x.exec(`INSERT INTO tasks (id, kind, status, objective, repository, source, track, issue_number, risk_class, budget_eur) VALUES ('t-part', 'agent', 'in-review', 'move forgejo', 'sf/infra', 'part', 'direct', 40, 'standard', 1)`)
	if _, err := x.pg.StartPause(t.Context(), "t-part", "forgejo", time.Now()); err != nil {
		t.Fatal(err)
	}
	x.runner.ReplanPass(t.Context())
	if got := x.wf.reopened(); len(got) != 0 {
		t.Fatalf("reopens %+v under the pause, want none", got)
	}
	x.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-part'`)
	x.runner.ReplanPass(t.Context())
	if got := x.wf.reopened(); len(got) != 1 || got[0].ID != "p" {
		t.Errorf("reopens %+v after the move, want p's", got)
	}
}

// An off-main replan whose revert fails before its pause ends there: the
// step closes, so the plan's cards wait for no revision that never comes.
// One whose own pause stands goes on waiting for that revert.
func TestARevertThatFailsBeforeItsPauseEndsTheReplan(t *testing.T) {
	for _, standing := range []bool{false, true} {
		x := replanWorld(t, "done", 2)
		x.startCards()
		x.exec(`UPDATE tasks SET merge_commit = $1 WHERE id = 'm'`, x.f.Commit(repo, "main", "docs", map[string]string{"docs.md": "d\n"}))
		if standing {
			x.putTimeline("p", `{"step":"replan","origin":"person","by":"ana","revision":2,"off_main":true,"time":"2026-12-24T07:12:31Z"}`+"\n")
			if ok, err := x.pg.PauseQueueForRevert(t.Context(), cases.QueuePause{Project: repo, Since: time.Now(), Plan: "p", RevertTask: "t-revert", Reverts: []string{"m"}}); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}
		x.f.Fail("GET /api/v1/repos/factory-agent/linkshort", http.StatusInternalServerError, `{"message":"down"}`)
		if _, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "start again", OffMain: true}); err == nil {
			t.Fatal("the replan went through with the fork unread")
		}
		tl, err := x.objects.Get(t.Context(), "sessions/p/timeline.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(tl), `"step":"off_main_failed"`); got == standing {
			t.Errorf("its own pause stands %v: the replan ended %v", standing, got)
		}
	}
}

// strandedOffMain is plan p done, its off-main replan pending for ten
// minutes with no revert begun, card m on main.
func strandedOffMain(t *testing.T) *replanFx {
	t.Helper()
	x := replanWorld(t, "done", 2)
	x.startCards()
	x.exec(`UPDATE tasks SET merge_commit = $1 WHERE id = 'm'`, x.f.Commit(repo, "main", "docs", map[string]string{"docs.md": "d\n"}))
	x.version.Tree.Projects = map[string]policy.ProjectConfig{"linkshort": {Repository: repo}}
	x.putTimeline("p", `{"step":"replan","origin":"person","by":"ana","revision":2,"off_main":true,"time":"`+time.Now().UTC().Add(-10*time.Minute).Format(time.RFC3339)+`"}`+"\n")
	return x
}

// A pass that read the replan while a press's revert was failing waits for
// that revert to end, reads the replan again and starts no second one.
func TestAPassStartsNoRevertForAReplanThatJustEnded(t *testing.T) {
	x := strandedOffMain(t)
	const fork = "GET /api/v1/repos/factory-agent/linkshort"
	begun, end := make(chan struct{}, 2), make(chan struct{})
	x.f.Handle(fork, func(w http.ResponseWriter, _ *http.Request) {
		begun <- struct{}{}
		<-end
		w.WriteHeader(http.StatusInternalServerError)
	})
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := x.replan("p", factoryd.ReplanAsk{By: "ana", OffMain: true}); err == nil {
			t.Error("the press went through with the fork unread")
		}
	})
	<-begun
	wg.Go(func() { x.runner.ReplanPass(context.Background()) })
	time.Sleep(500 * time.Millisecond) // the pass read the replan and waits for the press's revert
	close(end)
	wg.Wait()
	if len(begun) != 0 {
		t.Fatal("a second revert began after the replan ended")
	}
}

// The replan ends before the pause of its failed revert lifts, so no pass
// finds it waiting with no pause. When the lift fails too, the pause pass
// lifts the pause and files no card for it.
func TestAReplanEndsBeforeThePauseOfItsFailedRevertLifts(t *testing.T) {
	x := strandedOffMain(t)
	x.exec(`CREATE FUNCTION no_lift() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no lift'; END $$`)
	x.exec(`CREATE TRIGGER no_lift BEFORE DELETE ON queue_pauses FOR EACH ROW EXECUTE FUNCTION no_lift()`)
	drop := func() {
		_, _ = x.pg.DB().ExecContext(context.Background(), `DROP FUNCTION IF EXISTS no_lift() CASCADE`)
	}
	t.Cleanup(drop)
	x.f.Fail("POST /api/v1/repos/linkshort/linkshort/pulls", http.StatusInternalServerError, `{"message":"down"}`)
	if _, err := x.replan("p", factoryd.ReplanAsk{By: "ana", OffMain: true}); err == nil {
		t.Fatal("the revert went through with no pull request")
	}
	if pause, _, err := x.pg.QueuePause(t.Context(), repo); err != nil || pause.Plan != "p" {
		t.Fatalf("pause %+v, %v; want p's, which could not lift", pause, err)
	}
	tl, err := x.objects.Get(t.Context(), "sessions/p/timeline.jsonl")
	if err != nil || !strings.Contains(string(tl), `"step":"off_main_failed"`) {
		t.Fatalf("the timeline %s, %v; want the replan ended", tl, err)
	}
	drop()
	x.f.Unhandle("POST /api/v1/repos/linkshort/linkshort/pulls")
	x.exec(`UPDATE queue_pauses SET since = since - interval '11 minutes'`)
	x.runner.RevertPausePass(t.Context())
	if pause, paused, err := x.pg.QueuePause(t.Context(), repo); err != nil || paused {
		t.Fatalf("pause %+v, %v; want it lifted", pause, err)
	}
}
