package console

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
// with the project's chat token. The woken human's login, whose tokens here are expiring, is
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
	spy := r.spySessions()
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
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if granted != 0 || spy.reads != 0 || spy.tokens != 0 {
		t.Errorf("the wake made %d token grants, %d session reads and %d token updates; want none", granted, spy.reads, spy.tokens)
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
func mergeWake(t *testing.T, rule string, inbox bool, setup func(*rig), replies ...[]string) (*rig, *messenger.Store, []wakeCall) {
	t.Helper()
	rigStores.Delete(t.Name()) // each wake starts on an emptied store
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
		if _, err := chat.AddChatMessage(t.Context(), "sf/code", "sebastian", messenger.ChatMessage{Role: "user", Content: "what is open?", Conversation: 1}); err != nil {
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
// there refuse naming hand_up, a case's wake's door, before any proposal is stored. A wake-flagged turn on
// the human's own thread proposes them as before, and at merge rule auto the wake decides.
func TestWakeApproveMergeRefusedOnMergeRuleHuman(t *testing.T) {
	const refused = "Refused: A human approves merges on merge rule human: hand the case up with `hand_up`, with what you found."
	merges := []string{call(1, "approve_merge", `{"task_id":"t-m"}`, "deny_merge", `{"task_id":"t-m","action":"reject","note":"The column breaks the index."}`)}
	pending := func(t *testing.T, r *rig, chat *messenger.Store, want int) {
		t.Helper()
		var proposals int
		r.sql(t, `SELECT count(*) FROM chat_proposals`, &proposals)
		if q := r.approval(t, 4); proposals != want || q.Status != "pending" || len(r.fg.reviews) != 0 {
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
			result: "Refused: this turn's ask stands already, and one ask ends a turn: offer `deny_merge` once the human has answered it."}})
	pending(t, r, chat, 1)

	r, _, calls = mergeWake(t, policy.MergeAuto, true, nil,
		[]string{call(1, "approve_merge", `{"task_id":"t-m"}`)}, []string{say("Approved #5.")})
	equal(t, "the inbox wake's call at merge rule auto", calls, []wakeCall{
		{name: "approve_merge", result: "Approved pull request #9; factoryd merges it. It cannot be undone."}})
	if q := r.approval(t, 4); q.Status != "approved" || q.DecidedBy != kernel.ChatUser {
		t.Fatalf("request 4 %s by %s, want approved by %s", q.Status, q.DecidedBy, kernel.ChatUser)
	}
}

func TestACaseWakesAnswerCriteriaOnACardWithNoCriteriaRequestNamesItsMergeCase(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeAuto}}
	open, err := r.pg.OpenCasesOf(t.Context(), "t-m")
	if err != nil || len(open) != 1 || open[0].Kind != casekinds.CaseMergeApproval {
		t.Fatalf("the rig's cases of #5 = %+v, %v; want its merge case", open, err)
	}
	c := open[0]
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE cases SET status = 'open', owner_rung = 2 WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	r.c.cfg.AttachAnalysis = func(context.Context, string, string, string, kernel.Event) error { return nil }
	r.c.cfg.HandUpRung2 = func(ctx context.Context, _ string, id int64, _ string, _ factoryd.RungTwoRecommendation, _ []cases.CaseRead) (int64, error) {
		_, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET owner_rung = 3 WHERE id = $1`, id)
		return id, err
	}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	analysis := fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"found":"The diff matches the card.","recommendation":"merge it"}`, c.ID)
	g.replies = [][]string{{call(1, "answer_criteria", `{"action":"confirm","task_id":"t-m"}`)}, {say("I hand it up.")}, {call(2, "hand_up", analysis)}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #5.", []string{"t-m"}, c.ID); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 30)
	if err != nil {
		t.Fatal(err)
	}
	var result string
	var status int
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			if tc.Name == "answer_criteria" {
				result, status = tc.Result, tc.Status
			}
		}
	}
	decide := fmt.Sprintf("decide it with `answer` and `case_id` %d", c.ID)
	if status != http.StatusConflict || !strings.Contains(result, "has no pending criteria request") || !strings.Contains(result, decide) ||
		strings.Contains(result, "holds the plan's criteria case") {
		t.Fatalf("answer_criteria = %d %q; want 409 naming no pending criteria request and %q", status, result, decide)
	}
}

