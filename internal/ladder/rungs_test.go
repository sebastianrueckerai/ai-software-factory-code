package ladder_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A dependency stop retries its failed card once: rung 0 files the
// replacement, the failed card's issue closes and the case resolves before
// the human is asked. The replacement's own failure hands the case up: no
// second retry.
func TestADependencyStopRetriesOnceThenHandsUp(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	ctx := w.t.Context()
	failed := w.fj.AddIssue(demoRepo, "sebastian", "the dependency stopped", "the card's work")
	w.task("t-a", "failed", func(c *kernel.Task) { c.Source = kernel.SourceWebhook; c.IssueNumber = failed.Number })
	w.task("t-b", "waiting-deps", func(c *kernel.Task) { c.Source = kernel.SourceWebhook })
	if err := w.pg.AddTaskDeps(ctx, "t-b", []string{"t-a"}); err != nil {
		t.Fatal(err)
	}
	in := factoryd.DepFailedReason(factoryd.Dependency{TaskID: "t-a", Issue: failed.Number, Status: "failed"}).Input()
	in.TaskID = "t-b"
	out := w.trip(in)
	if out.Resolution == nil || out.Resolution.Action != factoryd.ActRetry {
		t.Fatalf("the trip = %+v, want rung 0's retry", out)
	}
	again := factoryd.RetryID("t-a")
	card, _, err := w.pg.Task(ctx, again)
	if err != nil || card.Status != "queued" {
		t.Fatalf("the replacement is %s (%v), want it queued", card.Status, err)
	}
	if w.fj.Issue(demoRepo, failed.Number).State != "closed" {
		t.Fatalf("the failed card's issue stands, want it closed")
	}
	filed := w.fj.Issue(demoRepo, card.IssueNumber)
	if filed.State != "open" {
		t.Fatalf("the replacement's issue is %q, want it open", filed.State)
	}
	open, err := w.pg.OpenDependencies(ctx, "t-b")
	if err != nil || len(open) != 1 || open[0].TaskID != again {
		t.Fatalf("the open deps are %+v (%v), want the replacement %s", open, err, again)
	}
	if got := w.caseByID(out.CaseID); got.Status != factoryd.CaseResolved || got.Resolution.By != kernel.FactoryDecider ||
		got.Resolution.Rung != 0 {
		t.Fatalf("the case is %+v, want it resolved on rung 0 by the factory", got)
	}

	// the replacement fails too: the stop hands up, no second retry
	w.exec(`UPDATE tasks SET status = 'failed', finished_at = clock_timestamp() WHERE id = $1`, again)
	in = factoryd.DepFailedReason(factoryd.Dependency{TaskID: again, Issue: card.IssueNumber, Status: "failed"}).Input()
	in.TaskID = "t-b"
	out = w.trip(in)
	if out.Rung != 2 || out.Resolution != nil {
		t.Fatalf("the second trip = %+v, want the case handed to rung 2", out)
	}
	out = w.rung2Up("t-b", out)
	if r2, ok, _ := w.pg.Task(ctx, factoryd.RetryID(again)); ok {
		t.Fatalf("a second replacement %+v stands, want none", r2)
	}
	if got := w.caseByID(out.CaseID); got.Kind != factoryd.CaseDependencyFailed || got.StateKey != again {
		t.Fatalf("the second case is %s on %q, want the failed dependency on %q", got.Kind, got.StateKey, again)
	}
	step := w.stepsOfRung(out.CaseID, 0)
	if step.Outcome != factoryd.StepHandedUp || !strings.Contains(step.Found, "no resolver fits") {
		t.Fatalf("rung 0's step is %q on %q, want no resolver fits", step.Outcome, step.Found)
	}
}

var (
	_ = policy.AutonomyManual
	_ = objects.ObjectStore(nil)
)
