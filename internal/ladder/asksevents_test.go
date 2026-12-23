package ladder_test

import (
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const askedCap = "Card 1410 asks: grant one more session?"

// ask records a card's question row as Escalate writes it.
func (w *world) ask(taskID string, detail map[string]any) {
	w.t.Helper()
	w.record(taskID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
}

func (w *world) record(taskID, kind, actor, via string, detail map[string]any) {
	w.t.Helper()
	if _, err := w.pg.Record(w.t.Context(), kernel.Event{Repository: demoRepo, TaskID: taskID, IssueNumber: w.issueOf(taskID),
		Kind: kind, Actor: actor, Via: via, Detail: detail}); err != nil {
		w.t.Fatalf("Record %s: %v", kind, err)
	}
}

func (w *world) issueOf(taskID string) int64 {
	w.t.Helper()
	task, _, err := w.pg.Task(w.t.Context(), taskID)
	if err != nil {
		w.t.Fatal(err)
	}
	return task.IssueNumber
}

// A merge case follows its approval: a newer request supersedes the older
// one, a merge or a denial ends it, a refused merge reopens it, and an
// undone decision opens the same case again, due now.
func TestAMergeCaseFollowsItsApprovalThroughEveryWayOutOfPending(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-mg", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1412 })
	file := func(head string) int64 {
		id := w.openMerge("t-mg", head)
		w.record("t-mg", kernel.EventApprovalRequested, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{
			"approval": id, "kind": kernel.ApprovalMerge, "pr": int64(1479), "class": "standard", "factory": false, "red_checks": true})
		return id
	}
	only := func() cases.Case {
		t.Helper()
		open := w.openCases("t-mg")
		if len(open) != 1 {
			t.Fatalf("live cases = %d, want 1", len(open))
		}
		return open[0]
	}
	file("h1")
	first := only()
	b := file("h2")
	second := only()
	if got := w.caseByID(first.ID); got.Status != cases.CaseWithdrawn || got.Resolution == nil || got.Resolution.Reason != "superseded by a newer request" {
		t.Fatalf("the superseded case = %+v, want withdrawn as superseded", got)
	}
	if second.StateKey != "pr:1479@h2" || second.Follows != first.ID {
		t.Fatalf("the second case = %+v, want pr:1479@h2 following %d", second, first.ID)
	}

	w.record("t-mg", kernel.EventQuestionAnswered, "sebastian", kernel.ViaWebhook, map[string]any{"comment": int64(27009)})
	if got := w.caseByID(second.ID); got.Status != cases.CaseOpen {
		t.Fatalf("a comment answer ended the merge case: %+v", got)
	}

	if err := w.pg.ResolveApprovals(ctx, "t-mg", kernel.ApprovalMerge, "approved", "sebastian", "merged by factory-merge at h2"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(second.ID); got.Status != cases.CaseResolved || got.Resolution.Action != cases.ActApproveMerge {
		t.Fatalf("the merged case = %+v, want resolved approve", got)
	}
	if err := w.pg.ReopenApproval(ctx, "t-mg", kernel.ApprovalMerge, "waiting: Forgejo refused the merge"); err != nil {
		t.Fatal(err)
	}
	third := only()
	if third.StateKey != "pr:1479@h2" || third.Follows != second.ID {
		t.Fatalf("the reopened case = %+v, want pr:1479@h2 following %d", third, second.ID)
	}

	if err := w.pg.DecideApproval(ctx, b, kernel.ApprovalMerge, "denied", "sebastian", "changes requested: no"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(third.ID); got.Status != cases.CaseResolved || got.Resolution.Action != cases.ActDenyMerge {
		t.Fatalf("the denied case = %+v, want resolved deny", got)
	}
	if err := w.pg.UndecideApproval(ctx, b, "the signal failed"); err != nil {
		t.Fatal(err)
	}
	again := only()
	if again.ID != third.ID || again.OwnerRung != 0 || again.Resolution != nil || again.NextWakeAt == nil {
		t.Fatalf("the undone case = %+v, want case %d open again at rung 0 and due", again, third.ID)
	}
	steps := w.steps(again.ID)
	if len(steps) != 1 || steps[0].Actor != kernel.FactoryDecider || steps[0].Outcome != cases.StepHandedUp || steps[0].Found != "approval undone: the signal failed" {
		t.Fatalf("steps = %+v, want one hand-up by factoryd naming the undone approval", steps)
	}
}

// The identical re-file's confirmation opens its case and the factory's
// answer resolves it in the same filing, at rung 0, with no human asked.
func TestAnIdenticalPlanRefileResolvesItsConfirmationCase(t *testing.T) {
	w := newWorld(t)
	w.cfg.Timeline = &factoryd.Timeline{Objects: w.obj, Events: w.pg, Store: w.pg}
	w.r = w.build(w.pg, w.kube)
	ctx := t.Context()
	w.task("t-refile", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1415; t.Track = "plan" })
	plan := plans.Plan{Summary: "the plan", Criteria: []plans.PlanCriterion{{ID: "all_green", Kind: plans.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."}}}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for n, sha := range []string{"s1", "s2"} {
		if got, err := w.pg.AddPlanRevision(ctx, "t-refile", raw, sha); err != nil || got != n+1 {
			t.Fatalf("AddPlanRevision %d: %d, %v", n+1, got, err)
		}
	}
	if _, _, err := w.pg.AppendPlanQuestion(ctx, "t-refile", 1, plans.PlanQuestion{Text: "Confirmation of revision 1", Kind: plans.QuestionConfirmation}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestions(ctx, "t-refile", 1, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}}, "sebastian"); err != nil {
		t.Fatal(err)
	}
	task, _, err := w.pg.Task(ctx, "t-refile")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.r.AskConfirmation(ctx, task, 2, plan, factoryd.IntentChecked{}); err != nil {
		t.Fatalf("AskConfirmation: %v", err)
	}
	cs, err := w.pg.CasesOf(ctx, "t-refile")
	if err != nil || len(cs) != 1 {
		t.Fatalf("CasesOf = %+v, %v; want the confirmation's one case", cs, err)
	}
	c := cs[0]
	if c.Kind != casekinds.CasePlanConfirmation || c.Status != cases.CaseResolved || c.Resolution == nil || c.Resolution.By != kernel.FactoryDecider ||
		c.Resolution.Rung != 0 || c.Resolution.Args["answer"] != "the same plan as revision 1, confirmed there" || c.Resolution.Args["decision"] != plans.DecisionConfirm {
		t.Fatalf("case = %+v, resolution %+v; want the confirmation resolved at rung 0 by the factory's answer", c, c.Resolution)
	}
	if open, err := w.pg.OpenPlanQuestions(ctx, "t-refile", 2); err != nil || open != 0 {
		t.Fatalf("OpenPlanQuestions = %d, %v; want none", open, err)
	}
}