// A read of a wake's reply that a stopped factoryd left in progress runs
// again on the thread of the reply, with the reader's statement; a read the
// store no longer lists starts nothing.
func TestResumeReadsStartsTheReadOnTheRepliesThread(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.loggedIn(t)
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := chat.AddChatMessage(t.Context(), "sf/code", "sebastian", messenger.ChatMessage{Role: "assistant", Content: "Plan #12 waits on four answers.", Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	open := []cases.Case{{ID: 77, Repository: "sf/code", StateKey: strconv.FormatInt(reply, 10)}}
	r.c.cfg.OpenWakeReads = func(context.Context) ([]cases.Case, error) { return open, nil }
	r.c.cfg.WakeReplyFirstRead = func(context.Context, int64) (cases.CaseStep, error) {
		return cases.CaseStep{Decision: factoryd.ReplyTell, Found: "Plan #12 waits on four answers."}, nil
	}
	g.replies = [][]string{{say("Nothing to do.")}}
	r.c.ResumeReads(t.Context())
	if !waitFor(t, 5*time.Second, func() bool { return len(g.calls()) == 1 }) {
		t.Fatalf("the resumed read made %d model calls; want 1", len(g.calls()))
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 || rows[1].Role != "user" || rows[1].BirthKind != kernel.EventCaseClimbed || !strings.HasPrefix(rows[1].Content, "Case 77: a wake turn of this project's chat chose tell, with the text below.") {
		t.Fatalf("rows after the reply = %+v; want the reader's statement of case 77 as the next user row", rows)
	}
}

// wakeReads records what a watch's wake hands on: the cases it opens, by
// their key and text, and the reads it ends, by case and outcome.
type wakeReads struct {
	mu     sync.Mutex
	opened []string
	read   []string
}

func (w *wakeReads) seen() ([]string, []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.opened), slices.Clone(w.read)
}

// A watched card's wake decides its own end with read_reply: nothing ends
// it with no case and no further call. Text alone is refused once, and
// text it still ends with opens a case as a tell. A tell by read_reply
// opens the case on the wake's row and starts the read on premium, whose
// statement names the wake's decision.
func TestAWatchWakeDecidesItsOwnEnd(t *testing.T) {
	newWake := func(t *testing.T, second bool) (*rig, *chatGateway, *wakeReads, int64) {
		r, chat, g := newChatRig(t)
		r.loggedIn(t)
		conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		w := &wakeReads{}
		r.c.cfg.OpenWakeReply = func(_ context.Context, _, key, text string) (int64, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.opened = append(w.opened, key+" "+text)
			return 77, nil
		}
		r.c.cfg.ReadWakeReply = func(_ context.Context, id int64, outcome, found string, _ map[string]any) (bool, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.read = append(w.read, strconv.FormatInt(id, 10)+" "+outcome+" "+found)
			return second, nil
		}
		r.c.cfg.WakeReplyFirstRead = func(context.Context, int64) (cases.CaseStep, error) {
			return cases.CaseStep{Decision: factoryd.ReplyTell, Found: "#5 waits for its review."}, nil
		}
		return r, g, w, conv
	}
	wake := func(t *testing.T, r *rig, conv int64) {
		if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.WakeCard, "The watched card #5 moved.", []string{"t-m"}); err != nil {
			t.Fatalf("StartWake: %v", err)
		}
	}
	t.Run("nothing", func(t *testing.T) {
		r, g, w, conv := newWake(t, false)
		g.replies = [][]string{{call(1, "read_reply", `{"outcome":"nothing","text":"#5 moved into review."}`)}}
		wake(t, r, conv)
		opened, read := w.seen()
		if n := len(g.calls()); n != 1 || len(opened) != 0 || len(read) != 0 {
			t.Fatalf("%d model calls, opened %q, read %q; want 1 call and no case", n, opened, read)
		}
	})
	t.Run("text twice", func(t *testing.T) {
		r, g, w, conv := newWake(t, false)
		// words that put a choice to the human are text as any other: the refusal names
		// read_reply, and the refusal stays in the thread as the factory's row
		said := "Nothing needs you. #25 has waited 41 minutes for your choice."
		g.replies = [][]string{{say(said)}, {say("#5 waits for its review.")}}
		wake(t, r, conv)
		calls := g.calls()
		if len(calls) != 2 {
			t.Fatalf("%d model calls, want 2", len(calls))
		}
		msgs := messages(t, calls[1])
		equal(t, "the refusal", msgs[len(msgs)-1]["content"], wakeTextRefusal)
		opened, read := w.seen()
		rows, err := r.pg.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, m := range rows[1:] {
			kept = append(kept, m.Role+" "+m.Kind+": "+m.Content)
		}
		equal(t, "the thread after the wake", kept, []string{"assistant : " + said, "assistant refusal: " + wakeTextRefusal, "assistant : #5 waits for its review."})
		trn := &turn{upto: rows[len(rows)-1].ID}
		var replayed []string
		for _, m := range trn.replay(rows[1:3]) {
			replayed = append(replayed, m.Role+": "+m.Content)
		}
		equal(t, "a later turn's replay of the refused reply", replayed, []string{"assistant: [said at " + saidAt(rows[1].At) + "] " + said, "user: [the factory refused your reply] " + wakeTextRefusal})
		if len(opened) != 1 || opened[0] != strconv.FormatInt(rows[0].ID, 10)+" #5 waits for its review." || !slices.Equal(read, []string{"77 tell #5 waits for its review."}) {
			t.Fatalf("opened %q, read %q; want the second text opened on the wake's row %d and read as a tell", opened, read, rows[0].ID)
		}
	})
	t.Run("tell", func(t *testing.T) {
		r, g, w, conv := newWake(t, true)
		g.replies = [][]string{{call(1, "read_reply", `{"outcome":"tell","text":"#5 waits for its review."}`)}, {say("Read.")}}
		wake(t, r, conv)
		if !waitFor(t, 5*time.Second, func() bool { return len(g.calls()) == 2 }) {
			t.Fatalf("%d model calls, want the wake's and the read's", len(g.calls()))
		}
		opened, read := w.seen()
		rows, err := r.pg.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(opened) != 1 || opened[0] != strconv.FormatInt(rows[0].ID, 10)+" #5 waits for its review." || !slices.Equal(read, []string{"77 tell #5 waits for its review."}) {
			t.Fatalf("opened %q, read %q; want the case on the wake's row %d, read as a tell", opened, read, rows[0].ID)
		}
		msgs := messages(t, g.calls()[1])
		if last := msgs[len(msgs)-1]["content"].(string); !strings.HasPrefix(last, "Case 77: a wake turn of this project's chat chose tell, with the text below.") {
			t.Fatalf("the read's statement = %q", last)
		}
	})
}

// A turn's cost goes on the cases it served, its own wake's: a human's
// turn between the wakes books on none, a wake queued behind it keeps its
// case for its own turn, which books its own cost. A failed turn's cost
// waits for its retry, which books both on the failed turn's case.
func TestATurnBooksItsCostOnTheCasesItServed(t *testing.T) {
	var b wakeBooks
	b.add("k", []int64{13275})
	b.add("k", []int64{13273})
	if served, _ := b.spend("k", 0.03, true, nil); served != nil {
		t.Fatalf("a human's turn on the thread booked on %v, want no case", served)
	}
	served, eur := b.spend("k", 0.18, true, []int64{13275})
	if !slices.Equal(served, []int64{13275}) || eur != 0.18 {
		t.Fatalf("the reader's turn booked %v EUR on %v, want 0.18 on 13275", eur, served)
	}
	served, eur = b.spend("k", 0.09, true, []int64{13273})
	if !slices.Equal(served, []int64{13273}) || eur != 0.09 {
		t.Fatalf("the queued wake's turn booked %v EUR on %v, want 0.09 on 13273", eur, served)
	}
	if served, eur = b.spend("k", 0.05, true, nil); served != nil || eur != 0 {
		t.Fatalf("a turn on a settled thread booked %v EUR on %v, want nothing", eur, served)
	}
	b.add("k", []int64{7})
	if served, _ = b.spend("k", 0.04, false, []int64{7}); served != nil {
		t.Fatalf("a failed turn booked on %v, want nothing before its retry", served)
	}
	if served, eur = b.spend("k", 0.06, true, nil); !slices.Equal(served, []int64{7}) || eur != 0.1 {
		t.Fatalf("the retry booked %v EUR on %v, want 0.10 on 7", eur, served)
	}
}

// read_reply stands in every turn's tool list. A turn it does not end is
// refused with how that turn ends: a human's in text, a case's wake that
// holds its case by its case's tools. A wake whose end is plain text, a
// timer's or a case's whose case is out of its hands, ends at it with its
// text as the reply, and no further call follows.
func TestReadReplyEndsAWakeThatHoldsNoCaseAndNamesHowAnyOtherTurnEnds(t *testing.T) {
	const only = " `read_reply` ends only a wake that holds no case, or the read of a wake's reply."
	readReply := call(1, "read_reply", `{"outcome":"nothing"}`)
	refusal := func(t *testing.T, g *chatGateway) string {
		t.Helper()
		calls := g.calls()
		if len(calls) != 2 {
			t.Fatalf("%d model calls, want 2", len(calls))
		}
		msgs := messages(t, calls[1])
		for _, m := range msgs {
			if m["role"] == "tool" {
				return m["content"].(string)
			}
		}
		t.Fatalf("no tool result in %v", msgs)
		return ""
	}
	// ended is what the one model call's wake left in the thread: each
	// row's content, or its read_reply result
	ended := func(t *testing.T, chat *messenger.Store, g *chatGateway, conv int64) []string {
		t.Helper()
		if n := len(g.calls()); n != 1 {
			t.Fatalf("%d model calls, want 1", n)
		}
		rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range rows[1:] {
			if len(m.ToolCalls) > 0 {
				got = append(got, m.ToolCalls[0].Name+": "+m.ToolCalls[0].Result)
			} else {
				got = append(got, m.Content)
			}
		}
		return got
	}
	t.Run("a human's turn", func(t *testing.T) {
		r, _, g := newChatRig(t)
		ck, s := r.loggedIn(t)
		g.replies = [][]string{{readReply}, {say("Two cards wait.")}}
		chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
		equal(t, "the refusal", refusal(t, g), "Refused: This turn answers a human, who reads your text: answer in text."+only)
	})
	t.Run("a timer's wake", func(t *testing.T) {
		r, chat, g := newChatRig(t)
		r.loggedIn(t)
		conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		g.replies = [][]string{{call(1, "read_reply", `{"case_id":3,"outcome":"nothing"}`)}, {say("#5 is green.")}}
		if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.WakeTimer, "Timer: check #5's checks.", nil); err != nil {
			t.Fatal(err)
		}
		equal(t, "the thread", ended(t, chat, g, conv), []string{"read_reply: This turn ends. It cannot be undone."})
	})
	t.Run("a case's wake", func(t *testing.T) {
		r, chat, g := newChatRig(t)
		r.loggedIn(t)
		conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		c, _, err := r.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-m", Repository: "sf/code", Kind: casekinds.CaseMergeApproval, StateKey: "1", Problem: "#5 waits for a merge approval."})
		if err == nil {
			_, err = r.pg.DB().ExecContext(t.Context(), `UPDATE cases SET owner_rung = 2 WHERE id = $1`, c.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		// its text end with the case held comes to the turn's last call
		g.replies = [][]string{{readReply}, {say("Approved.")}, {say("Approved.")}}
		if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #5.", []string{"t-m"}, c.ID); err != nil {
			t.Fatal(err)
		}
		calls := g.calls()
		equal(t, "the model calls", len(calls), 3)
		var refused string
		for _, m := range messages(t, calls[1]) {
			if m["role"] == "tool" {
				refused = m["content"].(string)
			}
		}
		equal(t, "the refusal", refused, "Refused: This turn holds case "+strconv.FormatInt(c.ID, 10)+": end it with `answer` or `hand_up` and its `case_id`, as the wake says."+only)
	})
	t.Run("a case's wake after the hand-up", func(t *testing.T) {
		r, chat, g := newChatRig(t)
		r.loggedIn(t)
		conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		c, _, err := r.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-m", Repository: "sf/code", Kind: casekinds.CaseMergeApproval, StateKey: "1", Problem: "#5 waits for a merge approval."})
		if err == nil {
			_, err = r.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: "agent", Found: "handed up"})
		}
		if err == nil {
			err = r.pg.ToHuman(t.Context(), c.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		g.replies = [][]string{{call(1, "read_reply", `{"outcome":"tell","text":"#5 waits for your merge approval."}`)}, {say("Handed up.")}}
		if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #5.", []string{"t-m"}, c.ID); err != nil {
			t.Fatal(err)
		}
		equal(t, "the thread", ended(t, chat, g, conv), []string{"#5 waits for your merge approval.", "read_reply: This turn ends. It cannot be undone."})
	})
}

