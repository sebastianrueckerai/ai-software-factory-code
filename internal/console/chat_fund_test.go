package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"golang.org/x/net/html"
)

// budgetReason is the gateway's refused_budget reason as it read live: the
// call it shrinks to the crumbs left fits no output token.
const budgetReason = "free headroom 0.04 EUR (task 0.038793 of 15.000000) fits 0 output tokens after a request of 117558 bytes " +
	"(measured 29390 prompt tokens), below the minimum call of 1024"

// crumbsChat files the project's chat task of this month with 14.96 of its
// 15 EUR spent, as the gateway leaves it: it shrinks every call to what is
// left, so the spend never reaches the budget.
func crumbsChat(t *testing.T, r *rig) factoryd.Task {
	t.Helper()
	task, err := r.chat.EnsureChatTask(t.Context(), "ai-software-factory-code", "sf/code", 15, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == task.ID {
			r.tasks.tasks[i].SpentEUR = 14.96
		}
	}
	r.tasks.mu.Unlock()
	task.SpentEUR = 14.96
	return task
}

// stoppedChat is crumbsChat with its stop recorded as the gateway's first
// refusal records it (askFund).
func stoppedChat(t *testing.T, r *rig) factoryd.Task {
	t.Helper()
	task := crumbsChat(t, r)
	r.c.askFund(t.Context(), factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, task)
	return task
}

// eventsOf are the rig's event rows of kind so far.
func eventsOf(r *rig, kind string) []factoryd.Event {
	var rows []factoryd.Event
	for _, e := range r.events.all() {
		if e.Kind == kind {
			rows = append(rows, e)
		}
	}
	return rows
}

// chatRead is GET path's answer to the member of ck.
func chatRead(t *testing.T, r *rig, ck *http.Cookie, path string) chatGetAnswer {
	t.Helper()
	rec := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
	var answer chatGetAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d %s: %v", path, rec.Code, rec.Body, err)
	}
	return answer
}

// stopOf is the budget event of a turn's stream that ended on a stop,
// whose events are the stop and done.
func stopOf(t *testing.T, events []string) (budgetEvent, map[string]json.RawMessage) {
	t.Helper()
	data, ok := strings.CutPrefix(events[0], "budget ")
	var got budgetEvent
	var keys map[string]json.RawMessage
	if len(events) != 2 || !ok || events[1] != "done {}" || json.Unmarshal([]byte(data), &got) != nil || json.Unmarshal([]byte(data), &keys) != nil {
		t.Fatalf("the stream = %q, want the stop's budget event and done", events)
	}
	return got, keys
}

// The gateway's refused_budget on a chat call with crumbs left (14.96 of
// 15 spent) ends the turn on a stop row of kind budget, its first line
// plain and the gateway's reason the next, and the stream carries the row
// with the fund state: the budget, the spend, the fund suggested (a spend
// of nothing over the week suggests the floor of 1) and the approver's
// right to fund. The first refusal records the stop once, the
// chat_budget_spent event on the month's chat task; the second, while the
// chat stands stopped, records none, and GET /chat offers the fund.
func TestChatBudgetStopIsARowAndOneAsk(t *testing.T) {
	r, _, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	task := crumbsChat(t, r)
	g.replies = [][]string{{refuseFor(policy.RefusedBudget, budgetReason)}, {refuseFor(policy.RefusedBudget, budgetReason)}}
	stop := "The judgment budget for " + time.Now().UTC().Format("January") +
		" is used up: 14.96 of 15.00 EUR spent, and the next call does not fit what is left.\n" + budgetReason
	fund := &chatBudget{BudgetEUR: 15, SpentEUR: 14.96, SuggestEUR: 1, CanFund: true}
	for _, message := range []string{"what is open?", "and now?"} {
		_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {message}})
		got, _ := stopOf(t, events)
		if got.Message.Kind != factoryd.MessageBudget || got.Message.BirthKind != factoryd.EventChatBudgetSpent || got.Message.Role != "assistant" ||
			got.Message.Content != stop || got.Message.ID == 0 || !reflect.DeepEqual(got.Budget, fund) {
			t.Fatalf("the stop of %q = %+v, budget %+v; want the row %q and the fund %+v", message, got.Message, got.Budget, stop, fund)
		}
	}
	asks := eventsOf(r, factoryd.EventChatBudgetSpent)
	if len(asks) != 1 || asks[0].Repository != "sf/code" || asks[0].TaskID != task.ID || asks[0].Actor != factoryd.FactoryDecider ||
		asks[0].Via != factoryd.ViaFactoryd || !reflect.DeepEqual(asks[0].Detail, map[string]any{"budget_eur": 15.0, "spent_eur": 14.96, "suggest_eur": 1.0}) {
		t.Fatalf("the stop's asks = %+v, want the first refusal's alone", asks)
	}
	answer := chatRead(t, r, ck, chatPath)
	var kinds []string
	for _, m := range answer.Messages {
		kinds = append(kinds, m.Role+" "+m.Kind)
		if m.Settled {
			t.Errorf("row %+v settled while the chat stands stopped", m)
		}
	}
	if !slices.Equal(kinds, []string{"user ", "assistant budget", "user ", "assistant budget"}) || !reflect.DeepEqual(answer.Budget, fund) {
		t.Fatalf("GET /chat: rows %q, budget %+v; want the two messages each with its stop, and the fund %+v", kinds, answer.Budget, fund)
	}
}

