package console

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
