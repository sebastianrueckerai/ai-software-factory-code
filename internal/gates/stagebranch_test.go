package gates_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	// main holds the stage from its last card's merge on, before the other cards are marked
	exec(t, r.pg, `UPDATE tasks SET base = $1 WHERE id = 'card-foundation'`, stageBranch)
	exec(t, r.pg, `UPDATE tasks SET integration = true, status = 'merged', finished_at = now() WHERE id = 't-int'`)
	g3Merge(r, "t-int")
	if open, _, _, _ := state(); open != 1 {
		t.Errorf("once the stage's last card merged: %d open groups, want 1", open)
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

// A class that asks for an audit or a schema review asks no human for the merge into a stage's branch,
// whatever the project's merge rule.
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

// stageMergeRig is the integration card t1 at its merge, green and approved: its branch on the fork
// holds the stage's branch as it stood when the card started, with head's files.
func stageMergeRig(t *testing.T, head map[string]string) *rig {
	t.Helper()
	r := newRig(t, g1Tree(policy.MergeAuto))
	exec(t, r.pg, `DELETE FROM tasks`)
	g3Seed(r, g3CriteriaPlan(), "done")
	r.fj.SetBranch(repoFull, stageBranch, r.base)
	r.fj.Commit(repoFull, stageBranch, "card one's merge", map[string]string{"one.txt": "one\n"})
	if _, err := r.pg.OpenStageBranch(t.Context(), repoFull, g3Plan, stageBranch); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetStageMain(t.Context(), stageBranch, time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := kernel.Repo{Owner: "sf", Name: "repo"}
	if err := r.f.EnsureFork(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	fork := r.f.Fork(repo).String()
	r.head = r.fj.CommitMerge(fork, "factory/t1", "the stage's work", head, r.fj.Branch(repoFull, stageBranch))
	r.pr = r.fj.AddPull(repoFull, fork, "factory/t1", "main", r.fj.BotUser, "the stage").Number
	r.fj.AddStatus(repoFull, r.head, "ci/check", "success")
	r.card(func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.Base, k.Integration = kernel.SourcePlan, g3Plan, "integration", stageBranch, true
	})
	return r
}

// A stage's merge says that main holds each card of the stage. A card that merged into the branch after
// the integration card took it goes into that card's branch first, and its gates run again on the new
// head. Where the two conflict, the agent merges the stage's branch.
func TestAStageMergesWithEveryCardOfItsBranch(t *testing.T) {
	merge := func(r *rig) gateresults.MergeResult {
		res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	t.Run("late card", func(t *testing.T) {
		r := stageMergeRig(t, map[string]string{"last.txt": "last\n"})
		late := r.fj.Commit(repoFull, stageBranch, "the late card's merge", map[string]string{"late.txt": "late\n"})
		res := merge(r)
		if _, on := r.fj.File(repoFull, "main", "last.txt"); res.Merged || !res.MovedHead || on {
			t.Fatalf("merge = %+v, on main %t; want it refused for a head that moved", res, on)
		}
		fork := r.fj.BotUser + "/repo"
		if got := r.fj.Parents(fork, r.fj.Branch(fork, "factory/t1")); !slices.Equal(got, []string{r.head, late}) {
			t.Errorf("the card's branch has the parents %q, want the gated head %s and the stage's %s", got, r.head, late)
		}
	})
	t.Run("conflict", func(t *testing.T) {
		r := stageMergeRig(t, map[string]string{"both.txt": "last\n"})
		r.fj.Commit(repoFull, stageBranch, "the late card's merge", map[string]string{"both.txt": "late\n"})
		if res := merge(r); res.Merged || !res.Conflict || res.Branch != stageBranch || !strings.Contains(res.Refusal, "both.txt") {
			t.Fatalf("merge = %+v, want a conflict with the stage's branch in both.txt", res)
		}
	})
}

// A card that waited on hold for work outside its stage meets that work at its turn: the factory merges
// main into the stage's branch, and the branch into the card's. A card whose own branch holds the work
// already needs neither, and a main that conflicts with the stage goes to the card's agent.
func TestAStageCardsTurnBringsTheWorkItWaitedFor(t *testing.T) {
	for name, tc := range map[string]struct {
		file     string // what the outside card changes on main
		own      bool   // the card merged main itself
		conflict string
	}{
		"brought":  {file: "outside.txt"},
		"held":     {file: "one.txt", own: true},
		"conflict": {file: "one.txt", conflict: "main and " + stageBranch + " conflict in one.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			r := stageMergeRig(t, nil)
			outside := r.fj.Commit(repoFull, "main", "the outside card's merge", map[string]string{tc.file: "outside\n"})
			g3Task(r, kernel.Task{ID: "t-outside", Status: "queued", Source: "api"})
			exec(t, r.pg, `UPDATE tasks SET status = 'done', merge_commit = $1, finished_at = now() + interval '1 minute' WHERE id = 't-outside'`, outside)
			r.card(func(k *kernel.Task) {
				k.Source, k.Parent, k.PlanKey, k.Base = kernel.SourcePlan, g3Plan, "later", stageBranch
			})
			if err := r.pg.AddTaskDeps(t.Context(), r.task, []string{"t-outside"}); err != nil {
				t.Fatal(err)
			}
			fork, stage := r.fj.BotUser+"/repo", r.fj.Branch(repoFull, stageBranch)
			parents := []string{stage}
			if tc.own {
				parents = append(parents, outside)
			}
			r.head = r.fj.CommitMerge(fork, "factory/t1", "the card's work", map[string]string{"card.txt": "card\n"}, parents...)
			r.pr = r.fj.AddPull(repoFull, fork, "factory/t1", stageBranch, r.fj.BotUser, "the card").Number
			exec(t, r.pg, `UPDATE tasks SET pr_number = $1 WHERE id = 't1'`, r.pr)
			res, err := run[activityio.SyncResult](t, r, stepnames.ActivitySyncWithMain, r.task, r.pr, r.head)
			if err != nil {
				t.Fatal(err)
			}
			if res.Conflict != tc.conflict || tc.conflict != "" && res.Branch != "main" {
				t.Fatalf("sync = %+v, want the conflict %q of main", res, tc.conflict)
			}
			_, held := r.fj.File(fork, "factory/t1", "outside.txt")
			if want := name == "brought"; held != want || (r.fj.Branch(repoFull, stageBranch) != stage) != want {
				t.Errorf("the card's branch holds the work %t, the stage's branch moved %t; want %t", held, r.fj.Branch(repoFull, stageBranch) != stage, want)
			}
		})
	}
}

// The factory's own commits on a stage's branch, a merge of main and a revert, bring nothing that no gate
// read, so the stage's review still reads only what the integration card did.
func TestTheFactorysOwnCommitsOnAStageAreNotReadAgain(t *testing.T) {
	r := stageRig(t, nil)
	made := r.fj.Commit(repoFull, stageBranch, "Merge main", map[string]string{"main.txt": "main\n"})
	if _, err := r.pg.OpenStageBranch(t.Context(), repoFull, g3Plan, stageBranch); err != nil {
		t.Fatal(err)
	}
	r.head = r.fj.CommitMerge(repoFull, "factory/t1", "main merged in", map[string]string{"both.txt": "main\nstage\n", "own.go": "package own\n"}, made, r.fj.Branch(repoFull, "main"))
	for _, known := range []bool{false, true} {
		if known {
			if err := r.pg.AddStageCommits(t.Context(), stageBranch, made); err != nil {
				t.Fatal(err)
			}
		}
		n := len(r.gateway.calls)
		r.gateway.replies = append(r.gateway.replies, reply{args: g1Approve})
		if _, err := g1Review(r, gateresults.GateResults{}); err != nil {
			t.Fatal(err)
		}
		if whole := strings.Contains(r.gateway.calls[n].user, "main.txt"); whole == known {
			t.Errorf("commit on record %t: the review reads the whole diff %t\n%s", known, whole, r.gateway.calls[n].user)
		}
	}
}

// A file that steers a session from its clone works on the stage's later cards at once, so a card that
// changes one asks its human at its own merge, whatever the file's class, and says why. Every other class that
// keeps a human asks nobody there: the stage's merge into main asks for all of them.
func TestAStageCardAsksOnlyForWhatSteersTheStagesSessions(t *testing.T) {
	human := func(tr *policy.Tree) {
		g1Tree(policy.MergeAuto)(tr)
		d := &tr.Document.Risk
		d.Classes = slices.Insert(d.Classes, 1, policy.RiskClass{Name: "prompts", Outcome: policy.OutcomeRequiresApproval, Human: true}, policy.RiskClass{Name: "runner", Outcome: policy.OutcomeRequiresApproval}, policy.RiskClass{Name: "policy", Outcome: policy.OutcomeRequiresApproval, Human: true},
			policy.RiskClass{Name: "removal", Outcome: policy.OutcomeRequiresApproval, Human: true, Migration: true})
		d.Rules = slices.Insert(d.Rules, 0, policy.RiskRule{Class: "runner", Paths: []string{"check", "scripts/pg-test.sh"}}, policy.RiskRule{Class: "policy", Paths: []string{"**/AGENTS.md", "factory/**"}},
			policy.RiskRule{Class: "prompts", Paths: []string{"internal/prompts/**"}}, policy.RiskRule{Class: "removal", Paths: []string{"**/migrations/**/*_removal.sql"}})
	}
	const asks, auto = policy.OutcomeRequiresApproval, policy.OutcomeAuto
	const removal = "internal/factoryd/migrations/20261201120000_x_removal.sql"
	for file, tc := range map[string]struct{ class, card, main string }{
		"AGENTS.md":             {"policy", asks, asks},
		"check":                 {"runner", asks, asks},
		"docs/CONTEXT.md":       {"normal", asks, auto},
		".opencode/plugin/a.ts": {"normal", asks, auto},
		"factory/policy.yaml":   {"policy", auto, asks},
		"scripts/pg-test.sh":    {"runner", auto, asks},
		"internal/prompts/a.md": {"prompts", auto, asks},
		removal:                 {"removal", auto, asks},
	} {
		t.Run(file, func(t *testing.T) {
			r := newRig(t, human)
			r.fj.SetBranch(repoFull, stageBranch, r.base)
			r.head = r.fj.Commit(repoFull, "stage-card", "work", map[string]string{file: "x\n"})
			for into, want := range map[string]string{stageBranch: tc.card, "main": tc.main} {
				r.pr = r.fj.AddPull(repoFull, repoFull, "stage-card", into, r.fj.BotUser, "the card").Number
				r.card(func(k *kernel.Task) { k.Base = into })
				g, err := g1Policy(r)
				if err != nil {
					t.Fatal(err)
				}
				var kept []string
				switch {
				case into == stageBranch && want == asks:
					kept = []string{"it changes " + file + ": this file steers the sessions of the stage's later cards, so a human approves it before they start"}
				case into == "main" && file == removal:
					kept = []string{"migration " + removal + " is a removal: it takes data away, and the factory takes no backup before it"}
				}
				if g.Class != tc.class || g.Outcome != want || !slices.Equal(g.Kept, kept) || g.MigrationsMerge != (into == stageBranch && file == removal) {
					t.Errorf("into %s: class %s, outcome %s, kept %q, migrations merge %t; want %s, %s and %q", into, g.Class, g.Outcome, g.Kept, g.MigrationsMerge, tc.class, want, kept)
				}
			}
		})
	}
}

// A stage card's review that was not content held no merge into the stage's branch, so the stage's merge
// into main asks a human for it, unless a human decided the card's own merge.
func TestAStagesMergeAsksForWhatItsCardsReviewsLeftOpen(t *testing.T) {
	for name, tc := range map[string]struct{ review, approver, want string }{
		"content":    {`"verdict":"approve","strict_improvement":true,"summary":"Good."`, gateresults.AutoApprover, ""},
		"not strict": {`"verdict":"approve","strict_improvement":false,"summary":"It is slower."`, gateresults.AutoApprover, "its review did not find the change a strict improvement with no drawback: It is slower."},
		"a remark":   {`"verdict":"concerns","summary":"A name misleads."`, gateresults.AutoApprover, "its review has a remark: A name misleads."},
		"decided":    {`"verdict":"concerns","summary":"A name misleads."`, "ana", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := stageRig(t, nil)
			if err := r.objects.Put(t.Context(), "sessions/card-foundation/timeline.jsonl", []byte(`{"step":"model_review",`+tc.review+"}\n"+`{"step":"merged","approver":"`+tc.approver+`"}`+"\n")); err != nil {
				t.Fatal(err)
			}
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.want != "" {
				want = []string{"card #41, Lay the store out: " + tc.want}
			}
			ok, _, unmet := taskflow.AutoMerge(gateresults.GateResults{Policy: g, ChecksPassed: true, Reproduction: gateresults.ReproResult{NotReproduced: "found"}},
				gateresults.Review{Verdict: "approve", StrictImprovement: new(true)}, kernel.SourcePlan)
			if !slices.Equal(g.StageRemarks, want) || !slices.Equal(unmet, want) || ok != (len(want) == 0) {
				t.Errorf("remarks %q, unmet %q; want %q", g.StageRemarks, unmet, want)
			}
		})
	}
}

// A card of a stage may merge main itself: a workflow file as main holds it is main's change. The card's
// own change of one stays forbidden.
func TestAStageCardThatMergedMainChangedNoWorkflowFile(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want string
	}{"as main has it": {"main: 1\n", policy.ClassNormal}, "its own": {"mine: 1\n", "forbidden"}} {
		t.Run(name, func(t *testing.T) {
			r := stageMergeRig(t, nil)
			fork := r.fj.BotUser + "/repo"
			main := r.fj.Commit(repoFull, "main", "the workflow changes", map[string]string{".forgejo/workflows/ci.yml": "main: 1\n"})
			r.head = r.fj.CommitMerge(fork, "factory/t1", "main merged in", map[string]string{".forgejo/workflows/ci.yml": tc.file, "card.txt": "card\n"}, r.fj.Branch(repoFull, stageBranch), main)
			r.pr = r.fj.AddPull(repoFull, fork, "factory/t1", stageBranch, r.fj.BotUser, "the card").Number
			r.card(func(k *kernel.Task) {
				k.Source, k.Parent, k.PlanKey, k.Base = kernel.SourcePlan, g3Plan, "later", stageBranch
			})
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if g.Class != tc.want {
				t.Errorf("class %s for %q, want %s", g.Class, g.Paths, tc.want)
			}
		})
	}
}

