package console

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// fakeChatTokens is the rig's chat token store.
type fakeChatTokens struct {
	mu   sync.Mutex
	rows []factoryd.ChatToken
}

func (f *fakeChatTokens) AddChatToken(_ context.Context, t factoryd.ChatToken) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t.ID = int64(len(f.rows) + 1)
	t.Created = time.Now()
	f.rows = append(f.rows, t)
	return t.ID, nil
}

func (f *fakeChatTokens) ChatTokenByHash(_ context.Context, hash string) (factoryd.ChatToken, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.rows {
		if t.Hash == hash {
			return t, true, nil
		}
	}
	return factoryd.ChatToken{}, false, nil
}

func (f *fakeChatTokens) ChatTokensOf(_ context.Context, login string) ([]factoryd.ChatToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []factoryd.ChatToken
	for _, t := range f.rows {
		if t.Login == login && t.Revoked.IsZero() {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeChatTokens) RevokeChatToken(_ context.Context, id int64, login string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.ID == id && t.Login == login && t.Revoked.IsZero() {
			f.rows[i].Revoked = now
			return true, nil
		}
	}
	return false, nil
}

// TouchChatToken moves id's last use to now, at most once a minute, as
// the store does.
func (f *fakeChatTokens) TouchChatToken(_ context.Context, id int64, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.ID == id && (t.LastUsed.IsZero() || t.LastUsed.Before(now.Add(-time.Minute))) {
			f.rows[i].LastUsed = now
		}
	}
	return nil
}

// ClaimChatTokenConversation gives token id thread n while it has none
// and answers the thread in force, as the store does.
func (f *fakeChatTokens) ClaimChatTokenConversation(_ context.Context, id, n int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.ID == id {
			if t.Conversation == 0 {
				f.rows[i].Conversation = n
			}
			return f.rows[i].Conversation, nil
		}
	}
	return 0, sql.ErrNoRows
}

// free gives the tokens whose own thread was login's n on repository
// none, as the store's thread delete does.
func (f *fakeChatTokens) free(repository, login string, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.Repository == repository && t.Login == login && t.Conversation == n {
			f.rows[i].Conversation = 0
		}
	}
}

func TestScrubTokensRemovesChatToken(t *testing.T) {
	bearer := "sfc_" + strings.Repeat("aBcD-_", 7) + "a"
	got, github, chat := scrubTokens("my key is " + bearer + " ok")
	if github || !chat || got != "my key is "+tokenMask+" ok" {
		t.Fatalf("scrubTokens = %q, GitHub %v, chat %v", got, github, chat)
	}
}

func TestChatTokenBearerShape(t *testing.T) {
	b, h, err := newChatToken()
	if err != nil || len(b) != 47 || redact.ChatToken.FindString(b) != b || h != chatTokenHash(b) || len(h) != 64 {
		t.Fatalf("newChatToken = %q, %q, %v", b, h, err)
	}
}

func TestAPIErrorMasksTheBearerTheCallSent(t *testing.T) {
	const token = "tok-9f8e7d6c5b4a3921"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"bad credential `+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`"}`)
	}))
	defer srv.Close()
	c := &Console{cfg: Config{ForgejoURL: srv.URL, HTTP: srv.Client()}}
	_, err := c.call(context.Background(), token, "GET", "/api/v1/x", nil, 200, 1<<20)
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "bad credential [redacted]") {
		t.Fatalf("error = %v, want the token masked", err)
	}
	var ae *apiError
	if !errors.As(err, &ae) || strings.Contains(ae.reason(), token) {
		t.Fatalf("reason = %v", ae)
	}
}
