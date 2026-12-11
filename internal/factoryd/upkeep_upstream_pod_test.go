package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// headFiles are a head's six files the copy reads.
func headFiles() map[string][]byte {
	return map[string][]byte{
		"upstream-images.txt":               []byte(goLine + "\n"),
		"upstream-files.txt":                []byte(nodeLine + "\n"),
		"go.mod":                            []byte("module example.com/m\n"),
		"go.sum":                            []byte("example.com/x v1.0.0 h1:x=\n"),
		"opencode-plugin/package.json":      []byte(`{"dependencies":{}}` + "\n"),
		"opencode-plugin/package-lock.json": []byte(`{"lockfileVersion":3}` + "\n"),
	}
}

// copyFiles are what the activity hands the pod: the head's files and
// main's two scripts.
func copyFiles() map[string][]byte {
	files := headFiles()
	files["scripts/upstream-copy"] = []byte("# main's upstream-copy\n")
	files["scripts/upstream-files"] = []byte("# main's upstream-files\n")
	return files
}

// The CI spawner's reconcile pass runs the upstream sweep: a leftover goes
// in the next pass.
func TestCISpawnerReconcileSweepsALeftoverUpstreamNamespace(t *testing.T) {
	kube := newFakeKube()
	spawner := newTestCISpawner(t, kube, &ciHub{})
	u := newUpstreamPod(t)
	k := podKube(u)
	old := fmt.Sprintf("factory-agents-upstream-%d-aaaa", time.Now().Add(-time.Hour).Unix())
	k.namespaces[old] = map[string]string{UpstreamLabel: "true"}
	spawner.SweepEachPass(func(ctx context.Context) { u.Sweep(ctx, false) })
	spawner.reconcile(t.Context(), codeCIRepos, &runnerStarts{})
	if _, ok := k.namespaces[old]; ok {
		t.Error("the leftover namespace survived a reconcile pass")
	}
}

func TestAdmitLeasesSkipsAnUpstreamCopyNamespace(t *testing.T) {
	kube := newFakeKube()
	kube.namespaces["factory-agents-upstream-1700000000-abcd"] = map[string]string{"factory.ai/task": "upstream-1700000000-abcd"}
	kube.namespaces["factory-agents-t1"] = map[string]string{"factory.ai/task": "t1"}
	cfg := testRunnerConfig()
	cfg.Leases = &fakeLeases{byID: map[string][]string{}}
	r := assemble(&runnerBase{cfg: cfg, kube: kube, store: newFakeStore()})
	if err := r.AdmitLeases(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(kube.applies, ","); got != "factory-agents-t1/worker-egress" {
		t.Errorf("applies = %s, want the task's alone", got)
	}
}

// upstreamSecondHops are the hosts a first host of the scripts' tools sends
// them on to, which no dial from here shows: a token realm a registry's 401
// names, or a redirect of a registry API, a blob or a release download.
// Read with crane --verbose (each image line's manifest, a child's and its
// config blob) and curl -sSL -v (each https line of both lists) on
// 2026-11-25; Docker Hub's other two blob hosts and us-west1 come from
// #1698's runs of the Go copier.
var upstreamSecondHops = map[string]string{
	"auth.docker.io":                   "Docker Hub's token realm, which index.docker.io's 401 names",
	"production.cloudfront.docker.com": "where index.docker.io redirects a blob",
	"production.cloudflare.docker.com": "where index.docker.io redirects a blob",
	"docker-images-prod.6aa30f8b08e16409b46e0173d6de2f56.r2.cloudflarestorage.com": "where index.docker.io redirects a blob",
	"pkg-containers.githubusercontent.com":                                         "where ghcr.io redirects a blob",
	"cdn*.quay.io":                                                                 "where quay.io redirects a blob (cdn01 seen)",
	"cdn.registry.k8s.io":                                                          "where registry.k8s.io redirects a blob",
	"*-docker.pkg.dev":                                                             "where registry.k8s.io redirects its API (europe-west3 seen, us-west1 in #1698)",
	"cdn.factory.talos.dev":                                                        "where factory.talos.dev redirects a blob",
	"release-assets.githubusercontent.com":                                         "where github.com redirects a release download",
	"dl.google.com":                                                                "where go.dev redirects a Go tarball (seen 2026-11-25)",
}

// podEgressFor is whether the pod's DNS rule resolves host and an FQDN rule
// admits it on 443/TCP alone, by matchName or matchPattern (Cilium's `*` is
// the characters of one DNS label).
func podEgressFor(t *testing.T, host string) (resolves, admits bool) {
	t.Helper()
	raw, err := json.Marshal(upstreamEgressSpec(storeHost))
	if err != nil {
		t.Fatal(err)
	}
	type name struct{ MatchName, MatchPattern string }
	type ports []struct {
		Ports []struct{ Port, Protocol string }
		Rules struct{ DNS []name }
	}
	var spec struct {
		Egress []struct {
			ToFQDNs []name
			ToPorts ports
		}
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	has := func(ns []name) bool {
		return slices.ContainsFunc(ns, func(n name) bool {
			if n.MatchPattern == "" {
				return n.MatchName == host
			}
			return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(n.MatchPattern), `\*`, "[-a-zA-Z0-9_]*") + "$").MatchString(host)
		})
	}
	for _, rule := range spec.Egress {
		for _, p := range rule.ToPorts {
			resolves = resolves || has(p.Rules.DNS)
		}
		if has(rule.ToFQDNs) {
			admits = len(rule.ToPorts) == 1 && len(rule.ToPorts[0].Ports) == 1 &&
				rule.ToPorts[0].Ports[0].Port == "443" && rule.ToPorts[0].Ports[0].Protocol == "TCP"
		}
	}
	return resolves, admits
}

