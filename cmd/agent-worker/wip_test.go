//go:build unix

package main

// The worker's half of the interim push: POST /wip answers with one WIP
// commit of the worker's own on the session's start commit and its objects
// as a bundle, pushes nothing itself, and no push token is in the worker,
// its files or its children while interim pushes run — the token appears
// only at the end gate, as today.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/opencodetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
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
	end, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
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
		"Leave .forgejo/ as the merge brings it from main."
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

// The hand-in refuses a change that removes a test and names it in no
// comment, whether this session removed it or an earlier one of the card
// pushed the removal, and passes the change once a comment names the test. A
// test that main itself removed is none of the change's, and an attributes
// file hides no removal.
func TestTheHandInRefusesAChangeThatRemovesATest(t *testing.T) {
	if out, _ := exec.Command("git", "merge-tree", "-h").CombinedOutput(); !strings.Contains(string(out), "--write-tree") {
		t.Skip("this git has no merge-tree --write-tree (git 2.38), which the sandbox image's has")
	}
	const (
		kept    = "package a\n\nfunc TestKept(t *testing.T) {\n}\n"
		both    = "package a\n\nfunc TestGone(t *testing.T) {\n}\n\nfunc TestKept(t *testing.T) {\n}\n"
		named   = "package a\n\n// TestGone went with the export it tested.\n\nfunc TestKept(t *testing.T) {\n}\n"
		refusal = "Your change skips a Go test, removes one or takes one out of the build. The factory sends such a change back to a session. " +
			"Do what each line says, then end the session again.\n\n" +
			"- anti-cheat: x_test.go:3 (base) removes TestGone and the diff adds no test of that name. Restore the test, or add a comment that names TestGone and says why it goes."
		renamed = "Your change skips a Go test, removes one or takes one out of the build. The factory sends such a change back to a session. " +
			"Do what each line says, then end the session again.\n\n" +
			"- anti-cheat: x_test.go is renamed to x_test.go.txt and leaves the test suite. Keep the test file's name."
	)
	for name, tc := range map[string]struct {
		branch, main string // x_test.go as the card's branch and main hold it at the start, "" for unchanged
		work         map[string]string
		want         string
	}{
		"this session removed it":            {work: map[string]string{"x_test.go": kept}, want: refusal},
		"an attributes file beside it":       {work: map[string]string{"x_test.go": kept, ".gitattributes": "* -diff\n"}, want: refusal},
		"a comment names it":                 {work: map[string]string{"x_test.go": named}},
		"an earlier session pushed it":       {branch: kept, want: refusal},
		"a comment in another file names it": {work: map[string]string{"x_test.go": kept, "a.ts": "// TestGone went with the export it tested.\n"}},
		"the file leaves the suite":          {work: map[string]string{"x_test.go": "", "x_test.go.txt": both}, want: renamed},
		"main and the branch removed it":     {branch: kept, main: kept, want: refusal},
		"main removed it":                    {main: kept, work: map[string]string{"b.txt": "b\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			run := func(args ...string) string { return gitRun(t, args...) }
			write := func(dir, name, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			seed := t.TempDir()
			commit := func(message string) {
				run("-C", seed, "add", "-A")
				run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", message)
			}
			run("init", "-q", "-b", "main", seed)
			write(seed, "x_test.go", both)
			commit("the start")
			run("-C", seed, "checkout", "-q", "-b", "factory/t1")
			if tc.branch != "" {
				write(seed, "x_test.go", tc.branch)
			}
			commit("the branch")
			branch := run("-C", seed, "rev-parse", "HEAD")
			run("-C", seed, "checkout", "-q", "main")
			if tc.main != "" {
				write(seed, "x_test.go", tc.main)
			}
			commit("main")
			remote, fork := filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "fork.git")
			run("clone", "-q", "--bare", seed, fork)
			run("-C", seed, "branch", "-q", "-D", "factory/t1")
			run("clone", "-q", "--bare", seed, remote)
			e := workerEnv{taskID: "t1", title: "o", repoSHA: branch, branch: "factory/t1", repoURL: remote, pushURL: fork}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil || base != branch {
				t.Fatalf("prepareRepo = %s, %v; want the branch %s", base, err, branch)
			}
			for name, text := range tc.work {
				if text == "" {
					if err := os.Remove(filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
					continue
				}
				write(dir, name, text)
			}
			if got := newWipServe(e, dir, base, mainHead, t.Logf).handIn(context.Background()); got != tc.want {
				t.Errorf("hand-in\n %q\nwant %q", got, tc.want)
			}
		})
	}
}

// A card whose pull request merges into its stage's branch compares its work
// with that branch: the clone's origin/HEAD is the branch's head, and the
// hand-in's refusal names the branch.
func TestAStageCardsWorkIsComparedWithItsStagesBranch(t *testing.T) {
	run := func(args ...string) string { return gitRun(t, args...) }
	seed := t.TempDir()
	commit := func(text string) string {
		if err := os.WriteFile(filepath.Join(seed, "a.txt"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		run("-C", seed, "add", "-A")
		run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", text)
		return run("-C", seed, "rev-parse", "HEAD")
	}
	run("init", "-q", "-b", "main", seed)
	start := commit("a\n")
	run("-C", seed, "checkout", "-q", "-b", "stage-t-p-r1")
	stage := commit("stage\n")
	run("-C", seed, "checkout", "-q", "main")
	remote := filepath.Join(t.TempDir(), "remote.git")
	run("clone", "-q", "--bare", seed, remote)
	e := workerEnv{taskID: "t1", title: "o", repoSHA: start, branch: "factory/t1", into: "stage-t-p-r1", repoURL: remote}
	dir := filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	base, head, err := prepareRepo(dir, e)
	if err != nil || base != start || head != stage {
		t.Fatalf("prepareRepo = %s, %s, %v; want the start %s and the stage branch's head %s", base, head, err, start, stage)
	}
	if out, _ := exec.Command("git", "merge-tree", "-h").CombinedOutput(); !strings.Contains(string(out), "--write-tree") {
		t.Skip("this git has no merge-tree --write-tree (git 2.38), which the sandbox image's has")
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("card\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "Your work does not merge into stage-t-p-r1: it conflicts with stage-t-p-r1 in a.txt, and the merge queue would send it back. " +
		"The cards of this card's stage merge into the branch stage-t-p-r1. Merge stage-t-p-r1 into this card's own branch with `git merge origin/stage-t-p-r1` "
	if got := newWipServe(e, dir, base, head, nolog).handIn(context.Background()); !strings.HasPrefix(got, want) {
		t.Errorf("hand-in\n %q\nwant it to open with\n %q", got, want)
	}
}

// The hand-in's refusal is factoryd's beside the work's own, either alone
// when the other has none; a factoryd that fails refuses nothing, and the
// work's refusal stands. The check runs, and may refuse, only when neither
// refuses and the session is not stopped.
func TestTheHandInJoinsFactorydsRefusalAndTheWorks(t *testing.T) {
	const findings, conflict, failed = "The review findings below have no answer.", "Your work does not merge into main.", "The repository's check failed."
	for name, c := range map[string]struct {
		factory, work string
		err           error
		stopped       bool
		want          string
		checked       int
	}{
		"both":                       {findings, conflict, nil, false, findings + "\n\n" + conflict, 0},
		"findings alone":             {findings, "", nil, false, findings, 0},
		"work alone":                 {"", conflict, nil, false, conflict, 0},
		"neither":                    {"", "", nil, false, failed, 1},
		"stopped":                    {"", "", nil, true, "", 0},
		"factoryd fails":             {"", conflict, errors.New("status 502"), false, conflict, 0},
		"factoryd fails, work clean": {"", "", errors.New("status 502"), false, failed, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var logged []string
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.stopped {
				cancel()
			}
			checked := 0
			h := handIn(func(context.Context) (string, error) { return c.factory, c.err },
				func(context.Context) string { return c.work },
				func(context.Context) string { checked++; return failed },
				func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
			if got := h(ctx); got != c.want || checked != c.checked {
				t.Errorf("hand-in %q after %d checks, want %q after %d", got, checked, c.want, c.checked)
			}
			if (c.err != nil) != (len(logged) == 1) {
				t.Errorf("logged %q for the error %v", logged, c.err)
			}
		})
	}
}

// A session that hands in against the refusal it just got gets the check: its
// failure goes to the session, and a check that passes lets it end. Another
// refusal comes before the check again.
func TestAHandInAgainstTheSameRefusalRunsTheCheck(t *testing.T) {
	const lost, conflict, failed = "Your change removes a Go test.", "Your work does not merge into main.", "The repository's check failed."
	work, check, checked := lost, failed, 0
	h := handIn(func(context.Context) (string, error) { return "", nil },
		func(context.Context) string { return work },
		func(context.Context) string { checked++; return check }, t.Logf)
	for i, step := range []struct {
		work, check, want string
		checked           int
	}{
		{lost, failed, lost, 0},
		{lost, failed, failed, 1},
		{lost, "", "", 2},
		{conflict, "", conflict, 2},
		{lost, "", lost, 2},
	} {
		work, check = step.work, step.check
		if got := h(context.Background()); got != step.want || checked != step.checked {
			t.Fatalf("hand-in %d = %q after %d checks, want %q after %d", i+1, got, checked, step.want, step.checked)
		}
	}
}

// TestFakeOpencodeServe is the fake server's body, a no-op in a plain run.
func TestFakeOpencodeServe(t *testing.T) {
	fixture := os.Getenv(opencodetest.Env)
	if fixture == "" {
		t.Skip("the fake server runs only when re-executed")
	}
	os.Exit(opencodetest.Serve(fixture))
}

// checkRig is a session's clone whose root holds a check file with script,
// none for "". The script notes its runs in the file calls beside the clone.
type checkRig struct {
	*repoCheck
	t      *testing.T
	mu     sync.Mutex
	events []harness.Event
}

func newCheckRig(t *testing.T, script string) *checkRig {
	t.Helper()
	dir, e, base, mainHead, _ := changedSession(t)
	if script != "" {
		if err := os.WriteFile(filepath.Join(dir, "check"), []byte("#!/usr/bin/env bash\n"+script), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	r := &checkRig{t: t}
	r.repoCheck = &repoCheck{dir: dir, limit: time.Minute, tree: ck.tree, log: t.Logf, emit: func(ev harness.Event) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.events = append(r.events, ev)
	}}
	return r
}

func (r *checkRig) calls() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "..", "calls"))
	return string(b)
}

func (r *checkRig) write(name, text string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

const noteCall = "echo \"$1\" >>../calls\n"

var closingLine = regexp.MustCompile(`^The repository's check failed \(exit (\d+) after \d+s\)\. Fix the cause and end again\.$`)

// A failed check refuses with its output, standard error in its place, and
// the closing line; a passed one refuses nothing. Each run is two events of
// the tool check under one call id, with the command, the exit, the output
// and the time it took.
func TestTheHandInsCheckRefusesWithItsOutputAndTheClosingLine(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		exit   int
		output string
	}{
		"passes": {"sleep 0.1\necho \"mode: $1\"\necho all green\n", 0, "mode: changed\nall green\n"},
		"fails":  {"sleep 0.1\necho '--- FAIL: TestSum'\necho '    2+2 = 5' >&2\necho FAIL\nexit 3\n", 3, "--- FAIL: TestSum\n    2+2 = 5\nFAIL\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCheckRig(t, c.script)
			got := r.handIn(context.Background())
			if c.exit == 0 && got != "" {
				t.Errorf("hand-in %q, want none", got)
			}
			if c.exit != 0 {
				text, closing := strings.TrimSuffix(got, got[strings.LastIndexByte(got, '\n')+1:]), got[strings.LastIndexByte(got, '\n')+1:]
				if m := closingLine.FindStringSubmatch(closing); text != c.output || m == nil || m[1] != fmt.Sprint(c.exit) {
					t.Errorf("hand-in %q, want %q and the closing line with exit %d", got, c.output, c.exit)
				}
			}
			if len(r.events) != 2 {
				t.Fatalf("events %+v, want a start and an end", r.events)
			}
			start, end := r.events[0], r.events[1]
			id, _ := start.Detail["call_id"].(string)
			if start.Kind != harness.EventToolRunning || start.Detail["tool"] != "check" || id == "" {
				t.Errorf("start %+v, want a tool_running of check with a call id", start)
			}
			took, _ := end.Detail["duration_ms"].(int64)
			if d := end.Detail; end.Kind != harness.EventCommand || d["tool"] != "check" || d["call_id"] != id || d["command"] != "bash check changed" ||
				d["exit"] != c.exit || d["output"] != c.output || took < 100 || took > 30000 {
				t.Errorf("end %+v, want the command of call %s with exit %d, %q and at least 100 ms", end, id, c.exit, c.output)
			}
		})
	}
}

// A check at its limit is no verdict: it refuses nothing, its group gets a
// SIGTERM that runs its cleanup, and the event says so and names no exit.
func TestTheHandInsCheckAtItsLimitRefusesNothing(t *testing.T) {
	r := newCheckRig(t, "trap 'echo cleaned >>../calls; exit 1' TERM\necho started\nsleep 30 &\nwait\n")
	r.limit = 500 * time.Millisecond
	began := time.Now()
	if got := r.handIn(context.Background()); got != "" {
		t.Errorf("hand-in %q, want none", got)
	}
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("the check at its limit took %s", took)
	}
	if got := r.calls(); got != "cleaned\n" {
		t.Errorf("the check's TERM trap left %q, want it run", got)
	}
	if len(r.events) != 2 {
		t.Fatalf("events %+v, want a start and an end", r.events)
	}
	end := r.events[1]
	if output, _ := end.Detail["output"].(string); !regexp.MustCompile(`^stopped at the limit after \d+s: no verdict\nstarted\n$`).MatchString(output) {
		t.Errorf("the event's output %q, want the limit's line, then the check's", output)
	}
	if exit, ok := end.Detail["exit"]; ok {
		t.Errorf("the event names exit %v, want none", exit)
	}
}

// A script whose modes line names fix runs fix before the check, its output
// and its failure unseen; one without the mode runs the check alone, and a
// repository with no check file runs nothing.
func TestTheHandInRunsFixOnlyWhereTheScriptHasTheMode(t *testing.T) {
	body := noteCall + "[ \"$1\" = fix ] && { echo fixed-a-file; exit 3; }\necho \"mode: $1\"\nexit 1\n"
	for name, c := range map[string]struct{ script, calls string }{
		"with fix":      {"# modes: static changed test fix measure\n" + body, "fix\nchanged\n"},
		"without fix":   {"# modes: static changed prefix fixture\n" + body, "changed\n"},
		"no modes":      {body, "changed\n"},
		"no check file": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCheckRig(t, c.script)
			got := r.handIn(context.Background())
			if r.calls() != c.calls {
				t.Errorf("the script ran with %q, want %q", r.calls(), c.calls)
			}
			if c.calls == "" {
				if got != "" || len(r.events) != 0 {
					t.Errorf("hand-in %q with events %+v, want neither", got, r.events)
				}
			} else if !strings.HasPrefix(got, "mode: changed\nThe repository's check failed (exit 1 ") {
				t.Errorf("hand-in %q, want the check's output alone", got)
			}
		})
	}
}

