package factoryd

import (
	"context"
	"encoding/json"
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
	"strings"
	"sync"
	"testing"
	"time"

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