// The chat's stop states the spend the gateway counts: 9.50 settled and
// 0.40 held of 10.00 is 9.90 spent, on the stop row, in the fund state and
// in the recorded ask.
func TestChatBudgetNetsHolds(t *testing.T) {
	r, _, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	task, err := r.chat.EnsureChatTask(t.Context(), "ai-software-factory-code", "sf/code", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if k := &r.tasks.tasks[i]; k.ID == task.ID {
			k.SpentEUR, k.HeldEUR = 9.5, 0.4
		}
	}
	r.tasks.mu.Unlock()
	g.replies = [][]string{{refuseFor(policy.RefusedBudget, budgetReason)}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
	got, _ := stopOf(t, events)
	stop := "The judgment budget for " + time.Now().UTC().Format("January") +
		" is used up: 9.90 of 10.00 EUR spent, and the next call does not fit what is left.\n" + budgetReason
	fund := &chatBudget{BudgetEUR: 10, SpentEUR: 9.9, SuggestEUR: 1, CanFund: true}
	if got.Message.Content != stop || !reflect.DeepEqual(got.Budget, fund) {
		t.Fatalf("the stop = %q, budget %+v; want %q and the fund %+v", got.Message.Content, got.Budget, stop, fund)
	}
	asks := eventsOf(r, factoryd.EventChatBudgetSpent)
	if len(asks) != 1 || !reflect.DeepEqual(asks[0].Detail, map[string]any{"budget_eur": 10.0, "spent_eur": 9.9, "suggest_eur": 1.0}) {
		t.Fatalf("the stop's asks = %+v, want spent_eur 9.9", asks)
	}
}

// A factory cap's refusal ends the turn on a budget row too, naming the
// cap and what raises it, the gateway's reason the next line; it asks for
// no fund of the chat and offers none.
func TestChatCapStopNamesTheCap(t *testing.T) {
	const reason = "free headroom 0.00 EUR (month 0.000000 of 300.000000); the month cap budget.month_eur in policy.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit"
	for _, tc := range []struct{ decision, first string }{
		{policy.RefusedDayCap, "The factory's day cap is used up: the chat goes on when the UTC day turns, once a human resets the day's count in the status panel, or once a commit raises budget.day_eur in policy.yaml."},
		{policy.RefusedMonthCap, "The factory's month cap is used up: the chat goes on when the UTC month turns, once a human resets the month's count in the status panel, or once a commit raises budget.month_eur in policy.yaml."},
		{policy.RefusedProjectCap, "The project's month cap is used up: the chat goes on when the UTC month turns, once an approver of the project resets its month count in the status panel, or once a commit raises budget.month_eur in projects/ai-software-factory-code.yaml."},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			r, _, g := newChatRig(t)
			ck, s := r.loggedIn(t)
			crumbsChat(t, r)
			g.replies = [][]string{{refuseFor(tc.decision, reason)}}
			_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
			got, keys := stopOf(t, events)
			if _, ok := keys["budget"]; ok || got.Message.Kind != factoryd.MessageBudget || got.Message.BirthKind != "" || got.Message.Content != tc.first+"\n"+reason {
				t.Fatalf("the stop = %+v with keys %v; want the row %q and no fund", got.Message, keys, tc.first+"\n"+reason)
			}
			if asks := eventsOf(r, factoryd.EventChatBudgetSpent); len(asks) != 0 {
				t.Fatalf("a cap's stop asked %+v", asks)
			}
			if answer := chatRead(t, r, ck, chatPath); answer.Budget != nil {
				t.Fatalf("GET /chat offers the fund %+v on a cap's stop", answer.Budget)
			}
		})
	}
}

