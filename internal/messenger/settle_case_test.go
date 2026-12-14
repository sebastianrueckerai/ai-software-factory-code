package messenger_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAnAskRowSettlesOnWhatEndsItsCase(t *testing.T) {
	at := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	ev := func(id int64, sec int, kind, actor string, detail map[string]any) kernel.Event {
		return kernel.Event{ID: id, At: at.Add(time.Duration(sec) * time.Second), Kind: kind, Actor: actor, TaskID: "t-e", Detail: detail}
	}
	const flagged = "This card's run has not moved or answered for more than 30 minutes. Rescue the work into a new card?"
	asked := factoryd.EventQuestionAsked
	monitor := string(factoryd.CaseMonitorFlag)
	ownAsk := ev(20, 0, asked, factoryd.FactoryDecider, map[string]any{"question": "Use a replica?"})
	ownAsk5 := ev(20, 0, asked, factoryd.FactoryDecider, map[string]any{"question": "Use a replica?", "case_id": float64(5)})
	monAsk := ev(21, 1, asked, factoryd.FactoryDecider, map[string]any{"question": flagged, "case_id": float64(12), "case_kind": monitor})
	row := func(question string) factoryd.ChatMessage {
		return factoryd.ChatMessage{ID: 40, At: at.Add(3 * time.Second), Kind: factoryd.MessageEscalation, BirthKind: asked, TaskID: "t-e",
			Content: "#13 needs you: " + question}
	}
	own, mon := row("Use a replica?"), row(flagged)
	early := ev(29, 2, factoryd.EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(12), "action": factoryd.ActNote})
	withdrawn := ev(30, 60, factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider, map[string]any{"case_id": float64(12), "reason": "the wait ended"})
	answered := ev(31, 120, factoryd.EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(5), "action": factoryd.ActContinue})
	webhook := ev(32, 180, factoryd.EventQuestionAnswered, "anna", map[string]any{"comment": float64(77)})
	monAnswer := ev(33, 240, factoryd.EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(12), "action": factoryd.ActNote})
	another := ev(34, 300, factoryd.EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(6), "action": factoryd.ActContinue})
	closed := ev(35, 360, factoryd.EventCardClosed, "sebastian", nil)
	const waiting, running = "waiting-human", "running"
	newer := ev(36, 150, asked, factoryd.FactoryDecider, map[string]any{"question": "Which port?"})
	// a plan revision's two questions and its confirmation, asked in one
	// pass, and a later revision's question
	plan := func(id int64, sec int, question string, revision, index int) kernel.Event {
		return ev(id, sec, asked, factoryd.FactoryDecider, map[string]any{"question": question, "revision": float64(revision), "index": float64(index)})
	}
	confirm := plan(42, 400, "Confirm the plan?", 2, 3)
	confirm.Detail["kind"] = factoryd.QuestionConfirmation
	revision := []kernel.Event{confirm, plan(41, 400, "Which cache?", 2, 2), plan(40, 400, "Which DB?", 2, 1)}
	later := plan(43, 500, "Which DB now?", 3, 1)
	planRow := func(question string) factoryd.ChatMessage {
		return factoryd.ChatMessage{ID: 41, At: at.Add(405 * time.Second), Kind: factoryd.MessageEscalation, BirthKind: asked, TaskID: "t-e",
			Content: "#13 needs you: " + question}
	}
	issueAsk := ev(44, 600, asked, factoryd.FactoryDecider, map[string]any{"question": "This card ended, and its issue is still open. Close the issue?",
		"case_id": float64(14), "case_kind": monitor, "flag": "issue_open_after_end"})
	issueRow := factoryd.ChatMessage{At: issueAsk.At, Kind: factoryd.MessageEscalation, BirthKind: asked}
	issueClosed := ev(45, 700, factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider, map[string]any{"case_id": float64(14), "reason": "the issue is closed"})
	planAnswer := ev(46, 450, factoryd.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": float64(2), "index": float64(1), "answer": "postgres"})
	open := factoryd.PokeSettle{Open: true}
	by := func(e kernel.Event, word string) factoryd.PokeSettle {
		return factoryd.PokeSettle{Word: word, By: e.Actor, At: e.At, Event: e}
	}
	for _, tt := range []struct {
		name   string
		m      factoryd.ChatMessage
		events []kernel.Event
		status string
		want   factoryd.PokeSettle
	}{
		{"the monitor's withdrawal settles its ask", mon, []kernel.Event{withdrawn, monAsk, ownAsk}, waiting, by(withdrawn, "withdrawn")},
		{"and leaves the card's own open", own, []kernel.Event{withdrawn, monAsk, ownAsk}, waiting, open},
		{"an answer naming the card's own case settles its ask", own, []kernel.Event{answered, monAsk, ownAsk}, waiting, by(answered, "answered")},
		{"and leaves the monitor's open on a card that runs", mon, []kernel.Event{answered, monAsk, ownAsk}, running, open},
		{"an answer naming the monitor's case settles its ask", mon, []kernel.Event{monAnswer, answered, monAsk, ownAsk}, running, by(monAnswer, "answered")},
		{"an answer between the ask and its row settles it", mon, []kernel.Event{early, monAsk, ownAsk}, running, by(early, "answered")},
		{"an answer naming no case leaves the monitor's ask open", mon, []kernel.Event{webhook, closed, monAsk, ownAsk}, running, open},
		{"an own ask naming its case settles on an answer naming none", own, []kernel.Event{webhook, withdrawn, monAsk, ownAsk5}, waiting, by(webhook, "answered")},
		{"and not on one naming another case", own, []kernel.Event{another, monAnswer, monAsk, ownAsk5}, waiting, open},
		{"a row with no words finds its birth by its time", factoryd.ChatMessage{At: monAsk.At, Kind: factoryd.MessageEscalation, BirthKind: asked},
			[]kernel.Event{withdrawn, monAsk, ownAsk}, running, by(withdrawn, "withdrawn")},
		{"a card with one ask and no case ids settles as before", own, []kernel.Event{webhook, ownAsk}, waiting, by(webhook, "answered")},
		{"and moves on with its card", own, []kernel.Event{ownAsk}, running, factoryd.PokeSettle{Word: "moved on", At: own.At}},
		{"a newer ask of the card's own moves its row on", own, []kernel.Event{newer, monAsk, ownAsk5}, waiting, factoryd.PokeSettle{Word: "moved on", At: newer.At}},
		{"an answer before the newer ask settles it first", own, []kernel.Event{newer, answered, monAsk, ownAsk}, waiting, by(answered, "answered")},
		{"a newer ask of the card's own leaves the monitor's open", mon, []kernel.Event{newer, monAsk, ownAsk}, waiting, open},
		{"a monitor's ask moves on when its card ended", mon, []kernel.Event{monAsk, ownAsk}, "done", factoryd.PokeSettle{Word: "moved on", At: mon.At}},
		{"a plan's first question stays open past its revision's other asks", planRow("Which DB?"), revision, waiting, open},
		{"and its second", planRow("Which cache?"), revision, waiting, open},
		{"and its confirmation", planRow("Confirm the plan?"), revision, waiting, open},
		{"a later revision moves its first question on", planRow("Which DB?"), append([]kernel.Event{later}, revision...), waiting,
			factoryd.PokeSettle{Word: "moved on", At: later.At}},
		{"and its confirmation moves on", planRow("Confirm the plan?"), append([]kernel.Event{later}, revision...), waiting, factoryd.PokeSettle{Word: "moved on", At: later.At}},
		{"the question's answer settles its row", planRow("Which DB?"), append([]kernel.Event{planAnswer}, revision...), waiting, by(planAnswer, "answered")},
		{"and not its sibling's", planRow("Which cache?"), append([]kernel.Event{planAnswer}, revision...), waiting, open},
		{"nor its confirmation's", planRow("Confirm the plan?"), append([]kernel.Event{planAnswer}, revision...), waiting, open},
		{"a plan answer leaves the card's own ask open", own, append(append(slices.Clone(revision), ownAsk), planAnswer), waiting, open},
		{"a plan question leaves the card's own ask open", own, append(slices.Clone(revision), ownAsk), waiting, open},
		{"the ask of an ended card's open issue stays open", issueRow, []kernel.Event{issueAsk}, "done", open},
		{"until a row names its case", issueRow, []kernel.Event{issueClosed, issueAsk}, "done", by(issueClosed, "withdrawn")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := factoryd.SettleOf(tt.m, tt.events, tt.status, false); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("SettleOf =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}