// A card that merged main and set a file back to main's content takes off what an earlier card of the stage
// changed there, and so does one that drops a file which only the stage holds: both steer the later sessions.
// A file that main itself changed since is main's change.
func TestAStageCardThatSetsASessionFileBackAsksItsHuman(t *testing.T) {
	r := stageMergeRig(t, nil)
	r.fj.SetBranch(repoFull, stageBranch, r.fj.Commit(repoFull, "main", "before the stage", map[string]string{"check": "main\n", "opencode.json": "{}\n"}))
	stage := r.fj.Commit(repoFull, stageBranch, "an earlier card", map[string]string{"check": "stage\n", "AGENTS.md": "stage\n"})
	main := r.fj.Commit(repoFull, "main", "main moves on", map[string]string{"opencode.json": "{\"a\": 1}\n"})
	fork := r.fj.BotUser + "/repo"
	r.head = r.fj.CommitMerge(fork, "factory/t1", "main merged in, with main's files", map[string]string{"card.txt": "card\n"}, main, stage)
	r.pr = r.fj.AddPull(repoFull, fork, "factory/t1", stageBranch, r.fj.BotUser, "the card").Number
	r.card(func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.Base = kernel.SourcePlan, g3Plan, "later", stageBranch
	})
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	for file, asks := range map[string]bool{"check": true, "AGENTS.md": true, "opencode.json": false} {
		if got := slices.ContainsFunc(g.Kept, func(why string) bool { return strings.HasPrefix(why, "it changes "+file+": ") }); got != asks {
			t.Errorf("%s asks a human: %t, want %t; the reasons are %q", file, got, asks, g.Kept)
		}
	}
}

