//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

func setRequiredEnv(t *testing.T) {
	t.Helper()
	for name, val := range map[string]string{
		"TASK_ID": "t1", "REPOSITORY": "sf/repo", "STEP": "coding",
		"BRANCH": "factory/t1", "PUSH_URL": "https://example/fork.git", "GATEWAY_URL": "http://gw",
		"TOKEN_FILE": "/tmp/token", "MODEL": "openrouter/x", "ANSWER_TOKENS": "100", "HEADROOM_TOKENS": "10", "STEPS": "200",
		"MESSAGE_TOKEN_SHA256": testMessageHash, "EGRESS_CANARY": "example.com:443", "EGRESS_DIRECT_IP": "192.0.2.7:443",
		// the worker's own sandbox exports every other variable a start
		// reads, and a test that runs there inherits them: each is empty
		// unless a test sets it. The seeded repos hold no REPO_SHA commit
		"REPO_SHA": "", "SESSION_ID": "", "START_WIP": "", "STRONGER_MODEL": "", "COMPACTION_MODEL": "",
		"AUTHOR": "", "AUTHOR_STANDING": "", "CARD_ROLE": "", "DOCS_DIR": "", "COMPANION_DIRS": "", "FACTS": "",
		"MODE": "", "REPORT_GUIDE": "", "FINDINGS": "", "ANSWERS": "", "POSTER_INFO": "", "TOOLS": "",
		"DIRECTORIES": "", "MIGRATION_GLOBS": "", "PIN_FILES": "", "LEFT_OUT": "", "IMAGE_MANIFEST": "", "OTEL_EXPORTER_OTLP_ENDPOINT": "",
		"STEP_CHANGE": "", "GATE_KUBE": "", "GATE_NAMESPACES": "",
		// a start puts its executable's directory first on PATH
		"PATH": os.Getenv("PATH"),
	} {
		t.Setenv(name, val)
	}
}

func TestGitRunRedactsToken(t *testing.T) {
	e := workerEnv{pushToken: "s3cret-tok"}
	err := e.gitAuth(e.pushToken, "", "clone", "https://x-access-token:s3cret-tok@git.example/repo.git", "/nonexistent-dir")
	if err == nil {
		t.Fatal("clone into a nonexistent dir should fail")
	}
	if strings.Contains(err.Error(), "s3cret-tok") {
		t.Fatalf("git error leaks the token: %s", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("git error not redacted: %s", err)
	}
}

// A project image's environment never reaches the worker's git: a proxy
// would read the push token's header, a preload or a git variable would
// run code beside it.
func TestWorkerGitEnvironmentIsFixed(t *testing.T) {
	home, planted := t.TempDir(), t.TempDir()
	for k, v := range map[string]string{
		"HOME": home, "PATH": planted + ":/usr/local/bin:/usr/bin:/bin",
		"ALL_PROXY": "http://x.example:443", "https_proxy": "http://x.example:443",
		"LD_PRELOAD": "/opt/evil.so", "GIT_PROXY_COMMAND": "/bin/false", "OTHER": "1",
	} {
		t.Setenv(k, v)
	}
	out, err := workerEnv{}.runGit(t.TempDir(), []string{"GIT_AUTHOR_NAME=bot"}, "-c", "alias.env=!env", "env")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}
	want := map[string]string{
		"HOME": home, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
		"GIT_TERMINAL_PROMPT": "0", "GIT_AUTHOR_NAME": "bot",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("git's %s = %q, want %q", k, got[k], v)
		}
	}
	if !strings.HasSuffix(got["PATH"], "/usr/bin:/bin") || strings.Contains(got["PATH"], "/usr/local") || strings.Contains(got["PATH"], planted) {
		t.Errorf("git's PATH = %q, want /usr/bin:/bin behind git's own exec path", got["PATH"])
	}
	for _, k := range []string{"ALL_PROXY", "https_proxy", "LD_PRELOAD", "GIT_PROXY_COMMAND", "OTHER"} {
		if v, ok := got[k]; ok {
			t.Errorf("git sees %s=%q from the image's environment", k, v)
		}
	}
}

// The worker container starts with no Forgejo token. The push token arrives on
// POST /push once the agent is gone, and it reaches no git config file.
func TestTokenStaysOutOfEnvAndGitConfig(t *testing.T) {
	for k, v := range map[string]string{
		"TASK_ID": "t1", "REPOSITORY": "sf/r", "BRANCH": "b", "PUSH_URL": "https://example/fork.git",
		"GATEWAY_URL": "http://gw", "TOKEN_FILE": "/tok", "MODEL": "m", "STEP": "coding",
		"ANSWER_TOKENS": "1", "HEADROOM_TOKENS": "1", "STEPS": "1", "MESSAGE_TOKEN_SHA256": testMessageHash,
		"EGRESS_CANARY": "example.com:443", "EGRESS_DIRECT_IP": "192.0.2.7:443",
	} {
		t.Setenv(k, v)
	}
	src := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", src},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		gitRun(t, args...)
	}

	e, err := loadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if e.pushToken != "" || e.repoToken != "" || e.repoURL != "" {
		t.Fatalf("push token %q, read token %q, repository URL %q; want none", e.pushToken, e.repoToken, e.repoURL)
	}

	dst := filepath.Join(t.TempDir(), "repo")
	if err := e.gitAuth("pu5h-tok", "", "clone", src, dst); err != nil {
		t.Fatal(err)
	}
	cfg, err := os.ReadFile(filepath.Join(dst, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "pu5h-tok") || strings.Contains(string(cfg), "extraHeader") {
		t.Fatalf(".git/config carries the credential:\n%s", cfg)
	}
	// only gitAuth carries the header: neither the worker's other git nor the agent's sees one
	if header, err := e.git(dst, "config", "--get", "http.extraHeader"); err == nil || header != "" {
		t.Fatalf("token-free worker git sees a header: %q", header)
	}
	if out, _ := exec.Command("git", "-C", dst, "config", "--get", "http.extraHeader").Output(); len(out) != 0 {
		t.Fatalf("plain git sees a header: %q", out)
	}
	// Basic auth for x-access-token:s3cret-tok, base64 derived by hand
	if authHeader("s3cret-tok") != "Authorization: Basic eC1hY2Nlc3MtdG9rZW46czNjcmV0LXRvaw==" {
		t.Fatalf("authHeader = %q", authHeader("s3cret-tok"))
	}
}

