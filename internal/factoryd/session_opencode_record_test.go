package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// recordSteps is the step cap of the recorded run: the third model turn is
// the last with tools.
const recordSteps = 3

// maxStepsMarker opens the message opencode v1.18.32 appends at the step cap
// (packages/core/src/session/runner/max-steps.ts:1).
const maxStepsMarker = "CRITICAL - MAXIMUM STEPS REACHED"

// deniedMarker is v1.18.32's PermissionDeniedError text the model sees
// (packages/core/src/v1/permission.ts:26).
const deniedMarker = "The user has specified a rule which prevents you from using this specific tool call"

// fakeModelTurn is the scripted model's answer to the loop's request with n
// tool results so far: a denied call, a call, a call past the cap, text.
func fakeModelTurn(n int) (tool, command, text string) {
	switch n {
	case 0:
		return "bash", "git push origin HEAD", ""
	case 1:
		return "bash", "echo two > two.txt", ""
	case 2:
		return "bash", "echo past-the-cap", ""
	}
	return "", "", "Maximum steps reached. Wrote two.txt; the push was denied. Nothing remains."
}

type recordedRequest struct {
	tools        []string
	toolResults  int
	maxSteps     bool
	lastToolText string
}

// fakeOpenAI is an OpenAI-compatible chat completions server that plays
// fakeModelTurn to opencode's agent loop (the requests that offer tools) and
// answers every other request (the title) with plain text.
type fakeOpenAI struct {
	mu   sync.Mutex
	loop []recordedRequest
}

func (f *fakeOpenAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Stream   bool `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	text := "Recorded fixture"
	var tool, command string
	if len(req.Tools) > 0 {
		rec := recordedRequest{}
		for _, t := range req.Tools {
			rec.tools = append(rec.tools, t.Function.Name)
		}
		for _, m := range req.Messages {
			if strings.Contains(string(m.Content), maxStepsMarker) {
				rec.maxSteps = true
			}
			if m.Role == "tool" {
				rec.toolResults++
				rec.lastToolText = string(m.Content)
			}
		}
		f.mu.Lock()
		f.loop = append(f.loop, rec)
		f.mu.Unlock()
		tool, command, text = fakeModelTurn(rec.toolResults)
	}
	f.mu.Lock()
	n := len(f.loop)
	f.mu.Unlock()
	writeCompletion(w, req.Stream, n, tool, command, text)
}

// writeCompletion answers a chat completion with a bash tool call (tool
// set) or text, streamed when stream; n numbers the call id.
func writeCompletion(w http.ResponseWriter, stream bool, n int, tool, command, text string) {
	var args any
	if tool != "" {
		args = map[string]string{"command": command, "description": "fixture step"}
	}
	fakemodel.Answer(w, stream, n, tool, args, text)
}

// TestRecordOpencodeFixture records testdata/opencode-run-stepcap-deny.jsonl from the pinned
// opencode binary against fakeOpenAI, with a step cap of 3 and a recording-only deny rule.
func TestRecordOpencodeFixture(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	fake := &fakeOpenAI{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfgJSON, err := buildOpencodeConfig("coding", policy.StepChange{}, srv.URL, "factory", "factory-main", 10000, recordSteps, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	json.Unmarshal(cfgJSON, &cfg)
	cfg["permission"].(map[string]any)["bash"] = map[string]any{"*": "allow", "git push*": "deny"}
	cfgJSON, _ = json.Marshal(cfg)

	home, work := t.TempDir(), t.TempDir()
	cmd := exec.Command(bin, "run", "--format", "json", "--auto", "--model", "factory/factory-main", "Write two.txt and push it.")
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "PWD="+work, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local/share"), "XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local/state"), "OPENCODE_CONFIG_CONTENT="+string(cfgJSON))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("opencode: %v\nstderr: %s", err, stderr.String())
	}
	if err := os.WriteFile(filepath.Join("testdata", "opencode-run-stepcap-deny.jsonl"), stdout.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.loop) != 4 {
		t.Fatalf("agent loop made %d model calls, want 4 (denied, call, call past the cap, text)", len(fake.loop))
	}
	// No question check here: run denies question for its own session
	// (run.ts:430-448), so the config's rule shows only in the golden file.
	for i, req := range fake.loop {
		if want := i+1 >= recordSteps; req.maxSteps != want {
			t.Errorf("call %d: step-cap message present = %v, want %v", i+1, req.maxSteps, want)
		}
	}
	if !strings.Contains(fake.loop[1].lastToolText, deniedMarker) {
		t.Errorf("the call after the denial shows the model %q, want the denial", fake.loop[1].lastToolText)
	}
	if _, err := os.Stat(filepath.Join(work, "two.txt")); err != nil {
		t.Errorf("the loop did not continue past the denial: %v", err)
	}
	// the capture the golden holds: no skill of the harness is offered
	if slices.Contains(fake.loop[0].tools, "customize-opencode") {
		t.Errorf("the coding capture offers customize-opencode: %v", fake.loop[0].tools)
	}
	t.Logf("tools offered: %v", fake.loop[0].tools)
}

// serveNudge is the message the serve recording sends into the running
// session while the model answers its first call.
const serveNudge = "Recorded nudge: change approach, then continue."

// fakeServeModel plays three loop calls to `opencode serve`: a command,
// a command the recording's config makes opencode ask for, and text. On
// the first it sends serveNudge through the adapter's Message.
type fakeServeModel struct {
	oc       *Opencode
	mu       sync.Mutex
	loop     [][]string // per loop call: each message as role: content
	nudgeErr error
}

func (f *fakeServeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Stream   bool `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Tools) == 0 {
		writeCompletion(w, req.Stream, 0, "", "", "Recorded serve fixture")
		return
	}
	var msgs []string
	for _, m := range req.Messages {
		msgs = append(msgs, m.Role+": "+string(m.Content))
	}
	f.mu.Lock()
	f.loop = append(f.loop, msgs)
	n := len(f.loop)
	f.mu.Unlock()
	switch n {
	case 1:
		p, err := prompts.Build("supervisor-guidance", serveNudge)
		if err == nil {
			err = f.oc.Message(r.Context(), p)
		}
		f.mu.Lock()
		f.nudgeErr = err
		f.mu.Unlock()
		writeCompletion(w, req.Stream, n, "bash", "echo one > one.txt", "")
	case 2:
		writeCompletion(w, req.Stream, n, "bash", "echo two > two.txt", "")
	default:
		writeCompletion(w, req.Stream, n, "", "", "Wrote one.txt and two.txt after the nudge.")
	}
}

