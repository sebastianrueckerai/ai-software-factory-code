package messenger_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAReasonLineNamesTheFactorysAnswerAndItsWithdrawal(t *testing.T) {
	at := time.Date(2026, 10, 11, 9, 30, 0, 0, time.UTC)
	settle := func(kind, by string) factoryd.PokeSettle {
		return factoryd.PokeSettle{Word: factoryd.SettleWord(kind), By: by, At: at, Event: kernel.Event{Kind: kind, Actor: by}}
	}
	const reason = "the month cap's count was reset at 07:30 UTC by sebastian"
	withReason := settle(factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider)
	withReason.Event.Detail = map[string]any{"reason": reason}
	for _, c := range []struct {
		s          factoryd.PokeSettle
		lead, want string
	}{
		{withReason, "withdrawn: " + reason, "withdrawn: " + reason + " · 09:30"},
		{settle(factoryd.EventCardClosed, factoryd.FactoryDecider), "withdrawn", "withdrawn · 09:30"},
		{settle(factoryd.EventPlanClosed, factoryd.FactoryDecider), "withdrawn", "withdrawn · 09:30"},
		{settle(factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider), "withdrawn", "withdrawn · 09:30"},
		{settle(factoryd.EventQuestionAnswered, factoryd.FactoryDecider), "answered by the factory", "answered by the factory · 09:30"},
		{settle(factoryd.EventPlanQuestionAnswered, factoryd.FactoryDecider), "answered by the factory", "answered by the factory · 09:30"},
		{settle(factoryd.EventTaskEnded, factoryd.FactoryDecider), "moved on", "moved on · 09:30"},
		{settle(factoryd.EventCardClosed, "sebastian"), "answered by sebastian", "answered by sebastian · 09:30"},
		{settle(factoryd.EventQuestionAnswered, factoryd.ChatUser), "answered by the factory agent", "answered by the factory agent · 09:30"},
		{settle(factoryd.EventQuestionAnswered, factoryd.CheckinDecider), "answered by the check-in", "answered by the check-in · 09:30"},
		{settle(factoryd.EventQuestionAnswered, factoryd.FinderPlanner), "answered by the planner", "answered by the planner · 09:30"},
	} {
		if got := factoryd.ReasonLead(c.s); got != c.lead {
			t.Errorf("ReasonLead(%s by %s) = %q, want %q", c.s.Event.Kind, c.s.By, got, c.lead)
		}
		if got := factoryd.ReasonLine(c.s); got != c.want {
			t.Errorf("ReasonLine(%s by %s) = %q, want %q", c.s.Event.Kind, c.s.By, got, c.want)
		}
	}
}

func TestASettleWordFallsBackToMovedOn(t *testing.T) {
	for kind, want := range map[string]string{
		factoryd.EventMergeApproved:     "approved",
		factoryd.EventQuestionWithdrawn: "withdrawn",
		factoryd.EventApprovalRequested: "superseded",
		factoryd.EventCardRetried:       "moved on",
	} {
		if got := factoryd.SettleWord(kind); got != want {
			t.Errorf("SettleWord(%s) = %q, want %q", kind, got, want)
		}
	}
}

func TestSettleLineSaysTheTimeInUTC(t *testing.T) {
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 1, 15, 23, 30, 0, 0, time.FixedZone("CET", 3600)), "answered by sebastian · 22:30"},
		{time.Date(2026, 7, 1, 0, 15, 0, 0, time.FixedZone("CEST", 2*3600)), "answered by sebastian · 22:15"},
		{time.Time{}, "answered by sebastian"},
	} {
		if got := factoryd.SettleLine("answered by sebastian", c.at); got != c.want {
			t.Errorf("SettleLine at %s = %q, want %q", c.at, got, c.want)
		}
	}
}

func TestAChatAskOpensAndSettlesOutsideItsThread(t *testing.T) {
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	ask := factoryd.ChatMessage{ID: 7, Kind: factoryd.MessageAsk, At: at}
	bound := factoryd.ChatMessage{ID: 7, Kind: factoryd.MessageAsk, At: at, Proposal: "ask-7"}
	for _, c := range []struct {
		name string
		a    factoryd.ChatAsk
		want factoryd.PokeSettle
	}{
		{"nothing after it", factoryd.ChatAsk{ChatMessage: ask}, factoryd.PokeSettle{Open: true}},
		{"a bound ask with words after it", factoryd.ChatAsk{ChatMessage: bound, Pressed: at.Add(time.Minute)}, factoryd.PokeSettle{Word: "answered", By: "anna", At: at.Add(time.Minute)}},
		{"the human's press", factoryd.ChatAsk{ChatMessage: ask, Pressed: at.Add(time.Hour)}, factoryd.PokeSettle{Word: "answered", By: "anna", At: at.Add(time.Hour)}},
		{"the next ask", factoryd.ChatAsk{ChatMessage: ask, Superseded: at.Add(time.Minute)}, factoryd.PokeSettle{Word: "superseded", At: at.Add(time.Minute)}},
		{"the press before the next ask", factoryd.ChatAsk{ChatMessage: ask, Pressed: at.Add(time.Minute), Superseded: at.Add(2 * time.Minute)}, factoryd.PokeSettle{Word: "answered", By: "anna", At: at.Add(time.Minute)}},
		{"the next ask before the press", factoryd.ChatAsk{ChatMessage: ask, Pressed: at.Add(2 * time.Minute), Superseded: at.Add(time.Minute)}, factoryd.PokeSettle{Word: "superseded", At: at.Add(time.Minute)}},
	} {
		if got := c.a.Settle("anna"); !reflect.DeepEqual(got, c.want) || got.Open != c.a.Open() {
			t.Errorf("%s: Settle = %+v, Open %v, want %+v", c.name, got, c.a.Open(), c.want)
		}
	}
}