// A human's message that joins a watch's wake on their own thread turns
// its text into the human's answer: the text is not refused and opens no
// case.
func TestAWatchWakeAHumanJoinedAnswersInText(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	var opened []string
	var mu sync.Mutex
	r.c.cfg.OpenWakeReply = func(_ context.Context, _, key, text string) (int64, error) {
		mu.Lock()
		defer mu.Unlock()
		opened = append(opened, key+" "+text)
		return 77, nil
	}
	r.c.cfg.ReadWakeReply = func(context.Context, int64, string, string, map[string]any) (bool, error) { return false, nil }
	// the last reply stands for a refused text's second try
	g.replies = [][]string{{say("Watching #5.")}, {call(1, "board", `{}`)}, {say("#5 merged; nothing waits on you.")}, {say("#5 merged.")}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"watch #5"}})
	conv, err := chat.CurrentConversation(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.hold, g.arrived = make(chan struct{}), make(chan struct{}, 4)
	done := make(chan error, 1)
	go func() {
		done <- r.c.StartWake(context.Background(), "ai-software-factory-code", "sebastian", conv, factoryd.WakeCard, "The watched card #5 moved.", []string{"t-m"})
	}()
	<-g.arrived
	_, events, _, err := postStream(r, ck, s, chatPath, url.Values{"message": {"did #5 merge?"}})
	close(g.hold)
	if err := <-done; err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	if err != nil || !slices.ContainsFunc(events, func(e string) bool { return strings.HasPrefix(e, "joined ") }) {
		t.Fatalf("the human's message: %v, events %q; want it joined to the wake", err, events)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := len(g.calls()); n != 3 || len(opened) != 0 {
		t.Fatalf("%d model calls, opened %q; want the human's turn, the wake's two calls and no case", n, opened)
	}
}

// A case's wake whose case was withdrawn by another's hand makes no call after it: the turn ends
// on a row that names the case, and the model is never called.
func TestACaseWakeWhoseCaseWasWithdrawnMakesNoCall(t *testing.T) {
	r, chat, g := newChatRig(t)
	c, _, err := r.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-m", Repository: "sf/code", Kind: casekinds.CaseSessionCap, StateKey: "cap", Problem: "#5 is at its session cap."})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pg.WithdrawCase(t.Context(), c.ID, "a writer's comment moved the card on"); err != nil {
		t.Fatal(err)
	}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{say("never said")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #5.", []string{"t-m"}, c.ID); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(g.calls()); n != 0 {
		t.Fatalf("%d model calls, want none", n)
	}
	equal(t, "the turn's row", rows[len(rows)-1].Content, fmt.Sprintf("The turn stopped before its next call: case %d was withdrawn, so no case waits for it.", c.ID))
}

