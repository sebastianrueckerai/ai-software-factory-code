package session_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

const stage = "stage-t-plan-r1"

// stageWorld is a world with plan t-plan, whose stage files on the branch stage.
func stageWorld(t *testing.T) *world {
	t.Helper()
	return stageWorldOf(t, worldOpts{fakeGit: true})
}

func stageWorldOf(t *testing.T, o worldOpts) *world {
	t.Helper()
	w := newWorldStore(t, o)
	w.fj.AddUser(gateresults.MergeUser, "")
	w.fj.AddToken("merge-tok", gateresults.MergeUser)
	for _, user := range []string{w.fj.BotUser, gateresults.MergeUser} {
		w.fj.Grant(repo, user, "write")
	}
	w.task(kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: repo, Source: kernel.SourceChat, BudgetEUR: 5, Objective: "the plan"})
	if got, err := w.pg.OpenStageBranch(t.Context(), repo, "t-plan", stage); err != nil || got != stage {
		t.Fatalf("OpenStageBranch = %q, %v", got, err)
	}
	return w
}

// stageCard files card id of the stage, which depends on the cards deps.
func (w *world) stageCard(id string, integration bool, deps ...string) {
	w.t.Helper()
	w.task(kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Status: "queued", Repository: repo, Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: id,
		RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 5, Objective: "card " + id, Base: stage, Integration: integration})
	if err := w.pg.AddTaskDeps(context.Background(), id, deps); err != nil {
		w.t.Fatal(err)
	}
	if err := w.pg.MarkStarted(context.Background(), id); err != nil {
		w.t.Fatal(err)
	}
}

// start is the commit that a session of card id begins at, and the session's result.
func (w *world) start(id string) (string, map[string]string, activityio.SessionResult) {
	w.t.Helper()
	w.pods = nil // the pods of the cards before
	res, err := w.run(activityio.SessionInput{TaskID: id, Attempt: 1, Model: "factory/small"}, resultLine(true, "nothing to change"))
	if err != nil {
		w.t.Fatal(err)
	}
	env := w.podEnvs[len(w.podEnvs)-1]
	return env["REPO_SHA"], env, res
}

// The first card of a stage starts at a main it makes the stage's branch from. The next one starts at the
// branch as the first card's merge left it, whatever main did since.
func TestTheFirstCardOfAStageMakesTheStagesBranch(t *testing.T) {
	w := stageWorld(t)
	made := w.fj.Commit(repo, "main", "before the stage", map[string]string{"a.txt": "a\n"})
	w.stageCard("first", false)
	if got, env, _ := w.start("first"); got != made || w.fj.Branch(repo, stage) != made || env["MERGES_INTO"] != stage || env["MERGES_ALSO"] != "main" {
		t.Fatalf("the first card starts at %s, merges into %q and may merge %q, the branch is at %s; want main's %s, %s and main", got, env["MERGES_INTO"], env["MERGES_ALSO"], w.fj.Branch(repo, stage), made, stage)
	}
	merged := w.fj.Commit(repo, stage, "the first card's merge", map[string]string{"b.txt": "b\n"})
	w.fj.Commit(repo, "main", "another plan", map[string]string{"c.txt": "c\n"})
	w.stageCard("second", false)
	if got, _, _ := w.start("second"); got != merged {
		t.Fatalf("the second card starts at %s, want the branch's %s", got, merged)
	}
}

// A card of a stage that depends on work which reached main after the branch
// was made starts on a branch that holds that work.
func TestAStagesBranchTakesTheWorkACardWaitedForFromMain(t *testing.T) {
	for name, c := range map[string]struct {
		main, branch map[string]string
		note         string
	}{
		"clean":    {map[string]string{"outside.txt": "outside\n"}, map[string]string{"b.txt": "b\n"}, ""},
		"conflict": {map[string]string{"b.txt": "main\n"}, map[string]string{"b.txt": "stage\n"}, "The factory could not merge main into " + stage + ", since the two conflict in b.txt."},
	} {
		t.Run(name, func(t *testing.T) {
			w := stageWorld(t)
			w.stageCard("first", false)
			w.start("first")
			before := w.fj.Commit(repo, stage, "the first card's merge", c.branch)
			outside := w.fj.Commit(repo, "main", "the outside card's merge", c.main)
			w.task(kernel.Task{ID: "outside", Kind: "agent", Track: policy.TrackDirect, Status: "queued", Repository: repo, Source: "api", BudgetEUR: 5, Objective: "outside"})
			if err := w.pg.SetTaskMergeCommit(t.Context(), "outside", outside); err != nil {
				t.Fatal(err)
			}
			if err := w.pg.TransitionTask(t.Context(), "outside", []string{"queued"}, "done"); err != nil {
				t.Fatal(err)
			}
			w.stageCard("second", false, "outside")
			got, env, _ := w.start("second")
			if c.note != "" {
				if got != before || !strings.Contains(env["FINDINGS"], c.note) {
					t.Fatalf("the card starts at %s with the findings %s; want the branch's %s and the note %q", got, env["FINDINGS"], before, c.note)
				}
				return
			}
			parents := strings.Join(w.fj.Parents(repo, got), " ")
			if parents != before+" "+outside || w.fj.Branch(repo, stage) != got || env["FINDINGS"] != "null" {
				t.Fatalf("the card starts at %s with parents %q and the findings %s; want the branch's merge of %s and %s", got, parents, env["FINDINGS"], before, outside)
			}
		})
	}
}