// A gate that searches the names of a claim reads them on the branch that the pull request merges into: main
// lacks what the earlier cards of a stage defined.
func TestTheClaimsOfAStagesCardAreReadOnItsStagesBranch(t *testing.T) {
	r := newRig(t, nil)
	stage := r.fj.Commit(repoFull, stageBranch, "an earlier card", map[string]string{"earlier.go": "package a\n"})
	head := r.fj.Commit(repoFull, "stage-card", "work", map[string]string{"work.go": "package a\n"})
	for into, want := range map[string]string{stageBranch: stage, "main": r.fj.Branch(repoFull, "main")} {
		pr := r.fj.AddPull(repoFull, repoFull, "stage-card", into, r.fj.BotUser, "the card").Number
		dir, refs, cleanup, err := factoryd.CheckoutRefs(t.Context(), r.f, kernel.Repo{Owner: "sf", Name: "repo"}, pr, head)
		if err != nil {
			t.Fatal(err)
		}
		got, err := forge.Git(t.Context(), dir, "", "rev-parse", "HEAD")
		cleanup()
		if err != nil || got != want || len(refs) != 2 {
			t.Errorf("a pull request into %s is read at %s with %d refs, %v; want %s and the head", into, got, len(refs), err, want)
		}
	}
}

// waivePromises settles each promise of the plan on the rig's card, so its merge waits for none.
func waivePromises(t *testing.T, r *rig) {
	t.Helper()
	var rows []gateresults.CriterionVerdict
	for _, c := range g3CriteriaPlan().Criteria {
		rows = append(rows, gateresults.CriterionVerdict{Criterion: c.ID, Verdict: "waived", Evidence: "not needed", Kind: c.Kind})
	}
	if err := r.pg.PutCriteriaVerdicts(t.Context(), r.task, factoryd.CriteriaSourceApprover, "sebastian", rows); err != nil {
		t.Fatal(err)
	}
}