// A merge case at rung 2 is decided in its own wake alone, through either door: a watch's wake
// on its card is refused the approval and the hand-up alike, in one sentence that tells it what
// to do and names the case, and the case stays at rung 2. The case's own wake is told to decide
// it with answer or hand_up.
func TestACaseAtRung2IsDecidedInItsOwnWakeAlone(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeAuto}}
	// the rig's merge case of request 4 stands at rung 2 instead of at the human
	open, err := r.pg.OpenCasesOf(t.Context(), "t-m")
	if err != nil || len(open) != 1 || open[0].Kind != casekinds.CaseMergeApproval {
		t.Fatalf("the rig's cases of #5 = %+v, %v; want its merge case", open, err)
	}
	c := open[0]
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE cases SET status = 'open', owner_rung = 2, next_wake_at = '2026-12-23 08:01:22+00' WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	var handedUp []int64
	r.c.cfg.AttachAnalysis = func(context.Context, string, string, string, kernel.Event) error { return nil }
	r.c.cfg.HandUpRung2 = func(ctx context.Context, _ string, id int64, _ string, _ factoryd.RungTwoRecommendation, _ []cases.CaseRead) (int64, error) {
		handedUp = append(handedUp, id)
		_, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET owner_rung = 3 WHERE id = $1`, id)
		return id, err
	}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	analysis := fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"found":"The diff matches the card.","recommendation":"merge it"}`, c.ID)
	g.replies = [][]string{{call(1, "approve_merge", `{"task_id":"t-m"}`, "tool_schema", `{"name":"attach_analysis"}`)}, {call(3, "attach_analysis", analysis)},
		{say("I leave it to its wake.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.WakeCard, "The watched card #5 moved.", []string{"t-m"}); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	held := fmt.Sprintf("Refused: Case %d of #5 is decided in its own wake, not in this turn: leave it, and decide it there with `answer` or `hand_up` and `case_id` %d. "+
		"Its wake comes again when an action it lacks comes on offer, such as `approve_merge` on green checks; at 08:01 UTC it goes to a human.", c.ID, c.ID)
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 20)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			results[tc.Name] = tc.Result
		}
	}
	equal(t, "the watch's doors", []string{results["approve_merge"], results["attach_analysis"]}, []string{held, held})
	if k, err := r.pg.CaseByID(t.Context(), c.ID); err != nil || k.Status != cases.CaseOpen || k.OwnerRung != 2 || len(handedUp) != 0 {
		t.Fatalf("the case after the watch's turn = %+v, %v, handed up %v; want it open at rung 2", k, err, handedUp)
	}
	// a hand-up that names no case takes the card's case on its rungs, which is held alike
	g.replies = [][]string{{call(2, "attach_analysis", `{"task_id":"t-m","found":"The diff matches the card.","recommendation":"merge it"}`)}, {say("I leave it to its wake.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.WakeCard, "The watched card #5 moved again.", []string{"t-m"}); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	if rows, err = chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 30); err != nil {
		t.Fatal(err)
	}
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			results[tc.Name] = tc.Result
		}
	}
	equal(t, "the watch's hand-up with no case named", results["attach_analysis"], held)
	if k, err := r.pg.CaseByID(t.Context(), c.ID); err != nil || k.Status != cases.CaseOpen || k.OwnerRung != 2 || len(handedUp) != 0 {
		t.Fatalf("the case after the second watch's turn = %+v, %v, handed up %v; want it open at rung 2", k, err, handedUp)
	}

	// the text leaves the case open, so the turn's last call hands it up
	g.replies = [][]string{{call(1, "approve_merge", `{"task_id":"t-m"}`)}, {say("I decide it with answer.")}, {call(2, "hand_up", analysis)}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #5.", []string{"t-m"}, c.ID); err != nil {
		t.Fatalf("the case's wake: %v", err)
	}
	rows, err = chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 30)
	if err != nil {
		t.Fatal(err)
	}
	var last string
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			if tc.Name == "approve_merge" {
				last = tc.Result
			}
		}
	}
	equal(t, "the case's own wake", last, fmt.Sprintf("Refused: The merge request of #5 is case %d: decide it with `answer` and `case_id` %d, or hand it up with `hand_up`, `case_id` %d and the recommended action.", c.ID, c.ID, c.ID))
	equal(t, "the hand-up of its last call", handedUp, []int64{c.ID})
}

