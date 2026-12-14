package messenger_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestTheSettleRuleSettlesAnAskRowOnItsFirstSettlingEvent(t *testing.T) {
	at := time.Date(2026, 10, 17, 14, 0, 0, 0, time.UTC)
	ask := factoryd.ChatMessage{ID: 10, At: at, Kind: factoryd.MessageEscalation, TaskID: "t-e", Content: "#13 needs you: Use a replica?"}
	approval := factoryd.ChatMessage{ID: 10, At: at, Kind: factoryd.MessageEscalation, TaskID: "t-m", BirthKind: factoryd.EventApprovalRequested}
	ev := func(id int64, min int, kind, actor string) kernel.Event {
		return kernel.Event{ID: id, At: at.Add(time.Duration(min) * time.Minute), Kind: kind, Actor: actor}
	}
	open := factoryd.PokeSettle{Open: true}
	for _, tt := range []struct {
		name                 string
		m                    factoryd.ChatMessage
		events               []kernel.Event
		cardWaits, apprWaits bool
		want                 factoryd.PokeSettle
	}{
		{"an open question", ask, nil, true, false, open},
		{"a newer request leaves the question open", ask, []kernel.Event{ev(12, 1, factoryd.EventApprovalRequested, factoryd.FactoryDecider)}, true, true, open},
		{"an answered question", ask, []kernel.Event{ev(12, 1, factoryd.EventQuestionAnswered, "sebastian")}, true, false,
			factoryd.PokeSettle{Word: "answered", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventQuestionAnswered, "sebastian")}},
		{"an answer before the row settles nothing", ask, []kernel.Event{ev(5, -1, factoryd.EventQuestionAnswered, "bob")}, true, false, open},
		{"an answer on the row's own minute settles", ask, []kernel.Event{ev(7, 0, factoryd.EventQuestionAnswered, "bob")}, false, false,
			factoryd.PokeSettle{Word: "answered", By: "bob", At: at, Event: ev(7, 0, factoryd.EventQuestionAnswered, "bob")}},
		{"a withdrawn question", ask, []kernel.Event{ev(12, 1, factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider)}, false, false,
			factoryd.PokeSettle{Word: "withdrawn", By: factoryd.FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider)}},
		{"an answer on another venue", ask, []kernel.Event{ev(12, 1, factoryd.EventCardClosed, "sebastian")}, false, false,
			factoryd.PokeSettle{Word: "answered", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventCardClosed, "sebastian")}},
		{"a granted session", ask, []kernel.Event{ev(12, 1, factoryd.EventSessionGranted, factoryd.FactoryDecider)}, false, false,
			factoryd.PokeSettle{Word: "answered", By: factoryd.FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventSessionGranted, factoryd.FactoryDecider)}},
		{"a task ended", ask, []kernel.Event{ev(12, 1, factoryd.EventTaskEnded, factoryd.FactoryDecider)}, false, false,
			factoryd.PokeSettle{Word: "moved on", By: factoryd.FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventTaskEnded, factoryd.FactoryDecider)}},
		{"the wait guard moves a row on", ask, []kernel.Event{ev(11, 1, factoryd.EventCardRetried, "the agent")}, false, false,
			factoryd.PokeSettle{Word: "moved on", At: at.Add(time.Minute)}},
		{"the wait guard with no event at all", ask, nil, false, false, factoryd.PokeSettle{Word: "moved on", At: at}},
		{"the first settling event wins", ask, []kernel.Event{ev(14, 2, factoryd.EventMergeApproved, "sebastian"), ev(12, 1, factoryd.EventQuestionAnswered, "bob")}, false, false,
			factoryd.PokeSettle{Word: "answered", By: "bob", At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventQuestionAnswered, "bob")}},
		{"a tie reads the smaller id first", ask, []kernel.Event{ev(13, 1, factoryd.EventQuestionAnswered, "bob"), ev(12, 1, factoryd.EventMergeDenied, "sebastian")}, false, false,
			factoryd.PokeSettle{Word: "rejected", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventMergeDenied, "sebastian")}},
		{"a bumped row asks again", factoryd.ChatMessage{ID: 10, At: at.Add(3 * time.Minute), Kind: factoryd.MessageEscalation, TaskID: "t-e", Repeats: 1},
			[]kernel.Event{ev(12, 1, factoryd.EventQuestionAnswered, "bob")}, true, false, open},
		{"an open approval on its pending request", approval, nil, false, true, open},
		{"an approval whose request is gone moved on", approval, nil, false, false, factoryd.PokeSettle{Word: "moved on", At: at}},
		{"a poke on a card that waits", factoryd.ChatMessage{ID: 11, At: at, Kind: factoryd.MessagePoke, TaskID: "t-w", BirthKind: factoryd.EventRoutineRan}, nil, true, false, open},
		{"a poke on a card that moved on", factoryd.ChatMessage{ID: 11, At: at, Kind: factoryd.MessagePoke, TaskID: "t-w", BirthKind: factoryd.EventRoutineRan}, nil, false, false, factoryd.PokeSettle{Word: "moved on", At: at}},
		{"an approved merge", approval, []kernel.Event{ev(12, 1, factoryd.EventMergeApproved, "sebastian")}, false, true,
			factoryd.PokeSettle{Word: "approved", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventMergeApproved, "sebastian")}},
		{"a denied merge", approval, []kernel.Event{ev(12, 1, factoryd.EventMergeDenied, "sebastian")}, false, true,
			factoryd.PokeSettle{Word: "rejected", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventMergeDenied, "sebastian")}},
		{"plan changes requested", approval, []kernel.Event{ev(12, 1, factoryd.EventPlanChangesRequested, "sebastian")}, false, true,
			factoryd.PokeSettle{Word: "rejected", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventPlanChangesRequested, "sebastian")}},
		{"a superseding request", approval, []kernel.Event{ev(12, 1, factoryd.EventApprovalRequested, factoryd.FactoryDecider)}, false, true,
			factoryd.PokeSettle{Word: "superseded", By: factoryd.FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, factoryd.EventApprovalRequested, factoryd.FactoryDecider)}},
		{"a question answered leaves an approval open", approval, []kernel.Event{ev(12, 1, factoryd.EventQuestionAnswered, "sebastian")}, false, true, open},
		{"a granted session leaves an approval open", approval, []kernel.Event{ev(12, 1, factoryd.EventSessionGranted, factoryd.FactoryDecider)}, false, true, open},
		{"a card closed on another venue leaves an approval open", approval, []kernel.Event{ev(12, 1, factoryd.EventCardClosed, "sebastian")}, false, true, open},
		{"a withdrawn question leaves an approval open", approval, []kernel.Event{ev(12, 1, factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider)}, false, true, open},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status := "running"
			if tt.cardWaits {
				status = "waiting-human"
			}
			got := factoryd.SettleOf(tt.m, tt.events, status, tt.apprWaits)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("SettleOf =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

func TestARowsFamilyComesFromItsKindAndBirth(t *testing.T) {
	for _, tt := range []struct {
		name string
		m    factoryd.ChatMessage
		want string
	}{
		{"an escalation is a question whatever the join found", factoryd.ChatMessage{Kind: factoryd.MessageEscalation, TaskID: "t-e"}, "question"},
		{"an approval row", factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: factoryd.EventApprovalRequested}, "approval"},
		{"a poke-kind row takes its family from its event", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventQuestionAsked}, "question"},
		{"a poke-kind approval", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventApprovalRequested}, "approval"},
		{"the chat's ask is a question", factoryd.ChatMessage{Kind: factoryd.MessageAsk}, "question"},
		{"an inform", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventTaskEnded}, ""},
		{"a row with no birth kind is an inform", factoryd.ChatMessage{Kind: factoryd.MessagePoke}, ""},
	} {
		if got := factoryd.AskFamily(tt.m); got != tt.want {
			t.Errorf("%s: AskFamily = %q, want %q", tt.name, got, tt.want)
		}
	}
}
