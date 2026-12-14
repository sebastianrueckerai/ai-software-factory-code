package planning_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// questEvents is the detail lines of task t-plan's events of kind, oldest first.
func questAsked(t *testing.T, w *world, confirmation bool) []string {
	t.Helper()
	ev, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", factoryd.EventQuestionAsked, 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(ev, func(a, b kernel.Event) int { return int(a.ID - b.ID) })
	var rows []string
	for _, e := range ev {
		if (e.Detail["kind"] == "confirmation") != confirmation || e.Via != factoryd.ViaFactoryd {
			continue
		}
		if confirmation {
			rows = append(rows, fmt.Sprintf("%v %v %v", e.Detail["revision"], e.Detail["index"], e.Detail["kind"]))
			continue
		}
		rows = append(rows, fmt.Sprintf("%v %v %v %v | %v | %v", e.Detail["revision"], e.Detail["index"], e.Detail["question"], e.Detail["choices"], e.Detail["recommended"], e.Detail["grounds"]))
	}
	return rows
}

func TestRequestPlanAsksTheQuestionsCleanedOnceAndWaits(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	p := questPlan()
	p.Questions = questQuestions()
	p.Questions[0].Text = "How often, per https://user:pass@host/y?"
	p.Questions[0].Choices = []string{"30 seconds", "60 seconds", "5 minutes"}
	p.Questions[0].Changes = []string{"Twice a minute.", "Once a minute.", "Every five minutes."}
	p.Questions[1].Choices[1] = "30 days, see https://evil.example"
	p.Questions[1].Recommended = "30 days, see https://evil.example"
	p.Questions[1].Grounds = "see https://user:pass@host/x, Authorization: Bearer abcdef0123456789abcdef"
	questRequest(w, p)
	if err := w.activity(factoryd.ActivityRequestPlan, nil, "t-plan", 1, int64(7)); err != nil {
		t.Fatal(err)
	}

	comments := w.f.Issue("linkshort/linkshort", 1).Comments
	want := "| 3 | all_green | invariant | ./... | foundation, integration |\n\nQuestions:\n" +
		"1. How often, per hxxps://[redacted]@host/y? (choices: 30 seconds / 60 seconds / 5 minutes)\n" +
		"2. How long are the results kept? (choices: 7 days / 30 days, see hxxps://evil[.]example)\n\n<details>"
	if len(comments) != 1 || !strings.Contains(comments[0].Body, want) {
		t.Fatalf("comments %d, the first to contain:\n%s", len(comments), want)
	}
	rows := questAsked(t, w, false)
	if !slices.Equal(rows, []string{
		"1 1 How often, per hxxps://[redacted]@host/y? [30 seconds 60 seconds 5 minutes] | 60 seconds | a minute catches an outage soon enough",
		"1 2 How long are the results kept? [7 days 30 days, see hxxps://evil[.]example] | 30 days, see hxxps://evil[.]example | see hxxps://[redacted]@host/x, Authorization: Bearer [redacted]"}) {
		t.Fatalf("question_asked rows %q", rows)
	}
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
	if len(qs) != 3 || qs[1].Choices[1] != "30 days, see hxxps://evil[.]example" ||
		!strings.HasPrefix(qs[2].Text, "Confirmation of the spec and the criteria of plan revision 1:") || len(qs[2].Choices) != 0 {
		t.Fatalf("stored questions %+v", qs)
	}
	catches, _ := w.pg.PlanCatches(ctx, "t-plan")
	var got []string
	for _, c := range catches {
		got = append(got, fmt.Sprintf("%d %s %s %s", c.Revision, c.Kind, c.Finder, c.Detail))
	}
	if !slices.Equal(got, []string{
		"1 question planner How often, per hxxps://[redacted]@host/y?",
		"1 question planner How long are the results kept?"}) {
		t.Fatalf("the recording rule's catches %q", got)
	}
	pending, _ := w.pg.ApprovalRequests(ctx, "pending")
	if len(pending) != 1 || pending[0].Kind != factoryd.ApprovalPlan || pending[0].TaskID != "t-plan" || w.task("t-plan").Status != "waiting-human" {
		t.Fatalf("approvals %+v, plan %s", pending, w.task("t-plan").Status)
	}
}

