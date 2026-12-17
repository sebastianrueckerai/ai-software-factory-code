package roll_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

var rkChoices = []cases.QuestionChoice{
	{Value: factoryd.AnswerHoldWait, Label: "Not now"},
	{Value: cases.ActDeployNow, Label: "Deploy now"},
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
	want := cases.HumanQuestion{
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
