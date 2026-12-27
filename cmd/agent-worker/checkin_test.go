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
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

func checkinHandler(t *testing.T, ck *checkinServe) http.Handler {
	t.Helper()
	return messageHandler(mustHash(t, testMessageHash), newPushGate(), func(context.Context, prompts.Prompt, string) error { return nil }, ck, nil, nil)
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

// A look's read of a file far over the look's bound sends one byte past
// it, for factoryd to refuse, and never reads the file whole.
func TestAnImageReadStopsOneBytePastTheLookBound(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "repo"), 0o750); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(ws, "repo", "huge.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	req := httptest.NewRequest(http.MethodPost, "/image", strings.NewReader(`{"path":"huge.png"}`))
	req.Header.Set("Authorization", "Bearer session-secret")
	rec := httptest.NewRecorder()
	checkinHandler(t, newCheckinServe(ws, nolog)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 8<<20+1 {
		t.Fatalf("image read = %d, %d bytes; want 200 and 8 MiB + 1 byte of the 64 MiB file", rec.Code, rec.Body.Len())
	}
}

func seedCheckinRepo(t *testing.T) string {
	t.Helper()
	run := func(args ...string) { gitRun(t, args...) }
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
// it ends at its deadline with an empty handover, and a
// push inside the wait becomes the brief the conversation runs on.
func TestBriefWait(t *testing.T) {
	old := checkinWait
	t.Cleanup(func() { checkinWait = old })

	t.Run("no push", func(t *testing.T) {
		loopbackPort(t)
		readyToStart(t)
		checkinWait = 50 * time.Millisecond
		s, err := start(context.Background(), nolog, seedCheckinRepo(t), nil, func(workerEnv) egressProbe { return closedSandbox(t) })
		if err != nil {
			t.Fatal(err)
		}
		defer s.closeTelemetry()
		s.stopMessages()
		if s.brief.Handover != "" {
			t.Fatalf("brief handover = %q, want empty after the deadline", s.brief.Handover)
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
// seeded repo, its gateway (GATEWAY_URL) one that answers the card's brief
// and takes the session's text from the bearer of the session's token file
// (TOKEN_FILE).
func readyToStart(t *testing.T) {
	t.Helper()
	setRequiredEnv(t)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("sa-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer sa-jwt":
			http.Error(w, "not the session's token", http.StatusUnauthorized)
		case r.Method == http.MethodGet && r.URL.Path == "/worker/brief":
			fmt.Fprint(w, `{"text":"Do it\n\nWhy: It is due."}`)
		case r.Method == http.MethodPost && r.URL.Path == "/worker/session-brief":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "no such route", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GATEWAY_URL", srv.URL)
	t.Setenv("TOKEN_FILE", token)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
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

// POST /brief and POST /records write factoryd's files into the workspace:
// a proof lands in the clone where its path holds no file and is held where
// one is, the prior reports land beside the clone, and a path or a name
// that would leave its directory refuses the push whole, writing nothing.
func TestBriefAndRecordsWriteOnlyInsideTheWorkspace(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	repo := filepath.Join(ws, "repo")
	if err := os.MkdirAll(repo, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "kept_test.go"), []byte("the clone's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "dropped_test.go"), []byte("a dropped promise's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "other_test.go"), []byte("another plan's test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "out")); err != nil {
		t.Fatal(err)
	}
	post := func(h http.Handler, path string, body any) int {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer session-secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for name, push := range map[string]harness.BriefPush{
		"a proof out of the tree":        {Proofs: []harness.ProofFile{{Path: "a/new_test.go", Content: "x"}, {Path: "../escape_test.go", Content: "x"}}},
		"a dropped test out of the tree": {Proofs: []harness.ProofFile{{Path: "a/new_test.go", Content: "x"}}, Dropped: []harness.ProofFile{{Path: "../escape_test.go", Content: "x"}}},
		"a prior session with a slash":   {Prior: &harness.PriorState{Session: "../s"}, Files: []harness.RecordFile{{Name: "r.md", Text: "x"}}},
		"a report name with dot dot":     {Prior: &harness.PriorState{Session: "s1"}, Files: []harness.RecordFile{{Name: "..", Text: "x"}}},
		"report files without a prior":   {Files: []harness.RecordFile{{Name: "r.md", Text: "x"}}},
	} {
		ck := newCheckinServe(ws, nolog)
		if code := post(checkinHandler(t, ck), "/brief", push); code < 400 {
			t.Errorf("%s: answered %d, want a refusal", name, code)
		}
		if len(ck.handover) != 0 {
			t.Errorf("%s: the refused push became the brief", name)
		}
	}
	if code := post(checkinHandler(t, newCheckinServe(ws, nolog)), "/records", map[string]string{"session": "../../s", "record": "x"}); code != http.StatusBadRequest {
		t.Errorf("a record named out of its directory: answered %d, want 400", code)
	}
	for _, dir := range []string{outside, filepath.Join(ws, ".factory"), filepath.Join(repo, "a")} {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("a refused push wrote %s: %v", dir, entries)
		}
	}

	ck := newCheckinServe(ws, nolog)
	h := checkinHandler(t, ck)
	if code := post(h, "/brief", harness.BriefPush{
		Handover: "go",
		Prior:    &harness.PriorState{Session: "s1"},
		Files:    []harness.RecordFile{{Name: "report.md", Text: "the last run"}},
		Proofs:   []harness.ProofFile{{Path: "a/new_test.go", Content: "package a\n"}, {Path: "kept_test.go", Content: "factoryd's\n"}},
		Dropped: []harness.ProofFile{{Path: "dropped_test.go", Content: "a dropped promise's\n"}, {Path: "gone_test.go", Content: "x"},
			{Path: "other_test.go", Content: "a dropped promise's\n"}},
	}); code != http.StatusNoContent {
		t.Fatalf("a fit push answered %d, want 204", code)
	}
	if code := post(h, "/records", map[string]string{"session": "s0", "record": "{}\n"}); code != http.StatusNoContent {
		t.Fatalf("a fit record answered %d, want 204", code)
	}
	got := <-ck.handover
	if got.Prior.Dir != filepath.Join(ws, ".factory", "prior", "s1") || !slices.Equal(got.Prior.Reports, []string{"report.md"}) || !slices.Equal(got.InClone, []string{"a/new_test.go", "kept_test.go"}) ||
		!slices.Equal(got.Removed, []string{"dropped_test.go"}) {
		t.Fatalf("brief prior %+v, in clone %q, removed %q", got.Prior, got.InClone, got.Removed)
	}
	for path, want := range map[string]string{
		filepath.Join(repo, "a", "new_test.go"):                   "package a\n",
		filepath.Join(repo, "kept_test.go"):                       "the clone's\n",
		filepath.Join(repo, "other_test.go"):                      "another plan's test\n",
		filepath.Join(ws, ".factory", "prior", "s1", "report.md"): "the last run",
		filepath.Join(ws, ".factory", "sessions", "s0.jsonl"):     "{}\n",
	} {
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", path, b, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(repo, "dropped_test.go")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dropped test is still in the clone: %v", err)
	}
}

// factoryd asks whether the start still waits before it buys a check-in:
// 204 until a brief came, 409 from then on.
func TestTheWorkerSaysWhetherItsStartWaitsForTheBrief(t *testing.T) {
	ck := newCheckinServe(t.TempDir(), nolog)
	h := checkinHandler(t, ck)
	post := func(h http.Handler, path string, body any) int {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer session-secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	codes := []int{post(h, harness.BriefDuePath, struct{}{}), post(h, "/brief", harness.BriefPush{Handover: "note"}), post(h, harness.BriefDuePath, struct{}{})}
	ck.waitBrief(nolog)
	if codes = append(codes, post(h, harness.BriefDuePath, struct{}{})); !slices.Equal(codes, []int{204, 204, 409, 409}) {
		t.Fatalf("answers %v, want 204, the brief's 204, then 409 twice", codes)
	}
}
