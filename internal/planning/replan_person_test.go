package planning_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const replanWhy = "stopped for the replan of plan #1"

func TestReplanOfAPlanStopsItsStartedOpenCards(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	got, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "too wide"})
	if want := "Plan #1 goes back to the planner: 2 cards stop, and their work stays on their branches."; err != nil || got != want {
		t.Fatalf("Replan = %q, %v; want %q", got, err, want)
	}
	want := []factoryd.ReplanStep{{Origin: factoryd.ReplanPerson, By: "ana", Comment: "too wide", Stops: []string{"c", "w"}, Revision: 2}}
	if got := x.steps("p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
	}
	if p := x.task("p"); p.Status != "queued" || p.Usage != (kernel.TaskUsage{}) || p.FinishedAt != nil {
		t.Fatalf("plan %s with usage %+v, finished %v; want queued with none", p.Status, p.Usage, p.FinishedAt)
	}
	if got := x.wf.reopened(); !reflect.DeepEqual(got, []replanReopen{{ID: "p"}}) {
		t.Fatalf("reopens %+v, want p's without a signal", got)
	}
	for _, id := range []string{"c", "w"} {
		if state, reason := x.finalReason(id); x.task(id).Status != "closed" || state != "closed" || reason != replanWhy {
			t.Fatalf("%s %s, final %q %q; want closed with %q", id, x.task(id).Status, state, reason, replanWhy)
		}
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan in place of c and w", got)
	}
	if s, m, k := x.task("s"), x.task("m"), x.task("x"); s.Status != "waiting-deps" || m.Status != "merged" || k.Status != "closing" {
		t.Fatalf("s %s, m %s, x %s; want the unstarted, the merged and the closing card untouched", s.Status, m.Status, k.Status)
	}
	calls := x.f.Calls()
	queued, moved := replanCallAt(calls, "PUT /api/v1/repos/linkshort/linkshort/issues/1/labels"), replanCallAt(calls, "POST /api/v1/repos/linkshort/linkshort/issues/3/dependencies")
	if queued < 0 || moved < 0 || queued > moved {
		t.Fatalf("the plan's state label at call %d, #3's wait on #1 at %d; want the reopen first", queued, moved)
	}
}

func TestReplanOfAPlansChildReplansItsPlan(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startedAt("c", 1)
	got, err := x.replan("c", factoryd.ReplanAsk{By: "ana", Comment: "too wide"})
	if want := "Plan #1 goes back to the planner: 1 card stops, and its work stays on its branch."; err != nil || got != want {
		t.Fatalf("Replan = %q, %v; want %q", got, err, want)
	}
	want := []factoryd.ReplanStep{{Origin: factoryd.ReplanPerson, By: "ana", Comment: "too wide", Stops: []string{"c"}, Revision: 2}}
	if got := x.steps("p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
	}
	if got := x.steps("c"); len(got) != 0 {
		t.Fatalf("the child's replan steps %+v, want none", got)
	}
	if p := x.task("p"); p.Status != "queued" {
		t.Fatalf("plan %s, want queued", p.Status)
	}
}

func TestReplanTwiceRefusesTheSecondAndStopsNothingMore(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	if _, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "too wide"}); err != nil {
		t.Fatal(err)
	}
	_, err := x.replan("p", factoryd.ReplanAsk{By: "bo", Comment: "smaller"})
	if want := factoryd.ErrNoReplan("Plan #1 is being replanned: wait for its revision."); err != want {
		t.Fatalf("the second Replan: %v, want %q", err, want)
	}
	if got := x.steps("p"); len(got) != 1 || got[0].By != "ana" {
		t.Fatalf("the plan's replan steps %+v, want ana's alone", got)
	}
	if n := len(x.lines("w", "final")); n != 1 {
		t.Fatalf("w's final steps: %d, want 1", n)
	}
	if got := x.wf.reopened(); !reflect.DeepEqual(got, []replanReopen{{ID: "p"}, {ID: "p"}}) {
		t.Fatalf("reopens %+v, want p's twice", got)
	}
}

