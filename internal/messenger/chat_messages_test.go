package messenger_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A conversation is one member's on one project: its newest messages,
// oldest first, the tool calls with their results as stored.
func TestAConversationReadsItsNewestMessagesOldestFirst(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	calls := []factoryd.ChatToolCall{{ID: "call_1", Name: "board", Arguments: "{}", Result: "Backlog (1): #4"}}
	for _, m := range []struct {
		repo, login string
		m           factoryd.ChatMessage
	}{
		{"linkshort/linkshort", "anna", factoryd.ChatMessage{Role: "user", Content: "what is open?"}},
		{"linkshort/linkshort", "bob", factoryd.ChatMessage{Role: "user", Content: "bob's"}},
		{"sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "other project"}},
		{"linkshort/linkshort", "anna", factoryd.ChatMessage{Role: "assistant", ToolCalls: calls}},
		{"linkshort/linkshort", "anna", factoryd.ChatMessage{Role: "assistant", Content: "One card, #4."}},
	} {
		if _, err := s.AddChatMessage(ctx, m.repo, m.login, m.m); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ChatMessages(ctx, "linkshort/linkshort", "anna", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []factoryd.ChatMessage
	for _, m := range all {
		if m.ID == 0 || m.At.IsZero() {
			t.Fatalf("message without id or time: %+v", m)
		}
		got = append(got, factoryd.ChatMessage{Role: m.Role, Content: m.Content, ToolCalls: m.ToolCalls})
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
func TestAttachmentsListOldestFirstAndReadByID(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	id, err := s.AddChatMessage(ctx, "linkshort/linkshort", "anna", factoryd.ChatMessage{Role: "user", Content: "look", Conversation: 1})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.AddChatAttachment(ctx, "linkshort/linkshort", "anna", factoryd.ChatAttachment{Conversation: 1, MessageID: id,
		Name: "img1", FileName: "shot.png", ContentType: "image/png", Bytes: 95})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AddChatAttachment(ctx, "linkshort/linkshort", "anna", factoryd.ChatAttachment{Conversation: 1, MessageID: id,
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

// The threads a fund resumes are those whose newest row is the chat
// budget's stop: a thread answered after its stop, a stop row of a factory
// cap, an archived thread and another project's thread are not.
func TestOnlyThreadsEndingInTheChatBudgetStopAreStopped(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	stop := factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageBudget, BirthKind: factoryd.EventChatBudgetSpent, Content: "The chat's budget is used up."}
	for _, m := range []struct {
		repo, login string
		m           factoryd.ChatMessage
	}{
		{"sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "what is open?", Conversation: 1}},
		{"sf/code", "anna", chatWithConversation(stop, 1)},
		{"sf/code", "anna", chatWithConversation(stop, 2)},
		{"sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "go on", Conversation: 2}},
		{"sf/code", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageBudget, Content: "The factory's month cap is used up.", Conversation: 3}},
		{"sf/code", "anna", chatWithConversation(stop, 4)},
		{"sf/code", "bob", chatWithConversation(stop, 1)},
		{"linkshort/linkshort", "anna", chatWithConversation(stop, 1)},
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
	if want := []factoryd.ChatConversation{{Login: "anna", Number: 1}, {Login: "bob", Number: 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the stopped threads = %+v, want %+v", got, want)
	}
}

// The badge's ask rows are login's escalations and pokes about a card on a repository, every
// thread's, oldest first, with their choices. A poke carries the time of the human's first press
// or words after it in its own thread.
func TestTheBadgeAsksAreEscalationsAndPokesWithTheirPresses(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	failed := func(task string, n int64) factoryd.ChatMessage {
		m, _ := factoryd.PokeOf(kernel.Event{Kind: factoryd.EventTaskEnded, TaskID: task, Detail: map[string]any{"state": "failed"}}, kernel.Task{ID: task, Kind: "agent", IssueNumber: 21}, kernel.Task{})
		m.Conversation = n
		return m
	}
	ids := map[string]int64{}
	for _, m := range []struct {
		name, repo, login string
		m                 factoryd.ChatMessage
	}{
		{"ask", "sf/code", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageEscalation, Content: "#13 needs you.", Choices: []string{"Yes", "No"}, TaskID: "t-e", Conversation: 1}},
		{"failed", "sf/code", "anna", failed("t-f", 1)},
		{"wake", "sf/code", "anna", factoryd.ChatMessage{Role: "user", BirthKind: "wake_ask", Content: "#21 failed.", Conversation: 1}},
		{"inform", "sf/code", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, BirthKind: factoryd.EventPullRequestMerged, Content: "#21 merged; the chain is running.", TaskID: "t-f", Conversation: 1}},
		{"press", "sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "Not now", Conversation: 1}},
		{"words", "sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "and #22?", Conversation: 1}},
		{"other thread", "sf/code", "anna", failed("t-g", 2)},
		{"agent", "sf/code", "anna", factoryd.ChatMessage{Role: "assistant", Content: "Noted.", Conversation: 2}},
		{"bob", "sf/code", "bob", factoryd.ChatMessage{Role: "user", Content: "Try the failed card again", Conversation: 2}},
		{"later", "sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "later", Conversation: 1}},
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
	i := slices.IndexFunc(thread, func(m factoryd.ChatMessage) bool { return m.ID == ids["press"] })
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
		{ids["ask"], 1, "t-e", factoryd.MessageEscalation, []string{"Yes", "No"}, stamp(time.Time{})},
		{ids["failed"], 1, "t-f", factoryd.MessagePoke, []string{"Try the failed card again", "Not now"}, stamp(thread[i].At)},
		{ids["inform"], 1, "t-f", factoryd.MessagePoke, nil, stamp(time.Time{})},
		{ids["other thread"], 2, "t-g", factoryd.MessagePoke, []string{"Try the failed card again", "Not now"}, stamp(time.Time{})},
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("the ask rows =\n%+v\nwant\n%+v", out, want)
	}
}

// The open asks are login's ask rows on a repository that no later row of their thread closed,
// oldest first. An answered or replaced ask is closed, and ChatAskByID reads one ask row's closing times.
func TestOpenAsksAreThoseNoLaterRowClosed(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	ids := map[string]int64{}
	for _, m := range []struct {
		name, login string
		m           factoryd.ChatMessage
	}{
		{"answered", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Keep the cache?", Choices: []string{"keep it", "drop it"}, Conversation: 4}},
		{"its answer", "anna", factoryd.ChatMessage{Role: "user", Content: "keep it", Conversation: 4}},
		{"older", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Close #5?", Choices: []string{"close it", "hold"}, Conversation: 5}},
		{"bound", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Close #5 now?", Choices: []string{"close it", "hold"}, Conversation: 5, Proposal: "ask-5"}},
		{"typed", "anna", factoryd.ChatMessage{Role: "user", Content: "close it, do it now", Conversation: 5}},
		{"open", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Close #6?", Choices: []string{"close it", "hold"}, Conversation: 6, Proposal: "ask-6"}},
		{"wake", "anna", factoryd.ChatMessage{Role: "user", BirthKind: "wake_timer", Content: "Timer: check #6.", Conversation: 6}},
		{"agent", "anna", factoryd.ChatMessage{Role: "assistant", Content: "It waits.", Conversation: 6}},
		{"bob's", "bob", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Close #5?", Choices: []string{"close it", "hold"}, Conversation: 5}},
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
		want factoryd.PokeSettle
	}{
		{"answered", factoryd.PokeSettle{Word: "answered", By: "anna", At: at[ids["its answer"]]}},
		{"older", factoryd.PokeSettle{Word: "superseded", At: at[ids["bound"]]}},
		{"bound", factoryd.PokeSettle{Word: "answered", By: "anna", At: at[ids["typed"]]}},
		{"open", factoryd.PokeSettle{Open: true}},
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

// A human's rows land in their current conversation, 1 until they start a new one, so a second
// start without a message keeps the number. ChatMessages reads the current one unless told another,
// and another human's or project's conversation stays as it was.
func TestRowsLandInTheCurrentConversationUntilANewOne(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	add := func(repo, login, content string) {
		t.Helper()
		if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: content}); err != nil {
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
	if want := []factoryd.ChatConversation{{Login: "anna", Number: 2, Title: "third", State: factoryd.ThreadActive, Current: true, FirstAt: third[0].At, LastAt: third[0].At, Messages: 1, Unswept: 1},
		{Login: "anna", Number: 1, Title: "first", State: factoryd.ThreadActive, FirstAt: old[0].At, LastAt: old[1].At, Messages: 2, Unswept: 2}}; err != nil || !reflect.DeepEqual(list, want) {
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
