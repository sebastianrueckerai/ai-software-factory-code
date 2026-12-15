package freeze_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func chatToken(hash, login string) factoryd.ChatToken {
	return factoryd.ChatToken{Hash: hash, Login: login, Repository: "acme/app", Name: "laptop", Sealed: "sealed-" + hash,
		Expires: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func addToken(t *testing.T, s *factoryd.PGStore, hash, login string) int64 {
	t.Helper()
	id, err := s.AddChatToken(context.Background(), chatToken(hash, login))
	if err != nil {
		t.Fatalf("AddChatToken %s: %v", hash, err)
	}
	return id
}

func thread(t *testing.T, s *factoryd.PGStore, n int64, current bool) {
	t.Helper()
	exec(t, s, `INSERT INTO chat_conversations (repository, login, conversation, current) VALUES ('acme/app', 'sebastian', $1, $2)`, n, current)
}

func TestOnlyItsOwnerRevokesATokenAndOnlyOnce(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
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

func TestAHumansTokensAreListedNewestFirstWithoutTheRevoked(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	a := addToken(t, s, "h1", "sebastian")
	b := addToken(t, s, "h2", "sebastian")
	addToken(t, s, "h3", "bob")
	got, err := s.ChatTokensOf(ctx, "sebastian")
	if err != nil || len(got) != 2 || got[0].ID != b || got[1].ID != a {
		t.Fatalf("newest first: tokens = %+v, %v", got, err)
	}
	if _, err := s.RevokeChatToken(ctx, a, "sebastian", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err = s.ChatTokensOf(ctx, "sebastian")
	if err != nil || len(got) != 1 || got[0].ID != b {
		t.Errorf("tokens = %+v, %v", got, err)
	}
}

func TestTheFirstClaimOfATokensThreadWins(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	id := addToken(t, s, "h1", "sebastian")
	for _, n := range []int64{7, 9} {
		if got, err := s.ClaimChatTokenConversation(ctx, id, n); err != nil || got != 7 {
			t.Errorf("claim %d = %d, %v; want 7", n, got, err)
		}
	}
	if _, err := s.ClaimChatTokenConversation(ctx, id+100, 7); err == nil {
		t.Error("the claim of a token that does not exist answered no error")
	}
}

// A side thread takes the number past the highest, carries its title, and
// leaves the current thread current.
func TestASideThreadTakesTheNextNumberAndKeepsTheCurrentOne(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	thread(t, s, 3, true)
	thread(t, s, 4, false)
	n, err := s.SideConversation(ctx, "acme/app", "sebastian", "laptop")
	if err != nil || n != 5 {
		t.Fatalf("side = %d, %v; want 5", n, err)
	}
	if cur, _ := s.CurrentConversation(ctx, "acme/app", "sebastian"); cur != 3 {
		t.Errorf("current = %d, want 3", cur)
	}
	var title string
	if err := s.DB().QueryRowContext(ctx, `SELECT title FROM chat_conversations WHERE repository = 'acme/app' AND login = 'sebastian' AND conversation = 5`).Scan(&title); err != nil || title != "laptop" {
		t.Errorf("title = %q, %v", title, err)
	}
}

// A human with no thread at all keeps conversation 1, which their browser
// shows: the side thread takes 2.
func TestASideThreadOfAHumanWithNoThreadIsTwo(t *testing.T) {
	sideKeepsCurrent(t, pgStore(t), 1, 2)
}

// sideKeepsCurrent checks that sebastian's current conversation on
// acme/app is cur before and after a side thread, which is side.
func sideKeepsCurrent(t *testing.T, s *factoryd.PGStore, cur, side int64) {
	t.Helper()
	ctx := t.Context()
	if got, err := s.CurrentConversation(ctx, "acme/app", "sebastian"); err != nil || got != cur {
		t.Fatalf("current before = %d, %v; want %d", got, err, cur)
	}
	n, err := s.SideConversation(ctx, "acme/app", "sebastian", "laptop")
	if err != nil || n != side {
		t.Fatalf("side = %d, %v; want %d", n, err, side)
	}
	if got, err := s.CurrentConversation(ctx, "acme/app", "sebastian"); err != nil || got != cur {
		t.Errorf("current after = %d, %v; want %d still", got, err, cur)
	}
}

// Deleting a conversation frees the thread of the token that claimed it, and
// only that: another token, another human's and another project's keep theirs.
func TestDeletingAConversationFreesItsTokensThread(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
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
		if _, err := s.AddChatMessage(ctx, c.repository, c.login, factoryd.ChatMessage{Role: "user", Content: "hi", Conversation: c.n}); err != nil {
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