// The stop stands while the chat task's budget is not above the budget it
// recorded: the board's cell and GET /chat's fund say so. A fund from the
// board lifts it, the stop row settles as funded, and the stopped turn
// goes on by itself; a later stop is lifted by a raise of the policy's
// monthly budget, which the month's task takes at its next ensure, that
// stop row settling as moved on.
func TestChatStopLiftsOnAFundOrAPolicyRaise(t *testing.T) {
	r, chat, g := newChatRig(t)
	chat.now = time.Now
	ck, s := r.loggedIn(t)
	crumbsChat(t, r)
	g.replies = [][]string{{refuseFor(policy.RefusedBudget, budgetReason)}, {say("Two cards are open.")}, {refuseFor(policy.RefusedBudget, budgetReason)}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
	if answer := chatRead(t, r, ck, chatPath); answer.Budget == nil || answer.Messages[1].Settled {
		t.Fatalf("GET /chat after the stop: budget %+v, the stop %+v; want the fund and the stop open", answer.Budget, answer.Messages[1])
	}
	if body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(); !strings.Contains(body, `<span class="cell hit" title="the judgment budget is spent: the chat stands until it is raised or the month turns">judgment budget spent</span>`) {
		t.Fatal("the board lacks the stopped chat's red cell")
	}
	rec := r.do(post("/projects/ai-software-factory-code/chat/fund", url.Values{"csrf": {s.csrf}, "eur": {"3"}, "reason": {"the month is young"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("fund = %d: %s", rec.Code, rec.Body)
	}
	if !waitFor(t, 2*time.Second, func() bool {
		rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 1)
		return len(rows) == 1 && rows[0].Content == "Two cards are open."
	}) {
		t.Fatal("the stopped turn did not go on after the fund")
	}
	funds := eventsOf(r, factoryd.EventChatFunded)
	answer := chatRead(t, r, ck, chatPath)
	if stop := answer.Messages[1]; answer.Budget != nil || !stop.Settled || stop.Reason != "funded by sebastian" || !stop.SettledAt.Equal(funds[0].At) {
		t.Fatalf("GET /chat after the fund: budget %+v, the stop %+v; want no fund and the stop settled by the fund at %s", answer.Budget, answer.Messages[1], funds[0].At)
	}
	if body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(); strings.Contains(body, `>judgment budget spent</span>`) {
		t.Fatal("the board keeps the stopped chat's cell after the fund")
	}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"and the cache?"}})
	if asks := eventsOf(r, factoryd.EventChatBudgetSpent); len(asks) != 2 || asks[1].Detail["budget_eur"] != 18.0 {
		t.Fatalf("the stops = %+v, want a second one at the funded budget of 18", asks)
	}
	if answer := chatRead(t, r, ck, chatPath); answer.Budget == nil {
		t.Fatal("GET /chat offers no fund after the second stop")
	}
	if _, err := chat.EnsureChatTask(t.Context(), "ai-software-factory-code", "sf/code", 30, time.Now()); err != nil {
		t.Fatal(err)
	}
	answer = chatRead(t, r, ck, chatPath)
	last := answer.Messages[len(answer.Messages)-1]
	if answer.Budget != nil || !last.Settled || last.Reason != "moved on" {
		t.Fatalf("GET /chat after the policy's raise to 30: budget %+v, the stop %+v; want no fund and the stop moved on", answer.Budget, last)
	}
}

// Fund the chat raises the budget by the stated amount and lands as the
// raise's one event row, whether the chat stands stopped, its cell and
// form on the board, or still has money left: raising before the money
// runs out is allowed.
func TestChatFundRaisesTheChatBudget(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chat    func(*testing.T, *rig) factoryd.Task
		stopped bool
	}{
		{"stopped", stoppedChat, true},
		{"with money left", crumbsChat, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			ck, s := r.loggedIn(t)
			chat := tc.chat(t, r)
			body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
			for _, want := range []string{`>judgment budget spent</span>`, `action="/projects/ai-software-factory-code/chat/fund"`,
				`name="eur"`, `name="reason"`, "Fund the chat", "the judgment budget is spent"} {
				if strings.Contains(body, want) != tc.stopped {
					t.Errorf("the board holds %s: %v, want %v", want, !tc.stopped, tc.stopped)
				}
			}
			rec := r.do(post("/projects/ai-software-factory-code/chat/fund",
				url.Values{"csrf": {s.csrf}, "eur": {"1.5"}, "reason": {"the month is young"}}), ck)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("fund = %d: %s", rec.Code, rec.Body)
			}
			task, _, _ := r.tasks.Task(t.Context(), chat.ID)
			if task.BudgetEUR != 16.5 || task.SpentEUR != 14.96 {
				t.Fatalf("budget_eur = %v, spent_eur = %v; want 16.5 (15 raised by 1.5) with the spend kept", task.BudgetEUR, task.SpentEUR)
			}
			rows := eventsOf(r, factoryd.EventChatFunded)
			if len(rows) != 1 || rows[0].TaskID != chat.ID || rows[0].Repository != "sf/code" || rows[0].Actor != "sebastian" ||
				rows[0].Via != factoryd.ViaButton || !reflect.DeepEqual(rows[0].Detail,
				map[string]any{"from_eur": 15.0, "to_eur": 16.5, "amount_eur": 1.5, "reason": "the month is young"}) {
				t.Fatalf("the raise's event rows: %+v", rows)
			}
			if body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(); strings.Contains(body, `>judgment budget spent</span>`) {
				t.Error("the board keeps the stopped chat's cell after the fund")
			}
		})
	}
}

