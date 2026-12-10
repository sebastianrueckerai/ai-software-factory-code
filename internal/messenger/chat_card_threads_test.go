package messenger_test

import (
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A card's thread is one per card: the first member who opens the door
// binds it, every later caller gets the same conversation, and the
// binding row carries the card and its title.
func TestACardHasOneThreadBoundByItsFirstCaller(t *testing.T) {
	s := chatStoreOf(t, "chat_card_threads")
	ctx := t.Context()
	first, err := s.EnsureCardThread(ctx, "sf/code", "sebastian", "t-1")
	if err != nil {
		t.Fatalf("the first call: %v", err)
	}
	if second, err := s.EnsureCardThread(ctx, "sf/code", "bob", "t-1"); err != nil || second != first {
		t.Fatalf("the second call: %d (%v), want the bound thread %d", second, err, first)
	}
	if who, n, ok, err := s.CardThreadFor(ctx, "sf/code", "t-1"); err != nil || !ok || who != "sebastian" || n != first {
		t.Fatalf("CardThreadFor = %q %d %t %v, want sebastian %d", who, n, ok, err, first)
	}
	var login, taskID, title string
	if err := s.DB().QueryRow(`SELECT login, task_id, title FROM chat_conversations
		WHERE repository = $1 AND conversation = $2`, "sf/code", first).Scan(&login, &taskID, &title); err != nil {
		t.Fatal(err)
	}
	if login != "sebastian" || taskID != "t-1" || title != "#t-1" {
		t.Fatalf("the binding row: %q %q %q, want sebastian t-1 #t-1", login, taskID, title)
	}
	// another card's thread is its own binding, even on the same number
	// of another member
	if _, err := s.EnsureCardThread(ctx, "sf/code", "bob", "t-2"); err != nil {
		t.Fatal(err)
	}
	if who, n, ok, err := s.CardThreadFor(ctx, "sf/code", "t-2"); err != nil || !ok || who != "bob" {
		t.Fatalf("t-2's binding = %q %d %t %v, want bob's own thread", who, n, ok, err)
	}
}

// ProjectConversations lists every member's threads on a repository,
// each named by its owner: the same number under two members is two
// threads, not one merged.
func TestProjectConversationsNameEveryOwner(t *testing.T) {
	s := chatStoreOf(t, "chat_card_threads")
	ctx := t.Context()
	for _, login := range []string{"sebastian", "bob"} {
		if _, err := s.EnsureInbox(ctx, "sf/code", login); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		login string
		rows  int
	}{
		{"sebastian", 2},
		{"bob", 1},
	} {
		for i := range row.rows {
			if _, err := s.AddChatMessage(ctx, "sf/code", row.login, factoryd.ChatMessage{Role: "user",
				Content: fmt.Sprintf("%s's row %d", row.login, i), Conversation: 1}); err != nil {
				t.Fatal(err)
			}
		}
	}
	list, err := s.ProjectConversations(ctx, "sf/code")
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, th := range list {
		counts[fmt.Sprintf("%s %d %t", th.Login, th.Number, th.Inbox)] = th.Messages
	}
	want := map[string]int64{
		"sebastian 1 false": 2,
		"bob 1 false":       1,
	}
	for k, n := range want {
		if counts[k] != n {
			t.Errorf("thread %s = %d messages, want %d (all rows: %v)", k, counts[k], n, counts)
		}
	}
	inboxes := 0
	for _, th := range list {
		if th.Inbox {
			inboxes++
		}
	}
	if inboxes != 2 || len(list) != 4 {
		t.Fatalf("%d threads, %d inboxes: want 4 threads, one inbox per member: %+v", len(list), inboxes, list)
	}
}

// CardThreads is CardThreadFor for many cards at once: one read of the
// project's bindings, cards with no thread left out.
func TestCardThreadsReadManyBindingsAtOnce(t *testing.T) {
	s := chatStoreOf(t, "chat_card_threads")
	ctx := t.Context()
	one, err := s.EnsureCardThread(ctx, "sf/code", "sebastian", "t-1")
	if err != nil {
		t.Fatalf("bind t-1: %v", err)
	}
	two, err := s.EnsureCardThread(ctx, "sf/code", "bob", "t-2")
	if err != nil {
		t.Fatalf("bind t-2: %v", err)
	}
	if _, err := s.NewConversation(ctx, "sf/code", "sebastian"); err != nil {
		t.Fatal(err)
	}
	threads, err := s.CardThreads(ctx, "sf/code", []string{"t-1", "t-2", "t-9"})
	if err != nil {
		t.Fatalf("CardThreads: %v", err)
	}
	if len(threads) != 2 ||
		threads["t-1"] != (factoryd.CardThread{Login: "sebastian", Conversation: one}) ||
		threads["t-2"] != (factoryd.CardThread{Login: "bob", Conversation: two}) {
		t.Fatalf("CardThreads = %+v, want sebastian %d and bob %d", threads, one, two)
	}
}
