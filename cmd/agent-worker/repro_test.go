//go:build unix

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// reproEnvs sets the repro-fetch and repro modes' environment.
func reproEnvs(t *testing.T, remote, sha, command string) {
	for k, v := range map[string]string{"REPO_URL": remote, "REPO_TOKEN": "tok", "PR_REF": "refs/pull/9/head", "REPO_SHA": sha,
		"REPRO_COMMAND": command, "REPRO_TIMEOUT": "60"} {
		t.Setenv(k, v)
	}
}

func nolog(string, ...any) {}

// The repro mode probes the sandbox's egress before the repository's code
// runs. An open sandbox, a silent gateway or an env without targets reports a
// start failure and the command never runs, and a closed sandbox runs it.
func TestReproProbesTheEgressBeforeTheCommand(t *testing.T) {
	closed := closedSandbox(t)
	open := closed
	open.directIP = listening(t)
	silent := closed
	silent.gateway = restarting(t)
	failed := func(summary, step string, transient bool) harness.WorkerEnvelope {
		return harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Summary: summary, Step: step, Transient: transient}}
	}
	for name, tc := range map[string]struct {
		probe egressProbe
		unset string
		want  harness.WorkerEnvelope
	}{
		"closed": {probe: closed, want: harness.WorkerEnvelope{Type: "repro", Repro: &harness.Repro{Exit: 0}}},
		"open":   {probe: open, want: failed("start failed: egress probe: direct IP "+open.directIP+" answered: connected to "+open.directIP, "egress probe", false)},
		"gateway restarting": {probe: silent,
			want: failed("start failed: egress probe: gateway: "+silent.gateway+"/healthz answered 503 Service Unavailable", "egress probe", true)},
		"no canary": {probe: closed, unset: "EGRESS_CANARY", want: failed("start failed: environment: EGRESS_CANARY is required", "environment", false)},
	} {
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			if err := os.Mkdir(filepath.Join(ws, "repo"), 0o700); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[string]string{"REPRO_COMMAND": "touch ran", "REPRO_TIMEOUT": "60",
				"GATEWAY_URL": "http://gw", "EGRESS_CANARY": "example.com:443", "EGRESS_DIRECT_IP": "192.0.2.7:443"} {
				t.Setenv(k, v)
			}
			if tc.unset != "" {
				t.Setenv(tc.unset, "")
			}
			got := reproEnvelope(context.Background(), ws, nil, func(e workerEnv) egressProbe {
				if e.gatewayURL != "http://gw" || e.egressCanary != "example.com:443" || e.egressDirectIP != "192.0.2.7:443" {
					t.Errorf("the probe's env = %+v", e)
				}
				return tc.probe
			})
			if !reflect.DeepEqual(got, tc.want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(tc.want)
				t.Fatalf("envelope = %s\nwant %s", g, w)
			}
			_, err := os.Stat(filepath.Join(ws, "repo", "ran"))
			if ran := err == nil; ran != (tc.want.Repro != nil) {
				t.Fatalf("the command ran: %v, want %v", ran, tc.want.Repro != nil)
			}
		})
	}
}