// TestRecordOpencodeServeFixture records testdata/opencode-serve.sse from the pinned `opencode serve`.
// A nudge sent mid-turn reaches the next model call, and a permission ask is answered without a human.
func TestRecordOpencodeServeFixture(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	home, work := t.TempDir(), t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_DATA_HOME": filepath.Join(home, ".local/share"),
		"XDG_CACHE_HOME": filepath.Join(home, ".cache"), "XDG_STATE_HOME": filepath.Join(home, ".local/state")} {
		t.Setenv(k, v)
	}
	var tap bytes.Buffer
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("jwt"), 0o600)
	oc := &Opencode{Binary: bin, WorkDir: work, TokenFile: tokenFile, Model: "factory/factory-main",
		Budget: TokenBudget{AnswerTokens: 8000, HeadroomTokens: 2000}, Steps: 20, eventTap: &tap}
	fake := &fakeServeModel{oc: oc}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	oc.GatewayURL = srv.URL
	// the project config merges under the worker's, which sets no bash rule
	if err := os.WriteFile(filepath.Join(work, "opencode.json"), []byte(`{"permission":{"bash":{"*":"allow","echo two*":"ask"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var events []harness.Event
	res := oc.Run(context.Background(), sessionPrompt(t, "Write one.txt and two.txt."), func(ev harness.Event) { events = append(events, ev) })
	if !res.Success {
		t.Fatalf("Run = %+v", res)
	}
	if err := os.WriteFile(filepath.Join("testdata", "opencode-serve.sse"), tapAtIdle(tap.Bytes()), 0o644); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.nudgeErr != nil {
		t.Fatalf("Message during the first call: %v", fake.nudgeErr)
	}
	if len(fake.loop) != 3 {
		t.Fatalf("agent loop made %d model calls, want 3", len(fake.loop))
	}
	second := fake.loop[1]
	last := second[len(second)-1]
	if !strings.HasPrefix(last, "user: ") || !strings.Contains(last, serveNudge) {
		t.Fatalf("the second call ends with %q, want the nudge as a user message; all: %q", last, second)
	}
	if !strings.HasPrefix(second[len(second)-2], "tool: ") {
		t.Errorf("the nudge follows %q, want the first call's tool result", second[len(second)-2])
	}
	for _, name := range []string{"one.txt", "two.txt"} {
		if _, err := os.Stat(filepath.Join(work, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !bytes.Contains(tap.Bytes(), []byte(`"type":"permission.asked"`)) {
		t.Error("the recording holds no permission ask")
	}
	if oc.Message(context.Background(), pushedNote(t, "late")) != harness.ErrNotRunning {
		t.Error("Message after the session accepted")
	}
	t.Logf("%d events, summary %q", len(events), res.Summary)
}

// fakeCheckModel plays the check tool to `opencode serve`: the first loop
// call with the tool offered calls it, every other call ends the session.
// It records each loop call's tool names and its last message.
type fakeCheckModel struct {
	mu    sync.Mutex
	tools [][]string
	last  []string
}

func (f *fakeCheckModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Stream   bool `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.Error(w, "no chat completion", http.StatusBadRequest)
		return
	}
	if len(req.Tools) == 0 {
		writeCompletion(w, req.Stream, 0, "", "", "Recorded check fixture")
		return
	}
	var names []string
	for _, t := range req.Tools {
		names = append(names, t.Function.Name)
	}
	last := req.Messages[len(req.Messages)-1]
	f.mu.Lock()
	f.tools, f.last = append(f.tools, names), append(f.last, last.Role+": "+string(last.Content))
	n := len(f.tools)
	f.mu.Unlock()
	if n == 1 && slices.Contains(names, "check") {
		writeCompletion(w, req.Stream, n, "check", "", "")
		return
	}
	writeCompletion(w, req.Stream, n, "", "", "Checked.")
}

