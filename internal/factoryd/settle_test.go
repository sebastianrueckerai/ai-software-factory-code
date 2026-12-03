package factoryd

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

// The settle rule's table (the notification-settling concept): the first
// settling event at or after an ask row settles it with its word, actor and
// time, the wait guard settles it as moved on, a newer request supersedes an
// approval but not a question, and a repeat's bumped clock sets a re-asked
// row open again.
func TestSettleOf(t *testing.T) {
	at := time.Date(2026, 10, 17, 14, 0, 0, 0, time.UTC)
	ask := ChatMessage{ID: 10, At: at, Kind: MessageEscalation, TaskID: "t-e", Content: "#13 needs you: Use a replica?"}
	approval := ChatMessage{ID: 10, At: at, Kind: MessageEscalation, TaskID: "t-m", BirthKind: EventApprovalRequested}
	ev := func(id int64, min int, kind, actor string) Event {
		return Event{ID: id, At: at.Add(time.Duration(min) * time.Minute), Kind: kind, Actor: actor}
	}
	open := PokeSettle{Open: true}
	for _, tt := range []struct {
		name                 string
		m                    ChatMessage
		events               []Event
		cardWaits, apprWaits bool
		want                 PokeSettle
	}{
		{"an open question", ask, nil, true, false, open},
		{"a newer request leaves the question open", ask, []Event{ev(12, 1, EventApprovalRequested, FactoryDecider)}, true, true, open},
		{"an answered question", ask, []Event{ev(12, 1, EventQuestionAnswered, "sebastian")}, true, false,
			PokeSettle{Word: "answered", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, EventQuestionAnswered, "sebastian")}},
		{"an answer before the row settles nothing", ask, []Event{ev(5, -1, EventQuestionAnswered, "bob")}, true, false, open},
		{"an answer on the row's own minute settles", ask, []Event{ev(7, 0, EventQuestionAnswered, "bob")}, false, false,
			PokeSettle{Word: "answered", By: "bob", At: at, Event: ev(7, 0, EventQuestionAnswered, "bob")}},
		{"a withdrawn question", ask, []Event{ev(12, 1, EventQuestionWithdrawn, FactoryDecider)}, false, false,
			PokeSettle{Word: "withdrawn", By: FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, EventQuestionWithdrawn, FactoryDecider)}},
		{"an answer on another venue", ask, []Event{ev(12, 1, EventCardClosed, "sebastian")}, false, false,
			PokeSettle{Word: "answered", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, EventCardClosed, "sebastian")}},
		{"a granted session", ask, []Event{ev(12, 1, EventSessionGranted, FactoryDecider)}, false, false,
			PokeSettle{Word: "answered", By: FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, EventSessionGranted, FactoryDecider)}},
		{"a task ended", ask, []Event{ev(12, 1, EventTaskEnded, FactoryDecider)}, false, false,
			PokeSettle{Word: "moved on", By: FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, EventTaskEnded, FactoryDecider)}},
		{"the wait guard moves a row on", ask, []Event{ev(11, 1, EventCardRetried, "the agent")}, false, false,
			PokeSettle{Word: "moved on", At: at.Add(time.Minute)}},
		{"the wait guard with no event at all", ask, nil, false, false, PokeSettle{Word: "moved on", At: at}},
		{"the first settling event wins", ask, []Event{ev(14, 2, EventMergeApproved, "sebastian"), ev(12, 1, EventQuestionAnswered, "bob")}, false, false,
			PokeSettle{Word: "answered", By: "bob", At: at.Add(time.Minute), Event: ev(12, 1, EventQuestionAnswered, "bob")}},
		{"a tie reads the smaller id first", ask, []Event{ev(13, 1, EventQuestionAnswered, "bob"), ev(12, 1, EventMergeDenied, "sebastian")}, false, false,
			PokeSettle{Word: "rejected", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, EventMergeDenied, "sebastian")}},
		{"a bumped row asks again", ChatMessage{ID: 10, At: at.Add(3 * time.Minute), Kind: MessageEscalation, TaskID: "t-e", Repeats: 1},
			[]Event{ev(12, 1, EventQuestionAnswered, "bob")}, true, false, open},
		{"an open approval on its pending request", approval, nil, false, true, open},
		{"an approval whose request is gone moved on", approval, nil, false, false, PokeSettle{Word: "moved on", At: at}},
		{"a poke on a card that waits", ChatMessage{ID: 11, At: at, Kind: MessagePoke, TaskID: "t-w", BirthKind: EventRoutineRan}, nil, true, false, open},
		{"a poke on a card that moved on", ChatMessage{ID: 11, At: at, Kind: MessagePoke, TaskID: "t-w", BirthKind: EventRoutineRan}, nil, false, false, PokeSettle{Word: "moved on", At: at}},
		{"an approved merge", approval, []Event{ev(12, 1, EventMergeApproved, "sebastian")}, false, true,
			PokeSettle{Word: "approved", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, EventMergeApproved, "sebastian")}},
		{"a denied merge", approval, []Event{ev(12, 1, EventMergeDenied, "sebastian")}, false, true,
			PokeSettle{Word: "rejected", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, EventMergeDenied, "sebastian")}},
		{"plan changes requested", approval, []Event{ev(12, 1, EventPlanChangesRequested, "sebastian")}, false, true,
			PokeSettle{Word: "rejected", By: "sebastian", At: at.Add(time.Minute), Event: ev(12, 1, EventPlanChangesRequested, "sebastian")}},
		{"a superseding request", approval, []Event{ev(12, 1, EventApprovalRequested, FactoryDecider)}, false, true,
			PokeSettle{Word: "superseded", By: FactoryDecider, At: at.Add(time.Minute), Event: ev(12, 1, EventApprovalRequested, FactoryDecider)}},
		{"a question answered leaves an approval open", approval, []Event{ev(12, 1, EventQuestionAnswered, "sebastian")}, false, true, open},
		{"a granted session leaves an approval open", approval, []Event{ev(12, 1, EventSessionGranted, FactoryDecider)}, false, true, open},
		{"a card closed on another venue leaves an approval open", approval, []Event{ev(12, 1, EventCardClosed, "sebastian")}, false, true, open},
		{"a withdrawn question leaves an approval open", approval, []Event{ev(12, 1, EventQuestionWithdrawn, FactoryDecider)}, false, true, open},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status := "running"
			if tt.cardWaits {
				status = "waiting-human"
			}
			got := SettleOf(tt.m, tt.events, status, tt.apprWaits)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("settleOf =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
	family := func(name string, m ChatMessage, want string) {
		t.Helper()
		if got := AskFamily(m); got != want {
			t.Fatalf("%s: AskFamily = %q, want %q", name, got, want)
		}
	}
	family("an escalation's family is a question whatever the join found", ask, "question")
	family("an approval row's family", approval, "approval")
	family("a poke-kind row takes its family from the event",
		ChatMessage{Kind: MessagePoke, BirthKind: EventQuestionAsked}, "question")
	family("an inform's family", ChatMessage{Kind: MessagePoke, BirthKind: EventTaskEnded}, "")
	family("a row with no birth kind is an inform", ChatMessage{Kind: MessagePoke}, "")
}