// With OVERLAY_PKG the base's tree gets the head's test files and testdata of
// that package alone. Other packages stay the base's, and a head without the
// package directory fails the fetch.
func TestReproOverlaysTheHeadsTestsAtTheBase(t *testing.T) {
	run := func(args ...string) string { return gitRun(t, args...) }
	seed, remote := t.TempDir(), filepath.Join(t.TempDir(), "remote.git")
	run("init", "-q", "-b", "main", seed)
	write := func(name, content string) {
		path := filepath.Join(seed, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() string {
		run("-C", seed, "add", "-A")
		run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "c")
		return run("-C", seed, "rev-parse", "HEAD")
	}
	write("go.mod", "module m\n\ngo 1.21\n")
	write("a/a.go", "package a\n\nfunc One() int { return 1 }\n")
	write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal(\"one\")\n\t}\n}\n")
	write("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n")
	write("a/main_test.go", "package a\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { m.Run(); os.Exit(3) }\n")
	write("r.go", "package m\n\nconst R = 1\n")
	write("a/testdata/old.txt", "base fixture\n")
	base := commit()
	run("-C", seed, "rm", "-q", "a/main_test.go")
	write("r.go", "package m\n\nconst R = 2\n")
	write(":!zz_test.go", "package m\n")
	write("a/dir_test.go/x.txt", "a directory, not a test file\n")
	write("a/a.go", "package a\n\nfunc One() int { return 2 }\n")
	write("a/testdata/want.txt", "head fixture\n")
	write("a/sub/x_test.go", "package sub\n")
	write("a/testdata/deep/er/x.txt", "nested fixture\n")
	if err := os.WriteFile(filepath.Join(seed, "a", "testdata", "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "a", "exec_test.go"), []byte("package a\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run("-C", seed, "rm", "-q", "a/testdata/old.txt")
	write("a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 2 {\n\t\tt.Fatal(\"head asserts two\")\n\t}\n}\n")
	write("a/new_test.go", "package a\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) {}\n")
	write("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { t.Fatal(\"head b\") }\n")
	head := commit()
	run("clone", "-q", "--bare", seed, remote)
	run("-C", remote, "update-ref", "refs/pull/9/head", head)
	reproEnvs(t, remote, head, "true")
	t.Setenv("CHECKOUT_SHA", base)
	// ./a and a are one package; the overlay is the head's test files and
	// testdata, the base's main_test.go (deleted at the head) gone, the base's
	// a.go and the other package b kept
	t.Setenv("OVERLAY_PKG", "./a")
	ws := t.TempDir()
	if code := runReproFetch(nolog, ws); code != 0 {
		t.Fatalf("fetch exit %d", code)
	}
	if err := fetched(ws); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(ws, "repo")
	for name, want := range map[string]string{
		"a/a.go": "return 1", "a/a_test.go": "head asserts two", "a/new_test.go": "TestNew",
		"a/testdata/want.txt": "head fixture", "b/b_test.go": "TestB(t *testing.T) {}",
	} {
		if b, err := os.ReadFile(filepath.Join(repo, name)); err != nil || !strings.Contains(string(b), want) {
			t.Fatalf("%s = %q, %v; want it to hold %q", name, b, err, want)
		}
	}
	for _, kept := range []string{"testdata/deep/er/x.txt", "testdata/run.sh", "exec_test.go"} {
		if _, err := os.Stat(filepath.Join(repo, "a", kept)); err != nil {
			t.Fatalf("a/%s of the head is not in the overlaid tree: %v", kept, err)
		}
	}
	for _, gone := range []string{"main_test.go", "testdata/old.txt", "sub/x_test.go", "dir_test.go"} {
		if _, err := os.Lstat(filepath.Join(repo, "a", gone)); err == nil {
			t.Fatalf("a/%s is in the overlaid tree", gone)
		}
	}
	// a package the head lacks fails the fetch: the run is unsettled
	t.Setenv("OVERLAY_PKG", "nosuchdir")
	ws = t.TempDir()
	runReproFetch(nolog, ws)
	if err := fetched(ws); err == nil || !strings.Contains(err.Error(), "no package directory nosuchdir") {
		t.Fatalf("a package the head lacks: %v", err)
	}
	if got := repro(ws); got.Exit != -1 {
		t.Fatalf("repro = %+v, want exit -1", got)
	}
	// a package that is a file at the head is no package directory
	t.Setenv("OVERLAY_PKG", "a/a.go")
	ws = t.TempDir()
	runReproFetch(nolog, ws)
	if err := fetched(ws); err == nil || !strings.Contains(err.Error(), "no package directory a/a.go") {
		t.Fatalf("a file as the package: %v", err)
	}
	// the root package: a head file named like a pathspec is no pathspec
	t.Setenv("OVERLAY_PKG", ".")
	ws = t.TempDir()
	runReproFetch(nolog, ws)
	if err := fetched(ws); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "repo", "r.go")); !strings.Contains(string(b), "R = 1") {
		t.Fatalf("r.go = %q, want the base's", b)
	}
	if _, err := os.Stat(filepath.Join(ws, "repo", ":!zz_test.go")); err != nil {
		t.Fatalf("the head's test file was not copied: %v", err)
	}
	t.Setenv("OVERLAY_PKG", "../x")
	ws = t.TempDir()
	runReproFetch(nolog, ws)
	if err := fetched(ws); err == nil || !strings.Contains(err.Error(), "not inside the repository") {
		t.Fatalf("an overlay outside the repository: %v", err)
	}
}

// The command sees the commit's files and no git metadata (re-review R1):
// a git command cannot tell the base from the head, so it exits the same
// at both and proves no fix; the files still differ.
func TestReproHasNoGitMetadata(t *testing.T) {
	run := func(args ...string) string { return gitRun(t, args...) }
	seed, remote := t.TempDir(), filepath.Join(t.TempDir(), "remote.git")
	run("init", "-q", "-b", "main", seed)
	commit := func(content string) string {
		if err := os.WriteFile(filepath.Join(seed, "f"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		run("-C", seed, "add", "f")
		run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "c")
		return run("-C", seed, "rev-parse", "HEAD")
	}
	base, head := commit("broken\n"), commit("fixed\n")
	run("clone", "-q", "--bare", seed, remote)
	run("-C", remote, "update-ref", "refs/pull/9/head", head)
	exits := map[string][]int{}
	for _, at := range []string{base, ""} {
		for _, command := range []string{`test "$(git rev-parse HEAD)" = "$(git rev-parse FETCH_HEAD)"`, "git status", "test ! -e .git", "grep -q fixed f"} {
			reproEnvs(t, remote, head, command)
			t.Setenv("CHECKOUT_SHA", at)
			ws := t.TempDir()
			if code := runReproFetch(nolog, ws); code != 0 {
				t.Fatalf("fetch exit %d", code)
			}
			if _, err := os.Stat(filepath.Join(ws, "repo.fetch")); err == nil {
				t.Fatal("the scratch repository is left in the workspace")
			}
			exits[command] = append(exits[command], repro(ws).Exit)
		}
	}
	for command, got := range exits {
		same := got[0] == got[1]
		if command == "grep -q fixed f" {
			if got[0] != 1 || got[1] != 0 {
				t.Errorf("%s: exits %v at base and head, want 1 then 0: the files differ", command, got)
			}
		} else if !same || (command == "test ! -e .git" && got[0] != 0) {
			t.Errorf("%s: exits %v at base and head, want the same (no .git)", command, got)
		}
	}
}

// A plan's proofs run in a git checkout, at the head and at main before the
// card alike: the calls their authors make in a clone work, a hold-out's file
// is untracked, and the repository names no remote and holds no token.
func TestProofsRunInAGitCheckout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	root, seed := t.TempDir(), t.TempDir()
	remote := filepath.Join(root, "repo.git")
	run("init", "-q", "-b", "main", seed)
	commit := func(name, content, message string) string {
		if err := os.WriteFile(filepath.Join(seed, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		run("-C", seed, "add", "-A")
		run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", message)
		return run("-C", seed, "rev-parse", "HEAD")
	}
	const check = `set -e
git status --porcelain
echo "files $(git ls-files | xargs)"
echo "log $(git log --format=%s | xargs)"
echo "changed $(git diff --name-only origin/main...HEAD | xargs)"
echo "since main $(git diff --name-only main...HEAD | xargs)"
echo "into $(git rev-parse --abbrev-ref origin/HEAD)"
echo "remotes $(git remote | xargs)"
echo "refs $(git for-each-ref --format='%(refname)' | xargs)"
`
	commit("check", check, "first")
	base := commit("a.txt", "a\n", "second")
	run("-C", seed, "checkout", "-q", "-b", "card")
	head := commit("README.md", "readme\n", "card")
	run("-C", seed, "checkout", "-q", "main")
	run("-C", seed, "branch", "stage")
	tip := commit("b.txt", "b\n", "third")
	run("init", "-q", "--bare", "-b", "main", remote)
	run("-C", seed, "push", "-q", remote, "main", "stage", "card:refs/pull/9/head")

	// Basic auth for x-access-token:r3ad-tok, base64 derived by hand
	srv, refused := gitServer(t, root, "Basic eC1hY2Nlc3MtdG9rZW46cjNhZC10b2s=")
	const refs = "refs refs/heads/main refs/remotes/origin/HEAD refs/remotes/origin/main refs/remotes/origin/stage\n"
	for _, tc := range []struct{ name, ref, sha, at, into, want string }{
		{"the head", "refs/pull/9/head", head, "", "main", "?? holdout_test.go\nfiles README.md a.txt check\nlog card second first\nchanged README.md\nsince main README.md\ninto origin/main\nremotes\n" + refs},
		{"main before the card", tip, tip, base, "main", "?? holdout_test.go\nfiles a.txt check\nlog second first\nchanged\nsince main\ninto origin/main\nremotes\n" + refs},
		{"a stage's card", "refs/pull/9/head", head, "", "stage", "?? holdout_test.go\nfiles README.md a.txt check\nlog card second first\nchanged README.md\nsince main README.md\ninto origin/stage\nremotes\n" + refs},
		{"a stage's branch that is gone", "refs/pull/9/head", head, "", "gone", "?? holdout_test.go\nfiles README.md a.txt check\nlog card second first\nchanged README.md\nsince main README.md\ninto origin/main\nremotes\n" + refs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range map[string]string{"REPO_URL": srv.URL + "/repo.git", "REPO_TOKEN": "r3ad-tok", "PR_REF": tc.ref, "REPO_SHA": tc.sha,
				"CHECKOUT_SHA": tc.at, "MERGES_INTO": tc.into, "GIT_STORE": t.TempDir()} {
				t.Setenv(k, v)
			}
			ws, store := t.TempDir(), os.Getenv("GIT_STORE")
			if code := runReproFetch(nolog, ws); code != 0 {
				t.Fatalf("fetch exit %d", code)
			}
			if err := fetched(ws); err != nil {
				t.Fatal(err)
			}
			got := proofRuns(t, ws, harness.Proof{ID: "h1", Suite: ".", Name: "TestH", File: &harness.ProofFile{Path: "holdout_test.go", Content: "package m\n"}})
			// xargs prints an empty line for no words, so a label may end in a space
			if out := strings.ReplaceAll(got[0].Output, " \n", "\n"); got[0].Exit != 0 || out != tc.want {
				t.Fatalf("exit %d, output:\n%s\nwant:\n%s", got[0].Exit, out, tc.want)
			}
			files := 0
			read := func(p string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				b, err := os.ReadFile(p)
				files++
				for _, secret := range []string{"r3ad-tok", "cjNhZC10b2s", "extraHeader", "x-access-token", srv.URL, "refs/pull"} {
					if bytes.Contains(b, []byte(secret)) {
						t.Errorf("%s holds %q", p, secret)
					}
				}
				return err
			}
			for _, dir := range []string{filepath.Join(ws, "repo", ".git"), store} {
				before := files
				if err := filepath.WalkDir(dir, read); err != nil || files == before {
					t.Fatalf("%d files of %s read, %v", files-before, dir, err)
				}
			}
			if left, _ := filepath.Glob(filepath.Join(ws, "*")); len(left) != 2 {
				t.Errorf("the workspace holds %q, want repo and proofs alone", left)
			}
		})
	}
	if n := refused.Load(); n != 0 {
		t.Fatalf("%d requests without the read token", n)
	}
}

// Each entry starts on the repository as fetched: what an earlier entry's
// code did to the refs, HEAD, the config, the index and the files of .git is
// gone, also when it closed a directory to its own user.
func TestAProofsEntrySeesNoGitStateOfTheOneBefore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string { return gitRun(t, args...) }
	seed, remote := t.TempDir(), filepath.Join(t.TempDir(), "remote.git")
	run("init", "-q", "-b", "main", seed)
	commit := func(name, content string) string {
		if err := os.WriteFile(filepath.Join(seed, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		run("-C", seed, "add", "-A")
		run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", name)
		return run("-C", seed, "rev-parse", "HEAD")
	}
	const check = `set -e
if [ "$2" = ./spoil ]; then
	git update-ref refs/remotes/origin/main HEAD
	git update-ref refs/heads/extra HEAD
	git checkout -q --detach HEAD~1
	git config diff.external true
	mkdir -p .git/hooks .git/info .git/shut/in
	echo 'exit 1' >.git/hooks/pre-commit
	echo '* binary' >.git/info/attributes
	echo /nowhere >>.git/objects/info/alternates
	git rm -q --cached a.txt
	chmod 0 .git/shut
	exit 0
fi
echo "head $(git rev-parse HEAD)"
echo "changed $(git diff --name-only origin/main...HEAD | xargs)"
echo "refs $(git for-each-ref --format='%(refname)' | xargs)"
echo "files $(git ls-files | xargs)"
echo "external $(git config diff.external || echo none)"
for f in hooks/pre-commit info/attributes shut; do [ ! -e ".git/$f" ] || echo "left $f"; done
wc -l <.git/objects/info/alternates | xargs echo alternates
`
	commit("a.txt", "a\n")
	base := commit("check", check)
	head := commit("b.txt", "b\n")
	run("clone", "-q", "--bare", seed, remote)
	run("-C", remote, "update-ref", "refs/pull/9/head", head)
	run("-C", remote, "update-ref", "refs/heads/main", base)
	reproEnvs(t, remote, head, "true")
	proofsEnvs(t)
	t.Setenv("MERGES_INTO", "main")
	t.Setenv("GIT_STORE", t.TempDir())
	ws := t.TempDir()
	if code := runReproFetch(nolog, ws); code != 0 || fetched(ws) != nil {
		t.Fatalf("fetch exit %d, %v", code, fetched(ws))
	}
	var got emitted
	proofs(ws, []harness.Proof{{ID: "c0", Suite: "./read"}, {ID: "c1", Suite: "./spoil"}, {ID: "c2", Suite: "./read"}}, time.Now(), got.emit)
	runs := got.runs(t)
	want := "head " + head + "\nchanged b.txt\nrefs refs/heads/main refs/remotes/origin/HEAD refs/remotes/origin/main\nfiles a.txt b.txt check\nexternal none\nalternates 1\n"
	if len(runs) != 3 || runs[1].Exit != 0 {
		t.Fatalf("runs = %+v, want three and the second to spoil the repository", runs)
	}
	for _, i := range []int{0, 2} {
		if runs[i].Exit != 0 || runs[i].Output != want {
			t.Errorf("entry %d: exit %d, output:\n%s\nwant:\n%s", i, runs[i].Exit, runs[i].Output, want)
		}
	}
}

// proofsCheck is the check script of the proofs tests: it prints its
// arguments, the paths it got, whether it sees the bearer's hash and
// whether the message port at PROOFS_TEST_PORT answers, then writes a
// report naming the test (the suite's when none) and an artifact; suite
// ./none exits 2 first.
const proofsCheck = `printf 'argc=%s %s\n' "$#" "$*"
printf 'report=%s\nartifacts=%s\n' "$CHECK_REPORT" "$CHECK_ARTIFACTS"
printf 'hash=%s\n' "${MESSAGE_TOKEN_SHA256-unset}"
if (exec 3<>"/dev/tcp/127.0.0.1/$PROOFS_TEST_PORT") 2>/dev/null; then echo port=open; else echo port=closed; fi
[ -d "$CHECK_ARTIFACTS" ] || exit 9
[ "$2" = ./none ] && exit 2
printf '<testsuites><testcase name="%s"></testcase></testsuites>' "${3:-suite}" >"$CHECK_REPORT"
printf 'seen %s' "$2" >"$CHECK_ARTIFACTS/page.txt"
`

// proofsWorkspace is a workspace whose repo holds check with script.
func proofsWorkspace(t *testing.T, script string) (ws, repo string) {
	t.Helper()
	ws = t.TempDir()
	repo = filepath.Join(ws, "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "check"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return ws, repo
}

func gunzip(t *testing.T, b []byte) string {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// emitted gathers the envelopes its emit gets.
type emitted []harness.WorkerEnvelope

func (e *emitted) emit(env harness.WorkerEnvelope) { *e = append(*e, env) }

// runs is the proof runs of e's envelopes, each of Type "proof".
func (e emitted) runs(t *testing.T) []harness.ProofRun {
	t.Helper()
	var runs []harness.ProofRun
	for _, env := range e {
		if env.Type != "proof" || env.Proof == nil {
			t.Fatalf("envelope %+v is no proof", env)
		}
		runs = append(runs, *env.Proof)
	}
	return runs
}

// proofRuns runs proofs in ws, a minute each within ten, and returns
// their runs.
func proofRuns(t *testing.T, ws string, proofs ...harness.Proof) []harness.ProofRun {
	t.Helper()
	var got emitted
	runProofList(proofsEnv{proofs: proofs, store: os.Getenv("GIT_STORE"), timeout: time.Minute, budget: 10 * time.Minute}, ws, time.Now(), got.emit)
	if len(got) != len(proofs) {
		t.Fatalf("%d envelopes for %d proofs", len(got), len(proofs))
	}
	return got.runs(t)
}

// proofsEnvs sets the proofs mode's environment: a minute an entry
// within ten.
func proofsEnvs(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{"REPRO_TIMEOUT": "60", "PROOFS_BUDGET": "600"} {
		t.Setenv(k, v)
	}
}

// The proofs mode runs bash check test per entry with its suite, and its name
// only when given. Each run has its own report path and artifacts directory.
func TestProofsRunCheckTestPerEntry(t *testing.T) {
	ws, repo := proofsWorkspace(t, proofsCheck)
	proofsEnvs(t)
	var got emitted
	closing := proofs(ws, []harness.Proof{{ID: "a", Suite: "./a", Name: "TestA"}, {ID: "all", Suite: "./..."}, {ID: "none", Suite: "./none"}}, time.Now(), got.emit)
	if want := (harness.WorkerEnvelope{Type: "proofs", Proofs: &harness.Proofs{}}); !reflect.DeepEqual(closing, want) {
		t.Fatalf("closing envelope = %+v", closing)
	}
	runs := got.runs(t)
	if len(runs) != 3 {
		t.Fatalf("runs = %+v", runs)
	}
	for i, want := range []struct {
		id, first, report string
		exit              int
		artifacts         map[string][]byte
	}{
		{"a", "argc=3 test ./a TestA", `<testsuites><testcase name="TestA"></testcase></testsuites>`, 0, map[string][]byte{"page.txt": []byte("seen ./a")}},
		{"all", "argc=2 test ./...", `<testsuites><testcase name="suite"></testcase></testsuites>`, 0, map[string][]byte{"page.txt": []byte("seen ./...")}},
		{"none", "argc=2 test ./none", "", 2, nil},
	} {
		r := runs[i]
		if r.ID != want.id || r.Exit != want.exit || !r.Started || strings.SplitN(r.Output, "\n", 2)[0] != want.first {
			t.Errorf("run %d = %+v, want id %s, exit %d, first line %q", i, r, want.id, want.exit, want.first)
		}
		if want.report == "" && r.Report != nil {
			t.Errorf("%s: report %q, want none", r.ID, gunzip(t, r.Report))
		}
		if want.report != "" && (r.Report == nil || gunzip(t, r.Report) != want.report) {
			t.Errorf("%s: report %q, want %q", r.ID, r.Report, want.report)
		}
		if !reflect.DeepEqual(r.Artifacts, want.artifacts) {
			t.Errorf("%s: artifacts %q, want %q", r.ID, r.Artifacts, want.artifacts)
		}
	}
	paths := map[string]bool{}
	for _, r := range runs {
		for _, line := range strings.Split(r.Output, "\n") {
			for _, key := range []string{"report=", "artifacts="} {
				if p, ok := strings.CutPrefix(line, key); ok {
					if rel, err := filepath.Rel(repo, p); err != nil || !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
						t.Errorf("%s: %s%s lies in the tree", r.ID, key, p)
					}
					paths[p] = true
				}
			}
		}
	}
	if len(paths) != 6 {
		t.Errorf("paths = %v, want six distinct", paths)
	}
}

// A gate's result cannot be faked by a program an agent planted: the repro
// runs under the image's /bin/sh, the check under the image's /bin/bash, and
// only the tree's own check runs, though the PATH leads with the agent's
// directory.
func TestAPlantedProgramFakesNoResult(t *testing.T) {
	planted := t.TempDir()
	marker := filepath.Join(t.TempDir(), "planted-ran")
	for _, name := range []string{"sh", "bash", "check"} {
		if err := os.WriteFile(filepath.Join(planted, name), []byte("#!/bin/sh\ntouch "+marker+"\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", planted+":"+os.Getenv("PATH"))
	if got := reproduce(reproEnv{command: "exit 3", timeout: 10 * time.Second}, t.TempDir()); got.Exit != 3 {
		t.Errorf("repro = %+v, want exit 3", got)
	}
	ws, _ := proofsWorkspace(t, "exit 3\n")
	if r := proofRuns(t, ws, harness.Proof{ID: "a", Suite: "./a"})[0]; r.Exit != 3 {
		t.Errorf("check = %+v, want exit 3", r)
	}
	ws = t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "repo"), 0o700); err != nil {
		t.Fatal(err)
	}
	if r := proofRuns(t, ws, harness.Proof{ID: "a", Suite: "./a"})[0]; r.Exit != 127 {
		t.Errorf("check of a tree without one = %+v, want exit 127", r)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a planted program ran")
	}
}

// loopbackPort hands servePort a listener on a free loopback port in place
// of the worker's fixed message port, for t's one servePort, and answers
// its address.
func loopbackPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	old := listenPort
	listenPort = func() (net.Listener, error) { return ln, nil }
	t.Cleanup(func() {
		listenPort = old
		ln.Close()
	})
	return ln.Addr().String()
}
