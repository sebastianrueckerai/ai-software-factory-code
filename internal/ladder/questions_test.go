package ladder_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The questions name what a human must decide: the month cap names its
// reset, the alert cleared names what closed it, the repair names its
// findings, and a choice answers by its label whatever the punctuation.
func TestTheQuestionsNameWhatAHumanMustDecide(t *testing.T) {
	now := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)
	reset := &policy.CapReset{ID: 3, Cap: policy.CapMonth, At: time.Date(2026, 11, 20, 14, 2, 0, 0, time.UTC), Login: "sebastian", BeforeEUR: 900}
	q := factoryd.MonthCapCardQuestion(800, factoryd.MonthSpend{Month: "2026-11", EUR: 800, AllEUR: 1700, Reset: reset}, "https://git/policy#L7", now)
	if want := "The factory's variable spend in 2026-11 (UTC, over the cost ledger: model calls, paid tools, commissioned servers) is 1700.00 EUR; " +
		"counted since 14:02 UTC, when sebastian reset the month's count: 800.00 EUR of the cap of 800.00 EUR (`budget.month_eur`). "; !strings.HasPrefix(q.Info, want) {
		t.Errorf("the cap's info = %q, want it to open %q", q.Info, want)
	}
	if want := "The factory spent 800.00 EUR of its 800.00 EUR limit since sebastian reset the month's count, 1700.00 EUR in November."; q.Happened != want {
		t.Errorf("the cap's happened = %q, want %q", q.Happened, want)
	}
	if !strings.Contains(q.Ask, "800.00 EUR") {
		t.Fatalf("the cap's ask %q does not name the count against the cap", q.Ask)
	}

	cleared := factoryd.AlertClearedQuestion("SigNoz", "5xx", "factoryd", now.Add(-time.Hour), now)
	if !strings.Contains(cleared.Ask, "5xx") || !strings.Contains(cleared.Ask, "factoryd") {
		t.Fatalf("the cleared alert's ask %q, want the alert and its source named", cleared.Ask)
	}
	repair := factoryd.RepairQuestion("demo-app/demo-app", "abc1234", []string{"main.go: name the flag"}, "https://git/actions/run/9", []int64{71})
	if !strings.Contains(repair.Ask, "Repair the deploy chain of demo-app/demo-app") ||
		!strings.Contains(repair.Info, "abc1234") || !strings.Contains(repair.Info, "main.go: name the flag") {
		t.Fatalf("the repair's ask %q info %q, want the chain named and the commit and finding carried", repair.Ask, repair.Info)
	}
	cq := &factoryd.HumanQuestion{Choices: []factoryd.QuestionChoice{{Value: factoryd.AnswerGo, Label: "Have the factory do it"}, {Value: factoryd.AnswerPark, Label: "Not now"}}}
	if got := cq.ChoiceValue("have the factory do it."); got != factoryd.AnswerGo {
		t.Errorf("ChoiceValue = %q, want the go answer", got)
	}
	if got := cq.ChoiceValue("no such button"); got != "" {
		t.Errorf("ChoiceValue of an unknown label = %q, want none", got)
	}
}

// A card refaced by a new ask keeps the moments the card named: the new
// ask's moments go first, the card's stand behind them.
func TestARefacedAskKeepsTheCardsMoments(t *testing.T) {
	start := time.Date(2026, 11, 16, 5, 12, 0, 0, time.UTC)
	until := start.Add(52 * time.Minute)
	card := kernel.Task{ID: "t-a", Kind: "human", Objective: "SigNoz fires the alert 5xx\n\nFiring since 2026-11-16T05:12:00Z.",
		Moments: kernel.Moments{{At: start, Layout: kernel.LayoutRFC3339}}}
	_, set := factoryd.Refaced(card, factoryd.AlertClearedQuestion("SigNoz", "5xx", "factoryd", start, until))
	want := kernel.Moments{{At: start, Layout: kernel.LayoutWords}, {At: until, Layout: kernel.LayoutWords}, {At: start, Layout: kernel.LayoutRFC3339}}
	if !reflect.DeepEqual(set["moments"], want) {
		t.Fatalf("the moments are %+v, want %+v", set["moments"], want)
	}
}

// The room's ask rounds an uncovered need up to the cent, and asks nothing
// when the room covers the need.
func TestTheRoomsRaiseRoundsUpToTheCent(t *testing.T) {
	f := factoryd.CaseFacts{SessionCap: 4, Attempts: 1, AgentTimeS: 3600, AgentTimeCapS: 3600,
		FloorEUR: 0.123456, LeftEUR: 0, BudgetEUR: 2, CeilingEUR: 5}
	if r := factoryd.RoomFor(f, 1, true); r.EUR != 0.13 {
		t.Fatalf("the raise is %v, want 0.13", r.EUR)
	}
	f.LeftEUR = 1
	if r := factoryd.RoomFor(f, 1, true); r.EUR != 0 {
		t.Fatalf("the raise is %v, want none while the room covers the need", r.EUR)
	}
}