// What is no raise is refused: a month with no chat task yet, an amount
// that is no EUR above zero, and a reason left empty; none moves a budget
// or writes a fund's event row.
func TestChatFundRefusesWhatIsNoRaise(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	chat := stoppedChat(t, r)
	for _, tt := range []struct {
		name   string
		form   url.Values
		code   int
		answer string
	}{
		{"no amount", url.Values{"csrf": {s.csrf}, "eur": {"0"}, "reason": {"no"}}, http.StatusBadRequest,
			"an amount in EUR above zero is required"},
		{"no reason", url.Values{"csrf": {s.csrf}, "eur": {"1.5"}, "reason": {""}}, http.StatusBadRequest,
			"An answer of 1 to"},
		{"no chat task", url.Values{"csrf": {s.csrf}, "eur": {"1.5"}, "reason": {"no"}}, http.StatusConflict,
			"the project's chat has spent no budget: its task starts with the chat's first turn of the month"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "no chat task" {
				r.tasks.set("")
			}
			rec := r.do(post("/projects/ai-software-factory-code/chat/fund", tt.form), ck)
			if rec.Code != tt.code || !strings.Contains(rec.Body.String(), tt.answer) {
				t.Fatalf("fund = %d: %s, want %d with %q", rec.Code, rec.Body, tt.code, tt.answer)
			}
			if task, ok, _ := r.tasks.Task(t.Context(), chat.ID); ok && task.BudgetEUR != 15 {
				t.Fatalf("a refused raise moved budget_eur to %v", task.BudgetEUR)
			}
			if rows := eventsOf(r, factoryd.EventChatFunded); len(rows) != 0 {
				t.Fatalf("a refused raise wrote %+v", rows)
			}
		})
	}
}

// Funding the chat is an approver's action, from the board and from the
// chat alike: a plain writer of the project is refused with the role's
// words, raises nothing and writes no row; their board carries the
// stopped cell but no form, and their chat the line of who may fund.
func TestChatFundIsAnApproversAction(t *testing.T) {
	r, _, _ := newChatRig(t)
	r.repoWriters["sf/code"] = []string{"sebastian", "morgan"}
	r.forgetWriters()
	ck, s := memberLogin(t, r, "morgan")
	chat := stoppedChat(t, r)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if !strings.Contains(body, `>judgment budget spent</span>`) || strings.Contains(body, "chat/fund") {
		t.Error("a plain writer sees a Fund the chat form, or not the stopped cell")
	}
	if answer := chatRead(t, r, ck, chatPath); answer.Budget == nil || answer.Budget.CanFund {
		t.Errorf("a plain writer's fund state = %+v, want the stop without the right to fund", answer.Budget)
	}
	for _, path := range []string{"/projects/ai-software-factory-code/chat/fund", "/projects/ai-software-factory-code/chat/budget"} {
		rec := r.do(post(path, url.Values{"csrf": {s.csrf}, "eur": {"1.5"}, "reason": {"go on"}}), ck)
		if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "Only the approvers of project ai-software-factory-code may fund the chat." {
			t.Fatalf("POST %s = %d: %s", path, rec.Code, rec.Body)
		}
	}
	if task, _, _ := r.tasks.Task(t.Context(), chat.ID); task.BudgetEUR != 15 {
		t.Fatalf("a refused raise moved budget_eur to %v", task.BudgetEUR)
	}
	if rows := eventsOf(r, factoryd.EventChatFunded); len(rows) != 0 {
		t.Fatalf("a refused raise wrote %+v", rows)
	}
}

