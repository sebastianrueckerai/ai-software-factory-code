package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.temporal.io/sdk/testsuite"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// wipGit is the git the push rules' tests run: plain git under the
// test's environment, stdout alone on success.
type wipGit struct{}

func (wipGit) Git(dir string, args ...string) (string, error) {
	return wipGitRun(dir, nil, args...)
}

func (wipGit) RunGit(dir string, env []string, args ...string) (string, error) {
	return wipGitRun(dir, env, args...)
}

func wipGitRun(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...) // #nosec G204 -- the test's own fixed git subcommands
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append([]string{
		"PATH=/usr/bin:/bin",
		"HOME=" + os.Getenv("HOME"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// wipRun seeds git for the rules' tests and fails the test on any error.
func wipRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ruleIdentity is the commit identity the tests' merge commits carry.
var ruleIdentity = []string{
	"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
	"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test",
}

// wipCommit commits the work tree of dir as one commit and answers its
// id.
func wipCommit(t *testing.T, dir, message string) string {
	t.Helper()
	wipRun(t, "-C", dir, "add", "-A")
	wipRun(t, "-C", dir, "-c", "user.name=test", "-c", "user.email=test@test", "commit", "-q", "-m", message)
	return wipRun(t, "-C", dir, "rev-parse", "HEAD")
}

// The workflow-directory rule refuses a push whose .forgejo/ tree differs from the base's.
// The sentence names the directory and the action. A case variant counts as the directory.
// wipServe is the pod's half of the interim push for the tests: it
// answers POST /wip as the worker does — one WIP commit of the worker's
// own shape on the session's start, built in the seed repo by the next
// queued edit, shipped as a real bundle with the commit named in the
// Wip-Commit header — POST /message as the message endpoint does, and
// every other route with status. wipStatus answers /wip with that status
// instead, and hang holds each /wip ask. It records each ask's bearer and
// time, each answer's commit, the task branch's tip as each ask arrived, the
// text of each /message, and the first error a shipped answer met; order
// notes each /wip ask, /message and check-in conversation call as they
// arrive, so a test can pin their interleaving. ship, when set, replaces
// the WIP commit and bundle the fake would build: it answers the commit
// to name in the Wip-Commit header and the body to answer with, so a
// test can ship a commit that does not descend from the start, a forged
// author and message, or a body that is no bundle.
type wipServe struct {
	mu        sync.Mutex
	status    int
	wipStatus int
	wipBody   string
	msgBody   string
	redirect  string
	hang      time.Duration
	// base is the session's start, seed the work repo the WIP commits
	// are built in, fork the bare fork the interim pushes land on, and
	// dir where the bundles are written
	base, seed, fork, dir  string
	edits                  []func(dir string)
	wipAuth, commits, tips []string
	asked                  []time.Time
	msgs                   []string
	err                    error
	order                  *wipOrder
	ship                   func(i int, tree string) (string, []byte, error)
	// hub answers the task branch's head on the Forgejo API
	hub *forgejoHub
	// arrived counts the /wip asks as they arrive. hold, when set, sees each
	// before the fake's lock, with the ask's number: it may block the ask,
	// and a status it answers replaces the ask's answer
	arrived atomic.Int32
	hold    func(i int) int
	// ended: the agent's run is over, and the ask a commit starts is held
	// back, as the worker holds it
	ended bool
	// after, when set, sees each shipped WIP's number once it is staged,
	// outside the fake's lock and before its answer goes out: it may block
	// the answer
	after func(i int)
}

func (s *wipServe) start(t *testing.T, r *Runner) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		held := 0
		if req.URL.Path == "/wip" {
			if i := int(s.arrived.Add(1) - 1); s.hold != nil {
				held = s.hold(i)
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if req.URL.Path == "/message" {
			var in struct {
				Text string `json:"text"`
			}
			b, _ := io.ReadAll(req.Body)
			json.Unmarshal(b, &in)
			s.msgs = append(s.msgs, in.Text)
			if s.order != nil {
				s.order.add("message")
			}
			w.WriteHeader(s.status)
			io.WriteString(w, s.msgBody)
			return
		}
		if req.URL.Path != "/wip" {
			if req.URL.Path == "/push" && s.order != nil {
				s.order.add("push")
			}
			w.WriteHeader(s.status)
			return
		}
		if s.order != nil {
			s.order.add("wip")
		}
		s.wipAuth = append(s.wipAuth, req.Header.Get("Authorization"))
		s.asked = append(s.asked, time.Now())
		if held != 0 {
			w.WriteHeader(held)
			io.WriteString(w, "held back")
			return
		}
		if s.ended && req.URL.RawQuery == WipOnCommit {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "the agent's run is over: the end push takes its work")
			return
		}
		if s.hang > 0 {
			time.Sleep(s.hang)
		}
		if s.redirect != "" {
			http.Redirect(w, req, s.redirect, http.StatusFound)
			return
		}
		if s.wipStatus != 0 {
			w.WriteHeader(s.wipStatus)
			io.WriteString(w, s.wipBody)
			return
		}
		i := len(s.commits)
		if i >= len(s.edits) {
			w.WriteHeader(http.StatusNoContent) // the tree equals the start's
			return
		}
		// the task branch's tip as this ask arrives: the pushes before it
		// have landed
		tip, err := wipGitRun(s.fork, nil, "rev-parse", "--verify", "--quiet", "refs/heads/factory/t2")
		if err != nil {
			tip = ""
		}
		s.tips = append(s.tips, strings.TrimSpace(tip))
		s.edits[i](s.seed)
		if _, err := wipGitRun(s.seed, nil, "add", "-A"); s.err == nil {
			s.err = err
		}
		tree, err := wipGitRun(s.seed, nil, "write-tree")
		if s.err == nil {
			s.err = err
		}
		commit, body := "", []byte(nil)
		if s.ship != nil {
			commit, body, err = s.ship(i, tree)
			if s.err == nil {
				s.err = err
			}
		} else {
			worker := []string{"GIT_AUTHOR_NAME=factory-agent", "GIT_AUTHOR_EMAIL=factory-agent@factory.local",
				"GIT_COMMITTER_NAME=factory-agent", "GIT_COMMITTER_EMAIL=factory-agent@factory.local"}
			commit, err = wipGitRun(s.seed, worker, "commit-tree", tree, "-p", s.base, "-m", "work in progress")
			if s.err == nil {
				s.err = err
			}
			if _, err := wipGitRun(s.seed, nil, "update-ref", "refs/heads/wip", commit); s.err == nil {
				s.err = err
			}
			bundle := filepath.Join(s.dir, fmt.Sprintf("wip-%d.bundle", i))
			if _, err := wipGitRun(s.seed, nil, "bundle", "create", bundle, s.base+"..refs/heads/wip"); s.err == nil {
				s.err = err
			}
			body, err = os.ReadFile(bundle)
			if s.err == nil {
				s.err = err
			}
		}
		if s.err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s.commits = append(s.commits, commit)
		if s.after != nil {
			i := len(s.commits) - 1
			s.mu.Unlock()
			s.after(i)
			s.mu.Lock()
		}
		w.Header().Set(wipCommitHeader, commit)
		w.WriteHeader(http.StatusOK)
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	r.workerPort, _ = strconv.Atoi(port)
}

// wipRig seeds the two repositories the interim push touches — the
// task's, with main at the base, and the bot's fork, with the task
// branch at the base — points the runner's git at them, and answers the
// pod's endpoints from the seed repo: the session starts at the base
// commit, and each /wip ask ships the next queued edit as the worker's
// WIP shape.
func wipRig(t *testing.T, base func(dir string), edits ...func(dir string)) (*Runner, *fakeObjectStore, *wipServe) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	gitDir := t.TempDir()
	seed := filepath.Join(gitDir, "seed")
	wipRun(t, "init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("seed\n"), 0o644)
	if base != nil {
		base(seed)
	}
	baseSHA := wipCommit(t, seed, "base")
	up, fork := filepath.Join(gitDir, "sf", "repo.git"), filepath.Join(gitDir, "factory-agent", "repo.git")
	wipRun(t, "init", "-q", "--bare", up)
	wipRun(t, "init", "-q", "--bare", fork)
	wipRun(t, "-C", seed, "push", "-q", up, baseSHA+":refs/heads/main")
	wipRun(t, "-C", seed, "push", "-q", fork, baseSHA+":refs/heads/factory/t2")

	task := supervisedTask("t2")
	task.SHA = baseSHA
	objects := &fakeObjectStore{}
	runner, hub, _ := newTestRunner(t, task, newFakeKube(), objects)
	runner.cfg.GitBaseURL = gitDir
	serve := &wipServe{status: http.StatusNoContent, base: baseSHA, seed: seed, fork: fork, dir: t.TempDir(), edits: edits, order: &wipOrder{}, hub: hub}
	serve.start(t, runner)
	return runner, objects, serve
}

// wipOrder notes one run's interleaving: each /wip ask, each /message
// and each check-in conversation call, in the order they arrived.
type wipOrder struct {
	mu sync.Mutex
	ev []string
}

func (o *wipOrder) add(ev string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ev = append(o.ev, ev)
}

func (o *wipOrder) all() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.ev)
}

// wipChat is the check-in's model for the interim push's tests: it
// answers in order, records each call's input — the ask as the check-in
// read it — and notes each conversation call in the shared order.
// wipSteps counts the steps named step on the task's timeline.
func wipSteps(t *testing.T, objects *fakeObjectStore, taskID, step string) int {
	t.Helper()
	b, _ := objects.Get(context.Background(), "sessions/"+taskID+"/timeline.jsonl")
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["step"] == step {
			n++
		}
	}
	return n
}

