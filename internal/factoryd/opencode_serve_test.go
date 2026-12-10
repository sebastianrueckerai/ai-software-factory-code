package factoryd

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// The recorded serve session maps onto the events `opencode run` gave:
// three model steps, two commands (the second after a permission ask the
// driver answers), the final text, then idle.
func TestOpencodeMapsRecordedServeSession(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "opencode-serve.sse"))
	if err != nil {
		t.Fatal(err)
	}
	session, ask := serveFixtureIDs(b)
	m := &serveMapper{session: session}
	p := &opencodeParser{workDir: t.TempDir()}
	var events []harness.Event
	var asks []string
	for _, line := range strings.Split(string(b), "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok || m.idle {
			continue
		}
		out := m.event([]byte(data), time.UnixMilli(1))
		if out.line != nil {
			p.line(out.line, func(ev harness.Event) { events = append(events, ev) })
		}
		if out.permission != "" {
			asks = append(asks, out.permission)
		}
	}
	// each call starts once, though opencode sends running twice as its
	// output streams, and its end carries the same call id
	want := []harness.EventKind{
		harness.EventCheckpoint, harness.EventToolRunning, harness.EventCommand, harness.EventModelCall,
		harness.EventCheckpoint, harness.EventToolRunning, harness.EventCommand, harness.EventModelCall,
		harness.EventCheckpoint, harness.EventModelCall,
	}
	if got := kinds(events); !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	for _, i := range []int{1, 5} {
		d := events[i].Detail
		started, ok := d["started"].(int64)
		if d["tool"] != "bash" || !ok || started < 1_700_000_000_000 {
			t.Errorf("start %d = %v, want a bash call with its epoch in milliseconds", i, d)
		}
		if got := events[i+1].Detail["call_id"]; got != d["call_id"] {
			t.Errorf("end %d's call_id = %v, want %v", i+1, got, d["call_id"])
		}
	}
	for i, cmd := range map[int]string{2: "echo one > one.txt", 6: "echo two > two.txt"} {
		if events[i].Detail["command"] != cmd || events[i].Detail["exit"] != 0 {
			t.Errorf("event %d = %v, want %q exit 0", i, events[i].Detail, cmd)
		}
	}
	for i, reason := range map[int]string{3: "tool-calls", 7: "tool-calls", 9: "stop"} {
		if events[i].Detail["reason"] != reason {
			t.Errorf("model call %d reason = %v, want %s", i, events[i].Detail["reason"], reason)
		}
	}
	if len(asks) != 1 || asks[0] != ask {
		t.Errorf("permission asks = %v, want the fixture's one ask %q", asks, ask)
	}
	if !m.idle || !p.stopped || p.errMessage() != "" || p.summary() != "Wrote one.txt and two.txt after the nudge." {
		t.Errorf("idle %v, stopped %v, error %q, summary %q", m.idle, p.stopped, p.errMessage(), p.summary())
	}
}

func TestServeMapperIgnoresOtherSessionsAndFollowsAsksAndErrors(t *testing.T) {
	m := &serveMapper{session: "ses_a"}
	ev := func(s string) served { return m.event([]byte(s), time.UnixMilli(5)) }
	if out := ev(`{"type":"permission.asked","properties":{"id":"per_x","sessionID":"ses_b"}}`); out.permission != "" {
		t.Fatalf("an unrelated session's ask answered: %+v", out)
	}
	if out := ev(`{"type":"permission.asked","properties":{"id":"per_y","sessionID":"ses_a"}}`); out.permission != "per_y" {
		t.Fatalf("the session's ask = %+v, want per_y", out)
	}
	if out := ev(`{"type":"message.part.updated","properties":{"part":{"sessionID":"ses_b","type":"step-start"}}}`); out.line != nil {
		t.Fatalf("another session's part became a line: %s", out.line)
	}
	if out := ev(`{"type":"message.part.updated","properties":{"part":{"sessionID":"ses_b","type":"tool","tool":"edit","state":{"status":"completed"}}}}`); out.line != nil {
		t.Fatalf("another session's tool call became a line: %s", out.line)
	}
	if out := ev(`{"type":"message.part.updated","properties":{"part":{"sessionID":"ses_a","type":"text","text":"half"}}}`); out.line != nil {
		t.Fatalf("an unfinished text part became a line: %s", out.line)
	}
	out := ev(`{"type":"session.error","properties":{"sessionID":"ses_a","error":{"name":"APIError","data":{"message":"boom","statusCode":500}}}}`)
	p := &opencodeParser{}
	p.line(out.line, func(harness.Event) {})
	if p.errMessage() != "APIError: boom (status 500)" {
		t.Fatalf("error line %s parsed to %q", out.line, p.errMessage())
	}
	if ev(`{"type":"session.status","properties":{"sessionID":"ses_b","status":{"type":"idle"}}}`); m.idle {
		t.Fatal("another session's idle ended the session")
	}
	if ev(`{"type":"session.status","properties":{"sessionID":"ses_a","status":{"type":"idle"}}}`); !m.idle {
		t.Fatal("the session's idle not seen")
	}
}