// A plan may close between a card's gates and its merge. The merge reads the close last, so the card
// merges neither from a stage into main nor, in a plan without a stage's branch, on its own.
func TestACardWhosePlanClosedAfterItsGatesDoesNotMerge(t *testing.T) {
	for name, base := range map[string]string{"the stage's merge": stageBranch, "a card on main": "main"} {
		t.Run(name, func(t *testing.T) {
			r := stageMergeRig(t, map[string]string{"last.txt": "last\n"})
			exec(t, r.pg, `UPDATE tasks SET base = $1, integration = $1 <> 'main' WHERE id = 't1'`, base)
			waivePromises(t, r)
			main := r.fj.Branch(repoFull, "main")
			r.fj.Before("GET /api/v1/repos/{owner}/{repo}/commits/{ref}/status", func(int) {
				if _, _, _, err := r.runner.CloseHeldPlan(context.Background(), g3Plan, "sebastian", "moved on", true); err != nil && !errors.Is(err, factoryd.ErrPlanClosed) {
					t.Error(err)
				}
			})
			res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
			if err != nil || res.Merged || !strings.HasSuffix(res.Paused, ", the plan, which closed: the card stops") || r.fj.Branch(repoFull, "main") != main {
				t.Errorf("merge = %+v, %v; want it held for the plan's close and main as it was", res, err)
			}
			if len(g7closes(t, r)) != 1 {
				t.Error("the plan did not close during the merge")
			}
		})
	}
}