// Fund and go on in a stopped thread raises the chat's budget, streams
// the raise's line and goes on with that thread's turn, whose context
// leaves the stop row out and ends on the message it stopped at. Every
// other stopped thread goes on by itself; a thread whose newest row is no
// stop stays as it was. Pressed where no turn stopped, it raises and ends.
func TestChatFundAndGoResumesTheStoppedTurns(t *testing.T) {
	r, chat, g := newChatRig(t)
	chat.now = time.Now
	ck, s := r.loggedIn(t)
	crumbsChat(t, r)
	g.replies = [][]string{{say("Hello.")}, {refuseFor(policy.RefusedBudget, budgetReason)}, {refuseFor(policy.RefusedBudget, budgetReason)},
		{say("Going on.")}, {say("Going on.")}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"hello"}})
	for _, message := range []string{"what is open?", "and the cache?"} {
		if _, err := chat.NewConversation(t.Context(), "sf/code", "sebastian"); err != nil {
			t.Fatal(err)
		}
		chatPost(t, r, ck, s, chatPath, url.Values{"message": {message}})
	}
	_, events, _ := chatPost(t, r, ck, s, chatPath+"/budget", url.Values{"eur": {"3"}, "conversation": {"3"}})
	equal(t, "Fund and go on", events, []string{`applied {"result":"Raised the judgment budget from 15.00 to 18.00 EUR.","tool":"fund the chat"}`,
		`text {"text":"Going on."}`, `done {}`})
	if !waitFor(t, 2*time.Second, func() bool {
		rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 2, 1)
		return len(rows) == 1 && rows[0].Content == "Going on."
	}) {
		t.Fatal("the other stopped thread did not go on")
	}
	if rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 1); len(rows) != 1 || rows[0].Content != "Hello." {
		t.Fatalf("the thread with no stop = %+v, want it ending on its answer", rows)
	}
	calls := g.calls()
	if len(calls) != 5 {
		t.Fatalf("%d model calls, want 5: the answer, the two refused and the two turns going on", len(calls))
	}
	var resumed []string
	for _, call := range calls[3:] {
		msgs := messages(t, call)
		for _, m := range msgs {
			if content, _ := m["content"].(string); strings.Contains(content, "is used up") {
				t.Errorf("a resumed turn reads the stop row: %q", content)
			}
		}
		resumed = append(resumed, msgs[len(msgs)-1]["content"].(string))
	}
	if slices.Sort(resumed); !slices.Equal(resumed, []string{"and the cache?", "what is open?"}) {
		t.Fatalf("the resumed turns end on %q, want each on its stopped message", resumed)
	}
	funds := eventsOf(r, factoryd.EventChatFunded)
	if len(funds) != 1 || funds[0].Actor != "sebastian" || funds[0].Via != factoryd.ViaChat || funds[0].Detail["reason"] != "funded in the chat" ||
		funds[0].Detail["from_eur"] != 15.0 || funds[0].Detail["to_eur"] != 18.0 || funds[0].Detail["amount_eur"] != 3.0 {
		t.Fatalf("the fund's event rows = %+v", funds)
	}
	_, events, _ = chatPost(t, r, ck, s, chatPath+"/budget", url.Values{"eur": {"1"}, "conversation": {"1"}})
	equal(t, "a fund where no turn stopped", events, []string{`applied {"result":"Raised the judgment budget from 18.00 to 19.00 EUR.","tool":"fund the chat"}`, `done {}`})
	if n := len(g.calls()); n != 5 {
		t.Fatalf("%d model calls after a fund where no turn stopped, want 5", n)
	}
}

// The chat's stop opens one human card at the moment of the first refusal,
// whichever turn meets it first: a wake turn of the budget of 50 EUR spent
// files the card for the chat task and its budget; the next wake, refused
// before any row, a human's message answered with the stop, and a second
// stop at the same budget file no second card.
func TestChatBudgetStopFilesOneCard(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	task, err := chat.EnsureChatTask(t.Context(), "ai-software-factory-code", "sf/code", 50, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == task.ID {
			r.tasks.tasks[i].SpentEUR = 49.96
		}
	}
	r.tasks.mu.Unlock()
	var filed []string
	r.c.cfg.FileChatBudgetCard = func(_ context.Context, p factoryd.Project, k factoryd.Task) error {
		filed = append(filed, fmt.Sprintf("%s %s %.2f", p.Name, k.ID, k.BudgetEUR))
		return nil
	}
	g.replies = [][]string{{refuseFor(policy.RefusedBudget, budgetReason)}, {refuseFor(policy.RefusedBudget, budgetReason)}}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "#13 asks about snapshots.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	want := []string{"ai-software-factory-code " + task.ID + " 50.00"}
	if !slices.Equal(filed, want) {
		t.Fatalf("after the wake's refusal the cards = %q, want %q", filed, want)
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "#14 asks too.", nil); !errors.Is(err, factoryd.ErrChatUnfunded) {
		t.Fatalf("the second wake = %v, want ErrChatUnfunded", err)
	}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
	if !slices.Equal(filed, want) {
		t.Fatalf("after the second refusals the cards = %q, want %q", filed, want)
	}
}

