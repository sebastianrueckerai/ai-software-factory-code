package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A wake turn runs without a request: the Waker's call alone writes the
// user row with its birth kind and answers as the model. The member never
// logged in here; the turn needs no login of theirs.
func TestStartWakeRunsATurnWithoutHTTP(t *testing.T) {
	r, chat, g := newChatRig(t)
	g.replies = [][]string{{say("I looked.")}}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 2 asks wait.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	if calls := g.calls(); len(calls) != 1 {
		t.Fatalf("%d model calls, want 1", len(calls))
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Role != "user" || rows[0].BirthKind != "wake_ask" || rows[0].Content != "Wake: 2 asks wait." ||
		rows[1].Role != "assistant" || rows[1].Content != "I looked." {
		t.Fatalf("the wake's rows = %+v", rows)
	}
}

// Each turn runs on its origin's class of the chat block, its model calls
// and its window read alike: a member's own turn on model, an MCP
// client's on mcp_model, a wake's on wake_model.
func TestEachTurnRunsOnItsOriginsModel(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.ledger.chat = &policy.ChatConfig{Model: policy.Premium, MCPModel: policy.Small, WakeModel: policy.Big}
	g.window = 200000
	ck, s := r.loggedIn(t)
	g.alias, g.replies = policy.Premium, [][]string{{say("Two cards wait.")}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
	g.alias, g.replies = policy.Small, [][]string{{say("hi")}}
	answerOf(t, tokenSession(t, r), "chat_send", map[string]any{"message": "hi"})
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.alias, g.replies = policy.Big, [][]string{{say("I looked.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 1 ask waits.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	var models []any
	for _, c := range g.calls() {
		models = append(models, c["model"])
	}
	equal(t, "the turns' classes", models, []any{policy.Premium, policy.Small, policy.Big})
	equal(t, "the windows asked for", g.windows, []string{policy.Premium, policy.Small, policy.Big})
}

// A turn does not wait the provider's minutes between its retries: a test
// scripts them away.
func init() { providerWait = func(int) time.Duration { return 0 } }

// A wake whose model cannot be reached tries the call providerTries times,
// then ends in a row that says so, under the wake's own: no member reads
// its stream, so the thread keeps the failure.
func TestAWakesFailureStaysInItsThread(t *testing.T) {
	r, chat, g := newChatRig(t)
	g.replies = [][]string{nil, nil, nil, nil}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 1 ask waits for a human.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	const failed = "This turn failed: The model provider did not answer for 0s (status 502: upstream down). " +
		"Try again later; the asks this turn was to judge wait on the provider until it answers again."
	if len(rows) != 2 || rows[0].BirthKind != "wake_ask" || rows[1].Role != "assistant" || rows[1].Content != failed {
		t.Fatalf("the wake's rows = %+v", rows)
	}
	if calls := len(g.calls()); calls != providerTries {
		t.Fatalf("%d model calls, want %d: the turn retried in place and no retry turn follows", calls, providerTries)
	}
}

// A wake turn whose call the model refuses for good hands up at once the
// cases its thread's wakes named, so no rung 2 step waits out its bound
// for an answer that cannot come: a 400 calls the hand-up with case 7 and
// the refusal's words. A failure a later call may pass is no verdict: a
// 429 and a model that cannot be reached (503) put case 7 on the
// provider's wait with the failure's words, once, and hand nothing up.
func TestARefusedWakeHandsItsCasesUp(t *testing.T) {
	for _, tc := range []struct {
		status string
		hands  [][]int64
		waits  [][]int64
		detail string
	}{
		{"STATUS 400 bad request", [][]int64{{7}}, nil, "the model refused the call (400): bad request"},
		{"STATUS 429 Weekly/Monthly Limit Exhausted", nil, [][]int64{{7}, {7}, {7}}, "status 429: Weekly/Monthly Limit Exhausted"},
		{"STATUS 503 upstream down", nil, [][]int64{{7}, {7}, {7}}, "status 503: upstream down"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			r, chat, g := newChatRig(t)
			var handed, waited [][]int64
			var handDetail, waitDetail string
			r.c.cfg.RefusedRung2 = func(_ context.Context, cases []int64, d string) error {
				handed, handDetail = append(handed, cases), d
				return nil
			}
			r.c.cfg.ProviderWait = func(_ context.Context, cases []int64, d string) error {
				waited, waitDetail = append(waited, cases), d
				return nil
			}
			g.replies = [][]string{{tc.status}, {tc.status}, {tc.status}, {tc.status}}
			conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.EventCaseClimbed, "Rung 2: case 7.", nil, 7); err != nil {
				t.Fatalf("StartWake: %v", err)
			}
			if !slices.EqualFunc(handed, tc.hands, slices.Equal) || handDetail != tc.detail && len(tc.hands) > 0 ||
				!slices.EqualFunc(waited, tc.waits, slices.Equal) || waitDetail != tc.detail && len(tc.waits) > 0 {
				t.Fatalf("the hand-up got %v with %q, the wait %v with %q; want %v with %q and %v with %q",
					handed, handDetail, waited, waitDetail, tc.hands, tc.detail, tc.waits, tc.detail)
			}
		})
	}
}

// A provider that refuses a wake's call is not a verdict: the turn waits
// the factory's provider backoff, 2 then 4 minutes, and makes the same
// call again; when the provider answers, the turn answers. One that stays
// down through the third wait, 8 minutes, ends the turn with the provider's
// last words, and no retry turn follows: each failure put the cases on the
// provider's wait with its words, and the failure text reads the ladder
// again.
func TestAWakeRetriesAProviderThatRefuses(t *testing.T) {
	for name, replies := range map[string][][]string{
		"answers on the third call": {{"STATUS 429 rate limited"}, {"STATUS 503 upstream down"}, {say("I looked.")}},
		"stays down":                {{"STATUS 429 rate limited"}, {"STATUS 429 rate limited"}, {"STATUS 503 upstream down"}, {"STATUS 429 rate limited"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, chat, g := newChatRig(t)
			var waits []time.Duration
			providerWait = func(tries int) time.Duration {
				waits = append(waits, factoryd.ProviderBackoff(tries))
				return 0
			}
			t.Cleanup(func() { providerWait = func(int) time.Duration { return 0 } })
			var handed [][]int64
			r.c.cfg.RefusedRung2 = func(_ context.Context, cases []int64, _ string) error {
				handed = append(handed, cases)
				return nil
			}
			var waited [][]int64
			var detail string
			r.c.cfg.ProviderWait = func(_ context.Context, cases []int64, d string) error {
				waited, detail = append(waited, cases), d
				return nil
			}
			g.replies = replies
			conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.EventCaseClimbed, "Rung 2: case 7.", nil, 7); err != nil {
				t.Fatalf("StartWake: %v", err)
			}
			rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
			if err != nil {
				t.Fatal(err)
			}
			ladder := []time.Duration{2 * time.Minute, 4 * time.Minute}
			wantWaits, answer := ladder, "I looked."
			waitedCase := [][]int64{{7}, {7}}
			if len(replies) == providerTries {
				ladder = append(ladder, 8*time.Minute)
				wantWaits = append(slices.Clone(ladder), ladder...)
				waitedCase = append(waitedCase, []int64{7})
				answer = "This turn failed: The model provider did not answer for 0s (status 429: rate limited). " +
					"Try again later; the asks this turn was to judge wait on the provider until it answers again."
			}
			// the last failure put on the wait was the third call's
			if !slices.Equal(waits, wantWaits) || len(handed) != 0 || !slices.EqualFunc(waited, waitedCase, slices.Equal) || detail != "status 503: upstream down" ||
				len(rows) != 2 || rows[1].Role != "assistant" || rows[1].Content != answer || len(g.calls()) != len(replies) {
				t.Fatalf("waits %v, handed %v, waited %v with %q, calls %d, rows %+v", waits, handed, waited, detail, len(g.calls()), rows)
			}
		})
	}
}

// The inbox takes presses only, so an ask there without choices is
// refused, naming choices and attach_analysis, and stores no ask row,
// whatever started the turn: a wake or a press. A wake in a thread of the
// human's own hears the ask's plain bounds instead, and an ask with
// choices asks in the inbox as anywhere.
func TestInboxAskNeedsChoices(t *testing.T) {
	r, chat, g := newChatRig(t)
	instructed(t, chat, "sf/code", "sebastian", "new_card", "escalate")
	ck, s := r.loggedIn(t)
	ctx := t.Context()
	inbox, err := chat.EnsureInbox(ctx, "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat.AddChatMessage(ctx, "sf/code", "sebastian", factoryd.ChatMessage{Role: "user", Content: "what is open?", Conversation: 1}); err != nil {
		t.Fatal(err)
	}
	const bare = `{"ask":"Which store keeps the snapshots?"}`
	const refused = "Refused: The inbox takes buttons only: give choices, or record what you found with `attach_analysis`."
	rowsIn := func(conv int64) []factoryd.ChatMessage {
		t.Helper()
		rows, err := chat.ChatMessages(ctx, "sf/code", "sebastian", conv, 50)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	lastAsk := func(conv int64) string {
		t.Helper()
		result := ""
		for _, m := range rowsIn(conv) {
			for _, c := range m.ToolCalls {
				if c.Name == "ask" {
					result = c.Result
				}
			}
		}
		return result
	}
	wake := func(conv int64, args string, replies ...[]string) {
		t.Helper()
		g.replies = append([][]string{{call(1, "ask", args)}}, replies...)
		if err := r.c.StartWake(ctx, "ai-software-factory-code", "sebastian", conv, "wake_ask", "#13 asks which store.", nil); err != nil {
			t.Fatalf("StartWake: %v", err)
		}
	}

	wake(inbox, bare, []string{call(2, "ask", bare)}, []string{say("I recorded it instead.")})
	equal(t, "a wake's bare ask in the inbox", lastAsk(inbox), refused)
	wake(1, bare, []string{say("I will ask with two choices.")})
	equal(t, "a wake's bare ask in an own thread", lastAsk(1), "Refused: choices: 2 to 5 answers of 1 to 60 characters")

	id, err := chat.AddChatMessage(ctx, "sf/code", "sebastian", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk,
		Content: "Snapshots nightly?", Choices: []string{"Yes", "No"}, Conversation: inbox})
	if err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{call(1, "ask", bare)}, {say("I recorded it instead.")}}
	code, events, _ := chatPost(t, r, ck, s, chatPath+"/answer",
		url.Values{"conversation": {strconv.FormatInt(inbox, 10)}, "message": {strconv.FormatInt(id, 10)}, "choice": {"Yes"}})
	want := `tool {"arguments":` + bare + `,"duration_ms":0,"name":"ask","result":"` + refused + `"}`
	if code != http.StatusOK || !slices.Contains(events, want) {
		t.Fatalf("a press's turn asking bare in the inbox = %d %v, want %s", code, events, want)
	}
	if slices.ContainsFunc(rowsIn(inbox), func(m factoryd.ChatMessage) bool { return m.Content == "Which store keeps the snapshots?" }) {
		t.Fatalf("a refused ask stored a row: %+v", rowsIn(inbox))
	}

	wake(inbox, `{"ask":"Which store keeps the snapshots?","choices":["Postgres","SQLite"]}`)
	rows := rowsIn(inbox)
	ask := rows[len(rows)-1]
	if ask.Kind != factoryd.MessageAsk || ask.Content != "Which store keeps the snapshots?" || !slices.Equal(ask.Choices, []string{"Postgres", "SQLite"}) ||
		len(ask.ToolCalls) != 1 || ask.ToolCalls[0].Result != "Asked the human. This turn ends. The ask is open until the human presses a choice, a human writes in this thread, or a later ask replaces it." {
		t.Fatalf("the wake's ask row = %+v", ask)
	}
}

// A wake on a thread whose turn runs waits for it: its user row lands
// queued while the member's turn holds the thread, and its turn starts
// only after theirs ends.
func TestStartWakeQueuesBehindALiveTurn(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{say("the member's answer")}, {say("the wake's answer")}}
	g.hold, g.arrived = make(chan struct{}), make(chan struct{}, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		code, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
		if code != 200 || len(events) == 0 {
			t.Errorf("the member's turn = %d %v", code, events)
		}
	}()
	<-g.arrived // the member's model call is in flight and held
	wakeDone := make(chan error, 1)
	go func() {
		wakeDone <- r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", 1, "wake_ask", "Wake: 1 ask waits.", nil)
	}()
	queued := waitFor(t, time.Second, func() bool {
		rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 10)
		return len(rows) == 2 && rows[1].Queued && rows[1].BirthKind == "wake_ask"
	})
	if !queued {
		rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 10)
		t.Fatalf("the wake's row did not land queued while the member's turn ran: %+v", rows)
	}
	close(g.hold)
	if err := <-wakeDone; err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	wg.Wait()
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	var user, assistant int
	for _, m := range rows {
		if m.BirthKind == "wake_ask" && m.Role == "user" {
			user++
			if m.Queued {
				t.Errorf("the wake's user row stayed queued: %+v", m)
			}
		}
		if m.Role == "assistant" && m.Content == "the wake's answer" {
			assistant++
		}
	}
	if user != 1 || assistant != 1 {
		t.Fatalf("the wake's rows after both turns = %+v", rows)
	}
}

