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
	"slices"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func setRequiredEnv(t *testing.T) {
	t.Helper()
	for name, val := range map[string]string{
		"TASK_ID": "t1", "REPOSITORY": "sf/repo", "STEP": "coding",
		"BRANCH": "factory/t1", "PUSH_URL": "https://example/fork.git", "GATEWAY_URL": "http://gw",
		"TOKEN_FILE": "/tmp/token", "MODEL": "openrouter/x", "ANSWER_TOKENS": "100", "HEADROOM_TOKENS": "10", "STEPS": "200", "LINE_BOUND": "100",
		"MESSAGE_TOKEN_SHA256": testMessageHash, "EGRESS_CANARY": "example.com:443", "EGRESS_DIRECT_IP": "192.0.2.7:443",
		// the worker's own sandbox exports every other variable a start
		// reads, and a test that runs there inherits them: each is empty
		// unless a test sets it. The seeded repos hold no REPO_SHA commit
		"REPO_SHA": "", "SESSION_ID": "", "START_WIP": "", "STRONGER_MODEL": "",
		"AUTHOR": "", "AUTHOR_STANDING": "", "CARD_ROLE": "", "DOCS_DIR": "", "COMPANION_DIRS": "", "FACTS": "",
		"MODE": "", "REPORT_GUIDE": "", "FINDINGS": "", "ANSWERS": "", "POSTER_INFO": "", "TOOLS": "",
		"DIRECTORIES": "", "MIGRATION_GLOBS": "", "PIN_FILES": "", "LEFT_OUT": "", "IMAGE_MANIFEST": "", "OTEL_EXPORTER_OTLP_ENDPOINT": "", "MAP_CHECK": "",
		"STEP_CHANGE": "",
		// a start puts its executable's directory first on PATH
		"PATH": os.Getenv("PATH"),
	} {
		t.Setenv(name, val)
	}
}