// A card that fails to file changes nothing of the stop: the turn ends on
// the stop row, the stop is recorded once, and the chat reads as stopped,
// with the fund offered. The filing is factoryd's loop's to retry, so a
// later refusal files nothing.
func TestChatBudgetStopStandsWhenTheCardFails(t *testing.T) {
	r, _, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	crumbsChat(t, r)
	calls := 0
	r.c.cfg.FileChatBudgetCard = func(context.Context, factoryd.Project, factoryd.Task) error {
		calls++
		return errors.New("forgejo is down")
	}
	g.replies = [][]string{{refuseFor(policy.RefusedBudget, budgetReason)}, {refuseFor(policy.RefusedBudget, budgetReason)}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
	got, _ := stopOf(t, events)
	fund := &chatBudget{BudgetEUR: 15, SpentEUR: 14.96, SuggestEUR: 1, CanFund: true}
	if got.Message.Kind != factoryd.MessageBudget || !reflect.DeepEqual(got.Budget, fund) {
		t.Fatalf("the stop = %+v, budget %+v; want a budget row and the fund %+v", got.Message, got.Budget, fund)
	}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"and now?"}})
	if asks := eventsOf(r, factoryd.EventChatBudgetSpent); len(asks) != 1 || calls != 1 {
		t.Fatalf("%d stops recorded, %d filings; want 1 and 1", len(asks), calls)
	}
	if answer := chatRead(t, r, ck, chatPath); !reflect.DeepEqual(answer.Budget, fund) {
		t.Fatalf("GET /chat budget = %+v, want the fund %+v", answer.Budget, fund)
	}
}

// The stop is found however many events of the chat task follow it.
func TestChatStopIsFoundPastManyEvents(t *testing.T) {
	r, _, _ := newChatRig(t)
	task := stoppedChat(t, r)
	for range 80 {
		r.events.Record(t.Context(), factoryd.Event{Repository: "sf/code", TaskID: task.ID, Kind: factoryd.EventChatFunded, Actor: "sebastian", Via: factoryd.ViaChat})
	}
	s, err := r.c.chatStopOf(t.Context(), task)
	if err != nil || !s.stopped {
		t.Fatalf("chatStopOf = stopped %v, %v; want stopped past 80 later events", s.stopped, err)
	}
}

