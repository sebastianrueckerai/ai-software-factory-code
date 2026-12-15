//go:build unix

package main

// The check-in's three endpoints (the escalation ladder's plan D): the
// tools factoryd's check-in conversation runs in this workspace, the
// handover that starts the coding conversation, and the parent session's
// record delivered into the workspace.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

func checkinHandler(t *testing.T, ck *checkinServe) http.Handler {
	t.Helper()
	return messageHandler(mustHash(t, testMessageHash), newPushGate(), func(context.Context, prompts.Prompt, string) error { return nil }, ck, nil)
}

func postTool(t *testing.T, h http.Handler, auth, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/tool", strings.NewReader(body))
	req.Header.Set("Authorization", auth)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func toolBody(name string, args string) string {
	return fmt.Sprintf(`{"name":%q,"args":{%s}}`, name, args)
}

type toolAnswer struct {
	Output string `json:"output"`
	Cut    bool   `json:"cut"`
}

func decodeTool(t *testing.T, body string) toolAnswer {
	t.Helper()
	var out toolAnswer
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("tool answer %q: %v", body, err)
	}
	return out
}

// The allow-list, the workspace boundary and the two caps: only the four
// named tools run, a file outside the workspace is refused, output is cut
// at the cap with the cut said, and a run past its timeout names it.
func TestToolEndpointBounds(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "repo"), 0o750); err != nil {
		t.Fatal(err)
	}
	h := checkinHandler(t, newCheckinServe(ws, nolog))
	if code, out := postTool(t, h, "Bearer session-secret", toolBody("rm", `"path":"/workspace/repo"`)); code != http.StatusBadRequest || !strings.Contains(out, "unknown tool") {
		t.Errorf("rm: status %d, body %q, want 400 unknown tool", code, out)
	}
	if code, out := postTool(t, h, "Bearer session-secret", toolBody("read_file", `"path":"/etc/passwd"`)); code != http.StatusForbidden || !strings.Contains(out, "outside the workspace") {
		t.Errorf("read_file /etc/passwd: status %d, body %q, want 403 outside the workspace", code, out)
	}
	if code, out := postTool(t, h, "Bearer session-secret", toolBody("read_file", `"path":"../../etc/passwd"`)); code != http.StatusForbidden || !strings.Contains(out, "outside the workspace") {
		t.Errorf("read_file ../..: status %d, body %q, want 403 outside the workspace", code, out)
	}
	if err := os.Symlink("/etc", filepath.Join(ws, "repo", "out")); err != nil {
		t.Fatal(err)
	}
	if code, out := postTool(t, h, "Bearer session-secret", toolBody("read_file", `"path":"out/passwd"`)); code == http.StatusOK || strings.Contains(out, "root:") {
		t.Errorf("read_file through a symlink out: status %d, body %q, want a refusal", code, out)
	}
	if err := os.WriteFile(filepath.Join(ws, "repo", "big"), bytes.Repeat([]byte("y\n"), 51200), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := postTool(t, h, "Bearer session-secret", toolBody("run", `"command":"id"`)); code != http.StatusBadRequest || !strings.Contains(out, "unknown tool") {
		t.Errorf("run: status %d, body %q, want 400 unknown tool", code, out)
	}
	code, out := postTool(t, h, "Bearer session-secret", toolBody("read_file", `"path":"big"`))
	if code != http.StatusOK {
		t.Fatalf("100 KiB file: status %d, body %q, want 200", code, out)
	}
	got := decodeTool(t, out)
	if len(got.Output) != checkinOutputCap || !got.Cut {
		t.Fatalf("output %d bytes cut %v, want exactly the cap %d with cut true", len(got.Output), got.Cut, checkinOutputCap)
	}
	ck := &checkinServe{ws: ws, timeout: time.Nanosecond, handover: make(chan harness.BriefPush, 1)}
	if code, out := postTool(t, checkinHandler(t, ck), "Bearer session-secret", toolBody("git_log", `"args":"-n 1"`)); code != http.StatusBadRequest || !strings.Contains(out, "git took longer than 1ns: narrow it, with -n <count> and a path after -- for git_log, or a path for grep") {
		t.Fatalf("git_log past its timeout: status %d, body %q, want 400 naming the timeout", code, out)
	}
}