func TestReplanWithTheStopMadeHealsTheReopenOfAPlanInAnyRunStatus(t *testing.T) {
	refused := factoryd.ErrNoReplan("Plan #1 is being replanned: wait for its revision.")
	for _, tc := range []struct {
		status, after string
		reopened      bool
		note          string
		refused       error
	}{
		{"failed", "queued", true, "Plan #1 goes back to the planner: 1 card stops, and its work stays on its branch.", nil},
		{"queued", "queued", true, "", refused},
		{"running", "running", false, "", refused},
		{"waiting-human", "waiting-human", false, "", refused},
	} {
		t.Run(tc.status, func(t *testing.T) {
			x := replanPending(t, tc.status)
			x.setStatus("c", "closed")
			if got, err := x.replan("c", factoryd.ReplanAsk{By: "ana", Comment: "too wide"}); got != tc.note || err != tc.refused {
				t.Fatalf("Replan = %q, %v; want %q, %v", got, err, tc.note, tc.refused)
			}
			if p := x.task("p"); p.Status != tc.after {
				t.Fatalf("plan %s, want %s", p.Status, tc.after)
			}
			if got := x.wf.reopened(); !reflect.DeepEqual(got, []replanReopen{{ID: "p"}}) || (x.f.Issue(repo, 1).State == "open") != tc.reopened {
				t.Fatalf("reopens %+v, issue #1 %s; want p's and the issue reopened %t", got, x.f.Issue(repo, 1).State, tc.reopened)
			}
			if got := x.steps("p"); len(got) != 1 {
				t.Fatalf("the plan's replan steps %+v, want the cut's alone", got)
			}
		})
	}
}

func TestReplanCompletesAReplanWhoseReopenFailedForWhoeverPressesNext(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	x.wf.fails = 1
	if _, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "too wide"}); err == nil || errors.As(err, new(factoryd.ErrNoReplan)) {
		t.Fatalf("the first press answered %v, want its reopen's error", err)
	}
	if c, w := x.task("c"), x.task("w"); c.Status != "running" || w.Status != "waiting-human" {
		t.Fatalf("after the failed reopen c %s, w %s; want both still open", c.Status, w.Status)
	}
	got, err := x.replan("p", factoryd.ReplanAsk{By: "bo", Comment: "smaller"})
	if want := "Plan #1 goes back to the planner: 2 cards stop, and their work stays on their branches."; err != nil || got != want {
		t.Fatalf("the second press = %q, %v; want %q", got, err, want)
	}
	if got := x.steps("p"); len(got) != 1 || got[0].By != "ana" {
		t.Fatalf("the plan's replan steps %+v, want ana's alone", got)
	}
	if got := x.wf.reopened(); !reflect.DeepEqual(got, []replanReopen{{ID: "p"}}) || x.task("p").Status != "queued" {
		t.Fatalf("reopens %+v, plan %s; want p's run started, the plan queued", got, x.task("p").Status)
	}
	for _, id := range []string{"c", "w"} {
		if _, reason := x.finalReason(id); x.task(id).Status != "closed" || reason != replanWhy {
			t.Fatalf("%s %s (%q), want closed for the replan", id, x.task(id).Status, reason)
		}
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan alone", got)
	}
	if got := x.stopped(); !reflect.DeepEqual(got, factoryd.ReplanWait{Stopped: true, By: "ana", Comment: "too wide"}) {
		t.Fatalf("the planner's wait %+v; want stopped with ana's words", got)
	}
}

