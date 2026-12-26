// Package opencodetest is the fake of `opencode serve`: a test binary
// re-executes itself as the server, replays a recorded event stream after the
// first prompt and records every request in the working directory's
// requests.jsonl. The capture mode also makes the model call a harness makes;
// FAKE_SERVE_DATE and FAKE_SERVE_SCRIPT (a scripted tool turn) shape it.
// FAKE_SERVE_MODE picks its behaviour ("" replays; crash, oversize, stream,
// wait, cut, cuts, permission and capture alter it); FAKE_SERVE_STEPS
// scripts the cuts mode's model steps.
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
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Env names the fixture a re-executed test binary replays as the server.
const Env = "FAKE_OPENCODE_SERVE"

// listening opens the line `opencode serve` prints once it listens.
const listening = "opencode server listening on "

// The serve stream's line past the reader's 1 MiB cap: a text part whose
// text alone is 2 MiB, its type and part id in its head. The fake server
// streams its filler in chunks, so it never buffers the whole 2 MiB line.
const (
	oversizeTail = "\"}}"
	oversizeFill = 2 << 20
)

// oversizeHead carries the replay's session id, so it follows a re-recorded
// fixture.
func oversizeHead(session string) string {
	return "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_2mib\",\"sessionID\":\"" + session + "\",\"type\":\"text\",\"text\":\""
}

func writeOversizeLine(w io.Writer, session string) {
	fmt.Fprint(w, oversizeHead(session))
	chunk := strings.Repeat("x", 64<<10)
	for sent := 0; sent < oversizeFill; sent += len(chunk) {
		fmt.Fprint(w, chunk)
	}
	fmt.Fprint(w, oversizeTail)
}

