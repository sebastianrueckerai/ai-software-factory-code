package factoryd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// The cost and state block renders once, as the one JSON object both
// supervisor inputs carry it as: the task's settled figures, its model
// calls and tokens, and its status.
func TestCostStateRendersOnce(t *testing.T) {
	got := CostState{BudgetEUR: 4, SpentEUR: 1.2, RemainingEUR: 2.8, Calls: 5,
		PromptTokens: 2000, CachedTokens: 400, OutputTokens: 800, State: "running"}.Line()
	want := `{"budget_eur":4,"spent_eur":1.2,"remaining_eur":2.8,"calls":5,"prompt_tokens":2000,"cached_tokens":400,"output_tokens":800,"state":"running"}`
	if got != want {
		t.Fatalf("Line() =\n%s\nwant\n%s", got, want)
	}
}

func TestDigestCollectsCommandsFilesErrorsAndDiff(t *testing.T) {
	t0 := time.Unix(1000, 0)
	d := newDigestBuilder(t0)
	d.add(cmdEvent("go test ./...", 1, "--- FAIL: TestA (0.01s)\n    a_test.go:9: want 1"), t0.Add(30*time.Second))
	d.add(fileEvent("/workspace/repo/a.go", "h1"), t0.Add(40*time.Second))
	d.add(fileEvent("/workspace/repo/a.go", "h2"), t0.Add(50*time.Second))
	d.add(fileEvent("/workspace/repo/b.go", "h3"), t0.Add(55*time.Second))
	d.add(toolEvent("read", map[string]any{"filePath": "a.go"}), t0.Add(56*time.Second))
	d.add(cmdEvent("go test ./...", 1, "--- FAIL: TestA (0.02s)\n    a_test.go:11: want 1"), t0.Add(90*time.Second))
	d.add(cmdEvent("go vet ./...", 0, ""), t0.Add(95*time.Second))
	d.add(harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff": map[string]any{"files": float64(2), "insertions": float64(7), "deletions": float64(1)}, "patch": "diff --git a/a.go b/a.go\n+x"}}, t0.Add(100*time.Second))
	d.add(harness.Event{Kind: harness.EventCheckpoint}, t0.Add(101*time.Second)) // adapter step, no diff

	g := d.digest()
	if len(g.Commands) != 3 {
		t.Fatalf("commands = %+v", g.Commands)
	}
	c0 := g.Commands[0]
	if c0.At != "30s" || c0.Command != "go test ./..." || c0.Exit == nil || *c0.Exit != 1 || c0.Signature == "" {
		t.Fatalf("first command = %+v", c0)
	}
	if g.Commands[1].Signature != c0.Signature {
		t.Fatal("the same failure got two signatures")
	}
	if g.Commands[2].Signature != "" || *g.Commands[2].Exit != 0 {
		t.Fatalf("a passing command = %+v, want no signature", g.Commands[2])
	}
	if g.Files["/workspace/repo/a.go"] != 2 || g.Files["/workspace/repo/b.go"] != 1 || g.ToolCalls != 1 {
		t.Fatalf("files = %v, tool calls = %d", g.Files, g.ToolCalls)
	}
	if len(g.Errors) != 1 || g.Errors[0].Count != 2 || !strings.Contains(g.Errors[0].Output, "want 1") {
		t.Fatalf("errors = %+v, want one signature seen twice with its output", g.Errors)
	}
	if g.Diff.Files != 2 || g.Diff.Insertions != 7 || g.Diff.Deletions != 1 || !strings.Contains(g.Diff.Patch, "+x") {
		t.Fatalf("diff = %+v", g.Diff)
	}
	want := "3 commands (2 failed), 2 files changed 3 times, 1 other tool calls, diff 2 files +7/-1, last error: `go test ./...` ×2"
	if s := g.Summary(); s != want {
		t.Fatalf("summary = %q\nwant      %q", s, want)
	}
}

func TestDigestKeepsTheLastCommandsAndErrors(t *testing.T) {
	t0 := time.Unix(0, 0)
	d := newDigestBuilder(t0)
	for i := 0; i < digestCommands+10; i++ {
		d.add(cmdEvent("cmd", 1, strings.Repeat("e", i+1)), t0)
	}
	g := d.digest()
	if len(g.Commands) != digestCommands || len(g.Errors) != digestErrors {
		t.Fatalf("commands = %d, errors = %d, want %d and %d", len(g.Commands), len(g.Errors), digestCommands, digestErrors)
	}
	if last := g.Errors[len(g.Errors)-1]; last.Output != strings.Repeat("e", digestCommands+10) {
		t.Fatalf("last error = %q, want the newest", last.Output)
	}
}

// Roadmap 201: files_edited keeps the digestFiles paths edited last, as
// the digest keeps the last commands: of 50 paths f0 to f49 the last 40,
// f10 to f49; f10 edited again is the newest, so g pushes out f11.
func TestDigestKeepsTheFilesEditedLast(t *testing.T) {
	t0 := time.Unix(0, 0)
	d := newDigestBuilder(t0)
	for i := range digestFiles + 10 {
		d.add(fileEvent(fmt.Sprint("f", i), "h"), t0)
	}
	want := map[string]int{}
	for i := 10; i < digestFiles+10; i++ {
		want[fmt.Sprint("f", i)] = 1
	}
	if g := d.digest(); !reflect.DeepEqual(g.Files, want) {
		t.Fatalf("files = %v, want f10 to f49 once each", g.Files)
	}
	d.add(fileEvent("f10", "h2"), t0)
	d.add(fileEvent("g", "h"), t0)
	delete(want, "f11")
	want["f10"], want["g"] = 2, 1
	if g := d.digest(); !reflect.DeepEqual(g.Files, want) {
		t.Fatalf("files = %v, want f11 gone, f10 twice and g", g.Files)
	}
}

// Where a model reads a bash command, CommandLine cuts it like a tool's string argument: its
// first 512 bytes, its size and a hash prefix. A short one stands whole, and two long commands
// alike in their first 512 bytes read as two lines with two signatures.
func TestCommandLineIsCutWhereAModelReadsIt(t *testing.T) {
	a := strings.Repeat("a", 512) + strings.Repeat("b", 488)
	b := strings.Repeat("a", 512) + strings.Repeat("c", 488)
	line := func(cmd string) string {
		sum := sha256.Sum256([]byte(cmd))
		return strings.Repeat("a", 512) + "… (1000 bytes, sha256 " + hex.EncodeToString(sum[:8]) + ")"
	}
	if CommandLine("go test ./...") != "go test ./..." || CommandLine(a) != line(a) || line(a) == line(b) {
		t.Fatalf("CommandLine: short %q, long %q", CommandLine("go test ./..."), CommandLine(a))
	}
	t0 := time.Unix(0, 0)
	d := newDigestBuilder(t0)
	d.add(cmdEvent(a, 1, "FAIL"), t0)
	d.add(cmdEvent(b, 1, "FAIL"), t0)
	g := d.digest()
	if g.Commands[0].Command != line(a) || g.Commands[1].Command != line(b) || g.Commands[0].Signature == g.Commands[1].Signature || len(g.Errors) != 2 {
		t.Fatalf("digest = %+v, want two cut lines with two signatures", g)
	}
	sup, err := NewSupervisor(SupervisorConfig{NoProgressAfter: time.Minute, WallClockCap: time.Hour, RepetitionEvents: 24}, t0, t0)
	if err != nil {
		t.Fatal(err)
	}
	sup.Event(cmdEvent(a, 1, "FAIL"), t0)
	if f := sup.findings; len(f) != 1 || f[0] != "ran `"+line(a)+"` (exit 1)" {
		t.Fatalf("findings = %q", f)
	}
}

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

// Chat sends the prompt's text as the system message, under the purpose
// the step's profile names: the plan namer's is title.
func TestChatTakesAPrompt(t *testing.T) {
	p := testPrompt(t, "plan-namer", "")
	ll := &fakeLiteLLM{content: `{"name":"Count skipped rows"}`}
	if _, _, err := testSupervisorModel(ll.srv(t).URL).Chat(context.Background(), "t1", "small", time.Minute, p, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	system := ll.chats[0]["messages"].([]any)[0].(map[string]any)
	if system["role"] != "system" || system["content"] != p.Text() {
		t.Errorf("the system message = %v, want the prompt's text", system)
	}
	if ll.purposes[0] != policy.PurposeTitle {
		t.Errorf("the purpose = %q, want %q", ll.purposes[0], policy.PurposeTitle)
	}
}

func testSupervisorModel(url string) *SupervisorModel {
	return &SupervisorModel{
		GatewayURL: url,
		Token:      "gw-token",
		Budget:     TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000},
	}
}

// An answer that stops at its answer limit is asked once more at the same limit and low
// thinking depth, and the second answer is chat's, marked low. An answer that ends is asked
// once, with neither field.
func TestChatAsksACutAnswerOnceMoreAtLowThinkingDepth(t *testing.T) {
	ll := &fakeLiteLLM{finishes: []string{"length", "stop"}, contents: []string{`{"`, `{"findings":[]}`}}
	a, err := testSupervisorModel(ll.srv(t).URL).chat(context.Background(), "t1", "big", time.Minute, testPrompt(t, "security-audit", auditFacts{}), map[string]any{})
	if err != nil || a.Content != `{"findings":[]}` || !a.Low || a.Model != "big" || len(ll.chats) != 2 {
		t.Fatalf("chat = %+v, %v after %d calls; want the second answer, low, on big", a, err, len(ll.chats))
	}
	first, second := ll.chats[0], ll.chats[1]
	if first["max_tokens"] != 9000.0 || first["reasoning_effort"] != nil || first["allowed_openai_params"] != nil {
		t.Fatalf("the first call = %v, want 9000 tokens at the model's own depth", first)
	}
	if second["max_tokens"] != 9000.0 || second["reasoning_effort"] != "low" || second["allowed_openai_params"] != nil {
		t.Fatalf("rung 1 = %v, want 9000 tokens and reasoning_effort low, no allowed_openai_params", second)
	}
	ll = &fakeLiteLLM{finishes: []string{"stop"}, content: `{"findings":[]}`}
	a, err = testSupervisorModel(ll.srv(t).URL).chat(context.Background(), "t1", "big", time.Minute, testPrompt(t, "security-audit", auditFacts{}), map[string]any{})
	if err != nil || a.Content != `{"findings":[]}` || a.Low || len(ll.chats) != 1 || ll.chats[0]["max_tokens"] != 9000.0 ||
		ll.chats[0]["reasoning_effort"] != nil || ll.chats[0]["allowed_openai_params"] != nil {
		t.Fatalf("chat = %+v, %v after calls %v; want the one answer at 9000 tokens with neither field", a, err, ll.chats)
	}
}

// A first call its timeout cuts is asked once more on the same model at low
// thinking depth with the input alone, as a cut answer is, and the second
// answer is chat's, marked low.
func TestChatAsksATimedOutAnswerOnceMoreAtLowThinkingDepth(t *testing.T) {
	ll := &fakeLiteLLM{delays: []time.Duration{time.Second}, content: `{"findings":[]}`}
	a, err := testSupervisorModel(ll.srv(t).URL).chat(context.Background(), "t1", "big", 200*time.Millisecond, testPrompt(t, "security-audit", auditFacts{}), map[string]any{})
	if err != nil || a.Content != `{"findings":[]}` || !a.Low || a.Model != "big" || len(ll.chats) != 2 {
		t.Fatalf("chat = %+v, %v after %d calls; want the second answer, low, on big", a, err, len(ll.chats))
	}
	if ll.chats[1]["reasoning_effort"] != "low" || ll.chats[1]["model"] != "big" || len(messages(ll, 1)) != 2 {
		t.Fatalf("rung 1 = %v, want big at reasoning_effort low with the system and user messages alone", ll.chats[1])
	}
}

// A review or a brief on big thinks at low depth from its first call and
// on every big rung after it, cut or not; premium and an audit on big
// think at their own depth until a cut.
func TestChatAsksAReviewOrBriefOnBigAtLowThinkingDepth(t *testing.T) {
	const approve = `{"findings":[],"strict_improvement":false,"summary":"ok","verdict":"approve"}`
	ll := &fakeLiteLLM{content: approve}
	a, err := testSupervisorModel(ll.srv(t).URL).chat(context.Background(), "t1", "big", time.Minute, testPrompt(t, "model-review", reviewFacts{}), map[string]any{})
	if err != nil || a.Content != approve || !a.Low || len(ll.chats) != 1 || ll.chats[0]["reasoning_effort"] != "low" {
		t.Fatalf("chat = %+v, %v after calls %v; want the one answer, asked and marked low", a, err, ll.chats)
	}
	ll = &fakeLiteLLM{content: `{}`}
	_, err = testSupervisorModel(ll.srv(t).URL).chat(context.Background(), "t1", "big", time.Minute, testPrompt(t, "card-editor", cardEditFacts{}), map[string]any{})
	var bad *badAnswerError
	efforts := []any{ll.chats[0]["reasoning_effort"], ll.chats[1]["reasoning_effort"], ll.chats[2]["reasoning_effort"]}
	if !errors.As(err, &bad) || !slices.Equal(asked(ll), []string{"big", "big", "premium"}) || !slices.Equal(efforts, []any{"low", "low", nil}) {
		t.Fatalf("chat = %v on %v at %v; want no answer after big low, big low and premium at its own depth", err, asked(ll), efforts)
	}
}

// An answer cut at its limit on every rung is no answer: on big, big
// again and premium, the error naming the step, the card and the cut.
func TestChatNamesACutAnswerNoRungFixed(t *testing.T) {
	ll := &fakeLiteLLM{finishes: []string{"length", "length", "length"}, content: `{"`}
	got, _, err := testSupervisorModel(ll.srv(t).URL).Chat(context.Background(), "t1", "big", time.Minute, testPrompt(t, "model-review", reviewFacts{}), map[string]any{})
	want := "step model-review on card t1: no answer of its shape after 3 calls, the last on premium: cut at the output limit"
	var bad *badAnswerError
	if !errors.As(err, &bad) || err.Error() != want || got != "" || len(ll.chats) != 3 {
		t.Fatalf("Chat = %q, %v after %d calls; want %q after 3", got, err, len(ll.chats), want)
	}
}

// With no minute left before the caller's deadline a cut answer is not
// asked again, and the ladder's end is the deadline, not an answer of no
// shape: no human repairs a step that ran out of time.
func TestChatEndsAtTheDeadlineWithoutARung(t *testing.T) {
	soon, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ll := &fakeLiteLLM{finishes: []string{"length"}, content: `{"`}
	got, _, err := testSupervisorModel(ll.srv(t).URL).Chat(soon, "t1", "big", time.Minute, testPrompt(t, "model-review", reviewFacts{}), map[string]any{})
	want := "step model-review on card t1: no time for rung 1 after 1 calls, the last refused for: cut at the output limit: context deadline exceeded"
	var bad *badAnswerError
	if errors.As(err, &bad) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != want || got != "" || len(ll.chats) != 1 {
		t.Fatalf("Chat = %q, %v after %d calls; want the deadline %q after 1", got, err, len(ll.chats), want)
	}
	store := &answerRepairs{}
	if fileAnswerRepair(soon, store, Task{ID: "t1", Repository: "o/r"}, err, "the step goes on"); len(store.filed) != 0 {
		t.Fatalf("filed %+v, want no repair card for a deadline", store.filed)
	}
}

// Each rung holds its wave one more call's timeout: the ladder tells the
// activity's watch so before it asks again.
func TestChatTellsTheWatchOfTheCallOnceMore(t *testing.T) {
	var told []time.Duration
	ctx := context.WithValue(context.Background(), oneMoreKey{}, func(d time.Duration) { told = append(told, d) })
	ll := &fakeLiteLLM{finishes: []string{"length", "stop"}, contents: []string{`{"`, `{"verdict":"approve","summary":"ok","findings":[],"strict_improvement":false}`}}
	if _, _, err := testSupervisorModel(ll.srv(t).URL).Chat(ctx, "t1", "big", time.Minute, testPrompt(t, "model-review", reviewFacts{}), map[string]any{}); err != nil || !slices.Equal(told, []time.Duration{time.Minute}) {
		t.Fatalf("Chat: %v, told %v; want one more call of a minute told", err, told)
	}
}

// A failed call asked once more tells the watch of the call once more,
// as a rung does.
func TestChatTellsTheWatchOfAFailedCallOnceMore(t *testing.T) {
	var told []time.Duration
	ctx := context.WithValue(context.Background(), oneMoreKey{}, func(d time.Duration) { told = append(told, d) })
	ll := &fakeLiteLLM{statuses: []int{http.StatusBadGateway}, content: `{"verdict":"approve","summary":"ok","findings":[],"strict_improvement":false}`}
	if _, _, err := testSupervisorModel(ll.srv(t).URL).Chat(ctx, "t1", "big", time.Minute, testPrompt(t, "model-review", reviewFacts{}), map[string]any{}); err != nil || !slices.Equal(told, []time.Duration{time.Minute}) || len(ll.chats) != 2 {
		t.Fatalf("Chat: %v after %d calls, told %v; want one more call of a minute told", err, len(ll.chats), told)
	}
}

// A call its timeout cut says so in plain words and stays a deadline
// exceeded for the callers that read one.
func TestChatNamesItsTimeout(t *testing.T) {
	ll := &fakeLiteLLM{content: `{}`, delay: time.Second}
	_, _, err := testSupervisorModel(ll.srv(t).URL).Chat(context.Background(), "t1", "big", 50*time.Millisecond, testPrompt(t, "model-review", reviewFacts{}), map[string]any{})
	if err == nil || err.Error() != "the model did not answer within 50ms" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Chat = %v, want the timeout named and a deadline exceeded", err)
	}
}

