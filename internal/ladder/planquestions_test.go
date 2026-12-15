package ladder_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// atLevel puts the project at the autonomy state: the level is read when
// Act answers.
func atLevel(w *world, level string) {
	w.t.Helper()
	w.reTree(func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		switch level {
		case policy.AutonomyFullAuto:
			p.Autonomy, p.MergeRule = policy.AutonomyAutonomous, policy.MergeAuto
		default:
			p.Autonomy = level
			p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		}
		tree.Projects[demoProject] = p
	})
}

// A rung 2 retry proposes at assisted and manual autonomy, naming the
// replacement and asking the human with it preselected; above, the same
// answer files the replacement and resolves the case.
func TestARetryProposesAtAssistedAndRunsAbove(t *testing.T) {
	for _, level := range []string{policy.AutonomyAssisted, policy.AutonomyManual, policy.AutonomyAutonomous, policy.AutonomyFullAuto} {
		t.Run(level, func(t *testing.T) {
			w := newWorldFor(t, func(tree *policy.Tree) {
				p := tree.Projects[demoProject]
				p.Autonomy = policy.AutonomyManual
				p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
				tree.Projects[demoProject] = p
			})
			w.repo()
			atLevel(w, level)
			ctx := w.t.Context()
			issue := w.fj.AddIssue(demoRepo, "sebastian", "the dependency stopped", "work")
			w.task("t-a", "failed", func(c *kernel.Task) { c.Source = kernel.SourceWebhook; c.IssueNumber = issue.Number })
			w.task("t-b", "waiting-deps", func(c *kernel.Task) { c.Source = kernel.SourceWebhook })
			if err := w.pg.AddTaskDeps(ctx, "t-b", []string{"t-a"}); err != nil {
				t.Fatal(err)
			}
			in := factoryd.DepFailedReason(factoryd.Dependency{TaskID: "t-a", Issue: issue.Number, Status: "failed"}).Input()
			in.TaskID = "t-b"
			w.trip(in)
			again := factoryd.RetryID("t-a")
			w.exec(`UPDATE tasks SET status = 'failed', finished_at = clock_timestamp() WHERE id = $1`, again)
			in = factoryd.DepFailedReason(factoryd.Dependency{TaskID: again, Issue: w.fj.Repo(demoRepo).Issues[len(w.fj.Repo(demoRepo).Issues)-1].Number, Status: "failed"}).Input()
			in.TaskID = "t-b"
			out := w.trip(in)
			out = w.rung2Up("t-b", out)
			// rung 2 answers the retry: the level decides filing against proposing
			res, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-b", CaseID: out.CaseID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2,
				Res: factoryd.Resolution{Action: factoryd.ActRetry, Args: map[string]any{"task_id": again}, Note: "the dependency failed on a cap"}})
			if err != nil {
				t.Fatal(err)
			}
			if level == policy.AutonomyAssisted || level == policy.AutonomyManual {
				if !res.Proposed || res.Case.Status != factoryd.CaseAtHuman {
					t.Fatalf("the retry at %s = %+v, want it proposed with the case at the human", level, res)
				}
				face := w.faceOf(w.caseByID(out.CaseID))
				if pre, _ := face["preselected"].(map[string]any); pre == nil || pre["action"] != factoryd.ActRetry {
					t.Fatalf("the face %+v, want the retry preselected", face)
				}
				return
			}
			if res.Proposed || res.Case.Status != factoryd.CaseResolved {
				t.Fatalf("the retry at %s = %+v, want the replacement filed and the case resolved", level, res)
			}
			if _, _, err := w.pg.Task(ctx, factoryd.RetryID(again)); err != nil {
				t.Fatalf("the second replacement stands nowhere: %v", err)
			}
		})
	}
}
