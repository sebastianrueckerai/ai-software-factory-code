package factoryd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"go.temporal.io/sdk/temporal"
)

const (
	workerImage   = "git.example/sf/opencode-worker@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	rolledCommit  = "c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de"
	configCommit  = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	gitBase       = "http://forgejo-http.forgejo.svc.cluster.local:3000"
	staleLog      = "agentdoc: stale; a regeneration moves:\n  ../design/docs/agents/coding.md: changed\n  ../design/docs/agents/old.md: gone\n  ../design/docs/agents/raw/coding.json: new\n  ../design/docs/card-flow.md: changed\n"
	codeRepoURL   = gitBase + "/sf/ai-software-factory-code.git"
	designRepoURL = gitBase + "/sf/ai-software-factory.git"
)

var (
	docCodeRepo   = Repo{Owner: "sf", Name: "ai-software-factory-code"}
	docDesignRepo = Repo{Owner: "sf", Name: "ai-software-factory"}
	liveConfig    = map[string][]byte{"policy.yaml": []byte("time_zone: Europe/Berlin\n"), "projects/ai-software-factory-code.yaml": []byte("repository: sf/ai-software-factory-code\n")}
	// regeneration is what the pod's agentdoc hands back, its paths in the
	// pod's clone of the document repository: title.md differs from the
	// committed one in its pins alone.
	regeneration = agentdoc.Result{Files: map[string]string{
		"../design/docs/agents/coding.md":       "coding v2\n",
		"../design/docs/agents/raw/coding.json": "{}\n",
		"../design/docs/agents/title.md":        "title at c0dec0d\n",
		"../design/docs/card-flow.md":           "flow v2\n",
	}, Gone: []string{"../design/docs/agents/old.md"}}
)

func repoURLOf(r Repo) string { return gitBase + "/" + r.String() + ".git" }

// resultLog is the pod's log: what agentdoc printed, then res.
func resultLog(t *testing.T, printed string, res agentdoc.Result) string {
	t.Helper()
	enc, err := res.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return printed + enc
}

// untar is the files of the base64 gzipped tar s, each by its path.
func untar(t *testing.T, s string) map[string][]byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	tr, files := tar.NewReader(zr), map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if files[h.Name], err = io.ReadAll(tr); err != nil {
			t.Fatal(err)
		}
	}
}

// agentdocPod is an UpstreamPod with the worker image and the rolled
// commit, the bot a user of its token API.
func agentdocPod(t *testing.T) *UpstreamPod {
	t.Helper()
	u := newUpstreamPod(t)
	u.WorkerImage, u.Commit = workerImage, rolledCommit
	f := tokens(t, u)
	f.mu.Lock()
	f.users["factory-agent"] = "factory-agent@factory.local"
	f.mu.Unlock()
	return u
}