// The pinned v1.18.32 compaction event — the bus carries the session id
// alone, no token figures — becomes the session's one compacted line;
// another session's compaction stays out.
func TestServeMapperMapsTheCompactionEvent(t *testing.T) {
	m := &serveMapper{session: "ses_a"}
	ev := func(s string) served { return m.event([]byte(s), time.UnixMilli(5)) }
	if out := ev(`{"type":"session.compacted","properties":{"sessionID":"ses_b"}}`); out.line != nil {
		t.Fatalf("another session's compaction became a line: %s", out.line)
	}
	out := ev(`{"type":"session.compacted","properties":{"sessionID":"ses_a"}}`)
	p := &opencodeParser{}
	var got []harness.Event
	p.line(out.line, func(ev harness.Event) { got = append(got, ev) })
	if len(got) != 1 || got[0].Kind != harness.EventCompacted || !got[0].Time.Equal(time.UnixMilli(5)) {
		t.Fatalf("compaction = %+v, want one compacted at the event's time", got)
	}
}

// The serve stream's line past the reader's 1 MiB cap: a text part whose
// text alone is 2 MiB, its type and part id in its head. The fake server
// streams its filler in chunks and the test names its size by the same
// rule, so neither process buffers the whole 2 MiB line at once.
const (
	oversizeTail = "\"}}"
	oversizeFill = 2 << 20
)

// oversizeHead carries the replay's session id, and oversizeLen names the
// whole line's size, so both follow a re-recorded fixture.
func oversizeHead(session string) string {
	return "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_2mib\",\"sessionID\":\"" + session + "\",\"type\":\"text\",\"text\":\""
}

func oversizeLen(session string) int {
	return len(oversizeHead(session)) + oversizeFill + len(oversizeTail)
}

func writeOversizeLine(w io.Writer, session string) {
	fmt.Fprint(w, oversizeHead(session))
	chunk := strings.Repeat("x", 64<<10)
	for sent := 0; sent < oversizeFill; sent += len(chunk) {
		fmt.Fprint(w, chunk)
	}
	fmt.Fprint(w, oversizeTail)
}

// The recorded reasoning session (opencode-serve-reasoning.sse) maps each
// model call's reasoning onto its model_call event, uncut, and the reasoning
// so far onto thinking events: at a part's first delta, and at a later
// delta once thinkEvery passed since. The replay runs at one time, so each
// part gives one thinking event, at its first delta.
func TestOpencodeMapsRecordedReasoning(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "opencode-serve-reasoning.sse"))
	if err != nil {
		t.Fatal(err)
	}
	session, _ := serveFixtureIDs(b)
	m := &serveMapper{session: session}
	p := &opencodeParser{workDir: t.TempDir()}
	var events []harness.Event
	for _, line := range strings.Split(string(b), "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok || m.idle {
			continue
		}
		if out := m.event([]byte(data), time.UnixMilli(1)); out.line != nil {
			p.line(out.line, func(ev harness.Event) { events = append(events, ev) })
		}
	}
	want := []harness.EventKind{
		harness.EventCheckpoint, harness.EventThinking, harness.EventToolRunning, harness.EventCommand, harness.EventModelCall,
		harness.EventCheckpoint, harness.EventThinking, harness.EventModelCall,
	}
	if got := kinds(events); !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	for i, text := range map[int]string{1: "Read the task first.\n", 6: "one.txt is written."} {
		if got := events[i].Detail["text"]; got != text {
			t.Errorf("thinking %d = %q, want %q", i, got, text)
		}
	}
	if got := events[4].Detail["reasoning"]; got != "Read the task first.\nThen write one.txt." {
		t.Errorf("the first call's reasoning = %q", got)
	}
	if got, text := events[7].Detail["reasoning"], events[7].Detail["text"]; got != "one.txt is written." || text != "Wrote one.txt." {
		t.Errorf("the second call's reasoning = %q, text %q", got, text)
	}
	if args, _ := events[2].Detail["args"].(map[string]any); args["command"] != "echo one > one.txt" {
		t.Errorf("the call's start = %v, want its arguments", events[2].Detail)
	}
}