// A wake on a chat its budget stopped is refused before any row or model
// call, with the sentinel the Waker holds the wake on; once a fund lifts
// the stop, the same wake runs.
func TestStartWakeRefusesAStoppedChat(t *testing.T) {
	r, chat, g := newChatRig(t)
	task := stoppedChat(t, r)
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	err = r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 1 ask waits.", nil)
	if !errors.Is(err, factoryd.ErrChatUnfunded) {
		t.Fatalf("StartWake on the stopped chat = %v, want ErrChatUnfunded", err)
	}
	if rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10); len(rows) != 0 || len(g.calls()) != 0 {
		t.Fatalf("the refused wake left rows %+v and %d model calls", rows, len(g.calls()))
	}
	if _, _, err := r.tasks.RaiseTaskBudget(t.Context(), task.ID, 3); err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{say("I looked.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 1 ask waits.", nil); err != nil {
		t.Fatalf("StartWake after the fund: %v", err)
	}
	if rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10); len(rows) != 2 || rows[1].Content != "I looked." {
		t.Fatalf("the wake after the fund = %+v", rows)
	}
}

// waitFor polls cond until it holds or the deadline passes.
func waitFor(t *testing.T, within time.Duration, cond func() bool) bool {
	t.Helper()
	for start := time.Now(); time.Since(start) < within; {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// The two refusals a wake cannot outlive name the sentinel the Waker
// drops its row on: a thread that is not there any more and an archived
// one are both gone for good, never a cooldown.
func TestStartWakeRefusalNamesAVenueThatIsGone(t *testing.T) {
	r, chat, _ := newChatRig(t)
	conv, err := chat.NewConversation(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat.ArchiveConversation(t.Context(), "sf/code", "sebastian", conv, true); err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]int64{"archived": conv, "missing": conv + 400} {
		err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", n, "wake_ask", "Wake: 1 ask waits.", nil)
		if !errors.Is(err, factoryd.ErrWakeVenueGone) {
			t.Fatalf("%s venue: StartWake returned %v, want ErrWakeVenueGone", name, err)
		}
	}
}

// A wake is the project agent's own turn: every Forgejo call of it goes
// out as factory-chat with the project's chat token. The woken member's
// login, whose tokens here expire within the refresh margin, is neither
// read nor refreshed.
func TestAWakeActsAsTheChatBot(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.fg.expiresIn = 30
	r.loggedIn(t)
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	r.fg.mu.Lock()
	calls, grants := len(r.fg.calls), len(r.fg.grants)
	r.fg.mu.Unlock()
	r.sessions.mu.Lock()
	reads, updates := r.sessions.reads, r.sessions.tokens
	r.sessions.mu.Unlock()
	g.replies = [][]string{{call(1, "comment", `{"task_id":"t-m","text":"Looks right."}`)}, {say("Commented on #5.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 1 ask waits.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	r.fg.mu.Lock()
	wake, granted := slices.Clone(r.fg.calls[calls:]), len(r.fg.grants)-grants
	r.fg.mu.Unlock()
	if !slices.Contains(wake, "POST /api/v1/repos/sf/code/issues/5/comments Bearer chat-token") {
		t.Fatalf("the wake's Forgejo calls = %q, want the comment posted with the chat token", wake)
	}
	for _, c := range wake {
		if !strings.HasSuffix(c, " Bearer chat-token") {
			t.Errorf("the wake called %q, not as the chat bot", c)
		}
	}
	if got := r.fg.commentBodies("/api/v1/repos/sf/code/issues/5/comments"); !slices.Equal(got, []string{"Looks right."}) {
		t.Errorf("comments on #5 = %q", got)
	}
	r.sessions.mu.Lock()
	defer r.sessions.mu.Unlock()
	if granted != 0 || r.sessions.reads != reads || r.sessions.tokens != updates {
		t.Errorf("the wake made %d token grants, %d session reads and %d token updates; want none", granted, r.sessions.reads-reads, r.sessions.tokens-updates)
	}
}

// A project without a chat token has no identity a wake can act as: the
// wake is refused before the model is called or anything is stored, and
// the refusal names tokens.chat.
func TestAWakeOnAProjectWithoutAChatTokenIsRefused(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.chatToken = ""
	r.loggedIn(t)
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{call(1, "comment", `{"task_id":"t-m","text":"Looks right."}`)}, {say("Commented on #5.")}}
	err = r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 1 ask waits.", nil)
	if err == nil || !strings.Contains(err.Error(), "ai-software-factory-code") || !strings.Contains(err.Error(), "tokens.chat") {
		t.Fatalf("StartWake = %v, want a refusal naming the project and tokens.chat", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 || len(g.calls()) != 0 || len(r.fg.commentBodies("/api/v1/repos/sf/code/issues/5/comments")) != 0 {
		t.Fatalf("the refused wake stored %+v, made %d model calls and commented", rows, len(g.calls()))
	}
}

// An approval the agent decided is the factory's own, in a wake or
// unconfirmed in a member's turn: the merge request's approval goes to the
// workflow as factory-chat's, and no review is posted (the merge gate's
// review carries it at the merge). A red-checks request reads only the
// head's checks, with the turn's token. A resource request is decided as
// factory-chat. The events stay the woken or chatting member's, decided by
// the agent. What the member decides stays theirs: their review, their
// name.
func TestAnApprovalTheAgentDecidedIsTheFactorysOwn(t *testing.T) {
	inWake := func(t *testing.T, r *rig) actor {
		t.Helper()
		s, err := r.c.wakeSession(factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		return actor{s: s, repository: "sf/code", via: factoryd.ViaChat, wake: true, decider: "agent", level: policy.AutonomyAutonomous, mergeRule: policy.MergeAuto}
	}
	inTurn := func(t *testing.T, r *rig, decider string) actor {
		t.Helper()
		_, s := r.loggedIn(t)
		r.fg.calls = nil
		return actor{s: s, repository: "sf/code", via: factoryd.ViaChat, decider: decider, level: policy.AutonomyAutonomous, mergeRule: policy.MergeAuto}
	}
	approve := func(t *testing.T, r *rig, a actor, id int64) string {
		t.Helper()
		note, err := r.c.doApprove(t.Context(), a, id)
		if err != nil {
			t.Fatalf("approve %d: %v", id, err)
		}
		return note
	}
	approved := func(t *testing.T, r *rig, decider string) {
		t.Helper()
		var rows []factoryd.Event
		for _, e := range r.events.all() {
			if e.Kind == factoryd.EventMergeApproved {
				rows = append(rows, e)
			}
		}
		if len(rows) != 1 || rows[0].Actor != "sebastian" || rows[0].Detail["decider"] != decider {
			t.Fatalf("merge_approved rows = %+v, want one of sebastian decided by the %s", rows, decider)
		}
	}
	t.Run("merge in a wake", func(t *testing.T) {
		r := newRig(t)
		if note := approve(t, r, inWake(t, r), 4); note != "Approved pull request #9; factoryd merges it." {
			t.Fatalf("note = %q", note)
		}
		if !slices.Equal(r.fg.calls, []string{"SIGNAL approved t-m #9 by factory-chat"}) || len(r.fg.reviews) != 0 {
			t.Fatalf("calls %q, reviews %v: want the approval signalled as factory-chat's, no review", r.fg.calls, r.fg.reviews)
		}
		approved(t, r, "agent")
	})
	t.Run("merge with red checks in a wake", func(t *testing.T) {
		r := newRig(t)
		r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true}`)
		r.fg.statuses = map[string]string{"abc123": `{"state":"success","statuses":[{"context":"ci / check","status":"success"}]}`}
		approve(t, r, inWake(t, r), 4)
		if !slices.Equal(r.fg.calls, []string{"SIGNAL approved t-m #9 by factory-chat"}) || len(r.fg.reviews) != 0 {
			t.Fatalf("calls %q, reviews %v: want the approval signalled alone (the head's checks are Act's to read), no review", r.fg.calls, r.fg.reviews)
		}
		approved(t, r, "agent")
	})
	t.Run("resource in a wake", func(t *testing.T) {
		r := newRig(t)
		if note := approve(t, r, inWake(t, r), 3); note != "Approved the resource for its task." {
			t.Fatalf("note = %q", note)
		}
		if q := r.approvals.get(3); q.Status != "approved" || q.DecidedBy != "factory-chat" || len(r.fg.calls) != 0 {
			t.Fatalf("request 3 %s by %s, calls %q: want it approved by factory-chat with no Forgejo call", q.Status, q.DecidedBy, r.fg.calls)
		}
		approved(t, r, "agent")
	})
	t.Run("merge in a member's turn the agent decided", func(t *testing.T) {
		r := newRig(t)
		approve(t, r, inTurn(t, r, "agent"), 4)
		if !slices.Equal(r.fg.calls, []string{"SIGNAL approved t-m #9 by factory-chat"}) || len(r.fg.reviews) != 0 {
			t.Fatalf("calls %q, reviews %v: want the approval signalled as factory-chat's, no review", r.fg.calls, r.fg.reviews)
		}
		approved(t, r, "agent")
	})
	t.Run("merge the member decided", func(t *testing.T) {
		r := newRig(t)
		approve(t, r, inTurn(t, r, "member"), 4)
		if !slices.Equal(r.fg.calls, []string{"POST /api/v1/repos/sf/code/pulls/9/reviews Bearer access-1", "SIGNAL approved t-m #9 by sebastian"}) {
			t.Fatalf("calls %q: want the member's review and their approval", r.fg.calls)
		}
		approved(t, r, "member")
	})
}

// wakeCall is a stored tool call of a wake's turn: its name, result,
// whether it stored a proposal, and its refusal status.
type wakeCall struct {
	name, result string
	proposed     bool
	status       int
}

// mergeWake runs a merge case's wake on sebastian's inbox, or with inbox
// false on his own thread 1, at autonomous under merge rule rule, the
// model answering replies, and answers the rig, its chat and the turn's
// stored tool calls.
func mergeWake(t *testing.T, rule string, inbox bool, setup func(*rig), replies ...[]string) (*rig, *fakeChat, []wakeCall) {
	t.Helper()
	r, chat, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAutonomous, MergeRule: rule}}
	if setup != nil {
		setup(r)
	}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if !inbox {
		if _, err := chat.AddChatMessage(t.Context(), "sf/code", "sebastian", factoryd.ChatMessage{Role: "user", Content: "what is open?", Conversation: 1}); err != nil {
			t.Fatal(err)
		}
		conv = 1
	}
	g.replies = replies
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.EventCaseClimbed,
		"Wake: 1 case waits for the factory agent.\n#5: merge of PR #9, high risk", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 20)
	if err != nil {
		t.Fatal(err)
	}
	var calls []wakeCall
	for _, m := range rows {
		for _, c := range m.ToolCalls {
			calls = append(calls, wakeCall{name: c.Name, result: c.Result, proposed: c.Proposal != "", status: c.Status})
		}
	}
	return r, chat, calls
}

// The inbox decides no merge at merge rule human: a wake's approve_merge
// and deny_merge there refuse naming attach_analysis before any proposal
// is stored, and the request stays pending. A wake-flagged turn on the
// human's own thread, a fund's resume or a retry, proposes them as
// before, and at merge rule auto the inbox's wake decides the merge as the
// factory's own.
func TestWakeApproveMergeRefusedOnMergeRuleHuman(t *testing.T) {
	const refused = "Refused: A human approves merges on merge rule human: record what you found with `attach_analysis`."
	merges := []string{call(1, "approve_merge", `{"task_id":"t-m"}`, "deny_merge", `{"task_id":"t-m","action":"reject","note":"The column breaks the index."}`)}
	pending := func(t *testing.T, r *rig, chat *fakeChat, want int) {
		t.Helper()
		chat.mu.Lock()
		proposals := len(chat.proposals)
		chat.mu.Unlock()
		if q := r.approvals.get(4); proposals != want || q.Status != "pending" || len(r.fg.reviews) != 0 {
			t.Fatalf("%d proposals, request 4 %s, reviews %v: want %d proposals, the request pending, no review", proposals, q.Status, r.fg.reviews, want)
		}
	}

	r, chat, calls := mergeWake(t, policy.MergeHuman, true, nil, merges, []string{say("A human decides this merge.")})
	equal(t, "the inbox wake's calls at merge rule human", calls, []wakeCall{
		{name: "approve_merge", result: refused, status: http.StatusForbidden},
		{name: "deny_merge", result: refused, status: http.StatusForbidden}})
	pending(t, r, chat, 0)

	r, chat, calls = mergeWake(t, policy.MergeHuman, false, nil, merges)
	equal(t, "the own thread's wake calls at merge rule human", calls, []wakeCall{
		{name: "approve_merge",
			result: "Asked the human. This turn ends. Pressing “Do it” runs Approve a merge, #5 t-m \"Fix the cache. It drops entries.\". If another press or a message in this thread answers the ask first, nothing runs."},
		{name: "deny_merge", status: http.StatusConflict,
			result: "Refused: this turn asks the human already, and one ask ends it. Decide `deny_merge` yourself or leave it for the human's answer."}})
	pending(t, r, chat, 1)

	r, _, calls = mergeWake(t, policy.MergeAuto, true, nil,
		[]string{call(1, "approve_merge", `{"task_id":"t-m"}`)}, []string{say("Approved #5.")})
	equal(t, "the inbox wake's call at merge rule auto", calls, []wakeCall{
		{name: "approve_merge", result: "Approved pull request #9; factoryd merges it. It cannot be undone."}})
	if q := r.approvals.get(4); q.Status != "approved" || q.DecidedBy != factoryd.ChatUser {
		t.Fatalf("request 4 %s by %s, want approved by %s", q.Status, q.DecidedBy, factoryd.ChatUser)
	}
}

// A merge request whose case climbs its rungs takes no decision in the
// chat: in a human's thread approve_merge, deny_merge, rerun_checks,
// tell_card on the card in review and answer_criteria on the merge's
// criterion each refuse naming the case and its rung, before any
// proposal; in rung 2's wake approve_merge refuses naming the case's own
// ends. The card read says the case is open. The request stays pending.
func TestAClimbingMergeTakesNoDecisionInTheChat(t *testing.T) {
	climbing := func(r *rig, task string, approval float64) {
		r.tasks.mu.Lock()
		for i := range r.tasks.tasks {
			if k := &r.tasks.tasks[i]; k.ID == task {
				k.Status, k.PRNumber = "in-review", 9
			}
		}
		r.tasks.mu.Unlock()
		r.openCases = map[string][]factoryd.Case{task: {{ID: 41, TaskID: task, Repository: "sf/code", Kind: factoryd.CaseMergeApproval,
			Status: factoryd.CaseOpen, OwnerRung: 2, Problem: "Pull request #9 waits for a merge approval", Facts: map[string]any{"approval": approval}}}}
	}
	const waits = "The merge request of #5 waits on its case 41, open at rung 2: rung 2 decides it or hands it up, and only then is it the human's, in Needs you."
	r, _, g := newChatRig(t)
	climbing(r, "t-m", 4)
	for name, in := range map[string]toolInput{"approve_merge": {TaskID: "t-m"}, "deny_merge": {TaskID: "t-m", Note: "the index breaks", Action: "reject"},
		"rerun_checks": {TaskID: "t-m"}, "tell_card": {TaskID: "t-m", Text: "rename the flag"}} {
		if code, why := refused(t, r, name, in); code != http.StatusConflict || why != waits {
			t.Errorf("%s = %d %q, want 409 %q", name, code, why, waits)
		}
	}
	if got := reads(t, r, g, "card", `{"task_id":"t-m"}`); len(got) != 1 || !strings.Contains(got[0], "; its case 41 is open at rung 2, so no human decides it yet") {
		t.Errorf("the card read = %q, want it to say the merge's case is open", got)
	}
	if q := r.approvals.get(4); q.Status != "pending" {
		t.Errorf("request 4 is %s, want pending", q.Status)
	}

	r, _, g = newChatRig(t)
	humanRig(r)
	climbing(r, "t-int", 31)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	ck, s := r.loggedIn(t)
	met := `{"task_id":"t-int","action":"met","criterion":"pages_ok"}`
	g.replies = [][]string{{call(1, "answer_criteria", met)}, {say("It waits.")}}
	if _, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"pages_ok reads well"}}); !strings.Contains(events[0], "Refused: "+waits) {
		t.Errorf("answer_criteria on the climbing merge streams %q, want the refusal %q", events, waits)
	}

	r, _, calls := mergeWake(t, policy.MergeAuto, true, func(r *rig) { climbing(r, "t-m", 4) },
		[]string{call(1, "approve_merge", `{"task_id":"t-m"}`)}, []string{say("It is rung 2's case.")})
	equal(t, "the wake's call on the climbing merge", calls, []wakeCall{{name: "approve_merge", status: http.StatusConflict,
		result: "Refused: The merge request of #5 is case 41, open at rung 2: end it with `answer` and `case_id` 41, or with `attach_analysis`, `case_id` 41 and the recommended action."}})
	if q := r.approvals.get(4); q.Status != "pending" {
		t.Errorf("request 4 is %s after the wake, want pending", q.Status)
	}
}

// A human who approved first settled the merge: the wake's approve_merge
// finds no pending merge request and refuses naming the card's state, and
// attach_analysis finds the ask settled, naming who approved it.
func TestWakeApproveMergeAfterAHumanApprovedAnswers409(t *testing.T) {
	humanFirst := func(r *rig) {
		r.tasks.mu.Lock()
		for i := range r.tasks.tasks {
			if k := &r.tasks.tasks[i]; k.ID == "t-m" {
				k.Status, k.PRNumber = "in-review", 9
			}
		}
		r.tasks.mu.Unlock()
		_, s := r.loggedIn(t)
		if _, err := r.c.doApprove(t.Context(), actor{s: s, repository: "sf/code", via: factoryd.ViaConsole}, 4); err != nil {
			t.Fatalf("the human's approval: %v", err)
		}
		// the store's answer on a card whose merge request a human approved
		r.c.cfg.AttachAnalysis = func(_ context.Context, taskID, _, _ string, _ factoryd.Event) error {
			if q := r.approvals.get(4); q.TaskID == taskID && q.Status == "approved" {
				return &factoryd.AskSettledError{Word: "approved", By: q.DecidedBy}
			}
			return nil
		}
	}
	r, _, calls := mergeWake(t, policy.MergeAuto, true, humanFirst,
		[]string{call(1, ToolSchemaName, `{"name":"attach_analysis"}`)},
		[]string{call(1, "approve_merge", `{"task_id":"t-m"}`, "attach_analysis", `{"task_id":"t-m","found":"The column is added with its default."}`)},
		[]string{say("A human approved #5 already.")})
	equal(t, "the wake's calls after the human's approval", calls, []wakeCall{
		{name: ToolSchemaName, result: schemaResult(t, r, "ai-software-factory-code", "attach_analysis")},
		{name: "approve_merge", status: http.StatusConflict,
			result: "Refused: Card #5 passes the gates after its session, not a pending merge request: its gates run, and there is nothing to do until they end."},
		{name: "attach_analysis", status: http.StatusConflict,
			result: "Refused: The question of #5 is approved by sebastian. A settled ask is done. `escalate` files a new one when you need a human."}})
}

// By hand: a card the agent files in a human's turn goes out as its
// decider, factory-chat, with the project agent's token, and the
// card_filed row names the human the intake makes its author; the human's
// own filing goes out with their token.
func TestTheAgentsFilingInAHumansTurnIsTheChatBots(t *testing.T) {
	for _, c := range []struct{ decider, bearer string }{{"agent", "chat-token"}, {"member", "access-1"}} {
		t.Run(c.decider, func(t *testing.T) {
			r := newRig(t)
			_, s := r.loggedIn(t)
			r.fg.calls = nil
			a := actor{s: s, repository: "sf/code", via: factoryd.ViaChat, decider: c.decider}
			if _, n, err := r.c.doFileCard(t.Context(), a, "ai-software-factory-code", bumpBrief, 1, "direct", "a routine bump", "", "small", "", "", "", 0, 0, 0); err != nil || n != 41 {
				t.Fatalf("file = #%d, %v", n, err)
			}
			if !slices.Contains(r.fg.calls, "POST /api/v1/repos/sf/code/issues Bearer "+c.bearer) {
				t.Fatalf("calls %q: want the issue filed with %s", r.fg.calls, c.bearer)
			}
			var filed []factoryd.Event
			for _, e := range r.events.all() {
				if e.Kind == factoryd.EventCardFiled {
					filed = append(filed, e)
				}
			}
			if len(filed) != 1 || filed[0].Actor != "sebastian" || filed[0].IssueNumber != 41 {
				t.Fatalf("card_filed rows = %+v, want one of sebastian for #41", filed)
			}
		})
	}
}

// A card a wake files is the woken member's: the issue goes out as the
// chat bot, and the console's card_filed row, which the intake reads for
// the card's author (factoryd.Intake.Filings), names the member. When the
// row cannot be written the issue would be no card: the console comments
// why, closes it and refuses naming it.
func TestAWakesFilingIsTheWokenMembers(t *testing.T) {
	file := func(t *testing.T, r *rig) (int64, error) {
		t.Helper()
		s, err := r.c.wakeSession(factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		a := actor{s: s, repository: "sf/code", via: factoryd.ViaChat, wake: true, decider: "agent"}
		_, n, err := r.c.doFileCard(t.Context(), a, "ai-software-factory-code", bumpBrief, 1, "direct", "a routine bump", "", "small", "", "", "", 0, 0, 0)
		return n, err
	}
	t.Run("recorded", func(t *testing.T) {
		r := newRig(t)
		if n, err := file(t, r); err != nil || n != 41 {
			t.Fatalf("file = #%d, %v", n, err)
		}
		if !slices.Contains(r.fg.calls, "POST /api/v1/repos/sf/code/issues Bearer chat-token") {
			t.Fatalf("calls %q: want the issue filed with the chat token", r.fg.calls)
		}
		var filed []factoryd.Event
		for _, e := range r.events.all() {
			if e.Kind == factoryd.EventCardFiled {
				filed = append(filed, e)
			}
		}
		if len(filed) != 1 || filed[0].Actor != "sebastian" || filed[0].IssueNumber != 41 || filed[0].Repository != "sf/code" {
			t.Fatalf("card_filed rows = %+v, want one of sebastian for sf/code#41", filed)
		}
		if len(r.fg.patched) != 0 {
			t.Fatalf("patched %q: want the recorded filing left open", r.fg.patched)
		}
	})
	t.Run("not recorded", func(t *testing.T) {
		r := newRig(t)
		r.events.fail = errors.New("the database is down")
		n, err := file(t, r)
		var no *refusal
		if !errors.As(err, &no) || no.msg != "The factory could not record the filing of sf/code#41, so it is no card. The issue is closed. File the card again." || n != 0 {
			t.Fatalf("file = #%d, %v", n, err)
		}
		if got := r.fg.commentBodies("/api/v1/repos/sf/code/issues/41/comments"); !slices.Equal(got, []string{"factoryd could not record this filing, so it is no card: the project agent closed it."}) {
			t.Fatalf("comments on #41 = %q", got)
		}
		if !slices.Equal(r.fg.patched, []string{`/api/v1/repos/sf/code/issues/41 {"state":"closed"}`}) ||
			!slices.Contains(r.fg.calls, "PATCH /api/v1/repos/sf/code/issues/41 Bearer chat-token") {
			t.Fatalf("patched %q, calls %q: want #41 closed as the chat bot", r.fg.patched, r.fg.calls)
		}
	})
}

// A merge denial the agent decided goes out under the chat identity,
// whoever is online: in a member's turn at full auto the change request's
// review, and the rejection's comment and close, carry the chat token, and
// the request is decided by factory-chat. The member's own denial stays
// theirs.
func TestTheAgentsMergeDenialIsTheChatBots(t *testing.T) {
	for _, tc := range []struct {
		action, decider, bearer, by string
	}{
		{"request_changes", "agent", "Bearer chat-token", "factory-chat"},
		{"request_changes", "member", "Bearer access-1", "sebastian"},
		{"reject", "agent", "Bearer chat-token", "factory-chat"},
		{"reject", "member", "Bearer access-1", "sebastian"},
	} {
		t.Run(tc.action+" by the "+tc.decider, func(t *testing.T) {
			r := newRig(t)
			_, s := r.loggedIn(t)
			r.fg.calls = nil
			a := actor{s: s, repository: "sf/code", via: factoryd.ViaChat, decider: tc.decider, level: policy.AutonomyAutonomous, mergeRule: policy.MergeAuto}
			if _, err := r.c.doDeny(t.Context(), a, 4, tc.action, "Split the handler."); err != nil {
				t.Fatalf("deny: %v", err)
			}
			want := []string{"POST /api/v1/repos/sf/code/pulls/9/reviews " + tc.bearer}
			if tc.action == "reject" {
				want = []string{"POST /api/v1/repos/sf/code/issues/9/comments " + tc.bearer, "PATCH /api/v1/repos/sf/code/pulls/9 " + tc.bearer}
			}
			if !slices.Equal(r.fg.calls, want) {
				t.Fatalf("calls %q, want %q", r.fg.calls, want)
			}
			if rv := r.fg.reviews; tc.action == "request_changes" && (rv[0]["event"] != "REQUEST_CHANGES" || rv[0]["body"] != "Split the handler." || rv[0]["commit_id"] != "abc123") {
				t.Fatalf("review = %v", rv)
			}
			if q := r.approvals.get(4); q.Status != "denied" || q.DecidedBy != tc.by {
				t.Fatalf("request 4 %s by %s, want denied by %s", q.Status, q.DecidedBy, tc.by)
			}
		})
	}
}

// The project agent's approve_merge of a merge whose review did not run
// refuses with the state and the fitting action; the request stays
// pending and nothing signals the workflow.
func TestWakeApproveMergeRefusedWhenReviewDidNotRun(t *testing.T) {
	const refused = "Refused: The review and the audit did not run, so the project agent cannot approve this merge. " +
		"Leave the call to a human, or deny the merge with a request for changes (deny_merge with request_changes), which sends the card back so the gates run on its next head."
	r, _, calls := mergeWake(t, policy.MergeAuto, true, func(r *rig) {
		r.c.cfg.CheckMerge = func(context.Context, string, int64, string) error {
			return &factoryd.UnreviewedMergeError{Stages: []string{"review", "audit"}}
		}
	}, []string{call(1, "approve_merge", `{"task_id":"t-m"}`)}, []string{say("Left to a human.")})
	equal(t, "the wake's call", calls, []wakeCall{{name: "approve_merge", result: refused, status: http.StatusConflict}})
	if q := r.approvals.get(4); q.Status != "pending" {
		t.Fatalf("request 4 is %s, want pending", q.Status)
	}
}

// A push that lands between the console's check and the signal makes
// ApproveMerge refuse: the wake answers the same 409 and the request stays
// pending.
func TestWakeApproveMergeRefusedAtTheSignal(t *testing.T) {
	const refused = "Refused: The audit did not run, so the project agent cannot approve this merge. " +
		"Leave the call to a human, or deny the merge with a request for changes (deny_merge with request_changes), which sends the card back so the gates run on its next head."
	r, _, calls := mergeWake(t, policy.MergeAuto, true, func(r *rig) {
		r.c.cfg.ApproveMerge = func(context.Context, string, int64, string) error {
			return &factoryd.UnreviewedMergeError{Stages: []string{"audit"}}
		}
	}, []string{call(1, "approve_merge", `{"task_id":"t-m"}`)}, []string{say("Left to a human.")})
	equal(t, "the wake's call", calls, []wakeCall{{name: "approve_merge", result: refused, status: http.StatusConflict}})
	if q := r.approvals.get(4); q.Status != "pending" {
		t.Fatalf("request 4 is %s, want pending", q.Status)
	}
}

// bumpBrief is the brief of the dependency bump a wake files.
var bumpBrief = factoryd.BriefText{Title: "Bump the dep", Why: "So the build takes the dep's security fix.",
	Summary: "It bumps the dep in go.mod. The build checks it.", Body: "Bump it.\n\nAcceptance:\n- go build passes"}