// commitRig is wipRig for the interim pushes the agent's commits start:
// the session loop ticks every 20 ms and commitPushGap is gap.
func commitRig(t *testing.T, gap time.Duration, base func(dir string), edits ...func(dir string)) (*Runner, *fakeObjectStore, *wipServe) {
	t.Helper()
	runner, objects, serve := wipRig(t, base, edits...)
	runner.store = &tickSpy{Store: runner.store}
	runner.tick = 20 * time.Millisecond
	old := commitPushGap
	commitPushGap = gap
	t.Cleanup(func() { commitPushGap = old })
	return runner, objects, serve
}

// checkpointLine is the worker's checkpoint that shows head, "" for a HEAD
// that is no commit to keep.
func checkpointLine(head string) string {
	return envLine(harness.Event{Kind: harness.EventCheckpoint, Time: time.Now(), Detail: map[string]any{
		"diff": map[string]any{"files": 1, "insertions": 1, "deletions": 0}, "head": head}}) + "\n"
}

// agentHead is the id of the agent's n-th commit as a checkpoint names it.
func agentHead(n int) string { return strings.Repeat(strconv.Itoa(n), 40) }

// eventually waits up to 10 s for cond, the test's failure when it never
// holds.
func eventually(t *testing.T, what string, cond func() bool) bool {
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("%s did not come within 10 s", what)
			return false
		}
	}
	return true
}

