package upkeep_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const (
	upstreamGitBase  = "http://forgejo-http.forgejo.svc.cluster.local:3000"
	upstreamStaleLog = "agentdoc: stale; a regeneration moves:\n  ../design/docs/agents/coding.md: changed\n  ../design/docs/agents/old.md: gone\n"
)

var (
	upstreamCodeRepo   = factoryd.Repo{Owner: "sf", Name: "ai-software-factory-code"}
	upstreamDesignRepo = factoryd.Repo{Owner: "sf", Name: "ai-software-factory"}
	upstreamLiveConfig = map[string][]byte{"policy.yaml": []byte("time_zone: Europe/Berlin\n"), "projects/ai-software-factory-code.yaml": []byte("repository: sf/ai-software-factory-code\n")}
	// upstreamRegeneration is what the pod's agentdoc hands back, its paths in
	// the pod's clone of the document repository.
	upstreamRegeneration = agentdoc.Result{Files: map[string]string{
		"../design/docs/agents/coding.md":       "coding v2\n",
		"../design/docs/agents/raw/coding.json": "{}\n",
		"../design/docs/card-flow.md":           "flow v2\n",
	}, Gone: []string{"../design/docs/agents/old.md"}}
)

func upstreamURLOf(r factoryd.Repo) string { return upstreamGitBase + "/" + r.String() + ".git" }

// upstreamResultLog is the pod's log: what agentdoc printed, then res.
func upstreamResultLog(t *testing.T, printed string, res agentdoc.Result) string {
	t.Helper()
	enc, err := res.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return printed + enc
}

