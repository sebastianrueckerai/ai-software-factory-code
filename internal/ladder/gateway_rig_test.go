package ladder_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
)

// call is one call of the gateway's chat route as the fake saw it.
type call struct {
	model   string
	task    string
	purpose string
	system  string
	last    string
	tools   []string
	forced  string
	body    map[string]any
}

// gwReply is what the fake answers the chat route's next call: the answer
// tool's arguments (bad JSON keeps the answer refused), plain text, or a
// refusal with its gateway decision.
type gwReply struct {
	args     string
	text     string
	tool     string
	status   int
	decision string
	message  string
	delay    time.Duration
}

// gatewayFake is the model gateway the ladder rig calls: a call gets the
// next queued reply; a call past the queue is refused, which ends a
// conversation handed up on its own.
type gatewayFake struct {
	URL     string
	mu      sync.Mutex
	n       int
	replies []gwReply
	calls   []call
}

func newGatewayFake(t *testing.T) *gatewayFake {
	t.Helper()
	g := &gatewayFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body struct {
			Model      string          `json:"model"`
			ToolChoice json.RawMessage `json:"tool_choice"`
			Messages   []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(b, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var forced struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		_ = json.Unmarshal(body.ToolChoice, &forced)
		g.mu.Lock()
		var rp gwReply
		if len(g.replies) > 0 {
			rp = g.replies[0]
			g.replies = g.replies[1:]
		}
		g.mu.Unlock()
		c := call{model: body.Model, task: r.Header.Get(gateway.HeaderFactoryTask), purpose: r.Header.Get(gateway.HeaderFactoryPurpose),
			forced: forced.Function.Name, system: "", last: ""}
		_ = json.Unmarshal(b, &c.body)
		for _, msg := range body.Messages {
			switch msg.Role {
			case "system":
				c.system += msg.Content
			case "user":
				c.last = msg.Content
			}
		}
		for _, tl := range body.Tools {
			c.tools = append(c.tools, tl.Function.Name)
		}
		g.mu.Lock()
		g.calls = append(g.calls, c)
		g.n++
		n := g.n
		delay := rp.delay
		g.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if rp.status != 0 {
			w.Header().Set(gateway.HeaderDecision, rp.decision)
			http.Error(w, rp.message, rp.status)
			return
		}
		args := any(rp.args)
		var m map[string]any
		if err := json.Unmarshal([]byte(rp.args), &m); err == nil {
			args = m
		}
		fakemodel.Answer(w, false, n, rp.tool, args, rp.text)
	}))
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

// answer queues the answer tool's arguments for the conversation's next
// calls, in order.
func (g *gatewayFake) answer(args ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, a := range args {
		g.replies = append(g.replies, gwReply{args: a, tool: "answer"})
	}
}

// text queues plain content: an answer outside the tool, refused by the
// rung's parse.
func (g *gatewayFake) text(texts ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, s := range texts {
		g.replies = append(g.replies, gwReply{text: s})
	}
}

// refused queues a gateway refusal with its decision, the model named on
// the fake's side only.
func (g *gatewayFake) refused(status int, decision, message string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.replies = append(g.replies, gwReply{status: status, decision: decision, message: message})
}

// asked is every call of the chat route so far, oldest first.
func (g *gatewayFake) asked() []call {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]call(nil), g.calls...)
}

// toolCall queues one call of an evidence tool the conversation runs.
func (g *gatewayFake) toolCall(tool string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.replies = append(g.replies, gwReply{args: "{}", tool: tool})
}

// slow makes every queued reply take d to answer.
func (g *gatewayFake) slow(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range g.replies {
		g.replies[i].delay = d
	}
}