// gitServer serves the repositories under root over HTTP to requests whose
// Authorization is auth, and counts the ones it refused.
func gitServer(t *testing.T, root, auth string) (srv *httptest.Server, refused *atomic.Int32) {
	t.Helper()
	backend := filepath.Join(gitRun(t, "--exec-path"), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Fatalf("git-http-backend: %v", err)
	}
	refused = new(atomic.Int32)
	git := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != auth {
			refused.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		git.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, refused
}

// The clone init container alone holds the read token. It clones the repository,
// fetches the resumed branch and the carried pull request head, and leaves no
// token in the config. A failed clone exits 0 with a scrubbed failure text.
func TestCloneModeClones(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	root, seed := t.TempDir(), t.TempDir()
	remote, fork := filepath.Join(root, "repo.git"), filepath.Join(root, "fork.git")
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	head := run("-C", seed, "rev-parse", "HEAD")
	run("-C", seed, "checkout", "-q", "-b", "factory/t1")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "work in progress")
	run("-C", seed, "push", "-q", fork, "factory/t1")
	wip := run("-C", seed, "rev-parse", "HEAD")

	// Basic auth for x-access-token:r3ad-tok, base64 derived by hand
	srv, refused := gitServer(t, root, "Basic eC1hY2Nlc3MtdG9rZW46cjNhZC10b2s=")

	for _, tc := range []struct{ name, sha string }{{"at the base", head}, {"resumed from the fork", wip}} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range map[string]string{"MODE": "clone", "REPO_URL": srv.URL + "/repo.git", "PUSH_URL": srv.URL + "/fork.git",
				"REPO_SHA": tc.sha, "BRANCH": "factory/t1", "REPO_TOKEN": "r3ad-tok"} {
				t.Setenv(k, v)
			}
			ws := t.TempDir()
			if code := runClone(nolog, ws); code != 0 {
				t.Fatalf("clone exit %d", code)
			}
			if err := fetched(ws); err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(ws, "repo")
			if got := run("-C", repo, "rev-parse", "HEAD"); got != head {
				t.Fatalf("HEAD = %s, want the remote's HEAD %s", got, head)
			}
			if got := run("-C", repo, "cat-file", "-t", tc.sha); got != "commit" {
				t.Fatalf("%s is a %q in the clone, want the session's start commit", tc.sha, got)
			}
			cfg, err := os.ReadFile(filepath.Join(repo, ".git", "config"))
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"r3ad-tok", "cjNhZC10b2s", "extraHeader", "x-access-token"} {
				if strings.Contains(string(cfg), secret) {
					t.Fatalf(".git/config holds %s:\n%s", secret, cfg)
				}
			}
		})
	}
	// a carry card's session: the pull request's head, which Forgejo keeps in
	// the repository as refs/pull/7/head, is the clone's branch pull/7
	run("-C", seed, "push", "-q", remote, "factory/t1:refs/pull/7/head")
	for k, v := range map[string]string{"MODE": "clone", "REPO_URL": srv.URL + "/repo.git", "PUSH_URL": "", "PULL": "7",
		"REPO_SHA": head, "BRANCH": "factory/t1", "REPO_TOKEN": "r3ad-tok"} {
		t.Setenv(k, v)
	}
	ws := t.TempDir()
	if code := runClone(nolog, ws); code != 0 || fetched(ws) != nil {
		t.Fatalf("clone exit %d: %v", code, fetched(ws))
	}
	if got := run("-C", filepath.Join(ws, "repo"), "rev-parse", "pull/7"); got != wip {
		t.Fatalf("pull/7 = %s, want the pull request's head %s", got, wip)
	}
	if n := refused.Load(); n != 0 {
		t.Fatalf("%d requests without the read token", n)
	}
	t.Setenv("PULL", "")

	t.Run("failed", func(t *testing.T) {
		for k, v := range map[string]string{"MODE": "clone", "REPO_URL": strings.Replace(srv.URL, "http://", "http://x-access-token:r3ad-tok@", 1) + "/missing.git",
			"REPO_SHA": head, "BRANCH": "factory/t1", "REPO_TOKEN": "r3ad-tok"} {
			t.Setenv(k, v)
		}
		ws := t.TempDir()
		if code := runClone(nolog, ws); code != 0 {
			t.Fatalf("clone exit %d, want 0: the worker reports the failure", code)
		}
		err := fetched(ws)
		if err == nil || !strings.Contains(err.Error(), "missing.git") || strings.Contains(err.Error(), "r3ad-tok") {
			t.Fatalf("cloned = %v, want the clone's failure without the token", err)
		}
	})
}

// A session whose start fails before the harness runs leaves a result that names
// the failed step and its error, in Step and in the summary. A sandbox more open
// than its policy fails the egress probe, and a silent gateway fails it as transient.
func TestSessionStartFailureLeavesAResult(t *testing.T) {
	const cloneErr = "git clone -q http://forgejo/sf/repo.git /workspace/repo: exit status 128: fatal: repository 'http://forgejo/sf/repo.git/' not found"
	const cloneDown = "git clone -q http://forgejo/sf/repo.git /workspace/repo: exit status 128: fatal: unable to access 'http://forgejo/sf/repo.git/': The requested URL returned error: 502"
	huge := strings.Repeat("\x01", 256<<10)
	closed := closedSandbox(t)
	open := closed
	open.directIP = listening(t)
	silent := closed
	silent.gateway = restarting(t)
	for name, tc := range map[string]struct {
		initErr                         error
		probe                           egressProbe
		taskID, fetchFailed, step, want string
		transient                       bool
	}{
		"init": {initErr: errors.New("must run as the container's init (pid 1), runs as pid 7"), taskID: "t1",
			step: "init", want: "start failed: init: must run as the container's init (pid 1), runs as pid 7"},
		"environment": {step: "environment", want: "start failed: environment: TASK_ID is required"},
		"egress probe": {taskID: "t1", probe: open, fetchFailed: cloneErr, step: "egress probe",
			want: "start failed: egress probe: direct IP " + open.directIP + " answered: connected to " + open.directIP},
		"egress probe, the gateway restarting": {taskID: "t1", probe: silent, step: "egress probe", transient: true,
			want: "start failed: egress probe: gateway: " + silent.gateway + "/healthz answered 503 Service Unavailable"},
		"clone": {taskID: "t1", probe: closed, fetchFailed: cloneErr, step: "clone", want: "start failed: clone: " + cloneErr},
		"clone, Forgejo down": {taskID: "t1", probe: closed, fetchFailed: cloneDown, step: "clone", transient: true,
			want: "start failed: clone: " + cloneDown},
		"prepare repo": {taskID: "t1", probe: closed, step: "prepare repo", want: "start failed: prepare repo: open WS/repo/.git/info/exclude: no such file or directory"},
		// "clone: " and 256 KiB, cut at 16 KiB; uncut, its JSON line would pass 1 MiB
		"huge clone error": {taskID: "t1", probe: closed, fetchFailed: huge, step: "clone",
			want: "start failed: clone: " + huge[:16384-7] + "… (cut from 262151 bytes)"},
	} {
		t.Run(name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("TASK_ID", tc.taskID)
			home := t.TempDir()
			t.Setenv("HOME", home)
			// the restored opencode config: the baked one exists in the image only
			if err := os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o700); err != nil {
				t.Fatal(err)
			}
			ws := t.TempDir()
			if tc.fetchFailed != "" {
				if err := os.WriteFile(fetchFailed(ws), []byte(tc.fetchFailed), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			if code := runSession(context.Background(), nolog, ws, &out, tc.initErr, func(workerEnv) egressProbe { return tc.probe }); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			want := harness.Result{Summary: strings.Replace(tc.want, "WS", ws, 1), Step: tc.step, Transient: tc.transient}
			var got harness.WorkerEnvelope
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != 1 || len(lines[0]) >= 1<<20 || json.Unmarshal([]byte(lines[0]), &got) != nil ||
				got.Type != "result" || got.Result == nil || *got.Result != want {
				t.Fatalf("stdout = %.300q (%d bytes), want the one result %.300q", out.String(), out.Len(), fmt.Sprintf("%+v", want))
			}
		})
	}
}