func TestDigestCountsFilesOnlyAShellWroteFromTheCheckpointFiles(t *testing.T) {
	t0 := time.Unix(1000, 0)
	d := newDigestBuilder(t0)
	d.add(cmdEvent("cat > a.go <<EOF", 0, ""), t0.Add(time.Second))
	// the patch is cut short of b.go's header: the names are what count
	d.add(harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff":  map[string]any{"files": float64(2), "insertions": float64(3), "deletions": float64(0)},
		"patch": "diff --git a/a.go b/a.go\n… (diff truncated)", "files": []any{"a.go", "b.go"}}}, t0.Add(2*time.Second))
	want := "1 commands (0 failed), 2 files changed 0 times, 0 other tool calls, diff 2 files +3/-0"
	if got := d.digest().Summary(); got != want {
		t.Fatalf("Summary() = %q, want %q", got, want)
	}
}

// A file the shell wrote and an edit tool then changed is one file: the
// parser names a file in the repository by its path there, as the diff does.
// A root a.go and internal/a.go are two.
func TestDigestCountsAFileOnceWhateverNamesIt(t *testing.T) {
	t0 := time.Unix(1000, 0)
	d := newDigestBuilder(t0)
	d.add(harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff": map[string]any{"files": float64(1), "insertions": float64(1), "deletions": float64(0)}, "files": []any{"internal/a.go"}}}, t0.Add(time.Second))
	d.add(fileEvent("internal/a.go", "h1"), t0.Add(2*time.Second))
	d.add(harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff": map[string]any{"files": float64(1), "insertions": float64(2), "deletions": float64(0)}, "files": []any{"internal/a.go"}}}, t0.Add(3*time.Second))
	want := "0 commands (0 failed), 1 files changed 1 times, 0 other tool calls, diff 1 files +2/-0"
	if got := d.digest().Summary(); got != want {
		t.Fatalf("Summary() = %q, want %q", got, want)
	}
}

func TestDigestKeepsTwoFilesOfOneBasenameApart(t *testing.T) {
	d := newDigestBuilder(time.Unix(1000, 0))
	d.add(fileEvent("a.go", "h1"), time.Unix(1001, 0))
	d.add(harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff": map[string]any{"files": float64(2), "insertions": float64(2), "deletions": float64(0)}, "files": []any{"a.go", "internal/a.go"}}}, time.Unix(1002, 0))
	if got := d.digest().Files; !reflect.DeepEqual(got, map[string]int{"a.go": 1, "internal/a.go": 0}) {
		t.Fatalf("files = %v, want the root a.go and internal/a.go apart", got)
	}
}

// A checkpoint names files in byte order: it keeps the recency order of the
// edits and never drops an edited file's count for a file the shell wrote.
func TestDigestCheckpointKeepsTheRecencyOfEdits(t *testing.T) {
	d := newDigestBuilder(time.Unix(1000, 0))
	var names []any
	for i := range digestFiles {
		path := fmt.Sprintf("f%02d.go", i)
		names = append(names, path)
		d.add(fileEvent(path, "h"), time.Unix(1001+int64(i), 0))
	}
	d.add(fileEvent("f00.go", "h2"), time.Unix(2000, 0)) // f00 is now the newest edit
	d.add(harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff": map[string]any{"files": float64(digestFiles), "insertions": float64(1), "deletions": float64(0)}, "files": names}}, time.Unix(2001, 0))
	if got := d.digest().Files["f00.go"]; got != 2 {
		t.Fatalf("f00.go counted %d times, want its two edits kept", got)
	}
	if d.files[len(d.files)-1] != "f00.go" {
		t.Fatalf("recency order ends %q, want the file edited last still last", d.files[len(d.files)-1])
	}
}

// At the bound the names a checkpoint adds are dropped first: forty edited
// files and a checkpoint of fifty keep every edited file with its count.
func TestDigestBoundDropsCheckpointNamesBeforeEditedFiles(t *testing.T) {
	d := newDigestBuilder(time.Unix(1000, 0))
	for i := range digestFiles {
		d.add(fileEvent(fmt.Sprintf("e%02d.go", i), "h"), time.Unix(1001+int64(i), 0))
	}
	var names []any
	for i := range digestFiles + 10 {
		names = append(names, fmt.Sprintf("n%02d.go", i))
	}
	d.add(harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff": map[string]any{"files": float64(50), "insertions": float64(1), "deletions": float64(0)}, "files": names}}, time.Unix(2000, 0))
	files := d.digest().Files
	for i := range digestFiles {
		if files[fmt.Sprintf("e%02d.go", i)] != 1 {
			t.Fatalf("edited file e%02d.go lost: files = %d, want its edit kept", i, len(files))
		}
	}
	if len(files) != digestFiles {
		t.Fatalf("%d files, want the bound %d", len(files), digestFiles)
	}
}