// The chat's budget card answers with "Add money to the chat": the press
// raises the chat's budget by the amount typed beside it and closes the
// card, and Act takes the card's choice with no args.
func TestTheChatBudgetCardAddsMoneyToTheChat(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	chat := stoppedChat(t, r)
	q := factoryd.ChatBudgetQuestion(chat)
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-cb", Kind: "human", Status: "waiting-human",
		Source: factoryd.SourceChatBudget, Repository: "sf/code", IssueNumber: 61, Objective: q.Ask, BudgetEUR: chat.BudgetEUR}, Escalation: q.Ask, Question: &q})
	var offers []any
	for _, c := range q.Choices {
		offers = append(offers, map[string]any{"value": c.Value, "label": c.Label})
	}
	r.openCases = map[string][]factoryd.Case{"t-cb": {{ID: 1, TaskID: "t-cb", Kind: factoryd.CaseJudgmentBudget, Status: factoryd.CaseAtHuman,
		Facts: map[string]any{"offers": offers}}}}
	rec := r.do(post("/tasks/t-cb/resolve", url.Values{"csrf": {s.csrf}, "case_id": {"1"}, "action": {factoryd.AnswerFundChat},
		factoryd.AnswerFundChat + ".eur": {"2.5"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the press = %d: %s", rec.Code, rec.Body)
	}
	if got, _ := actedOnce(t, r); got.Res.Action != factoryd.AnswerFundChat || got.Res.Args != nil {
		t.Fatalf("Act took %+v, want the card's choice with no args", got.Res)
	}
	if task, _, _ := r.tasks.Task(t.Context(), chat.ID); task.BudgetEUR != 17.5 {
		t.Fatalf("the chat's budget = %v, want 17.5 (15 raised by 2.5)", task.BudgetEUR)
	}
	if rows := eventsOf(r, factoryd.EventChatFunded); len(rows) != 1 || rows[0].Detail["amount_eur"] != 2.5 || rows[0].Detail["reason"] != "Add money to the chat" {
		t.Fatalf("the raise's rows: %+v", rows)
	}
}

// fundRowIn reads the money row of "Add money to the chat" in page: the
// table's header, the row's cells as text, the cell index of the EUR
// field, its value, the label that names it, the lines under the table,
// and the id of the then cell.
func fundRowIn(t *testing.T, page string) (head, row []string, field int, value, label string, notes []string, then string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	var cash *html.Node
	labels := map[string]string{}
	field = -1
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		cells := func() (out []string) {
			for c := range n.ChildNodes() {
				if c.Type == html.ElementNode {
					out = append(out, nodeText(c))
				}
			}
			return out
		}
		switch {
		case n.Data == "tr" && n.Parent != nil && n.Parent.Data == "thead":
			head = cells()
		case n.Data == "tr" && n.Parent != nil && n.Parent.Data == "tbody":
			row = cells()
		case n.Data == "label":
			labels[htmlAttr(n, "for")] = nodeText(n)
		case n.Data == "input" && strings.HasSuffix(htmlAttr(n, "name"), "fund_chat.eur"):
			cash = n
		case n.Data == "p" && n.Parent != nil && hasClass(n.Parent, "notes"):
			notes = append(notes, nodeText(n))
		case hasClass(n, "then"):
			then = htmlAttr(n, "id")
		}
	}
	if cash == nil {
		t.Fatalf("no EUR field to add money to the chat:\n%s", page)
	}
	i := 0
	for c := cash.Parent.PrevSibling; c != nil; c = c.PrevSibling {
		if c.Type == html.ElementNode {
			i++
		}
	}
	if cash.Parent.Data == "td" {
		field = i
	}
	return head, row, field, htmlAttr(cash, "value"), labels[htmlAttr(cash, "id")], notes, then
}

// "Add money to the chat" opens the chat's money row alone: the chat spent
// 14.96 of its 15.00 EUR, so 15.00 - 14.96 = 0.04 EUR is left; the EUR
// field stands in the adds column at the card's 15.00, so the chat then
// has 0.04 + 15.00 = 15.04 EUR; the project has 40.00 EUR left this month.
// The then figure follows the amount, read as the press reads it: 2.50
// EUR leaves 0.04 + 2.50 = 2.54 EUR, an empty field is the card's 15.00,
// and 0 adds nothing.
func TestTheChatBudgetCardShowsTheMoneyRow(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	chat := stoppedChat(t, r)
	q := factoryd.ChatBudgetQuestion(chat)
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-cb", Kind: "human", Status: "waiting-human",
		Source: factoryd.SourceChatBudget, Parent: chat.ID, Repository: "sf/code", IssueNumber: 61, Objective: q.Ask, BudgetEUR: chat.BudgetEUR}, Escalation: q.Ask, Question: &q})
	var offers []any
	for _, c := range q.Choices {
		offers = append(offers, map[string]any{"value": c.Value, "label": c.Label})
	}
	r.openCases = map[string][]factoryd.Case{"t-cb": {{ID: 1, TaskID: "t-cb", Kind: factoryd.CaseJudgmentBudget, Status: factoryd.CaseAtHuman,
		Facts: map[string]any{"offers": offers}}}}
	r.roomFacts = map[string]factoryd.CaseFacts{chat.ID: {BudgetEUR: 15, SpentEUR: 14.96, LeftEUR: 0.04, MonthLeftEUR: 40}}
	body := drawer(t, r, ck, "t-cb", "overview")
	head, row, field, value, label, notes, then := fundRowIn(t, askBlockOf(t, body))
	got := []any{head, row, field, value, label, notes}
	want := []any{[]string{"", "left", "adds, EUR", "then"}, []string{"Money", "0.04 EUR", "", "15.04 EUR"}, 2, "15.00", "Money", []string{"The project has 40.00 EUR left this month."}}
	if !reflect.DeepEqual(got, want) || then == "" {
		t.Fatalf("the chat's money row reads %q, then cell %q; want %q and an id", got, then, want)
	}
	form := answerForm(t, body, factoryd.Answer{Value: factoryd.AnswerFundChat}.Key())
	name := ""
	for k := range form.Values {
		if strings.HasSuffix(k, ".eur") {
			name = k
		}
	}
	if !strings.Contains(body, `hx-get="/tasks/t-cb/fund?field=`+url.QueryEscape(name)+`"`) || !strings.Contains(body, `hx-target="#`+then+`"`) {
		t.Errorf("the chat's money row asks for its then figure nowhere, or not into #%s:\n%s", then, body)
	}
	for amount, want := range map[string]string{"2.50": "2.54 EUR", "": "15.04 EUR", "0": "0.04 EUR"} {
		rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-cb/fund?"+url.Values{"field": {name}, name: {amount}}.Encode(), nil), ck)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("the then figure at %q = %d %q, want %q", amount, rec.Code, rec.Body, want)
		}
	}
	// an agent card is a card the console shows, so only the readout's own
	// guard answers it 404, as a button answers every 404
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-ag", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 62,
		Objective: "Cache the board", BudgetEUR: 4}})
	for _, tc := range []struct {
		path string
		code int
		want string
	}{
		{"/tasks/t-ag/fund?field=" + url.QueryEscape(name), http.StatusNotFound, "404 page not found"},
		{"/tasks/t-cb/fund?field=csrf", http.StatusBadRequest, "The query names no amount in EUR: its field ends in .eur."},
	} {
		if rec := r.do(httptest.NewRequest(http.MethodGet, tc.path, nil), ck); rec.Code != tc.code || strings.TrimSpace(rec.Body.String()) != tc.want {
			t.Errorf("GET %s = %d %q, want %d %q", tc.path, rec.Code, rec.Body, tc.code, tc.want)
		}
	}
	if !strings.Contains(body, `<td class="then" id="`+then+`" aria-live="polite">`) {
		t.Errorf("the then cell is not read aloud when it changes:\n%s", body)
	}
}