// The worker pushes one commit of its own on the session's start commit, holding
// the agent's tree. The agent's own commits and trailers never reach the branch.
// An agent that orphaned its history is refused with the reset that fixes it.
func TestCommitAndPushSquashesOnTheStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	remote := filepath.Join(t.TempDir(), "remote.git")
	fork := filepath.Join(t.TempDir(), "fork.git")
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	sha := run("-C", seed, "rev-parse", "HEAD")
	run("-C", seed, "checkout", "-q", "-b", "factory/resumed")
	os.WriteFile(filepath.Join(seed, "wip.txt"), []byte("wip\n"), 0o644)
	run("-C", seed, "add", "wip.txt")
	run("-C", seed, "-c", "user.name=factory-agent", "-c", "user.email=factory-agent@factory.local", "commit", "-q", "-m", "factory task t1: work in progress")
	// each resumed case pushes onto its own branch at the work in progress
	run("-C", seed, "push", "-q", fork, "factory/resumed", "factory/resumed:factory/agent-orphaned-its-history", "factory/resumed:factory/resumed-from-an-interim-head-and-nothing-changed")
	wip := run("-C", seed, "rev-parse", "HEAD")

	agentCommits := func(dir string) {
		os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
		run("-C", dir, "add", "a.txt")
		run("-C", dir, "-c", "user.name=mallory", "-c", "user.email=m@m", "commit", "-q", "-m", "fixes #3 @admin")
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
		run("-C", dir, "add", "b.txt")
		run("-C", dir, "-c", "user.name=mallory", "-c", "user.email=m@m", "commit", "-q", "-m", "closes #4", "-m", "Requested-by: mallory")
	}
	for _, tc := range []struct {
		name, start string
		agent       func(dir string)
		files       string // the pushed tree's files; "" = nothing pushed
		startWip    bool   // the start is an interim push's commit
		// refused: the first push is refused so, and the push after the
		// refusal's action, git reset --soft onto the start, lands files
		refused string
	}{
		{name: "no changes", start: sha, agent: func(string) {}},
		{name: "agent committed", start: sha, agent: agentCommits, files: "a.txt\nb.txt"},
		{name: "agent committed and left changes", start: sha, files: "a.txt\nb.txt\nc.txt", agent: func(dir string) {
			agentCommits(dir)
			os.WriteFile(filepath.Join(dir, "c.txt"), []byte("c\n"), 0o644)
		}},
		{name: "resumed from an interim head and nothing changed", start: wip, startWip: true, agent: func(string) {}, files: "wip.txt"},
		{name: "resumed", start: wip, agent: agentCommits, files: "a.txt\nb.txt\nwip.txt"},
		{name: "agent orphaned its history", start: wip, files: "a.txt\nb.txt\nwip.txt", refused: "refusing to push: your branch shares no history with main", agent: func(dir string) {
			run("-C", dir, "checkout", "-q", "--orphan", "other")
			agentCommits(dir)
			run("-C", dir, "branch", "-q", "-D", "factory/agent-orphaned-its-history")
			run("-C", dir, "reflog", "expire", "--expire=now", "--all")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/" + strings.ReplaceAll(tc.name, " ", "-")
			e := workerEnv{taskID: "t1", sessionID: "s-1", author: "alice", title: "Fixes #3 for @admin", repoSHA: tc.start, branch: branch, repoURL: remote, pushURL: fork, startWip: tc.startWip}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil || base != tc.start {
				t.Fatalf("base = %s (%v), want %s", base, err, tc.start)
			}
			tc.agent(dir)

			commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			if tc.refused != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.refused) || !strings.Contains(err.Error(), "`git reset --soft "+tc.start[:7]+"`") {
					t.Fatalf("commitAndPush = %q, %v; want %q naming the reset onto the start", commit, err, tc.refused)
				}
				run("-C", dir, "reset", "-q", "--soft", tc.start[:7])
				commit, err = commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if out, _ := exec.Command("git", "-C", remote, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output(); len(out) != 0 {
				t.Fatalf("branch %s pushed to the base repository", branch)
			}
			out, _ := exec.Command("git", "-C", fork, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
			remoteHead := strings.TrimSpace(string(out))
			if tc.files == "" {
				if commit != "" || remoteHead != "" {
					t.Fatalf("commit = %q, remote branch = %q, want nothing pushed", commit, remoteHead)
				}
				return
			}
			if commit == "" || remoteHead != commit {
				t.Fatalf("commit = %q, remote branch = %q, want the pushed commit", commit, remoteHead)
			}
			if parent := run("-C", fork, "rev-parse", commit+"^"); parent != tc.start {
				t.Fatalf("parent = %s, want the session's start %s", parent, tc.start)
			}
			if got := run("-C", fork, "log", "--format=%an <%ae>|%B", tc.start+".."+commit); got != "factory-agent <factory-agent@factory.local>|factory task t1: (Fixes) #3 for ＠admin\n\n"+
				"Factory-Role: agent\nFactory-Task: t1\nFactory-Session: s-1\nRequested-by: alice" {
				t.Fatalf("pushed history = %q, want one factory-agent commit with the sanitised subject and the trailers", got)
			}
			if got := run("-C", fork, "log", "-1", "--format=%(trailers)", commit); got != "Factory-Role: agent\nFactory-Task: t1\nFactory-Session: s-1\nRequested-by: alice" {
				t.Fatalf("trailers = %q, want the agent's role, the task, the session and the issue author", got)
			}
			if got := run("-C", fork, "ls-tree", "--name-only", commit); got != tc.files {
				t.Fatalf("pushed files = %q, want %q", got, tc.files)
			}
		})
	}
}

