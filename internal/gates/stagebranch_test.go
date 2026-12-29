package gates_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const stageBranch = "stage-t-plan-r1"

func enter(t *testing.T, r *rig, id string) int {
	t.Helper()
	ahead, err := run[int](t, r, stepnames.ActivityEnterQueue, id)
	if err != nil {
		t.Fatal(err)
	}
	return ahead
}

// A stage's branch has a queue of its own, which a red main does not pause.
func TestAStagesBranchHasItsOwnQueue(t *testing.T) {
	r := newRig(t, nil)
	r.card(func(k *kernel.Task) { k.Base = stageBranch })
	g3Task(r, kernel.Task{ID: "t-next", Status: "in-review", Source: "api", Base: stageBranch})
	g3Task(r, kernel.Task{ID: "t-single", Status: "in-review", Source: "api"})
	for _, c := range []struct {
		id    string
		ahead int
	}{{"t1", 0}, {"t-next", 1}, {"t-single", 0}} {
		if got := enter(t, r, c.id); got != c.ahead {
			t.Errorf("%s has %d ahead of it, want %d", c.id, got, c.ahead)
		}
	}
	if _, err := r.pg.PauseQueue(t.Context(), cases.QueuePause{Project: repoFull, RunID: 1, SHA: r.base, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if stage, single := enter(t, r, "t1"), enter(t, r, "t-single"); stage != 0 || single != 1 {
		t.Errorf("under a red main the stage's card has %d ahead and the single card %d, want 0 and 1", stage, single)
	}
	if next := enter(t, r, "t-next"); next != 1 {
		t.Errorf("under a red main the stage's second card has %d ahead, want 1", next)
	}
	places, err := r.pg.MergeQueuePlaces(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if places["t1"].Ahead != 0 || places["t-next"].Ahead != 1 || places["t-next"].HeadTask != "t1" || places["t-single"].Ahead != 1 {
		t.Errorf("places = %+v, want t1 ahead of t-next alone and t-single behind the pause", places)
	}
	if _, _, _, err := r.pg.LeaveQueue(t.Context(), "t1"); err != nil {
		t.Fatal(err)
	}
	if got := enter(t, r, "t-next"); got != 0 {
		t.Errorf("once t1 left, t-next has %d ahead, want its turn", got)
	}
}

// The branch moved on a file the pull request does not touch. On main its checks
// hold, since main's own run follows. On a stage's branch no run follows, so
// every file counts as changed and the checks run again.
func TestAMoveOfAStagesBranchRunsTheChecksAgain(t *testing.T) {
	for into, want := range map[string][]string{"main": {}, stageBranch: {"Makefile", "x.go"}} {
		t.Run(into, func(t *testing.T) {
			r := newRig(t, nil)
			if into != "main" {
				r.fj.SetBranch(repoFull, into, r.base)
			}
			repo := kernel.Repo{Owner: "sf", Name: "repo"}
			if err := r.f.EnsureFork(t.Context(), repo); err != nil {
				t.Fatal(err)
			}
			fork := r.f.Fork(repo).String()
			r.head = r.fj.Commit(fork, "factory/t1", "the card's work", map[string]string{"x.go": "package x\n", "Makefile": "check:\n"})
			r.pr = r.fj.AddPull(repoFull, fork, "factory/t1", into, r.fj.BotUser, "the card").Number
			r.card(func(k *kernel.Task) { k.Base = into })
			moved := r.fj.Commit(repoFull, into, "another card", map[string]string{"other.txt": "other\n"})
			res, err := run[activityio.SyncResult](t, r, stepnames.ActivitySyncWithMain, r.task, r.pr, r.head)
			if err != nil {
				t.Fatal(err)
			}
			got := slices.Sorted(slices.Values(res.Overlap))
			if res.To == r.head || res.Main != moved || !slices.Equal(got, want) {
				t.Errorf("sync = %+v, want a new head with %s's %s merged in and the overlap %q", res, into, moved, want)
			}
		})
	}
}

// A card merged into its stage's branch opens no production hold, and only the
// cards of its stage read its work as there. Once the stage is on main, every card does.
func TestACardMergedIntoItsStagesBranchIsNotOnMain(t *testing.T) {
	r := newRig(t, nil)
	g3Seed(r, g3CriteriaPlan(), "done")
	g3Task(r, kernel.Task{ID: "card-foundation", Status: "merged", Source: kernel.SourcePlan, Parent: g3Plan, PlanKey: "foundation", Base: stageBranch, PRNumber: 41})
	g3Task(r, kernel.Task{ID: "t-int", Status: "queued", Source: kernel.SourcePlan, Parent: g3Plan, PlanKey: "integration", Base: stageBranch})
	g3Task(r, kernel.Task{ID: "t-outside", Status: "queued", Source: "api"})
	g3Merge(r, "card-foundation")
	for _, id := range []string{"t-int", "t-outside"} {
		if err := r.pg.AddTaskDeps(t.Context(), id, []string{"card-foundation"}); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (open, uncarried, stage, outside int) {
		t.Helper()
		groups, err := r.pg.OpenGroups(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		cards, err := r.pg.UncarriedMerged(t.Context(), repoFull)
		if err != nil {
			t.Fatal(err)
		}
		waits := func(id string) int {
			deps, err := r.pg.OpenDependencies(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			return len(deps)
		}
		return len(groups[repoFull]), len(cards), waits("t-int"), waits("t-outside")
	}
	if open, uncarried, stage, outside := state(); open != 0 || uncarried != 0 || stage != 0 || outside != 1 {
		t.Errorf("on the stage's branch: %d open groups, %d cards without a run, %d waits of the stage's card, %d of the outside card; want 0, 0, 0, 1", open, uncarried, stage, outside)
	}
	exec(t, r.pg, `UPDATE tasks SET base = 'main' WHERE id = 'card-foundation'`)
	if open, uncarried, stage, outside := state(); open != 1 || uncarried != 1 || stage != 0 || outside != 0 {
		t.Errorf("on main: %d open groups, %d cards without a run, %d waits of the stage's card, %d of the outside card; want 1, 1, 0, 0", open, uncarried, stage, outside)
	}
}

// The rows of an integration card that merged judge main only when its merge reached main.
func TestTheRowsOfACardOffMainDoNotJudgeMain(t *testing.T) {
	for base, want := range map[string]bool{"main": true, stageBranch: false} {
		t.Run(base, func(t *testing.T) {
			g := g4New(t)
			g.card("card-foundation", "foundation", "done", g4At(8, 0))
			g.merged("card-foundation", "h1", g4At(8, 0))
			g.integ("done", true)
			exec(t, g.pg, `UPDATE tasks SET base = $1 WHERE id = 't-int'`, base)
			if got := g.judges(); got != want {
				t.Errorf("rows judge main = %v, want %v", got, want)
			}
		})
	}
}