// A merge that Forgejo has under way when the plan closes came first. The console's Close waits for its
// answer. The stop does too: it leaves the card to its merge, and the plan's issue does not name it.
func TestACloseLeavesACardThatMergesAtThatMoment(t *testing.T) {
	for name, closes := range map[string]func(*rig) error{
		"on the console": func(r *rig) error {
			_, _, _, err := r.runner.CloseHeldPlan(context.Background(), g3Plan, "sebastian", "moved on", true)
			return err
		},
		"in Forgejo": func(r *rig) error {
			err := r.pg.EndClosed(context.Background(), g3Plan, []string{"done"}, "closed in Forgejo by ana")
			r.runner.CriteriaPass(context.Background())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := stageMergeRig(t, map[string]string{"last.txt": "last\n"})
			waivePromises(t, r)
			ended := make(chan error, 1)
			r.fj.Before("POST /api/v1/repos/{owner}/{repo}/pulls/{n}/merge", func(int) {
				go func() { ended <- closes(r) }()
				select {
				case err := <-ended:
					t.Errorf("the close did not wait for the merge: %v", err)
					ended <- err
				case <-time.After(500 * time.Millisecond):
				}
			})
			res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
			if cerr := <-ended; cerr != nil {
				t.Fatal(cerr)
			}
			r.runner.CriteriaPass(t.Context())
			if k := g7status(t, r, r.task); err != nil || !res.Merged || k.Status != "in-review" {
				t.Errorf("merge = %+v, %v, the card %s for %q; want it merged and left to its run", res, err, k.Status, k.ClosingReason)
			}
			for _, c := range r.fj.Issue(repoFull, g3PlanIssue(r)).Comments {
				if strings.Contains(c.Body, "do not merge") {
					t.Errorf("the plan's issue says %q of a card that merged", c.Body)
				}
			}
		})
	}
}