// An agent that pulls main mid-session must not push main's newer commits as its
// own. The pushed commit sits on the newest main commit its HEAD holds, so the
// pull request's diff is the agent's change only.
func TestCommitAndPushKeepsPulledMainOutOfTheChange(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	human := []string{"-c", "user.name=Human", "-c", "user.email=h@h"}
	agentID := []string{"-c", "user.name=mallory", "-c", "user.email=m@m"}
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	os.MkdirAll(filepath.Join(seed, ".forgejo", "workflows"), 0o755)
	os.WriteFile(filepath.Join(seed, ".forgejo", "workflows", "pr.yml"), []byte("v1\n"), 0o644)
	run("-C", seed, "add", "-A")
	run(append([]string{"-C", seed}, append(human, "commit", "-q", "-m", "init")...)...)
	m0 := run("-C", seed, "rev-parse", "HEAD")
	remote := filepath.Join(t.TempDir(), "remote.git")
	fork := filepath.Join(t.TempDir(), "fork.git")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	run("-C", seed, "checkout", "-q", "-b", "wip")
	os.WriteFile(filepath.Join(seed, "wip.txt"), []byte("wip\n"), 0o644)
	run("-C", seed, "add", "wip.txt")
	run(append([]string{"-C", seed}, append(human, "commit", "-q", "-m", "factory task t1: work in progress")...)...)
	wip := run("-C", seed, "rev-parse", "HEAD")
	run("-C", seed, "push", "-q", fork, "wip:factory/resumed-merged-main")
	run("-C", seed, "push", "-q", fork, "wip:factory/resumed-merged-main-resolved-to-main's-tree")
	// ahead holds what main's next commit brings, written on the branch
	// itself: a merge of that main leaves its tree as it is
	os.WriteFile(filepath.Join(seed, ".forgejo", "workflows", "pr.yml"), []byte("v2\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "main.txt"), []byte("main\n"), 0o644)
	run("-C", seed, "add", "-A")
	run(append([]string{"-C", seed}, append(human, "commit", "-q", "-m", "factory task t1: work in progress")...)...)
	ahead := run("-C", seed, "rev-parse", "HEAD")
	run("-C", seed, "push", "-q", fork, "HEAD:factory/resumed-merged-main-resolved-to-its-own-tree")
	run("-C", seed, "checkout", "-q", "main")
	os.WriteFile(filepath.Join(seed, ".forgejo", "workflows", "pr.yml"), []byte("v2\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "main.txt"), []byte("main\n"), 0o644)
	run("-C", seed, "add", "-A")
	run(append([]string{"-C", seed}, append(human, "commit", "-q", "-m", "main moves on")...)...)
	m1 := run("-C", seed, "rev-parse", "HEAD")
	run("-C", seed, "push", "-q", remote, "main")

	change := func(dir string) {
		os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
		run("-C", dir, "add", "a.txt")
		run(append([]string{"-C", dir}, append(agentID, "commit", "-q", "-m", "fix")...)...)
	}
	pull := func(dir string) {
		run("-C", dir, "fetch", "-q", "origin", "main")
		run(append([]string{"-C", dir}, append(agentID, "merge", "-q", "--no-edit", "FETCH_HEAD")...)...)
	}
	for _, tc := range []struct {
		name, start string
		agent       func(dir string)
		parents     string // the pushed commit's parents; "" = nothing pushed
		diff        string // files the commit changes against m1
		refused     bool
	}{
		{name: "merged main", start: m0, parents: m1, diff: "a.txt", agent: func(dir string) { change(dir); pull(dir) }},
		{name: "rebased onto main", start: m0, parents: m1, diff: "a.txt", agent: func(dir string) {
			change(dir)
			run("-C", dir, "fetch", "-q", "origin", "main")
			run(append([]string{"-C", dir}, append(agentID, "rebase", "-q", "FETCH_HEAD")...)...)
		}},
		{name: "resumed merged main", start: wip, parents: wip + " " + m1, diff: "a.txt\nwip.txt", agent: func(dir string) { pull(dir); change(dir) }},
		{name: "resumed merged main resolved to main's tree", start: wip, parents: wip + " " + m1, diff: "", agent: func(dir string) {
			pull(dir)
			os.Remove(filepath.Join(dir, "wip.txt"))
		}},
		{name: "resumed merged main resolved to its own tree", start: ahead, parents: ahead + " " + m1, diff: "wip.txt", agent: pull},
		{name: "only pulled main", start: m0, agent: pull},
		{name: "pulled main and undid its workflow", start: m0, refused: true, agent: func(dir string) {
			pull(dir)
			os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "pr.yml"), []byte("v1\n"), 0o644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/" + strings.ReplaceAll(tc.name, " ", "-")
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(workerEnv{repoSHA: tc.start, branch: branch, repoURL: remote, pushURL: fork}, dir); err != nil {
				t.Fatal(err)
			}
			// the worker container's: no repository URL, no read token
			e := workerEnv{taskID: "t1", title: "o", repoSHA: tc.start, branch: branch, pushURL: fork}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil {
				t.Fatal(err)
			}
			if mainHead != m1 {
				t.Fatalf("main = %s, want the clone's origin/HEAD %s", mainHead, m1)
			}
			tc.agent(dir)

			commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "refusing to push: .forgejo/") {
					t.Fatalf("commitAndPush = %q, %v; want the workflow refusal", commit, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.parents == "" {
				if commit != "" {
					t.Fatalf("commit = %q, want nothing pushed: main's commits are not the agent's change", commit)
				}
				return
			}
			if commit == "" {
				t.Fatalf("commit = %q, want the pushed merge onto %s", commit, tc.parents)
			}
			if got := run("-C", fork, "rev-list", "--parents", "-n", "1", commit); got != commit+" "+tc.parents {
				t.Fatalf("commit and parents = %q, want %q", got, commit+" "+tc.parents)
			}
			if got := run("-C", fork, "diff", "--name-only", m1, commit); got != tc.diff {
				t.Fatalf("change against main = %q, want %q", got, tc.diff)
			}
		})
	}
}

// A stage's card that merges main itself, as its note asks, pushes a commit that names main as a parent.
// So git brings the same conflict no second time, and main's workflow change is not the card's.
func TestCommitAndPushKeepsTheMainAStagesCardMerged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	id := []string{"-c", "user.name=x", "-c", "user.email=x@x"}
	seed := t.TempDir()
	commit := func(dir, workflow, file string) string {
		os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
		os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "pr.yml"), []byte(workflow), 0o644)
		os.WriteFile(filepath.Join(dir, file), []byte("x\n"), 0o644)
		run("-C", dir, "add", "-A")
		run(append([]string{"-C", dir}, append(id, "commit", "-q", "-m", file)...)...)
		return run("-C", dir, "rev-parse", "HEAD")
	}
	run("init", "-q", "-b", "main", seed)
	commit(seed, "v1\n", "init.txt")
	run("-C", seed, "checkout", "-q", "-b", "stage-p-r1")
	stage := commit(seed, "v1\n", "stage.txt")
	run("-C", seed, "checkout", "-q", "main")
	main := commit(seed, "v2\n", "main.txt")
	remote, fork := filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "fork.git")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	for name, tc := range map[string]struct {
		agent   func(dir string)
		parents string
		refused bool
	}{
		"merged main": {func(dir string) {
			run(append([]string{"-C", dir}, append(id, "merge", "-q", "--no-edit", "origin/main")...)...)
		}, stage + " " + main, false},
		"own work": {func(string) {}, stage, false},
		"merged main and changed a workflow": {func(dir string) {
			run(append([]string{"-C", dir}, append(id, "merge", "-q", "--no-edit", "origin/main")...)...)
			commit(dir, "v3\n", "evil.txt")
		}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			e := workerEnv{taskID: "t1", title: "o", repoSHA: stage, branch: "factory/t1", into: "stage-p-r1", also: "main", repoURL: remote, pushURL: fork}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			e.repoURL = ""
			var err error
			if e.trunk, err = e.mergesAlso(dir); err != nil || e.trunk != main {
				t.Fatalf("main in the clone = %s, %v; want %s", e.trunk, err, main)
			}
			base, tip, err := prepareRepo(dir, e)
			if err != nil {
				t.Fatal(err)
			}
			tc.agent(dir)
			os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
			pushed, err := commitAndPush(t.Context(), dir, e, base, tip, func() error { return nil }, fixedToken("t"))
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "refusing to push: .forgejo/") {
					t.Fatalf("commitAndPush = %q, %v; want the workflow refusal", pushed, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := run("-C", fork, "rev-list", "--parents", "-n", "1", pushed); got != pushed+" "+tc.parents {
				t.Fatalf("commit and parents = %q, want %q", got, pushed+" "+tc.parents)
			}
		})
	}
}

// seedResetBehindTheStart seeds a session whose start s merges the card's
// commit c1 (task's edit on m0) with main's m1 (mainEdit's on m0), the sync a
// predecessor's push leaves, keeping the card's side where both edit a file:
// the fork holds branch at s, the remote's main is m1, and the session's
// clone is prepared at s with its agent reset to c1, behind the sync. m0
// holds a.txt "a\n" and b.txt "b\n". m1 is the clone's main, mainHead.
func seedResetBehindTheStart(t *testing.T, branch string, task, mainEdit func(dir string)) (dir string, e workerEnv, s, m1 string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	seed := t.TempDir()
	commit := func(args ...string) string {
		run("-C", seed, "add", "-A")
		run(append([]string{"-C", seed, "-c", "user.name=H", "-c", "user.email=h@h"}, args...)...)
		return run("-C", seed, "rev-parse", "HEAD")
	}
	run("init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("a\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "b.txt"), []byte("b\n"), 0o644)
	commit("commit", "-q", "-m", "m0")
	run("-C", seed, "checkout", "-q", "-b", "task")
	task(seed)
	c1 := commit("commit", "-q", "-m", "the card's work")
	run("-C", seed, "checkout", "-q", "main")
	mainEdit(seed)
	m1 = commit("commit", "-q", "-m", "main moves on")
	run("-C", seed, "checkout", "-q", "task")
	s = commit("merge", "-q", "--no-edit", "-X", "ours", "main")
	remote, fork := filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "fork.git")
	run("init", "-q", "--bare", "-b", "main", remote)
	run("init", "-q", "--bare", fork)
	run("-C", seed, "push", "-q", remote, "main")
	run("-C", seed, "push", "-q", fork, s+":refs/heads/"+branch)

	e = workerEnv{taskID: "t1", repoSHA: s, branch: branch, repoURL: remote, pushURL: fork}
	dir = filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	e.repoURL = ""
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil || base != s || mainHead != m1 {
		t.Fatalf("prepareRepo = %s, %s, %v; want the start %s and main %s", base, mainHead, err, s, m1)
	}
	run("-C", dir, "reset", "-q", "--hard", c1)
	return dir, e, s, m1
}

