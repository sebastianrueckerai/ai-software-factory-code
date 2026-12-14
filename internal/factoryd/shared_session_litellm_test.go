package factoryd

import (
	"cmp"
	"encoding/json"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// fakeLiteLLM stands in for LiteLLM's key API (/key/list) and the
// gateway's model route, which factoryd calls with the gateway-factoryd
// token, the task and the purpose.
type fakeLiteLLM struct {
	mu       sync.Mutex
	chats    []map[string]any
	auth     []string
	tasks    []string
	purposes []string
	status   int
	statuses []int  // statuses in order of arrival; past the last, status
	decision string // X-Gateway-Decision of a refusal
	// crowded: refuse only a call that shared the gateway with another
	// during its delay
	crowded  bool
	content  string
	contents []string // answers in order of arrival; past the last, content
	// answer, when set, is the content for a call's user message
	answer   func(user string) string
	delay    time.Duration
	delays   []time.Duration // delays in order of arrival; past the last, delay
	inFlight int             // chat calls in the handler now
	peak     int             // the most chat calls in the handler at once
	keys     string          // /key/list body; empty = no keys
	// deployment is the gateway's deployment header on an answer
	deployment string
	// book, when set, runs for each chat call served, with the task the
	// call names: the spend the gateway would book
	book func(taskID string)
	// finishes are the answers' finish reasons in order of arrival; past
	// the last, none
	finishes []string
	// arguments are answers given as the answer tool's arguments in order
	// of arrival, an empty one and past the last as content
	arguments []string
	// ceiling, when set, clamps a call's max_tokens as the gateway does;
	// the answer's output-limit header names the limit the call got
	ceiling int
	// labels are the label door's answers in order of arrival, each a
	// LabelOut's JSON or, with labelStatus, the refusal's body; past the
	// last, a 502
	labels      []string
	labelStatus int
	// labelCalls are the label door's requests and labelPurposes their
	// purposes, in order of arrival
	labelCalls    []gateway.LabelIn
	labelPurposes []string
}

// running is the number of chat calls in the handler now.
func (f *fakeLiteLLM) running() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inFlight
}