// The real scripts run over the real lists through a proxy that records each host a
// tool dials. Each host is admitted by name or is the store, and each entry of
// upstreamFQDNs is such a host or one of upstreamSecondHops.
func TestUpstreamPodEgressAdmitsEveryHostTheScriptsDial(t *testing.T) {
	for _, tool := range []string{"crane", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH: the CI runner image, where the copy pod and the checks run, has it", tool)
		}
	}
	var mu sync.Mutex
	dialled := map[string]bool{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		mu.Lock()
		dialled[host] = true
		mu.Unlock()
		http.Error(w, "refused", http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	work := t.TempDir()
	for _, p := range upstreamHeadFiles {
		raw, err := os.ReadFile(filepath.Join("..", "..", p))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(work, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, p), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	home, bin := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{
		// the go that built this test, which go.mod's go line admits
		"PATH=" + bin + string(os.PathListSeparator) + filepath.Join(runtime.GOROOT(), "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + home, "TMPDIR=" + t.TempDir(), "GOMODCACHE=" + filepath.Join(home, "mod"),
		"GOPROXY=https://proxy.golang.org,direct", "GOSUMDB=sum.golang.org",
		"UPSTREAM_STORE=" + storeHost + "/upstream", "REGISTRY_USER=u", "REGISTRY_PASSWORD=p",
		"HTTPS_PROXY=" + proxy.URL, "https_proxy=" + proxy.URL, "HTTP_PROXY=" + proxy.URL, "http_proxy=" + proxy.URL,
		"NO_PROXY=", "no_proxy=",
	}
	for _, script := range upstreamScripts {
		path, err := filepath.Abs(filepath.Join("..", "..", script))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", path)
		cmd.Dir, cmd.Env = work, env
		// every line fails at the proxy: the hosts are the result
		out, _ := cmd.CombinedOutput()
		t.Logf("%s:\n%s", script, out)
	}
	var lock struct {
		Packages map[string]struct{ Resolved string } `json:"packages"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "opencode-plugin", "package-lock.json"))
	if err != nil || json.Unmarshal(raw, &lock) != nil {
		t.Fatalf("the plugin lockfile: %v", err)
	}
	dialled["registry.npmjs.org"] = true
	for _, p := range lock.Packages {
		if u, err := url.Parse(p.Resolved); err == nil && u.Host != "" {
			dialled[u.Hostname()] = true
		}
	}
	hosts := slices.Sorted(maps.Keys(dialled))
	for _, h := range hosts {
		resolves, admits := podEgressFor(t, h)
		if h == storeHost {
			admits = true
		}
		if !resolves || !admits {
			t.Errorf("the scripts dial %s, which the pod's policy resolves %v, admits on 443 %v", h, resolves, admits)
		}
	}
	for _, e := range upstreamFQDNs {
		m := e.(map[string]any)
		name, _ := m["matchName"].(string)
		if name == "" {
			name, _ = m["matchPattern"].(string)
		}
		if _, hop := upstreamSecondHops[name]; !dialled[name] && !hop {
			t.Errorf("upstreamFQDNs admits %s, which the scripts do not dial and no second hop names: %v", name, hosts)
		}
	}
}

// The edge gateway's Envoy enforces a pod's own egress policy on its upstream leg
// too. A pod that reaches the store's public host needs entity ingress on 443 and
// Forgejo's HTTP port, as a build runner does.

// pr.yml's changes job runs .forgejo/store-holds.sh over the selected images, so a
// missing copy fails before a build VM is made. The script waits out the longest
// copy.
func TestTheStoreCheckRunsBeforeTheBuildVMAndWaitsOutTheLongestCopy(t *testing.T) {
	script, err := os.ReadFile("../../.forgejo/store-holds.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`STORE_WAIT:-([0-9]+)`).FindSubmatch(script)
	if m == nil {
		t.Fatal("store-holds.sh has no STORE_WAIT default")
	}
	if secs, _ := strconv.Atoi(string(m[1])); time.Duration(secs)*time.Second < upstreamDeadline+upstreamStartGrace {
		t.Errorf("the check waits %d s, less than the copy's %s", secs, upstreamDeadline+upstreamStartGrace)
	}
	data, err := os.ReadFile("../../.forgejo/workflows/pr.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Needs  any    `yaml:"needs"`
			RunsOn string `yaml:"runs-on"`
			Steps  []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	changes := wf.Jobs["changes"]
	var runs bool
	for _, s := range changes.Steps {
		runs = runs || strings.Contains(s.Run, "bash .forgejo/store-holds.sh ${{ steps.select.outputs.images }}")
	}
	if !runs || changes.RunsOn != "pr-untrusted" || fmt.Sprint(wf.Jobs["image-build"].Needs) != "changes" {
		t.Errorf("changes runs the check %v on %q, image-build needs %v: want the check on a runner without a VM, before image-build", runs, changes.RunsOn, wf.Jobs["image-build"].Needs)
	}
}

func copyRunner(t *testing.T, task Task, fj *prForgejo, u *UpstreamPod) *Runner {
	t.Helper()
	r, _, _ := newActivityRunner(t, task, fj)
	r.Upstream = u
	return r
}

// rawAt adds files to raw as prForgejo serves them at repoAt.
func rawAt(raw map[string]string, repoAt string, files map[string][]byte) map[string]string {
	for p, b := range files {
		raw[repoAt+":"+p] = string(b)
	}
	return raw
}

// openPR is pull request n of sf/repo as Forgejo lists it: its head on a
// fork, Forgejo's merge base, and no card behind it.
func openPR(n int, head, mergeBase string) map[string]any {
	return map[string]any{"number": n, "state": "open", "merge_base": mergeBase, "base": map[string]any{"ref": "main"},
		"head": map[string]any{"sha": head, "ref": "fix", "repo": map[string]any{"full_name": "someone/fork"}}}
}

// passRunner is a runner whose one project is sf/repo, with fj's open pull
// requests and copier u.
func passRunner(t *testing.T, fj *prForgejo, u *UpstreamPod) *Runner {
	t.Helper()
	r := copyRunner(t, prTask, fj, u)
	v := r.cfg.Policy()
	v.Tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: "sf/repo"}}
	r.cfg.Policy = func() policy.Version { return v }
	return r
}

// A human's pull request, with no card behind it, gets its head copied: the
// pass reads the head on the project's repository, the merge base's files
// and main's two scripts, and posts success for a clean copy.
func TestUpstreamPassCopiesTheHeadOfAPullRequestWithNoCard(t *testing.T) {
	u := newUpstreamPod(t)
	var secret map[string]string
	podKube(u).run = func(s map[string]string) (string, int32) { secret = s; return "", 0 }
	head := headFiles()
	head["upstream-files.txt"] = []byte(nodeLine + "\ntool 2 tool.tgz https://github.com/x/tool.tgz 2222222222222222222222222222222222222222222222222222222222222222\n")
	raw := rawAt(rawAt(map[string]string{}, "sf/repo@mb", headFiles()), "sf/repo@h1", head)
	raw["sf/repo@h1:scripts/upstream-copy"] = "the head's own upstream-copy\n"
	raw["sf/repo@main:scripts/upstream-copy"] = "main's upstream-copy\n"
	raw["sf/repo@main:scripts/upstream-files"] = "main's upstream-files\n"
	fj := &prForgejo{raw: raw, open: []map[string]any{openPR(31, "h1", "mb")}}
	r := passRunner(t, fj, u)
	if err := r.CopyUpstreamHeads(t.Context()); err != nil {
		t.Fatal(err)
	}
	if secret == nil {
		t.Fatal("no pod ran")
	}
	for key, want := range map[string]string{
		"upstream-copy": "main's upstream-copy\n", "upstream-files": "main's upstream-files\n",
		"upstream-files.txt": string(head["upstream-files.txt"]), "upstream-images.txt": goLine + "\n",
	} {
		if secret[key] != want {
			t.Errorf("the pod's %s = %q, want %q", key, secret[key], want)
		}
	}
	want := []string{`h1 {"context":"factory/upstream","description":"the store holds every new line","state":"success"}`}
	if !slices.Equal(fj.statusPosts, want) {
		t.Errorf("statuses %q for a clean copy, want %q", fj.statusPosts, want)
	}
}

// Each line the copy cannot make is in the failed status factory/upstream
// on the head. A head the pass handled is not read again while its pull
// request is open. After a restart the head is copied again, and a copy
// that makes every line posts success over the failure. A head whose pull
// request closed is forgotten.
func TestUpstreamPassPostsWhatTheCopyCannotMakeOnceAHead(t *testing.T) {
	u := newUpstreamPod(t)
	podKube(u).run = func(map[string]string) (string, int32) {
		return "finding: upstream-copy: docker.io/x:1@sha256:ab: the copy failed\n" +
			"finding: upstream-files: tool.tgz: its URL does not serve the pinned sha256 abc\n", 1
	}
	head := headFiles()
	head["go.sum"] = []byte("example.com/y v1.0.0 h1:y=\n")
	raw := rawAt(rawAt(rawAt(map[string]string{}, "sf/repo@mb", headFiles()), "sf/repo@h1", head), "sf/repo@main", copyFiles())
	fj := &prForgejo{raw: raw, open: []map[string]any{openPR(31, "h1", "mb")}}
	r := passRunner(t, fj, u)
	for range 2 {
		if err := r.CopyUpstreamHeads(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{`h1 {"context":"factory/upstream","description":"upstream-copy: docker.io/x:1@sha256:ab: the copy failed; upstream-files: tool.tgz: its URL does not serve the pinned sha256 abc","state":"failure"}`}
	if !slices.Equal(fj.statusPosts, want) {
		t.Errorf("statuses %q, want %q", fj.statusPosts, want)
	}
	if got := podKube(u).created; len(got) != 1 {
		t.Errorf("pods %v, want one for the head over two passes", got)
	}
	r.copiedHeads = nil
	podKube(u).run = func(map[string]string) (string, int32) { return "", 0 }
	if err := r.CopyUpstreamHeads(t.Context()); err != nil {
		t.Fatal(err)
	}
	want = append(want, `h1 {"context":"factory/upstream","description":"the store holds every new line","state":"success"}`)
	if !slices.Equal(fj.statusPosts, want) {
		t.Errorf("statuses after a restart %q, want %q", fj.statusPosts, want)
	}
	fj.mu.Lock()
	fj.open = nil
	fj.mu.Unlock()
	if err := r.CopyUpstreamHeads(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.copiedHeads) != 0 {
		t.Errorf("remembered %v after the pull request closed, want nothing", r.copiedHeads)
	}
}

// A head that holds the list but lacks another file the scripts read gets
// a failed status naming it, and no pod runs.
func TestUpstreamPassNamesAFileTheHeadLacks(t *testing.T) {
	u := newUpstreamPod(t)
	head := headFiles()
	delete(head, "go.sum")
	delete(head, "opencode-plugin/package-lock.json")
	raw := rawAt(rawAt(map[string]string{}, "sf/repo@mb", headFiles()), "sf/repo@h1", head)
	fj := &prForgejo{raw: raw, open: []map[string]any{openPR(31, "h1", "mb")}}
	if err := passRunner(t, fj, u).CopyUpstreamHeads(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{`h1 {"context":"factory/upstream","description":"the head holds no go.sum, opencode-plugin/package-lock.json, which the copy reads: nothing was copied","state":"failure"}`}
	if !slices.Equal(fj.statusPosts, want) {
		t.Errorf("statuses %q, want %q", fj.statusPosts, want)
	}
	if got := podKube(u).created; len(got) != 0 {
		t.Errorf("a pod ran: %v", got)
	}
}

// A head whose files equal its merge base's, or without
// upstream-images.txt (another project's repository, or a head that drops
// the list), runs no pod, asks no login and posts no status. A merge base
// Forgejo does not name is main's head.
func TestUpstreamPassUnchangedOrAbsentListRunsNoPod(t *testing.T) {
	for name, c := range map[string]struct {
		raw       map[string]string
		mergeBase string
	}{
		"equal":         {rawAt(rawAt(map[string]string{}, "sf/repo@mb", headFiles()), "sf/repo@h1", headFiles()), "mb"},
		"equal to main": {rawAt(rawAt(map[string]string{}, "sf/repo@m9", headFiles()), "sf/repo@h1", headFiles()), ""},
		"no file":       {map[string]string{}, "mb"},
		"removed":       {rawAt(map[string]string{}, "sf/repo@mb", headFiles()), "mb"},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpstreamPod(t)
			u.OpenBao = &fakeKV{err: fmt.Errorf("no login wanted")}
			fj := &prForgejo{raw: c.raw, head: "m9", open: []map[string]any{openPR(31, "h1", c.mergeBase)}}
			if err := passRunner(t, fj, u).CopyUpstreamHeads(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := podKube(u).created; len(got) != 0 {
				t.Errorf("a pod for nothing new: %v", got)
			}
			if len(fj.statusPosts) != 0 {
				t.Errorf("statuses %q, want none", fj.statusPosts)
			}
		})
	}
}

func TestUpstreamPassWithoutCopierReadsNothing(t *testing.T) {
	fj := &prForgejo{open: []map[string]any{openPR(31, "h1", "mb")}}
	if err := passRunner(t, fj, nil).CopyUpstreamHeads(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(fj.calls) != 0 {
		t.Errorf("calls %v, want none", fj.calls)
	}
}

// A copy that errors is scrubbed, posts no status and is tried again at the
// next pass.
func TestUpstreamPassErrorIsScrubbedAndTriedAgain(t *testing.T) {
	u := newUpstreamPod(t)
	u.OpenBao = &fakeKV{err: fmt.Errorf("get https://user:pass@bao.example/v1/x: Authorization: Bearer abcdefgh12345678")}
	head := headFiles()
	head["go.sum"] = []byte("example.com/y v1.0.0 h1:y=\n")
	raw := rawAt(rawAt(rawAt(map[string]string{}, "sf/repo@mb", headFiles()), "sf/repo@h1", head), "sf/repo@main", copyFiles())
	fj := &prForgejo{raw: raw, open: []map[string]any{openPR(31, "h1", "mb")}}
	r := passRunner(t, fj, u)
	err := r.CopyUpstreamHeads(t.Context())
	if err == nil {
		t.Fatal("no error")
	}
	for _, leak := range []string{"user:pass", "abcdefgh12345678"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error %q carries %q", err, leak)
		}
	}
	if len(fj.statusPosts) != 0 || len(r.copiedHeads) != 0 {
		t.Errorf("statuses %q, remembered %v: want none, so the next pass tries again", fj.statusPosts, r.copiedHeads)
	}
}
