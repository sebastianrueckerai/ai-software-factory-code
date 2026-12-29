package gates_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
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
// hold, since main's own run follows. On a stage's branch no run follows, and
// main may hold a newer migration than the pull request's, so there every file
// counts as changed and the checks run again.
func TestAMoveOfAStagesBranchRunsTheChecksAgain(t *testing.T) {
	const migration = "internal/factoryd/migrations/20261201120000_x.sql"
	for _, tc := range []struct {
		into, file string
		want       []string
	}{{"main", "x.go", []string{}}, {"main", migration, []string{"Makefile", migration}}, {stageBranch, "x.go", []string{"Makefile", "x.go"}}} {
		into, want := tc.into, tc.want
		t.Run(into+" "+tc.file, func(t *testing.T) {
			r := newRig(t, g1Tree(policy.MergeAuto))
			if into != "main" {
				r.fj.SetBranch(repoFull, into, r.base)
			}
			repo := kernel.Repo{Owner: "sf", Name: "repo"}
			if err := r.f.EnsureFork(t.Context(), repo); err != nil {
				t.Fatal(err)
			}
			fork := r.f.Fork(repo).String()
			r.head = r.fj.Commit(fork, "factory/t1", "the card's work", map[string]string{tc.file: "x\n", "Makefile": "check:\n"})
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

// stageRig is a stage with card #41 merged into its branch, main moved since, and integration
// card t1, whose pull request into main holds head's files on the branch with main merged in.
func stageRig(t *testing.T, head map[string]string) *rig {
	t.Helper()
	r := newRig(t, g1Tree(policy.MergeAuto))
	exec(t, r.pg, `DELETE FROM tasks`)
	g3Seed(r, g3CriteriaPlan(), "done")
	r.fj.SetBranch(repoFull, stageBranch, r.base)
	card := r.fj.Commit(repoFull, "card-one", "card one's work", map[string]string{"both.txt": "stage\n", "internal/factoryd/migrations/20261201120000_x.sql": "SELECT 1;\n"})
	n := r.fj.AddPull(repoFull, repoFull, "card-one", stageBranch, r.fj.BotUser, "card one").Number
	if err := r.f.MergePullRequest(t.Context(), "merge-tok", "sf", "repo", n, card, forge.Attribution{}, "card one"); err != nil {
		t.Fatal(err)
	}
	g3Task(r, kernel.Task{ID: "card-foundation", Status: "merged", Source: kernel.SourcePlan, Parent: g3Plan, PlanKey: "foundation", Base: stageBranch, PRNumber: n, IssueNumber: 41, Objective: "Lay the store out"})
	exec(t, r.pg, `UPDATE tasks SET merge_commit = $1 WHERE id = 'card-foundation'`, r.fj.Branch(repoFull, stageBranch))
	main := r.fj.Commit(repoFull, "main", "another plan", map[string]string{"both.txt": "main\n"})
	files := map[string]string{"both.txt": "main\nstage\n"}
	maps.Copy(files, head)
	r.head = r.fj.CommitMerge(repoFull, "factory/t1", "main merged in", files, r.fj.Branch(repoFull, stageBranch), main)
	r.pr = r.fj.AddPull(repoFull, repoFull, "factory/t1", "main", r.fj.BotUser, "the stage").Number
	r.card(func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.Base, k.Integration = kernel.SourcePlan, g3Plan, "integration", stageBranch, true
	})
	return r
}

// The gates of a stage's merge read the class of every path of the stage, and of the diff only what
// no card's gate read: this card's own file and its resolution of the conflict with main.
func TestAStagesMergeIsReadWhereNoCardsGateRead(t *testing.T) {
	r := stageRig(t, map[string]string{"own.go": "package own\n"})
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	const migration = "internal/factoryd/migrations/20261201120000_x.sql"
	line := "card #41, Lay the store out: risk class migration; migrations " + migration + "; changes both.txt, " + migration
	if g.Class != "migration" || g.Outcome != policy.OutcomeAuto || g.Into != "" || !slices.Equal(g.Migrations, []string{migration}) || !slices.Equal(g.Stage, []string{line}) {
		t.Errorf("gate = %+v, want the stage's class migration, no human, and the line %q", g, line)
	}
	r.gateway.replies = []reply{{args: g1Approve}}
	if _, err := g1Review(r, gateresults.GateResults{Policy: g}); err != nil {
		t.Fatal(err)
	}
	var in struct{ Scope, Diff string }
	if err := json.Unmarshal([]byte(r.gateway.calls[0].user), &in); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(in.Scope, "This pull request merges the branch of a plan's stage into main.") {
		t.Errorf("scope = %q", in.Scope)
	}
	for want, there := range map[string]bool{"+package own": true, "-<<<<<<<": true, "->>>>>>>": true, "SELECT 1;": false} {
		if strings.Contains(in.Diff, want) != there {
			t.Errorf("the review's diff holds %q: %t, want %t\n%s", want, !there, there, in.Diff)
		}
	}
}

// A commit on the stage's branch that no card merged is read whole, since no gate read it.
func TestAStagesMergeIsReadWholeWithACommitNoCardMerged(t *testing.T) {
	r := stageRig(t, nil)
	exec(t, r.pg, `UPDATE tasks SET merge_commit = 'another' WHERE id = 'card-foundation'`)
	r.gateway.replies = []reply{{args: g1Approve}}
	if _, err := g1Review(r, gateresults.GateResults{}); err != nil {
		t.Fatal(err)
	}
	if in := r.gateway.calls[0].user; !strings.Contains(in, "SELECT 1;") || strings.Contains(in, `"scope"`) {
		t.Errorf("the review reads %s, want the whole diff", in)
	}
}

// A card merges into its stage's branch with no human, whatever the project's merge rule and its class.
func TestACardMergesIntoItsStagesBranchWithNoHuman(t *testing.T) {
	r := newRig(t, g1Tree(policy.MergeHuman))
	r.fj.SetBranch(repoFull, stageBranch, r.base)
	r.head = r.fj.Commit(repoFull, "stage-card", "work", map[string]string{"k8s/a.yaml": "a: 1\n", "internal/factoryd/migrations/20261201120000_x.sql": "SELECT 1;\n"})
	r.pr = r.fj.AddPull(repoFull, repoFull, "stage-card", stageBranch, r.fj.BotUser, "the card").Number
	r.card(func(k *kernel.Task) { k.Base = stageBranch })
	g1Green(r)
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	res := gateresults.GateResults{Policy: g, ChecksPassed: true}
	ok, met, unmet := taskflow.AutoMerge(res, gateresults.Review{Verdict: "approve"}, kernel.SourcePlan)
	if g.Class != "high" || g.Outcome != policy.OutcomeAuto || !ok {
		t.Fatalf("gate = %+v, unmet %q; want class high recorded and no human", g, unmet)
	}
	if ok, _, unmet := taskflow.AutoMerge(res, gateresults.Review{Note: "the gateway refused"}, kernel.SourcePlan); ok || len(unmet) != 1 {
		t.Errorf("a card with no review: ok %t, unmet %q; want the missing review alone", ok, unmet)
	}
	got, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, gateresults.AutoApprover, "", met)
	if err != nil || !got.Merged {
		t.Fatalf("merge = %+v, %v; want merged", got, err)
	}
}