func (f *fakeLiteLLM) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(b, &body)
		switch r.URL.Path {
		case "/key/list":
			if f.keys == "" {
				io.WriteString(w, `{"keys":[],"total_pages":1}`)
				return
			}
			io.WriteString(w, f.keys)
		case "/v1/tools/" + policy.Label:
			var in gateway.LabelIn
			json.Unmarshal(b, &in)
			f.mu.Lock()
			f.labelCalls = append(f.labelCalls, in)
			f.labelPurposes = append(f.labelPurposes, r.Header.Get(gateway.HeaderFactoryPurpose))
			n := len(f.labelCalls)
			f.mu.Unlock()
			switch {
			case n > len(f.labels):
				http.Error(w, "jev failed: provider answered 503", http.StatusBadGateway)
			case f.labelStatus != 0:
				w.Header().Set(gateway.HeaderDecision, "refused_budget")
				w.WriteHeader(f.labelStatus)
				io.WriteString(w, f.labels[n-1])
			default:
				io.WriteString(w, f.labels[n-1])
			}
		case "/v1/chat/completions":
			f.mu.Lock()
			f.chats = append(f.chats, body)
			n := len(f.chats)
			f.inFlight++
			f.peak = max(f.peak, f.inFlight)
			shared := f.inFlight > 1
			delay := f.delay
			if n <= len(f.delays) {
				delay = f.delays[n-1]
			}
			f.mu.Unlock()
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				f.mu.Lock()
				f.inFlight--
				f.mu.Unlock()
				return
			}
			f.mu.Lock()
			f.inFlight--
			shared = shared || len(f.chats) > n
			f.auth = append(f.auth, r.Header.Get("Authorization"))
			f.tasks = append(f.tasks, r.Header.Get(gateway.HeaderFactoryTask))
			f.purposes = append(f.purposes, r.Header.Get(gateway.HeaderFactoryPurpose))
			content := f.content
			if n <= len(f.contents) {
				content = f.contents[n-1]
			}
			status := f.status
			if n <= len(f.statuses) {
				status = f.statuses[n-1]
			}
			finish := ""
			if n <= len(f.finishes) {
				finish = f.finishes[n-1]
			}
			args := ""
			if n <= len(f.arguments) {
				args = f.arguments[n-1]
			}
			if f.book != nil {
				f.book(r.Header.Get(gateway.HeaderFactoryTask))
			}
			f.mu.Unlock()
			if f.answer != nil {
				content = f.answer(userMessage(body))
			}
			if status != 0 && (!f.crowded || shared) {
				if f.decision != "" {
					w.Header().Set(gateway.HeaderDecision, f.decision)
				}
				w.WriteHeader(status)
				io.WriteString(w, `{"error":{"message":"task headroom 0.000000 EUR","type":"budget_exceeded"}}`)
				return
			}
			if f.deployment != "" {
				w.Header().Set(gateway.HeaderDeployment, f.deployment)
			}
			if limit, _ := body["max_tokens"].(float64); limit > 0 {
				if f.ceiling > 0 {
					limit = min(limit, float64(f.ceiling))
				}
				w.Header().Set(gateway.HeaderOutputLimit, fmt.Sprint(limit))
			}
			choice := map[string]any{"message": map[string]any{"content": content}}
			if args == "" && forcesTool(body) && json.Valid([]byte(content)) {
				args = content
			}
			if args != "" {
				choice["message"] = map[string]any{"content": "", "tool_calls": []any{map[string]any{"type": "function",
					"function": map[string]any{"name": prompts.AnswerToolName, "arguments": args}}}}
			}
			if finish != "" {
				choice["finish_reason"] = finish
			}
			out, _ := json.Marshal(map[string]any{"choices": []any{choice}})
			w.Write(out)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// answerReply is a completion whose one tool call is the answer tool's,
// with arguments as its arguments.
func answerReply(arguments string) string {
	out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": nil,
		"tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": prompts.AnswerToolName, "arguments": arguments}}}}}}})
	return string(out)
}

// forcesTool says the request forces a tool, whose arguments the fake gives
// for a scripted content that is JSON: any other content stays text, the
// answer a model gives in place of its tool.
func forcesTool(body map[string]any) bool {
	_, ok := body["tool_choice"]
	return ok
}

// testPrompt is step's prompt on facts, as the step's call builds it.
func testPrompt(t testing.TB, step string, facts any) prompts.Prompt {
	t.Helper()
	p, err := prompts.Build(step, facts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func testSupervisorModel(url string) *SupervisorModel {
	return &SupervisorModel{
		GatewayURL: url,
		Token:      "gw-token",
		Budget:     TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000},
	}
}

func firstTurn(t testing.TB, b harness.TaskBrief) string {
	t.Helper()
	b.Step = cmp.Or(b.Step, "coding")
	p, err := objectiveText(b)
	if err != nil {
		t.Fatal(err)
	}
	return p.Facts()
}

const deathUID = "91adbc7d-6406-4a24-ac91-c1979b028d36"

func readEvent(path string) harness.Event { return toolEvent("read", map[string]any{"filePath": path}) }

func toolEvent(tool string, args map[string]any) harness.Event {
	return harness.Event{Kind: harness.EventToolCall, Detail: map[string]any{"tool": tool, "status": "completed", "args": args}}
}

func spendSupervisor(t *testing.T, mutate func(*SupervisorConfig)) *Supervisor {
	t.Helper()
	cfg := SupervisorConfig{NoProgressAfter: 5 * time.Minute, WallClockCap: time.Hour, RepetitionEvents: 100,
		NoWriteAfter: 100 * time.Hour, NoPushSpend: 0.6}
	if mutate != nil {
		mutate(&cfg)
	}
	s, err := NewSupervisor(cfg, time.Unix(0, 0), time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return s
}
