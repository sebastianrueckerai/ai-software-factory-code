package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

func chatStore(t *testing.T) *PGStore {
	t.Helper()
	s, err := OpenStore(t.Context(), schematest.DSN(t, "factoryd_chat"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.db.Close() })
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	if _, err := s.db.ExecContext(t.Context(), `TRUNCATE tasks, chat_messages, chat_attachments, chat_conversations, chat_proposals, chat_seen, ledger, events, audit, cap_resets CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}

// A project's chat task is filed once a month, running, with the month's
// budget; a later call that month changes nothing, the next month files a
// new task and closes the last month's as its month ended, and none is a
// card of the board.
func TestPGStoreChatTaskPerMonth(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	got, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "t-chat-linkshort-2026-10" || got.Kind != KindChat || got.Status != "running" || got.BudgetEUR != 5 ||
		got.Repository != "linkshort/linkshort" || got.Gate != "" || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassChat}) {
		t.Fatalf("chat task = %+v", got)
	}
	again, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 3, oct.Add(20*24*time.Hour))
	if err != nil || again.ID != got.ID || again.BudgetEUR != 5 {
		t.Fatalf("the month's second call = %+v, %v: want the first task, budget 5", again, err)
	}
	other, err := s.EnsureChatTask(ctx, "code", "sf/code", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	nov, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 3, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || nov.ID != "t-chat-linkshort-2026-11" || nov.BudgetEUR != 3 || nov.Status != "running" {
		t.Fatalf("November = %+v, %v", nov, err)
	}
	if was, _, err := s.Task(ctx, got.ID); err != nil || was.Status != "closed" || was.ClosingReason != "its month ended" || was.FinishedAt == nil {
		t.Fatalf("October once November is filed = %+v, %v: want closed as its month ended, finished", was, err)
	}
	if code, _, err := s.Task(ctx, other.ID); err != nil || code.Status != "running" {
		t.Fatalf("another project's chat task = %+v, %v: want it running", code, err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-card", Kind: "agent", Status: "queued", Repository: "linkshort/linkshort", IssueNumber: 4, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	board, err := s.BoardTasks(ctx, "linkshort/linkshort")
	if err != nil {
		t.Fatal(err)
	}
	if len(board) != 1 || board[0].ID != "t-card" {
		t.Fatalf("board = %+v, want only t-card", board)
	}
	if other, err := s.BoardTasks(ctx, "sf/code"); err != nil || len(other) != 0 {
		t.Fatalf("sf/code's board = %+v, %v: want no card, its open task is a chat's", other, err)
	}
	if _, ok, err := s.BoardTask(ctx, got.ID); ok || err != nil {
		t.Fatalf("BoardTask(chat) = %v, %v: want none", ok, err)
	}
}

// A raise of the policy's monthly chat budget reaches the month's running
// chat task at its next ensure, and a policy below a funded budget leaves
// the fund standing: the budget never falls.
func TestPGStoreChatTaskTakesAPolicyRaise(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	oct := time.Date(2026, 10, 28, 22, 0, 0, 0, time.UTC)
	if got, err := s.EnsureChatTask(ctx, "code", "sf/code", 15, oct); err != nil || got.BudgetEUR != 15 {
		t.Fatalf("the first ensure = %+v, %v: want budget 15", got, err)
	}
	if got, err := s.EnsureChatTask(ctx, "code", "sf/code", 30, oct.Add(time.Hour)); err != nil || got.BudgetEUR != 30 {
		t.Fatalf("the ensure under a policy of 30 = %+v, %v: want budget 30", got, err)
	}
	if _, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 15, oct); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RaiseTaskBudget(ctx, "t-chat-linkshort-2026-10", 3); err != nil {
		t.Fatal(err)
	}
	if got, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct.Add(time.Hour)); err != nil || got.BudgetEUR != 18 {
		t.Fatalf("the ensure under a policy of 5 after a fund to 18 = %+v, %v: want budget 18", got, err)
	}
}

// A conversation is one member's on one project: its newest messages,
// oldest first, the tool calls with their results as stored.
func TestPGStoreChatMessages(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	calls := []ChatToolCall{{ID: "call_1", Name: "board", Arguments: "{}", Result: "Backlog (1): #4"}}
	for _, m := range []struct {
		repo, login string
		m           ChatMessage
	}{
		{"linkshort/linkshort", "anna", ChatMessage{Role: "user", Content: "what is open?"}},
		{"linkshort/linkshort", "bob", ChatMessage{Role: "user", Content: "bob's"}},
		{"sf/code", "anna", ChatMessage{Role: "user", Content: "other project"}},
		{"linkshort/linkshort", "anna", ChatMessage{Role: "assistant", ToolCalls: calls}},
		{"linkshort/linkshort", "anna", ChatMessage{Role: "assistant", Content: "One card, #4."}},
	} {
		if _, err := s.AddChatMessage(ctx, m.repo, m.login, m.m); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ChatMessages(ctx, "linkshort/linkshort", "anna", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []ChatMessage
	for _, m := range all {
		if m.ID == 0 || m.At.IsZero() {
			t.Fatalf("message without id or time: %+v", m)
		}
		got = append(got, ChatMessage{Role: m.Role, Content: m.Content, ToolCalls: m.ToolCalls})
	}
	if len(got) != 3 || got[0].Role != "user" || got[0].Content != "what is open?" ||
		got[1].Role != "assistant" || len(got[1].ToolCalls) != 1 ||
		got[1].ToolCalls[0].ID != calls[0].ID || got[1].ToolCalls[0].Name != calls[0].Name ||
		got[1].ToolCalls[0].Result != calls[0].Result || got[1].ToolCalls[0].ReadAt.IsZero() ||
		got[2].Role != "assistant" || got[2].Content != "One card, #4." {
		t.Fatalf("conversation = %+v", got)
	}
	newest, err := s.ChatMessages(ctx, "linkshort/linkshort", "anna", 0, 2)
	if err != nil || len(newest) != 2 || newest[0].ID != all[1].ID || newest[1].ID != all[2].ID {
		t.Fatalf("newest 2 = %+v, %v", newest, err)
	}
}

// Chat attachments store with their message and list oldest first under
// the conversation; by id a row of any member's thread reads, another
// project's id is none.
func TestPGStoreChatAttachments(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	id, err := s.AddChatMessage(ctx, "linkshort/linkshort", "anna", ChatMessage{Role: "user", Content: "look", Conversation: 1})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.AddChatAttachment(ctx, "linkshort/linkshort", "anna", ChatAttachment{Conversation: 1, MessageID: id,
		Name: "img1", FileName: "shot.png", ContentType: "image/png", Bytes: 95})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AddChatAttachment(ctx, "linkshort/linkshort", "anna", ChatAttachment{Conversation: 1, MessageID: id,
		Name: "img2", FileName: "chart.png", ContentType: "image/png", Bytes: 95})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == 0 || first.At.IsZero() || first.ID == second.ID {
		t.Fatalf("attachments without ids or times: %+v %+v", first, second)
	}
	atts, err := s.ChatAttachments(ctx, "linkshort/linkshort", "anna", 1)
	if err != nil || len(atts) != 2 || atts[0].Name != "img1" || atts[0].FileName != "shot.png" ||
		atts[0].ContentType != "image/png" || atts[0].Bytes != 95 || atts[0].MessageID != id || atts[1].Name != "img2" {
		t.Fatalf("the conversation's attachments = %+v, %v", atts, err)
	}
	if other, err := s.ChatAttachments(ctx, "linkshort/linkshort", "bob", 1); err != nil || len(other) != 0 {
		t.Fatalf("another member's attachments = %+v, %v: want none", other, err)
	}
	got, ok, err := s.ChatAttachmentByID(ctx, "linkshort/linkshort", first.ID)
	if err != nil || !ok || got.Name != "img1" || got.Conversation != 1 {
		t.Fatalf("by id = %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := s.ChatAttachmentByID(ctx, "sf/code", first.ID); err != nil || ok {
		t.Fatalf("another project's id = %v, %v: want none", ok, err)
	}
}

// A project's month spend sums its tasks' ledger rows of that UTC month,
// the chat's as its own line; another project's rows and another month's
// stay out.
func TestPGStoreProjectMonthSpend(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	chat, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []Task{{ID: "t-card", Kind: "agent", Status: "running", Repository: "linkshort/linkshort", IssueNumber: 4, Track: "direct"},
		{ID: "t-other", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 4, Track: "direct"}} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		task, day string
		eur       float64
	}{
		{chat.ID, "2026-10-02", 0.25}, {chat.ID, "2026-10-11", 0.5}, {"t-card", "2026-10-05", 1.5},
		{"t-card", "2026-09-30", 4}, {"t-card", "2026-11-01", 8}, {"t-other", "2026-10-05", 16},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ($1, $2, 'model', 'x', $3)`,
			row.task, row.day, row.eur); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ProjectMonthSpend(ctx, "linkshort/linkshort", oct)
	if err != nil {
		t.Fatal(err)
	}
	if got != (ProjectSpend{EUR: 2.25, ChatEUR: 0.75, AllEUR: 2.25}) {
		t.Fatalf("spend = %+v, want 2.25 with the chat's 0.75, 2.25 in all", got)
	}
}

