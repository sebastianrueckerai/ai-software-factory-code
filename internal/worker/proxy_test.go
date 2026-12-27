package worker_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// openedProofs is a file_proofs call as the pinned opencode (v1.19.6)
// sends it through the proxy, captured from its binary: one JSON-RPC
// object a POST, its keys in this order, the tool's bare name, the
// arguments an object, with a progress token.
const openedProofs = `{"method":"tools/call","params":{"name":"file_proofs","arguments":{"proofs":[` +
	`{"criterion":"c1","path":"a_test.go","suite":"./x","name":"TestA"},` +
	`{"criterion":"c2","path":"b_test.go","suite":"./x","name":"TestB"}]},"_meta":{"progressToken":2}},"jsonrpc":"2.0","id":2}`

// proxied is the request the gateway got through an identity proxy on
// workspace.
type proxied struct {
	body   []byte
	length int64
	header http.Header
}

// proxyTo is an identity proxy on workspace in front of a gateway that
// records each request it gets.
func proxyTo(t *testing.T, workspace string) (*httptest.Server, *proxied) {
	t.Helper()
	got := &proxied{}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.body, _ = io.ReadAll(r.Body)
		got.length, got.header = r.ContentLength, r.Header.Clone()
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{}}`))
	}))
	t.Cleanup(gw.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("task-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&worker.IdentityProxy{GatewayURL: gw.URL, TokenFile: token, Workspace: workspace})
	t.Cleanup(srv.Close)
	return srv, got
}

// post sends body to the proxy at path as opencode does.
func post(t *testing.T, srv *httptest.Server, path, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("mcp-protocol-version", "2025-11-25")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
}

// write puts files, path to content, under dir.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The proxy fills each proof of opencode's file_proofs call with the file
// its path names in the workspace and keeps every other key of the call;
// the gateway gets the new body with its length and opencode's headers.
func TestTheProxyFillsEachProofFromTheFileAtItsPath(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, map[string]string{"a_test.go": "package x\n\nfunc TestA(t *testing.T) {}\n", "b_test.go": "package x\n"})
	srv, got := proxyTo(t, ws)
	post(t, srv, "/mcp", openedProofs)
	want := `{"id":2,"jsonrpc":"2.0","method":"tools/call","params":{"_meta":{"progressToken":2},"arguments":{"proofs":[` +
		`{"code":"package x\n\nfunc TestA(t *testing.T) {}\n","criterion":"c1","name":"TestA","path":"a_test.go","suite":"./x"},` +
		`{"code":"package x\n","criterion":"c2","name":"TestB","path":"b_test.go","suite":"./x"}]},"name":"file_proofs"}}`
	if string(got.body) != want || got.length != int64(len(want)) {
		t.Fatalf("the gateway got %d bytes, length %d:\n%s\nwant\n%s", len(got.body), got.length, got.body, want)
	}
	for k, v := range map[string]string{"Authorization": "Bearer task-jwt", "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Protocol-Version": "2025-11-25"} {
		if got.header.Get(k) != v {
			t.Errorf("header %s = %q, want %q", k, got.header.Get(k), v)
		}
	}
}

// A path the proxy may not or cannot read reaches factoryd with no code,
// which its filing refuses by the path: one outside the workspace, by
// .., as an absolute path or through a link, one that names no file, a
// directory or a named pipe, whose open would wait for a writer. A code the model wrote itself gives way to the file, and a
// file past the bound arrives one byte past it, so the filing sees it too
// big. A path with a .. that stays inside reads its file.
func TestTheProxySendsNoCodeForAPathItMayNotRead(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	write(t, ws, map[string]string{"proofs/a/a_test.go": "package a\n", "big_test.go": strings.Repeat("x", policy.MaxProofCode+100)})
	write(t, outside, map[string]string{"secret_test.go": "package secret\n"})
	if err := os.Symlink(filepath.Join(outside, "secret_test.go"), filepath.Join(ws, "link_test.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(ws, "dir_test.go"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(ws, "pipe_test.go"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, got := proxyTo(t, ws)
	paths := []string{"proofs/a/a_test.go", "missing_test.go", "../" + filepath.Base(outside) + "/secret_test.go", filepath.Join(outside, "secret_test.go"),
		"link_test.go", "dir_test.go", "pipe_test.go", "big_test.go", "proofs/a/../a/a_test.go"}
	var proofs []map[string]string
	for _, p := range paths {
		proofs = append(proofs, map[string]string{"criterion": "c", "path": p, "suite": "./x", "name": "TestA", "code": "the model's own words"})
	}
	call, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": "file_proofs", "arguments": map[string]any{"proofs": proofs}}})
	post(t, srv, "/mcp", string(call))
	var sent struct {
		Params struct {
			Arguments struct {
				Proofs []struct{ Path, Code string }
			}
		}
	}
	if err := json.Unmarshal(got.body, &sent); err != nil || len(sent.Params.Arguments.Proofs) != len(paths) {
		t.Fatalf("the gateway got %s, %v", got.body, err)
	}
	for i, want := range []string{"package a\n", "", "", "", "", "", "", strings.Repeat("x", policy.MaxProofCode+1), "package a\n"} {
		if p := sent.Params.Arguments.Proofs[i]; p.Path != paths[i] || p.Code != want {
			t.Errorf("proof %s: code of %d bytes, want %d", paths[i], len(p.Code), len(want))
		}
	}
}

// A null among the proofs stays null, for the filing to refuse, and the
// proxy fills the proofs beside it.
func TestTheProxyKeepsANullProofAndFillsTheOthers(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, map[string]string{"a_test.go": "package x\n"})
	srv, got := proxyTo(t, ws)
	post(t, srv, "/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"file_proofs","arguments":{"proofs":[null,{"criterion":"c1","path":"a_test.go","suite":"./x","name":"TestA"}]}}}`)
	want := `{"id":3,"jsonrpc":"2.0","method":"tools/call","params":{"arguments":{"proofs":[null,` +
		`{"code":"package x\n","criterion":"c1","name":"TestA","path":"a_test.go","suite":"./x"}]},"name":"file_proofs"}}`
	if string(got.body) != want {
		t.Fatalf("the gateway got\n%s\nwant\n%s", got.body, want)
	}
}