func TestAnAskStandsOpenInItsThreadUntilALaterRowClosesIt(t *testing.T) {
	ask := factoryd.ChatMessage{ID: 1, Role: "assistant", Kind: factoryd.MessageAsk, Proposal: "ask-1"}
	wake := factoryd.ChatMessage{ID: 2, Role: "user", BirthKind: "wake_timer"}
	agent := factoryd.ChatMessage{ID: 3, Role: "assistant", Content: "Waiting."}
	poke := factoryd.ChatMessage{ID: 4, Role: "assistant", Kind: factoryd.MessagePoke, TaskID: "t-1"}
	words := factoryd.ChatMessage{ID: 5, Role: "user", Content: "close it, do it now"}
	later := factoryd.ChatMessage{ID: 6, Role: "assistant", Kind: factoryd.MessageAsk}
	for _, c := range []struct {
		name   string
		msgs   []factoryd.ChatMessage
		closer int64
	}{
		{"nothing after it", []factoryd.ChatMessage{ask}, 0},
		{"a wake, the agent and a poke after it", []factoryd.ChatMessage{ask, wake, agent, poke}, 0},
		{"the human's words after it", []factoryd.ChatMessage{ask, wake, words, later}, 5},
		{"a later ask", []factoryd.ChatMessage{ask, agent, later, words}, 6},
	} {
		n, closed := factoryd.AskCloser(c.msgs, 0)
		if factoryd.AskOpen(c.msgs, 0) == closed || n.ID != c.closer {
			t.Errorf("%s: AskCloser = %d, %v, AskOpen %v; want row %d", c.name, n.ID, closed, factoryd.AskOpen(c.msgs, 0), c.closer)
		}
	}
	msgs := []factoryd.ChatMessage{ask, words, later, wake}
	if got := factoryd.OpenAsks(msgs); len(got) != 1 || got[0].ID != 6 {
		t.Fatalf("OpenAsks = %+v, want row 6", got)
	}
}

func TestOnlyAHumansTypedWordsOrOwnPressAnswerARow(t *testing.T) {
	m := factoryd.ChatMessage{ID: 9, Kind: factoryd.MessageAsk}
	for _, c := range []struct {
		name string
		n    factoryd.ChatMessage
		want bool
	}{
		{"typed words", factoryd.ChatMessage{Role: "user", Content: "yes"}, true},
		{"a press of the row itself", factoryd.ChatMessage{Role: "user", Presses: 9}, true},
		{"a press of another row", factoryd.ChatMessage{Role: "user", Presses: 8}, false},
		{"a wake's user row", factoryd.ChatMessage{Role: "user", BirthKind: "wake_timer"}, false},
		{"the assistant's words", factoryd.ChatMessage{Role: "assistant", Content: "yes"}, false},
	} {
		if got := factoryd.Answers(c.n, m); got != c.want {
			t.Errorf("%s: Answers = %v, want %v", c.name, got, c.want)
		}
	}
	if !factoryd.HumanSaid(factoryd.ChatMessage{Role: "user"}) || factoryd.HumanSaid(factoryd.ChatMessage{Role: "user", BirthKind: "x"}) {
		t.Error("HumanSaid must hold for a user row no event wrote only")
	}
}

func TestAskOrAnswerNamesTheEventsThatToldWhetherACardAsks(t *testing.T) {
	for kind, want := range map[string]bool{
		factoryd.EventQuestionAsked: true, factoryd.EventQuestionAnswered: true, factoryd.EventCardClosed: true,
		factoryd.EventPlanClosed: true, factoryd.EventTaskEnded: false, factoryd.EventCardRetried: false,
	} {
		if got := factoryd.AskOrAnswer(kind); got != want {
			t.Errorf("AskOrAnswer(%s) = %v, want %v", kind, got, want)
		}
	}
}