// A project's month counts from its newest reset, as the gateway's
// project headroom does: a's chat booked 30 EUR at the month's start and
// was refused at the cap, a human reset a's count, and a's card booked
// 10 EUR after it. a counts 10, none of it the chat's, 40 in all, no hit,
// and the reset ended a count of 30. b's 5 EUR count whole, with no
// reset. The press is the real clock's, the rows around it.
func TestProjectMonthSpendFollowsReset(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	chat, err := s.EnsureChatTask(ctx, "a", "a", 50, month)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []Task{{ID: "t-ra", Kind: "agent", Status: "running", Repository: "a", IssueNumber: 1, Track: "direct"},
		{ID: "t-rb", Kind: "agent", Status: "running", Repository: "b", IssueNumber: 1, Track: "direct"}} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	book := func(task string, at time.Time, eur float64) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at) VALUES ($1, $2, 'model', 'x', $3, $4)`,
			task, at.UTC().Format(policy.DateLayout), eur, at); err != nil {
			t.Fatal(err)
		}
	}
	book(chat.ID, month, 30)
	book("t-rb", month, 5)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (ts, task_id, decision, reason) VALUES ($1, 't-ra', $2, 'x')`, month, policy.RefusedProjectCap); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ProjectMonthSpend(ctx, "a", time.Now()); err != nil || got != (ProjectSpend{EUR: 30, ChatEUR: 30, AllEUR: 30, Hit: true}) {
		t.Fatalf("before the reset = %+v, %v, want 30 EUR, all of it the chat's, hit", got, err)
	}
	r, err := s.ResetCap(ctx, policy.CapProject, "a", "sebastian", 0)
	if err != nil {
		t.Fatal(err)
	}
	book("t-ra", r.At.Add(time.Millisecond), 10)
	got, err := s.ProjectMonthSpend(ctx, "a", r.At)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reset == nil || *got.Reset != (policy.CapReset{ID: r.ID, Cap: policy.CapProject, Repository: "a", At: r.At, Login: "sebastian", BeforeEUR: 30}) {
		t.Fatalf("reset = %+v, want %+v with 30 EUR before", got.Reset, r)
	}
	if got.Reset = nil; got != (ProjectSpend{EUR: 10, AllEUR: 40}) {
		t.Fatalf("after the reset = %+v, want 10 EUR counted, none of it the chat's, 40 in all, no hit", got)
	}
	if got, err := s.ProjectMonthSpend(ctx, "b", r.At); err != nil || got != (ProjectSpend{EUR: 5, AllEUR: 5}) {
		t.Fatalf("b = %+v, %v, want 5 EUR whole and no reset", got, err)
	}
}

