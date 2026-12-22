package session_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The pod's identity proxy is the credential boundary of the sandbox: it
// forwards only origin-form targets to the fixed gateway, signs them with
// the token file it re-reads each request, and never passes a caller's
// own authorization through.
func TestTheIdentityProxyServesItsTaskAlone(t *testing.T) {
	var got http.Header
	var body string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("X-Gateway-Answer", "yes")
		io.WriteString(w, "answered")
	}))
	t.Cleanup(gw.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tok-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &worker.IdentityProxy{GatewayURL: gw.URL, TokenFile: tokenFile}

	// an origin-form request carries the file's token, and no caller's
	// authorization survives
	caller := httptest.NewServer(p)
	t.Cleanup(caller.Close)
	req, _ := http.NewRequest(http.MethodPost, caller.URL+"/v1/chat/completions?q=1", strings.NewReader("hello"))
	req.Header.Set("Authorization", "Bearer attacker")
	req.Header.Set("X-Factory-Step", "coding")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(answer) != "answered" {
		t.Fatalf("proxy answer %d %q", res.StatusCode, answer)
	}
	if got.Get("Authorization") != "Bearer tok-1" {
		t.Fatalf("the gateway saw authorization %q, want the file's token", got.Get("Authorization"))
	}
	if got.Get("X-Factory-Step") != "coding" || got.Get("X-Gateway-Answer") != "" {
		t.Fatalf("forwarded headers = %v", got)
	}
	if body != "hello" {
		t.Fatalf("forwarded body %q", body)
	}

	// the kubelet's rotation is served: a re-read token signs the next call
	if err := os.WriteFile(tokenFile, []byte("tok-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = http.Get(caller.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got.Get("Authorization") != "Bearer tok-2" {
		t.Fatalf("the rotated token was not read: %q", got.Get("Authorization"))
	}

	// an absolute-form target is refused: the destination stays the gateway
	conn, err := net.Dial("tcp", caller.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET http://evil.example/x HTTP/1.1\r\nHost: "+caller.Listener.Addr().String()+"\r\nConnection: close\r\n\r\n")
	absolute, _ := io.ReadAll(conn)
	conn.Close()
	if !strings.Contains(string(absolute), "400") {
		t.Fatalf("an absolute-form target was not refused: %q", absolute)
	}

	// a token file that cannot be read serves nothing
	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	res, err = http.Get(caller.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a missing identity: %d, want 503", res.StatusCode)
	}
}

// A gateway answer that breaks off mid-body reaches opencode broken too:
// the proxy ends its own answer without its end, never as a finished one.
func TestTheIdentityProxyPassesACutAnswerOnAsCut(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data: {}\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(gw.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	caller := httptest.NewServer(&worker.IdentityProxy{GatewayURL: gw.URL, TokenFile: tokenFile})
	t.Cleanup(caller.Close)
	res, err := http.Post(caller.URL+"/v1/chat/completions", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(res.Body)
	res.Body.Close()
	if string(got) != "data: {}\n\n" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("read %q, %v; want the passed chunk, then unexpected EOF", got, err)
	}
}