// fixtureSession reads the session id out of a recorded serve stream, so a
// re-recorded fixture needs no edit here: the fake serve hands out whatever
// session the recording holds.
func fixtureSession(events []byte) string {
	for _, line := range strings.Split(string(events), "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		var ev struct {
			Properties struct {
				SessionID string `json:"sessionID"`
			} `json:"properties"`
		}
		if json.Unmarshal([]byte(data), &ev) == nil && ev.Properties.SessionID != "" {
			return ev.Properties.SessionID
		}
	}
	return ""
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
	session := fixtureSession(events)
	record, _ := os.OpenFile("requests.jsonl", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	pwd, _ := os.Getwd()
	fmt.Fprintf(record, "{\"cwd\":%q,\"pwd\":%q,\"config\":%q,\"output_token_max\":%q}\n", pwd, os.Getenv("PWD"), os.Getenv("OPENCODE_CONFIG_CONTENT"),
		os.Getenv("OPENCODE_EXPERIMENTAL_OUTPUT_TOKEN_MAX"))
	prompted := make(chan struct{})
	release := make(chan struct{})
	var released sync.Once
	messages := make(chan struct{}, 64) // the messages after the first prompt that no turn read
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
		case "stream":
			// a model step's stream: a reasoning delta, two text deltas at
			// once, one of another session, one past the 5 s between two
			// streaming events, then a tool call's arguments beginning
			part := func(id, typ, extra string) {
				fmt.Fprintf(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":%q,\"sessionID\":%q,\"type\":%q%s}}}\n\n", id, session, typ, extra)
			}
			delta := func(sid, id, text string) {
				fmt.Fprintf(w, "data: {\"type\":\"message.part.delta\",\"properties\":{\"sessionID\":%q,\"partID\":%q,\"field\":\"text\",\"delta\":%q}}\n\n", sid, id, text)
			}
			part("prt_r1", "reasoning", "")
			delta(session, "prt_r1", "think")
			part("prt_x1", "text", "")
			delta(session, "prt_x1", "a")
			delta(session, "prt_x1", "b")
			delta("ses_other", "prt_x1", "d")
			w.(http.Flusher).Flush()
			time.Sleep(5100 * time.Millisecond)
			delta(session, "prt_x1", "c")
			part("prt_t1", "tool", `,"state":{"status":"pending"}`)
		case "wait":
			// the session runs until the test's message arrives
			w.(http.Flusher).Flush()
			<-release
		case "cut":
			// a model step cut at its output limit ends the turn, and the
			// session goes on only on a second message
			fmt.Fprintf(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_cut_start\",\"sessionID\":%q,\"type\":\"step-start\"}}}\n\n", session)
			fmt.Fprintf(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_cut\",\"sessionID\":%q,\"type\":\"step-finish\",\"reason\":\"length\",\"tokens\":{\"output\":384,\"reasoning\":16000}}}}\n\n", session)
			fmt.Fprintf(w, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":%q,\"status\":{\"type\":\"idle\"}}}\n\n", session)
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		case "cuts":
			// FAKE_SERVE_STEPS' model steps, comma-separated: a cut ends
			// at its output limit and the turn with it, a think too, after
			// 1 output and 24575 reasoning tokens, a put stores an item, a
			// write a file and a read reads one, an end finishes the turn,
			// a compact is the end of a compaction, an error fails the turn
			// before a step; a turn that ended goes on at the next message
			for i, step := range strings.Split(os.Getenv("FAKE_SERVE_STEPS"), ",") {
				if step == "compact" {
					fmt.Fprintf(w, "data: {\"type\":\"session.compacted\",\"properties\":{\"sessionID\":%q}}\n\n", session)
					continue
				}
				if step == "error" {
					fmt.Fprintf(w, "data: {\"type\":\"session.error\",\"properties\":{\"sessionID\":%q,\"error\":{\"name\":\"APIError\",\"data\":{\"message\":\"refused\",\"statusCode\":400}}}}\n\n", session)
					fmt.Fprintf(w, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":%q,\"status\":{\"type\":\"idle\"}}}\n\n", session)
					break
				}
				for len(messages) > 0 {
					<-messages
				}
				fmt.Fprintf(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_%d_start\",\"sessionID\":%q,\"type\":\"step-start\"}}}\n\n", i, session)
				reason := map[string]string{"end": "stop"}[step]
				if reason == "" {
					reason = "length"
				}
				if tool := map[string]string{"put": "factory-tools_put_card", "write": "write", "read": "read"}[step]; tool != "" {
					reason = "tool-calls"
					fmt.Fprintf(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_%d_tool\",\"sessionID\":%q,\"type\":\"tool\",\"tool\":%q,\"callID\":\"call_%d\",\"state\":{\"status\":\"completed\",\"input\":{},\"output\":\"stored\"}}}}\n\n", i, session, tool, i)
				}
				usage := `{"output":16384}`
				if step == "think" {
					usage = `{"output":1,"reasoning":24575}`
				}
				fmt.Fprintf(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_%d_finish\",\"sessionID\":%q,\"type\":\"step-finish\",\"reason\":%q,\"tokens\":%s}}}\n\n", i, session, reason, usage)
				if step == "cut" || step == "think" || step == "end" {
					fmt.Fprintf(w, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":%q,\"status\":{\"type\":\"idle\"}}}\n\n", session)
					w.(http.Flusher).Flush()
					select {
					case <-messages:
					case <-r.Context().Done():
						return
					}
				}
			}
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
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
				messages <- struct{}{}
				released.Do(func() { close(release) })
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
// then AGENTS.md off the working tree unless OPENCODE_DISABLE_PROJECT_CONFIG
// is set.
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
	agents, _ := os.ReadFile("AGENTS.md")
	if os.Getenv("OPENCODE_DISABLE_PROJECT_CONFIG") != "" {
		agents = nil
	}
	sys := cmp.Or(cfg.Agent.Build.Prompt, "You are a fake opencode.") + "\n<env>\n  Working directory: " + cwd + "\n  Today's date: " + os.Getenv("FAKE_SERVE_DATE") +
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
	for _, prov := range cfg.Provider {
		resp, err := http.Post(prov.Options.BaseURL+"/chat/completions", "application/json", bytes.NewReader(body))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
}
