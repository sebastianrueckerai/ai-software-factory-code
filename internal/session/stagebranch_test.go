package session_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

const stage = "stage-t-plan-r1"

// stageWorld is a world with plan t-plan, whose stage files on the branch stage.
func stageWorld(t *testing.T) *world {
	t.Helper()
	w := newWorldStore(t, worldOpts{fakeGit: true})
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
	if got, env, _ := w.start("first"); got != made || w.fj.Branch(repo, stage) != made || env["MERGES_INTO"] != stage {
		t.Fatalf("the first card starts at %s and merges into %q, the branch is at %s; want main's %s and %s", got, env["MERGES_INTO"], w.fj.Branch(repo, stage), made, stage)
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
	if got != work || w.fj.Branch(fork, "factory/last") != work || k.SHA != base || env["MERGES_INTO"] != "" {
		t.Fatalf("the card starts at %s, its branch is at %s, its base is %s and it merges into %q; want %s, %s, %s and main",
			got, w.fj.Branch(fork, "factory/last"), k.SHA, env["MERGES_INTO"], work, work, base)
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
