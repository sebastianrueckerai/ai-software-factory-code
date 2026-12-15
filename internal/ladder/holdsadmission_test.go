package ladder_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// bound is the world's workflows bound: the admission the pull runs.
func bound(w *world) factoryd.BoundedWorkflows {
	return factoryd.BoundedWorkflows{Workflows: w.wf, Store: w.pg, Policy: func() policy.Tree { return w.tree }}
}

// Rung answers on a held case are refused naming the hold, and the table
// offers the held card's case no start.
func TestRungAnswersOnAHeldCaseAreRefusedNamingTheHold(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the review stopped the card", "work")
	w.task("t-hold2", "running", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	if ok, err := w.pg.SetCardHold(ctx, "t-hold2", kernel.CardHold{Reason: "out of the way until the split lands", By: "sebastian"}); err != nil || !ok {
		t.Fatalf("SetCardHold = %v, %v", ok, err)
	}
	out := w.trip(factoryd.TripInput{TaskID: "t-hold2", Reason: "the review stopped the card", Kind: factoryd.CaseGateStop})
	if out.Rung != 2 {
		t.Fatalf("the trip = %+v, want the case at rung 2", out)
	}
	// rung 2's answer on the held case: the hold refuses the start
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: out.CaseID, Rung: 2,
		Actor: kernel.ChatUser, Outcome: factoryd.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-hold2", CaseID: out.CaseID, By: kernel.ChatUser, Via: kernel.ViaFactoryd, Rung: 2,
		Res: factoryd.Resolution{Action: factoryd.ActResume}})
	if err == nil || !strings.Contains(err.Error(), "hold") {
		t.Fatalf("a resume on a held card's case = %v, want the hold named", err)
	}
}
