package planning_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The confirmation is a decision field with closed values: confirm files
// the revision, revise sends the planner back with the words as findings,
// and no string anywhere decides.
func TestConfirmedByAnswers(t *testing.T) {
	confirm := factoryd.PlanQuestion{Kind: factoryd.QuestionConfirmation, Decision: factoryd.DecisionConfirm}
	if !factoryd.ConfirmedByAnswers([]factoryd.PlanQuestion{confirm}) {
		t.Fatal("a confirmation decided confirm does not confirm")
	}
	if factoryd.ConfirmedByAnswers([]factoryd.PlanQuestion{{Kind: factoryd.QuestionConfirmation, Decision: factoryd.DecisionRevise, Answer: "make the retry rule exponential"}}) {
		t.Fatal("a revise confirms")
	}
	if factoryd.ConfirmedByAnswers([]factoryd.PlanQuestion{{Kind: factoryd.QuestionConfirmation, Answer: "okay"}}) {
		t.Fatal("a bare okay with no decision confirms")
	}
	if factoryd.ConfirmedByAnswers([]factoryd.PlanQuestion{confirm, {Answer: "postgres"}}) {
		t.Fatal("a question with no recommended choice files the revision")
	}
	if factoryd.ConfirmedByAnswers([]factoryd.PlanQuestion{confirm, {Recommended: "postgres"}}) {
		t.Fatal("an open question files the revision")
	}
	if !factoryd.ConfirmedByAnswers([]factoryd.PlanQuestion{{Answer: "postgres", Recommended: "postgres"}}) {
		t.Fatal("a revision that asks no confirmation, its question answered with the recommended choice, does not file")
	}
	if factoryd.ConfirmedByAnswers(nil) {
		t.Fatal("no questions confirm")
	}
}

// roundsAsked is roundsWorld whose revision 1 asked its confirmation: the
// plan task waits on the writer's answer and the approval stands.
func roundsAsked(t *testing.T) *world {
	t.Helper()
	w := roundsWorld(t)
	var ref factoryd.PlanRef
	if err := w.activity(factoryd.ActivityRequestPlan, &ref, "t-plan", 1, w.version.ID); err != nil {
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

const roundsNight = "okay — confirmed. Revision 15 is fine."

// The night's answer, words and all, files when it carries the decision.
// The words land as the answer, the field decides, the plan's revision is
// the confirmed one, and the approval resolves as confirmed. The same
// words with no decision are refused and nothing is stored.
func TestAConfirmationFilesThroughItsDecision(t *testing.T) {
	w := roundsAsked(t)
	ctx := context.Background()
	if err := factoryd.AnswerPlan(ctx, w.pg, w.wf, "t-plan", 1, 1, "", roundsNight, "sebastian"); !errors.Is(err, factoryd.ErrDecisionRequired) {
		t.Fatalf("words without a decision: %v", err)
	}
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Answer != "" || qs[0].Decision != "" {
		t.Fatalf("the refusal stored a half answer: %+v", qs[0])
	}
	if err := factoryd.AnswerPlan(ctx, w.pg, w.wf, "t-plan", 1, 1, factoryd.DecisionConfirm, roundsNight, "sebastian"); err != nil {
		t.Fatal(err)
	}
	qs, _ = w.pg.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Decision != factoryd.DecisionConfirm || qs[0].Answer != roundsNight || qs[0].AnsweredBy != "sebastian" {
		t.Fatalf("the answered confirmation: %+v", qs[0])
	}
	if rev, ok, _ := w.pg.PlanConfirmed(ctx, "t-plan"); !ok || rev != 1 {
		t.Fatalf("the answered confirmation's revision %d %v", rev, ok)
	}
	if n, _ := w.pg.OpenPlanQuestions(ctx, "t-plan", 1); n != 0 {
		t.Fatalf("%d questions still open after the confirm", n)
	}
	a, ok, _ := w.pg.NewestApproval(ctx, "t-plan", factoryd.ApprovalPlan)
	if !ok || a.Status != "denied" || !strings.Contains(a.DecisionNote, "revision 1 is confirmed") {
		t.Fatalf("the approval after the confirm: %+v %v", a, ok)
	}
}

// A revise is a decision with required words: the words reach the next
// planner round as the answer, the revision does not file.
func TestAReviseCarriesTheWords(t *testing.T) {
	w := roundsAsked(t)
	ctx := context.Background()
	if err := factoryd.AnswerPlan(ctx, w.pg, w.wf, "t-plan", 1, 1, factoryd.DecisionRevise, "", "sebastian"); err == nil {
		t.Fatal("a revise without words is stored")
	}
	words := "make the retry rule exponential"
	if err := factoryd.AnswerPlan(ctx, w.pg, w.wf, "t-plan", 1, 1, factoryd.DecisionRevise, words, "sebastian"); err != nil {
		t.Fatal(err)
	}
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Decision != factoryd.DecisionRevise || qs[0].Answer != words {
		t.Fatalf("the revised confirmation: %+v", qs[0])
	}
	a, ok, _ := w.pg.NewestApproval(ctx, "t-plan", factoryd.ApprovalPlan)
	if !ok || a.Status != "denied" || !strings.Contains(a.DecisionNote, "the planner revises revision 1") {
		t.Fatalf("the approval after the revise: %+v %v", a, ok)
	}
}

// roundsAskQuestions adds two real questions to the first path's cards
// part.
func roundsAskQuestions() func(string, map[string]any) {
	return func(step string, part map[string]any) {
		if step == roundsStepCards {
			part["questions"] = []map[string]any{
				{"text": "Which store, postgres or sqlite?", "choices": []string{"postgres", "sqlite"}, "changes": []string{"the store is postgres", "the store is sqlite"}, "recommended": "postgres", "grounds": "the project runs postgres."},
				{"text": "Which cache, redis or none?", "choices": []string{"redis", "none"}, "changes": []string{"a redis beside the store", "no cache"}, "recommended": "redis", "grounds": "the links are hot."},
			}
		}
	}
}

// roundsAskedWorldOf runs RequestPlan of revision 1 on w, whose questions
// wait, and answers the confirmation; the two real questions stay open.
func roundsAskedWorldOf(t *testing.T, w *world) *world {
	t.Helper()
	var ref factoryd.PlanRef
	if err := w.activity(factoryd.ActivityRequestPlan, &ref, "t-plan", 1, w.version.ID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
	for _, q := range qs {
		if q.Kind == factoryd.QuestionConfirmation {
			idx, _, _ := w.pg.ConfirmationIndex(ctx, "t-plan", 1)
			if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", 1, idx, factoryd.DecisionConfirm, "", "sebastian"); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	return w
}

// pFirstGate re-files the stored plan through the replan step, as a
// session of a run over the filed revision does, and tells whether the
// result waits for the confirmation.
func pFirstGate(t *testing.T, w *world) bool {
	t.Helper()
	p, _ := w.roundsStored(0)
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	var cards []map[string]json.RawMessage
	if err := json.Unmarshal(all["cards"], &cards); err != nil {
		t.Fatal(err)
	}
	for _, c := range cards {
		delete(c, "round")
		delete(c, "companions")
	}
	part := map[string]json.RawMessage{}
	for _, k := range []string{"spec", "summary", "outline", "criteria", "cards", "questions"} {
		if v, ok := all[k]; ok {
			part[k] = v
		}
	}
	part["cards"], _ = json.Marshal(cards)
	raw, err := json.Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	res, err := w.runner.FilePart(context.Background(), "t-plan", roundsStepReplan, raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 {
		t.Fatalf("the re-filing: %q", res.Findings)
	}
	return res.Gate
}
