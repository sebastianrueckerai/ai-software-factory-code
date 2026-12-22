package planning_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// stagesAsked is stagesWorld whose revision 1 asked its confirmation: the
// plan task waits on the writer's answer and the approval stands.
func stagesAsked(t *testing.T) *world {
	t.Helper()
	w := stagesWorld(t)
	var ref plans.PlanRef
	if err := w.activity(plans.ActivityRequestPlan, &ref, "t-plan", 1, w.version.ID); err != nil {
		t.Fatal(err)
	}
	if ref.Answered || ref.Comment == 0 {
		t.Fatalf("the ask: %+v", ref)
	}
	if p := w.task("t-plan"); p.Status != "waiting-human" {
		t.Fatalf("the plan task %s, want waiting-human", p.Status)
	}
	return w
}

const stagesNight = "okay — confirmed. Revision 15 is fine."

// The night's answer, words and all, files when it carries the decision.
// The words land as the answer, the field decides, the plan's revision is
// the confirmed one, and the approval resolves as confirmed. The same
// words with no decision are refused and nothing is stored.
func TestAConfirmationFilesThroughItsDecision(t *testing.T) {
	w := stagesAsked(t)
	ctx := context.Background()
	if err := factoryd.AnswerPlan(ctx, w.pg, w.wf, "t-plan", 1, 1, "", stagesNight, "sebastian"); !errors.Is(err, factoryd.ErrDecisionRequired) {
		t.Fatalf("words without a decision: %v", err)
	}
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Answer != "" || qs[0].Decision != "" {
		t.Fatalf("the refusal stored a half answer: %+v", qs[0])
	}
	if err := factoryd.AnswerPlan(ctx, w.pg, w.wf, "t-plan", 1, 1, plans.DecisionConfirm, stagesNight, "sebastian"); err != nil {
		t.Fatal(err)
	}
	qs, _ = w.pg.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Decision != plans.DecisionConfirm || qs[0].Answer != stagesNight || qs[0].AnsweredBy != "sebastian" {
		t.Fatalf("the answered confirmation: %+v", qs[0])
	}
	if rev, ok, _ := w.pg.PlanConfirmed(ctx, "t-plan"); !ok || rev != 1 {
		t.Fatalf("the answered confirmation's revision %d %v", rev, ok)
	}
	if n, _ := w.pg.OpenPlanQuestions(ctx, "t-plan", 1); n != 0 {
		t.Fatalf("%d questions still open after the confirm", n)
	}
	a, ok, _ := w.pg.NewestApproval(ctx, "t-plan", kernel.ApprovalPlan)
	if !ok || a.Status != kernel.RequestSuperseded || !strings.Contains(a.DecisionNote, "revision 1 is confirmed") {
		t.Fatalf("the approval after the confirm: %+v %v", a, ok)
	}
}