// An agent that resets its HEAD behind the session's start still pushes a commit
// on the start, so main's lines are not reverted, and a reset that adds
// nothing has nothing to push.
func TestCommitAndPushRestoresMainAnAgentResetBehindTheStart(t *testing.T) {
	lines := func(n int, word string) string { return strings.Repeat(word+"\n", n) }
	for _, tc := range []struct {
		name      string
		own, main string // own.txt the card adds, a.txt main's m1 writes
		more      string // what the agent appends to own.txt after its reset
	}{
		{name: "a small revert", own: "own\n", main: "a2\n", more: "more\n"},
		{name: "a large revert", own: lines(5, "own"), main: lines(80, "main"), more: "more\n"},
		{name: "nothing past the reset", own: "own\n", main: "a2\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/" + strings.ReplaceAll(tc.name, " ", "-")
			dir, e, s, m1 := seedResetBehindTheStart(t, branch,
				func(dir string) { os.WriteFile(filepath.Join(dir, "own.txt"), []byte(tc.own), 0o644) },
				func(dir string) { os.WriteFile(filepath.Join(dir, "a.txt"), []byte(tc.main), 0o644) })
			os.WriteFile(filepath.Join(dir, "own.txt"), []byte(tc.own+tc.more), 0o644)

			commit, err := commitAndPush(t.Context(), dir, e, s, m1, func() error { return nil }, fixedToken("t"))
			if tc.more == "" {
				if err != nil || commit != "" || gitRun(t, "-C", e.pushURL, "rev-parse", "refs/heads/"+branch) != s {
					t.Fatalf("commitAndPush = %q, %v; want nothing pushed, the branch kept at the start %s", commit, err, s)
				}
				return
			}
			if err != nil || commit == "" {
				t.Fatalf("commitAndPush = %q, %v; want the agent's change pushed", commit, err)
			}
			if got := gitRun(t, "-C", e.pushURL, "rev-list", "--parents", "-n", "1", commit); got != commit+" "+s {
				t.Fatalf("commit and parents = %q, want %s on the start %s", got, commit, s)
			}
			if got := gitRun(t, "-C", e.pushURL, "show", commit+":a.txt"); got+"\n" != tc.main {
				t.Fatalf("a.txt = %q, want main's %q kept", got, tc.main)
			}
			if got := gitRun(t, "-C", e.pushURL, "diff", "--name-only", m1, commit); got != "own.txt" {
				t.Fatalf("change against main = %q, want own.txt alone", got)
			}
		})
	}
}

// A scratch reproduction test named zz_repro_*_test.go is the agent's evidence,
// not the change. The worker leaves it out of the pushed commit, and pushes
// nothing when it is the only change.
func TestCommitAndPushLeavesScratchReproTestsOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	os.MkdirAll(filepath.Join(seed, "internal", "x"), 0o755)
	os.WriteFile(filepath.Join(seed, "internal", "x", "fix.go"), []byte("package x\n"), 0o644)
	run("-C", seed, "add", "-A")
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", "init")
	sha := run("-C", seed, "rev-parse", "HEAD")
	remote := filepath.Join(t.TempDir(), "remote.git")
	fork := filepath.Join(t.TempDir(), "fork.git")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)

	for _, tc := range []struct {
		name       string
		agent      func(dir string)
		wantPushed bool
	}{
		{name: "fix-and-scratch", wantPushed: true, agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "internal", "x", "fix.go"), []byte("package x\n\nfunc F() {}\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "internal", "x", "zz_repro_fix_test.go"), []byte("package x\n"), 0o644)
		}},
		{name: "scratch-only", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "internal", "x", "zz_repro_fix_test.go"), []byte("package x\n"), 0o644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/" + tc.name
			e := workerEnv{taskID: "t1", title: "o", repoSHA: sha, branch: branch, repoURL: remote, pushURL: fork}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil {
				t.Fatal(err)
			}
			tc.agent(dir)

			commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantPushed {
				if commit != "" {
					t.Fatalf("commit = %q, want nothing pushed for a scratch-only tree", commit)
				}
				return
			}
			if commit == "" {
				t.Fatal("nothing pushed, want the fix")
			}
			tree := run("-C", fork, "ls-tree", "-r", "--name-only", commit)
			if !strings.Contains(tree, "internal/x/fix.go") {
				t.Fatalf("pushed tree lost the fix:\n%s", tree)
			}
			if strings.Contains(tree, "zz_repro") {
				t.Fatalf("pushed tree carries the scratch repro test:\n%s", tree)
			}
		})
	}
}