// A task's spend since a time sums its ledger rows booked from that time
// on: an earlier row of the task and another task's row stay out.
func TestPGStoreTaskSpendSince(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	since := time.Date(2026, 10, 21, 22, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		task string
		at   time.Time
		eur  float64
	}{
		{"t-chat-code-2026-10", since.Add(-time.Second), 4}, {"t-chat-code-2026-10", since, 0.25},
		{"t-chat-code-2026-10", since.Add(6 * 24 * time.Hour), 0.5}, {"t-card", since.Add(time.Hour), 8},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur, created_at) VALUES ($1, 'model', 'x', $2, $3)`,
			row.task, row.eur, row.at); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.TaskSpendSince(ctx, "t-chat-code-2026-10", since); err != nil || got != 0.75 {
		t.Fatalf("the spend since %s = %v, %v; want 0.75", since, got, err)
	}
}

// The threads a fund resumes are those whose newest row is the chat
// budget's stop: a thread answered after its stop, a stop row of a factory
// cap, an archived thread and another project's thread are not.
func TestPGStoreBudgetStoppedThreads(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	stop := ChatMessage{Role: "assistant", Kind: MessageBudget, BirthKind: EventChatBudgetSpent, Content: "The chat's budget is used up."}
	for _, m := range []struct {
		repo, login string
		m           ChatMessage
	}{
		{"sf/code", "anna", ChatMessage{Role: "user", Content: "what is open?", Conversation: 1}},
		{"sf/code", "anna", withConversation(stop, 1)},
		{"sf/code", "anna", withConversation(stop, 2)},
		{"sf/code", "anna", ChatMessage{Role: "user", Content: "go on", Conversation: 2}},
		{"sf/code", "anna", ChatMessage{Role: "assistant", Kind: MessageBudget, Content: "The factory's month cap is used up.", Conversation: 3}},
		{"sf/code", "anna", withConversation(stop, 4)},
		{"sf/code", "bob", withConversation(stop, 1)},
		{"linkshort/linkshort", "anna", withConversation(stop, 1)},
	} {
		if _, err := s.AddChatMessage(ctx, m.repo, m.login, m.m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ArchiveConversation(ctx, "sf/code", "anna", 4, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.BudgetStoppedThreads(ctx, "sf/code")
	if err != nil {
		t.Fatal(err)
	}
	if want := []ChatConversation{{Login: "anna", Number: 1}, {Login: "bob", Number: 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the stopped threads = %+v, want %+v", got, want)
	}
}

// The badge's ask rows are login's escalations and pokes about a card on
// repository, every thread's, oldest first, with their choices. A poke
// with choices carries the time of the human's first press or words after
// it in its own thread; a wake's row, the agent's row, a press in another
// thread or another human's press is none.
func TestPGStoreChatAsks(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	failed := func(task string, n int64) ChatMessage {
		m, _ := PokeOf(Event{Kind: EventTaskEnded, TaskID: task, Detail: map[string]any{"state": "failed"}}, Task{ID: task, Kind: "agent", IssueNumber: 21}, Task{})
		m.Conversation = n
		return m
	}
	ids := map[string]int64{}
	for _, m := range []struct {
		name, repo, login string
		m                 ChatMessage
	}{
		{"ask", "sf/code", "anna", ChatMessage{Role: "assistant", Kind: MessageEscalation, Content: "#13 needs you.", Choices: []string{"Yes", "No"}, TaskID: "t-e", Conversation: 1}},
		{"failed", "sf/code", "anna", failed("t-f", 1)},
		{"wake", "sf/code", "anna", ChatMessage{Role: "user", BirthKind: "wake_ask", Content: "#21 failed.", Conversation: 1}},
		{"inform", "sf/code", "anna", ChatMessage{Role: "assistant", Kind: MessagePoke, BirthKind: EventPullRequestMerged, Content: "#21 merged; the chain is running.", TaskID: "t-f", Conversation: 1}},
		{"press", "sf/code", "anna", ChatMessage{Role: "user", Content: "Not now", Conversation: 1}},
		{"words", "sf/code", "anna", ChatMessage{Role: "user", Content: "and #22?", Conversation: 1}},
		{"other thread", "sf/code", "anna", failed("t-g", 2)},
		{"agent", "sf/code", "anna", ChatMessage{Role: "assistant", Content: "Noted.", Conversation: 2}},
		{"bob", "sf/code", "bob", ChatMessage{Role: "user", Content: "Try the failed card again", Conversation: 2}},
		{"later", "sf/code", "anna", ChatMessage{Role: "user", Content: "later", Conversation: 1}},
		{"other project", "linkshort/linkshort", "anna", failed("t-l", 1)},
	} {
		id, err := s.AddChatMessage(ctx, m.repo, m.login, m.m)
		if err != nil {
			t.Fatal(err)
		}
		ids[m.name] = id
	}
	thread, err := s.ChatMessages(ctx, "sf/code", "anna", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(thread, func(m ChatMessage) bool { return m.ID == ids["press"] })
	if i < 0 {
		t.Fatalf("thread 1 = %+v, want the press", thread)
	}
	got, err := s.ChatAsks(ctx, "sf/code", "anna")
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		ID, Conversation int64
		TaskID, Kind     string
		Choices          []string
		Pressed          string
	}
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
	var out []row
	for _, a := range got {
		out = append(out, row{a.ID, a.Conversation, a.TaskID, a.Kind, a.Choices, stamp(a.Pressed)})
	}
	want := []row{
		{ids["ask"], 1, "t-e", MessageEscalation, []string{"Yes", "No"}, stamp(time.Time{})},
		{ids["failed"], 1, "t-f", MessagePoke, []string{"Try the failed card again", "Not now"}, stamp(thread[i].At)},
		{ids["inform"], 1, "t-f", MessagePoke, nil, stamp(time.Time{})},
		{ids["other thread"], 2, "t-g", MessagePoke, []string{"Try the failed card again", "Not now"}, stamp(time.Time{})},
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("the ask rows =\n%+v\nwant\n%+v", out, want)
	}
}

// The open asks are login's ask rows on repository that no later row of
// their thread closed, every thread's, oldest first: an ask the human
// answered by a press or in words is closed, bound or not, and so is one
// a later ask replaced; a wake's row and the agent's row close nothing.
// ChatAskByID reads one ask row's closing times for the messenger edit.
func TestPGStoreOpenChatAsks(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	ids := map[string]int64{}
	for _, m := range []struct {
		name, login string
		m           ChatMessage
	}{
		{"answered", "anna", ChatMessage{Role: "assistant", Kind: MessageAsk, Content: "Keep the cache?", Choices: []string{"keep it", "drop it"}, Conversation: 4}},
		{"its answer", "anna", ChatMessage{Role: "user", Content: "keep it", Conversation: 4}},
		{"older", "anna", ChatMessage{Role: "assistant", Kind: MessageAsk, Content: "Close #5?", Choices: []string{"close it", "hold"}, Conversation: 5}},
		{"bound", "anna", ChatMessage{Role: "assistant", Kind: MessageAsk, Content: "Close #5 now?", Choices: []string{"close it", "hold"}, Conversation: 5, Proposal: "ask-5"}},
		{"typed", "anna", ChatMessage{Role: "user", Content: "close it, do it now", Conversation: 5}},
		{"open", "anna", ChatMessage{Role: "assistant", Kind: MessageAsk, Content: "Close #6?", Choices: []string{"close it", "hold"}, Conversation: 6, Proposal: "ask-6"}},
		{"wake", "anna", ChatMessage{Role: "user", BirthKind: "wake_timer", Content: "Timer: check #6.", Conversation: 6}},
		{"agent", "anna", ChatMessage{Role: "assistant", Content: "It waits.", Conversation: 6}},
		{"bob's", "bob", ChatMessage{Role: "assistant", Kind: MessageAsk, Content: "Close #5?", Choices: []string{"close it", "hold"}, Conversation: 5}},
	} {
		id, err := s.AddChatMessage(ctx, "sf/code", m.login, m.m)
		if err != nil {
			t.Fatal(err)
		}
		ids[m.name] = id
	}
	open, err := s.OpenChatAsks(ctx, "sf/code", "anna")
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].ID != ids["open"] || open[0].Conversation != 6 || open[0].Proposal != "ask-6" || open[0].Content != "Close #6?" {
		t.Fatalf("the open asks = %+v, want row %d of thread 6", open, ids["open"])
	}
	at := map[int64]time.Time{}
	for _, n := range []int64{4, 5, 6} {
		thread, err := s.ChatMessages(ctx, "sf/code", "anna", n, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range thread {
			at[m.ID] = m.At
		}
	}
	for _, c := range []struct {
		name string
		want PokeSettle
	}{
		{"answered", PokeSettle{Word: "answered", By: "anna", At: at[ids["its answer"]]}},
		{"older", PokeSettle{Word: "superseded", At: at[ids["bound"]]}},
		{"bound", PokeSettle{Word: "answered", By: "anna", At: at[ids["typed"]]}},
		{"open", PokeSettle{Open: true}},
	} {
		a, ok, err := s.ChatAskByID(ctx, ids[c.name])
		if err != nil || !ok || a.Conversation == 0 {
			t.Fatalf("%s: ChatAskByID = %+v, %v, %v", c.name, a, ok, err)
		}
		got := a.Settle("anna")
		got.At, c.want.At = got.At.UTC(), c.want.At.UTC()
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Settle = %+v, want %+v", c.name, got, c.want)
		}
	}
	if _, ok, err := s.ChatAskByID(ctx, ids["agent"]); err != nil || ok {
		t.Fatalf("ChatAskByID of the agent's row = %v, %v, want none", ok, err)
	}
}

// withConversation is m in thread n.
func withConversation(m ChatMessage, n int64) ChatMessage {
	m.Conversation = n
	return m
}

// A card's history is its own events, newest first, at most limit.
func TestPGStoreTaskEvents(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	var ids []int64
	for _, e := range []Event{
		{Repository: "sf/r", TaskID: "t-1", Kind: EventCardFiled, Actor: "a", Via: ViaButton},
		{Repository: "sf/r", TaskID: "t-2", Kind: EventCardRetried, Actor: "a", Via: ViaButton},
		{Repository: "sf/r", TaskID: "t-1", Kind: EventCardEdited, Actor: "b", Via: ViaChat},
		{Repository: "sf/r", TaskID: "t-1", Kind: EventAccentSet, Actor: "b", Via: ViaChat},
	} {
		id, err := s.Record(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	got, err := s.TaskEvents(ctx, "t-1", 2)
	if err != nil {
		t.Fatal(err)
	}
	var gotIDs []int64
	for _, e := range got {
		gotIDs = append(gotIDs, e.ID)
	}
	if !slices.Equal(gotIDs, []int64{ids[3], ids[2]}) || got[0].Kind != EventAccentSet || got[0].Via != ViaChat {
		t.Fatalf("TaskEvents(t-1, 2) = %+v, want ids %d, %d", got, ids[3], ids[2])
	}
}

// A proposal is taken once, as its kind, by its member, on its project,
// until it expires: another member's take leaves it, another project's or
// another kind's finds none and leaves it too.
func TestPGStoreTakeProposal(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	p := ChatProposal{Token: "tok-1", Kind: "proposal", Repository: "sf/code", Login: "anna", Tool: "new_card",
		Args: json.RawMessage(`{"title": "Cache metrics", "track": "direct"}`), Description: "File a card, title Cache metrics, track direct",
		ExpiresAt: now.Add(30 * time.Minute)}
	if err := s.PutProposal(ctx, p); err != nil {
		t.Fatal(err)
	}
	usedAt := func(token string) *time.Time {
		var at *time.Time
		if err := s.db.QueryRowContext(ctx, `SELECT used_at FROM chat_proposals WHERE token = $1`, token).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	if _, err := s.TakeProposal(ctx, "proposal", "tok-1", "sf/code", "bob", now); !errors.Is(err, ErrOthersProposal) {
		t.Fatalf("bob's take = %v, want ErrOthersProposal", err)
	}
	if at := usedAt("tok-1"); at != nil {
		t.Fatalf("used_at after bob's take = %v, want NULL", at)
	}
	if _, err := s.TakeProposal(ctx, "proposal", "tok-1", "linkshort/linkshort", "anna", now); !errors.Is(err, ErrNoProposal) {
		t.Fatalf("a take on another project = %v, want ErrNoProposal", err)
	}
	if _, err := s.TakeProposal(ctx, "undo", "tok-1", "sf/code", "anna", now); !errors.Is(err, ErrNoProposal) {
		t.Fatalf("a take as an undo = %v, want ErrNoProposal", err)
	}
	if at := usedAt("tok-1"); at != nil {
		t.Fatalf("used_at after the take as an undo = %v, want NULL", at)
	}
	got, err := s.TakeProposal(ctx, "proposal", "tok-1", "sf/code", "anna", now)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ExpiresAt.Equal(p.ExpiresAt) {
		t.Fatalf("expires_at = %v, want %v", got.ExpiresAt, p.ExpiresAt)
	}
	got.ExpiresAt = p.ExpiresAt
	if !reflect.DeepEqual(got, p) {
		t.Fatalf("taken = %+v\nwant    %+v", got, p)
	}
	if at := usedAt("tok-1"); at == nil || !at.Equal(now) {
		t.Fatalf("used_at = %v, want %v", at, now)
	}
	if _, err := s.TakeProposal(ctx, "proposal", "tok-1", "sf/code", "anna", now); !errors.Is(err, ErrUsedProposal) {
		t.Fatalf("a second take = %v, want ErrUsedProposal", err)
	}
	undo := ChatProposal{Token: "tok-2", Kind: "undo", Repository: "sf/code", Login: "anna", Tool: "set_accent",
		Args: json.RawMessage(`{"accent": "blue", "task_id": "t-m"}`), Description: "set_accent", ExpiresAt: now}
	if err := s.PutProposal(ctx, undo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TakeProposal(ctx, "undo", "tok-2", "sf/code", "anna", now.Add(time.Second)); !errors.Is(err, ErrNoProposal) {
		t.Fatalf("a take a second after expiry = %v, want ErrNoProposal", err)
	}
}

// An ask binding is a proposal row of kind ask with the choice whose
// press runs it and no expiry: stored and taken as a proposal is, the
// choice carried both ways. The thread's live read answers the bindings
// of its open asks with their tools, a day later as at once, and a purge
// leaves them; another thread's or another human's read does not, nor
// does a binding no ask row names. Once a later row closes the ask, its
// binding is dead to the read and the purge deletes it. A binding that
// the rule before stored with an expiry lives no longer than that. The
// store refuses an ask binding with an expiry and a proposal without one.
func TestPGStoreAskBinds(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	put := func(token, choice string) {
		t.Helper()
		if err := s.PutProposal(ctx, ChatProposal{Token: token, Kind: "ask", Repository: "sf/code", Login: "anna", Tool: "approve_merge",
			Args: json.RawMessage(`{}`), Description: "Approve the merge of #22", Choice: choice, Conversation: 3}); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(token string) {
		t.Helper()
		if id, err := s.AddChatMessage(ctx, "sf/code", "anna", ChatMessage{Role: "assistant", Kind: MessageAsk,
			Content: "Approve the merge of #22?", Choices: []string{"approve it", "hold"}, Conversation: 3, Proposal: token}); err != nil || id == 0 {
			t.Fatalf("the ask row = %d, %v", id, err)
		}
	}
	live := func(login string, n int64, at time.Time) []string {
		t.Helper()
		binds, err := s.LiveAskBinds(ctx, "sf/code", login, n, at)
		if err != nil {
			t.Fatal(err)
		}
		var tokens []string
		for _, b := range binds {
			tokens = append(tokens, b.Token)
		}
		return tokens
	}
	put("ask-1", "approve it")
	put("ask-2", "merge it")
	ask("ask-1")
	if n, err := s.PurgeProposals(ctx, now.Add(24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("the purge a day later = %d, %v, want nothing purged", n, err)
	}
	binds, err := s.LiveAskBinds(ctx, "sf/code", "anna", 3, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(binds) != 1 || binds[0].Token != "ask-1" || binds[0].Tool != "approve_merge" || binds[0].Choice != "approve it" ||
		binds[0].Description != "Approve the merge of #22" {
		t.Fatalf("LiveAskBinds = %+v, want ask-1 alone", binds)
	}
	if got := live("anna", 4, now); got != nil {
		t.Fatalf("another thread's LiveAskBinds = %q", got)
	}
	if got := live("bob", 3, now); got != nil {
		t.Fatalf("another human's thread 3 LiveAskBinds = %q", got)
	}
	rows, err := s.ChatMessages(ctx, "sf/code", "anna", 3, 10)
	if err != nil || len(rows) != 1 || rows[0].Proposal != "ask-1" {
		t.Fatalf("the ask row reads back = %+v, %v", rows, err)
	}
	if p, err := s.ReadProposal(ctx, "ask", "ask-1", "sf/code", "anna", now.Add(24*time.Hour)); err != nil || !p.ExpiresAt.IsZero() || p.Choice != "approve it" {
		t.Fatalf("the read a day later = %+v, %v", p, err)
	}
	p, err := s.TakeProposal(ctx, "ask", "ask-1", "sf/code", "anna", now.Add(24*time.Hour))
	if err != nil || p.Choice != "approve it" || p.Tool != "approve_merge" || !p.ExpiresAt.IsZero() {
		t.Fatalf("the take a day later = %+v, %v", p, err)
	}
	if got := live("anna", 3, now); got != nil {
		t.Fatalf("LiveAskBinds after the take = %q", got)
	}
	if _, err := s.TakeProposal(ctx, "ask", "ask-1", "sf/code", "anna", now); !errors.Is(err, ErrUsedProposal) {
		t.Fatalf("a second take of the used binding = %v, want ErrUsedProposal", err)
	}
	put("ask-3", "approve it")
	ask("ask-3")
	if got := live("anna", 3, now); !slices.Equal(got, []string{"ask-3"}) {
		t.Fatalf("LiveAskBinds of the later ask = %q, want ask-3", got)
	}
	if _, err := s.AddChatMessage(ctx, "sf/code", "anna", ChatMessage{Role: "user", Content: "hold it for now", Conversation: 3}); err != nil {
		t.Fatal(err)
	}
	if got := live("anna", 3, now); got != nil {
		t.Fatalf("LiveAskBinds once the human answered in words = %q, want none", got)
	}
	if n, err := s.PurgeProposals(ctx, now); err != nil || n != 2 {
		t.Fatalf("the purge of the closed asks' bindings = %d, %v, want 2", n, err)
	}
	if _, err := s.ReadProposal(ctx, "ask", "ask-2", "sf/code", "anna", now); err != nil {
		t.Fatalf("the binding no ask row names = %v, want it kept", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO chat_proposals (token, kind, repository, login, tool, args, expires_at, conversation, choice)
		VALUES ('ask-old', 'ask', 'sf/code', 'anna', 'approve_merge', '{}', $1, 3, 'approve it')`, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	ask("ask-old")
	if got := live("anna", 3, now.Add(29*time.Minute)); !slices.Equal(got, []string{"ask-old"}) {
		t.Fatalf("LiveAskBinds of the old rule's binding before its expiry = %q, want ask-old", got)
	}
	if got := live("anna", 3, now.Add(31*time.Minute)); got != nil {
		t.Fatalf("LiveAskBinds of the old rule's binding past its expiry = %q, want none", got)
	}
	if err := s.PutProposal(ctx, ChatProposal{Token: "ask-dated", Kind: "ask", Repository: "sf/code", Login: "anna", Tool: "approve_merge",
		Args: json.RawMessage(`{}`), ExpiresAt: now.Add(time.Hour), Conversation: 3}); !errors.Is(err, ErrProposalExpiry) {
		t.Fatalf("an ask binding with an expiry = %v, want ErrProposalExpiry", err)
	}
	for _, kind := range []string{"proposal", "undo"} {
		if err := s.PutProposal(ctx, ChatProposal{Token: kind + "-undated", Kind: kind, Repository: "sf/code", Login: "anna", Tool: "approve_merge",
			Args: json.RawMessage(`{}`), Conversation: 3}); !errors.Is(err, ErrProposalExpiry) {
			t.Fatalf("a %s without an expiry = %v, want ErrProposalExpiry", kind, err)
		}
	}
}

