package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
)

// forgejoFake is a Forgejo git endpoint as the push sees it: a refused
// token answers 404 with a body git renders as "remote: Repository not
// found" — the refusal of a dead credential — and an accepted request is
// served by git http-backend, so a push that lands really lands.
type forgejoFake struct {
	t      *testing.T
	root   string
	refuse map[string]bool
	srv    *httptest.Server
}

func newForgejoFake(t *testing.T, refusedTokens ...string) *forgejoFake {
	f := &forgejoFake{t: t, root: t.TempDir(), refuse: map[string]bool{}}
	for _, tok := range refusedTokens {
		f.refuse[tok] = true
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// repo mints owner/name as a bare repository under the fake's root and
// answers with its git URL.
func (f *forgejoFake) repo(owner, name string) string {
	f.t.Helper()
	dir := filepath.Join(f.root, owner, name+".git")
	if out, err := exec.Command("git", "init", "-q", "--bare", dir).CombinedOutput(); err != nil {
		f.t.Fatalf("git init %s: %v: %s", dir, err, out)
	}
	return f.srv.URL + "/" + owner + "/" + name + ".git"
}

func (f *forgejoFake) serve(w http.ResponseWriter, r *http.Request) {
	_, pass, ok := r.BasicAuth()
	if !ok || f.refuse[pass] {
		// Forgejo answers a token it refuses with the 404 whose body git
		// prints as "remote: Repository not found"
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "Repository not found")
		return
	}
	body, _ := io.ReadAll(r.Body)
	cmd := exec.Command("git", "http-backend")
	cmd.Env = append(os.Environ(),
		"GIT_PROJECT_ROOT="+f.root,
		"GIT_HTTP_EXPORT_ALL=1",
		"PATH_INFO="+r.URL.Path,
		"QUERY_STRING="+r.URL.RawQuery,
		"REQUEST_METHOD="+r.Method,
		"CONTENT_TYPE="+r.Header.Get("Content-Type"),
		"CONTENT_LENGTH="+strconv.Itoa(len(body)),
		"REMOTE_USER=x-access-token",
		"GATEWAY_INTERFACE=CGI/1.1",
	)
	cmd.Stdin = bytes.NewReader(body)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		f.t.Logf("git http-backend %s: %v: %s", r.URL.Path, err, errOut.String())
	}
	head, rest, _ := bytes.Cut(out.Bytes(), []byte("\r\n\r\n"))
	status := http.StatusOK
	for _, line := range bytes.Split(head, []byte("\r\n")) {
		k, v, _ := bytes.Cut(line, []byte(": "))
		switch {
		case strings.EqualFold(string(k), "Status"):
			if n, err := strconv.Atoi(strings.Fields(string(v))[0]); err == nil {
				status = n
			}
		case len(k) > 0:
			w.Header().Set(string(k), string(v))
		}
	}
	w.WriteHeader(status)
	w.Write(rest)
}

