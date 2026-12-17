package messenger_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// The settle rule, which the console's rows and the sender's copies both
// read: an ask row settles on the first event after it that ends its own ask,
// its own case or its own approval, and moves on once its card stops waiting.
// The asks of one card settle apart: a monitor's flag, the card's own ask and
// each question of a plan revision.
func TestAnAskRowSettlesOnTheFirstEventThatEndsItsOwnAsk(t *testing.T) {
	at := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	ev := func(id int64, sec int, kind, actor string, detail map[string]any) kernel.Event {
		return kernel.Event{ID: id, At: at.Add(time.Duration(sec) * time.Second), Kind: kind, Actor: actor, TaskID: "t-e", Detail: detail}
	}
	asked := kernel.EventQuestionAsked
	monitor := string(casekinds.CaseMonitorFlag)
	const flagged = "This card's run has not moved for more than 30 minutes. Rescue the work into a new card?"
	ownAsk := ev(20, 0, asked, kernel.FactoryDecider, map[string]any{"question": "Use a replica?", "case_id": float64(5)})
	monAsk := ev(21, 1, asked, kernel.FactoryDecider, map[string]any{"question": flagged, "case_id": float64(12), "case_kind": monitor})
	row := func(question string) messenger.ChatMessage {
		return messenger.ChatMessage{ID: 40, At: at.Add(3 * time.Second), Kind: messenger.MessageEscalation, BirthKind: asked, TaskID: "t-e",
			Content: "#13 needs you: " + question}
	}
	own, mon := row("Use a replica?"), row(flagged)
	approval := messenger.ChatMessage{ID: 41, At: at.Add(3 * time.Second), Kind: messenger.MessageEscalation, TaskID: "t-e", BirthKind: kernel.EventApprovalRequested}

	before := ev(10, -60, kernel.EventQuestionAnswered, "bob", map[string]any{"case_id": float64(5)})
	answered := ev(31, 120, kernel.EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(5), "action": factoryd.ActContinue})
	laterAnswer := ev(32, 180, kernel.EventQuestionAnswered, "anna", map[string]any{"case_id": float64(5)})
	withdrawn := ev(30, 60, kernel.EventQuestionWithdrawn, kernel.FactoryDecider, map[string]any{"case_id": float64(12), "reason": "the wait ended"})
	ended := ev(33, 240, kernel.EventTaskEnded, kernel.FactoryDecider, nil)
	approved := ev(34, 60, kernel.EventMergeApproved, "sebastian", nil)
	superseding := ev(35, 60, kernel.EventApprovalRequested, kernel.FactoryDecider, nil)

	plan := func(id int64, sec int, question string, revision, index int) kernel.Event {
		return ev(id, sec, asked, kernel.FactoryDecider, map[string]any{"question": question, "revision": float64(revision), "index": float64(index)})
	}
	revision := []kernel.Event{plan(41, 400, "Which cache?", 2, 2), plan(40, 400, "Which DB?", 2, 1)}
	later := plan(43, 500, "Which DB now?", 3, 1)
	planRow := func(question string) messenger.ChatMessage {
		return messenger.ChatMessage{ID: 41, At: at.Add(405 * time.Second), Kind: messenger.MessageEscalation, BirthKind: asked, TaskID: "t-e",
			Content: "#13 needs you: " + question}
	}
	planAnswer := ev(46, 450, kernel.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": float64(2), "index": float64(1), "answer": "postgres"})

	issueAsk := ev(44, 600, asked, kernel.FactoryDecider, map[string]any{"question": "This card ended, and its issue is still open. Close the issue?",
		"case_id": float64(14), "case_kind": monitor, "flag": "issue_open_after_end"})
	issueRow := messenger.ChatMessage{At: issueAsk.At, Kind: messenger.MessageEscalation, BirthKind: asked}
	issueClosed := ev(45, 700, kernel.EventQuestionWithdrawn, kernel.FactoryDecider, map[string]any{"case_id": float64(14), "reason": "the issue is closed"})

	open := messenger.PokeSettle{Open: true}
	by := func(e kernel.Event, word string) messenger.PokeSettle {
		return messenger.PokeSettle{Word: word, By: e.Actor, At: e.At, Event: e}
	}
	const waiting, running = "waiting-human", "running"
	for _, tt := range []struct {
		name          string
		m             messenger.ChatMessage
		events        []kernel.Event
		status        string
		approvalWaits bool
		want          messenger.PokeSettle
	}{
		{"an open ask", own, []kernel.Event{ownAsk}, waiting, false, open},
		{"an answer before the row settles nothing", own, []kernel.Event{ownAsk, before}, waiting, false, open},
		{"the first answer settles it", own, []kernel.Event{laterAnswer, answered, ownAsk}, waiting, false, by(answered, "answered")},
		{"a card that stopped waiting moves it on", own, []kernel.Event{ownAsk}, running, false, messenger.PokeSettle{Word: "moved on", At: own.At}},
		{"its card's end moves it on", own, []kernel.Event{ended, ownAsk}, running, false, by(ended, "moved on")},
		{"the monitor's withdrawal settles the monitor's ask", mon, []kernel.Event{withdrawn, monAsk, ownAsk}, waiting, false, by(withdrawn, "withdrawn")},
		{"and leaves the card's own open", own, []kernel.Event{withdrawn, monAsk, ownAsk}, waiting, false, open},
		{"an answer to the card's own case leaves the monitor's open", mon, []kernel.Event{answered, monAsk, ownAsk}, running, false, open},
		{"a pending approval stays open", approval, nil, running, true, open},
		{"an approved merge", approval, []kernel.Event{approved}, running, true, by(approved, "approved")},
		{"a superseding request", approval, []kernel.Event{superseding}, running, true, by(superseding, "superseded")},
		{"an answered question leaves an approval open", approval, []kernel.Event{answered}, running, true, open},
		{"an approval whose request is gone moved on", approval, nil, running, false, messenger.PokeSettle{Word: "moved on", At: approval.At}},
		{"a plan question's answer settles its row", planRow("Which DB?"), append([]kernel.Event{planAnswer}, revision...), waiting, false, by(planAnswer, "answered")},
		{"and not its sibling's", planRow("Which cache?"), append([]kernel.Event{planAnswer}, revision...), waiting, false, open},
		{"a later revision moves a question on", planRow("Which DB?"), append([]kernel.Event{later}, revision...), waiting, false,
			messenger.PokeSettle{Word: "moved on", At: later.At}},
		{"an ended card's open issue stays asked", issueRow, []kernel.Event{issueAsk}, "done", false, open},
		{"until a row names its case", issueRow, []kernel.Event{issueClosed, issueAsk}, "done", false, by(issueClosed, "withdrawn")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := messenger.SettleOf(tt.m, tt.events, tt.status, tt.approvalWaits); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("SettleOf =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

// Only a human answers a chat row: their typed words, or their press of that
// row itself. A wake's row and the assistant's words answer nothing.
func TestOnlyAHumansTypedWordsOrOwnPressAnswerARow(t *testing.T) {
	m := messenger.ChatMessage{ID: 9, Kind: messenger.MessageAsk}
	for _, c := range []struct {
		name string
		n    messenger.ChatMessage
		want bool
	}{
		{"typed words", messenger.ChatMessage{Role: "user", Content: "yes"}, true},
		{"a press of the row itself", messenger.ChatMessage{Role: "user", Presses: 9}, true},
		{"a press of another row", messenger.ChatMessage{Role: "user", Presses: 8}, false},
		{"a wake's user row", messenger.ChatMessage{Role: "user", BirthKind: "wake_timer"}, false},
		{"the assistant's words", messenger.ChatMessage{Role: "assistant", Content: "yes"}, false},
	} {
		if got := messenger.Answers(c.n, m); got != c.want {
			t.Errorf("%s: Answers = %v, want %v", c.name, got, c.want)
		}
	}
}