// The panel's Reset frees the policy's monthly figure again: a chat that
// spent 14.96 of 15 EUR has 0.04 free, so the Reset of the 10 EUR budget
// adds 9.96 to make 24.96, lifts the stop and records the fund. A second
// press finds 10 EUR free and is refused.
func TestChatResetFreesTheMonthlyFigure(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	chat := stoppedChat(t, r)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for _, want := range []string{
		`<div class="sp-g over"><span class="lbl">judgment budget this month `,
		`<span class="fig">14.96 of 15.00 EUR</span><span class="gauge"><meter min="0" max="100" value="100" aria-label="judgment budget this month">100 percent</meter></span>`,
		`<details class="rst hit"><summary aria-label="Reset the judgment budget">Reset</summary><form method="post" action="/projects/ai-software-factory-code/chat/reset"`,
		`The judgment budget rises by 9.96 EUR to 24.96 EUR, so the chat has 10.00 EUR again before `,
		`Reset: up to 10.00 EUR more</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the board lacks %s", want)
		}
	}
	checks := 0
	r.c.cfg.CheckChatBudgetCards = func(context.Context, time.Time) error { checks++; return nil }
	press := func() *httptest.ResponseRecorder {
		req := post("/projects/ai-software-factory-code/chat/reset", url.Values{"csrf": {s.csrf}})
		req.Header.Set("HX-Request", "true")
		return r.do(req, ck)
	}
	if rec := press(); !pressRefreshes(rec) {
		t.Fatalf("reset = %d %q, want 204 with board-refresh", rec.Code, rec.Body)
	}
	task, _, _ := r.tasks.Task(t.Context(), chat.ID)
	if math.Abs(task.BudgetEUR-24.96) > 1e-9 || task.SpentEUR != 14.96 {
		t.Fatalf("budget_eur = %v, spent_eur = %v; want 24.96 with the spend kept", task.BudgetEUR, task.SpentEUR)
	}
	if checks != 1 {
		t.Fatalf("the reset checked the chat budget cards %d times, want once, so its card closes with the press", checks)
	}
	rows := eventsOf(r, factoryd.EventChatFunded)
	if len(rows) != 1 || rows[0].TaskID != chat.ID || rows[0].Actor != "sebastian" || rows[0].Via != factoryd.ViaButton ||
		rows[0].Detail["amount_eur"] != 9.96 || rows[0].Detail["reason"] != "reset in the status panel" {
		t.Fatalf("the reset's event rows: %+v", rows)
	}
	body = r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if strings.Contains(body, `>judgment budget spent</span>`) || strings.Contains(body, `/chat/reset"`) || !strings.Contains(body, `<span class="fig">14.96 of 24.96 EUR</span>`) {
		t.Error("after the reset the board keeps the stop or the Reset, or lacks the raised budget's row")
	}
	if rec := press(); rec.Code != http.StatusConflict || rec.Body.String() != "The judgment budget has 10.00 EUR free: there is nothing to reset.\n" || len(eventsOf(r, factoryd.EventChatFunded)) != 1 || checks != 1 {
		t.Fatalf("a second reset = %d %q, want 409, no second fund and no second check", rec.Code, rec.Body)
	}
}
