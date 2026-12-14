package agentdoc_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// operatorGateway answers one streamed completion with chunks, each a
// data line, and records the request it got.
type operatorGateway struct {
	status  int
	header  map[string]string
	body    string // a non-200 answer's body
	chunks  []string
	headers http.Header
	request map[string]any
}

func (g *operatorGateway) start(t *testing.T) *factoryd.OperatorModel {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.headers = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &g.request); err != nil {
			t.Errorf("request body: %v", err)
		}
		for k, v := range g.header {
			w.Header().Set(k, v)
		}
		if g.status != 0 {
			w.WriteHeader(g.status)
			io.WriteString(w, g.body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range g.chunks {
			fmt.Fprintf(w, "data: %s\n\n", c)
		}
	}))
	t.Cleanup(srv.Close)
	return &factoryd.OperatorModel{GatewayURL: srv.URL, Token: "gw-token"}
}

// One call goes to the gateway on the chat task's account with purpose operator, the alias, the
// tools, max_tokens and the conversation in the OpenAI form. The answer's text streams piece by
// piece, and two tool calls whose deltas interleave come back whole, in index order.
func TestOperatorStreamsTextAndParallelToolCalls(t *testing.T) {
	g := &operatorGateway{chunks: []string{
		`{"choices":[{"delta":{"role":"assistant","content":"Two "}}]}`,
		`{"choices":[{"delta":{"content":"cards."}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"card","arguments":"{\"task_"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"board","arguments":""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"id\":\"t-1\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`,
		`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
		`[DONE]`,
	}}
	m := g.start(t)
	var pieces []string
	answer, err := m.Stream(t.Context(), "t-chat-linkshort-2026-10", "operator", "linkshort/linkshort:anna:2", []factoryd.OperatorMessage{
		{Role: "system", Content: "rules"},
		{Role: "assistant", ToolCalls: []factoryd.OperatorCall{{ID: "call_0", Name: "costs", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "call_0", Content: "EUR 1.20"},
		{Role: "user", Content: "what is open?"},
	}, []factoryd.OperatorTool{{Name: "board", Description: "the board", Parameters: map[string]any{"type": "object"}}},
		func(s string) { pieces = append(pieces, s) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.OperatorMessage{Role: "assistant", Content: "Two cards.", ToolCalls: []factoryd.OperatorCall{
		{ID: "call_a", Name: "board", Arguments: "{}"}, {ID: "call_b", Name: "card", Arguments: `{"task_id":"t-1"}`}}}
	if !reflect.DeepEqual(answer, want) || !reflect.DeepEqual(pieces, []string{"Two ", "cards."}) {
		t.Fatalf("answer = %+v, pieces %q", answer, pieces)
	}
	if g.headers.Get("Authorization") != "Bearer gw-token" || g.headers.Get(gateway.HeaderFactoryTask) != "t-chat-linkshort-2026-10" ||
		g.headers.Get(gateway.HeaderFactoryPurpose) != policy.PurposeOperator || g.headers.Get(gateway.HeaderFactoryThread) != "linkshort/linkshort:anna:2" {
		t.Fatalf("headers = %v", g.headers)
	}
	b, _ := json.Marshal(g.request)
	wantBody := `{"max_tokens":16384,"messages":[{"content":"rules","role":"system"},` +
		`{"content":"","role":"assistant","tool_calls":[{"function":{"arguments":"{}","name":"costs"},"id":"call_0","type":"function"}]},` +
		`{"content":"EUR 1.20","role":"tool","tool_call_id":"call_0"},{"content":"what is open?","role":"user"}],` +
		`"model":"operator","stream":true,"tools":[{"function":{"description":"the board","name":"board","parameters":{"type":"object"}},"type":"function"}]}`
	if string(b) != wantBody {
		t.Fatalf("request = %s\nwant      %s", b, wantBody)
	}
}

// Two tool calls as LiteLLM streams them: the first delta of each carries its id and name, the
// rest carry argument fragments with no id, and the usage chunk comes after the finish.
func TestOperatorReadsLiteLLMsToolCallChunks(t *testing.T) {
	g := &operatorGateway{chunks: append(strings.Split(`{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","role":"assistant","tool_calls":[{"id":"call_54f7167caa6f46a1b64f0989","function":{"arguments":"","name":"set_accent"},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"id":"","function":{"arguments":""},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"{\"accent\": \"teal"},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"\""},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":", \"task_id\": "},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"\"t-da71"},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"898f"},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"5152"},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"\""},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"}"},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":""},"type":"function","index":0}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"id":"call_eaf618fe29974f1eb33434ab","function":{"arguments":"","name":"set_summary"},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"{\"summary\": "},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"\"smoke test"},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"\""},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":", \"task_id\": "},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"\"t-da71"},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"898f"},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"5152"},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"\""},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":"}"},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"","tool_calls":[{"function":{"arguments":""},"type":"function","index":1}]}}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","object":"chat.completion.chunk","created":1791694136,"model":"operator","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}
{"id":"chatcmpl-f9588acc-4553-9dba-85f5-fe7f9be95564","created":1791694136,"model":"operator","object":"chat.completion.chunk","choices":[{"index":0,"delta":{}}],"usage":{"completion_tokens":103,"prompt_tokens":4799,"total_tokens":4902,"prompt_tokens_details":{"cached_tokens":4608,"text_tokens":4799},"cost":0.0021520000000000003}}`, "\n"), "[DONE]")}
	var pieces []string
	answer, err := g.start(t).Stream(t.Context(), "t-chat", "operator", "", []factoryd.OperatorMessage{{Role: "user", Content: "teal and smoke test"}}, nil,
		func(s string) { pieces = append(pieces, s) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.OperatorMessage{Role: "assistant", ToolCalls: []factoryd.OperatorCall{
		{ID: "call_54f7167caa6f46a1b64f0989", Name: "set_accent", Arguments: `{"accent": "teal", "task_id": "t-da71898f5152"}`},
		{ID: "call_eaf618fe29974f1eb33434ab", Name: "set_summary", Arguments: `{"summary": "smoke test", "task_id": "t-da71898f5152"}`}},
		CostEUR: 0.0021520000000000003} // the usage.cost of the recorded final chunk
	if !reflect.DeepEqual(answer, want) || pieces != nil {
		t.Fatalf("answer = %+v, pieces %q", answer, pieces)
	}
}

// An answer the model's output limit cut (finish_reason length) comes back
// marked cut, here one that spent its tokens on reasoning and wrote no text
// and no tool call; an answer that finished on its own is not.
func TestOperatorMarksACutAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		finish string
		want   factoryd.OperatorMessage
	}{
		"cut":      {"length", factoryd.OperatorMessage{Role: "assistant", Cut: true}},
		"finished": {"stop", factoryd.OperatorMessage{Role: "assistant"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := &operatorGateway{chunks: []string{
				`{"choices":[{"index":0,"delta":{"content":"","reasoning_content":"Let me think about the board."}}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"` + tc.finish + `"}]}`,
				`[DONE]`,
			}}
			answer, err := g.start(t).Stream(t.Context(), "t-chat", "operator", "", []factoryd.OperatorMessage{{Role: "user", Content: "what is open?"}}, nil, func(string) {}, nil)
			if err != nil || !reflect.DeepEqual(answer, tc.want) {
				t.Fatalf("answer = %+v, %v; want %+v", answer, err, tc.want)
			}
		})
	}
}

// A refusal comes back as the gateway's decision, any other status, a
// failed stream or one cut before [DONE] as an error naming it.
func TestOperatorStreamFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		g    operatorGateway
		want string
	}{
		"refused": {operatorGateway{status: http.StatusPaymentRequired, header: map[string]string{gateway.HeaderDecision: "refused_task_budget"},
			body: `{"error":{"message":"the task's budget is spent"}}`}, "gateway refused_task_budget: the task's budget is spent"},
		"bad gateway": {operatorGateway{status: http.StatusBadGateway, body: "upstream down"}, "status 502: upstream down"},
		"failed":      {operatorGateway{chunks: []string{`{"error":{"message":"overloaded"}}`}}, "the stream failed: overloaded"},
		"cut":         {operatorGateway{chunks: []string{`{"choices":[{"delta":{"content":"Hal"}}]}`}}, "the stream ended before [DONE]"},
	} {
		t.Run(name, func(t *testing.T) {
			m := tc.g.start(t)
			_, err := m.Stream(t.Context(), "t-chat-x-2026-10", "operator", "", nil, nil, func(string) {}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			var refusal *policy.Refusal
			if errors.As(err, &refusal) != (name == "refused") {
				t.Fatalf("refusal in %v: %v", err, refusal)
			}
		})
	}
}

// One look goes to the gateway on the chat task's account with purpose vision. It sends one
// user message of the ask and the image as a data URL, no tools, and the answer's text is the
// look. A refusal comes back as the gateway's decision, as a stream's.
func TestOperatorVisionLook(t *testing.T) {
	image := []byte("the png bytes")
	g := &operatorGateway{chunks: []string{`{"choices":[{"delta":{"content":"A red deploy button."}}]}`, `[DONE]`}}
	m := g.start(t)
	look, err := m.Vision(t.Context(), "t-chat-linkshort-2026-10", "vision", "linkshort/linkshort:anna:2", "what stands out?", image, "image/png")
	if err != nil || look != "A red deploy button." {
		t.Fatalf("look = %q, err = %v", look, err)
	}
	if g.headers.Get("Authorization") != "Bearer gw-token" || g.headers.Get(gateway.HeaderFactoryTask) != "t-chat-linkshort-2026-10" ||
		g.headers.Get(gateway.HeaderFactoryPurpose) != policy.PurposeVision || g.headers.Get(gateway.HeaderFactoryThread) != "linkshort/linkshort:anna:2" {
		t.Fatalf("headers = %v", g.headers)
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(image)
	want := `{"max_tokens":16384,"messages":[{"content":[{"text":"what stands out?","type":"text"},` +
		`{"image_url":{"url":"` + url + `"},"type":"image_url"}],"role":"user"}],"model":"vision","stream":true}`
	b, _ := json.Marshal(g.request)
	if string(b) != want {
		t.Fatalf("request = %s\nwant       %s", b, want)
	}
}

// An empty ask still asks the model something; a refused look is a
// *policy.Refusal.
func TestOperatorVisionRefusalAndDefaultAsk(t *testing.T) {
	g := &operatorGateway{chunks: []string{`{"choices":[{"delta":{"content":"A chart."}}]}`, `[DONE]`}}
	m := g.start(t)
	if _, err := m.Vision(t.Context(), "t-chat", "vision", "", "", []byte("png"), "image/png"); err != nil {
		t.Fatal(err)
	}
	if p := g.request["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any); p["text"] != "Describe this image." {
		t.Fatalf("the default ask = %v", p)
	}
	g2 := &operatorGateway{status: http.StatusPaymentRequired, header: map[string]string{gateway.HeaderDecision: "refused_task_budget"},
		body: `{"error":{"message":"the task's budget is spent"}}`}
	_, err := g2.start(t).Vision(t.Context(), "t-chat", "vision", "", "", []byte("png"), "image/png")
	var refusal *policy.Refusal
	if !errors.As(err, &refusal) || refusal.Decision != "refused_task_budget" {
		t.Fatalf("err = %v, refusal %v", err, refusal)
	}
}

// One naming call goes to the gateway on the chat task's account with purpose title, the cheap
// alias, no tools, and the naming prompt beside the thread's first message. The answer's text
// is the title as it came, and the console cleans it.
func TestOperatorTitles(t *testing.T) {
	g := &operatorGateway{chunks: []string{
		`{"choices":[{"delta":{"content":"The "}}]}`,
		`{"choices":[{"delta":{"content":"cache plans."}}]}`,
		`[DONE]`,
	}}
	m := g.start(t)
	title, err := m.Title(t.Context(), "t-chat-sf-code-2026-10", "sf/code:sebastian:1", "Can you find the cache bug?")
	if err != nil || title != "The cache plans." {
		t.Fatalf("title = %q, err = %v", title, err)
	}
	if g.headers.Get("Authorization") != "Bearer gw-token" || g.headers.Get(gateway.HeaderFactoryTask) != "t-chat-sf-code-2026-10" ||
		g.headers.Get(gateway.HeaderFactoryPurpose) != policy.PurposeTitle || g.headers.Get(gateway.HeaderFactoryThread) != "sf/code:sebastian:1" {
		t.Fatalf("headers = %v", g.headers)
	}
	b, _ := json.Marshal(g.request)
	system, _ := json.Marshal("You name a chat thread from its first message. The human picks threads by this name.\n\n" +
		"Answer with the title alone: a few words, a name, not a sentence, in the message's language.")
	want := `{"max_tokens":200,"messages":[{"content":` + string(system) + `,"role":"system"},` +
		`{"content":"Can you find the cache bug?","role":"user"}],"model":"small","stream":true}`
	if string(b) != want {
		t.Fatalf("request = %s\nwant      %s", b, want)
	}
}

// A digest is one summary call of one big read: purpose digest on the
// chat task's account, the cheap alias, the ask and the content as one
// user message, the answer bounded like a compaction's.
func TestOperatorDigests(t *testing.T) {
	g := &operatorGateway{chunks: []string{
		`{"choices":[{"delta":{"content":"It ships "}}]}`,
		`{"choices":[{"delta":{"content":"1.2.3."}}]}`,
		`[DONE]`,
	}}
	m := g.start(t)
	answer, err := m.Digest(t.Context(), "t-chat-sf-code-2026-10", "sf/code:sebastian:1", "what ships?", "the run\n- shipped 1.2.3\n")
	if err != nil || answer != "It ships 1.2.3." {
		t.Fatalf("digest = %q, err = %v", answer, err)
	}
	if g.headers.Get("Authorization") != "Bearer gw-token" || g.headers.Get(gateway.HeaderFactoryTask) != "t-chat-sf-code-2026-10" ||
		g.headers.Get(gateway.HeaderFactoryPurpose) != policy.PurposeDigest || g.headers.Get(gateway.HeaderFactoryThread) != "sf/code:sebastian:1" {
		t.Fatalf("headers = %v", g.headers)
	}
	b, _ := json.Marshal(g.request)
	want := `{"max_tokens":8192,"messages":[{"content":"what ships?\n\nthe run\n- shipped 1.2.3\n","role":"user"}],"model":"small","stream":true}`
	if string(b) != want {
		t.Fatalf("request = %s\nwant      %s", b, want)
	}
}

// A digest whose whole answer went to thinking, cut at its limit with no
// text, is factoryd.ErrAnsweredNothing, not an empty summary.
func TestOperatorDigestOfNothingIsAnError(t *testing.T) {
	g := &operatorGateway{chunks: []string{
		`{"choices":[{"delta":{"reasoning_content":"Count the lines."}}]}`,
		`{"choices":[{"delta":{"content":" \n"},"finish_reason":"length"}]}`,
		`[DONE]`,
	}}
	m := g.start(t)
	if _, err := m.Digest(t.Context(), "t-chat-sf-code-2026-10", "", "the lines?", "package x\n"); !errors.Is(err, factoryd.ErrAnsweredNothing) {
		t.Fatalf("err = %v, want factoryd.ErrAnsweredNothing", err)
	}
}

// The window ask reads the gateway's window route on the chat task's account with the operator
// purpose, and the answer is the alias's served window. A refusal comes back as the error, so
// the turn decides how it compacts without one.
func TestOperatorWindow(t *testing.T) {
	var gotPath, gotTask, gotPurpose string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotTask, gotPurpose = r.URL.Path, r.Header.Get(gateway.HeaderFactoryTask), r.Header.Get(gateway.HeaderFactoryPurpose)
		if r.URL.Path == "/v1/window/premium" {
			io.WriteString(w, `{"window":128000}`)
			return
		}
		http.Error(w, `LiteLLM has no model "nope"`, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	m := &factoryd.OperatorModel{GatewayURL: srv.URL, Token: "gw-token"}
	w, err := m.Window(t.Context(), "t-chat-x-2026-10", "premium")
	if err != nil || w != 128000 {
		t.Fatalf("window = %d, err = %v", err, w)
	}
	if gotPath != "/v1/window/premium" || gotTask != "t-chat-x-2026-10" || gotPurpose != policy.PurposeOperator {
		t.Fatalf("asked %s for %s as %s", gotPath, gotTask, gotPurpose)
	}
	if _, err := m.Window(t.Context(), "t-chat-x-2026-10", "nope"); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Fatalf("err = %v, want the gateway's no-model refusal", err)
	}
}

// One research call goes to the gateway on the chat task's account with
// purpose research, the mid tier, the loop's messages and its read tools,
// the answer bounded like the report's cut.
func TestOperatorResearch(t *testing.T) {
	g := &operatorGateway{chunks: []string{
		`{"choices":[{"delta":{"content":"It ships "}}]}`,
		`{"choices":[{"delta":{"content":"1.2.3."}}]}`,
		`[DONE]`,
	}}
	m := g.start(t)
	answer, err := m.Research(t.Context(), "t-chat-sf-code-2026-10", "sf/code:sebastian:1",
		[]factoryd.OperatorMessage{{Role: "system", Content: "the brief"}, {Role: "user", Content: "what ships?"}},
		[]factoryd.OperatorTool{{Name: "grep", Description: "Search the files.", Parameters: map[string]any{"type": "object"}}})
	if err != nil || answer.Content != "It ships 1.2.3." {
		t.Fatalf("research = %+v, err = %v", answer, err)
	}
	if g.headers.Get("Authorization") != "Bearer gw-token" || g.headers.Get(gateway.HeaderFactoryTask) != "t-chat-sf-code-2026-10" ||
		g.headers.Get(gateway.HeaderFactoryPurpose) != policy.PurposeResearch || g.headers.Get(gateway.HeaderFactoryThread) != "sf/code:sebastian:1" {
		t.Fatalf("headers = %v", g.headers)
	}
	b, _ := json.Marshal(g.request)
	want := `{"max_tokens":2048,"messages":[{"content":"the brief","role":"system"},{"content":"what ships?","role":"user"}],` +
		`"model":"big","stream":true,` +
		`"tools":[{"function":{"description":"Search the files.","name":"grep","parameters":{"type":"object"}},"type":"function"}]}`
	if string(b) != want {
		t.Fatalf("request = %s\nwant      %s", b, want)
	}
}

// A stream whose context ended hands no further text on, whatever the
// connection still holds: the words that follow a stop never show.
func TestOperatorStreamHandsNoTextOnAfterItsContextEnds(t *testing.T) {
	g := &operatorGateway{chunks: []string{
		`{"choices":[{"delta":{"content":"Partial "}}]}`,
		`{"choices":[{"delta":{"content":"tail"}}]}`,
		`[DONE]`,
	}}
	m := g.start(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var got []string
	answer, err := m.Stream(ctx, "t-chat-x-2026-10", "premium", "", nil, nil, func(s string) {
		got = append(got, s)
		cancel()
	}, nil)
	if !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"Partial "}) || answer.Content != "Partial " {
		t.Fatalf("text %q, answer %q, err %v; want only the first piece and the cancel", got, answer.Content, err)
	}
}

// A sink adds only a known cost, as the gateway books it: a negative cost, a
// missing one and a stream with no usage chunk add 0, a known one adds as it
// is. Three calls of 0.2, -1 and none are 0.2 together.
func TestCostSinkAddsOnlyAKnownCost(t *testing.T) {
	bodies := []string{
		`{"choices":[{"delta":{"content":"a"}}]}` + "\n\n" + `data: {"choices":[],"usage":{"cost":0.2}}`,
		`{"choices":[{"delta":{"content":"b"}}]}` + "\n\n" + `data: {"choices":[],"usage":{"cost":-1}}`,
		`{"choices":[{"delta":{"content":"c"}}]}`,
	}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", bodies[n])
		n++
	}))
	defer srv.Close()
	m := &factoryd.OperatorModel{GatewayURL: srv.URL, Token: "t"}
	ctx, sink := factoryd.WithCostSink(context.Background())
	for range bodies {
		if _, err := m.Stream(ctx, "t", "big", "th", nil, nil, func(string) {}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := sink.Total(); got != 0.2 {
		t.Fatalf("sink total %v, want 0.2", got)
	}
}

// A system message comes from SystemMessage alone, so its text is a
// prompts.Prompt: no code of the module writes the literal Role "system".
func TestNoLiteralSystemMessage(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != filepath.Join("..", ".."):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "SystemMessage" {
				continue
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				kv, ok := n.(*ast.KeyValueExpr)
				if !ok {
					return true
				}
				key, ok := kv.Key.(*ast.Ident)
				value, isLit := kv.Value.(*ast.BasicLit)
				if ok && isLit && key.Name == "Role" && value.Value == `"system"` {
					t.Errorf("%s writes an factoryd.OperatorMessage with Role \"system\": build it with factoryd.SystemMessage from a prompts.Prompt", fset.Position(kv.Pos()))
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