// The integration card starts with the stage's work on its own branch, on the
// commit of main that work was built on, and a session that changes nothing hands the work in.
func TestTheIntegrationCardBringsTheStagesWork(t *testing.T) {
	w := stageWorld(t)
	base := w.fj.Branch(repo, "main")
	w.stageCard("first", false)
	w.start("first")
	work := w.fj.Commit(repo, stage, "the first card's merge", map[string]string{"b.txt": "b\n"})
	w.stageCard("last", true)
	got, env, res := w.start("last")
	k, _, err := w.pg.Task(t.Context(), "last")
	if err != nil {
		t.Fatal(err)
	}
	if got != work || w.fj.Branch(fork, "factory/last") != work || k.SHA != base || env["MERGES_INTO"] != "" || env["MERGES_ALSO"] != stage {
		t.Fatalf("the card starts at %s, its branch is at %s, its base is %s, it merges into %q and may merge %q; want %s, %s, %s, main and the stage's branch",
			got, w.fj.Branch(fork, "factory/last"), k.SHA, env["MERGES_INTO"], env["MERGES_ALSO"], work, work, base)
	}
	if res.Outcome != activityio.OutcomePushed || res.Commit != work {
		t.Fatalf("a session that changed nothing = %s at %q, want the stage's work %s handed in", res.Outcome, res.Commit, work)
	}
}

