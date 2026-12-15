package console

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A turn does not wait the provider's minutes between its retries: a test
// scripts them away.
func init() { providerWait = func(int) time.Duration { return 0 } }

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

// A wake is the project agent's own turn: every Forgejo call of it goes out as factory-chat
// with the project's chat token. The woken member's login, whose tokens here are expiring, is
// neither read nor refreshed.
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
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed,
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

// The inbox decides no merge at merge rule human: a wake's approve_merge and deny_merge
// there refuse naming attach_analysis before any proposal is stored. A wake-flagged turn on
// the human's own thread proposes them as before, and at merge rule auto the wake decides.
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
	if q := r.approvals.get(4); q.Status != "approved" || q.DecidedBy != kernel.ChatUser {
		t.Fatalf("request 4 %s by %s, want approved by %s", q.Status, q.DecidedBy, kernel.ChatUser)
	}
}