// The pod's harness volume holds the worker's executable, opencode beside
// it and the opencode bake one level up, in any image: opencode resolves
// to the one beside the worker, ahead of an agent-writable directory on
// PATH, and the bake fills a HOME without an opencode config; a HOME
// with one keeps it.
func TestUseHarnessBesideTheExecutable(t *testing.T) {
	root := t.TempDir()
	bin, bake, planted := filepath.Join(root, "bin"), filepath.Join(root, "opencode-home", ".config", "opencode"), t.TempDir()
	for _, dir := range []string{bin, bake} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range map[string]string{
		filepath.Join(bin, "opencode"):      "#!/bin/sh\n",
		filepath.Join(planted, "opencode"):  "#!/bin/sh\n",
		filepath.Join(bake, "package.json"): `{"dependencies":{"@opencode-ai/plugin":"1.18.32"}}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", planted+":/usr/bin:/bin")
	home := t.TempDir()
	if err := useHarness(filepath.Join(bin, "agent-worker"), home); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("PATH"); got != bin+":"+planted+":/usr/bin:/bin" {
		t.Errorf("PATH = %q, want the executable's directory first", got)
	}
	if got, err := exec.LookPath("opencode"); err != nil || got != filepath.Join(bin, "opencode") {
		t.Errorf("opencode resolves to %q (%v), want %s", got, err, filepath.Join(bin, "opencode"))
	}
	if got, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "package.json")); err != nil ||
		string(got) != `{"dependencies":{"@opencode-ai/plugin":"1.18.32"}}` {
		t.Errorf("restored config = %q (%v), want the bake's package.json", got, err)
	}

	configured := t.TempDir()
	own := filepath.Join(configured, ".config", "opencode")
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := useHarness(filepath.Join(bin, "agent-worker"), configured); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(own); err != nil || len(entries) != 0 {
		t.Errorf("a HOME with an opencode config holds %v (%v) after the start, want it kept as it was", entries, err)
	}
}

// A malformed FINDINGS must fail loudly, not silently become a first
// attempt with no findings.
func TestLoadEnvRejectsMalformedFindings(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("FINDINGS", "not json")
	if _, err := loadEnv(); err == nil {
		t.Fatal("want an error for malformed FINDINGS, got nil")
	}
}

// Roadmap 237: LEFT_OUT, factoryd's notes on what the env could not
// carry, reaches the worker as a list for the brief.
func TestLoadEnvReadsWhatWasLeftOut(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("LEFT_OUT", `["1 of the 33 findings, the oldest"]`)
	e, err := loadEnv()
	if err != nil || !slices.Equal(e.leftOut, []string{"1 of the 33 findings, the oldest"}) {
		t.Fatalf("leftOut = %q, %v; want the note", e.leftOut, err)
	}
}

// IMAGE_MANIFEST, what the session's project image holds, reaches the
// brief; absent, the session runs the factory's image.
func TestLoadEnvReadsTheImage(t *testing.T) {
	setRequiredEnv(t)
	if e, err := loadEnv(); err != nil || e.image != nil {
		t.Fatalf("no IMAGE_MANIFEST: %+v, %v; want the factory's image", e.image, err)
	}
	setRequiredEnv(t)
	t.Setenv("IMAGE_MANIFEST", `{"tools":["chromium"],"egress":["cdn.example.org"]}`)
	e, err := loadEnv()
	if err != nil || e.image == nil || !slices.Equal(e.image.Tools, []string{"chromium"}) || !slices.Equal(e.image.Egress, []string{"cdn.example.org"}) {
		t.Fatalf("image = %+v, %v; want chromium reaching cdn.example.org", e.image, err)
	}
	setRequiredEnv(t)
	t.Setenv("IMAGE_MANIFEST", "not json")
	if _, err := loadEnv(); err == nil || !strings.Contains(err.Error(), "IMAGE_MANIFEST") {
		t.Fatalf("malformed IMAGE_MANIFEST: %v, want an error naming it", err)
	}
}

// STEP_CHANGE, the project's change to the session's step, reaches the
// worker as factoryd wrote it; absent, the step's profile is unchanged.
func TestLoadEnvReadsTheStepChange(t *testing.T) {
	setRequiredEnv(t)
	if e, err := loadEnv(); err != nil || !reflect.DeepEqual(e.stepChange, policy.StepChange{}) {
		t.Fatalf("no STEP_CHANGE: %+v, %v; want the zero change", e.stepChange, err)
	}
	want := policy.StepChange{RemoveTools: []string{"outline", "uses"}, AddSkills: []string{"coding/code-reading"}, RemoveSkills: []string{"coding/debugging"}}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	setRequiredEnv(t)
	t.Setenv("STEP_CHANGE", string(raw))
	e, err := loadEnv()
	if err != nil || !reflect.DeepEqual(e.stepChange, want) {
		t.Fatalf("STEP_CHANGE %s: %+v, %v; want %+v", raw, e.stepChange, err, want)
	}
	setRequiredEnv(t)
	t.Setenv("STEP_CHANGE", `{"remove_tools":"outline"}`)
	if _, err := loadEnv(); err == nil || !strings.HasPrefix(err.Error(), "STEP_CHANGE: ") {
		t.Fatalf("malformed STEP_CHANGE: %v, want an error naming it", err)
	}
}

// The stronger model reaches opencode from factoryd's STRONGER_MODEL.
func TestLoadEnvReadsTheStrongerModel(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("STRONGER_MODEL", "factory/big")
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	if e.strongerModel != "factory/big" {
		t.Fatalf("stronger = %q, want the env value", e.strongerModel)
	}
}

// The repository map's check command reaches the session from factoryd's
// MAP_CHECK: the check tool's command where the clone has no check file.
func TestLoadEnvReadsTheMapsCheck(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("MAP_CHECK", "go test ./...")
	if e, err := loadEnv(); err != nil || e.mapCheck != "go test ./..." {
		t.Fatalf("mapCheck = %q, %v; want go test ./...", e.mapCheck, err)
	}
}

// The step cap reaches opencode's config from factoryd's STEPS; a session
// without one must not run uncapped.
func TestLoadEnvStepCap(t *testing.T) {
	setRequiredEnv(t)
	e, err := loadEnv()
	if err != nil || e.steps != 200 {
		t.Fatalf("steps = %d, %v; want 200", e.steps, err)
	}
	for _, v := range []string{"", "0", "-3", "many"} {
		setRequiredEnv(t) // loadEnv unsets the tokens
		t.Setenv("STEPS", v)
		if _, err := loadEnv(); err == nil || !strings.Contains(err.Error(), "STEPS") {
			t.Errorf("STEPS=%q: err = %v, want a STEPS error", v, err)
		}
	}
}

func TestLoadEnvFindingsAbsentMeansFirstAttempt(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("FINDINGS", "")
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	if e.findings != nil {
		t.Fatalf("findings = %v, want nil", e.findings)
	}
}

func TestLoadEnvParsesFindings(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("FINDINGS", `["missing test", "wrong error code"]`)
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	if len(e.findings) != 2 || e.findings[0] != "missing test" || e.findings[1] != "wrong error code" {
		t.Fatalf("findings = %v", e.findings)
	}
}

// The card's directories (DIRECTORIES) become the brief's map, read from
// the clone: a hand-filed card's internal/console and internal/policy, the
// second not in the repository.
func TestCardMapReadsTheClone(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("DIRECTORIES", `["internal/console","internal/policy"]`)
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "internal", "console"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "internal", "console", "chat.go"), []byte("// Package console serves the board.\npackage console\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := cardMap(repo, e.directories)
	want := "Repository map of the card's directories (guidance, not a boundary) at the commit this session starts from, each file with its first doc line:\n" +
		"internal/console/chat.go: Package console serves the board.\ninternal/policy/: not in the repository"
	if err != nil || got != want {
		t.Fatalf("map = %q, %v; want %q", got, err, want)
	}
	if got, err := cardMap(repo, nil); got != "" || err != nil {
		t.Fatalf("no directories: map = %q, %v; want none", got, err)
	}
}

// A report session's finished map (REPO_MAP) is the planner's brief map and
// replaces the one the worker reads from DIRECTORIES.
func TestLoadEnvReadsAFinishedRepoMap(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("MODE", "report")
	t.Setenv("REPO_MAP", "Repository map:\n- cmd: the binaries")
	e, err := loadEnv()
	if err != nil || e.repoMap != "Repository map:\n- cmd: the binaries" {
		t.Fatalf("repoMap = %q, %v", e.repoMap, err)
	}
}

// A resumed session starts from the branch head an earlier session pushed
// to the fork: the base clone from the task's repository lacks it, so the
// worker fetches the branch from the fork before the checkout.
func TestCloneBaseFetchesAResumedHeadFromTheFork(t *testing.T) {
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed, remote, fork := t.TempDir(), filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "fork.git")
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	run("-C", seed, "checkout", "-q", "-b", "factory/t1")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "attempt 1")
	run("-C", seed, "push", "-q", fork, "factory/t1")
	head := run("-C", seed, "rev-parse", "HEAD")

	e := workerEnv{taskID: "t1", repoSHA: head, branch: "factory/t1", repoURL: remote, pushURL: fork}
	dir := filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	if base, _, err := prepareRepo(dir, e); err != nil || base != head {
		t.Fatalf("prepareRepo = (%s, %v), want the fork's branch head %s", base, err, head)
	}
}

// A revived task whose pull request closed and whose branch left the fork
// resumes from the head the task's repository keeps as refs/pull/<n>/head
// (roadmap 214); with no pull request to read, or none holding the start,
// the clone fails naming where it looked. The remotes are file:// URLs: a
// plain path clone would copy every object, the pull request's included.
func TestCloneBaseRecoversAClosedPullRequestsHead(t *testing.T) {
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed, remote, fork := t.TempDir(), filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "fork.git")
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	run("-C", seed, "checkout", "-q", "-b", "factory/t1")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "attempt 1")
	run("-C", seed, "push", "-q", remote, "factory/t1:refs/pull/7/head")
	head := run("-C", seed, "rev-parse", "HEAD")

	e := workerEnv{taskID: "t1", repoSHA: head, branch: "factory/t1", repoURL: "file://" + remote, pushURL: "file://" + fork, taskPR: "7"}
	dir := filepath.Join(t.TempDir(), "repo")
	if err := cloneBase(e, dir); err != nil {
		t.Fatal(err)
	}
	if base, _, err := prepareRepo(dir, e); err != nil || base != head {
		t.Fatalf("prepareRepo = (%s, %v), want the pull request's head %s", base, err, head)
	}

	e.taskPR = ""
	if err := cloneBase(e, filepath.Join(t.TempDir(), "repo")); err == nil || !strings.Contains(err.Error(), "the start "+head+" is on no branch the session can fetch") {
		t.Fatalf("no pull request: err = %v, want the start named", err)
	}
	e.taskPR = "8"
	if err := cloneBase(e, filepath.Join(t.TempDir(), "repo")); err == nil || !strings.Contains(err.Error(), "nor pull request #8's head") {
		t.Fatalf("no such pull request: err = %v, want both places named", err)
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

// The worker container starts with no Forgejo token: the clone init
// container holds the read token, and the push token arrives on POST /push
// once the agent is gone. A token the worker gets carries into no git
// config file.
func TestTokenStaysOutOfEnvAndGitConfig(t *testing.T) {
	for k, v := range map[string]string{
		"TASK_ID": "t1", "REPOSITORY": "sf/r", "BRANCH": "b", "PUSH_URL": "https://example/fork.git",
		"GATEWAY_URL": "http://gw", "TOKEN_FILE": "/tok", "MODEL": "m", "STEP": "coding",
		"ANSWER_TOKENS": "1", "HEADROOM_TOKENS": "1", "STEPS": "1", "LINE_BOUND": "0", "MESSAGE_TOKEN_SHA256": testMessageHash,
		"EGRESS_CANARY": "example.com:443", "EGRESS_DIRECT_IP": "192.0.2.7:443",
	} {
		t.Setenv(k, v)
	}
	src := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", src},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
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

// The clone init container (MODE=clone) alone holds the read token, on the
// task's repository and the bot's fork: it clones the repository into the
// workspace, fetches a resumed session's branch head from the fork and a
// carried pull request's head from the repository with that same token, and
// leaves no token in the clone's config. A failed
// clone exits 0 and leaves its failure, scrubbed of the token, for the
// worker container to report.
func TestCloneModeClones(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	backend := filepath.Join(run("--exec-path"), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Fatalf("git-http-backend: %v", err)
	}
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

	var refused int
	git := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Basic auth for x-access-token:r3ad-tok, base64 derived by hand
		if r.Header.Get("Authorization") != "Basic eC1hY2Nlc3MtdG9rZW46cjNhZC10b2s=" {
			refused++
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		git.ServeHTTP(w, r)
	}))
	defer srv.Close()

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
	if refused != 0 {
		t.Fatalf("%d requests without the read token", refused)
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

// A replan's planner clones the old cards' branches from the fork with
// the read token, each under its local name: a branch the fork does not
// hold is logged and left out, and the clone goes on. An entry that is
// not two plain branch names is refused before anything is cloned.
func TestCloneFetchesTheOldBranches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	root, seed := t.TempDir(), t.TempDir()
	remote, fork := filepath.Join(root, "repo.git"), filepath.Join(root, "fork.git")
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	head := run("-C", seed, "rev-parse", "HEAD")
	run("-C", seed, "checkout", "-q", "-b", "factory/t-ui")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "the ui so far")
	run("-C", seed, "push", "-q", fork, "factory/t-ui")
	c7 := run("-C", seed, "rev-parse", "HEAD")

	var refused int
	git := &cgi.Handler{Path: filepath.Join(run("--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Basic auth for x-access-token:r3ad-tok, base64 derived by hand
		if r.Header.Get("Authorization") != "Basic eC1hY2Nlc3MtdG9rZW46cjNhZC10b2s=" {
			refused++
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		git.ServeHTTP(w, r)
	}))
	defer srv.Close()
	clone := func(branches string) (string, []string) {
		t.Helper()
		for k, v := range map[string]string{"MODE": "clone", "REPO_URL": srv.URL + "/repo.git", "PUSH_URL": srv.URL + "/fork.git",
			"REPO_SHA": head, "BRANCH": "factory/t-plan", "REPO_TOKEN": "r3ad-tok", "BRANCHES": branches} {
			t.Setenv(k, v)
		}
		ws := t.TempDir()
		var logged []string
		if code := runClone(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }, ws); code != 0 {
			t.Fatalf("clone exit %d", code)
		}
		return ws, logged
	}

	ws, logged := clone("factory/t-ui:card/31 factory/gone:card/32")
	if err := fetched(ws); err != nil {
		t.Fatalf("the clone failed: %v", err)
	}
	repo := filepath.Join(ws, "repo")
	if got := run("-C", repo, "rev-parse", "card/31"); got != c7 {
		t.Fatalf("card/31 = %s, want the fork's factory/t-ui at %s", got, c7)
	}
	if out, err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "-q", "refs/heads/card/32").CombinedOutput(); err == nil {
		t.Fatalf("card/32 is in the clone at %s, want none: the fork holds no factory/gone", out)
	}
	if len(logged) != 1 || !strings.HasPrefix(logged[0], "branch factory/gone is not on the fork: ") || strings.Contains(logged[0], "r3ad-tok") {
		t.Fatalf("logged %q, want the missing branch named once, without the token", logged)
	}
	if got := run("-C", repo, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD = %s, want the base %s", got, head)
	}
	if refused != 0 {
		t.Fatalf("%d requests without the read token", refused)
	}

	for _, bad := range []string{"a:../b", "a", "a:b:c", "factory/t-ui:card/31 a:b;c"} {
		ws, _ := clone(bad)
		err := fetched(ws)
		if err == nil || !strings.Contains(err.Error(), "BRANCHES") {
			t.Fatalf("BRANCHES=%q: the clone's failure is %v, want one naming BRANCHES", bad, err)
		}
		if _, err := os.Stat(filepath.Join(ws, "repo")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("BRANCHES=%q: a clone exists (%v), want none", bad, err)
		}
	}
}

// The clone init container tries once and leaves its failure for the
// session's start: one on the way to Forgejo, a 5xx or a network error, is
// transient, which the session activity's retry answers; a repository,
// ref or commit that is missing is not, and goes to a human at once.
func TestCloneModeLeavesATransientFailureForTheRetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	root, seed := t.TempDir(), t.TempDir()
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, filepath.Join(root, "repo.git"))
	head := run("-C", seed, "rev-parse", "HEAD")
	git := &cgi.Handler{Path: filepath.Join(run("--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	for name, tc := range map[string]struct {
		down      bool   // Forgejo answers 502
		repo      string // the repository asked for
		failed    string // in the failure the session reads
		transient bool
	}{
		"Forgejo down":      {down: true, repo: "repo.git", failed: "The requested URL returned error: 502", transient: true},
		"a missing project": {repo: "missing.git", failed: "not found"},
	} {
		t.Run(name, func(t *testing.T) {
			tries := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/info/refs") {
					tries++
				}
				if tc.down {
					http.Error(w, "upstream down", http.StatusBadGateway)
					return
				}
				git.ServeHTTP(w, r)
			}))
			defer srv.Close()
			for k, v := range map[string]string{"MODE": "clone", "REPO_URL": srv.URL + "/" + tc.repo, "REPO_SHA": head, "BRANCH": "factory/t1", "REPO_TOKEN": "r3ad-tok"} {
				t.Setenv(k, v)
			}
			ws := t.TempDir()
			if code := runClone(nolog, ws); code != 0 {
				t.Fatalf("clone exit %d, want 0: the worker reports the failure", code)
			}
			err := fetched(ws)
			if tries != 1 || err == nil || !strings.Contains(err.Error(), tc.failed) || errors.As(err, new(transient)) != tc.transient {
				t.Fatalf("%d clones, fetched = %v; want one clone and a failure with %q, transient %v", tries, err, tc.failed, tc.transient)
			}
		})
	}
}

// Git's reports of a fetch that failed on the way to Forgejo, a 5xx or a
// network error, are transient; a refused request (4xx) and a repository,
// ref or commit that is missing are not.
func TestTransientFetchFailures(t *testing.T) {
	const clone = "git clone -q http://forgejo:3000/sf/repo.git /workspace/repo: exit status 128: "
	for text, want := range map[string]bool{
		clone + "fatal: unable to access 'http://forgejo:3000/sf/repo.git/': The requested URL returned error: 502":                                                                                                     true,
		clone + "error: RPC failed; HTTP 500 curl 22 The requested URL returned error: 500\nfatal: expected flush after ref listing":                                                                                    true,
		clone + "fatal: unable to access 'http://forgejo:3000/sf/repo.git/': Failed to connect to forgejo port 3000 after 2 ms: Couldn't connect to server":                                                             true,
		clone + "fatal: unable to access 'http://forgejo:3000/sf/repo.git/': Could not resolve host: forgejo":                                                                                                           true,
		clone + "error: RPC failed; curl 56 Recv failure: Connection reset by peer\nfatal: early EOF":                                                                                                                   true,
		clone + "fatal: the remote end hung up unexpectedly":                                                                                                                                                            true,
		clone + "remote: Not found.\nfatal: repository 'http://forgejo:3000/sf/repo.git/' not found":                                                                                                                    false,
		clone + "fatal: unable to access 'http://forgejo:3000/sf/repo.git/': The requested URL returned error: 403":                                                                                                     false,
		"the start abc123 is on no branch the session can fetch: git fetch -q http://forgejo:3000/factory-agent/repo.git refs/heads/factory/t1: exit status 128: fatal: couldn't find remote ref refs/heads/factory/t1": false,
		"pull request #8's head does not hold the start abc123, and the fork's branch factory/t1 is gone":                                                                                                               false,
		"REPO_URL is required": false,
	} {
		if got := transientFetch(errors.New(text)); got != want {
			t.Errorf("transientFetch(%q) = %v, want %v", text, got, want)
		}
	}
}

// A session whose start fails before the harness runs leaves a result
// naming the failed step, in Step and in its summary, and the step's
// error, whatever the step: the card reads why, not a pod that exited
// without a result. The init checks are the first step; the clone's
// failure is the text its init container left in the workspace; an error
// too long for factoryd's 1 MiB log line is cut with its size. A sandbox
// more open than its policy fails the egress probe, before the clone is
// read; a gateway that does not answer it, as while it restarts, fails it
// as transient.
func TestSessionStartFailureLeavesAResult(t *testing.T) {
	const cloneErr = "git clone -q http://forgejo/sf/repo.git /workspace/repo: exit status 128: fatal: repository 'http://forgejo/sf/repo.git/' not found"
	const cloneDown = "git clone -q http://forgejo/sf/repo.git /workspace/repo: exit status 128: fatal: unable to access 'http://forgejo/sf/repo.git/': The requested URL returned error: 502"
	huge := strings.Repeat("\x01", 2<<20)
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
		// "clone: " and 2 MiB, cut at 16 KiB
		"huge clone error": {taskID: "t1", probe: closed, fetchFailed: huge, step: "clone",
			want: "start failed: clone: " + huge[:16384-7] + "… (cut from 2097159 bytes)"},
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

// The worker pushes one commit of its own on the session's start commit:
// the agent's work, committed or not, is its tree; the agent's own commits
// and their messages never reach the branch, and the subject, the issue's
// title, is sanitised. A resumed session's start is the work in progress
// an earlier session pushed, which stays the parent. The commit's trailers
// name the agent's role, the task, the session and the issue author
// behind it (roadmap 41), as git reads them back; a trailer the agent
// wrote into its own commit is gone. An agent that orphaned its history is
// refused with the reset that puts its files back on the start, and after
// that reset its work lands.
func TestCommitAndPushSquashesOnTheStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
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

			commit, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			if tc.refused != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.refused) || !strings.Contains(err.Error(), "`git reset --soft "+tc.start[:7]+"`") {
					t.Fatalf("commitAndPush = %q, %v; want %q naming the reset onto the start", commit, err, tc.refused)
				}
				run("-C", dir, "reset", "-q", "--soft", tc.start[:7])
				commit, err = commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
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

// An agent that pulls main mid-session (merge or rebase) must not push
// main's newer commits as its own: the pushed commit sits on the newest main
// commit its HEAD holds, next to a resumed session's work in progress, so
// the pull request's diff is the agent's change only. Main's change to
// .forgejo/ comes with the pull and is not the agent's. Main is the
// clone's origin/HEAD, recorded before the agent starts: the worker
// container holds no read token to fetch it again.
func TestCommitAndPushKeepsPulledMainOutOfTheChange(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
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

			commit, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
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

// An agent that resets its HEAD behind the session's start, onto the card's
// commit before the start's sync with main, holds files without main's
// commits the start already holds. The pushed commit stays on the start, so
// its tree is the start's main content plus the agent's own change: main's
// lines are not reverted, and the bound measures the card's lines alone, so
// a small revert, 4 lines against main without the sync (own.txt's 2,
// a.txt's 2), does not pass the bound unseen, and a large one, 87 (own.txt's
// 6, a.txt's 81), does not trip it. An agent that adds nothing past the
// reset has nothing to push.
func TestCommitAndPushRestoresMainAnAgentResetBehindTheStart(t *testing.T) {
	lines := func(n int, word string) string { return strings.Repeat(word+"\n", n) }
	for _, tc := range []struct {
		name      string
		own, main string // own.txt the card adds, a.txt main's m1 writes
		more      string // what the agent appends to own.txt after its reset
		bound     int
	}{
		{name: "a revert within the bound", own: "own\n", main: "a2\n", more: "more\n", bound: 5},
		{name: "a revert over the bound", own: lines(5, "own"), main: lines(80, "main"), more: "more\n", bound: 10},
		{name: "nothing past the reset", own: "own\n", main: "a2\n", bound: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/" + strings.ReplaceAll(tc.name, " ", "-")
			dir, e, s, m1 := seedResetBehindTheStart(t, branch,
				func(dir string) { os.WriteFile(filepath.Join(dir, "own.txt"), []byte(tc.own), 0o644) },
				func(dir string) { os.WriteFile(filepath.Join(dir, "a.txt"), []byte(tc.main), 0o644) })
			os.WriteFile(filepath.Join(dir, "own.txt"), []byte(tc.own+tc.more), 0o644)
			e.lineBound = tc.bound

			commit, err := commitAndPush(dir, e, s, m1, func() error { return nil }, fixedToken("t"))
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

// The work guide asks an agent to write its reproduction as a scratch test
// named zz_repro_*_test.go; that file is the agent's evidence, not the
// change. The worker commits the agent's work tree, so it must leave the
// scratch file out of the pushed commit, and push nothing when the only
// change is a scratch file.
func TestCommitAndPushLeavesScratchReproTestsOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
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

			commit, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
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
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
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
	commit, err := commitAndPush(dir, e, base, mainHead, func() error {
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

// Forgejo's protected_file_patterns rejects every new factory/* branch
// outright, so branch protection cannot keep an agent from editing a
// workflow directory: the worker itself must refuse the
// push, by comparing the tree entries of .forgejo, .gitea and .github,
// never by parsing a diff's path listing. A test the head drops is the
// review's to judge, never a reason to refuse the push.
func TestCommitAndPushRefusesWorkflowDirChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	os.MkdirAll(filepath.Join(seed, ".forgejo", "workflows"), 0o755)
	os.WriteFile(filepath.Join(seed, ".forgejo", "workflows", "pr.yml"), []byte("gate: true\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "a_test.go"), []byte("package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n\nfunc TestB(t *testing.T) {}\n"), 0o644)
	run("-C", seed, "add", "-A")
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	sha := run("-C", seed, "rev-parse", "HEAD")

	commitAll := func(dir string) {
		run("-C", dir, "add", "-A")
		run("-C", dir, "commit", "-q", "-m", "agent")
	}
	write := func(dir string, rel ...string) {
		path := filepath.Join(append([]string{dir}, rel...)...)
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte("evil: true\n"), 0o644)
	}
	for _, tc := range []struct {
		name       string
		agent      func(dir string)
		wantRefuse string // the directory the refusal must name; "" = the push goes through
	}{
		{name: "agent-commit-edits-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			write(dir, ".forgejo", "workflows", "pr.yml")
			commitAll(dir)
		}},
		{name: "leftover-change-touches-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
			commitAll(dir)
			write(dir, ".forgejo", "config.yml")
		}},
		{name: "non-ascii-name-under-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			write(dir, ".forgejo", "workflows", "b\u00f6se \"pr\".yml")
			commitAll(dir)
		}},
		{name: "rename-out-of-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			run("-C", dir, "mv", ".forgejo/workflows/pr.yml", "pr.yml")
			commitAll(dir)
		}},
		{name: "new-github-workflow", wantRefuse: ".github", agent: func(dir string) {
			write(dir, ".github", "workflows", "x.yml")
			commitAll(dir)
		}},
		{name: "new-gitea-workflow", wantRefuse: ".gitea", agent: func(dir string) {
			write(dir, ".gitea", "workflows", "x.yml")
			commitAll(dir)
		}},
		{name: "case-variant-beside-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			write(dir, ".FORGEJO", "workflows", "x.yml")
			commitAll(dir)
		}},
		{name: "symlink-replaces-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			run("-C", dir, "mv", ".forgejo", "ci")
			os.Symlink("ci", filepath.Join(dir, ".forgejo"))
			commitAll(dir)
		}},
		{name: "write-through-a-symlink-into-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			os.Symlink(".forgejo", filepath.Join(dir, "ci"))
			write(dir, "ci", "workflows", "pr.yml")
			commitAll(dir)
		}},
		{name: "lookalike-path-is-not-forgejo", agent: func(dir string) {
			write(dir, ".forgejo-lookalike", "x")
			commitAll(dir)
		}},
		{name: "a-lost-test-passes", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n"), 0o644)
			commitAll(dir)
		}},
		{name: "unrelated-change-passes", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
			commitAll(dir)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/" + tc.name
			e := workerEnv{taskID: "t1", title: "o", repoSHA: sha, branch: branch, repoURL: remote, pushURL: remote}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil {
				t.Fatal(err)
			}
			tc.agent(dir)

			commit, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			remoteHead, _ := exec.Command("git", "-C", remote, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
			if tc.wantRefuse != "" {
				if err == nil {
					t.Fatalf("commitAndPush succeeded, commit = %q, want refusal", commit)
				}
				if !strings.Contains(err.Error(), tc.wantRefuse+"/") {
					t.Fatalf("error = %q, want it to name %s/", err, tc.wantRefuse)
				}
				if len(remoteHead) != 0 {
					t.Fatalf("remote branch = %q, want nothing pushed", remoteHead)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if commit == "" || strings.TrimSpace(string(remoteHead)) != commit {
				t.Fatalf("commit = %q, remote branch = %q, want the pushed HEAD", commit, remoteHead)
			}
		})
	}
}

// The guide's migration-name rule became a guard here (roadmap 186): the
// worker, trusted and running with the agent dead, refuses a push that
// adds a .sql file under a migration directory glob (a glob with ** in
// it) whose name is off the timestamped pattern. The refusal reaches the
// next session as a finding, like every no-push. An exact path glob
// (internal/policy/schema.sql) marks one file for review, not a
// directory of timestamped migrations, so it judges no name; an edited
// migration keeps its name. An added migration of the factory's schema
// that drops a column is refused by the additive rule beside it.
func TestCommitAndPushRefusesMisnamedMigrations(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	os.MkdirAll(filepath.Join(seed, "internal", "policy", "migrations"), 0o755)
	os.WriteFile(filepath.Join(seed, "internal", "policy", "migrations", "20260102030405_seed.sql"), []byte("create table x;\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "internal", "policy", "migrations", "0016_legacy.sql"), []byte("alter table x;\n"), 0o644)
	run("-C", seed, "add", "-A")
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	sha := run("-C", seed, "rev-parse", "HEAD")

	globs := []string{"internal/policy/migrations/**", "internal/policy/schema.sql"}
	commitAll := func(dir string) {
		run("-C", dir, "add", "-A")
		run("-C", dir, "commit", "-q", "-m", "agent")
	}
	add := func(dir string, content string, rel ...string) {
		path := filepath.Join(append([]string{dir}, rel...)...)
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(content), 0o644)
	}
	migrations := func(dir, name string) { add(dir, "select 1;\n", "internal", "policy", "migrations", name) }
	for _, tc := range []struct {
		name       string
		globs      []string
		agent      func(dir string)
		wantRefuse string // the path the refusal must name; "" = the push goes through
	}{
		{name: "next-number-refused", globs: globs, wantRefuse: "internal/policy/migrations/0017_add_users.sql", agent: func(dir string) {
			migrations(dir, "0017_add_users.sql")
			commitAll(dir)
		}},
		{name: "dashes-and-short-stamp-refused", globs: globs, wantRefuse: "internal/policy/migrations/20261012_add-users.sql", agent: func(dir string) {
			migrations(dir, "20261012_add-users.sql")
			commitAll(dir)
		}},
		{name: "timestamped-name-passes", globs: globs, agent: func(dir string) {
			migrations(dir, "20261012090000_add_users.sql")
			commitAll(dir)
		}},
		{name: "edited-legacy-migration-passes", globs: globs, agent: func(dir string) {
			add(dir, "alter table x, y;\n", "internal", "policy", "migrations", "0016_legacy.sql")
			commitAll(dir)
		}},
		{name: "exact-glob-judges-no-name", globs: globs, agent: func(dir string) {
			add(dir, "create table z;\n", "internal", "policy", "schema.sql")
			commitAll(dir)
		}},
		{name: "non-sql-under-globs-passes", globs: globs, agent: func(dir string) {
			add(dir, "the pattern\n", "internal", "policy", "migrations", "README.md")
			commitAll(dir)
		}},
		{name: "outside-globs-passes", globs: globs, agent: func(dir string) {
			add(dir, "select 1;\n", "db", "0017_add_users.sql")
			commitAll(dir)
		}},
		{name: "rename-into-bad-name-refused", globs: globs, wantRefuse: "internal/policy/migrations/0017_nextnum.sql", agent: func(dir string) {
			run("-C", dir, "mv", "internal/policy/migrations/0016_legacy.sql", "internal/policy/migrations/0017_nextnum.sql")
			commitAll(dir)
		}},
		{name: "non-ascii-name-refused", globs: globs, wantRefuse: "internal/policy/migrations/0017_café.sql", agent: func(dir string) {
			migrations(dir, "0017_café.sql")
			commitAll(dir)
		}},
		{name: "no-globs-passes", agent: func(dir string) {
			migrations(dir, "0017_add_users.sql")
			commitAll(dir)
		}},
		{name: "dropped-column-refused", globs: globs, wantRefuse: "internal/schema/migrations/factoryd/20261203120000_y_gone.sql", agent: func(dir string) {
			add(dir, "ALTER TABLE x DROP COLUMN y;\n", "internal", "schema", "migrations", "factoryd", "20261203120000_y_gone.sql")
			commitAll(dir)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/mig-" + tc.name
			e := workerEnv{taskID: "t1", title: "o", repoSHA: sha, branch: branch, repoURL: remote, pushURL: remote, migrationGlobs: tc.globs}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil {
				t.Fatal(err)
			}
			tc.agent(dir)

			commit, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			remoteHead, _ := exec.Command("git", "-C", remote, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
			if tc.wantRefuse != "" {
				if err == nil {
					t.Fatalf("commitAndPush succeeded, commit = %q, want refusal", commit)
				}
				if !strings.Contains(err.Error(), tc.wantRefuse) {
					t.Fatalf("error = %q, want it to name %q", err, tc.wantRefuse)
				}
				if len(remoteHead) != 0 {
					t.Fatalf("remote branch = %q, want nothing pushed", remoteHead)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if commit == "" || strings.TrimSpace(string(remoteHead)) != commit {
				t.Fatalf("commit = %q, remote branch = %q, want the pushed HEAD", commit, remoteHead)
			}
		})
	}
}

// MIGRATION_GLOBS reaches the worker as a JSON array like FINDINGS; a
// malformed value must fail loudly, not silently guard nothing.
func TestLoadEnvParsesMigrationGlobs(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("MIGRATION_GLOBS", `["internal/policy/migrations/**","internal/policy/schema.sql"]`)
	e, err := loadEnv()
	if err != nil || !slices.Equal(e.migrationGlobs, []string{"internal/policy/migrations/**", "internal/policy/schema.sql"}) {
		t.Fatalf("migrationGlobs = %v, %v; want the two globs", e.migrationGlobs, err)
	}
	setRequiredEnv(t) // loadEnv unsets the tokens
	t.Setenv("MIGRATION_GLOBS", "not json")
	if _, err := loadEnv(); err == nil {
		t.Fatal("want an error for malformed MIGRATION_GLOBS, got nil")
	}
}

func TestLoadEnvParsesPinFiles(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PIN_FILES", `["upstream-images.txt","Dockerfile"]`)
	e, err := loadEnv()
	if err != nil || !slices.Equal(e.pinFiles, []string{"upstream-images.txt", "Dockerfile"}) {
		t.Fatalf("pinFiles = %v, %v; want the two files", e.pinFiles, err)
	}
}

func TestCheckpointMeasuresTheAgentDiffWithoutRunningAgentPrograms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	run("init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("1\n2\n3\n"), 0o644)
	run("-C", seed, "add", "a.txt")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "base")
	run("clone", "-q", seed, dir)
	e := workerEnv{taskID: "t1", branch: "factory/t1"}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if stat, _, _, _, _, err := ck.diff(ctx); err != nil || stat != (diffStat{}) {
		t.Fatalf("untouched tree: stat = %+v, err = %v, want an empty diff", stat, err)
	}

	// the agent edits a line, adds a file (untracked), and the adapter's brief lands
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("1\nX\n3\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("n1\nn2\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "brief.json"), []byte("{}\n"), 0o600)
	stat, _, patch, _, _, err := ck.diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stat != (diffStat{Files: 2, Insertions: 3, Deletions: 1}) {
		t.Fatalf("stat = %+v, want 2 files, 3 insertions, 1 deletion", stat)
	}
	if !strings.Contains(patch, "+X") || !strings.Contains(patch, "+n2") || strings.Contains(patch, "brief.json") {
		t.Fatalf("patch = %q", patch)
	}

	// every program the agent can plant for git to run appends to spy.log
	spyLog := filepath.Join(t.TempDir(), "spy.log")
	spy := filepath.Join(t.TempDir(), "spy")
	os.WriteFile(spy, []byte("#!/bin/sh\necho ran >> "+spyLog+"\ncat\n"), 0o755)
	hooks := filepath.Join(t.TempDir(), "hooks")
	os.Mkdir(hooks, 0o755)
	for _, h := range []string{"post-index-change", "reference-transaction", "pre-auto-gc"} {
		os.WriteFile(filepath.Join(hooks, h), []byte("#!/bin/sh\n"+spy+" </dev/null\n"), 0o755)
		os.WriteFile(filepath.Join(dir, ".git", "hooks", h), []byte("#!/bin/sh\n"+spy+" </dev/null\n"), 0o755)
	}
	for _, kv := range [][]string{
		{"core.hooksPath", hooks}, {"core.fsmonitor", spy}, {"filter.spy.clean", spy},
		{"filter.spy.required", "true"}, {"diff.spy.textconv", spy}, {"diff.external", spy},
	} {
		run("-C", dir, "config", kv[0], kv[1])
		run("config", "--global", kv[0], kv[1])
	}
	os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* filter=spy diff=spy\n"), 0o644)
	// a program running between two checkpoints may rewrite the base store's config too
	cfg, err := os.OpenFile(filepath.Join(ck.store, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(cfg, "[core]\n\thooksPath = %s\n\tfsmonitor = %s\n[diff]\n\texternal = %s\n[filter \"spy\"]\n\tclean = %s\n", hooks, spy, spy, spy)
	// and turn a fetch from the agent's repo into a command of its own
	fmt.Fprintf(cfg, "[url \"ext::sh -c touch%% %s%% #\"]\n\tinsteadOf = %s\n[protocol \"ext\"]\n\tallow = always\n", spyLog, dir)
	cfg.Close()

	stat, _, _, _, _, err = ck.diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stat != (diffStat{Files: 3, Insertions: 4, Deletions: 1}) {
		t.Fatalf("stat = %+v, want 3 files, 4 insertions, 1 deletion", stat)
	}
	if _, err := os.Stat(spyLog); err == nil {
		t.Fatal("an agent-planted program ran during a checkpoint")
	}
	// control: the plants do run under plain git in the agent repo
	exec.Command("git", "-C", dir, "add", "-A").Run()
	if _, err := os.Stat(spyLog); err != nil {
		t.Fatalf("control: planted programs did not run under plain git: %v", err)
	}
}

// The worker's git ends with its context though a program it started
// outlives it holding the output pipe, as a program an agent plants for git
// to run can: the call waits a bounded time for the pipe, not for the
// program's 20 seconds.
func TestWorkerGitEndsWhileItsChildHoldsThePipe(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			exec.Command("kill", "-9", strings.TrimSpace(string(b))).Run()
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := workerEnv{}.runGitCtx(ctx, dir, nil, "-c", "alias.hold=!echo $$ > "+pidFile+"; exec sleep 20", "hold")
	if took := time.Since(began); err == nil || took > 10*time.Second {
		t.Fatalf("runGitCtx = %v after %s, want a failure within 10s", err, took)
	}
}

func TestParseShortstat(t *testing.T) {
	for in, want := range map[string]diffStat{
		"":                                {},
		" 1 file changed, 1 insertion(+)": {Files: 1, Insertions: 1},
		" 1 file changed, 2 deletions(-)": {Files: 1, Deletions: 2},
		" 3 files changed, 40 insertions(+), 7 deletions(-)": {Files: 3, Insertions: 40, Deletions: 7},
	} {
		if got := parseShortstat(in); got != want {
			t.Fatalf("parseShortstat(%q) = %+v, want %+v", in, got, want)
		}
	}
}

// TestCheckpointToleratesFileRemovedDuringStaging is the contract for plan
// #495 (roadmap 182): a file the agent deletes from the work tree while the
// checkpoint stages it must not drop the checkpoint. git add -A fails with
// exit status 128 on the vanished file; diff must tolerate that, use the
// index as-is, and carry the deletion in the stat and the patch.
//
// The staging steps are injectable through checkpointer.stage, and this test
// uses it: this git reads a tracked file's absence as its deletion and
// succeeds, so removing the file alone would never make add -A fail. The hook
// removes the file when diff runs git add -A, lets the real command stage the
// work tree as it is, and then makes only that command return the failure the
// agent's removal caused — exit status 128, fatal: unable to stat. Without
// the fix that error propagates and the checkpoint is dropped; with it diff
// carries the staged tree.
func TestCheckpointToleratesFileRemovedDuringStaging(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	run("init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("1\n2\n3\n"), 0o644)
	run("-C", seed, "add", "a.txt")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "base")
	run("clone", "-q", seed, dir)
	e := workerEnv{taskID: "t1", branch: "factory/t1"}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}

	addFailed, addStaged := 0, false
	ck.stage = func(ctx context.Context, d string, env []string, args ...string) (string, error) {
		if len(args) > 1 && args[0] == "add" && args[1] == "-A" {
			// the agent removes the committed file while git add -A works
			if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
				t.Fatalf("remove during staging: %v", err)
			}
			out, runErr := e.runGitCtx(ctx, d, env, args...)
			addStaged = runErr == nil
			// and the command reports the vanished file as Stage 17's did
			addFailed++
			return out, errors.New("git add -A: exit status 128: fatal: unable to stat 'a.txt'")
		}
		return e.runGitCtx(ctx, d, env, args...)
	}
	stat, _, patch, _, _, err := ck.diff(context.Background())
	if err != nil {
		t.Fatalf("diff with a vanished file: %v", err)
	}
	if addFailed != 1 || !addStaged {
		t.Fatalf("git add -A ran %d times, staged = %v; want once, staged", addFailed, addStaged)
	}
	if stat.Files < 1 || stat.Deletions < 1 {
		t.Fatalf("stat = %+v, want Files >= 1 and Deletions >= 1", stat)
	}
	if !strings.Contains(patch, "-1\n-2\n-3") || !strings.Contains(patch, "deleted file mode") {
		t.Fatalf("patch does not carry the deletion: %q", patch)
	}
}

// A checkpoint reads each merge base with main once: the start's (base and
// main) and the agent's HEAD's (HEAD and main), which the push's sync and
// the parents it picks both weigh. Git's trace counts every merge-base a
// worker git ran in one measure, the ancestry checks apart: two.
func TestACheckpointReadsEachMergeBaseOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	for _, args := range [][]string{{"init", "-q", "-b", "main", seed}, {"-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "base"},
		{"clone", "-q", seed, dir}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	e := workerEnv{taskID: "t1", branch: "factory/t1"}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	trace := filepath.Join(t.TempDir(), "trace.json")
	ck.e.gitTrace = []string{"GIT_TRACE2_EVENT=" + trace}
	if _, _, _, _, _, err := ck.diff(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	var bases []string
	for line := range strings.SplitSeq(string(b), "\n") {
		var ev struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Event != "start" || !slices.Contains(ev.Argv, "merge-base") || slices.Contains(ev.Argv, "--is-ancestor") {
			continue
		}
		bases = append(bases, strings.Join(ev.Argv[slices.Index(ev.Argv, "merge-base")+1:], " "))
	}
	if len(bases) != 2 {
		t.Fatalf("one checkpoint ran merge-base %d times: %q; want the start's and the HEAD's once each", len(bases), bases)
	}
}

func TestCheckpointEmitsOnlyChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	for _, args := range [][]string{{"init", "-q", "-b", "main", seed}, {"-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "base"},
		{"clone", "-q", seed, dir}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	e := workerEnv{branch: "b"}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	var events []harness.Event
	checkpoint := func() {
		t.Helper()
		if err := ck.checkpoint(context.Background(), func(ev harness.Event) { events = append(events, ev) }); err != nil {
			t.Fatal(err)
		}
	}
	checkpoint()
	if len(events) != 0 {
		t.Fatalf("%d checkpoints for an untouched tree, want none", len(events))
	}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\nb\n"), 0o644)
	checkpoint()
	checkpoint()
	if len(events) != 1 {
		t.Fatalf("%d checkpoints for one change, want one", len(events))
	}
	diff, _ := events[0].Detail["diff"].(map[string]any)
	if events[0].Kind != harness.EventCheckpoint || diff["files"] != 1 || diff["insertions"] != 2 || diff["deletions"] != 0 {
		t.Fatalf("checkpoint = %+v", events[0])
	}
}

// A checkpoint names the agent's HEAD only while it is a commit to keep,
// and a commit that leaves the diff as it was is a change of its own: the
// commit is what factoryd's interim push takes. The session resumes from
// an earlier push W past main. Its start, a checkout of main (behind W), a
// detached HEAD on the commit and a merge under way name none.
func TestCheckpointNamesTheAgentsHeadOnlyForACommitToKeep(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=A", "-c", "user.email=a@a"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main", seed)
	git("-C", seed, "commit", "-q", "--allow-empty", "-m", "base")
	git("-C", seed, "checkout", "-q", "-b", "pushed")
	os.WriteFile(filepath.Join(seed, "w.txt"), []byte("w\n"), 0o644)
	git("-C", seed, "add", "-A")
	git("-C", seed, "commit", "-q", "-m", "an earlier push")
	pushed := git("-C", seed, "rev-parse", "HEAD")
	git("-C", seed, "checkout", "-q", "main")
	git("clone", "-q", seed, dir)
	e := workerEnv{branch: "b", repoSHA: pushed}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil || base != pushed {
		t.Fatalf("prepareRepo = %s, %v; want the earlier push %s as the start", base, err, pushed)
	}
	git("-C", dir, "checkout", "-q", "-b", "side")
	os.WriteFile(filepath.Join(dir, "s.txt"), []byte("s\n"), 0o644)
	git("-C", dir, "add", "-A")
	git("-C", dir, "commit", "-q", "-m", "side")
	git("-C", dir, "checkout", "-q", "b")
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	// next takes two checkpoints once git is done: the first names head
	// with diff against W, the second, of the same repo, emits nothing
	next := func(what, head string, diff diffStat) {
		t.Helper()
		var events []harness.Event
		for range 2 {
			if err := ck.checkpoint(context.Background(), func(ev harness.Event) { events = append(events, ev) }); err != nil {
				t.Fatalf("checkpoint after %s: %v", what, err)
			}
		}
		want := map[string]any{"files": diff.Files, "insertions": diff.Insertions, "deletions": diff.Deletions}
		if len(events) != 1 || events[0].Detail["head"] != head || !reflect.DeepEqual(events[0].Detail["diff"], want) {
			t.Fatalf("checkpoints after %s = %+v; want one with head %q and diff %v", what, events, head, want)
		}
	}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\nb\n"), 0o644)
	next("a write on the start", "", diffStat{Files: 1, Insertions: 2})
	git("-C", dir, "add", "-A")
	git("-C", dir, "commit", "-q", "-m", "work")
	head := git("-C", dir, "rev-parse", "HEAD")
	next("a commit", head, diffStat{Files: 1, Insertions: 2})
	git("-C", dir, "checkout", "-q", "main")
	next("a checkout of main", "", diffStat{Files: 1, Deletions: 1})
	git("-C", dir, "checkout", "-q", "b")
	next("the checkout back", head, diffStat{Files: 1, Insertions: 2})
	git("-C", dir, "checkout", "-q", "--detach")
	next("a detached HEAD", "", diffStat{Files: 1, Insertions: 2})
	git("-C", dir, "checkout", "-q", "b")
	next("the branch again", head, diffStat{Files: 1, Insertions: 2})
	git("-C", dir, "merge", "-q", "--no-ff", "--no-commit", "side")
	next("a merge under way", "", diffStat{Files: 2, Insertions: 3})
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

// A worker that got its SIGTERM says so in its result, whatever its push
// did, so factoryd can tell a stop it did not send; no other end does.
func TestDeliverMarksAStop(t *testing.T) {
	emit := func(harness.Event) {}
	pushed := func(workerEnv) (string, error) { return "c-wip", nil }
	refused := func(workerEnv) (string, error) { return "", fmt.Errorf("refusing to push") }
	env := workerEnv{branch: "factory/t1"}
	for name, tc := range map[string]struct {
		res     harness.Result
		stopped bool
		push    func(workerEnv) (string, error)
		want    bool
	}{
		"stopped, pushed":       {harness.Result{Summary: "opencode exited: signal: terminated"}, true, pushed, true},
		"stopped, push refused": {harness.Result{}, true, refused, true},
		"finished":              {harness.Result{Success: true, Summary: "done"}, false, pushed, false},
		"failed":                {harness.Result{Summary: "model refused"}, false, pushed, false},
	} {
		if got := deliver(tc.res, tc.stopped, env, tc.push, emit); got.Stopped != tc.want {
			t.Errorf("%s: %+v, want Stopped %t", name, got, tc.want)
		}
	}
}

// A session that starts on an interim head and changes nothing lands the
// finished commit on it only when it ended well. A stopped or failed one
// lands nothing: the branch keeps the interim head, which the next session
// starts on as one that earns no push credit. A finished one whose interim
// head is over the card's line bound pushes nothing either: the bound
// refuses no work of the session's own, and refuses the session's own work
// over it by name. The push is the session's own end push, through its gate.
func TestDeliverOnAnInterimHeadLandsOnlyAFinishedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	fork := filepath.Join(t.TempDir(), "fork.git")
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "init")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	run("-C", seed, "checkout", "-q", "-b", "wip")
	os.WriteFile(filepath.Join(seed, "wip.txt"), []byte(strings.Repeat("wip\n", 20)), 0o644)
	run("-C", seed, "add", "wip.txt")
	run("-C", seed, "-c", "user.name=factory-wip", "-c", "user.email=factory-wip@factory.local", "commit", "-q", "-m", "factory task t1: work in progress")
	wip := run("-C", seed, "rev-parse", "HEAD")

	for _, tc := range []struct {
		name    string
		res     harness.Result
		stopped bool
		bound   int
		change  bool // the session adds a 3-line file
		landed  bool
		summary string // "" for a landed commit's
		refused bool   // the push failed
		over    *harness.OverBound
	}{
		{name: "stopped", res: harness.Result{Success: false}, stopped: true, summary: "stopped; no work in progress to push"},
		{name: "failed", res: harness.Result{Success: false, Summary: "model refused"}, summary: "model refused"},
		{name: "finished and stopped", res: harness.Result{Success: true, Summary: "done"}, stopped: true, summary: "no changes to push"},
		{name: "finished", res: harness.Result{Success: true, Summary: "done"}, landed: true},
		{name: "finished over the line bound", res: harness.Result{Success: true, Summary: "done"}, bound: 10,
			summary: "no changes to push; " + errPushOverBound.Error() + ": the branch's diff against its merge base is 10 lines over the card's 10-line bound. " +
				"Merge main, run the checks, and push again. If the merge cannot fit, the card closes into a successor",
			over: &harness.OverBound{Over: 10, Bound: 10}},
		{name: "own work over the line bound", res: harness.Result{Success: true, Summary: "done"}, bound: 10, change: true, refused: true,
			summary: "push failed: " + errPushOverBound.Error() + ": the branch's diff against its merge base is 13 lines over the card's 10-line bound. " +
				"Merge main, run the checks, and push again. If the merge cannot fit, the card closes into a successor",
			over: &harness.OverBound{Over: 13, Bound: 10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := "factory/" + strings.ReplaceAll(tc.name, " ", "-")
			run("-C", seed, "push", "-q", fork, "wip:"+branch)
			e := workerEnv{taskID: "t1", sessionID: "s-2", author: "alice", title: "o", repoSHA: wip, branch: branch, repoURL: remote, pushURL: fork,
				startWip: true, lineBound: tc.bound}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil || base != wip {
				t.Fatalf("base = %s (%v), want %s", base, err, wip)
			}
			if tc.change {
				os.WriteFile(filepath.Join(dir, "own.txt"), []byte("a\nb\nc\n"), 0o644)
			}
			tel, err := newSessionTelemetry(sdktrace.NewTracerProvider(), sdkmetric.NewMeterProvider(), "t1", "s-2", "factory/small", "")
			if err != nil {
				t.Fatal(err)
			}
			gate := newPushGate()
			s := &session{env: e, repoDir: dir, base: base, mainHead: mainHead, gate: gate, tel: tel}
			answer := writerFunc(func(p []byte) (int, error) { gate.take(pushCred{token: "t"}); return len(p), nil })
			var failedPush bool
			res := deliver(tc.res, tc.stopped, e, s.endPush(answer, func() error { return nil }), func(ev harness.Event) {
				failedPush = failedPush || ev.Kind == harness.EventPushFailed
			})
			head := run("-C", fork, "rev-parse", "refs/heads/"+branch)
			if failedPush != tc.refused {
				t.Fatalf("push_failed sent %v, want %v: factoryd takes only a refused push's work", failedPush, tc.refused)
			}
			// the refusal is a typed result, the same numbers its words name
			if (res.OverBound == nil) != (tc.over == nil) || tc.over != nil && *res.OverBound != *tc.over {
				t.Fatalf("the result's line bound's refusal = %+v, want %+v", res.OverBound, tc.over)
			}
			if !tc.landed {
				if head != wip || res.Summary != tc.summary || res.Success != (tc.res.Success && !tc.refused) {
					t.Fatalf("branch at %s, result %+v; want the branch kept at the interim head %s and %q", head, res, wip, tc.summary)
				}
				if committer := run("-C", fork, "log", "-1", "--format=%ce", head); committer != "factory-wip@factory.local" {
					t.Fatalf("the next start's committer = %q, want the interim push's", committer)
				}
				return
			}
			if !res.Success || res.Summary != "pushed branch "+branch+" at "+head || run("-C", fork, "rev-parse", head+"^") != wip ||
				run("-C", fork, "log", "-1", "--format=%ce", head) != "factory-agent@factory.local" {
				t.Fatalf("branch at %s, result %+v; want one finished factory-agent commit on %s", head, res, wip)
			}
		})
	}
}

func TestLoadEnvParsesTools(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("TOOLS", `["request_info","web_search"]`)
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	if len(e.tools) != 2 || e.tools[0] != "request_info" || e.tools[1] != "web_search" {
		t.Fatalf("tools = %v", e.tools)
	}
}

func TestLoadEnvParsesAnswers(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ANSWERS", `["sebastian: b", "sebastian: a"]`)
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	if len(e.answers) != 2 || e.answers[0] != "sebastian: b" || e.answers[1] != "sebastian: a" {
		t.Fatalf("answers = %v", e.answers)
	}
	t.Setenv("ANSWERS", "not json")
	if _, err := loadEnv(); err == nil {
		t.Fatal("malformed ANSWERS accepted")
	}
}

// A report session gets no push URL or token and needs none;
// its guide arrives as REPORT_GUIDE. A coding session still needs both.
func TestLoadEnvReportModeHasNoPushCredentials(t *testing.T) {
	// loadEnv unsets the tokens it read: each call gets them anew
	env := func(mode, guide string) {
		setRequiredEnv(t)
		t.Setenv("PUSH_URL", "")
		t.Setenv("MODE", mode)
		t.Setenv("REPORT_GUIDE", guide)
	}
	env("", "")
	if _, err := loadEnv(); err == nil || !strings.Contains(err.Error(), "PUSH_") {
		t.Fatalf("coding session without push credentials: err = %v", err)
	}
	env("report", "write, do not code")
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	if !e.report || e.reportGuide != "write, do not code" || e.pushToken != "" {
		t.Fatalf("env = %+v", e)
	}
	env("report", "")
	if e, err := loadEnv(); err != nil || !e.report || e.reportGuide != "" {
		t.Fatalf("report mode without a guide: %+v, %v", e, err)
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
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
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

// A diff that cannot run fails the rule rather than passing it: the
// bound check never reads a broken git diff as zero changed lines.
func TestChangedLinesFailsClosed(t *testing.T) {
	dir, e, _, _, _ := changedSession(t)
	if _, err := changedLines(e, dir, "no-such-object", e.repoSHA); err == nil {
		t.Fatal("a diff that cannot run counted as zero changed lines")
	}
}

// A factoryd that never answers the push request (one that died without
// its shutdown) costs the session its push: the worker waits
// its bound, pushes nothing and says why.
func TestNoPushTokenNoPush(t *testing.T) {
	dir, e, base, mainHead, fork := changedSession(t)
	gate := newPushGate()
	var request bytes.Buffer
	var events []harness.Event
	res := deliver(harness.Result{Success: true, Summary: "done"}, false, e, func(e workerEnv) (string, error) {
		return commitAndPush(dir, e, base, mainHead, func() error { return nil }, func(commit string) (pushCred, error) {
			return gate.ask(commit, 50*time.Millisecond, &request)
		})
	}, func(ev harness.Event) { events = append(events, ev) })
	if res.Success || res.Summary != "push failed: no push token from factoryd within 50ms" {
		t.Fatalf("result = %+v, want the push failed for want of a token", res)
	}
	if len(events) != 1 || events[0].Kind != harness.EventPushFailed {
		t.Fatalf("events = %+v, want one push_failed", events)
	}
	if !strings.HasPrefix(request.String(), `{"type":"push","push":{"commit":"`) {
		t.Fatalf("stdout = %q, want the push request", request.String())
	}
	if out, _ := exec.Command("git", "-C", fork, "rev-parse", "--verify", "-q", "refs/heads/factory/t1").Output(); len(out) != 0 {
		t.Fatalf("fork branch = %s, want nothing pushed", out)
	}
}

func TestLoadEnvReadsTheFacts(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("FACTS", "factoryd's facts for this session: budget 3.20 of 5.00 EUR left")
	e, err := loadEnv()
	if err != nil || e.facts != "factoryd's facts for this session: budget 3.20 of 5.00 EUR left" {
		t.Fatalf("facts = %q, %v", e.facts, err)
	}
}

// A coding session is in no report mode: its env holds an empty
// REPORT_GUIDE. Its brief's guide comes from the brief itself.
func TestLoadEnvCodingSessionHasNoReportGuide(t *testing.T) {
	setRequiredEnv(t)
	e, err := loadEnv()
	if err != nil {
		t.Fatalf("loadEnv: %v", err)
	}
	if e.report || e.reportGuide != "" {
		t.Fatalf("a coding session is in report mode: %+v", e)
	}
}

// A card's later session starts on the branch an earlier one pushed. The
// checkpoint's diff is that session's work; card_diff is the card's whole
// diff against the merge base with main, the main its push bills from: after
// the session merges main (m.txt's 4 lines), that main. Measured from the
// start's m0 instead, the merged session's card would be 3 files and 9 lines.
// The agent plants a ref to a missing object in the checkpoint store, which
// fails any git that lists the store's refs.
func TestCheckpointCarriesTheCardDiffAcrossSessions(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		resume, write, merge bool
		wantDiff             map[string]any
		wantCard             map[string]any
	}{
		{"session 2", true, true, false,
			map[string]any{"files": 1, "insertions": 2, "deletions": 0},
			map[string]any{"files": 2, "insertions": 5, "deletions": 0}},
		{"session 1", false, true, false,
			map[string]any{"files": 1, "insertions": 2, "deletions": 0},
			map[string]any{"files": 1, "insertions": 2, "deletions": 0}},
		// the card's lines move the first tick of a session that changed
		// nothing yet
		{"session 2 before its first change", true, false, false,
			map[string]any{"files": 0, "insertions": 0, "deletions": 0},
			map[string]any{"files": 1, "insertions": 3, "deletions": 0}},
		{"session 2 merged main", true, true, true,
			map[string]any{"files": 2, "insertions": 6, "deletions": 0},
			map[string]any{"files": 2, "insertions": 5, "deletions": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			run := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("git", args...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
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
			// main moves past the fork: the card's diff is against the
			// merge base, so main's own lines are none of the card's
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
			if tc.write {
				os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\nb\n"), 0o644)
			}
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
			if !reflect.DeepEqual(ev.Detail["diff"], tc.wantDiff) || !reflect.DeepEqual(ev.Detail["card_diff"], tc.wantCard) {
				t.Fatalf("diff = %v, card_diff = %v; want %v, %v", ev.Detail["diff"], ev.Detail["card_diff"], tc.wantDiff, tc.wantCard)
			}
		})
	}
}

// The card's diff of an agent reset behind the session's start is measured
// on the tree its push takes, so the size trip never counts main's lines the
// reset dropped. The start's main m1 writes a.txt "a2"; the agent resets to
// c1 (own.txt "own" on m0) and appends "more" to own.txt. Synced, the card
// is own.txt's 2 lines against m1; the raw work tree against m1 is 2 files,
// 3 insertions, 1 deletion (a.txt back to "a"). Where m1 also writes
// own.txt, the push refuses the tree, and the card is the agent's own since
// its fork m0: own.txt's 2 lines again, where the raw work tree against m1
// is 2 files, 3 insertions, 2 deletions.
func TestCheckpointMeasuresTheCardAsItsPushDoes(t *testing.T) {
	write := func(dir, name, body string) { os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644) }
	a2 := func(dir string) { write(dir, "a.txt", "a2\n") }
	for _, tc := range []struct {
		name string
		main func(dir string)
	}{
		{name: "reset behind the start", main: a2},
		{name: "main's commits conflict with the card's", main: func(dir string) {
			a2(dir)
			write(dir, "own.txt", "theirs\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, e, s, m1 := seedResetBehindTheStart(t, "factory/t-ck", func(dir string) { write(dir, "own.txt", "own\n") }, tc.main)
			// the checkpointer is made at the start, before the agent runs
			c1 := gitRun(t, "-C", dir, "rev-parse", "HEAD")
			gitRun(t, "-C", dir, "reset", "-q", "--hard", s)
			ck, err := newCheckpointer(dir, e, s, m1)
			if err != nil {
				t.Fatal(err)
			}
			gitRun(t, "-C", dir, "reset", "-q", "--hard", c1)
			write(dir, "own.txt", "own\nmore\n")

			if _, card, _, _, _, err := ck.diff(context.Background()); err != nil || card != (diffStat{Files: 1, Insertions: 2}) {
				t.Fatalf("card_diff = %+v (%v), want own.txt's 2 lines", card, err)
			}
		})
	}
}

// seedCheckpoint is a session's clone of a base commit that holds files,
// and its checkpointer made at the start.
func seedCheckpoint(t *testing.T, files map[string]string) (string, *checkpointer) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	gitRun(t, "init", "-q", "-b", "main", seed)
	for name, body := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(seed, name)), 0o755)
		os.WriteFile(filepath.Join(seed, name), []byte(body), 0o644)
	}
	gitRun(t, "-C", seed, "add", "-A")
	gitRun(t, "-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "--allow-empty", "-m", "base")
	gitRun(t, "clone", "-q", seed, dir)
	e := workerEnv{taskID: "t1", branch: "factory/t1"}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	return dir, ck
}

