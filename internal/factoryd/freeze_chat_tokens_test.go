package factoryd

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

func chatTokenStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgStore(t, "factoryd", "")
	if _, err := s.db.Exec(`TRUNCATE chat_tokens, chat_messages, chat_conversations CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}

func newChatToken(hash, login string) ChatToken {
	return ChatToken{Hash: hash, Login: login, Repository: "acme/app", Name: "laptop", Sealed: "sealed-" + hash,
		Expires: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func addChatToken(t *testing.T, s *PGStore, hash, login string) int64 {
	t.Helper()
	id, err := s.AddChatToken(context.Background(), newChatToken(hash, login))
	if err != nil {
		t.Fatalf("AddChatToken %s: %v", hash, err)
	}
	return id
}

func TestChatMessageTokenRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := chatTokenStore(t)
	if _, err := s.AddChatMessage(ctx, "acme/app", "sebastian", ChatMessage{Role: "user", Content: "a", Token: "laptop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatMessage(ctx, "acme/app", "sebastian", ChatMessage{Role: "user", Content: "b"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ChatMessages(ctx, "acme/app", "sebastian", 0, 10)
	if err != nil || len(got) != 2 || got[0].Token != "laptop" || got[1].Token != "" {
		t.Errorf("messages = %+v, %v", got, err)
	}
}

func TestDeleteConversationFreesItsChatToken(t *testing.T) {
	ctx := context.Background()
	s := chatTokenStore(t)
	own := addChatToken(t, s, "h1", "sebastian")
	other := addChatToken(t, s, "h2", "sebastian")
	alices := addChatToken(t, s, "h3", "alice")
	elsewhere := newChatToken("h4", "sebastian")
	elsewhere.Repository = "acme/web"
	elsewhereID, err := s.AddChatToken(ctx, elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, n             int64
		repository, login string
	}{{own, 2, "acme/app", "sebastian"}, {other, 3, "acme/app", "sebastian"}, {alices, 2, "acme/app", "alice"}, {elsewhereID, 2, "acme/web", "sebastian"}} {
		if _, err := s.AddChatMessage(ctx, c.repository, c.login, ChatMessage{Role: "user", Content: "hi", Conversation: c.n}); err != nil {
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

func TestChatMessagesAfterPagesForward(t *testing.T) {
	ctx := context.Background()
	s := chatTokenStore(t)
	var ids []int64
	for i := range 5 {
		id, err := s.AddChatMessage(ctx, "acme/app", "sebastian", ChatMessage{Role: "user", Content: fmt.Sprint("m", i), Conversation: 2})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := s.AddChatMessage(ctx, "acme/app", "sebastian", ChatMessage{Role: "user", Content: "elsewhere", Conversation: 3}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		after int64
		limit int
		want  []string
	}{
		{ids[0], 2, []string{"m1", "m2"}},
		{ids[2], 2, []string{"m3", "m4"}},
		{ids[4], 2, nil},
	} {
		rows, err := s.ChatMessagesAfter(ctx, "acme/app", "sebastian", 2, c.after, c.limit)
		var got []string
		for _, m := range rows {
			got = append(got, m.Content)
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("after %d, %d rows = %q, %v; want %q", c.after, c.limit, got, err, c.want)
		}
	}
}
