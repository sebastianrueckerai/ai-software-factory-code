package roll_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var rkChoices = []factoryd.QuestionChoice{
	{Value: factoryd.AnswerHoldWait, Label: "Not now"},
	{Value: factoryd.ActDeployNow, Label: "Deploy now"},
	{Value: factoryd.AnswerReplanOnTop + ":t-plan", Label: "Replan plan #12 on top"},
	{Value: factoryd.AnswerTakeOffMain + ":t-plan", Label: "Take plan #12 off main and replan"},
}

// The hold's ask comes 6 hours into the hold, a card waiting for its face
// with no issue, and again 6 hours after the last one closed.
func TestTheHoldAsksAfterSixHours(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	r.at(15, 59)
	r.pass()
	if got := r.asks(rkDemo); len(got) != 0 {
		t.Fatalf("asks %+v at 15:59, want none", got)
	}

	r.at(16, 0)
	r.pass()
	asks := r.asks(rkDemo)
	if len(asks) != 1 {
		t.Fatalf("asks %d at 16:00, want one", len(asks))
	}
	card, q := r.card(rkDemo)
	title, body, _ := strings.Cut(card.Objective, "\n\n")
	if title != rkHoldTitle {
		t.Errorf("title %q, want %q", title, rkHoldTitle)
	}
	for _, want := range []string{rkPlanLine, "Choices:\n- Not now\n- Deploy now\n- Replan plan #12 on top\n- Take plan #12 off main and replan\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q lacks %q", body, want)
		}
	}
	if card.Kind != "human" || card.Status != "waiting-agent" || card.IssueNumber != 0 || len(r.f.Repo(rkDemo).Issues) != 0 {
		t.Errorf("ask card %+v; want a human card waiting for its face with no issue", card)
	}
	want := factoryd.HumanQuestion{
		Ask:      rkHoldTitle,
		Why:      rkWhy,
		Info:     "Production of sf-demo-app has waited 6 hours: plan #12 is open on main. " + rkSince + "\n\nThe open plans and what each waits on:\n" + rkPlanLine + "\n\n" + rkInfoTail,
		Choices:  rkChoices,
		Happened: "Production of sf-demo-app has waited 6 hours for plan #12, which has 2 of 4 cards merged.",
		Waits:    "Production of sf-demo-app stays held while plan #12 is open on main.",
		Moments:  kernel.Moments{{At: rkAt(10, 0), Layout: kernel.LayoutStamp}},
	}
	if !reflect.DeepEqual(q, want) {
		t.Errorf("question\n%+v, want\n%+v", q, want)
	}
	if got := r.row(rkDemo).AskedAt; !got.Equal(rkAt(16, 0)) {
		t.Errorf("AskedAt %v, want 16:00", got)
	}

	r.at(16, 1)
	r.pass()
	if n := len(r.asks(rkDemo)); n != 1 {
		t.Fatalf("asks %d at 16:01, want the one standing ask", n)
	}

	r.closeCard(card.ID, rkAt(17, 0))
	r.at(22, 59)
	r.pass()
	if n := len(r.asks(rkDemo)); n != 1 {
		t.Fatalf("asks %d at 22:59, want none new 6 hours less a minute after the ask closed", n)
	}
	r.at(23, 0)
	r.pass()
	if n := len(r.asks(rkDemo)); n != 2 || len(r.f.Repo(rkDemo).Issues) != 0 {
		t.Fatalf("asks %d at 23:00; want a second ask 6 hours after the first closed, with no issue", n)
	}
}

// With several plans open the ask keeps to MaxChoices: wait, deploy anyway
// and the two replans of the plan that holds longest, the oldest first
// merge; it names each other plan, to be replanned from its drawer.
func TestTheHoldOffersTheReplansOfTheLongestHeldPlan(t *testing.T) {
	since := "Merged is not live: while a plan is open on main, no merge of sf-demo-app goes to production. Production has waited since 2026-10-29 09:50 UTC."
	choices := []factoryd.QuestionChoice{
		{Value: factoryd.AnswerHoldWait, Label: "Not now"},
		{Value: factoryd.ActDeployNow, Label: "Deploy now"},
		{Value: factoryd.AnswerReplanOnTop + ":t-zplan", Label: "Replan plan #15 on top"},
		{Value: factoryd.AnswerTakeOffMain + ":t-zplan", Label: "Take plan #15 off main and replan"},
	}
	for _, c := range []struct {
		name, reason, lines, others string
		third                       bool
	}{
		{"two plans", "plans #15 and #12", "- plan #15: 1 of 1 cards merged; waits for the plan to close.\n" + rkPlanLine,
			"Plan #12 is open on main too: replan it from its drawer.", false},
		{"three plans", "plans #15, #12 and #18", "- plan #15: 1 of 1 cards merged; waits for the plan to close.\n" + rkPlanLine +
			"\n- plan #18: 1 of 1 cards merged; waits for the plan to close.",
			"Plans #12 and #18 are open on main too: replan them from their drawers.", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRkRig(t)
			r.demoPlan()
			r.openPlan(rkDemo, "t-zplan", 15, rkAt(9, 50))
			if c.third {
				r.openPlan(rkDemo, "t-yplan", 18, rkAt(10, 20))
			}
			r.at(16, 0)
			r.pass()
			card, q := r.card(rkDemo)
			if !strings.Contains(card.Objective, c.others) {
				t.Errorf("body %q does not name the other plans with %q", card.Objective, c.others)
			}
			want := factoryd.HumanQuestion{
				Ask: rkHoldTitle,
				Why: rkWhy,
				Info: "Production of sf-demo-app has waited 6 hours: " + c.reason + " are open on main. " + since + "\n\nThe open plans and what each waits on:\n" +
					c.lines + "\n\n" + rkInfoTail + "\n\n" + c.others,
				Choices:  choices,
				Happened: "Production of sf-demo-app has waited 6 hours: " + c.reason + " are open on main.",
				Waits:    "Production of sf-demo-app stays held while " + c.reason + " are open on main.",
				Moments:  kernel.Moments{{At: time.Date(2026, 10, 29, 9, 50, 0, 0, time.UTC), Layout: kernel.LayoutStamp}},
			}
			if !reflect.DeepEqual(q, want) {
				t.Errorf("question\n%+v, want\n%+v", q, want)
			}
			if len(q.Choices) > factoryd.MaxChoices {
				t.Errorf("%d choices, over MaxChoices %d", len(q.Choices), factoryd.MaxChoices)
			}
		})
	}
}
