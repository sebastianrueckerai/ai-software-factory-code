// Package opencodetest is the fake of `opencode serve`: a test binary
// re-executes itself as the server, replays a recorded event stream after the
// first prompt and records every request in the working directory's
// requests.jsonl. The capture mode also makes the model call a harness makes;
// FAKE_SERVE_DATE, FAKE_SERVE_LEAD, FAKE_SERVE_AGENTS (drop or force the AGENTS.md
// text) and FAKE_SERVE_SCRIPT (a scripted tool turn) shape it. FAKE_SERVE_MODE picks its behaviour ("" replays; crash,
// oversize, hold, wait, permission and capture alter it).
package opencodetest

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
	"strings"
	"time"
)

// Env names the fixture a re-executed test binary replays as the server.
const Env = "FAKE_OPENCODE_SERVE"

// listening opens the line `opencode serve` prints once it listens.
const listening = "opencode server listening on "

// The serve stream's line past the reader's 1 MiB cap: a text part whose
// text alone is 2 MiB, its type and part id in its head. The fake server
// streams its filler in chunks and the test names its size by the same
// rule, so neither process buffers the whole 2 MiB line at once.
const (
	oversizeTail = "\"}}"
	oversizeFill = 2 << 20
)

// oversizeHead carries the replay's session id, and OversizeLen names the
// whole line's size, so both follow a re-recorded fixture.
func oversizeHead(session string) string {
	return "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_2mib\",\"sessionID\":\"" + session + "\",\"type\":\"text\",\"text\":\""
}

// OversizeLen is the size of the line the oversize mode streams.
func OversizeLen(session string) int {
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

// FixtureIDs reads the session and the permission ask ids out of a
// recorded serve stream, so a re-recorded fixture needs no edit here: the
// replays and their assertions follow whatever session the recording
// holds, which is also the id the fake serve hands out.
func FixtureIDs(events []byte) (session, ask string) {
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

// Serve is the fake server of a re-executed test binary: it returns the exit code.
func Serve(fixture string) int {
	mode := os.Getenv("FAKE_SERVE_MODE")
	if mode == "crash" {
		fmt.Fprintln(os.Stderr, "opencode exploded")
		return 3
	}
	events, err := os.ReadFile(filepath.Clean(fixture))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	session, _ := FixtureIDs(events)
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
			_ = exec.Command("sh", "-c", "sleep 300 & echo $! > holder.pid; sleep 300 >/dev/null 2>&1 </dev/null & echo $! > detached.pid").Run()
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
		_, _ = w.Write(events)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		line, _ := json.Marshal(map[string]string{"path": r.URL.Path, "body": string(body)})
		_, _ = record.Write(append(line, '\n'))
		switch {
		case mode == "permission" && strings.HasPrefix(r.URL.Path, "/permission/"):
			_ = os.WriteFile("reply-held", nil, 0o600)
			<-r.Context().Done()
		case r.URL.Path == "/session":
			fmt.Fprintf(w, "{\"id\":%q}", session)
		case strings.HasSuffix(r.URL.Path, "/prompt_async"):
			if mode == "capture" {
				modelCall(body)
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
	fmt.Println(listening + "http://" + ln.Addr().String())
	_ = (&http.Server{Handler: mux, ReadHeaderTimeout: time.Minute}).Serve(ln)
	return 0
}

// modelCall is what the capture mode's server does on the first
// prompt: one model call through the identity proxy, with a system prompt
// that opens with the build agent's prompt, names the working directory
// and FAKE_SERVE_DATE the way the real harness's environment block does,
// then AGENTS.md off the working tree unless OPENCODE_DISABLE_PROJECT_CONFIG is set; and, unless the config turns it
// off, the harness's own title call before it.
func modelCall(prompt []byte) {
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
	_ = json.Unmarshal(prompt, &p)
	_ = json.Unmarshal([]byte(os.Getenv("OPENCODE_CONFIG_CONTENT")), &cfg)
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
	if os.Getenv("OPENCODE_DISABLE_PROJECT_CONFIG") != "" && os.Getenv("FAKE_SERVE_AGENTS") != "force" || os.Getenv("FAKE_SERVE_AGENTS") == "drop" {
		agents = nil
	}
	sys := os.Getenv("FAKE_SERVE_LEAD") + cmp.Or(cfg.Agent.Build.Prompt, "You are a fake opencode.") + "\n<env>\n  Working directory: " + cwd + "\n  Today's date: " + os.Getenv("FAKE_SERVE_DATE") +
		"\n</env>\nInstructions from: " + cwd + "/AGENTS.md\n" + string(agents) + "\nEnd of the fake prompt.\n"
	messages := []map[string]any{{"role": "system", "content": sys}, {"role": "user", "content": p.Parts[0].Text}}
	tools := []any{map[string]any{"type": "function", "function": map[string]any{"name": "bash"}}}
	if os.Getenv("FAKE_SERVE_SCRIPT") != "" {
		messages = append(messages,
			map[string]any{"role": "assistant", "content": "Reading the file first.", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "bash", "arguments": "{}"}}}},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "bash printed nothing"})
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": "factory-tools_escalate"}})
	}
	body, _ := json.Marshal(map[string]any{"model": p.Model.ModelID, "messages": messages, "tools": tools})
	calls := [][]byte{title, body}
	if cfg.Agent.Title.Disable {
		calls = calls[1:]
	}
	for _, prov := range cfg.Provider {
		for _, call := range calls {
			resp, err := http.Post(prov.Options.BaseURL+"/chat/completions", "application/json", bytes.NewReader(call))
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}
	}
}