// The purge deletes the rows expired before its time, used or not, but a
// used proposal, which stays so the conversation reads it used; it keeps
// the rows not yet expired.
func TestPGStorePurgeProposals(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	for _, p := range []struct {
		token, kind string
		expires     time.Time
	}{
		{"old-1", "proposal", now.Add(-10 * time.Minute)}, {"old-2", "proposal", now.Add(-time.Second)},
		{"used", "proposal", now.Add(20 * time.Minute)}, {"open", "proposal", now.Add(20 * time.Minute)},
		{"used-old", "proposal", now.Add(-time.Second)}, {"undo-old", "undo", now.Add(-time.Second)},
	} {
		if err := s.PutProposal(ctx, ChatProposal{Token: p.token, Kind: p.kind, Repository: "sf/code", Login: "anna", Tool: "new_card",
			Args: json.RawMessage(`{}`), ExpiresAt: p.expires}); err != nil {
			t.Fatal(err)
		}
	}
	for _, take := range []struct {
		kind, token string
		at          time.Time
	}{{"proposal", "used", now.Add(-5 * time.Minute)}, {"proposal", "used-old", now.Add(-10 * time.Minute)}, {"undo", "undo-old", now.Add(-10 * time.Minute)}} {
		if _, err := s.TakeProposal(ctx, take.kind, take.token, "sf/code", "anna", take.at); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PurgeProposals(ctx, now)
	if err != nil || n != 3 {
		t.Fatalf("purged %d, %v, want 3", n, err)
	}
	var left []string
	rows, err := s.db.QueryContext(ctx, `SELECT token FROM chat_proposals ORDER BY token`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			t.Fatal(err)
		}
		left = append(left, token)
	}
	if want := []string{"open", "used", "used-old"}; !slices.Equal(left, want) {
		t.Fatalf("rows left = %q, want %q", left, want)
	}
}

