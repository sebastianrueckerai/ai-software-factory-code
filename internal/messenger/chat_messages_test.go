package messenger_test

import (
	"context"
	"reflect"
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

// The threads a fund resumes are those whose newest row is the chat
// budget's stop: a thread answered after its stop, a stop row of a factory
// cap, an archived thread and another project's thread are not.
func TestOnlyThreadsEndingInTheChatBudgetStopAreStopped(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	stop := factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageBudget, BirthKind: kernel.EventChatBudgetSpent, Content: "The chat's budget is used up."}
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
