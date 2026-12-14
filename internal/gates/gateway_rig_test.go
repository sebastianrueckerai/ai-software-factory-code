package gates_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }

// reply is what the model gateway answers one call of the chat route.
type reply struct {
	args    string // the answer tool's arguments
	content string // plain content, when args is empty
	status  int    // a refusal's status; 0 = the answer
	body    string // the refusal's body
	finish  string // the answer's finish reason
}

// call is one call of the chat route as the gateway saw it.
type call struct {
	system, user, last string
	task, purpose      string
	model              string
	body               map[string]any
}

// gatewayFake is the model gateway, LiteLLM's key API and the label door: a call of the model
// gets the next reply queued, a call past the queue is a 502.
type gatewayFake struct {
	URL string

	mu      sync.Mutex
	replies []reply
	calls   []call
	labels  []string
	labeled []gateway.LabelIn
}

func newGatewayFake(t *testing.T) *gatewayFake {
	t.Helper()
	g := &gatewayFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		defer g.mu.Unlock()
		switch r.URL.Path {
		case "/key/list":
			_, _ = io.WriteString(w, `{"keys":[],"total_pages":1}`)
		case "/v1/tools/" + policy.Label:
			var in gateway.LabelIn
			_ = json.Unmarshal(b, &in)
			g.labeled = append(g.labeled, in)
			if len(g.labeled) > len(g.labels) {
				http.Error(w, "provider answered 503", http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, g.labels[len(g.labeled)-1])
		case "/v1/chat/completions":
			var body struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.Unmarshal(b, &body)
			c := call{task: r.Header.Get(gateway.HeaderFactoryTask), purpose: r.Header.Get(gateway.HeaderFactoryPurpose)}
			_ = json.Unmarshal(b, &c.body)
			c.model, _ = c.body["model"].(string)
			for _, m := range body.Messages {
				switch m.Role {
				case "system":
					c.system += m.Content
				case "user":
					if c.user == "" {
						c.user = m.Content
					}
				}
			}
			if n := len(body.Messages); n > 0 {
				c.last = body.Messages[n-1].Content
			}
			g.calls = append(g.calls, c)
			if len(g.replies) == 0 {
				http.Error(w, "no answer queued", http.StatusBadGateway)
				return
			}
			rp := g.replies[0]
			g.replies = g.replies[1:]
			if rp.status != 0 {
				w.WriteHeader(rp.status)
				_, _ = io.WriteString(w, rp.body)
				return
			}
			msg := map[string]any{"content": rp.content}
			if rp.args != "" {
				msg = map[string]any{"content": "", "tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": prompts.AnswerToolName, "arguments": rp.args}}}}
			}
			choice := map[string]any{"message": msg}
			if rp.finish != "" {
				choice["finish_reason"] = rp.finish
			}
			out, _ := json.Marshal(map[string]any{"choices": []any{choice}})
			_, _ = w.Write(out)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

// answer queues the answer tool's arguments for the next calls of the model.
func (g *gatewayFake) answer(args ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, a := range args {
		g.replies = append(g.replies, reply{args: a})
	}
}

// reply queues replies as they are.
func (g *gatewayFake) reply(rs ...reply) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.replies = append(g.replies, rs...)
}

// label queues the label door's answers.
func (g *gatewayFake) label(answers ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.labels = append(g.labels, answers...)
}

// asked is every call of the chat route so far.
func (g *gatewayFake) asked() []call {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]call(nil), g.calls...)
}

// labelCalls is every call of the label door so far.
func (g *gatewayFake) labelCalls() []gateway.LabelIn {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]gateway.LabelIn(nil), g.labeled...)
}

func (g *gatewayFake) supervisor() *factoryd.SupervisorModel {
	return &factoryd.SupervisorModel{GatewayURL: g.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}}
}

func (g *gatewayFake) litellm() *factoryd.LiteLLMAdmin {
	return &factoryd.LiteLLMAdmin{BaseURL: g.URL, MasterKey: "mk"}
}
