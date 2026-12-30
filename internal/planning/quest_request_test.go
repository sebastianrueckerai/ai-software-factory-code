package planning_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// questEvents is the detail lines of task t-plan's events of kind, oldest first.
func questAsked(t *testing.T, w *world, confirmation bool) []string {
	t.Helper()
	ev, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", kernel.EventQuestionAsked, 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(ev, func(a, b kernel.Event) int { return int(a.ID - b.ID) })
	var rows []string
	for _, e := range ev {
		if (e.Detail["kind"] == "confirmation") != confirmation || e.Via != kernel.ViaFactoryd {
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
	p := testPlan()
	p.Questions = questQuestions()
	p.Questions[0].Text = "How often, per https://user:pass@host/y?"
	p.Questions[0].Choices = []string{"30 seconds", "60 seconds", "5 minutes"}
	p.Questions[0].Changes = []string{"Twice a minute.", "Once a minute.", "Every five minutes."}
	p.Questions[1].Choices[1] = "30 days, see https://evil.example"
	p.Questions[1].Recommended = "30 days, see https://evil.example"
	p.Questions[1].Grounds = "see https://user:pass@host/x, Authorization: Bearer abcdef0123456789abcdef"
	questRequest(w, p)
	if err := w.activity(plans.ActivityRequestPlan, nil, "t-plan", 1, int64(7)); err != nil {
		t.Fatal(err)
	}

	comments := w.f.Issue("linkshort/linkshort", 1).Comments
	want := "| 3 | all_green | invariant | The existing tests stay green. | foundation, integration |\n\nQuestions:\n" +
		"1. How often, per hxxps://[redacted]@host/y? (choices: 1. 30 seconds, which stays inside what was asked / 2. 60 seconds, which stays inside what was asked / 3. 5 minutes, which stays inside what was asked)\n" +
		"2. How long are the results kept? (choices: 1. 7 days, which stays inside what was asked / 2. 30 days, see hxxps://evil[.]example, which stays inside what was asked)\n\nEach card's brief goes on its issue when the cards are filed."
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
	if len(pending) != 1 || pending[0].Kind != kernel.ApprovalPlan || pending[0].TaskID != "t-plan" || w.task("t-plan").Status != "waiting-human" {
		t.Fatalf("approvals %+v, plan %s", pending, w.task("t-plan").Status)
	}
}
