package agentdoc_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The test binary doubles as a fake `opencode serve` when re-executed with
// FAKE_OPENCODE_SERVE set: it replays the fixture's events after the first
// prompt and makes the one model call a real harness would, through the
// provider the config names.
const fakeServeEnv = "FAKE_OPENCODE_SERVE"

func TestFakeOpencodeServe(t *testing.T) {
	fixture := os.Getenv(fakeServeEnv)
	if fixture == "" {
		t.Skip("the fake server runs only when re-executed")
	}
	os.Exit(fakeServe(fixture))
}

func fakeServe(fixture string) int {
	events, err := os.ReadFile(fixture)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	session := fixtureSession(events)
	prompted := make(chan struct{})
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
		w.Write(events)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/session":
			fmt.Fprintf(w, "{\"id\":%q}", session)
		case strings.HasSuffix(r.URL.Path, "/prompt_async"):
			fakeModelCall(body)
			w.WriteHeader(http.StatusNoContent)
			select {
			case <-prompted:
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
	fmt.Println("opencode server listening on http://" + ln.Addr().String())
	http.Serve(ln, mux)
	return 0
}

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

// fakeModelCall posts the harness's title call, then its session call: a
// system prompt that opens with the build agent's prompt, names the working
// directory and the day, and holds the working tree's AGENTS.md.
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
	day := os.Getenv("FAKE_SERVE_DATE")
	title, _ := json.Marshal(map[string]any{
		"model": p.Model.ModelID,
		"messages": []map[string]string{
			{"role": "system", "content": "You are a fake title generator.\nWorking directory: " + cwd + "\nToday's date: " + day + "\n"},
			{"role": "user", "content": "Generate a title for this conversation:\n"}, {"role": "user", "content": p.Parts[0].Text}},
	})
	agents, _ := os.ReadFile("AGENTS.md")
	if os.Getenv("OPENCODE_DISABLE_PROJECT_CONFIG") != "" && os.Getenv("FAKE_SERVE_AGENTS") != "force" || os.Getenv("FAKE_SERVE_AGENTS") == "drop" {
		agents = nil
	}
	sys := os.Getenv("FAKE_SERVE_LEAD") + cmp.Or(cfg.Agent.Build.Prompt, "You are a fake opencode.") + "\n<env>\n  Working directory: " + cwd + "\n  Today's date: " + day +
		"\n</env>\nInstructions from: " + cwd + "/AGENTS.md\n" + string(agents) + "\nEnd of the fake prompt.\n"
	body, _ := json.Marshal(map[string]any{
		"model": p.Model.ModelID,
		"messages": []map[string]any{{"role": "system", "content": sys}, {"role": "user", "content": p.Parts[0].Text},
			{"role": "assistant", "content": "Reading the file first.", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "bash", "arguments": "{}"}}}},
			{"role": "tool", "tool_call_id": "c1", "content": "bash printed nothing"}},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "bash"}},
			map[string]any{"type": "function", "function": map[string]any{"name": "factory-tools_escalate"}}},
	})
	calls := [][]byte{title, body}
	if cfg.Agent.Title.Disable {
		calls = calls[1:]
	}
	for _, prov := range cfg.Provider {
		for _, call := range calls {
			if resp, err := http.Post(prov.Options.BaseURL+"/chat/completions", "application/json", bytes.NewReader(call)); err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}
	}
}

func fakeCapture(t *testing.T, id string, v policy.Version, day string) ([]agentdoc.Span, agentdoc.Recorded) {
	t.Helper()
	spans, rec, err := runFake(t, id, v, day)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	return spans, rec
}

func captureError(t *testing.T, id string) error {
	t.Helper()
	_, _, err := runFake(t, id, loopPolicy(), "Wed Nov 04 2026")
	return err
}

func runFake(t *testing.T, id string, v policy.Version, day string) ([]agentdoc.Span, agentdoc.Recorded, error) {
	t.Helper()
	fixture, err := filepath.Abs(filepath.Join("testdata", "opencode-serve.sse"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeServeEnv, fixture)
	t.Setenv("FAKE_SERVE_DATE", day)
	stub := filepath.Join(t.TempDir(), "opencode-stub")
	self, _ := os.Executable()
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec "+self+" -test.run '^TestFakeOpencodeServe$'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return factoryd.AgentDocLoop(context.Background(), id, stub, repoBake(t), v)
}

func repoBake(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "opencode")
	if err := factoryd.AgentDocBake(filepath.Join("..", ".."), dir); err != nil {
		t.Fatal(err)
	}
	return dir
}