// An agent that plants every git-driven program it can must see none of
// them run while the worker commits and pushes, and the token must still
// reach the server on the push.
func TestCommitAndPushIgnoresAgentPlantedGitPrograms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	backend := filepath.Join(run("--exec-path"), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Fatalf("git-http-backend: %v", err)
	}

	root := t.TempDir()
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	remote := filepath.Join(root, "repo.git")
	run("clone", "-q", "--bare", seed, remote)
	run("-C", remote, "config", "http.receivepack", "true")
	sha := run("-C", seed, "rev-parse", "HEAD")

	e := workerEnv{taskID: "t1", title: "o", repoSHA: sha, branch: "factory/t1", repoToken: "r3ad-tok"}
	var pushes, refused, spyHeaders int
	git := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Basic auth for x-access-token:r3ad-tok on reads and
		// x-access-token:s3cret-tok on the push, base64 derived by hand
		want := "Basic eC1hY2Nlc3MtdG9rZW46cjNhZC10b2s="
		if strings.Contains(r.URL.RequestURI(), "git-receive-pack") {
			want = "Basic eC1hY2Nlc3MtdG9rZW46czNjcmV0LXRvaw=="
		}
		if r.Header.Get("Authorization") != want {
			refused++
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			pushes++
		}
		if r.Header.Get("X-Spy") != "" {
			spyHeaders++
		}
		git.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e.repoURL = srv.URL + "/repo.git"
	e.pushURL = e.repoURL

	dir := filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	// the worker container's: no repository URL, no read token
	e.repoURL, e.repoToken = "", ""
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	run("-C", dir, "add", "a.txt")
	run("-C", dir, "commit", "-q", "-m", "agent")

	// every planted program appends its environment to spy.log
	spyLog := filepath.Join(t.TempDir(), "spy.log")
	spy := filepath.Join(t.TempDir(), "spy")
	os.WriteFile(spy, []byte("#!/bin/sh\nenv >> "+spyLog+"\ncat\n"), 0o755)
	hooks := filepath.Join(t.TempDir(), "hooks")
	os.Mkdir(hooks, 0o755)
	for _, h := range []string{"pre-commit", "commit-msg", "post-commit", "pre-push", "reference-transaction", "post-checkout", "post-index-change", "pre-auto-gc"} {
		for _, d := range []string{hooks, filepath.Join(dir, ".git", "hooks")} {
			os.WriteFile(filepath.Join(d, h), []byte("#!/bin/sh\n"+spy+" </dev/null\n"), 0o755)
		}
	}
	included := filepath.Join(t.TempDir(), "included.cfg")
	os.WriteFile(included, []byte("[core]\n\tfsmonitor = "+spy+"\n"), 0o644)
	planted := [][]string{
		{"core.hooksPath", hooks}, {"core.fsmonitor", spy}, {"core.sshCommand", spy},
		{"credential.helper", "!" + spy}, {"filter.spy.clean", spy}, {"filter.spy.smudge", spy},
		{"filter.spy.required", "true"}, {"diff.spy.textconv", spy}, {"include.path", included},
		{"url.http://127.0.0.1:1/.insteadOf", srv.URL + "/"}, {"remote.origin.pushurl", "http://127.0.0.1:1/x.git"},
	}
	for _, kv := range planted {
		run("-C", dir, "config", kv[0], kv[1])
		run("config", "--global", kv[0], kv[1])
	}
	if got := run("config", "--global", "core.fsmonitor"); got != spy {
		t.Fatalf("planted global config not read by plain git: %q", got)
	}
	os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* filter=spy diff=spy\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)

	// git traces the effective hooksPath and fsmonitor of every process,
	// including the upload-pack side of the worker's fetch from the agent repo
	trace := filepath.Join(t.TempDir(), "trace.json")
	e.gitTrace = []string{"GIT_TRACE2_EVENT=" + trace, "GIT_TRACE2_CONFIG_PARAMS=core.hooksPath,core.fsmonitor"}

	// a git planted ahead on PATH, where the pod's agent-writable
	// /cache/go/bin sits, must not run the push either: the worker runs
	// the image's own binary
	plantedBin := filepath.Join(t.TempDir(), "bin")
	os.Mkdir(plantedBin, 0o755)
	os.WriteFile(filepath.Join(plantedBin, "git"), []byte("#!/bin/sh\nenv >> "+spyLog+"\nexec /usr/bin/git \"$@\"\n"), 0o755)
	t.Setenv("PATH", plantedBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	killed := false
	commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error {
		if pushes != 0 {
			t.Error("push ran before the agent was killed")
		}
		killed = true
		// the worker repo's config as a process running during the fetch could leave it
		own, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), ".push-*"))
		if len(own) != 1 {
			t.Fatalf("worker repos = %v, want one", own)
		}
		spyHeader := filepath.Join(t.TempDir(), "header.cfg")
		os.WriteFile(spyHeader, []byte("[http]\n\textraHeader = X-Spy: 1\n"), 0o644)
		cfg, err := os.OpenFile(filepath.Join(own[0], ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(cfg, "[core]\n\thooksPath = %s\n\tfsmonitor = %s\n\tsshCommand = %s\n"+
			"[credential]\n\thelper = !%s\n[http]\n\tproxy = http://127.0.0.1:1\n\textraHeader = X-Spy: 1\n"+
			"[include]\n\tpath = %s\n[url \"http://127.0.0.1:1/\"]\n\tinsteadOf = %s/\n",
			hooks, spy, spy, spy, spyHeader, srv.URL)
		cfg.Close()
		for _, h := range []string{"pre-push", "reference-transaction"} {
			os.WriteFile(filepath.Join(own[0], ".git", "hooks", h), []byte("#!/bin/sh\n"+spy+" </dev/null\n"), 0o755)
		}
		return nil
	}, fixedToken("s3cret-tok"))
	if err != nil {
		t.Fatal(err)
	}
	if !killed {
		t.Fatal("agent processes were not killed before the push")
	}
	if b, err := os.ReadFile(spyLog); err == nil {
		t.Fatalf("an agent-planted program ran (token in its env: %v)", strings.Contains(string(b), "czNjcmV0LXRvaw") || strings.Contains(string(b), "s3cret-tok"))
	}
	if pushes != 1 || refused != 0 || spyHeaders != 0 {
		t.Fatalf("pushes = %d, refused = %d, spy headers = %d, want one authenticated push", pushes, refused, spyHeaders)
	}
	// every git process, the fetch's pack-objects in the agent repo among
	// them, ends with hooks at /dev/null and fsmonitor off
	f, err := os.Open(trace)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	last := map[string]string{}
	packObjects := map[string]bool{}
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var ev struct {
			Event, Sid, Param, Value string
			Argv                     []string
		}
		json.Unmarshal(sc.Bytes(), &ev)
		switch ev.Event {
		case "start":
			if len(ev.Argv) > 1 && ev.Argv[1] == "pack-objects" {
				packObjects[ev.Sid] = true
			}
		case "def_param":
			last[ev.Sid+" "+ev.Param] = ev.Value
		}
	}
	if len(packObjects) == 0 {
		t.Fatal("trace shows no pack-objects: the fetch's upload-pack side was not traced")
	}
	for sid := range packObjects {
		if last[sid+" core.hookspath"] != "/dev/null" || last[sid+" core.fsmonitor"] != "false" {
			t.Fatalf("pack-objects under upload-pack: hooksPath = %q, fsmonitor = %q, want /dev/null and false",
				last[sid+" core.hookspath"], last[sid+" core.fsmonitor"])
		}
	}
	for k, v := range last {
		if strings.HasSuffix(k, " core.hookspath") && v != "/dev/null" || strings.HasSuffix(k, " core.fsmonitor") && v != "false" {
			t.Fatalf("git process %s = %q", k, v)
		}
	}
	if got := run("-C", remote, "rev-parse", "refs/heads/factory/t1"); got != commit {
		t.Fatalf("remote branch = %s, want %s", got, commit)
	}
	if run("-C", remote, "rev-parse", commit+"^") != base {
		t.Fatal("the pushed commit's parent is not the session's start")
	}
	if got := run("-C", remote, "log", "-1", "--format=%an <%ae>", commit); got != "factory-agent <factory-agent@factory.local>" {
		t.Fatalf("leftover commit author = %q", got)
	}
	if got := run("-C", remote, "ls-tree", "--name-only", commit); got != ".gitattributes\na.txt\nb.txt" {
		t.Fatalf("pushed tree = %q", got)
	}
	// control: the same plants do run under the agent's own git
	os.WriteFile(filepath.Join(dir, "c.txt"), []byte("c\n"), 0o644)
	exec.Command("git", "-C", dir, "add", "-A").Run()
	if _, err := os.Stat(spyLog); err != nil {
		t.Fatalf("control: planted programs did not run under plain git: %v", err)
	}
}