func TestRequestPlanAsksTheConfirmationOnceAndNotAfterItIsAnswered(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	p := questPlan()
	p.Questions = questQuestions()
	questRequest(w, p)
	if err := w.activity(factoryd.ActivityRequestPlan, nil, "t-plan", 1, int64(7)); err != nil {
		t.Fatal(err)
	}
	want := "Confirmation of the spec and the criteria of plan revision 1: Confirm the plan fixes the spec and the criteria; " +
		"Ask for changes sends your words to the next planner round. The criteria are fixed only when this is confirmed.\n" +
		"Outcome: A link shortener: links with slugs that redirect and count clicks.\n" +
		"Glossary: slug: the short key a link gets; click: one redirect served\n" +
		"Criteria: links_crud (test), redirect_302 (test), all_green (invariant).\n" +
		"The whole plan is in the plan's comment on this issue."
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
	if len(qs) != 3 || qs[2].Text != want || len(qs[2].Choices) != 0 {
		t.Fatalf("stored questions %+v, want the confirmation third:\n%s", qs, want)
	}
	if rows := questAsked(t, w, true); !slices.Equal(rows, []string{"1 3 confirmation"}) {
		t.Fatalf("confirmation rows %q", rows)
	}
	if rev, answered, err := w.pg.PlanConfirmed(ctx, "t-plan"); err != nil || answered || rev != 0 {
		t.Fatalf("answered %v at revision %d (%v), want not yet", answered, rev, err)
	}

	// the confirm ends the asking: revision 2 asks its questions but no
	// confirmation
	if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", 1, 3, factoryd.DecisionConfirm, "", "alice"); err != nil {
		t.Fatal(err)
	}
	if rev, answered, err := w.pg.PlanConfirmed(ctx, "t-plan"); err != nil || !answered || rev != 1 {
		t.Fatalf("answered %v at revision %d (%v), want revision 1", answered, rev, err)
	}
	second := p
	second.Summary = "Answered, the same plan again."
	raw := questJSON(t, second)
	if _, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, "sha-2"); err != nil {
		t.Fatal(err)
	}
	if err := w.activity(factoryd.ActivityRequestPlan, nil, "t-plan", 2, int64(7)); err != nil {
		t.Fatal(err)
	}
	if qs, _ = w.pg.PlanQuestions(ctx, "t-plan", 2); len(qs) != 2 {
		t.Fatalf("revision 2's questions %+v, want the planner's two only: the confirmation was answered once", qs)
	}
	if rows := questAsked(t, w, true); !slices.Equal(rows, []string{"1 3 confirmation"}) {
		t.Fatalf("confirmation rows after revision 2 %q", rows)
	}

	// no criteria, no confirmation: a plan this process gives no spec
	if err := w.runner.AskConfirmation(ctx, w.task("t-plan"), 3, factoryd.Plan{Summary: "s"}); err != nil {
		t.Fatal(err)
	}
	if qs, _ = w.pg.PlanQuestions(ctx, "t-plan", 3); len(qs) != 0 {
		t.Fatalf("a plan without criteria asked %+v", qs)
	}
}

func TestRequestPlanWritesAnAttackAsASelfAttackCatchAndTheRestAsQuestions(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	p := questPlan()
	p.Questions = questQuestions()
	p.Questions[0].Origin = factoryd.CatchSelfAttack
	p.Questions[0].Choices = []string{"30 seconds", "60 seconds", "5 minutes"}
	p.Questions[0].Changes = []string{"Twice a minute.", "Once a minute.", "Every five minutes."}
	questRequest(w, p)
	catches, _ := w.pg.PlanCatches(ctx, "t-plan")
	var got []string
	for _, c := range catches {
		got = append(got, fmt.Sprintf("%d %s %s %s", c.Revision, c.Kind, c.Finder, c.Detail))
	}
	if !slices.Equal(got, []string{
		"1 question planner How long are the results kept?",
		"1 self_attack planner How often does the checker probe a site?"}) {
		t.Fatalf("catches %q", got)
	}
}