// forkHead is the fork's branch head, read from its bare repository.
func forkHead(t *testing.T, dir, branch string) string {
	t.Helper()
	out, err := exec.Command("git", "--git-dir", dir, "rev-parse", "refs/heads/"+branch).CombinedOutput()
	if err != nil {
		t.Fatalf("rev-parse %s: %v: %s", branch, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A push refused as a dead credential re-asks, and the fresh token's push lands.
// The retry is the push, not the work.
func TestRefusedPushReasksAndLandsWithTheFreshToken(t *testing.T) {
	dir, e, base, mainHead, _ := changedSession(t)
	git := newForgejoFake(t, "tok-old")
	fork := git.repo("factory-agent", "x")
	e.pushURL, e.repoURL = fork, git.repo("sf", "x")

	var names []string
	commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, func(string) (pushCred, error) {
		cred := pushCred{token: "tok-old", name: "task-t1-push-own-1"}
		if len(names) > 0 {
			// the re-ask: factoryd answers each ask with a fresh mint
			cred = pushCred{token: "tok-fresh", name: "task-t1-push-own-2"}
		}
		names = append(names, cred.name)
		return cred, nil
	})
	if err != nil || commit == "" {
		t.Fatalf("commitAndPush = (%q, %v), want the push landed on the fresh token", commit, err)
	}
	if want := []string{"task-t1-push-own-1", "task-t1-push-own-2"}; !slices.Equal(names, want) {
		t.Fatalf("asks = %v, want the refused credential and the fresh one %v", names, want)
	}
	forkDir := filepath.Join(git.root, "factory-agent", "x.git")
	if got := forkHead(t, forkDir, e.branch); got != commit {
		t.Fatalf("fork branch head = %q, want the pushed commit %s", got, commit)
	}
}

// Forgejo restarts under the end push: it refuses the connection, then
// answers 503, then takes the first push as an unknown repository, since
// the token died meanwhile. The waits double from 2 s, so the tries come at
// 0, 2 and 6 s, and the push on the fresh token lands at once.
func TestTheEndPushWaitsOutARestartOfForgejo(t *testing.T) {
	dir, e, base, mainHead, _ := changedSession(t)
	git := newForgejoFake(t, "tok-old")
	e.pushURL, e.repoURL = git.repo("factory-agent", "x"), git.repo("sf", "x")
	up, err := url.Parse(e.pushURL)
	if err != nil {
		t.Fatal(err)
	}
	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := front.Addr().String()
	front.Close()
	e.pushURL = "http://" + addr + up.Path
	var restarting atomic.Bool
	restarting.Store(true)
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: up.Scheme, Host: up.Host})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if restarting.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	})}
	defer srv.Close()

	var slept []time.Duration
	now := time.Now()
	old := pushWaits
	defer func() { pushWaits = old }()
	pushWaits = func() retry.Waits {
		w := old()
		w.By, w.Now = now.Add(pushWait), func() time.Time { return now }
		w.Sleep = func(d time.Duration) {
			now, slept = now.Add(d), append(slept, d)
			switch len(slept) {
			case 1:
				ln, err := net.Listen("tcp", addr)
				if err != nil {
					t.Error(err)
					return
				}
				go srv.Serve(ln)
			case 2:
				restarting.Store(false)
			}
		}
		return w
	}
	asks := 0
	commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, func(string) (pushCred, error) {
		asks++
		return pushCred{token: []string{"tok-old", "tok-fresh"}[asks-1]}, nil
	})
	if err != nil || commit == "" {
		t.Fatalf("commitAndPush = (%q, %v), want the push landed", commit, err)
	}
	if want := []time.Duration{2 * time.Second, 4 * time.Second}; !slices.Equal(slept, want) || asks != 2 {
		t.Fatalf("waited %v over %d asks, want %v and a second token for the refused one", slept, asks, want)
	}
	if got := forkHead(t, filepath.Join(git.root, "factory-agent", "x.git"), e.branch); got != commit {
		t.Fatalf("fork branch head = %q, want the pushed commit %s", got, commit)
	}
}

// A Forgejo that stays away ends the push at its bound: the waits of 2, 4,
// 8 and 16 s, then eleven of 30 s, reach 360 s.
func TestTheEndPushGivesUpAfterSixMinutes(t *testing.T) {
	dir, e, base, mainHead, _ := changedSession(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.pushURL = "http://" + ln.Addr().String() + "/factory-agent/x.git"
	ln.Close()
	start := time.Now()
	now := start
	old := pushWaits
	defer func() { pushWaits = old }()
	pushWaits = func() retry.Waits {
		w := old()
		w.By, w.Now, w.Sleep = now.Add(pushWait), func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) }
		return w
	}
	if _, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, fixedToken("t")); err == nil || now.Sub(start) != 6*time.Minute {
		t.Fatalf("commitAndPush = %v after %s, want the last error after 6 minutes", err, now.Sub(start))
	}
}

// The token arrives 5 minutes after the first ask, as when factoryd
// restarts. A stop leaves the ask 30 s, inside the pod's grace period.
func TestThePushAskWaitsOutARestartOfFactoryd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop, stopped := context.WithCancel(context.Background())
		defer stopped()
		ctx, cancel := endsAfter(stop, stoppedPushWait)
		defer cancel()
		gate := newPushGate()
		time.AfterFunc(5*time.Minute, func() { gate.take(pushCred{token: "tok"}) })
		if cred, err := gate.ask(ctx, "c1", pushWait, io.Discard); err != nil || cred.token != "tok" {
			t.Fatalf("ask = %+v, %v, want the token that came after 5 minutes", cred, err)
		}
		time.AfterFunc(time.Minute, stopped)
		began := time.Now()
		if _, err := gate.ask(ctx, "c1", pushWait, io.Discard); err == nil || time.Since(began) != 90*time.Second {
			t.Fatalf("ask = %v after %s, want it to end 30 s after the stop at 1 minute", err, time.Since(began))
		}
	})
}
