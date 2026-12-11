package planning_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

func TestFilePartRefusesAQuestionAHumanAnsweredAndFilesTheRevisionWithoutIt(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	p := questPlan()
	p.Questions = questQuestions()
	if res, err := questFile(w, p); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v (%v)", res, err)
	}
	if _, err := w.pg.PutPlanQuestions(ctx, "t-plan", 1, p.Questions); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatal(err)
	}
	p.Spec.Outcome += " It probes every minute."
	res, err := questFile(w, p)
	want := []string{`plan: question 1, "How often does the checker probe a site?", is answered: 60 seconds. Act on the answer and leave the question out`}
	if err != nil || !slices.Equal(res.Findings, want) || res.Revision != 0 {
		t.Fatalf("the answered question again: %+v (%v), want the findings %q", res, err, want)
	}
	p.Questions = p.Questions[1:]
	if res, err := questFile(w, p); err != nil || res.Revision != 2 || len(res.Findings) != 0 {
		t.Fatalf("without it: %+v (%v), want revision 2", res, err)
	}
}

func TestFilePartRefusesAQuestionWithAnAnswerField(t *testing.T) {
	w := newWorld(t)
	questTask(w)
	questFileUpTo(w, questPlan())
	part := `{"outline":[],"cards":[],"questions":[{"text":"q","choices":["a","b"],"recommended":"a","grounds":"g","answer":"a"}]}`
	res, err := w.runner.FilePart(context.Background(), "t-plan", "planner-cards", json.RawMessage(part))
	if err != nil || len(res.Findings) != 1 || res.Findings[0] != `file_cards: the answer does not decode: json: unknown field "answer"` {
		t.Fatalf("findings %q (%v), want the unknown field's refusal", res.Findings, err)
	}
	if _, ok, _ := w.pg.PlanRevision(context.Background(), "t-plan", 0); ok {
		t.Fatal("a refused part was stored")
	}
}