// The read on premium of a wake's tell holds read_reply and the reads that
// judge the text, no more: a decision on another case is refused, with how
// the read ends, as is handled, since the read acts on nothing, and the
// read passes the text on to the human.
func TestTheReadOfATellHoldsOnlyItsReadsAndReadReply(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.loggedIn(t)
	g.alias = policy.Premium
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := r.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-m", Repository: "sf/code", Kind: casekinds.CaseWakeReply, StateKey: "1", Problem: "#5 waits for its review."})
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	var mu sync.Mutex
	r.c.cfg.WakeReplyRead = func(context.Context, int64) (int, error) { return 2, nil }
	r.c.cfg.WakeReplyFirstRead = func(context.Context, int64) (cases.CaseStep, error) {
		return cases.CaseStep{Decision: factoryd.ReplyTell, Found: "#5 waits for its review."}, nil
	}
	r.c.cfg.ReadWakeReply = func(_ context.Context, id int64, outcome, found string, _ map[string]any) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, strconv.FormatInt(id, 10)+" "+outcome+" "+found)
		return false, nil
	}
	id := strconv.FormatInt(c.ID, 10)
	g.replies = [][]string{
		{call(1, "answer", `{"case_id":13361,"answer":"factory"}`)},
		{call(2, "read_reply", `{"case_id":`+id+`,"outcome":"handled"}`)},
		{call(3, "read_reply", `{"case_id":`+id+`,"outcome":"tell","text":"#5 waits for its review."}`)},
	}
	statement, err := r.c.replyStatement(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, statement, nil, c.ID); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 3 {
		t.Fatalf("%d model calls, want 3", len(calls))
	}
	var tools []string
	for _, tool := range calls[0]["tools"].([]any) {
		tools = append(tools, tool.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	equal(t, "tools", tools, []string{"find_cards", "card", "history", "board_digest", "costs", "pr", "session", "ci", "alerts", "inbox", "read_reply"})
	words := 0
	for _, tool := range calls[0]["tools"].([]any) {
		f := tool.(map[string]any)["function"].(map[string]any)
		params, _ := f["parameters"].(map[string]any)
		words += prompts.ToolWords(prompts.Tool{Description: f["description"].(string), Parameters: params})
	}
	if p, _ := prompts.ProfileOf(readStep, policy.StepChange{}); words > p.BudgetToolWords {
		t.Errorf("the read's tools hold %d words, over budget_tool_words %d", words, p.BudgetToolWords)
	}
	msgs := messages(t, calls[1])
	equal(t, "the refusal", msgs[len(msgs)-1]["content"], "Refused: this read passes, rewrites or drops the text, and `answer` is none of its tools: "+
		"end it with `read_reply` and `case_id` "+id+". A decision on a card or another case is made in that case's own turn.")
	msgs = messages(t, calls[2])
	equal(t, "the refused handled", msgs[len(msgs)-1]["content"], "Refused: `outcome`: this read acts on nothing: tell or ask passes the text, as written or rewritten, and nothing drops it.")
	mu.Lock()
	defer mu.Unlock()
	equal(t, "the read's end", read, []string{id + " tell #5 waits for its review."})
}

// lastCallWake is a merge case's wake at rung 2 at full auto on a fresh
// thread, which fetched no tool's schema: the turn's first reply, in
// text, leaves the case open, so its last call follows, and replies are
// the replies after it, each made of the case's id. The hand-up refuses
// the first refuse recommendations it is given and records the rest; an
// answer resolves the case, but for one of an action that cannot be undone
// without confirm, which Act holds. It answers the case, the model's calls,
// the hand-ups, each "<case> <unjudged> <found>", and the thread's tool
// results.
func lastCallWake(t *testing.T, refuse int, replies ...func(id int64) string) (cases.Case, []map[string]any, []string, []string) {
	t.Helper()
	rigStores.Delete(t.Name())
	r, chat, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyFullAuto, MergeRule: policy.MergeAuto}}
	open, err := r.pg.OpenCasesOf(t.Context(), "t-m")
	if err != nil || len(open) != 1 {
		t.Fatalf("the rig's cases of #5 = %+v, %v; want its merge case", open, err)
	}
	c := open[0]
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE cases SET status = 'open', owner_rung = 2 WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	var handed []string
	r.c.cfg.HandUpRung2 = func(ctx context.Context, _ string, id int64, found string, rec factoryd.RungTwoRecommendation, _ []cases.CaseRead) (int64, error) {
		if !rec.Unjudged && refuse > 0 {
			refuse--
			return 0, factoryd.ErrActRefused("`approve_merge` is yours to take at full auto: end the case with `answer` and that action")
		}
		handed = append(handed, fmt.Sprintf("%d %v %s", id, rec.Unjudged, found))
		_, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET owner_rung = 3 WHERE id = $1`, id)
		return id, err
	}
	act := r.c.cfg.Act
	r.c.cfg.Act = func(ctx context.Context, in factoryd.ActInput) (factoryd.ActResult, error) {
		if in.Rung == 2 && in.Hold && cases.FinalAction(in.Res.Action) {
			return factoryd.ActResult{Held: true, Text: heldAnswer}, nil
		}
		out, err := act(ctx, in)
		if err == nil {
			_, err = r.pg.DB().ExecContext(ctx, `UPDATE cases SET status = $2 WHERE id = $1`, in.CaseID, cases.CaseResolved)
		}
		return out, err
	}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{say("I decide it with answer.")}}
	for _, reply := range replies {
		g.replies = append(g.replies, []string{reply(c.ID)})
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #5.", []string{"t-m"}, c.ID); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	k, err := r.pg.CaseByID(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 50)
	if err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			results = append(results, tc.Result)
		}
	}
	return k, g.calls(), handed, results
}

// heldAnswer is lastCallWake's result of an answer Act holds.
const heldAnswer = "Nothing is done yet. It cannot be undone. To do it, send this `answer` again with `confirm: true`."

// closeCall is a last call's answer that closes the card on case id, with
// confirm or without it.
func closeCall(n int, confirm bool) func(int64) string {
	return func(id int64) string {
		return call(n, "answer", fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"action":"close","confirm":%v}`, id, confirm))
	}
}