// upstreamUntar is the files of the base64 gzipped tar s, each by its path.
func upstreamUntar(t *testing.T, s string) map[string][]byte {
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

// upstreamAgentdoc runs Agentdoc over the live configuration with every pod
// answering by fn, and returns the pods it saw.
func (r *upstreamRig) agentdoc(fn func(upstreamPod) (string, int32)) (agentdoc.Result, error, []upstreamSeen) {
	var seen []upstreamSeen
	for _, repo := range []factoryd.Repo{upstreamCodeRepo, upstreamDesignRepo} {
		if r.forge.Repo(repo.String()) == nil {
			r.forge.AddRepo(repo.String(), map[string]string{"README.md": "x\n"})
		}
	}
	r.answer(func(p upstreamPod) (string, int32) {
		seen = append(seen, upstreamSeen{upstreamPod: p, Tokens: r.tokenNames(r.forge.BotUser), Held: r.forge.Tokens(r.forge.BotUser)})
		return fn(p)
	})
	res, err := r.pod.Agentdoc(context.Background(), upstreamCodeRepo, upstreamDesignRepo, upstreamURLOf, upstreamLiveConfig)
	return res, err, seen
}

// The pod runs agentdoc -check -result in the worker image over the code at
// the rolled commit, the document repository and the live configuration. Its
// read token covers those two repositories alone, and it reaches the forge and
// nothing else.
func TestTheAgentdocPodHandsBackTheRegenerationOfTheRolledCode(t *testing.T) {
	r := newUpstreamRig(t)
	got, err, seen := r.agentdoc(func(upstreamPod) (string, int32) {
		return upstreamResultLog(t, upstreamStaleLog, upstreamRegeneration), 0
	})
	if err != nil {
		t.Fatal(err)
	}
	want := agentdoc.Result{Files: map[string]string{"docs/agents/coding.md": "coding v2\n", "docs/agents/raw/coding.json": "{}\n", "docs/card-flow.md": "flow v2\n"}, Gone: []string{"docs/agents/old.md"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("handed back %q, want %q", got, want)
	}
	if len(seen) != 1 {
		t.Fatalf("%d pods, want 1", len(seen))
	}
	p := seen[0]
	if p.Labels["factory.ai/upstream-copy"] != "true" || !strings.HasPrefix(p.Namespace, "factory-agents-upstream-") {
		t.Errorf("namespace %s %v: not one the sweep takes", p.Namespace, p.Labels)
	}
	if p.Secret["user"] != r.forge.BotUser || p.Secret["password"] == "" || len(p.Secret) != 3 {
		t.Errorf("the pod's Secret keys %v: want the bot's token and the policy tree alone", keys(p.Secret))
	}
	if tree := upstreamUntar(t, p.Secret["policy"]); !reflect.DeepEqual(tree, upstreamLiveConfig) {
		t.Errorf("the pod's policy tree %q, want %q", tree, upstreamLiveConfig)
	}
	if len(p.Held) != 1 || !strings.HasPrefix(p.Held[0].Name, "upstream-agentdoc-") || !slices.Equal(p.Held[0].Scopes, []string{"read:repository"}) ||
		!slices.Equal(p.Held[0].Repositories, []string{"sf/ai-software-factory-code", "sf/ai-software-factory"}) {
		t.Fatalf("tokens of the bot while the pod ran: %+v, want one read token on the code and the document repository", p.Held)
	}
	if p.Held[0].Secret != p.Secret["password"] {
		t.Error("the pod's password is not the minted token")
	}
	if left := r.forge.Tokens(r.forge.BotUser); len(left) != 0 {
		t.Errorf("tokens %+v of the bot are left after the run", left)
	}
	_, program := upstreamSecretMount(p.upstreamPod)
	spec := p.Spec["spec"].(map[string]any)
	c := spec["containers"].([]any)[0].(map[string]any)
	if c["name"] != "agentdoc" || c["image"] != upstreamWorkerImage || program == "" || !strings.Contains(program, "agentdoc -check -result") {
		t.Errorf("container %v %v", c["name"], c["image"])
	}
	wantEnv := `[{"name":"HOME","value":"/home/runner"},` +
		`{"name":"CODE_URL","value":"` + upstreamGitBase + `/sf/ai-software-factory-code.git"},` +
		`{"name":"CODE_COMMIT","value":"` + upstreamCommit + `"},` +
		`{"name":"DOCS_URL","value":"` + upstreamGitBase + `/sf/ai-software-factory.git"},` +
		`{"name":"OPENCODE_DISABLE_AUTOUPDATE","value":"1"},{"name":"OPENCODE_DISABLE_MODELS_FETCH","value":"1"},{"name":"OPENCODE_DISABLE_LSP_DOWNLOAD","value":"1"}]`
	if env := upstreamJSON(c["env"]); env != wantEnv {
		t.Errorf("env %s\nwant %s", env, wantEnv)
	}
	if spec["runtimeClassName"] != "gvisor" || spec["automountServiceAccountToken"] != false || spec["activeDeadlineSeconds"] != float64(20*60) {
		t.Errorf("pod runtime %v, automount %v, deadline %v", spec["runtimeClassName"], spec["automountServiceAccountToken"], spec["activeDeadlineSeconds"])
	}
	raw := upstreamJSON(p.Policy)
	for _, no := range []string{"ingress", "toFQDNs", upstreamStoreHost} {
		if strings.Contains(raw, no) {
			t.Errorf("the agentdoc pod reaches %s: %s", no, raw)
		}
	}
	if !strings.Contains(raw, `"matchName":"forgejo-http.forgejo.svc.cluster.local"`) || !strings.Contains(raw, `"app.kubernetes.io/name":"upstream-agentdoc"`) {
		t.Errorf("the agentdoc pod cannot resolve the forge, or its policy selects another pod: %s", raw)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A pod that ends 0 hands back its result, empty when current. One that ends
// otherwise says how with its last lines. Failures that would repeat each run
// are no retry's, and other failures are.
func TestTheAgentdocPodSaysCurrentOrWhyItFailed(t *testing.T) {
	const missing = "fatal: remote error: upload-pack: not our ref " + upstreamCommit + "\n"
	const noHost = "fatal: unable to access 'http://forgejo-http/sf/ai-software-factory-code.git/': Could not resolve host: forgejo-http\n"
	for name, c := range map[string]struct {
		log   func(*testing.T) string
		exit  int32
		want  string
		retry bool
	}{
		"current": {func(t *testing.T) string { return upstreamResultLog(t, "agentdoc: current\n", agentdoc.Result{}) }, 0, "", false},
		"no result": {func(*testing.T) string { return "agentdoc: current\n" }, 0,
			"the agentdoc pod's log: the log holds no result between its marker lines", true},
		"a file outside the map": {func(t *testing.T) string {
			return upstreamResultLog(t, upstreamStaleLog, agentdoc.Result{Files: map[string]string{"../design/README.md": "x\n"}})
		}, 0, "the agentdoc pod handed back ../design/README.md, which is no file of the map or the card flow", false},
		"a path that climbs out of the map": {func(t *testing.T) string {
			return upstreamResultLog(t, upstreamStaleLog, agentdoc.Result{Files: map[string]string{"../design/docs/agents/../roadmap.md": "x\n"}})
		}, 0, "the agentdoc pod handed back ../design/docs/agents/../roadmap.md, which is no file of the map or the card flow", false},
		"a file dropped outside the map": {func(t *testing.T) string {
			return upstreamResultLog(t, upstreamStaleLog, agentdoc.Result{Gone: []string{"../design/docs/roadmap.md"}})
		}, 0, "the agentdoc pod dropped ../design/docs/roadmap.md, which is no file of the map", false},
		"agentdoc refuses": {func(*testing.T) string { return "agentdoc: symbols: factoryd.Sizing is gone from the code\n" }, 1,
			"the agentdoc pod failed with exit 1: agentdoc: symbols: factoryd.Sizing is gone from the code", false},
		"the commit is not in the project": {func(*testing.T) string { return missing }, 128,
			"the agentdoc pass runs on the project that holds factoryd's code: sf/ai-software-factory-code does not hold commit " + upstreamCommit, false},
		"the forge does not resolve": {func(*testing.T) string { return noHost }, 128,
			"the agentdoc pod failed with exit 128: " + strings.TrimSuffix(noHost, "\n"), true},
		"the program fails before agentdoc": {func(*testing.T) string { return "base64: invalid input\n" }, 1,
			"the agentdoc pod failed with exit 1: base64: invalid input", true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUpstreamRig(t)
			log := c.log(t)
			got, err, _ := r.agentdoc(func(upstreamPod) (string, int32) { return log, c.exit })
			var ae *temporal.ApplicationError
			switch {
			case c.want == "" && (err != nil || len(got.Files) != 0 || len(got.Gone) != 0):
				t.Errorf("handed back %q, err %v; want current", got, err)
			case c.want != "" && (err == nil || !strings.HasPrefix(err.Error(), c.want) || got.Files != nil || got.Gone != nil):
				t.Errorf("handed back %q, err %v; want %q", got, err, c.want)
			case c.want != "" && (errors.As(err, &ae) && ae.NonRetryable()) == c.retry:
				t.Errorf("err %v; want retryable %v", err, c.retry)
			}
		})
	}
}

// A worker image without a digest is refused before any pod or token.
func TestTheAgentdocPodRefusesAWorkerImageWithoutADigest(t *testing.T) {
	r := newUpstreamRig(t)
	r.pod.WorkerImage = "git.example/sf/opencode-worker:main"
	_, err, seen := r.agentdoc(func(upstreamPod) (string, int32) { return "", 0 })
	if err == nil || err.Error() != `the agentdoc pod's image "git.example/sf/opencode-worker:main" carries no digest: pin WORKER_IMAGE as name@sha256:<digest>, which a roll writes` {
		t.Fatalf("err = %v", err)
	}
	if len(seen) != 0 || len(r.namespaces()) != 0 || len(r.forge.Tokens(r.forge.BotUser)) != 0 {
		t.Errorf("a run began: pods %d, namespaces %v", len(seen), r.namespaces())
	}
}

// The program fetches the code at the given commit, checks out only the map
// and the card flow of the document repository, unpacks the policy tree, and
// runs agentdoc -check -result at the code's root, whose environment holds no
// token.
func TestTheAgentdocProgramChecksTheCommitTheDocsAndThePolicyInPlace(t *testing.T) {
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
		upstreamWrite(t, dir, rel, body, 0o644)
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

	// the pod's own run gives the program and the policy tree it unpacks
	r := newUpstreamRig(t)
	var mount, program, tree string
	if _, err, _ := r.agentdoc(func(p upstreamPod) (string, int32) {
		mount, program = upstreamSecretMount(p)
		tree = p.Secret["policy"]
		return upstreamResultLog(t, "agentdoc: current\n", agentdoc.Result{}), 0
	}); err != nil {
		t.Fatal(err)
	}
	in, bin := t.TempDir(), t.TempDir()
	write(in, "password", "tok")
	write(in, "policy", tree)
	write(bin, "agentdoc", `#!/bin/sh
echo "cwd $(basename "$PWD") args $*"
echo "head $(git rev-parse HEAD) dirty $(git status --porcelain | wc -l | tr -d ' ')"
(cd ../design && find . -path ./.git -prune -o -type f -print | sort)
(cd ../policy && find . -type f | sort | while read -r f; do echo "$f $(cat "$f")"; done)
echo "token ${GIT_CONFIG_VALUE_0:-none}"
`)
	if err := os.Chmod(filepath.Join(bin, "agentdoc"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", strings.ReplaceAll(program, mount, in))
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "HOME=" + t.TempDir(),
		"CODE_URL=file://" + code, "CODE_COMMIT=" + rolled, "DOCS_URL=file://" + design}
	out, err := cmd.Output()
	want := "cwd code args -check -result -out ../design/docs/agents -flow ../design/docs/card-flow.md -policy ../policy -opencode opencode\n" +
		"head " + rolled + " dirty 0\n" +
		"./docs/agents/a.md\n./docs/agents/raw/a.json\n./docs/card-flow.md\n" +
		"./policy.yaml time_zone: Europe/Berlin\n./projects/ai-software-factory-code.yaml repository: sf/ai-software-factory-code\n" +
		"token none\n"
	if err != nil || string(out) != want {
		t.Errorf("the program: %v:\n%s\nwant\n%s", err, out, want)
	}
}