// Deltas after the first wait thinkEvery: a thinking event carries the
// reasoning so far.
func TestOpencodeThinkingWaitsBetweenChunks(t *testing.T) {
	p := &opencodeParser{}
	var got []string
	emit := func(ev harness.Event) { got = append(got, ev.Detail["text"].(string)) }
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i, d := range []string{"a", "b", "c", "d"} {
		line, _ := json.Marshal(map[string]any{"type": "reasoning_delta", "timestamp": at.Add(time.Duration(i) * 2 * time.Second).UnixMilli(), "delta": d})
		p.line(line, emit)
	}
	// at 0 s a, at 2 s and 4 s none, at 6 s all four
	if want := []string{"a", "abcd"}; !reflect.DeepEqual(got, want) {
		t.Errorf("thinking = %q, want %q", got, want)
	}
}

// serveFixtureIDs reads the session and the permission ask ids out of a
// recorded serve stream, so a re-recorded fixture needs no edit here: the
// replays and their assertions follow whatever session the recording
// holds, which is also the id the fake serve hands out.
func serveFixtureIDs(events []byte) (session, ask string) {
	for _, line := range strings.Split(string(events), "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		var ev struct {
			Type       string `json:"type"`
			Properties struct {
				ID        string `json:"id"`
				SessionID string `json:"sessionID"`
			} `json:"properties"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if session == "" {
			session = ev.Properties.SessionID
		}
		if ev.Type == "permission.asked" {
			ask = ev.Properties.ID
		}
	}
	return session, ask
}

// fakeServeEnv makes the test binary a fake `opencode serve`
// (TestFakeOpencodeServe): it replays the named fixture's events after the
// first prompt and records every request it takes in the working
// directory's requests.jsonl.
const fakeServeEnv = "FAKE_OPENCODE_SERVE"

// TestFakeOpencodeServe is the fake server's body, a no-op in a plain run.
func TestFakeOpencodeServe(t *testing.T) {
	fixture := os.Getenv(fakeServeEnv)
	if fixture == "" {
		t.Skip("the fake server runs only when re-executed")
	}
	os.Exit(fakeServe(fixture))
}

func fakeServe(fixture string) int {
	mode := os.Getenv("FAKE_SERVE_MODE")
	if mode == "crash" {
		fmt.Fprintln(os.Stderr, "opencode exploded")
		return 3
	}
	events, err := os.ReadFile(fixture)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	session, _ := serveFixtureIDs(events)
	record, _ := os.OpenFile("requests.jsonl", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	pwd, _ := os.Getwd()
	fmt.Fprintf(record, "{\"cwd\":%q,\"pwd\":%q,\"config\":%q}\n", pwd, os.Getenv("PWD"), os.Getenv("OPENCODE_CONFIG_CONTENT"))
	prompted := make(chan struct{})
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /event", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"server.connected\",\"properties\":{}}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-prompted:
		case <-r.Context().Done():
			return
		}
		switch mode {
		case "oversize":
			// a normal event, one line past the reader's cap, then the
			// session's own events: the reader must survive the middle one
			fmt.Fprintf(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_step\",\"sessionID\":\"%s\",\"type\":\"step-start\"}}}\n\n", session)
			writeOversizeLine(w, session)
			fmt.Fprint(w, "\n\n")
		case "hold":
			// a leftover the agent started, one holding the output pipe
			exec.Command("sh", "-c", "sleep 300 & echo $! > holder.pid; sleep 300 >/dev/null 2>&1 </dev/null & echo $! > detached.pid").Run()
		case "wait":
			// the session runs until the test's message arrives
			w.(http.Flusher).Flush()
			<-release
		case "permission":
			// one permission ask, whose reply the server holds open
			fmt.Fprintf(w, "data: {\"type\":\"permission.asked\",\"properties\":{\"id\":\"per_held\",\"sessionID\":\"%s\",\"permission\":\"bash\",\"patterns\":[\"ls\"]}}\n\n", session)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.Write(events)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		line, _ := json.Marshal(map[string]string{"path": r.URL.Path, "body": string(body)})
		record.Write(append(line, '\n'))
		switch {
		case mode == "permission" && strings.HasPrefix(r.URL.Path, "/permission/"):
			os.WriteFile("reply-held", nil, 0o600)
			<-r.Context().Done()
		case r.URL.Path == "/session":
			fmt.Fprintf(w, "{\"id\":%q}", session)
		case strings.HasSuffix(r.URL.Path, "/prompt_async"):
			if mode == "capture" {
				fakeModelCall(body)
			}
			w.WriteHeader(http.StatusNoContent)
			select {
			case <-prompted:
				close(release)
			default:
				close(prompted)
			}
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "true")
		}
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 2
	}
	fmt.Println("Warning: OPENCODE_SERVER_PASSWORD is not set; server is unsecured.")
	fmt.Println(serveListening + "http://" + ln.Addr().String())
	http.Serve(ln, mux)
	return 0
}

// fakeModelCall is what the capture mode's server does on the first
// prompt: one model call through the identity proxy, with a system prompt
// that opens with the build agent's prompt, names the working directory
// and FAKE_SERVE_DATE the way the real harness's environment block does,
// then AGENTS.md off the working tree unless OPENCODE_DISABLE_PROJECT_CONFIG is set; and, unless the config turns it
// off, the harness's own title call before it.
func fakeModelCall(prompt []byte) {
	var p struct {
		Model struct {
			ModelID string `json:"modelID"`
		} `json:"model"`
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	var cfg struct {
		Agent struct {
			Build struct {
				Prompt string `json:"prompt"`
			} `json:"build"`
			Title struct {
				Disable bool `json:"disable"`
			} `json:"title"`
		} `json:"agent"`
		Provider map[string]struct {
			Options struct {
				BaseURL string `json:"baseURL"`
			} `json:"options"`
		} `json:"provider"`
	}
	json.Unmarshal(prompt, &p)
	json.Unmarshal([]byte(os.Getenv("OPENCODE_CONFIG_CONTENT")), &cfg)
	cwd, _ := os.Getwd()
	// the harness's own title call first, with no tools, naming the run's
	// directory and day as the real one may
	title, _ := json.Marshal(map[string]any{
		"model": p.Model.ModelID,
		"messages": []map[string]string{
			{"role": "system", "content": "You are a fake title generator.\nWorking directory: " + cwd + "\nToday's date: " + os.Getenv("FAKE_SERVE_DATE") + "\n"},
			{"role": "user", "content": "Generate a title for this conversation:\n"}, {"role": "user", "content": p.Parts[0].Text}},
	})
	agents, _ := os.ReadFile("AGENTS.md")
	if os.Getenv("OPENCODE_DISABLE_PROJECT_CONFIG") != "" {
		agents = nil
	}
	sys := cmp.Or(cfg.Agent.Build.Prompt, "You are a fake opencode.") + "\n<env>\n  Working directory: " + cwd + "\n  Today's date: " + os.Getenv("FAKE_SERVE_DATE") +
		"\n</env>\nInstructions from: " + cwd + "/AGENTS.md\n" + string(agents) + "\nEnd of the fake prompt.\n"
	body, _ := json.Marshal(map[string]any{
		"model":    p.Model.ModelID,
		"messages": []map[string]string{{"role": "system", "content": sys}, {"role": "user", "content": p.Parts[0].Text}},
		"tools":    []any{map[string]any{"type": "function", "function": map[string]any{"name": "bash"}}},
	})
	calls := [][]byte{title, body}
	if cfg.Agent.Title.Disable {
		calls = calls[1:]
	}
	for _, prov := range cfg.Provider {
		for _, call := range calls {
			resp, err := http.Post(prov.Options.BaseURL+"/chat/completions", "application/json", bytes.NewReader(call))
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}
	}
}

// fakeServeOpencode is an adapter whose binary is the fake server; mode
// picks its behaviour ("" replays the fixture).
func fakeServeOpencode(t *testing.T, mode string) (*Opencode, string) {
	t.Helper()
	fixture, err := filepath.Abs(filepath.Join("testdata", "opencode-serve.sse"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeServeEnv, fixture)
	t.Setenv("FAKE_SERVE_MODE", mode)
	dir := t.TempDir()
	stub := filepath.Join(t.TempDir(), "opencode-stub")
	self, _ := os.Executable()
	os.WriteFile(stub, []byte("#!/bin/sh\nexec "+self+" -test.run '^TestFakeOpencodeServe$'\n"), 0o755)
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("jwt"), 0o600)
	return &Opencode{
		Binary: stub, WorkDir: dir, GatewayURL: "http://127.0.0.1:1", TokenFile: tokenFile,
		Model: "factory/factory-main", Budget: TokenBudget{AnswerTokens: 8000, HeadroomTokens: 10000 - 8000}, Steps: 200,
	}, dir
}

type servedRequest struct {
	Path, Body       string
	Cwd, Pwd, Config string
}

func servedRequests(t *testing.T, dir string) []servedRequest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []servedRequest
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		var r servedRequest
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}
