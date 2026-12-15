package planning_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// roundsGateway is a scripted chat-completions gateway: answers in order,
// past the last the last one again, each after delay.
type roundsGateway struct {
	mu       sync.Mutex
	srv      *httptest.Server
	answers  []string
	finishes []string // per answer; past the last "stop"
	statuses []int    // per answer; past the last 200
	delay    time.Duration
	chats    []map[string]any
	calls    int
}

func roundsNewGateway(answers []string, finishes []string, delay time.Duration) *roundsGateway {
	g := &roundsGateway{answers: answers, finishes: finishes, delay: delay}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tools/label") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choice":"false","p":0.99}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var chat map[string]any
		json.Unmarshal(body, &chat) // #nosec G104 -- a malformed call answers a refusal below
		g.mu.Lock()
		n := g.calls
		g.calls++
		g.chats = append(g.chats, chat)
		i := n
		if i >= len(g.answers) {
			i = len(g.answers) - 1
		}
		answer, finish, status := g.answers[i], "stop", 200
		if i < len(g.finishes) {
			finish = g.finishes[i]
		}
		if i < len(g.statuses) {
			status = g.statuses[i]
		}
		g.mu.Unlock()
		time.Sleep(g.delay)
		if status != 200 {
			http.Error(w, `{"message":"blip"}`, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": 1, "model": "fake/main",
			"choices": []any{map[string]any{"index": 0,
				"message": map[string]any{"role": "assistant", "content": answer}, "finish_reason": finish}},
			"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 45, "total_tokens": 165, "cost": 0.5},
		})
	}))
	return g
}

// roundsCardMap is card as its answer carries it, without factoryd's stamps.
func roundsCardMap(t *testing.T, c any) map[string]any {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// roundsWithCompletionSupervisor rebuilds the runner with the completion
// that ends a card and sup as its supervisor model.
func (w *world) roundsWithCompletionSupervisor(sup *factoryd.SupervisorModel) {
	w.t.Helper()
	done := &factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(w.t)}
	r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj, done, w.objects, sup)
	if err != nil {
		w.t.Fatal(err)
	}
	w.runner = r
}