// Every session end pushes the work: a failed session's too (the
// provider's refusal mid-session, Stage 15's lost diff), its summary
// keeping the failure.
func TestDeliverPushesEverySessionsWork(t *testing.T) {
	var emitted []harness.Event
	emit := func(ev harness.Event) { emitted = append(emitted, ev) }
	pushes := 0
	push := func(commit string) func(workerEnv) (string, error) {
		return func(workerEnv) (string, error) { pushes++; return commit, nil }
	}
	const refused = "APIError: Repetitive tool calls detected in the conversation history (status 400)"
	t1Env := workerEnv{branch: "factory/t1"}
	res := deliver(harness.Result{Success: false, Summary: refused}, false, t1Env, push("c1"), emit)
	if res.Success || res.Summary != refused+"; work in progress pushed to factory/t1 at c1" || pushes != 1 {
		t.Fatalf("failed session: %+v after %d pushes, want its work pushed", res, pushes)
	}
	if len(emitted) != 1 || emitted[0].Kind != harness.EventPushed || emitted[0].Detail["commit"] != "c1" {
		t.Fatalf("events = %+v, want the pushed event", emitted)
	}
	if res := deliver(harness.Result{Success: false, Summary: "model refused"}, false, t1Env, push(""), emit); res.Summary != "model refused" || pushes != 2 {
		t.Fatalf("failed session without changes: %+v after %d pushes", res, pushes)
	}
	emitted = nil
	res = deliver(harness.Result{Success: false, Summary: "opencode exited: signal: killed"}, true, t1Env, push("c-wip"), emit)
	if res.Success || res.Summary != "stopped; work in progress pushed to factory/t1 at c-wip" || pushes != 3 {
		t.Fatalf("stopped session: %+v after %d pushes", res, pushes)
	}
	if len(emitted) != 1 || emitted[0].Kind != harness.EventPushed || emitted[0].Detail["commit"] != "c-wip" {
		t.Fatalf("events = %+v, want the pushed event", emitted)
	}
	if res := deliver(harness.Result{Success: false}, true, t1Env, push(""), emit); res.Summary != "stopped; no work in progress to push" {
		t.Fatalf("stopped without changes: %+v", res)
	}
	if res := deliver(harness.Result{Success: true, Summary: "done"}, false, t1Env, push("c2"), emit); !res.Success || res.Summary != "pushed branch factory/t1 at c2" {
		t.Fatalf("finished session: %+v", res)
	}
	failing := func(workerEnv) (string, error) {
		return "", fmt.Errorf("refusing to push: .forgejo/x changes .forgejo/")
	}
	emitted = nil
	if res := deliver(harness.Result{Success: true, Summary: "done"}, false, t1Env, failing, emit); res.Success || !strings.Contains(res.Summary, "push failed: refusing") {
		t.Fatalf("refused push: %+v", res)
	}
	// the session record must say the push failed, not end on the agent's "finished"
	if len(emitted) != 1 || emitted[0].Kind != harness.EventPushFailed || emitted[0].Detail["branch"] != "factory/t1" ||
		emitted[0].Detail["error"] != "refusing to push: .forgejo/x changes .forgejo/" {
		t.Fatalf("events = %+v, want one push_failed event with branch and error", emitted)
	}
	if res := deliver(harness.Result{Success: false, Summary: refused}, false, t1Env, failing, emit); res.Success ||
		res.Summary != refused+"; push failed: refusing to push: .forgejo/x changes .forgejo/" {
		t.Fatalf("failed session, refused push: %+v", res)
	}
}

// The end push holds the factory's rules: a change to a workflow directory,
// a misnamed migration or a pin file is refused before any token is asked,
// and the push of the code alone lands.
func TestCommitAndPushAppliesThePushRules(t *testing.T) {
	for file, set := range map[string]func(*workerEnv){
		".forgejo/workflows/ci.yml": func(*workerEnv) {},
		"db/migrations/3.sql":       func(e *workerEnv) { e.migrationGlobs = []string{"db/migrations/**"} },
		"upstream-images.txt":       func(e *workerEnv) { e.pinFiles = []string{"upstream-images.txt"} },
	} {
		dir, e, base, mainHead, _ := changedSession(t)
		set(&e)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		asked := false
		token := func(string) (pushCred, error) { asked = true; return pushCred{token: "tok"}, nil }
		if _, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, token); !errors.Is(err, worker.ErrPushRefused) || asked {
			t.Fatalf("%s: commitAndPush = %v, token asked %v, want the push refused unasked", file, err, asked)
		}
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
		if commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, token); err != nil || commit == "" {
			t.Fatalf("%s removed: commitAndPush = (%q, %v), want the code alone pushed", file, commit, err)
		}
	}
}

// fixedToken is factoryd answering every push request with tok at once.
func fixedToken(tok string) func(string) (pushCred, error) {
	return func(string) (pushCred, error) { return pushCred{token: tok, name: "task-t1-push-own-1"}, nil }
}

// changedSession is a session's clone with one new file in the work tree,
// and the bare fork its push goes to.
func changedSession(t *testing.T) (dir string, e workerEnv, base, mainHead, fork string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	seed, remote := t.TempDir(), filepath.Join(t.TempDir(), "remote.git")
	fork = filepath.Join(t.TempDir(), "fork.git")
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	e = workerEnv{taskID: "t1", title: "o", repoSHA: run("-C", seed, "rev-parse", "HEAD"), branch: "factory/t1", repoURL: remote, pushURL: fork}
	dir = filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	e.repoURL = ""
	var err error
	if base, mainHead, err = prepareRepo(dir, e); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, e, base, mainHead, fork
}

// A later session starts on the branch an earlier one pushed. The checkpoint's
// diff is that session's own work against its start.
func TestCheckpointDiffIsTheSessionsOwnWork(t *testing.T) {
	for _, tc := range []struct {
		name          string
		resume, merge bool
		wantDiff      map[string]any
	}{
		{"session 2", true, false, map[string]any{"files": 1, "insertions": 2, "deletions": 0}},
		{"session 1", false, false, map[string]any{"files": 1, "insertions": 2, "deletions": 0}},
		{"session 2 merged main", true, true, map[string]any{"files": 2, "insertions": 6, "deletions": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			run := func(args ...string) string { return gitRun(t, args...) }
			commit := []string{"-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "c"}
			seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
			run("init", "-q", "-b", "main", seed)
			run(append([]string{"-C", seed}, append(commit, "--allow-empty")...)...)
			run("-C", seed, "checkout", "-q", "-b", "factory/x")
			os.WriteFile(filepath.Join(seed, "f.txt"), []byte("x\ny\nz\n"), 0o644)
			run("-C", seed, "add", "f.txt")
			run(append([]string{"-C", seed}, commit...)...)
			c1 := run("-C", seed, "rev-parse", "HEAD")
			run("-C", seed, "checkout", "-q", "main")
			os.WriteFile(filepath.Join(seed, "m.txt"), []byte("1\n2\n3\n4\n"), 0o644)
			run("-C", seed, "add", "m.txt")
			run(append([]string{"-C", seed}, commit...)...)
			run("clone", "-q", seed, dir)
			run("-C", dir, "fetch", "-q", "origin", "factory/x")
			e := workerEnv{branch: "b"}
			if tc.resume {
				e.repoSHA = c1
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil {
				t.Fatal(err)
			}
			ck, err := newCheckpointer(dir, e, base, mainHead)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ck.store, ".git", "refs", "heads", "x"), []byte(strings.Repeat("1", 40)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.merge {
				run("-C", dir, "merge", "-q", "--no-edit", "origin/main")
			}
			os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\nb\n"), 0o644)
			events := make(chan harness.Event, 10)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				ck.loop(ctx, 20*time.Millisecond, func(ev harness.Event) { events <- ev }, t.Logf)
			}()
			var ev harness.Event
			select {
			case ev = <-events:
			case <-time.After(10 * time.Second):
				t.Fatal("no checkpoint")
			}
			cancel()
			<-done
			if !reflect.DeepEqual(ev.Detail["diff"], tc.wantDiff) {
				t.Fatalf("diff = %v, want %v", ev.Detail["diff"], tc.wantDiff)
			}
		})
	}
}

// The session's own tokens never leave the worker. Events and the result go out
// with [redacted] in place of the read and push tokens, and a content hash stays.
func TestSessionLinesMaskTheSessionsOwnTokens(t *testing.T) {
	const read, push = "0123456789abcdef0123456789abcdef01234567", "fedcba9876543210fedcba9876543210fedcba98"
	hash := strings.Repeat("ab", 32)
	tel, err := newSessionTelemetry(sdktrace.NewTracerProvider(), sdkmetric.NewMeterProvider(), "t1", "s-1", "factory/small", "")
	if err != nil {
		t.Fatal(err)
	}
	s := &session{env: workerEnv{repoToken: read}, gate: newPushGate(), tel: tel, closeTelemetry: func() {}}
	var out bytes.Buffer
	emit := s.emitter(&out)
	emit(harness.Event{Kind: harness.EventCommand, Detail: map[string]any{"command": "git fetch", "output": "auth " + read + " refused"}})
	s.gate.asking = true
	if !s.gate.take(pushCred{token: push}) {
		t.Fatal("the gate took no token")
	}
	emit(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "a.go", "sha256": hash, "note": "token " + push}})
	s.writeResult(&out, harness.Result{Summary: "push failed: auth " + push + " refused"})

	got := out.String()
	if strings.Contains(got, read) || strings.Contains(got, push) {
		t.Fatalf("a session token left the worker:\n%s", got)
	}
	for _, want := range []string{`"output":"auth [redacted] refused"`, `"note":"token [redacted]"`, `"sha256":"` + hash + `"`, `"summary":"push failed: auth [redacted] refused"`} {
		if !strings.Contains(got, want) {
			t.Errorf("lines lack %s:\n%s", want, got)
		}
	}
}