// An ask row settles on what ends its case, as the events writer routes
// it: its birth, the question_asked row the Poker wrote it from, names the
// case. The card's own ask settles on a row naming its case or none, and
// one that names no case on any row but a monitor case's. Its next ask
// moves it on, as askAnswer reads it: a plan question's a later
// revision's, any other a newer ask of the card's own. A monitor's ask
// settles on a row naming its case alone and stays open while the case
// lives, until its card ends, except the one that asks the ended card's
// issue closed. Two asks written in one pass each find their own birth by
// their words.
func TestSettleOfByCase(t *testing.T) {
	at := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	ev := func(id int64, sec int, kind, actor string, detail map[string]any) Event {
		return Event{ID: id, At: at.Add(time.Duration(sec) * time.Second), Kind: kind, Actor: actor, TaskID: "t-e", Detail: detail}
	}
	const flagged = "This card's run has not moved or answered for more than 30 minutes. Rescue the work into a new card?"
	ownAsk := ev(20, 0, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Use a replica?"})
	ownAsk5 := ev(20, 0, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Use a replica?", "case_id": float64(5)})
	monAsk := ev(21, 1, EventQuestionAsked, FactoryDecider, map[string]any{"question": flagged, "case_id": float64(12), "case_kind": string(CaseMonitorFlag)})
	row := func(question string) ChatMessage {
		return ChatMessage{ID: 40, At: at.Add(3 * time.Second), Kind: MessageEscalation, BirthKind: EventQuestionAsked, TaskID: "t-e",
			Content: "#13 needs you: " + question}
	}
	own, mon := row("Use a replica?"), row(flagged)
	early := ev(29, 2, EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(12), "action": ActNote})
	withdrawn := ev(30, 60, EventQuestionWithdrawn, FactoryDecider, map[string]any{"case_id": float64(12), "reason": "the wait ended"})
	answered := ev(31, 120, EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(5), "action": ActContinue})
	webhook := ev(32, 180, EventQuestionAnswered, "anna", map[string]any{"comment": float64(77)})
	monAnswer := ev(33, 240, EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(12), "action": ActNote})
	another := ev(34, 300, EventQuestionAnswered, "sebastian", map[string]any{"case_id": float64(6), "action": ActContinue})
	closed := ev(35, 360, EventCardClosed, "sebastian", nil)
	const waiting, running = "waiting-human", "running"
	newer := ev(36, 150, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Which port?"})
	// a plan revision's two questions and its confirmation, asked in one
	// pass, and a later revision's question
	plan := func(id int64, sec int, question string, revision, index int) Event {
		return ev(id, sec, EventQuestionAsked, FactoryDecider, map[string]any{"question": question, "revision": float64(revision), "index": float64(index)})
	}
	confirm := plan(42, 400, "Confirm the plan?", 2, 3)
	confirm.Detail["kind"] = QuestionConfirmation
	revision := []Event{confirm, plan(41, 400, "Which cache?", 2, 2), plan(40, 400, "Which DB?", 2, 1)}
	later := plan(43, 500, "Which DB now?", 3, 1)
	planRow := func(question string) ChatMessage {
		return ChatMessage{ID: 41, At: at.Add(405 * time.Second), Kind: MessageEscalation, BirthKind: EventQuestionAsked, TaskID: "t-e",
			Content: "#13 needs you: " + question}
	}
	// the monitor's ask on an ended card whose issue is open
	issueAsk := ev(44, 600, EventQuestionAsked, FactoryDecider, map[string]any{"question": "This card ended, and its issue is still open. Close the issue?",
		"case_id": float64(14), "case_kind": string(CaseMonitorFlag), "flag": "issue_open_after_end"})
	issueRow := ChatMessage{At: issueAsk.At, Kind: MessageEscalation, BirthKind: EventQuestionAsked}
	issueClosed := ev(45, 700, EventQuestionWithdrawn, FactoryDecider, map[string]any{"case_id": float64(14), "reason": "the issue is closed"})
	// the console's answer to the revision's first question
	planAnswer := ev(46, 450, EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": float64(2), "index": float64(1), "answer": "postgres"})
	open := PokeSettle{Open: true}
	by := func(e Event, word string) PokeSettle { return PokeSettle{Word: word, By: e.Actor, At: e.At, Event: e} }
	for _, tt := range []struct {
		name   string
		m      ChatMessage
		events []Event
		status string
		want   PokeSettle
	}{
		{"the monitor's withdrawal settles its ask", mon, []Event{withdrawn, monAsk, ownAsk}, waiting, by(withdrawn, "withdrawn")},
		{"and leaves the card's own open", own, []Event{withdrawn, monAsk, ownAsk}, waiting, open},
		{"an answer naming the card's own case settles its ask", own, []Event{answered, monAsk, ownAsk}, waiting, by(answered, "answered")},
		{"and leaves the monitor's open on a card that runs", mon, []Event{answered, monAsk, ownAsk}, running, open},
		{"an answer naming the monitor's case settles its ask", mon, []Event{monAnswer, answered, monAsk, ownAsk}, running, by(monAnswer, "answered")},
		{"an answer between the ask and its row settles it", mon, []Event{early, monAsk, ownAsk}, running, by(early, "answered")},
		{"an answer naming no case leaves the monitor's ask open", mon, []Event{webhook, closed, monAsk, ownAsk}, running, open},
		{"an own ask naming its case settles on an answer naming none", own, []Event{webhook, withdrawn, monAsk, ownAsk5}, waiting, by(webhook, "answered")},
		{"and not on one naming another case", own, []Event{another, monAnswer, monAsk, ownAsk5}, waiting, open},
		{"a row with no words finds its birth by its time", ChatMessage{At: monAsk.At, Kind: MessageEscalation, BirthKind: EventQuestionAsked},
			[]Event{withdrawn, monAsk, ownAsk}, running, by(withdrawn, "withdrawn")},
		{"a card with one ask and no case ids settles as before", own, []Event{webhook, ownAsk}, waiting, by(webhook, "answered")},
		{"and moves on with its card", own, []Event{ownAsk}, running, PokeSettle{Word: "moved on", At: own.At}},
		{"a newer ask of the card's own moves its row on", own, []Event{newer, monAsk, ownAsk5}, waiting, PokeSettle{Word: "moved on", At: newer.At}},
		{"an answer before the newer ask settles it first", own, []Event{newer, answered, monAsk, ownAsk}, waiting, by(answered, "answered")},
		{"a newer ask of the card's own leaves the monitor's open", mon, []Event{newer, monAsk, ownAsk}, waiting, open},
		{"a monitor's ask moves on when its card ended", mon, []Event{monAsk, ownAsk}, "done", PokeSettle{Word: "moved on", At: mon.At}},
		{"a plan's first question stays open past its revision's other asks", planRow("Which DB?"), revision, waiting, open},
		{"and its second", planRow("Which cache?"), revision, waiting, open},
		{"and its confirmation", planRow("Confirm the plan?"), revision, waiting, open},
		{"a later revision moves its first question on", planRow("Which DB?"), append([]Event{later}, revision...), waiting,
			PokeSettle{Word: "moved on", At: later.At}},
		{"and its confirmation", planRow("Confirm the plan?"), append([]Event{later}, revision...), waiting, PokeSettle{Word: "moved on", At: later.At}},
		{"the question's answer settles its row", planRow("Which DB?"), append([]Event{planAnswer}, revision...), waiting, by(planAnswer, "answered")},
		{"and not its sibling's", planRow("Which cache?"), append([]Event{planAnswer}, revision...), waiting, open},
		{"nor its confirmation's", planRow("Confirm the plan?"), append([]Event{planAnswer}, revision...), waiting, open},
		{"a plan answer leaves the card's own ask open", own, append(append(slices.Clone(revision), ownAsk), planAnswer), waiting, open},
		{"a plan question leaves the card's own ask open", own, append(slices.Clone(revision), ownAsk), waiting, open},
		{"the ask of an ended card's open issue stays open", issueRow, []Event{issueAsk}, "done", open},
		{"until a row names its case", issueRow, []Event{issueClosed, issueAsk}, "done", by(issueClosed, "withdrawn")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := SettleOf(tt.m, tt.events, tt.status, false); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("SettleOf =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

// A plan's ask on its failed card sits beside the plan at rest: the plan
// card is done, and the ask stays open until a row names its case.
func TestAPlansWaitAskStaysOpenUntilItsCaseEnds(t *testing.T) {
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	const question = "A dependency failed: #5 (links-api), card t-a, ended failed with no replacement"
	birth := Event{ID: 1, Kind: EventQuestionAsked, TaskID: "t-plan", At: at, Actor: FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(7), "case_kind": string(CaseDependencyFailed)}}
	m := ChatMessage{Kind: MessageEscalation, BirthKind: EventQuestionAsked, TaskID: "t-plan", At: at.Add(time.Second), Content: "#1 needs you: " + question}
	if s := SettleOf(m, []Event{birth}, "done", false); !s.Open {
		t.Fatalf("the ask on the done plan = %+v, want it open", s)
	}
	withdrawn := Event{ID: 2, Kind: EventQuestionWithdrawn, TaskID: "t-plan", At: at.Add(time.Hour), Actor: FactoryDecider,
		Detail: map[string]any{"case_id": float64(7), "case_kind": string(CaseDependencyFailed), "reason": "the plan no longer waits on that card"}}
	if s := SettleOf(m, []Event{birth, withdrawn}, "done", false); s.Open || s.Word != "withdrawn" {
		t.Fatalf("the ask after its case ended = %+v, want it withdrawn", s)
	}
	// a direct card's own dependency ask holds no case of the plan's: the
	// card that moved on says so, and one that ended has its task_ended row
	direct := Event{ID: 1, Kind: EventQuestionAsked, TaskID: "t-c", At: at, Actor: FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(8), "case_kind": string(CaseDependencyFailed)}}
	dm := ChatMessage{Kind: MessageEscalation, BirthKind: EventQuestionAsked, TaskID: "t-c", At: at.Add(time.Second), Content: "#9 needs you: " + question}
	if s := SettleOf(dm, []Event{direct}, "running", false); s.Open || s.Word != "moved on" {
		t.Fatalf("the direct card's ask while it runs = %+v, want it moved on", s)
	}
	if s := SettleOf(dm, []Event{direct}, "waiting-deps", false); s.Open || s.Word != "moved on" {
		t.Fatalf("the direct card's ask on its wait = %+v, want it moved on", s)
	}
}

// A card's message holds its ask's why, not its question (askMessage):
// the row finds its own ask by that why, though a monitor's ask on the
// same card came after it, and stays open on its case while the card
// runs, until a row names that case.
func TestAMessageFindsItsAskByItsWhy(t *testing.T) {
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	flag := Event{ID: 1, Kind: EventQuestionAsked, TaskID: "t-1", At: at, Actor: FactoryDecider,
		Detail: map[string]any{"question": "Close the card's issue?", "why": "the card ended while its issue stays open", "case_id": float64(7),
			"case_kind": string(CaseMonitorFlag), "flag": "issue_open_after_end"}}
	own := Event{ID: 2, Kind: EventQuestionAsked, TaskID: "t-1", At: at, Actor: FactoryDecider,
		Detail: map[string]any{"question": "Allow more sessions?", "why": "its work is not done, and it has no session left", "case_id": float64(8)}}
	m, ok := PokeOf(flag, Task{ID: "t-1", IssueNumber: 4}, Task{})
	if !ok || m.Content != "#4 needs you. The card ended while its issue stays open." {
		t.Fatalf("the flag's message = %q, %v", m.Content, ok)
	}
	m.At = at.Add(time.Second)
	if s := SettleOf(m, []Event{flag, own}, "running", false); !s.Open {
		t.Fatalf("the flag's message while the card runs = %+v, want it open on its case", s)
	}
}

// TestReasonLineNamesTheFactorysAnswerAndItsWithdrawal: the factory's
// close of a card or a plan withdraws the ask, while an ask the factory
// answers, a rung-0 press or a plan question's confirmation, reads as
// answered by the factory. The lead is the line without its time, which a
// screen shows in the reader's zone.
func TestReasonLineNamesTheFactorysAnswerAndItsWithdrawal(t *testing.T) {
	at := time.Date(2026, 10, 11, 9, 30, 0, 0, time.UTC)
	settle := func(kind, by string) PokeSettle {
		return PokeSettle{Word: SettleWord(kind), By: by, At: at, Event: Event{Kind: kind, Actor: by}}
	}
	const reason = "the month cap's count was reset at 07:30 UTC by sebastian"
	withReason := settle(EventQuestionWithdrawn, FactoryDecider)
	withReason.Event.Detail = map[string]any{"reason": reason}
	for _, c := range []struct {
		s          PokeSettle
		lead, want string
	}{
		{withReason, "withdrawn: " + reason, "withdrawn: " + reason + " · 09:30"},
		{settle(EventCardClosed, FactoryDecider), "withdrawn", "withdrawn · 09:30"},
		{settle(EventPlanClosed, FactoryDecider), "withdrawn", "withdrawn · 09:30"},
		{settle(EventQuestionWithdrawn, FactoryDecider), "withdrawn", "withdrawn · 09:30"},
		{settle(EventQuestionAnswered, FactoryDecider), "answered by the factory", "answered by the factory · 09:30"},
		{settle(EventPlanQuestionAnswered, FactoryDecider), "answered by the factory", "answered by the factory · 09:30"},
		{settle(EventTaskEnded, FactoryDecider), "moved on", "moved on · 09:30"},
		{settle(EventCardClosed, "sebastian"), "answered by sebastian", "answered by sebastian · 09:30"},
		{settle(EventQuestionAnswered, ChatUser), "answered by the factory agent", "answered by the factory agent · 09:30"},
	} {
		if got := ReasonLead(c.s); got != c.lead {
			t.Errorf("ReasonLead(%s by %s) = %q, want %q", c.s.Event.Kind, c.s.By, got, c.lead)
		}
		if got := ReasonLine(c.s); got != c.want {
			t.Errorf("ReasonLine(%s by %s) = %q, want %q", c.s.Event.Kind, c.s.By, got, c.want)
		}
	}
}

// A settled row's line says its time in UTC with no zone named, in winter
// and in summer alike; a reason with no time stands alone.
func TestSettleLineSaysTheTimeInUTC(t *testing.T) {
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 1, 15, 23, 30, 0, 0, time.FixedZone("CET", 3600)), "answered by sebastian · 22:30"},
		{time.Date(2026, 7, 1, 0, 15, 0, 0, time.FixedZone("CEST", 2*3600)), "answered by sebastian · 22:15"},
		{time.Time{}, "answered by sebastian"},
	} {
		if got := SettleLine("answered by sebastian", c.at); got != c.want {
			t.Errorf("SettleLine at %s = %q, want %q", c.at, got, c.want)
		}
	}
}