// A branch whose stage ended goes from the repository within a minute.
func TestAnEndedStagesBranchIsDeleted(t *testing.T) {
	w := stageWorld(t)
	w.stageCard("first", false)
	w.start("first")
	w.runner.StageBranchPass(t.Context())
	if w.fj.Branch(repo, stage) == "" {
		t.Fatal("the pass deleted the branch of a stage that runs")
	}
	if err := w.pg.EndStageBranch(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	w.runner.StageBranchPass(t.Context())
	left, err := w.pg.EndedStageBranches(t.Context())
	if err != nil || w.fj.Branch(repo, stage) != "" || len(left) != 0 {
		t.Fatalf("the branch is at %q and %v are left, %v; want it gone", w.fj.Branch(repo, stage), left, err)
	}
}

// A card that already has work of its own starts from it, and its start still makes the stage's branch,
// which its pull request merges into.
func TestACardWithABranchOfItsOwnMakesTheStagesBranch(t *testing.T) {
	w := stageWorld(t)
	main := w.fj.Branch(repo, "main")
	w.stageCard("kept", false)
	own := w.fj.Commit(fork, "factory/kept", "the work the plan kept", map[string]string{"kept.txt": "kept\n"})
	if got, _, _ := w.start("kept"); got != own || w.fj.Branch(repo, stage) != main {
		t.Fatalf("the card starts at %s and the stage's branch is at %q, want its own %s and main's %s", got, w.fj.Branch(repo, stage), own, main)
	}
}

// The stage began again without a card's work, so its branch lacks that work. A card whose own branch was
// built on it starts from the new branch and hears why. A card built on work the branch still holds keeps its own.
func TestACardBuiltOnWorkThatCameOffTheStageStartsAnew(t *testing.T) {
	for name, holds := range map[string]bool{"off the branch": false, "still on the branch": true} {
		t.Run(name, func(t *testing.T) {
			w := stageWorld(t)
			w.stageCard("dropped", false)
			w.start("dropped")
			dropped := w.fj.Commit(repo, stage, "the dropped card's merge", map[string]string{"dropped.txt": "dropped\n"})
			if err := w.pg.SetTaskMergeCommit(t.Context(), "dropped", dropped); err != nil {
				t.Fatal(err)
			}
			if err := w.pg.TransitionTask(t.Context(), "dropped", []string{"queued", "running"}, "merged"); err != nil {
				t.Fatal(err)
			}
			if _, err := w.pg.MarkReverted(t.Context(), "dropped", time.Now()); err != nil {
				t.Fatal(err)
			}
			own := w.fj.CommitMerge(fork, "factory/second", "the second card's work", map[string]string{"second.txt": "second\n"}, dropped)
			w.stageCard("second", false, "dropped")
			anew := w.fj.Branch(repo, "main")
			if !holds {
				w.fj.SetBranch(repo, stage, anew)
			}
			got, env, _ := w.start("second")
			if holds {
				if got != own || env["FINDINGS"] != "null" {
					t.Fatalf("the card starts at %s with the findings %s, want its own %s and none", got, env["FINDINGS"], own)
				}
				return
			}
			if got != anew || !strings.Contains(env["FINDINGS"], "holds work that came off its stage. So this card starts from "+stage) {
				t.Fatalf("the card starts at %s with the findings %s, want the new branch's %s and the reason", got, env["FINDINGS"], anew)
			}
		})
	}
}

// A start of the integration card stopped once the stage's work was on its branch and before its base was
// stored. The next start stores it, which the card's diff is measured from.
func TestTheIntegrationCardsSecondStartStoresItsBase(t *testing.T) {
	w := stageWorld(t)
	base := w.fj.Branch(repo, "main")
	w.stageCard("first", false)
	w.start("first")
	work := w.fj.Commit(repo, stage, "the first card's merge", map[string]string{"b.txt": "b\n"})
	w.stageCard("last", true)
	w.fj.CommitMerge(fork, "factory/last", "the stage's work", nil, work)
	own := w.fj.Branch(fork, "factory/last")
	got, _, _ := w.start("last")
	k, _, err := w.pg.Task(t.Context(), "last")
	if err != nil || got != own || k.SHA != base {
		t.Fatalf("the card starts at %s with the base %q, %v; want its own %s and main's %s", got, k.SHA, err, own, base)
	}
}

// In a project the factory registered, factory-merge alone may push to a stage's branch or merge into it.
// The rule goes with the branch, which Forgejo would not delete under it.
func TestAStagesBranchIsProtectedInARegisteredProject(t *testing.T) {
	w := stageWorldOf(t, worldOpts{fakeGit: true, registered: true})
	w.fj.AddUser("factory-projects", "")
	w.fj.AddToken("projects-tok", "factory-projects")
	w.fj.Grant(repo, "factory-projects", "admin")
	w.stageCard("first", false)
	w.start("first")
	rule := w.fj.Repo(repo).Protections[stage]
	for _, field := range []string{"push_whitelist_usernames", "merge_whitelist_usernames"} {
		if who, _ := rule[field].([]any); len(who) != 1 || who[0] != gateresults.MergeUser {
			t.Errorf("%s = %v, want %s alone", field, rule[field], gateresults.MergeUser)
		}
	}
	if rule["enable_push_whitelist"] != true || rule["enable_merge_whitelist"] != true || rule["apply_to_admins"] != true {
		t.Errorf("the rule is %v, want both lists on and no way past them for an administrator", rule)
	}
	if err := w.pg.EndStageBranch(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	w.runner.StageBranchPass(t.Context())
	if left := w.fj.Repo(repo).Protections; w.fj.Branch(repo, stage) != "" || left[stage] != nil {
		t.Errorf("the branch is at %q and its rule is %v, want both gone", w.fj.Branch(repo, stage), left[stage])
	}
}

// A stage's card that merged main itself brings main's workflow files, which are no change of its own. A
// workflow file as neither main nor the stage's branch holds it still gets no pull request.
func TestAStagesCardThatMergedMainGetsItsPullRequest(t *testing.T) {
	const pr = ".forgejo/workflows/pr.yml"
	for name, tc := range map[string]struct {
		workflow string
		refused  bool
	}{"main's workflow": {"v2\n", false}, "its own workflow": {"v3\n", true}} {
		t.Run(name, func(t *testing.T) {
			w := stageWorld(t)
			w.stageCard("first", false)
			start, _, _ := w.start("first")
			main := w.fj.Commit(repo, "main", "main moves on", map[string]string{pr: "v2\n"})
			head := w.fj.CommitMerge(fork, "factory/first", "the card's work", map[string]string{pr: tc.workflow, "a.txt": "a\n"}, start, main)
			opened, err := w.runner.OpenPullRequest(t.Context(), "first", head)
			if tc.refused != (err != nil) || !tc.refused && opened.Number == 0 {
				t.Fatalf("OpenPullRequest = %+v, %v; want refused %v", opened, err, tc.refused)
			}
		})
	}
}