// shipped are the WIP commits the pod has answered, in order.
func shipped(serve *wipServe) []string {
	serve.mu.Lock()
	defer serve.mu.Unlock()
	return slices.Clone(serve.commits)
}

// forkTip is the task branch's head on the fork.
func forkTip(serve *wipServe) string {
	tip, _ := wipGitRun(serve.fork, nil, "rev-parse", "refs/heads/factory/t2")
	return tip
}

// tickSpy counts the session loop's ticks: each reads the live row first,
// and tries a commit's push last.
type tickSpy struct {
	Store
	n atomic.Int64
}

func (s *tickSpy) LiveSession(ctx context.Context, taskID string) (LiveSession, bool, error) {
	s.n.Add(1)
	return s.Store.LiveSession(ctx, taskID)
}

// wipAsks counts the /wip asks the pod has seen arrive.
func wipAsks(serve *wipServe) int { return int(serve.arrived.Load()) }

// yieldHold holds the pod's first ask, a commit's, until begun says the push
// that takes the session's work began, then until that push's own ask comes
// or 2 s pass, and answers it with status (0 for the fake's own). alone
// says whether the second ask came only once the first was answered. The
// yield waits an hour for the held answer, so no load decides the order.
func yieldHold(t *testing.T, serve *wipServe, begun func() bool, status int) (alone func() bool) {
	old := commitYieldWait
	commitYieldWait = time.Hour
	t.Cleanup(func() { commitYieldWait = old })
	var answered, overlapped atomic.Bool
	serve.hold = func(i int) int {
		switch i {
		case 0:
			eventually(t, "the push that takes the work", begun)
			for deadline := time.Now().Add(2 * time.Second); wipAsks(serve) < 2 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			}
			answered.Store(true)
			return status
		case 1:
			overlapped.Store(!answered.Load())
		}
		return 0
	}
	return func() bool { return !overlapped.Load() }
}

// linesRead is the log lines the session has read, as its row records them.
// reattach runs the next factoryd's retry of the detached session.
func reattach(t *testing.T, runner *Runner, session string) (SessionResult, error) {
	t.Helper()
	return runSessionIn(t, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, func(env *testsuite.TestActivityEnvironment) {
		env.SetHeartbeatDetails(sessionProgress{SessionID: session, Running: true, Events: 1})
	})
}

// codePins are the pins of the code repository's factory/update.yaml.
var codePins = []string{"upstream-images.txt", "upstream-files.txt", "Dockerfile", "Dockerfile.runner", "Dockerfile.sandbox"}
