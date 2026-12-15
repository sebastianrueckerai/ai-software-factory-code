package messenger_test

import (
	"testing"
)

// A card's thread is one per card: the first member who opens the door
// binds it, every later caller gets the same conversation, and the
// binding row carries the card and its title.
func TestACardHasOneThreadBoundByItsFirstCaller(t *testing.T) {
	s := chatStoreOf(t, "chat")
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
