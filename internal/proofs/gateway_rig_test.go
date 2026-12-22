package proofs_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// gatewayFake is the model gateway and LiteLLM's admin API: a call of
// the model gets the next answer queued, a call past the queue is a 502.
type gatewayFake struct {
	URL string

	mu      sync.Mutex
	answers []string
	calls   []string // each call's user message
	tasks   []string // each call's task header
	lasts   []string // each call's last message
}

func newGatewayFake(t *testing.T) *gatewayFake {
	t.Helper()
	g := &gatewayFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/key/list":
			_, _ = io.WriteString(w, `{"keys":[],"total_pages":1}`)
		case "/v1/chat/completions":
			var body struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.Unmarshal(b, &body)
			if r.Header.Get("X-Factory-Purpose") == policy.PurposeIntentCheck {
				// the intent check finds every revision inside what was asked
				out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "",
					"tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": prompts.AnswerToolName, "arguments": `{"label":"inside"}`}}}}}}})
				_, _ = w.Write(out)
				return
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			g.calls = append(g.calls, body.Messages[1].Content)
			g.tasks = append(g.tasks, r.Header.Get("X-Factory-Task"))
			g.lasts = append(g.lasts, body.Messages[len(body.Messages)-1].Content)
			if len(g.answers) == 0 {
				http.Error(w, "no answer queued", http.StatusBadGateway)
				return
			}
			args := g.answers[0]
			g.answers = g.answers[1:]
			out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "",
				"tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": prompts.AnswerToolName, "arguments": args}}}}}}})
			_, _ = w.Write(out)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

// answer queues the answer's arguments for the next calls of the model.
func (g *gatewayFake) answer(args ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers = append(g.answers, args...)
}

func (g *gatewayFake) asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

func (g *gatewayFake) supervisor() *factoryd.SupervisorModel {
	return &factoryd.SupervisorModel{GatewayURL: g.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}}
}

func (g *gatewayFake) litellm() *factoryd.LiteLLMAdmin {
	return &factoryd.LiteLLMAdmin{BaseURL: g.URL, MasterKey: "mk"}
}