// The pod runs agentdoc -check -result in the worker image over the code
// at the rolled commit, the document repository and the live
// configuration, with a read token of the bot on those two repositories
// alone, minted for the run and revoked at its end, and reaches the forge
// and nothing else. What it hands back names the files under the document
// repository's root.
func TestAgentdocPodHandsBackTheRegenerationOfTheRolledCode(t *testing.T) {
	u := agentdocPod(t)
	k, f := podKube(u), tokens(t, u)
	var spec, cnp map[string]any
	k.run = func(secret map[string]string) (string, int32) {
		for ns := range k.namespaces {
			spec, cnp = k.pods[ns+"/"+agentdocPodName].spec, k.cnps[ns+"/upstream-egress"]
			if !strings.HasPrefix(ns, upstreamNamespacePrefix) || k.namespaces[ns][UpstreamLabel] != "true" {
				t.Errorf("namespace %s %v: not one the sweep takes", ns, k.namespaces[ns])
			}
		}
		if secret["user"] != "factory-agent" || secret["password"] != storeToken || len(secret) != 3 {
			t.Errorf("the pod's Secret %v: want the bot's token and the policy tree alone", secret)
		}
		if got := untar(t, secret["policy"]); !reflect.DeepEqual(got, liveConfig) {
			t.Errorf("the pod's policy tree %q, want %q", got, liveConfig)
		}
		return resultLog(t, staleLog, regeneration), 0
	}
	got, err := u.Agentdoc(t.Context(), docCodeRepo, docDesignRepo, repoURLOf, liveConfig)
	if err != nil {
		t.Fatal(err)
	}
	want := agentdoc.Result{Files: map[string]string{"docs/agents/coding.md": "coding v2\n", "docs/agents/raw/coding.json": "{}\n",
		"docs/agents/title.md": "title at c0dec0d\n", "docs/card-flow.md": "flow v2\n"}, Gone: []string{"docs/agents/old.md"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("handed back %q, want %q", got, want)
	}
	if len(f.minted) != 1 || !strings.HasPrefix(f.minted[0].Name, agentdocTokenPrefix) || f.minted[0].User != "factory-agent" ||
		!slices.Equal(f.minted[0].Scopes, []string{"read:repository"}) || !slices.Equal(f.minted[0].Repositories, []Repo{docCodeRepo, docDesignRepo}) {
		t.Fatalf("minted %+v, want one read token of the bot on the code and the document repository", f.minted)
	}
	if live := f.liveNames(); len(live) != 0 || !slices.Equal(f.revoked, []string{f.minted[0].Name}) {
		t.Errorf("live %v, revoked %v: want the run's token revoked", live, f.revoked)
	}
	pod := spec["spec"].(map[string]any)
	c := pod["containers"].([]any)[0].(map[string]any)
	if c["image"] != workerImage || !reflect.DeepEqual(c["command"], []any{"bash", "-c", agentdocProgram}) || c["name"] != "agentdoc" {
		t.Errorf("container %v %v %v", c["name"], c["image"], c["command"])
	}
	if env, _ := json.Marshal(c["env"]); string(env) != `[{"name":"HOME","value":"/home/runner"},`+
		`{"name":"CODE_URL","value":"http://forgejo-http.forgejo.svc.cluster.local:3000/sf/ai-software-factory-code.git"},`+
		`{"name":"CODE_COMMIT","value":"c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de"},`+
		`{"name":"DOCS_URL","value":"http://forgejo-http.forgejo.svc.cluster.local:3000/sf/ai-software-factory.git"},`+
		`{"name":"OPENCODE_DISABLE_AUTOUPDATE","value":"1"},{"name":"OPENCODE_DISABLE_MODELS_FETCH","value":"1"},{"name":"OPENCODE_DISABLE_LSP_DOWNLOAD","value":"1"}]` {
		t.Errorf("env %s", env)
	}
	if pod["runtimeClassName"] != "gvisor" || pod["automountServiceAccountToken"] != false || pod["activeDeadlineSeconds"] != int64(agentdocDeadline.Seconds()) {
		t.Errorf("pod %v", pod)
	}
	if !reflect.DeepEqual(cnp, forgeOnlyEgressSpec(agentdocPodName, "forgejo-http.forgejo.svc.cluster.local")) {
		t.Errorf("the pod's policy %v", cnp)
	}
	raw, _ := json.Marshal(cnp)
	for _, no := range []string{"ingress", "toFQDNs", storeHost, athensHost} {
		if strings.Contains(string(raw), no) {
			t.Errorf("the agentdoc pod reaches %s: %s", no, raw)
		}
	}
	if !strings.Contains(string(raw), `"matchName":"forgejo-http.forgejo.svc.cluster.local"`) {
		t.Errorf("the agentdoc pod cannot resolve the forge: %s", raw)
	}
}

// A pod that ends 0 hands back its result, empty when current; one that
// ends otherwise says how with its last lines. agentdoc's own refusal
// reads the same code each run, a code repository without the commit
// lacks it each run, and a result that names a file outside the map and
// the card flow is no regeneration's, so none of them is a retry's;
// another failure around it, git's, the pod's or a log cut before its
// result, is.
func TestAgentdocPodSaysCurrentOrWhyItFailed(t *testing.T) {
	u := agentdocPod(t)
	for _, c := range []struct {
		log   string
		exit  int32
		want  string
		retry bool
	}{
		{resultLog(t, "agentdoc: current\n", agentdoc.Result{}), 0, "", false},
		{"agentdoc: current\n", 0, "the agentdoc pod's log: the log holds no result between its marker lines", true},
		{resultLog(t, staleLog, agentdoc.Result{Files: map[string]string{"../design/README.md": "x\n"}}), 0,
			"the agentdoc pod handed back ../design/README.md, which is no file of the map or the card flow", false},
		{resultLog(t, staleLog, agentdoc.Result{Files: map[string]string{"../design/docs/agents/../roadmap.md": "x\n"}}), 0,
			"the agentdoc pod handed back ../design/docs/agents/../roadmap.md, which is no file of the map or the card flow", false},
		{resultLog(t, staleLog, agentdoc.Result{Gone: []string{"../design/docs/roadmap.md"}}), 0,
			"the agentdoc pod dropped ../design/docs/roadmap.md, which is no file of the map", false},
		{"agentdoc: symbols: factoryd.Sizing is gone from the code\n", 1, "the agentdoc pod failed with exit 1: agentdoc: symbols: factoryd.Sizing is gone from the code", false},
		{"fatal: remote error: upload-pack: not our ref c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de\n", 128, "the agentdoc pass runs on the project that holds factoryd's code: sf/ai-software-factory-code does not hold commit c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de", false},
		{"fatal: unable to access 'http://forgejo-http/sf/ai-software-factory-code.git/': Could not resolve host: forgejo-http\n", 128, "the agentdoc pod failed with exit 128: fatal: unable to access 'http://forgejo-http/sf/ai-software-factory-code.git/': Could not resolve host: forgejo-http", true},
		{"base64: invalid input\n", 1, "the agentdoc pod failed with exit 1: base64: invalid input", true},
	} {
		podKube(u).run = func(map[string]string) (string, int32) { return c.log, c.exit }
		got, err := u.Agentdoc(t.Context(), docCodeRepo, docDesignRepo, repoURLOf, liveConfig)
		var ae *temporal.ApplicationError
		switch {
		case c.want == "" && (err != nil || len(got.Files) != 0 || len(got.Gone) != 0):
			t.Errorf("%.60q: handed back %q, err %v; want current", c.log, got, err)
		case c.want != "" && (err == nil || !strings.HasPrefix(err.Error(), c.want) || got.Files != nil || got.Gone != nil):
			t.Errorf("%.60q: handed back %q, err %v; want %q", c.log, got, err, c.want)
		case c.want != "" && (errors.As(err, &ae) && ae.NonRetryable()) == c.retry:
			t.Errorf("%.60q: err %v; want retryable %v", c.log, err, c.retry)
		}
	}
}

// A worker image without a digest is refused before any pod or token.
func TestAgentdocPodRefusesAWorkerImageWithoutADigest(t *testing.T) {
	u := agentdocPod(t)
	u.WorkerImage = "git.example/sf/opencode-worker:main"
	_, err := u.Agentdoc(t.Context(), docCodeRepo, docDesignRepo, repoURLOf, liveConfig)
	if err == nil || err.Error() != `the agentdoc pod's image "git.example/sf/opencode-worker:main" carries no digest: pin WORKER_IMAGE as name@sha256:<digest>, which a roll writes` {
		t.Fatalf("err = %v", err)
	}
	if len(podKube(u).created) != 0 || len(tokens(t, u).minted) != 0 {
		t.Errorf("a run began: pods %v, tokens %v", podKube(u).created, tokens(t, u).minted)
	}
}

// The program fetches the code at the commit it is given, checks out the
// map and the card flow of the document repository and nothing else of
// it, unpacks the policy tree, and runs agentdoc -check -result at the
// code's root, whose environment holds no token.
func TestAgentdocProgramChecksTheCommitTheDocsAndThePolicyInPlace(t *testing.T) {
	work := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(dir, rel, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, design := filepath.Join(work, "code"), filepath.Join(work, "design")
	git(work, "init", "-q", "-b", "main", code)
	write(code, "go.mod", "module m\n")
	git(code, "add", "-A")
	git(code, "commit", "-q", "-m", "rolled")
	rolled := git(code, "rev-parse", "HEAD")
	write(code, "go.mod", "module m\n\ngo 1.26\n")
	git(code, "commit", "-q", "-am", "main moved on")
	git(work, "init", "-q", "-b", "main", design)
	for _, rel := range []string{"docs/agents/a.md", "docs/agents/raw/a.json", "docs/card-flow.md", "docs/roadmap.md", "design/rounds/01/index.html", "README.md"} {
		write(design, rel, rel+"\n")
	}
	git(design, "add", "-A")
	git(design, "commit", "-q", "-m", "docs")

	in, bin := t.TempDir(), t.TempDir()
	tree, err := tarball(map[string][]byte{"policy.yaml": []byte("p\n"), "projects/code.yaml": []byte("c\n")})
	if err != nil {
		t.Fatal(err)
	}
	write(in, "password", "tok")
	write(in, "policy", tree)
	stub := `#!/bin/sh
echo "cwd $(basename "$PWD") args $*"
echo "head $(git rev-parse HEAD) dirty $(git status --porcelain | wc -l | tr -d ' ')"
(cd ../design && find . -path ./.git -prune -o -type f -print | sort)
(cd ../policy && find . -type f | sort | while read -r f; do echo "$f $(cat "$f")"; done)
echo "token ${GIT_CONFIG_VALUE_0:-none}"
`
	write(bin, "agentdoc", stub)
	if err := os.Chmod(filepath.Join(bin, "agentdoc"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", strings.ReplaceAll(agentdocProgram, upstreamSecretDir, in))
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "HOME=" + t.TempDir(),
		"CODE_URL=file://" + code, "CODE_COMMIT=" + rolled, "DOCS_URL=file://" + design}
	out, err := cmd.Output()
	want := "cwd code args -check -result -out ../design/docs/agents -flow ../design/docs/card-flow.md -policy ../policy -opencode opencode\n" +
		"head " + rolled + " dirty 0\n" +
		"./docs/agents/a.md\n./docs/agents/raw/a.json\n./docs/card-flow.md\n" +
		"./policy.yaml p\n./projects/code.yaml c\n" +
		"token none\n"
	if err != nil || string(out) != want {
		t.Errorf("the program: %v:\n%s\nwant\n%s", err, out, want)
	}
}

// configAt is the configuration tree's files at each commit.
type configAt map[string]map[string][]byte

func (c configAt) Head(context.Context) (string, error) { return "", fmt.Errorf("no head") }

func (c configAt) Files(_ context.Context, commit string) (map[string][]byte, error) {
	files, ok := c[commit]
	if !ok {
		return nil, fmt.Errorf("no commit %s", commit)
	}
	return files, nil
}

// agentMap is the code project's routine of pass agentdoc, which runs on
// demand.
var agentMap = policy.Routine{Name: "agent-map", Title: "Regenerate the agent context map and the card flow",
	Why:   "The map and the card flow are generated from the code and the live configuration, so a design repository that lags them shows a shape the factory lost.",
	Files: policy.FilesReport, Pass: policy.PassAgentdoc}

const designAPI = "/api/v1/repos/sf/ai-software-factory"

// designForge is the document repository as the agentdoc pass commits
// into it: master's files, the credential of each call and the commits it
// took. Every other call is codeIssues'.
type designForge struct {
	mu      sync.Mutex
	master  map[string]string
	auths   []string
	commits []map[string]any
}

func (f *designForge) handler(t *testing.T, issues http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != designAPI && !strings.HasPrefix(p, designAPI+"/") {
			issues(w, r)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		answer := func(status int, v any) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(v) // #nosec G104 -- test stub
		}
		switch {
		case p == designAPI && r.Method == http.MethodGet:
			answer(http.StatusOK, map[string]string{"default_branch": "master"})
		case strings.HasPrefix(p, designAPI+"/contents/") && r.Method == http.MethodGet && r.URL.Query().Get("ref") == "master":
			file := strings.TrimPrefix(p, designAPI+"/contents/")
			body, ok := f.master[file]
			if !ok {
				http.NotFound(w, r)
				return
			}
			answer(http.StatusOK, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(body)), "encoding": "base64", "sha": "blob-" + file})
		case p == designAPI+"/contents" && r.Method == http.MethodPost:
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			f.commits = append(f.commits, in)
			answer(http.StatusCreated, map[string]any{"commit": map[string]string{"sha": "d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5"}})
		default:
			t.Errorf("the document repository took %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

// agentdocRun is the code project's runner with the agent-map routine,
// the document repository its chat names, served by the forge, the docs
// writer's token, the configuration in force at configCommit, and the pod
// whose log and exit answer.
func agentdocRun(t *testing.T, log string, exit int32) (*Runner, *fakeStore, *UpstreamPod, *designForge) {
	t.Helper()
	tree := withRoutines(routineTree(t), codeProject, agentMap)
	p := tree.Projects[codeProject]
	p.Chat = &policy.ChatConfig{DocRepo: "sf/ai-software-factory"}
	tree.Projects[codeProject] = p
	r, store, issues, _ := routineRunner(t, tree)
	forge := &designForge{master: map[string]string{"docs/agents/coding.md": "coding v1\n", "docs/agents/title.md": "title at c0dec0d\n",
		"docs/agents/old.md": "old\n", "docs/card-flow.md": "flow v1\n"}}
	srv := httptest.NewServer(forge.handler(t, issues.handler(t)))
	t.Cleanup(srv.Close)
	r.forgejo = &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	r.DocsToken = "docs-tok"
	v := policy.Version{Commit: configCommit, Tree: tree}
	r.cfg.Policy, r.cfg.GitBaseURL = func() policy.Version { return v }, gitBase
	r.Config = configAt{configCommit: liveConfig}
	u := agentdocPod(t)
	podKube(u).run = func(map[string]string) (string, int32) { return log, exit }
	r.Upstream = u
	return r, store, u, forge
}

// A regeneration that moves files commits them into the document
// repository's default branch in one commit as the docs writer: each file
// that differs from master's, a file master holds already left out, and
// the map's file it drops deleted. The run reports the count and the
// commit, and the inbox hears it; it files no card. Run now again finds
// the map current and commits nothing.
func TestRoutineRunAgentdocCommitsTheRegeneration(t *testing.T) {
	ctx := context.Background()
	r, store, u, forge := agentdocRun(t, resultLog(t, staleLog, regeneration), 0)
	res, err := r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if want := (RoutineRunResult{Outcome: "reported", Note: "regenerated 4 files, commit d0c5d0c"}); res != want {
		t.Errorf("result %+v, want %+v", res, want)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	want := []map[string]any{{"branch": "master", "message": "agents: the map and the card flow regenerate at code c0dec0d\n\nFactory-Role: routine\n", "files": []any{
		map[string]any{"operation": "update", "path": "docs/agents/coding.md", "sha": "blob-docs/agents/coding.md", "content": b64("coding v2\n")},
		map[string]any{"operation": "create", "path": "docs/agents/raw/coding.json", "sha": "", "content": b64("{}\n")},
		map[string]any{"operation": "update", "path": "docs/card-flow.md", "sha": "blob-docs/card-flow.md", "content": b64("flow v2\n")},
		map[string]any{"operation": "delete", "path": "docs/agents/old.md", "sha": "blob-docs/agents/old.md", "content": ""},
	}}}
	if !reflect.DeepEqual(forge.commits, want) {
		t.Errorf("commits\n%v\nwant\n%v", forge.commits, want)
	}
	for _, a := range forge.auths {
		if a != "token docs-tok" {
			t.Fatalf("a call on the document repository carried %q, want the docs writer's token", a)
		}
	}
	pokes := routinePokes(t, r, store)
	if len(pokes) != 1 || pokes[0].m.Content != "Nothing for you. Regenerated the agent context map and the card flow: 4 files, commit d0c5d0c." ||
		pokes[0].m.Decider != "routine agent-map · run 1 · on demand" {
		t.Errorf("pokes %+v", pokes)
	}
	if len(store.tasks) != 0 || len(podKube(u).created) != 1 {
		t.Errorf("tasks %v, pods %d: want no card after one pod", store.tasks, len(podKube(u).created))
	}

	podKube(u).run = func(map[string]string) (string, int32) {
		return resultLog(t, "agentdoc: current\n", agentdoc.Result{}), 0
	}
	res, err = r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if want := (RoutineRunResult{Outcome: "no change", Note: "the map and the card flow are current"}); res != want || len(forge.commits) != 1 || len(routinePokes(t, r, store)) != 1 {
		t.Errorf("result %+v, commits %d: want no change and the one commit", res, len(forge.commits))
	}
}

// A regeneration master holds already, a human's commit having landed it,
// commits nothing and ends the run "no change".
func TestRoutineRunAgentdocCommitsNothingMasterHolds(t *testing.T) {
	r, store, _, forge := agentdocRun(t, resultLog(t, staleLog, agentdoc.Result{Files: map[string]string{"../design/docs/agents/title.md": "title at c0dec0d\n"}}), 0)
	res, err := r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if want := (RoutineRunResult{Outcome: "no change", Note: "the map and the card flow are current"}); res != want || len(forge.commits) != 0 ||
		len(store.tasks) != 0 || len(routinePokes(t, r, store)) != 0 {
		t.Errorf("result %+v, commits %v, tasks %v", res, forge.commits, store.tasks)
	}
}

// A pod that fails commits nothing and fails the run with its words; a
// factoryd without the docs writer's token, and a project that names no
// document repository, which the configuration's load refuses, are
// refused for good before any pod.
func TestRoutineRunAgentdocFailsLoud(t *testing.T) {
	r, store, _, forge := agentdocRun(t, "agentdoc: symbols: factoryd.Sizing is gone from the code\n", 1)
	_, err := r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err == nil || !strings.HasPrefix(err.Error(), "the agentdoc pod failed with exit 1: agentdoc: symbols: factoryd.Sizing is gone from the code") ||
		len(store.tasks) != 0 || len(forge.auths) != 0 {
		t.Errorf("err %v, tasks %v, calls %d", err, store.tasks, len(forge.auths))
	}

	r, _, u, forge := agentdocRun(t, resultLog(t, staleLog, regeneration), 0)
	r.DocsToken = ""
	_, err = r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err == nil || err.Error() != "routine agent-map: the agentdoc pass commits as the docs writer, and this factoryd has no FORGEJO_DOCS_TOKEN (type: terminal, retryable: false)" ||
		len(podKube(u).created) != 0 || len(forge.auths) != 0 {
		t.Errorf("err %v, pods %d, calls %d", err, len(podKube(u).created), len(forge.auths))
	}

	r, store, u, _ = agentdocRun(t, resultLog(t, staleLog, regeneration), 0)
	v := r.cfg.Policy()
	v.Tree.Projects = maps.Clone(v.Tree.Projects)
	p := v.Tree.Projects[codeProject]
	p.Chat = nil
	v.Tree.Projects[codeProject] = p
	r.cfg.Policy = func() policy.Version { return v }
	_, err = r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err == nil || err.Error() != "routine agent-map: project ai-software-factory-code names no document repository to commit into: set chat.doc_repo (type: terminal, retryable: false)" ||
		len(store.tasks) != 0 || len(podKube(u).created) != 0 {
		t.Errorf("err %v, tasks %v, pods %d", err, store.tasks, len(podKube(u).created))
	}
}
