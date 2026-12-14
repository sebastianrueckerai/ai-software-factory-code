package ladder_test

import (
	"context"
	"errors"
	"strings"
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
			w.task("t-a", "failed", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook; c.IssueNumber = issue.Number })
			w.task("t-b", "waiting-deps", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook })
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
			res, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-b", CaseID: out.CaseID, By: factoryd.ChatUser, Via: factoryd.ViaChat, Rung: 2,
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

// The board kinds' human cards answer through Act: the human's pick at rung
// 3 resolves the case, rung 2's at assisted proposes, and a choice the
// question does not offer is refused.
func TestTheBoardKindsChoicesRunThroughAct(t *testing.T) {
	w := newWorld(t)
	w.repo()
	atLevel(w, policy.AutonomyAssisted)
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the roll is held", "work")
	w.task("t-h", "waiting-human", func(c *kernel.Task) { c.Kind = "human"; c.Source = factoryd.SourceRoll; c.IssueNumber = issue.Number })
	c := w.humanCase("t-h", factoryd.CaseRollHeld, "the roll waits on a human")
	got, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-h", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaChat, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.AnswerClose, Note: "Done"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Case.Status != factoryd.CaseResolved || got.Proposed {
		t.Fatalf("the human's close = %+v, want the case resolved", got)
	}
	// a choice the question does not offer is refused
	c2 := w.humanCase("t-h", factoryd.CaseRollHeld, "another roll waits")
	_, err = w.r.Act(ctx, factoryd.ActInput{TaskID: "t-h", CaseID: c2.ID, By: "sebastian", Via: factoryd.ViaChat, Rung: 3,
		Res: factoryd.Resolution{Action: "deploy_anyway", Note: "no"}})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) {
		t.Fatalf("a choice the question does not offer = %v, want the refusal", err)
	}
}

// A proposal on a case whose face already holds one is refused, naming the
// standing proposal and the case; nothing more is posted.
func TestASecondProposalOnTheSameCaseIsRefused(t *testing.T) {
	w := newWorld(t)
	w.repo()
	atLevel(w, policy.AutonomyAssisted)
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the dependency stopped", "work")
	w.task("t-a", "failed", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook; c.IssueNumber = issue.Number })
	w.task("t-b", "waiting-deps", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook })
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
	act := func() error {
		_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-b", CaseID: out.CaseID, By: factoryd.ChatUser, Via: factoryd.ViaChat, Rung: 2,
			Res: factoryd.Resolution{Action: factoryd.ActRetry, Args: map[string]any{"task_id": again}, Note: "again"}})
		return err
	}
	if err := act(); err != nil {
		t.Fatal(err)
	}
	err := act()
	if err == nil || !strings.Contains(err.Error(), "already carries your proposal") {
		t.Fatalf("a second proposal = %v, want the standing proposal named", err)
	}
	if comments := len(w.fj.Issue(demoRepo, w.fj.Repo(demoRepo).Issues[len(w.fj.Repo(demoRepo).Issues)-1].Number).Comments); comments != 0 {
		t.Fatalf("%d comments after the refusal, want none posted", comments)
	}
}

// A rung 2 proposal's note names none of the factory's machinery: at manual
// autonomy the note with such a name is refused with the name, and no step
// ends and no face is asked.
func TestTheProposalsNoteNamesNoMachinery(t *testing.T) {
	w := newWorld(t)
	w.repo()
	atLevel(w, policy.AutonomyManual)
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the dependency stopped", "work")
	w.task("t-a", "failed", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook; c.IssueNumber = issue.Number })
	w.task("t-b", "waiting-deps", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook })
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
	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-b", CaseID: out.CaseID, By: "sebastian", Via: factoryd.ViaChat, Rung: 2,
		Res: factoryd.Resolution{Action: factoryd.ActRetry, Args: map[string]any{"task_id": again},
			Note: "The dependency failed on a cap, as factory-chat found."}})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.Contains(string(refused), "factory-chat") {
		t.Fatalf("a proposal naming the machinery = %v, want the refusal naming it", err)
	}
	if got := w.caseByID(out.CaseID); got.Status != factoryd.CaseAtHuman {
		t.Fatalf("the case is %s, want it still at the human with no step ended", got.Status)
	}
}

// A proposal's work runs once Act accepts the answer, and its comment is
// the answer's; a choice not offered runs nothing.
func TestAnAnswersWorkRunsOnlyOnceActAccepts(t *testing.T) {
	w := newWorld(t)
	w.repo()
	atLevel(w, policy.AutonomyAssisted)
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the roll is held", "work")
	w.task("t-h", "waiting-human", func(c *kernel.Task) { c.Kind = "human"; c.Source = factoryd.SourceRoll; c.IssueNumber = issue.Number })
	c := w.humanCase("t-h", factoryd.CaseRollHeld, "the roll waits on a human")
	ran := 0
	got, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-h", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaChat, Rung: 3,
		Res:  factoryd.Resolution{Action: factoryd.AnswerKeepWaiting, Note: "Keep waiting"},
		Work: func(context.Context) (int64, error) { ran++; return 99, nil }})
	if err != nil || ran != 1 || got.Comment != 99 {
		t.Fatalf("the answer's work ran %d times (err %v, comment %d), want once with the comment 99", ran, err, got.Comment)
	}
	_, err = w.r.Act(ctx, factoryd.ActInput{TaskID: "t-h", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaChat, Rung: 3,
		Res:  factoryd.Resolution{Action: "deploy_anyway"},
		Work: func(context.Context) (int64, error) { ran++; return 100, nil }})
	if err == nil || ran != 1 {
		t.Fatalf("a refused answer's work ran %d times (err %v), want it never run", ran, err)
	}
}
