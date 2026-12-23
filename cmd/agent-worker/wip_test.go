//go:build unix

package main

// The worker's half of the interim push: POST /wip answers with one WIP
// commit of the worker's own on the session's start commit and its objects
// as a bundle, pushes nothing itself, and no push token is in the worker,
// its files or its children while interim pushes run — the token appears
// only at the end gate, as today.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
		newCheckinServe(t.TempDir(), nolog), wip, nil)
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

// The interim push commits the work tree as one WIP commit and replaces the task branch's tip with
// the newest tree. The worker's POST /wip answers with the commit and pushes nothing itself, and
// the session's end push lands one further commit on the tip.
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

// The hand-in refuses work that does not merge into main at the session's
// start, naming the files and the merge queue's way on, and lets the same
// work end once main is merged in. A session that changed nothing hands in.
func TestTheHandInRefusesWorkThatConflictsWithMain(t *testing.T) {
	if out, _ := exec.Command("git", "merge-tree", "-h").CombinedOutput(); !strings.Contains(string(out), "--write-tree") {
		t.Skip("this git has no merge-tree --write-tree (git 2.38), which the sandbox image's has")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	write := func(dir, name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(dir, msg string) string {
		run("-C", dir, "add", "-A")
		run("-C", dir, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", msg)
		return run("-C", dir, "rev-parse", "HEAD")
	}
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	if err := os.Mkdir(filepath.Join(seed, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	both := func(text string) {
		write(seed, "a.txt", text)
		write(seed, "notes/a b.txt", text)
	}
	both("a\n")
	m0 := commit(seed, "m0")
	run("-C", seed, "checkout", "-q", "-b", "factory/t")
	both("task\n")
	branch := commit(seed, "the task")
	run("-C", seed, "checkout", "-q", "main")
	both("main\n")
	commit(seed, "m1")
	remote, pushURL := filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "push.git")
	run("init", "-q", "--bare", pushURL)
	run("-C", seed, "push", "-q", pushURL, branch+":refs/heads/factory/t")
	run("-C", seed, "branch", "-q", "-D", "factory/t")
	run("clone", "-q", "--bare", seed, remote)
	e := workerEnv{taskID: "t1", sessionID: "s-1", author: "sebastian", title: "o", repoSHA: branch, branch: "factory/t", repoURL: remote, pushURL: pushURL}
	dir := filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil || base != branch || mainHead == m0 {
		t.Fatalf("prepareRepo = %s, %s, %v; want the branch %s on main past %s", base, mainHead, err, branch, m0)
	}
	wip := newWipServe(e, dir, base, mainHead, nolog)
	ctx := context.Background()
	if got := wip.handIn(ctx); got != "" {
		t.Errorf("no work: hand-in %q, want none", got)
	}
	write(dir, "b.txt", "more\n")
	want := "Your work does not merge into main: it conflicts with main in a.txt, notes/a b.txt, and the merge queue would send it back. " +
		"Merge main into the branch with `git merge origin/main` (the clone's origin/main is main at this session's start), " +
		"resolve every conflict keeping both main's changes and this task's, run the tests of the packages you touched, and end the session. " +
		"Do not rebase, and leave .forgejo/ as the merge brings it from main."
	if got := wip.handIn(ctx); got != want {
		t.Errorf("work on a branch that conflicts with main: hand-in\n %q\nwant %q", got, want)
	}
	_ = exec.Command("git", "-C", dir, "merge", "-q", "origin/main").Run()
	write(dir, "a.txt", "task\nmain\n")
	write(dir, "notes/a b.txt", "task\nmain\n")
	commit(dir, "merge main")
	if got := wip.handIn(ctx); got != "" {
		t.Errorf("main merged in: hand-in %q, want none", got)
	}
}

// The hand-in's refusal is factoryd's beside the work's own, either alone
// when the other has none; a factoryd that fails refuses nothing, and the
// work's refusal stands.
func TestTheHandInJoinsFactorydsRefusalAndTheWorks(t *testing.T) {
	const findings, conflict = "The review findings below have no answer.", "Your work does not merge into main."
	for name, c := range map[string]struct {
		factory, work string
		err           error
		want          string
	}{
		"both":           {findings, conflict, nil, findings + "\n\n" + conflict},
		"findings alone": {findings, "", nil, findings},
		"work alone":     {"", conflict, nil, conflict},
		"none":           {"", "", nil, ""},
		"factoryd fails": {"", conflict, errors.New("status 502"), conflict},
	} {
		t.Run(name, func(t *testing.T) {
			var logged []string
			h := handIn(func(context.Context) (string, error) { return c.factory, c.err },
				func(context.Context) string { return c.work },
				func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
			if got := h(context.Background()); got != c.want {
				t.Errorf("hand-in %q, want %q", got, c.want)
			}
			if (c.err != nil) != (len(logged) == 1) {
				t.Errorf("logged %q for the error %v", logged, c.err)
			}
		})
	}
}