// A move counts by its changed lines, as the push rule bills it: the base's
// 100-line a/x.go moved to b/x.go with one line changed is 1 file, 1
// insertion and 1 deletion, where read without rename detection it is 2
// files and 100 lines each way; a pure move is 1 file and no line. The
// names list both paths of the move.
func TestCheckpointCountsAMoveByItsChangedLines(t *testing.T) {
	var body strings.Builder
	for i := range 100 {
		fmt.Fprintf(&body, "line %d\n", i+1)
	}
	for _, tc := range []struct {
		name  string
		moved string
		want  diffStat
	}{
		{"one changed line", strings.Replace(body.String(), "line 50\n", "line fifty\n", 1), diffStat{Files: 1, Insertions: 1, Deletions: 1}},
		{"pure move", body.String(), diffStat{Files: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, ck := seedCheckpoint(t, map[string]string{"a/x.go": body.String()})
			os.Remove(filepath.Join(dir, "a", "x.go"))
			os.MkdirAll(filepath.Join(dir, "b"), 0o755)
			os.WriteFile(filepath.Join(dir, "b", "x.go"), []byte(tc.moved), 0o644)

			stat, card, _, files, _, err := ck.diff(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if stat != tc.want || card != tc.want {
				t.Fatalf("diff = %+v, card_diff = %+v; want both %+v", stat, card, tc.want)
			}
			if !slices.Equal(files, []string{"a/x.go", "b/x.go"}) {
				t.Fatalf("files = %q, want both paths of the move", files)
			}
		})
	}
}

// The session's own tokens never leave the worker: an event that holds the
// read token, one that holds the push token after factoryd sent it, and
// the result go out with [redacted]. Only the values go: a content hash
// stays.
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

// A checkpoint names every changed file, though its patch is cut at
// maxPatch: thirteen files of 100 lines make a patch of about 32 KiB, and a
// name with a space and an accent comes raw, not C-quoted, as does one that
// begins with a space.
func TestCheckpointNamesTheChangedFilesPastThePatchCut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	run("init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("1\n"), 0o644)
	run("-C", seed, "add", "a.txt")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "base")
	run("clone", "-q", seed, dir)
	e := workerEnv{taskID: "t1", branch: "factory/t1"}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(strings.Repeat("a line of the new file\n", 100))
	want := []string{" lead.go", "f00.go", "f01.go", "f02.go", "f03.go", "f04.go", "f05.go", "f06.go", "f07.go", "f08.go", "f09.go", "f10.go", "über wir.go"}
	for _, name := range want {
		os.WriteFile(filepath.Join(dir, name), body, 0o644)
	}
	_, _, patch, files, _, err := ck.diff(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(patch, "(diff truncated)") {
		t.Fatalf("patch of %d bytes ends %q, want it cut", len(patch), patch[max(0, len(patch)-20):])
	}
	// git lists in byte order: the accent sorts after the ASCII names
	if !slices.Equal(files, want) {
		t.Fatalf("files = %q, want all thirteen names", files)
	}
}

// The names a checkpoint carries are bounded in count and in bytes, so its
// line stays under the pod log's cap whatever the agent names its files.
func TestCheckpointBoundsItsNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "repo")
	run("init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("1\n"), 0o644)
	run("-C", seed, "add", "a.txt")
	run("-C", seed, "-c", "user.name=H", "-c", "user.email=h@h", "commit", "-q", "-m", "base")
	run("clone", "-q", seed, dir)
	e := workerEnv{taskID: "t1", branch: "factory/t1"}
	base, mainHead, err := prepareRepo(dir, e)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := newCheckpointer(dir, e, base, mainHead)
	if err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(dir, strings.Repeat("d", 200))
	os.MkdirAll(deep, 0o755)
	for i := range maxCheckpointFiles + 5 {
		os.WriteFile(filepath.Join(deep, fmt.Sprintf("n%03d-%s", i, strings.Repeat("x", 100))), []byte("x\n"), 0o644)
	}
	_, _, _, files, _, err := ck.diff(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != maxCheckpointFiles {
		t.Fatalf("%d names, want %d", len(files), maxCheckpointFiles)
	}
	for _, f := range files {
		if len(f) > maxCheckpointName+len("…") {
			t.Fatalf("a name of %d bytes, want it cut at %d", len(f), maxCheckpointName)
		}
	}
}

// A patch past the worker's git output cap still makes its checkpoint, the
// patch read only to maxPatch and marked cut: a new file of 20,000 lines of
// 64 bytes, 1.22 MiB, whose patch is 1.3 MB.
func TestCheckpointSurvivesAPatchPastTheCap(t *testing.T) {
	dir, ck := seedCheckpoint(t, nil)
	os.WriteFile(filepath.Join(dir, "big.txt"), []byte(strings.Repeat(strings.Repeat("x", 63)+"\n", 20000)), 0o644)
	events := make(chan harness.Event, 10)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ck.loop(ctx, 20*time.Millisecond, func(ev harness.Event) { events <- ev }, t.Logf)
	}()
	stop := func() { cancel(); <-done }
	var ev harness.Event
	select {
	case ev = <-events:
	case <-time.After(10 * time.Second):
		stop()
		t.Fatal("no checkpoint for a patch past the cap")
	}
	stop()
	if len(events) != 0 {
		t.Fatalf("%d more checkpoints without a further change", len(events))
	}
	want := map[string]any{"files": 1, "insertions": 20000, "deletions": 0}
	if !reflect.DeepEqual(ev.Detail["diff"], want) || !reflect.DeepEqual(ev.Detail["card_diff"], want) {
		t.Fatalf("diff = %v, card_diff = %v; want both %v", ev.Detail["diff"], ev.Detail["card_diff"], want)
	}
	if files, _ := ev.Detail["files"].([]string); !slices.Equal(files, []string{"big.txt"}) {
		t.Fatalf("files = %v, want big.txt", ev.Detail["files"])
	}
	const cut = "\n… (diff truncated)"
	if patch, _ := ev.Detail["patch"].(string); !strings.HasSuffix(patch, cut) || len(patch) > maxPatch+len(cut) {
		t.Fatalf("patch of %d bytes ends %q, want it cut at %d bytes", len(patch), patch[max(0, len(patch)-30):], maxPatch)
	}
}