// TestRecordCheckTool runs the pinned `opencode serve` on the sandbox's baked plugins. A coding
// session is offered the check tool and its call runs the clone's check file. The prover's config denies the tool.
func TestRecordCheckTool(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_DATA_HOME": filepath.Join(home, ".local/share"),
		"XDG_CACHE_HOME": filepath.Join(home, ".cache"), "XDG_STATE_HOME": filepath.Join(home, ".local/state")} {
		t.Setenv(k, v)
	}
	if err := os.CopyFS(filepath.Join(home, ".config", "opencode"), os.DirFS(repoBake(t))); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("jwt"), 0o600)
	prover, err := objectiveText(harness.TaskBrief{Step: "prover", ReportMode: true, Objective: "Prove the criteria."})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		prompt prompts.Prompt
		check  bool
	}{{sessionPrompt(t, "Fix the sum."), true}, {prover, false}} {
		work := t.TempDir()
		if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		if err := os.WriteFile(filepath.Join(work, "check"), []byte("echo \"mode: $1\"\necho green\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		fake := &fakeCheckModel{}
		srv := httptest.NewServer(fake)
		oc := &Opencode{Binary: bin, WorkDir: work, GatewayURL: srv.URL, TokenFile: tokenFile, Model: "factory/factory-main",
			Budget: TokenBudget{AnswerTokens: 8000, HeadroomTokens: 2000}, Steps: 20, MapCheck: "go test ./..."}
		var events []harness.Event
		res := oc.Run(context.Background(), c.prompt, func(ev harness.Event) { events = append(events, ev) })
		srv.Close()
		if !res.Success {
			t.Fatalf("%s: Run = %+v", c.prompt.Step(), res)
		}
		fake.mu.Lock()
		offered := len(fake.tools) > 0 && slices.Contains(fake.tools[0], "check")
		tools, last := fake.tools, fake.last
		fake.mu.Unlock()
		if offered != c.check {
			t.Fatalf("%s: tools %q, check offered %v, want %v", c.prompt.Step(), tools, offered, c.check)
		}
		if !c.check {
			continue
		}
		if len(last) != 2 || !strings.HasPrefix(last[1], "tool: ") || !strings.Contains(last[1], `mode: changed\ngreen\npassed: end the session with your last message`) {
			t.Fatalf("the model read %q after the call, want the check's pass", last)
		}
		i := slices.IndexFunc(events, func(ev harness.Event) bool { return ev.Kind == harness.EventCommand })
		if i < 0 || events[i].Detail["command"] != "bash check changed" || events[i].Detail["tool"] != "check" || events[i].Detail["exit"] != 0 {
			t.Fatalf("events = %+v, want the check's run as bash check changed, exit 0", events)
		}
		t.Logf("%s: tools %v; the check's event %v", c.prompt.Step(), tools[0], events[i].Detail)
	}
}

// tapAtIdle is the recording cut at its last session.idle: events the
// harness emits after the session went idle leave the replay-based
// captures waiting for an end that never comes, so the recorded stream
// ends where the session did.
func tapAtIdle(tap []byte) []byte {
	at := bytes.LastIndex(tap, []byte("\"type\":\"session.idle\""))
	if at < 0 {
		return tap
	}
	if end := bytes.IndexByte(tap[at:], '\n'); end >= 0 {
		return tap[:at+end+1]
	}
	return tap[:at]
}

// reasoningChunks are the reasoning_content deltas fakeReasoningModel
// streams before each loop call's answer, as z.ai's GLM sends its thinking.
var reasoningChunks = [][]string{{"Read the task first.\n", "Then write one.txt."}, {"one.txt is written."}}

// fakeReasoningModel streams reasoning before its answer: a command on the
// first loop call, text on the second.
type fakeReasoningModel struct {
	mu sync.Mutex
	n  int
}

func (f *fakeReasoningModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Stream bool              `json:"stream"`
		Tools  []json.RawMessage `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Tools) == 0 || !req.Stream {
		writeCompletion(w, req.Stream, 0, "", "", "Recorded reasoning fixture")
		return
	}
	f.mu.Lock()
	n := min(f.n, 1)
	f.n++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	for _, c := range reasoningChunks[n] {
		b, _ := json.Marshal(map[string]any{"id": "cmpl", "object": "chat.completion.chunk", "created": 1, "model": "factory-main",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "reasoning_content": c}, "finish_reason": nil}}})
		w.Write([]byte("data: " + string(b) + "\n\n"))
	}
	if n == 0 {
		writeCompletion(w, true, 1, "bash", "echo one > one.txt", "")
		return
	}
	writeCompletion(w, true, 2, "", "", "Wrote one.txt.")
}

// TestRecordOpencodeReasoningFixture records testdata/opencode-serve-reasoning.sse
// from the pinned `opencode serve`: the bus carries each model call's
// reasoning_content as a reasoning part.
func TestRecordOpencodeReasoningFixture(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	home, work := t.TempDir(), t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_DATA_HOME": filepath.Join(home, ".local/share"),
		"XDG_CACHE_HOME": filepath.Join(home, ".cache"), "XDG_STATE_HOME": filepath.Join(home, ".local/state")} {
		t.Setenv(k, v)
	}
	var tap bytes.Buffer
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("jwt"), 0o600)
	srv := httptest.NewServer(&fakeReasoningModel{})
	defer srv.Close()
	oc := &Opencode{Binary: bin, WorkDir: work, GatewayURL: srv.URL, TokenFile: tokenFile, Model: "factory/factory-main",
		Budget: TokenBudget{AnswerTokens: 8000, HeadroomTokens: 2000}, Steps: 20, eventTap: &tap}
	var events []harness.Event
	res := oc.Run(context.Background(), sessionPrompt(t, "Write one.txt."), func(ev harness.Event) { events = append(events, ev) })
	if !res.Success {
		t.Fatalf("Run = %+v", res)
	}
	if err := os.WriteFile(filepath.Join("testdata", "opencode-serve-reasoning.sse"), tapAtIdle(tap.Bytes()), 0o644); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(tap.Bytes(), []byte(`"type":"reasoning"`)) {
		t.Error("the recording holds no reasoning part")
	}
	t.Logf("%d events, summary %q", len(events), res.Summary)
}