// A plan's criteria case faces the human on the done plan: its ask row
// waits as an approval row does, open while its request pends, and moved
// on once the request is decided.
func TestACriteriaFaceStaysOpenWhileItsRequestPends(t *testing.T) {
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	const question = "criteria not met once every card of the plan ended: c1, c3"
	birth := Event{ID: 1, Kind: EventQuestionAsked, TaskID: "t-plan", At: at, Actor: FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(7), "case_kind": string(CasePlanCriteria)}}
	m := ChatMessage{Kind: MessageEscalation, BirthKind: EventQuestionAsked, TaskID: "t-plan", At: at.Add(time.Second), Content: "#1 needs you: " + question}
	if s := SettleOf(m, []Event{birth}, "done", true); !s.Open {
		t.Fatalf("the face on the done plan, its request pending = %+v, want it open", s)
	}
	if s := SettleOf(m, []Event{birth}, "done", false); s.Open || s.Word != "moved on" {
		t.Fatalf("the face once its request is decided = %+v, want it moved on", s)
	}
}

// A merge case faces the human beside the card's run, the card in review:
// its ask row waits as the request's own row did, open while the request
// pends, settled approved by the human's approve, and moved on once the
// request is decided another way.
func TestAMergeFaceStaysOpenWhileItsRequestPends(t *testing.T) {
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	const question = "Merge PR #9, standard risk."
	birth := Event{ID: 1, Kind: EventQuestionAsked, TaskID: "t-1", At: at, Actor: FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(7), "case_kind": string(CaseMergeApproval)}}
	m := ChatMessage{Kind: MessageEscalation, BirthKind: EventQuestionAsked, TaskID: "t-1", At: at.Add(time.Second), Content: "#12 needs you: " + question}
	if s := SettleOf(m, []Event{birth}, "in-review", true); !s.Open {
		t.Fatalf("the face on the card in review, its request pending = %+v, want it open", s)
	}
	approved := Event{ID: 2, Kind: EventMergeApproved, TaskID: "t-1", At: at.Add(time.Minute), Actor: "sebastian", Detail: map[string]any{"pr": float64(9)}}
	if s := SettleOf(m, []Event{birth, approved}, "in-review", false); s.Open || s.Word != "approved" || s.By != "sebastian" {
		t.Fatalf("the face after the human's approve = %+v, want it approved by sebastian", s)
	}
	if s := SettleOf(m, []Event{birth}, "in-review", false); s.Open || s.Word != "moved on" {
		t.Fatalf("the face once its request is decided = %+v, want it moved on", s)
	}
}