func TestReplanRefusesAPlanThatCannotTakeIt(t *testing.T) {
	for name, tc := range map[string]struct {
		status    string
		revisions int
		closed    bool
		pending   bool
		want      factoryd.ErrNoReplan
	}{
		"criteria met":     {"done", 2, true, false, "Plan #1 is closed: its criteria are met. File a new card or plan for the change."},
		"a person's close": {"closed", 2, false, false, "Plan #1 is closed: a person closed it. File a new card or plan for the change."},
		"closed pending":   {"closed", 2, false, true, "Plan #1 is closed: a person closed it. File a new card or plan for the change."},
		"planning":         {"running", 0, false, false, "Plan #1 is running: it has not filed its cards yet. Comment on its issue to change the plan."},
		"closing":          {"closing", 2, false, false, "Plan #1 is closing: replan it once it has ended."},
	} {
		t.Run(name, func(t *testing.T) {
			x := replanWorld(t, tc.status, tc.revisions)
			if tc.closed {
				x.closePlan("p")
			}
			x.startedAt("c", 1)
			steps := 0
			if tc.pending {
				x.append("p", "replan", map[string]any{"origin": factoryd.ReplanPerson, "by": "bo"})
				steps = 1
			}
			if _, err := x.replan("c", factoryd.ReplanAsk{By: "ana", Comment: "too wide"}); err != tc.want {
				t.Fatalf("Replan: %v, want %q", err, tc.want)
			}
			if p, c := x.task("p"), x.task("c"); p.Status != tc.status || c.Status != "running" || len(x.steps("p")) != steps || len(x.wf.reopened()) != 0 {
				t.Fatalf("plan %s, c %s, steps %+v, reopens %+v; want both untouched", p.Status, c.Status, x.steps("p"), x.wf.reopened())
			}
		})
	}
}

func TestReplanWithOffMainRefusesAPlanWithNoCardOnMain(t *testing.T) {
	x := replanWorld(t, "done", 2)
	x.startCards()
	x.exec(`UPDATE tasks SET reverted_at = now() WHERE id = 'm'`)
	if _, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "too wide", OffMain: true}); err != factoryd.ErrNoReplan("Plan #1 has no card on main: replan without taking work off main.") {
		t.Fatalf("Replan: %v, want the no-card-on-main refusal", err)
	}
	if got := x.steps("p"); len(got) != 0 {
		t.Fatalf("the plan's replan steps %+v, want none", got)
	}
}

// A person's replan with off main takes the plan's merged cards off main:
// the merge queue pauses on the revert card it files, the replan step
// waits with off_main, and the plan stays done until the revert lands.
func TestReplanWithOffMainTakesTheMergedCardsOffMain(t *testing.T) {
	x := replanWorld(t, "done", 1)
	w := x.world
	x.startCards()
	head := func() string {
		sha, err := w.fj.BranchHeadSHA(context.Background(), "linkshort", "linkshort", "main")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	x.exec(`UPDATE tasks SET merge_commit = $1 WHERE id = 'm'`, head())
	w.f.Commit(repo, "main", "merge the links api", map[string]string{"internal/links/links.go": "package links\n"})
	x.exec(`UPDATE tasks SET merge_commit = $1 WHERE id = 'c'`, head())
	note, err := x.replan("p", factoryd.ReplanAsk{By: "ana", Comment: "too wide", OffMain: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "come off main") || !strings.Contains(note, "Once the revert lands") {
		t.Fatalf("the note %q, want the revert's and what follows its end", note)
	}
	pause, paused, err := x.world.pg.QueuePause(context.Background(), repo)
	if err != nil || !paused || pause.Plan != "p" {
		t.Fatalf("QueuePause = %+v, %v, want the plan's pause", pause, err)
	}
	if card, filed, err := x.world.pg.Task(context.Background(), pause.RevertTask); err != nil || !filed {
		t.Fatalf("the revert card = %v, %v, want it filed", filed, err)
	} else if card.IssueNumber == 0 {
		t.Fatalf("the revert card %s holds no issue", card.ID)
	}
	if got := x.lines("p", "replan"); len(got) != 1 || got[0]["off_main"] != true {
		t.Fatalf("the plan's replan steps %+v, want one waiting with off_main", got)
	}
	if status := x.world.task("p").Status; status != "done" {
		t.Fatalf("the plan is %s, want it done until the revert lands", status)
	}
}