// closeArgsCall is closeCall with args, an object, as the answer's arguments.
func closeArgsCall(n int, confirm bool, args string) func(int64) string {
	return func(id int64) string {
		return call(n, "answer", fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"action":"close","args":%s,"confirm":%v}`, id, args, confirm))
	}
}

// handUpCall and answerCall are a last call's two ends on case id.
func handUpCall(n int) func(int64) string {
	return func(id int64) string {
		return call(n, handUpTool, fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"found":"The diff matches the card.","recommendation":"merge it","reason":"intent"}`, id))
	}
}

func answerCall(n int) func(int64) string {
	return func(id int64) string {
		return call(n, "answer", fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"action":"approve_merge"}`, id))
	}
}

// The measured turn of case 19400 on whiteboard5: its last call's hand_up,
// a rare tool of the project agent's profile that the thread had never
// fetched, was refused as unfetched although that call's request carried
// its schema, and the case went to a human. A last call runs hand_up and
// answer on a thread that fetched neither, and the call that ends the
// case is the turn's last.
func TestALastCallRunsTheToolsItsRequestCarries(t *testing.T) {
	k, calls, handed, _ := lastCallWake(t, 0, handUpCall(1))
	if len(calls) != 2 || k.OwnerRung != 3 || len(handed) != 1 || !strings.HasPrefix(handed[0], fmt.Sprintf("%d false The diff matches the card.", k.ID)) {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 2 calls and the agent's hand-up", len(calls), k, handed)
	}
	k, calls, handed, _ = lastCallWake(t, 0, answerCall(1))
	if len(calls) != 2 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 2 calls and the case resolved", len(calls), k, handed)
	}
}

// A refusal in a last call leaves the agent another last call, with the
// same two tools, that reads the refused call and its result: its answer
// ends the case, after one refusal or after two.
func TestARefusedLastCallGetsAnotherThatReadsTheRefusal(t *testing.T) {
	const refusal = "Refused: `approve_merge` is yours to take at full auto: end the case with `answer` and that action."
	k, calls, handed, _ := lastCallWake(t, 1, handUpCall(1), answerCall(2))
	if len(calls) != 3 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 3 calls and the case resolved", len(calls), k, handed)
	}
	equal(t, "the repeat's tools", toolNames(calls[2]), []string{"answer", "hand_up"})
	msgs := messages(t, calls[2])
	if len(msgs) != 4 || msgs[1]["content"] != lastCallContent(t, calls[1]) || msgs[2]["role"] != "assistant" || msgs[3]["role"] != "tool" || msgs[3]["content"] != refusal {
		t.Fatalf("the repeat's messages = %v; want the last call's two, its hand_up and the refusal", msgs)
	}
	k, calls, handed, _ = lastCallWake(t, 2, handUpCall(1), handUpCall(2), answerCall(3))
	if len(calls) != 4 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 4 calls and the case resolved", len(calls), k, handed)
	}
}

// A case that stays open through the first last call and refusedRounds
// more goes to a human, the text naming the count.
func TestALastCallsRepeatsAreBounded(t *testing.T) {
	var replies []func(int64) string
	for n := 1; n <= refusedRounds+1; n++ {
		replies = append(replies, handUpCall(n))
	}
	k, calls, handed, _ := lastCallWake(t, refusedRounds+1, replies...)
	want := fmt.Sprintf("%d true The factory agent did not answer: the turn ended in text with the case still open, and its last call ended no case, "+
		"nor did the five calls after it.", k.ID)
	if len(calls) != refusedRounds+2 || k.OwnerRung != 3 || !slices.Equal(handed, []string{want}) {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want %d calls and %q", len(calls), k, handed, refusedRounds+2, want)
	}
}

// confirm runs only an answer that the turn held before: a first call
// with it is held as one without it, and the call after it runs.
func TestConfirmRunsOnlyAnAnswerTheTurnHeld(t *testing.T) {
	k, calls, handed, results := lastCallWake(t, 0, closeCall(1, true), closeCall(2, true))
	if len(calls) != 3 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 3 calls and the case resolved", len(calls), k, handed)
	}
	equal(t, "the results", results, []string{heldAnswer, fmt.Sprintf("Case %d took close. It cannot be undone.", k.ID)})
}

// A confirm whose arguments differ from the held call's is held again; one
// whose arguments equal them, in any key order, runs.
func TestAConfirmRunsOnlyTheArgumentsTheTurnHeld(t *testing.T) {
	k, calls, handed, results := lastCallWake(t, 0, closeArgsCall(1, false, `{"a":1,"b":2}`), closeArgsCall(2, true, `{"a":1,"b":3}`), closeArgsCall(3, true, `{"b":2,"a":1}`))
	if len(calls) != 4 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 4 calls and the case resolved", len(calls), k, handed)
	}
	equal(t, "the results", results, []string{heldAnswer, heldAnswer, fmt.Sprintf("Case %d took close. It cannot be undone.", k.ID)})
}

// A refused hand_up's repeat and a held answer's repeat are two: the
// answer held in the repeat after the refusal ends the case with confirm
// in a third last call, and one more refusal still leaves a call for the
// answer.
func TestAHeldAnswerAfterARefusalGetsItsOwnLastCall(t *testing.T) {
	k, calls, handed, _ := lastCallWake(t, 1, handUpCall(1), closeCall(2, false), closeCall(3, true))
	if len(calls) != 4 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 4 calls and the case resolved", len(calls), k, handed)
	}
	k, calls, handed, _ = lastCallWake(t, 2, handUpCall(1), closeCall(2, false), handUpCall(3), answerCall(4))
	if len(calls) != 5 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 5 calls and the case resolved", len(calls), k, handed)
	}
}

// A last call's answer that cannot be undone, without confirm, acts on
// nothing: its result is Act's alone, with no word of an undo, and the one
// more last call reads it; that call's answer with confirm ends the case
// inside the turn, its result saying that it cannot be undone. An answer
// that can be undone ends the case on its first call, its result with no
// such word, confirm or not.
func TestALastCallsUnconfirmedFinalAnswerEndsTheCaseInItsRepeat(t *testing.T) {
	k, calls, handed, results := lastCallWake(t, 0, closeCall(1, false), closeCall(2, true))
	if len(calls) != 3 || k.Status != cases.CaseResolved || len(handed) != 0 {
		t.Fatalf("%d calls, the case %+v, the hand-ups %q; want 3 calls and the case resolved", len(calls), k, handed)
	}
	if msgs := messages(t, calls[2]); len(msgs) != 4 || msgs[3]["role"] != "tool" || msgs[3]["content"] != heldAnswer {
		t.Fatalf("the repeat's messages = %v; want the last call's two, its answer and %q", msgs, heldAnswer)
	}
	equal(t, "the results", results, []string{heldAnswer, fmt.Sprintf("Case %d took close. It cannot be undone.", k.ID)})
	for _, confirm := range []bool{false, true} {
		k, calls, _, results = lastCallWake(t, 0, func(id int64) string {
			return call(1, "answer", fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"action":"resume","confirm":%v}`, id, confirm))
		})
		if len(calls) != 2 || k.Status != cases.CaseResolved {
			t.Fatalf("confirm %v: %d calls, the case %+v; want 2 calls and the case resolved", confirm, len(calls), k)
		}
		equal(t, fmt.Sprintf("confirm %v: the results", confirm), results, []string{fmt.Sprintf("Case %d took resume.", k.ID)})
	}
}