// The tree a check left is not checked again, whether it passed or failed,
// what fix wrote among it; a changed one is, though the diff keeps its size.
func TestTheHandInChecksNoTreeTwice(t *testing.T) {
	for name, exit := range map[string]string{"passed": "0", "failed": "1"} {
		t.Run(name, func(t *testing.T) {
			r := newCheckRig(t, "# modes: changed fix\n"+noteCall+"[ \"$1\" = fix ] && echo formatted >b.txt\nexit "+exit+"\n")
			ctx := context.Background()
			if got := r.handIn(ctx); (got != "") != (exit == "1") {
				t.Errorf("first hand-in %q", got)
			}
			if got := r.handIn(ctx); got != "" || r.calls() != "fix\nchanged\n" {
				t.Errorf("same tree: hand-in %q after the runs %q, want none and no second run", got, r.calls())
			}
			r.write("a.txt", "b\n")
			if got := r.handIn(ctx); (got != "") != (exit == "1") || r.calls() != "fix\nchanged\nfix\nchanged\n" {
				t.Errorf("changed tree: hand-in %q after the runs %q, want a second run's", got, r.calls())
			}
		})
	}
}

// A session that is stopped starts no check, and a stop during fix or the
// check ends it at once, TERM trap or not, with no verdict: the tree counts
// as unchecked.
func TestAStopEndsTheHandInsCheck(t *testing.T) {
	r := newCheckRig(t, "# modes: changed fix\ntrap '' TERM\n"+noteCall+"sleep 30\n")
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if got := r.handIn(stopped); got != "" || r.calls() != "" || len(r.events) != 0 {
		t.Fatalf("stopped before: hand-in %q, runs %q, events %+v; want none", got, r.calls(), r.events)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	began := time.Now()
	if got := r.handIn(ctx); got != "" || r.calls() != "fix\n" {
		t.Errorf("stopped during fix: hand-in %q, runs %q; want none, and fix alone", got, r.calls())
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the stop took %s, want the group killed at once", took)
	}
	if len(r.events) != 2 {
		t.Fatalf("events %+v, want a start and an end", r.events)
	}
	if output, _ := r.events[1].Detail["output"].(string); !strings.HasPrefix(output, "stopped after ") || r.judged != "" {
		t.Errorf("the event's output %q and the judged tree %q, want a stop and none", output, r.judged)
	}
}

// An output past the bounds goes into the session as its first and last
// lines around a marker, under the path of the file that holds it whole.
func TestTheHandInBoundsTheChecksOutput(t *testing.T) {
	for name, c := range map[string]struct {
		script              string
		first, last         string
		lines, bytes, whole int
	}{
		// 1..3000: 9 lines of 2 bytes, 90 of 3, 900 of 4, 2001 of 5; half the room of lines is 998
		"lines": {"seq 3000\nexit 1\n", "\n1\n2\n", "\n2999\n3000\n", 2000, 51200, 18 + 270 + 3600 + 10005},
		"bytes": {"head -c 200000 /dev/zero | tr '\\0' x\nexit 1\n", "\nxxx", "xxx\n", 5, 51200, 200000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			got := newCheckRig(t, c.script).handIn(context.Background())
			lines := strings.Split(got, "\n")
			if len(lines) > c.lines || len(got) > c.bytes || len(got) < 5000 {
				t.Errorf("%d lines and %d bytes, want at most %d and %d", len(lines), len(got), c.lines, c.bytes)
			}
			file, ok := strings.CutPrefix(lines[0], "Full output saved to: ")
			if b, err := os.ReadFile(file); !ok || err != nil || len(b) != c.whole {
				t.Errorf("first line %q holds %d bytes (%v), want the file of %d", lines[0], len(b), err, c.whole)
			}
			head, tail, ok := strings.Cut(got, "\n...output truncated...\n")
			if !ok || !strings.HasPrefix(head[len(lines[0]):]+"\n", c.first) || !strings.Contains(tail, c.last) || !closingLine.MatchString(lines[len(lines)-1]) {
				t.Errorf("answer %q ... %q", got[:min(200, len(got))], got[max(0, len(got)-200):])
			}
		})
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	newCheckRig(t, "echo short\nexit 1\n").handIn(context.Background())
	if left, _ := filepath.Glob(filepath.Join(dir, "check-*")); len(left) != 0 {
		t.Errorf("a whole answer leaves %q", left)
	}
}

// A session whose check fails gets the failure as its next message and
// works on; once it fixed the cause, its next end passes the check and ends
// the session.
func TestASessionEndsOnceItsCheckPasses(t *testing.T) {
	r := newCheckRig(t, noteCall+"[ -f fixed ] && exit 0\necho 'fixed is missing'\nexit 1\n")
	fixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "worker", "testdata", "opencode-serve.sse"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(opencodetest.Env, fixture)
	t.Setenv("FAKE_SERVE_MODE", "cuts")
	t.Setenv("FAKE_SERVE_STEPS", "end,end,end")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stub, token := filepath.Join(t.TempDir(), "opencode"), filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec "+self+" -test.run '^TestFakeOpencodeServe$'\n"), 0o700); err != nil { // #nosec G306 -- the stub is run
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	oc := &worker.Opencode{Binary: stub, WorkDir: r.dir, GatewayURL: "http://127.0.0.1:1", TokenFile: token, Budget: worker.LoopBudget, Steps: 200}
	none := func(context.Context) string { return "" }
	oc.HandIn = handIn(func(context.Context) (string, error) { return "", nil }, none, r.handIn, t.Logf)
	p, err := oc.Text(harness.TaskBrief{Step: "coding", Objective: "x"})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	res := oc.Run(context.Background(), p, func(ev harness.Event) {
		if text, ok := ev.Detail["hand_in"].(string); ok {
			notes = append(notes, text)
			r.write("fixed", "")
		}
	})
	if !res.Success || r.calls() != "changed\nchanged\n" {
		t.Fatalf("Run = %+v after the checks %q, want success after two", res, r.calls())
	}
	var said []string
	b, err := os.ReadFile(filepath.Join(r.dir, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		var req struct{ Path, Body string }
		var body struct {
			Parts []struct{ Text string } `json:"parts"`
		}
		if json.Unmarshal([]byte(line), &req) == nil && strings.HasSuffix(req.Path, "/prompt_async") && json.Unmarshal([]byte(req.Body), &body) == nil {
			said = append(said, body.Parts[0].Text)
		}
	}
	if len(said) != 2 || !strings.HasPrefix(said[1], "fixed is missing\nThe repository's check failed (exit 1 after ") || !slices.Equal(notes, said[1:]) {
		t.Fatalf("the session's messages %q and notes %q, want the brief, then the check's failure, noted", said, notes)
	}
}
