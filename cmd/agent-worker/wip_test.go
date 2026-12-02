//go:build unix

package main

// The worker's half of the interim push: POST /wip answers with one WIP
// commit of the worker's own on the session's start commit and its objects
// as a bundle, pushes nothing itself, and no push token is in the worker,
// its files or its children while interim pushes run — the token appears
// only at the end gate, as today.

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

func gitRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// seedWipSession seeds a session whose start commit is the base: the task
// repository's bare remote, the bare PUSH_URL holding the task branch at
// the base, a base-holding clone for the answers' bundles, and the
// session's own clone with its wip endpoint.
func seedWipSession(t *testing.T) (h http.Handler, wip *wipServe, dir string, e workerEnv, base, mainHead, pushURL, holder string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	if err := os.WriteFile(filepath.Join(seed, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("-C", seed, "add", "-A")
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", "m0")
	remote, holderSeed := filepath.Join(t.TempDir(), "remote.git"), t.TempDir()
	pushURL = filepath.Join(t.TempDir(), "push.git")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, pushURL)
	base = run("-C", seed, "rev-parse", "HEAD")
	// the PUSH_URL holds the task branch at the base: 0 refs past it
	run("-C", seed, "push", "-q", pushURL, base+":refs/heads/factory/t-wip")
	// the base-holding repo every answer's bundle fetches into
	run("clone", "-q", remote, holderSeed)
	holder = holderSeed

	e = workerEnv{taskID: "t1", sessionID: "s-1", author: "sebastian", title: "o",
		repoSHA: base, branch: "factory/t-wip", repoURL: remote, pushURL: pushURL}
	dir = filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	e.repoURL = ""
	pBase, mainHead, perr := prepareRepo(dir, e)
	if perr != nil || pBase != base || mainHead != base {
		t.Fatalf("prepareRepo = %s, %s, %v; want the seeded base %s", pBase, mainHead, perr, base)
	}
	wip = newWipServe(e, dir, base, mainHead, nolog)
	h = messageHandler(mustHash(t, testMessageHash), newPushGate(), func(context.Context, prompts.Prompt, string) error { return nil },
		newCheckinServe(t.TempDir(), nolog), wip)
	return h, wip, dir, e, base, mainHead, pushURL, holder
}

// postWip posts /wip with the session's bearer and answers the status, the
// commit the endpoint names and the bundle it ships.
func postWip(t *testing.T, h http.Handler) (int, string, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/wip", nil)
	req.Header.Set("Authorization", "Bearer session-secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Header().Get(wipCommitHeader), rec.Body.Bytes()
}

// The interim push commits the work tree as one WIP commit of the worker's
// own on the session's start and replaces the task branch's tip with the
// newest tree: the worker's POST /wip answers with that commit and its
// objects and pushes nothing itself, factoryd's push of the shipped
// objects lands it on the branch, and each further interim push replaces
// the tip; the session's end push lands 1 further commit on that tip.
func TestInterimPushReplacesTip(t *testing.T) {
	h, _, dir, e, base, mainHead, pushURL, holder := seedWipSession(t)
	run := func(args ...string) string { return gitRun(t, args...) }
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// the adapter's brief.json and a scratch reproduction test stay out of
	// every WIP commit, as they stay out of the end push
	if err := os.WriteFile(filepath.Join(dir, "brief.json"), []byte(`{"objective":"o"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "zz_repro_probe_test.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var commits []string
	pushed := base // the tip the interim pushes move, factoryd's push each time
	for i, body := range []string{"one\n", "one\ntwo\n"} {
		write(body)
		code, commit, bundle := postWip(t, h)
		if code != http.StatusOK || commit == "" {
			t.Fatalf("interim push %d: status %d, commit %q, body %q, want 200 with a commit", i+1, code, commit, bundle)
		}
		// factoryd fetches the shipped objects into the base-holding repo
		path := filepath.Join(t.TempDir(), "wip.bundle")
		if err := os.WriteFile(path, bundle, 0o600); err != nil {
			t.Fatal(err)
		}
		ref := "refs/heads/wip" + string(rune('1'+i))
		run("-C", holder, "fetch", "-q", path, "refs/heads/wip:"+ref)
		if got := run("-C", holder, "rev-parse", ref); got != commit {
			t.Fatalf("interim push %d: the fetched bundle holds %s, want the answer's commit %s", i+1, got, commit)
		}
		if parent := run("-C", holder, "rev-list", "--parents", "-n", "1", commit); parent != commit+" "+base {
			t.Fatalf("interim push %d: parents = %q, want the start %s alone", i+1, parent, base)
		}
		short := run("-C", holder, "diff", "--shortstat", base, commit)
		if d := parseShortstat(short); d.Files != 1 || d.Insertions != i+1 || d.Deletions != 0 {
			t.Fatalf("interim push %d: diff = %q, want 1 file, %d insertion(s)", i+1, short, i+1)
		}
		if names := run("-C", holder, "diff", "--name-only", base, commit); names != "b.txt" {
			t.Fatalf("interim push %d: changed %q, want b.txt alone: brief.json and scratch repro tests stay out", i+1, names)
		}
		// the worker pushes nothing itself: the PUSH_URL holds exactly what
		// factoryd last pushed, nothing the /wip answer added
		if got := run("-C", pushURL, "rev-parse", "refs/heads/"+e.branch); got != pushed {
			t.Fatalf("after interim push %d the PUSH_URL holds %s, want still %s", i+1, got, pushed)
		}
		// factoryd pushes the fetched commit with its own credential,
		// replacing the tip
		run("-C", holder, "push", "-q", pushURL, "+"+ref+":refs/heads/"+e.branch)
		commits = append(commits, commit)
		pushed = commit
	}

	// after the second interim push the branch holds exactly 1 commit past
	// the base with that diff
	if got := run("-C", pushURL, "rev-parse", "refs/heads/"+e.branch); got != commits[1] {
		t.Fatalf("the branch holds %s, want the second interim push's %s", got, commits[1])
	}
	if n := run("-C", pushURL, "rev-list", "--count", base+".."+commits[1]); n != "1" {
		t.Fatalf("the branch holds %s commits past the base, want exactly 1", n)
	}

	// the end push lands 1 further commit on the replaced tip: without the
	// forced refspec it would be refused as non-fast-forward, for its
	// parent is the start the interim push replaced
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	end, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
	if err != nil {
		t.Fatalf("the end push after a tip an interim push replaced: %v", err)
	}
	if end == commits[1] {
		t.Fatal("the end push pushed the interim commit again, not one of its own")
	}
	if got := run("-C", pushURL, "rev-parse", "refs/heads/"+e.branch); got != end {
		t.Fatalf("the branch holds %s after the end push, want its commit %s", got, end)
	}
	if n := run("-C", pushURL, "rev-list", "--count", base+".."+end); n != "1" {
		t.Fatalf("the branch holds %s commits past the base after the end push, want 1 further commit", n)
	}
	if d := parseShortstat(run("-C", pushURL, "diff", "--shortstat", base, end)); d.Files != 1 || d.Insertions != 3 {
		t.Fatalf("the end push's diff = %+v, want b.txt's 3 lines", d)
	}
}

// The /wip answer of an agent reset behind the session's start ships the
// start's main content with the agent's own change, never a WIP that
// reverts main, and nothing when the agent added nothing past the reset.
// Where main's commits conflict with the change, the ask is refused with
// 409 and the sentence that says to merge main, short enough for the 300
// bytes factoryd reads of a refused answer.
func TestWipShipsMainsContentAnAgentResetBehindTheStart(t *testing.T) {
	write := func(dir, name, body string) { os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644) }
	a2 := func(dir string) { write(dir, "a.txt", "a2\n") }
	for _, tc := range []struct {
		name string
		main func(dir string)
		more string // what the agent appends to own.txt after its reset
		code int
	}{
		{name: "reset behind the start", main: a2, more: "more\n", code: http.StatusOK},
		{name: "nothing past the reset", main: a2, code: http.StatusNoContent},
		{name: "main's commits conflict with the card's", code: http.StatusConflict, main: func(dir string) {
			a2(dir)
			write(dir, "own.txt", "theirs\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, e, s, m1 := seedResetBehindTheStart(t, "factory/t-wip", func(dir string) { write(dir, "own.txt", "own\n") }, tc.main)
			write(dir, "own.txt", "own\n"+tc.more)
			h := messageHandler(mustHash(t, testMessageHash), newPushGate(), func(context.Context, prompts.Prompt, string) error { return nil },
				newCheckinServe(t.TempDir(), nolog), newWipServe(e, dir, s, m1, nolog))

			code, commit, body := postWip(t, h)
			if code != tc.code {
				t.Fatalf("/wip = %d %q, want %d", code, body, tc.code)
			}
			switch code {
			case http.StatusNoContent:
				return
			case http.StatusConflict:
				if text := strings.TrimSpace(string(body)); !strings.HasPrefix(text, "refusing to push: ") || !strings.Contains(text, "`git merge origin/main`") ||
					!strings.HasSuffix(text, "run the checks") || len(text) > 300 {
					t.Fatalf("the refusal = %q (%d bytes), want the whole sentence that says to merge main within 300 bytes", text, len(text))
				}
				return
			}
			path := filepath.Join(t.TempDir(), "wip.bundle")
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			gitRun(t, "-C", e.pushURL, "fetch", "-q", path, "refs/heads/wip:refs/heads/wip")
			if got := gitRun(t, "-C", e.pushURL, "rev-list", "--parents", "-n", "1", commit); got != commit+" "+s {
				t.Fatalf("WIP and parents = %q, want %s on the start %s", got, commit, s)
			}
			if got := gitRun(t, "-C", e.pushURL, "show", commit+":a.txt"); got != "a2" {
				t.Fatalf("the WIP's a.txt = %q, want main's a2 kept", got)
			}
			if got := gitRun(t, "-C", e.pushURL, "diff", "--name-only", m1, commit); got != "own.txt" {
				t.Fatalf("the WIP's change against main = %q, want own.txt alone", got)
			}
		})
	}
}

// No push token sits in the worker's environment, its files or its
// children while interim pushes run; the token appears only at the end
// gate, as today, and the session's scrub masks it in an emitted line.
func TestWipPushTokenAbsentUntilEnd(t *testing.T) {
	h, wip, dir, e, base, mainHead, _, _ := seedWipSession(t)
	const tok = "w1p-secret-token-42"

	var staged bytes.Buffer
	wip.probe = func(dir string) {
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error { // #nosec G104 -- a file that cannot be read carries nothing
			if err == nil && d.Type().IsRegular() {
				if b, rerr := os.ReadFile(p); rerr == nil {
					staged.Write(b)
				}
			}
			return nil
		})
	}
	var envs bytes.Buffer
	wip.probeEnv = func(env string) { envs.WriteString(env + "\n") }

	// factoryd's push token endpoint answers 409 while no ask waits: the
	// /wip path must leave the gate unasked
	postPush := func() int {
		req := httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(`{"token":"`+tok+`"}`))
		req.Header.Set("Authorization", "Bearer session-secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for i, body := range []string{"one\n", "one\ntwo\n"} {
		if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, commit, answer := postWip(t, h); code != http.StatusOK || commit == "" {
			t.Fatalf("interim push %d: status %d, commit %q, body %q", i+1, code, commit, answer)
		}
		if code := postPush(); code != http.StatusConflict {
			t.Fatalf("after interim push %d the push endpoint answered %d, want 409: no gate ask may wait", i+1, code)
		}
	}

	// the worker's own environment, the files the /wip path writes and the
	// environments of the children it spawns: none carries the token
	for name, probe := range map[string]string{
		"the worker's environment": strings.Join(os.Environ(), "\n"),
		"the /wip path's files":    staged.String(),
		"the children's":           envs.String(),
	} {
		if n := strings.Count(probe, tok); n != 0 {
			t.Fatalf("%s holds %d occurrences of the push token", name, n)
		}
	}
	if envs.Len() == 0 || staged.Len() == 0 {
		t.Fatal("the probes saw nothing: the /wip path's gits and files went unobserved")
	}

	// the end push asks through the gate exactly once, as today, and the
	// session's scrub masks the token in an emitted line
	tel, err := newSessionTelemetry(sdktrace.NewTracerProvider(), sdkmetric.NewMeterProvider(), "t1", "s-1", "factory/small", "", "direct")
	if err != nil {
		t.Fatal(err)
	}
	gate := newPushGate()
	s := &session{env: e, gate: gate, tel: tel, closeTelemetry: func() {}}
	var out bytes.Buffer
	emit := s.emitter(&out)
	var asks int
	commit, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, func(commit string) (pushCred, error) {
		asks++
		return gate.ask(commit, time.Second, writerFunc(func(p []byte) (int, error) {
			// factoryd reads the ask and answers it
			if !gate.take(pushCred{token: tok}) {
				t.Error("no ask waited for factoryd's token")
			}
			return len(p), nil
		}))
	})
	if err != nil || commit == "" {
		t.Fatalf("the end push = %q, %v", commit, err)
	}
	if asks != 1 {
		t.Fatalf("the end push asked %d times, want exactly once", asks)
	}
	emit(harness.Event{Kind: harness.EventCommand, Detail: map[string]any{"command": "git push", "output": "auth " + tok + " refused"}})
	if strings.Contains(out.String(), tok) {
		t.Fatalf("a session token left the worker:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "[redacted]") {
		t.Fatalf("the scrub did not mask the token in the emitted line:\n%s", out.String())
	}
}

// A POST /wip whose stage fails after its temp repo exists — here the
// fetch of a repoDir that is not a git repository — answers 500 and
// leaves no .wip- dir behind: done is the staging repo's only remover,
// and the failing answer's path runs it too.
func TestWipFailedStageRemovesStagingDir(t *testing.T) {
	h, wip, dir, _, _, _, _, _ := seedWipSession(t)
	parent := filepath.Dir(dir)
	bad := filepath.Join(parent, "notarepo")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wip.repoDir = bad
	var probed []string
	wip.probe = func(dir string) { probed = append(probed, dir) }

	if code, _, answer := postWip(t, h); code != http.StatusInternalServerError {
		t.Fatalf("POST /wip against a non-repo answered %d with %q, want 500", code, answer)
	}
	if len(probed) == 0 {
		t.Fatal("the stage failed before its temp repo existed: the probe saw no staging dir")
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var leaks []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".wip-") {
			leaks = append(leaks, entry.Name())
		}
	}
	if len(leaks) != 0 {
		t.Fatalf("the failed POST left %d staging dir(s) behind: %v", len(leaks), leaks)
	}
}

// postCommitWip posts the /wip ask an agent's commit starts and answers
// its status.
func postCommitWip(t *testing.T, h http.Handler) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/wip?"+factoryd.WipOnCommit, nil)
	req.Header.Set("Authorization", "Bearer session-secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// The ask an agent's commit starts ships only a commit the agent keeps: on
// the session's branch and past the start. HEAD at the start, or detached,
// is held back with 503, which no hold counts, before any staging. Once the agent's run is
// over every such ask is held back, so none ends the hold of an end push
// the line bound refused: factoryd's own ask after the refusal does.
func TestWipHoldsBackACommitsAskThatHasNoCommitToKeep(t *testing.T) {
	h, wip, dir, _, _, _, _, _ := seedWipSession(t)
	run := func(args ...string) string {
		return gitRun(t, append([]string{"-C", dir, "-c", "user.name=A", "-c", "user.email=a@a"}, args...)...)
	}
	// every git that stages the work tree runs with GIT_WORK_TREE
	var staged atomic.Int32
	wip.probeEnv = func(env string) {
		if strings.Contains(env, "GIT_WORK_TREE=") {
			staged.Add(1)
		}
	}
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
	if code := postCommitWip(t, h); code != http.StatusServiceUnavailable {
		t.Fatalf("an ask with HEAD at the start answered %d, want 503", code)
	}
	if n := staged.Load(); n != 0 {
		t.Fatalf("the held-back ask ran %d staging gits, want none", n)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "work")
	run("checkout", "-q", "--detach")
	if code := postCommitWip(t, h); code != http.StatusServiceUnavailable {
		t.Fatalf("an ask with a detached HEAD answered %d, want 503", code)
	}
	run("checkout", "-q", "factory/t-wip")
	if code := postCommitWip(t, h); code != http.StatusOK {
		t.Fatalf("an ask with a commit on the branch answered %d, want 200", code)
	}

	since := wip.end()
	done := make(chan bool)
	go func() { done <- wip.holdForAsk(since, 10*time.Second) }()
	if code := postCommitWip(t, h); code != http.StatusServiceUnavailable {
		t.Fatalf("a commit's ask after the agent's run answered %d, want 503", code)
	}
	if served := wip.served.Load(); served > since {
		t.Fatalf("served = %d past the hold's baseline %d: a commit's ask after the agent's run would end the hold", served, since)
	}
	if code, _, _ := postWip(t, h); code != http.StatusOK {
		t.Fatalf("factoryd's own ask answered %d, want 200", code)
	}
	if !<-done {
		t.Fatal("the hold ran out although factoryd's own ask was answered")
	}
}

// A session whose end push the line bound refused holds its result until
// factoryd's /wip ask is answered, so the finished work leaves the pod; with
// no ask it lets go at its bound.
func TestWipHoldForAskWaitsForTheNextAnswer(t *testing.T) {
	h, wip, _, _, _, _, _, _ := seedWipSession(t)
	if wip.holdForAsk(wip.started.Load(), 100*time.Millisecond) {
		t.Fatal("the hold ended with no ask")
	}
	since := wip.started.Load()
	done := make(chan bool)
	go func() { done <- wip.holdForAsk(since, 10*time.Second) }()
	time.Sleep(100 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("the hold ended before any ask")
	default:
	}
	postWip(t, h)
	if !<-done {
		t.Fatal("the hold ran out although an ask was answered")
	}
}

// An ask already under way when the agent stopped may have staged the tree
// before its last write: its answer does not end the hold.
func TestWipHoldForAskIgnoresAnAskBegunBeforeTheStop(t *testing.T) {
	h, wip, _, _, _, _, _, _ := seedWipSession(t)
	wip.started.Add(1) // an ask under way at the stop
	since := wip.started.Load()
	done := make(chan bool)
	go func() { done <- wip.holdForAsk(since, 10*time.Second) }()
	wip.served.Store(since) // ... and it is answered
	time.Sleep(150 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("the answer of an ask begun before the stop ended the hold")
	default:
	}
	postWip(t, h)
	if !<-done {
		t.Fatal("the hold ran out although a later ask was answered")
	}
}

// An ask that failed before the end push's baseline counts for nothing: one
// served ask after the baseline ends the hold. Counting served answers
// against asks begun, the failed ask would keep every later hold waiting
// to its bound.
func TestWipHoldForAskEndsAfterAFailedAskBeforeTheBaseline(t *testing.T) {
	h, wip, dir, _, _, _, _, _ := seedWipSession(t)
	good := wip.repoDir
	bad := filepath.Join(filepath.Dir(dir), "notarepo")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	wip.repoDir = bad
	if code, _, _ := postWip(t, h); code != http.StatusInternalServerError {
		t.Fatalf("the failing ask answered %d, want 500", code)
	}
	wip.repoDir = good
	since := wip.started.Load()
	done := make(chan bool)
	go func() { done <- wip.holdForAsk(since, 10*time.Second) }()
	postWip(t, h)
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("the hold ran out although the ask after the baseline shipped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hold still waits after the ask after the baseline shipped")
	}
}

// The hold is 40 s, or after a SIGTERM the grace left (60 s from the
// signal) less a 5 s margin: 10 s after the signal 45 s are left, capped at
// 40; 30 s after it 25 s; 58 s after it nothing.
func TestHoldForIsBoundedByTheGraceLeft(t *testing.T) {
	signal := time.Unix(1000, 0)
	for after, want := range map[time.Duration]time.Duration{10 * time.Second: 40 * time.Second, 30 * time.Second: 25 * time.Second, 58 * time.Second: 0} {
		if got := holdFor(signal, signal.Add(after)); got != want {
			t.Errorf("hold %s after the signal = %s, want %s", after, got, want)
		}
	}
	if got := holdFor(time.Time{}, signal); got != overBoundHold {
		t.Errorf("hold with no stop = %s, want %s", got, overBoundHold)
	}
}

// An ask that failed (here the work tree is no repository) does not end the
// hold: factoryd asks again, and the answer that ships the work does.
func TestWipHoldForAskSurvivesAFailedAnswer(t *testing.T) {
	h, wip, dir, _, _, _, _, _ := seedWipSession(t)
	good := wip.repoDir
	bad := filepath.Join(filepath.Dir(dir), "notarepo")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	wip.repoDir = bad
	since := wip.started.Load()
	done := make(chan bool)
	go func() { done <- wip.holdForAsk(since, 10*time.Second) }()
	if code, _, _ := postWip(t, h); code != http.StatusInternalServerError {
		t.Fatalf("the failing ask answered %d, want 500", code)
	}
	time.Sleep(150 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("a failed answer ended the hold")
	default:
	}
	wip.repoDir = good
	postWip(t, h)
	if !<-done {
		t.Fatal("the hold ran out although a later answer shipped")
	}
}