// An ask read outside its thread stands open by AskOpen's rule: the
// human's first press or words or the next ask settles it, whichever came
// first, whether the ask binds a call or not.
func TestChatAskOpenAndSettle(t *testing.T) {
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	ask := ChatMessage{ID: 7, Kind: MessageAsk, At: at}
	bound := ChatMessage{ID: 7, Kind: MessageAsk, At: at, Proposal: "ask-7"}
	for _, c := range []struct {
		name string
		a    ChatAsk
		want PokeSettle
	}{
		{"nothing after it", ChatAsk{ChatMessage: ask}, PokeSettle{Open: true}},
		{"a bound ask with words after it", ChatAsk{ChatMessage: bound, Pressed: at.Add(time.Minute)}, PokeSettle{Word: "answered", By: "anna", At: at.Add(time.Minute)}},
		{"the human's press", ChatAsk{ChatMessage: ask, Pressed: at.Add(time.Hour)}, PokeSettle{Word: "answered", By: "anna", At: at.Add(time.Hour)}},
		{"the next ask", ChatAsk{ChatMessage: ask, Superseded: at.Add(time.Minute)}, PokeSettle{Word: "superseded", At: at.Add(time.Minute)}},
		{"the press before the next ask", ChatAsk{ChatMessage: ask, Pressed: at.Add(time.Minute), Superseded: at.Add(2 * time.Minute)}, PokeSettle{Word: "answered", By: "anna", At: at.Add(time.Minute)}},
		{"the next ask before the press", ChatAsk{ChatMessage: ask, Pressed: at.Add(2 * time.Minute), Superseded: at.Add(time.Minute)}, PokeSettle{Word: "superseded", At: at.Add(time.Minute)}},
	} {
		if got := c.a.Settle("anna"); !reflect.DeepEqual(got, c.want) || got.Open != c.a.Open() {
			t.Errorf("%s: Settle = %+v, Open %v, want %+v", c.name, got, c.a.Open(), c.want)
		}
	}
}