func seedCheckinRepo(t *testing.T) string {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	ws := t.TempDir()
	seed := t.TempDir()
	repo := filepath.Join(ws, "repo")
	run("init", "-q", "-b", "main", seed)
	if err := os.WriteFile(filepath.Join(seed, "main.go"), []byte("package main\n\nvar SessionInput struct{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("-C", seed, "add", "main.go")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "first subject")
	if err := os.WriteFile(filepath.Join(seed, "notes.md"), []byte("second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("-C", seed, "add", "notes.md")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "second subject")
	run("clone", "-q", seed, repo)
	return ws
}

// The session's start holds for the check-in's handover: without a push
// it ends at its deadline with an empty handover and one log line, and a
// push inside the wait becomes the brief the conversation runs on.
func TestBriefWait(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git binary")
	}
	old := checkinWait
	t.Cleanup(func() { checkinWait = old })

	t.Run("no push", func(t *testing.T) {
		loopbackPort(t)
		readyToStart(t)
		checkinWait = 50 * time.Millisecond
		var logs []string
		s, err := start(context.Background(), func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
			seedCheckinRepo(t), nil, func(workerEnv) egressProbe { return closedSandbox(t) })
		if err != nil {
			t.Fatal(err)
		}
		defer s.closeTelemetry()
		s.stopMessages()
		if s.brief.Handover != "" {
			t.Fatalf("brief handover = %q, want empty after the deadline", s.brief.Handover)
		}
		var expiry []string
		for _, l := range logs {
			if strings.Contains(l, "handover") {
				expiry = append(expiry, l)
			}
		}
		if len(expiry) != 1 || !strings.Contains(expiry[0], "50ms") {
			t.Fatalf("expiry logs = %q, want the one wait's expiry", expiry)
		}
	})

	t.Run("push inside the wait", func(t *testing.T) {
		addr := loopbackPort(t)
		readyToStart(t)
		checkinWait = 10 * time.Second
		const note = "the finding is false; build and test as usual"
		body, _ := json.Marshal(map[string]string{"handover": note})
		answered := pushWhileStarting(addr, body)
		s, err := start(context.Background(), nolog, seedCheckinRepo(t), nil, func(workerEnv) egressProbe { return closedSandbox(t) })
		if err != nil {
			t.Fatal(err)
		}
		defer s.closeTelemetry()
		s.stopMessages()
		if code := <-answered; code != http.StatusNoContent {
			t.Fatalf("POST /brief answered %d, want 204", code)
		}
		if s.brief.Handover != note {
			t.Fatalf("brief handover = %q, want %q", s.brief.Handover, note)
		}
	})
}

// readyToStart sets the environment start() reads for a session on a
// seeded repo, its gateway one that answers the card's brief and stores
// the session's text; it returns that gateway.
func readyToStart(t *testing.T) *sessionGateway {
	t.Helper()
	setRequiredEnv(t)
	gw := briefGateway(t, http.StatusOK, `{"text":"Do it\n\nWhy: It is due."}`)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	return gw
}

// sessionGateway is the texts a session stored at its gateway, and the
// status the gateway answers the next store.
type sessionGateway struct {
	mu     sync.Mutex
	texts  []string
	status int
}

// briefGateway is the session's gateway (GATEWAY_URL): GET /worker/brief
// answers status and body, and POST /worker/session-brief stores the
// session's text, to the bearer of the session's token file (TOKEN_FILE),
// 401 to any other.
func briefGateway(t *testing.T, status int, body string) *sessionGateway {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("sa-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gw := &sessionGateway{status: http.StatusNoContent}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer sa-jwt":
			http.Error(w, "not the session's token", http.StatusUnauthorized)
		case r.Method == http.MethodGet && r.URL.Path == "/worker/brief":
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		case r.Method == http.MethodPost && r.URL.Path == "/worker/session-brief":
			text, _ := io.ReadAll(r.Body)
			gw.mu.Lock()
			defer gw.mu.Unlock()
			gw.texts = append(gw.texts, string(text))
			if gw.status != http.StatusNoContent {
				http.Error(w, "the session's brief of t1: factoryd answered 503", gw.status)
				return
			}
			w.WriteHeader(gw.status)
		default:
			http.Error(w, "no such route", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GATEWAY_URL", srv.URL)
	t.Setenv("TOKEN_FILE", token)
	return gw
}

// pushWhileStarting posts body to POST /brief on the message port at addr
// until the listener answers: start() binds it somewhere in its clone and
// checkpoint phases. The channel gets the answer's status.
func pushWhileStarting(addr string, body []byte) <-chan int {
	answered := make(chan int, 1)
	go func() {
		var code int
		for deadline := time.Now().Add(5 * time.Second); ; {
			req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/brief", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer session-secret")
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				resp.Body.Close()
				code = resp.StatusCode
				break
			}
			if time.Now().After(deadline) {
				code = http.StatusInternalServerError
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		answered <- code
	}()
	return answered
}