// A member's rows land in their current conversation: 1 until they start
// a new one, which is one past their highest with rows, so a second start
// without a message keeps the number. ChatMessages reads the current one
// unless told another, Conversations lists those with rows, newest first,
// and another member's or project's conversation stays as it was.
func TestPGStoreChatConversations(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	add := func(repo, login, content string) {
		t.Helper()
		if _, err := s.AddChatMessage(ctx, repo, login, ChatMessage{Role: "user", Content: content}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(repo, login string, conversation int64) []string {
		t.Helper()
		msgs, err := s.ChatMessages(ctx, repo, login, conversation, 100)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range msgs {
			out = append(out, fmt.Sprintf("%d %s", m.Conversation, m.Content))
		}
		return out
	}
	number := func(what string, n int64, err error, want int64) {
		t.Helper()
		if err != nil || n != want {
			t.Fatalf("%s = %d, %v, want %d", what, n, err, want)
		}
	}
	n, err := s.CurrentConversation(ctx, "sf/code", "anna")
	number("anna's current before any row", n, err, 1)
	add("sf/code", "anna", "first")
	add("sf/code", "anna", "second")
	add("sf/code", "bob", "bob's")
	add("linkshort/linkshort", "anna", "elsewhere")
	n, err = s.NewConversation(ctx, "sf/code", "anna")
	number("anna's new conversation", n, err, 2)
	add("sf/code", "anna", "third")
	if got, want := read("sf/code", "anna", 0), []string{"2 third"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("anna's current conversation = %q, want %q", got, want)
	}
	if got, want := read("sf/code", "anna", 1), []string{"1 first", "1 second"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("anna's conversation 1 = %q, want %q", got, want)
	}
	old, err := s.ChatMessages(ctx, "sf/code", "anna", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	third, err := s.ChatMessages(ctx, "sf/code", "anna", 2, 100)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.Conversations(ctx, "sf/code", "anna")
	if want := []ChatConversation{{Login: "anna", Number: 2, Title: "third", State: ThreadActive, Current: true, FirstAt: third[0].At, LastAt: third[0].At, Messages: 1, Unswept: 1},
		{Login: "anna", Number: 1, Title: "first", State: ThreadActive, FirstAt: old[0].At, LastAt: old[1].At, Messages: 2, Unswept: 2}}; err != nil || !reflect.DeepEqual(list, want) {
		t.Fatalf("anna's conversations = %+v, %v, want %+v", list, err, want)
	}
	n, err = s.NewConversation(ctx, "sf/code", "anna")
	number("anna's next conversation", n, err, 3)
	n, err = s.NewConversation(ctx, "sf/code", "anna")
	number("anna's next conversation, pressed again", n, err, 3)
	n, err = s.CurrentConversation(ctx, "sf/code", "anna")
	number("anna's current", n, err, 3)
	if got := read("sf/code", "anna", 0); got != nil {
		t.Fatalf("anna's new conversation = %q, want none", got)
	}
	n, err = s.CurrentConversation(ctx, "sf/code", "bob")
	number("bob's current", n, err, 1)
	if got, want := read("sf/code", "bob", 0), []string{"1 bob's"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("bob's conversation = %q, want %q", got, want)
	}
	n, err = s.CurrentConversation(ctx, "linkshort/linkshort", "anna")
	number("anna's current on linkshort", n, err, 1)
	if got, want := read("linkshort/linkshort", "anna", 0), []string{"1 elsewhere"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("anna's conversation on linkshort = %q, want %q", got, want)
	}
}

// ProposalStates answers each token's state in the order asked: pending
// while unused and unexpired, used once taken, expired after its time; a
// token with no proposal row of the member on the project counts as
// expired, as does an undo's or another member's. A row that holds a pool
// capture carries its safe preview with its state, pending, used or
// expired alike — the display fields with checked-cent figures, never the
// capture's source — and a capture that previews no whole cents carries
// none while its state stands.
func TestPGStoreProposalStates(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	set := &PoolCapture{Action: poolActionSet, Reason: "the findings cost money", Source: "blob-set", From: 800, EUR: 10}
	top := &PoolCapture{Action: poolActionTopUp, Reason: "a second finding", Source: "blob-top", From: 1000, EUR: 5}
	for _, p := range []ChatProposal{
		{Token: "pending", Kind: "proposal", Login: "anna", ExpiresAt: now, Pool: set},
		{Token: "used", Kind: "proposal", Login: "anna", ExpiresAt: now.Add(30 * time.Minute), Pool: top},
		{Token: "expired", Kind: "proposal", Login: "anna", ExpiresAt: now.Add(-time.Second), Pool: top},
		{Token: "bobs", Kind: "proposal", Login: "bob", ExpiresAt: now.Add(30 * time.Minute), Pool: set},
		{Token: "undo", Kind: "undo", Login: "anna", ExpiresAt: now.Add(30 * time.Minute)},
		{Token: "subcent", Kind: "proposal", Login: "anna", ExpiresAt: now.Add(30 * time.Minute),
			Pool: &PoolCapture{Action: poolActionTopUp, Reason: "no whole cents", Source: "blob", From: 1000, EUR: 0.005}},
	} {
		p.Repository, p.Tool, p.Args = "sf/code", "set_pool", json.RawMessage(`{}`)
		if err := s.PutProposal(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.TakeProposal(ctx, "proposal", "used", "sf/code", "anna", now); err != nil {
		t.Fatal(err)
	}
	states, err := s.ProposalStates(ctx, "sf/code", "anna", []string{"pending", "used", "expired", "missing", "bobs", "undo", "subcent"}, now)
	want := []ProposalState{
		{Token: "pending", State: "pending", Pool: &PoolPreview{Action: "set", EUR: 10, FromEUR: 8, ToEUR: 10, Reason: "the findings cost money"}},
		{Token: "used", State: "used", Pool: &PoolPreview{Action: "top_up", EUR: 5, FromEUR: 10, ToEUR: 15, Reason: "a second finding"}},
		{Token: "expired", State: "expired", Pool: &PoolPreview{Action: "top_up", EUR: 5, FromEUR: 10, ToEUR: 15, Reason: "a second finding"}},
		{Token: "missing", State: "expired"},
		{Token: "bobs", State: "expired"},
		{Token: "undo", State: "expired"},
		{Token: "subcent", State: "pending"},
	}
	if err != nil || !reflect.DeepEqual(states, want) {
		t.Fatalf("states = %+v, %v, want %+v", states, err, want)
	}
	if states, err := s.ProposalStates(ctx, "sf/code", "anna", nil, now); err != nil || len(states) != 0 {
		t.Fatalf("states of no token = %+v, %v, want none", states, err)
	}
	// the projection is safe in serialization too: the state carries the
	// preview's five display fields and never the capture's source
	b, err := json.Marshal(want[0])
	if err != nil || string(b) != `{"token":"pending","state":"pending","pool":{"action":"set","eur":10,"from_eur":8,"to_eur":10,"reason":"the findings cost money"}}` {
		t.Fatalf("the pending state's JSON = %s, %v", b, err)
	}
	b, err = json.Marshal(want[3])
	if err != nil || string(b) != `{"token":"missing","state":"expired"}` {
		t.Fatalf("a state without a capture's JSON = %s, %v", b, err)
	}
}

func TestPGStoreLiveSessionKeepsItsSpendBaseline(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	base := 3.54
	for name, want := range map[string]*float64{"known": &base, "unread": nil} {
		l := LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: time.Now(), Deadline: time.Now(), SpentAtStart: want, Owner: "o1", Activity: "run-1/7"}
		if err := s.PutLiveSession(ctx, l); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.LiveSession(ctx, task.ID)
		if err != nil || !ok || got.Owner != "o1" || got.Activity != "run-1/7" || (want == nil) != (got.SpentAtStart == nil) || (want != nil && *got.SpentAtStart != *want) {
			t.Fatalf("%s: read back %+v, %v, %v; want baseline %v", name, got, ok, err, want)
		}
	}
}

// The live row keeps the agent time added its deadline counts and the
// budget the session took: a row written without them, as an older
// factoryd wrote it, reads none, and one written with them reads them back.
// A raise moves the deadline and both, for the row's owner alone, and
// nothing else of it: the lines the loop consumed and the owner stand, so a
// reattach resumes the log where it was with the lengthened deadline.
func TestPGStoreLiveSessionDeadlineMovesAlone(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	row := LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: deadline.Add(-time.Hour), Deadline: deadline, Owner: "a"}
	if err := s.PutLiveSession(ctx, row); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || l.TimeAdded != nil || l.BudgetEUR != nil {
		t.Fatalf("live row %+v, %v; want no time added and no budget on a row written without them", l, err)
	}
	added, budget := 10*time.Minute, 5.0
	row.TimeAdded, row.BudgetEUR = &added, &budget
	if err := s.PutLiveSession(ctx, row); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || l.TimeAdded == nil || *l.TimeAdded != 10*time.Minute || l.BudgetEUR == nil || *l.BudgetEUR != 5 {
		t.Fatalf("live row %+v, %v; want 10 minutes added and a budget of 5.00", l, err)
	}
	if err := s.SetLiveSessionLines(ctx, task.ID, 40); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLiveSessionDeadline(ctx, task.ID, "b", deadline.Add(time.Hour), time.Hour, 9); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || !l.Deadline.Equal(deadline) || *l.TimeAdded != 10*time.Minute || *l.BudgetEUR != 5 {
		t.Fatalf("live row %+v, %v; want a stranger's write to change nothing", l, err)
	}
	if err := s.SetLiveSessionDeadline(ctx, task.ID, "a", deadline.Add(24*time.Minute), 34*time.Minute, 6.5); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || !l.Deadline.Equal(deadline.Add(24*time.Minute)) || *l.TimeAdded != 34*time.Minute || *l.BudgetEUR != 6.5 ||
		l.Lines != 40 || l.Owner != "a" {
		t.Fatalf("live row %+v, %v; want the deadline 24 minutes later with 34 minutes added and 6.50 EUR, 40 lines and owner a", l, err)
	}
}

// The row's owner is the claim: a take succeeds only from the owner it
// names, and a release deletes the row only for its owner, so an attempt
// that lost the row deletes nothing.
func TestPGStoreLiveSessionOwnerIsACompareAndSet(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutLiveSession(ctx, LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: time.Now(), Deadline: time.Now(), Owner: "a"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.TakeLiveSession(ctx, task.ID, "stale", "b"); err != nil || ok {
		t.Fatalf("take from a stranger = %v, %v, want refused", ok, err)
	}
	if ok, err := s.TakeLiveSession(ctx, task.ID, "a", "b"); err != nil || !ok {
		t.Fatalf("take from the owner = %v, %v, want taken", ok, err)
	}
	if l, _, _ := s.LiveSession(ctx, task.ID); l.Owner != "b" {
		t.Fatalf("owner = %q, want b", l.Owner)
	}
	// holds(): the owner's take of its own row changes nothing and answers held
	if ok, err := s.TakeLiveSession(ctx, task.ID, "b", "b"); err != nil || !ok {
		t.Fatalf("the owner's own take = %v, %v, want held", ok, err)
	}
	if ok, err := s.ReleaseLiveSession(ctx, task.ID, "a"); err != nil || ok {
		t.Fatalf("release by the old owner = %v, %v, want no row deleted", ok, err)
	}
	if _, ok, _ := s.LiveSession(ctx, task.ID); !ok {
		t.Fatal("the old owner's release deleted the new owner's row")
	}
	if ok, err := s.ReleaseLiveSession(ctx, task.ID, "b"); err != nil || !ok {
		t.Fatalf("release by the owner = %v, %v, want the row deleted", ok, err)
	}
	if ok, err := s.ReleaseLiveSession(ctx, task.ID, "b"); err != nil || ok {
		t.Fatalf("second release = %v, %v, want no row", ok, err)
	}
}

// ProjectMonthSpend's Hit is a refused_project_cap row of a task of the
// repository in the month: another repository's row and last month's stay
// out. Hand-derived on 2026-10-11.
func TestPGStoreProjectMonthSpendHit(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	for _, task := range []Task{{ID: "t-a", Kind: "agent", Status: "running", Repository: "a/a", IssueNumber: 1, Track: "direct"},
		{ID: "t-b", Kind: "agent", Status: "running", Repository: "b/b", IssueNumber: 1, Track: "direct"}} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(task string, ts time.Time) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (ts, task_id, decision, reason) VALUES ($1, $2, $3, 'x')`, ts, task, policy.RefusedProjectCap); err != nil {
			t.Fatal(err)
		}
	}
	refuse("t-a", time.Date(2026, 9, 30, 23, 59, 0, 0, time.UTC))
	refuse("t-b", time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC))
	if got, err := s.ProjectMonthSpend(ctx, "a/a", oct); err != nil || got.Hit {
		t.Fatalf("hit = %v, %v with last month's refusal and another repository's, want false", got.Hit, err)
	}
	refuse("t-a", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	if got, err := s.ProjectMonthSpend(ctx, "a/a", oct); err != nil || !got.Hit {
		t.Fatalf("hit = %v, %v with a refusal on the month's first instant, want true", got.Hit, err)
	}
}