// An ask in its thread stands open until a later row closes it: the
// human's press or typed words, or a later ask. A bound ask follows the
// same rule as an unbound one. A wake's row, the agent's row, a poke and
// an escalation close nothing.
func TestAskOpenInItsThread(t *testing.T) {
	ask := ChatMessage{ID: 1, Role: "assistant", Kind: MessageAsk, Proposal: "ask-1"}
	wake := ChatMessage{ID: 2, Role: "user", BirthKind: "wake_timer"}
	agent := ChatMessage{ID: 3, Role: "assistant", Content: "Waiting."}
	poke := ChatMessage{ID: 4, Role: "assistant", Kind: MessagePoke, TaskID: "t-1"}
	words := ChatMessage{ID: 5, Role: "user", Content: "close it, do it now"}
	later := ChatMessage{ID: 6, Role: "assistant", Kind: MessageAsk}
	for _, c := range []struct {
		name   string
		msgs   []ChatMessage
		closer int64
	}{
		{"nothing after it", []ChatMessage{ask}, 0},
		{"a wake, the agent and a poke after it", []ChatMessage{ask, wake, agent, poke}, 0},
		{"the human's words after it", []ChatMessage{ask, wake, words, later}, 5},
		{"a later ask", []ChatMessage{ask, agent, later, words}, 6},
	} {
		n, closed := AskCloser(c.msgs, 0)
		if AskOpen(c.msgs, 0) == closed || n.ID != c.closer {
			t.Errorf("%s: AskCloser = %d, %v, AskOpen %v; want row %d", c.name, n.ID, closed, AskOpen(c.msgs, 0), c.closer)
		}
	}
	msgs := []ChatMessage{ask, words, later, wake}
	if got := OpenAsks(msgs); len(got) != 1 || got[0].ID != 6 {
		t.Fatalf("OpenAsks = %+v, want row 6", got)
	}
}