// A card of a closed plan gives up its turn, so the next plan's card on the branch merges. Once a card
// ended, its run, which may outlive it, takes its row out of the queue and adds none.
func TestACardOfAClosedPlanLeavesItsQueue(t *testing.T) {
	for name, ask := range map[string]func(*testing.T, *rig){
		"at its merge": func(t *testing.T, r *rig) {
			if res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil)); err != nil || res.Paused == "" {
				t.Fatalf("merge = %+v, %v; want it held", res, err)
			}
		},
		"at its turn": func(t *testing.T, r *rig) {
			if ahead := enter(t, r, r.task); ahead != 1 {
				t.Errorf("%d ahead of the card of the closed plan, want it to wait", ahead)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := stageMergeRig(t, nil)
			woken := &g2Signals{}
			r.cfg.Workflows = woken
			r.build()
			g3Task(r, kernel.Task{ID: "t-next", Status: "done", Source: kernel.SourceChat})
			g3Task(r, kernel.Task{ID: "next", Status: "in-review", Source: kernel.SourcePlan, Parent: "t-next", PlanKey: "one"})
			if first, second := enter(t, r, r.task), enter(t, r, "next"); first != 0 || second != 1 {
				t.Fatalf("%d and %d ahead, want 0 and 1", first, second)
			}
			if err := r.pg.EndClosed(t.Context(), g3Plan, []string{"done"}, "closed in Forgejo by ana"); err != nil {
				t.Fatal(err)
			}
			ask(t, r)
			if !slices.Equal(woken.sent, []string{"next " + stepnames.SignalQueueTurn + "  0"}) {
				t.Errorf("the signals are %q, want the other plan's card woken for its turn", woken.sent)
			}
			if ahead := enter(t, r, "next"); ahead != 0 {
				t.Errorf("%d ahead of the other plan's card, want its turn", ahead)
			}
			// under an open plan, the card's own end must take its row away
			exec(t, r.pg, `UPDATE tasks SET parent_task = 't-next' WHERE id = $1`, r.task)
			if ahead := enter(t, r, r.task); ahead != 1 {
				t.Fatalf("%d ahead of the card once its plan is open, want 1", ahead)
			}
			if err := r.pg.EndClosed(t.Context(), r.task, []string{"in-review"}, "stopped"); err != nil {
				t.Fatal(err)
			}
			for range 2 { // the first finds the row, the second must not add one
				if ahead := enter(t, r, r.task); ahead != 1 {
					t.Errorf("%d ahead of the stopped card, want it to wait", ahead)
				}
			}
			// one wake for the held card's leave, one for the row of the ended card
			if len(woken.sent) != 2 {
				t.Errorf("the signals are %q, want two", woken.sent)
			}
			places, err := r.pg.MergeQueuePlaces(t.Context())
			if _, left := places[r.task]; err != nil || left || len(places) != 1 {
				t.Errorf("the queue holds %v, %v; want the other plan's card alone", places, err)
			}
		})
	}
}

// A plan whose close is under way counts as closed; one that is about to fail does not.
func TestAPlanThatEndsClosedHoldsItsCardsMerge(t *testing.T) {
	for final, held := range map[string]bool{"closed": true, "failed": false} {
		r := stageMergeRig(t, map[string]string{"last.txt": "last\n"})
		waivePromises(t, r)
		if err := r.pg.CloseTask(t.Context(), g3Plan, []string{"done"}, final, "its end"); err != nil {
			t.Fatal(err)
		}
		res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
		if err != nil || res.Merged == held {
			t.Errorf("while the plan ends %s: merge = %+v, %v; want held %t", final, res, err, held)
		}
	}
}

// A card that a plan's card delegated merges on its own, so it stops when that plan is closed. It goes on
// after a plan that finished, whose card stays done.
func TestADelegatedCardStopsWithTheClosedPlan(t *testing.T) {
	for name, stops := range map[string]bool{"closed": true, "finished": false} {
		t.Run(name, func(t *testing.T) {
			r := stageMergeRig(t, map[string]string{"last.txt": "last\n"})
			g3Card(r, "t-one", "one", "done")
			issue := r.fj.AddIssue(repoFull, r.fj.BotUser, "the delegated card", "").Number
			r.card(func(k *kernel.Task) { k.Source, k.Parent, k.IssueNumber = kernel.SourceDelegate, "t-one", issue })
			var err error
			if stops {
				err = r.pg.EndClosed(t.Context(), g3Plan, []string{"done"}, "closed in Forgejo by ana")
			} else {
				g3Event(r, g3Plan, kernel.EventPlanClosed, time.Now(), nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			r.runner.CriteriaPass(t.Context())
			if got := r.fj.Issue(repoFull, issue).State; (got == "closed") != stops {
				t.Errorf("the delegated card's issue is %s, want it closed: %t", got, stops)
			}
			res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
			if err != nil || res.Merged == stops {
				t.Errorf("merge = %+v, %v; want it held: %t", res, err, stops)
			}
		})
	}
}
