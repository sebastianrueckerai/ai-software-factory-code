package factoryd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeKeyLiteLLM is LiteLLM's key endpoints as removal reads them: the list
// with every key's task_id metadata, and the delete.
type fakeKeyLiteLLM struct {
	mu      sync.Mutex
	keys    []liteKey
	deleted []string
}

func (l *fakeKeyLiteLLM) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer sk-master" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/key/list"):
			json.NewEncoder(w).Encode(keyList{Keys: l.keys, TotalPages: 1})
		case r.Method == http.MethodPost && r.URL.Path == "/key/delete":
			var body struct{ Keys []string }
			json.NewDecoder(r.Body).Decode(&body)
			l.deleted = append(l.deleted, body.Keys...)
			l.keys = slices.DeleteFunc(l.keys, func(k liteKey) bool { return slices.Contains(body.Keys, k.Token) })
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (l *fakeKeyLiteLLM) holds(token string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.keys, func(k liteKey) bool { return k.Token == token })
}

// LiteLLM's delete takes the key hashes of exactly the tasks named, and a
// task whose keys are gone already deletes none.
func TestDeleteTaskKeys(t *testing.T) {
	l := &fakeKeyLiteLLM{keys: []liteKey{
		{Token: "sk-a", Metadata: map[string]any{"task_id": "t-1"}},
		{Token: "sk-b", Metadata: map[string]any{"task_id": "t-1"}},
		{Token: "sk-c", Metadata: map[string]any{"task_id": "t-2"}},
	}}
	srv := l.server(t)
	admin := &LiteLLMAdmin{BaseURL: srv.URL, MasterKey: "sk-master", HTTP: srv.Client()}
	n, err := admin.DeleteTaskKeys(context.Background(), []string{"t-1"})
	if err != nil || n != 2 || l.holds("sk-a") || l.holds("sk-b") || !l.holds("sk-c") {
		t.Fatalf("= %d, %v; a %v b %v c %v", n, err, l.holds("sk-a"), l.holds("sk-b"), l.holds("sk-c"))
	}
	if n, err := admin.DeleteTaskKeys(context.Background(), []string{"t-1"}); err != nil || n != 0 {
		t.Fatalf("a second delete of t-1 = %d, %v", n, err)
	}
	if _, err := admin.DeleteTaskKeys(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

// A project registered again in the month of its removal gets a chat task
// of its own: the old registration's closed chat keeps its id.
func TestPGChatOfARegistration(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "factoryd_chat_of_registration", "")
	if err := s.InsertTask(ctx, Task{ID: "t-chat-a-2026-12", Repository: "sf/a@removed-20261210T040326Z", Kind: KindChat, Status: "closed", Objective: "chat"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO projects (name, created_at) VALUES ('a', '2026-12-10T06:20:01Z')`); err != nil {
		t.Fatal(err)
	}
	chat, err := s.EnsureChatTask(ctx, "a", "sf/a", 5, time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if chat.ID != "t-chat-a-10T062001-2026-12" || chat.Status != "running" || chat.Repository != "sf/a" {
		t.Fatalf("chat %s %s %s; want t-chat-a-10T062001-2026-12 running on sf/a", chat.ID, chat.Status, chat.Repository)
	}
	if old, _, err := s.Task(ctx, "t-chat-a-2026-12"); err != nil || old.Status != "closed" {
		t.Fatalf("the old chat: %s, %v; want closed", old.Status, err)
	}
}
