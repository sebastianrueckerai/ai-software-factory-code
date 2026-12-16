package console_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

func chatToken(hash, login string) factoryd.ChatToken {
	return factoryd.ChatToken{Hash: hash, Login: login, Repository: "acme/app", Name: "laptop", Sealed: "sealed-" + hash,
		Expires: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func addToken(t *testing.T, s *messenger.Store, hash, login string) int64 {
	t.Helper()
	id, err := s.AddChatToken(context.Background(), chatToken(hash, login))
	if err != nil {
		t.Fatalf("AddChatToken %s: %v", hash, err)
	}
	return id
}

func TestOnlyItsOwnerRevokesATokenAndOnlyOnce(t *testing.T) {
	s, ctx := &messenger.Store{PGStore: factorydtest.Store(t, "console")}, t.Context()
	id := addToken(t, s, "h1", "sebastian")
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	if ok, err := s.RevokeChatToken(ctx, id, "bob", now); ok || err != nil {
		t.Fatalf("bob revoked: %v, %v", ok, err)
	}
	if got, _, _ := s.ChatTokenByHash(ctx, "h1"); !got.Revoked.IsZero() {
		t.Errorf("revoked at %v", got.Revoked)
	}
	if ok, err := s.RevokeChatToken(ctx, id, "sebastian", now); !ok || err != nil {
		t.Fatalf("own revoke: %v, %v", ok, err)
	}
	if ok, _ := s.RevokeChatToken(ctx, id, "sebastian", now); ok {
		t.Error("second revoke answered true")
	}
	if got, _, _ := s.ChatTokenByHash(ctx, "h1"); !got.Revoked.Equal(now) {
		t.Errorf("revoked at %v, want %v", got.Revoked, now)
	}
}

// Deleting a conversation frees the thread of the token that claimed it, and
// only that: another token, another human's and another project's keep theirs.
func TestDeletingAConversationFreesItsTokensThread(t *testing.T) {
	s, ctx := &messenger.Store{PGStore: factorydtest.Store(t, "console")}, t.Context()
	own, other, alices := addToken(t, s, "h1", "sebastian"), addToken(t, s, "h2", "sebastian"), addToken(t, s, "h3", "alice")
	web := chatToken("h4", "sebastian")
	web.Repository = "acme/web"
	webID, err := s.AddChatToken(ctx, web)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, n             int64
		repository, login string
	}{{own, 2, "acme/app", "sebastian"}, {other, 3, "acme/app", "sebastian"}, {alices, 2, "acme/app", "alice"}, {webID, 2, "acme/web", "sebastian"}} {
		if _, err := s.AddChatMessage(ctx, c.repository, c.login, messenger.ChatMessage{Role: "user", Content: "hi", Conversation: c.n}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ClaimChatTokenConversation(ctx, c.id, c.n); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.DeleteConversation(ctx, "acme/app", "sebastian", 2); err != nil {
		t.Fatal(err)
	}
	for hash, want := range map[string]int64{"h1": 0, "h2": 3, "h3": 2, "h4": 2} {
		if got, _, err := s.ChatTokenByHash(ctx, hash); err != nil || got.Conversation != want {
			t.Errorf("token %s's conversation = %d, %v; want %d", hash, got.Conversation, err, want)
		}
	}
}