// Every other request passes byte for byte: another tool's call, a batch,
// a model call, and a file_proofs call past the 1 MiB the proxy reads.
func TestTheProxyPassesEveryOtherRequestAsItCame(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, map[string]string{"a_test.go": "package x\n"})
	srv, got := proxyTo(t, ws)
	big := strings.Replace(openedProofs, `"suite":"./x"`, `"suite":"`+strings.Repeat("y", 1<<20)+`"`, 1)
	for name, c := range map[string]struct{ path, body string }{
		"another tool": {"/mcp", strings.Replace(openedProofs, `"name":"file_proofs"`, `"name":"file_cards"`, 1)},
		"a batch":      {"/mcp", "[" + openedProofs + "]"},
		"a model call": {"/v1/chat/completions", openedProofs},
		"a big call":   {"/mcp", big},
	} {
		post(t, srv, c.path, c.body)
		if !bytes.Equal(got.body, []byte(c.body)) {
			t.Errorf("%s: the gateway got %d bytes, want the %d sent", name, len(got.body), len(c.body))
		}
	}
}

// The gateway restarts: its port refuses, and answers 100 ms later. The
// caller sees one answer to one request with its whole body, signed with
// the token the kubelet wrote meanwhile. A request the gateway took and
// cut is not sent again.
func TestTheProxyWaitsOutARestartOfTheGateway(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	gw := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization")+" "+string(body))
		if waited, err := time.ParseDuration(r.Header.Get(policy.HeaderWaited)); err != nil || r.URL.Path == "/v1/chat/completions" && waited < 90*time.Millisecond {
			t.Errorf("%s says the proxy waited %s (%v), want the restart's 100 ms", r.URL.Path, waited, err)
		}
		mu.Unlock()
		if r.URL.Path == "/cut" {
			io.WriteString(w, "half")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		io.WriteString(w, "answered")
	})}
	defer gw.Close()
	srv := httptest.NewServer(&worker.IdentityProxy{GatewayURL: "http://" + addr, TokenFile: token, RetryFor: 10 * time.Second, RetryEvery: 10 * time.Millisecond})
	defer srv.Close()
	time.AfterFunc(100*time.Millisecond, func() {
		os.WriteFile(token, []byte("new"), 0o600)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			return
		}
		gw.Serve(ln)
	})
	post := func(path string) (string, error) {
		res, err := http.Post(srv.URL+path, "application/json", strings.NewReader("hello"))
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return string(b), err
	}
	if got, err := post("/v1/chat/completions"); err != nil || got != "answered" {
		t.Fatalf("the call across the restart answered %q, %v", got, err)
	}
	if got, err := post("/cut"); err == nil || got != "half" {
		t.Fatalf("the cut call answered %q, %v, want its half and the cut", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"Bearer new hello", "Bearer new hello"}; !slices.Equal(seen, want) {
		t.Fatalf("the gateway saw %q, want %q", seen, want)
	}
}