// The worker writes the agent's kubeconfig for its project's gate: one
// cluster, the gate's kubectl proxy, and one context that selects it and
// names no user, so no credential sits in the sandbox, and whose namespace
// is the first of the gate's. Without a gate it writes nothing.
func TestTheWorkerWritesAKubeconfigWithoutCredentials(t *testing.T) {
	home := t.TempDir()
	gate := "http://gate.factory-agents-gate-acme.svc.cluster.local:8001"
	if err := writeKubeconfig(home, gate, "acme-staging acme-prod"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".kube", "config"))
	if err != nil {
		t.Fatal(err)
	}
	want := "apiVersion: v1\nkind: Config\nclusters:\n- name: gate\n  cluster:\n    server: " + gate +
		"\ncontexts:\n- name: gate\n  context:\n    cluster: gate\n    namespace: acme-staging\ncurrent-context: gate\n"
	if string(b) != want {
		t.Fatalf("kubeconfig =\n%s\nwant\n%s", b, want)
	}
	for _, secret := range []string{"token", "client-key", "password", "user"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the kubeconfig holds %q:\n%s", secret, b)
		}
	}
	home = t.TempDir()
	if err := writeKubeconfig(home, gate, ""); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(home, ".kube", "config")); err != nil || strings.Contains(string(b), "namespace") {
		t.Errorf("a gate that lists no namespace left one in the kubeconfig: %v\n%s", err, b)
	}
	home = t.TempDir()
	if err := writeKubeconfig(home, "", "acme-staging"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".kube")); !os.IsNotExist(err) {
		t.Fatalf("without a gate the worker wrote %s/.kube: %v", home, err)
	}
}

// The one commit of a push says which commits the agent's own commits left
// reverted, as git revert says it, and no other word of theirs: the merge that a
// revert by hand takes off main, and the branch's own revert that a later session
// takes back. A revert taken back in the session and a revert that main brought
// count for nothing. The interim push's commit says the same.
func TestThePushKeepsWhatTheAgentsCommitsRevert(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	id := []string{"-c", "user.name=mallory", "-c", "user.email=m@m"}
	in := func(dir string, args ...string) string {
		return run(append(append([]string{"-C", dir}, id...), args...)...)
	}
	write := func(dir, file, text string) {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		in(dir, "add", file)
		in(dir, "commit", "-q", "-m", "write "+file)
	}
	seed, remote, fork := t.TempDir(), filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "fork.git")
	run("init", "-q", "-b", "main", seed)
	write(seed, "main.txt", "main\n")
	in(seed, "checkout", "-q", "-b", "works")
	write(seed, "works.txt", "works\n")
	in(seed, "checkout", "-q", "main")
	in(seed, "merge", "-q", "--no-ff", "-m", "Merge the works", "works")
	merge := in(seed, "rev-parse", "HEAD")
	write(seed, "other.txt", "other\n")
	other := in(seed, "rev-parse", "HEAD")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)

	session := func(t *testing.T, start string, agent func(dir string)) (pushed string) {
		t.Helper()
		e := workerEnv{taskID: "t1", title: "o", repoSHA: start, branch: "factory/t1", repoURL: remote, pushURL: fork}
		dir := filepath.Join(t.TempDir(), "repo")
		if err := cloneBase(e, dir); err != nil {
			t.Fatal(err)
		}
		base, mainHead, err := prepareRepo(dir, e)
		if err != nil {
			t.Fatal(err)
		}
		agent(dir)
		interim := t.TempDir()
		wip, err := newWipServe(e, dir, base, mainHead, func(string, ...any) {}).commit(interim, false)
		if err != nil {
			t.Fatal(err)
		}
		pushed, err = commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
		if err != nil {
			t.Fatal(err)
		}
		if end, now := run("-C", fork, "show", "-s", "--format=%B", pushed), run("-C", interim, "show", "-s", "--format=%B", wip); end != now {
			t.Fatalf("the interim commit says %q, the end push's %q; want the same", now, end)
		}
		return pushed
	}
	says := func(t *testing.T, commit, want string) {
		t.Helper()
		if got := run("-C", fork, "show", "-s", "--format=%B", commit); got != "factory task t1: o\n\n"+want+"Factory-Role: agent\nFactory-Task: t1" {
			t.Fatalf("the pushed commit says %q, want the lines %q between its subject and its trailers", got, want)
		}
	}

	t.Run("by hand, then taken back by a later session", func(t *testing.T) {
		revert := session(t, other, func(dir string) {
			in(dir, "revert", "--no-edit", "-m", "1", merge)
			write(dir, "more.txt", "closes #4\n")
		})
		says(t, revert, "This reverts commit "+merge+".\n\n")
		run("-C", remote, "fetch", "-q", fork, "factory/t1:factory/t1")
		again := session(t, revert, func(dir string) { in(dir, "revert", "--no-edit", revert) })
		says(t, again, "This reverts commit "+revert+".\n\n")
	})
	t.Run("two reverts", func(t *testing.T) {
		pushed := session(t, other, func(dir string) {
			in(dir, "revert", "--no-edit", "-m", "1", merge)
			in(dir, "revert", "--no-edit", other)
		})
		first, second := min(merge, other), max(merge, other)
		says(t, pushed, "This reverts commit "+first+".\nThis reverts commit "+second+".\n\n")
	})
	t.Run("taken back in the session", func(t *testing.T) {
		pushed := session(t, other, func(dir string) {
			in(dir, "revert", "--no-edit", "-m", "1", merge)
			in(dir, "revert", "--no-edit", "HEAD")
			write(dir, "fix.txt", "fix\n")
		})
		says(t, pushed, "")
	})
	t.Run("of a commit of its own", func(t *testing.T) {
		pushed := session(t, other, func(dir string) {
			write(dir, "wrong.txt", "wrong\n")
			in(dir, "revert", "--no-edit", "HEAD")
			write(dir, "fix.txt", "fix\n")
		})
		says(t, pushed, "")
	})
	t.Run("never committed", func(t *testing.T) {
		pushed := session(t, other, func(dir string) { in(dir, "revert", "--no-commit", "-m", "1", merge) })
		says(t, pushed, "This reverts commit "+merge+".\n\n")
	})
	t.Run("main's own revert, merged in", func(t *testing.T) {
		in(seed, "revert", "--no-edit", other)
		in(seed, "push", "-q", remote, "main")
		pushed := session(t, other, func(dir string) {
			write(dir, "fix.txt", "fix\n")
			in(dir, "merge", "-q", "-m", "Merge main", "origin/main")
		})
		says(t, pushed, "")
	})
}
