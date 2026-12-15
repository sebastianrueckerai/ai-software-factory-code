package planning_test

import (
	"context"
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
	want := []factoryd.ReplanStep{{Origin: kernel.ReplanPerson, By: "ana", Comment: "too wide", Stops: []string{"c", "w"}, Revision: 2}}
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
