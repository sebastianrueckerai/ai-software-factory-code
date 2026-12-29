package upkeep_test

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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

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
	"*.ftp.acc.umu.se":                                                             "where cloud.debian.org redirects a cloud image (laotzu seen 2026-12-17)",
}

// podEgressFor is whether the DNS rule of policy, the pod's, resolves host
// and an FQDN rule admits it on 443/TCP alone, by matchName or matchPattern
// (Cilium's `*` is the characters of one DNS label).
func podEgressFor(t *testing.T, policy map[string]any, host string) (resolves, admits bool) {
	t.Helper()
	raw, err := json.Marshal(policy)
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

// The real scripts run over the real lists, with the env of a copy run's
// pod, through a proxy that records each host a tool dials. Each host is
// admitted by the run's policy by name or is the store, and each name the
// policy admits is such a host or one of upstreamSecondHops.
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
	var env []any
	if _, err, _ := newUpstreamRig(t).copyWith(upstreamCopyFiles(), func(p upstreamPod) (string, int32) {
		env = p.Spec["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["env"].([]any)
		return "", 0
	}); err != nil {
		t.Fatal(err)
	}
	policy := upstreamRunPolicy(t)
	work := t.TempDir()
	for _, p := range slices.Sorted(maps.Keys(upstreamHeadFiles())) {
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
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	environ := []string{
		// the go on this test's path, which go.mod's go line admits
		"PATH=" + bin + string(os.PathListSeparator) + filepath.Dir(goPath) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + home, "TMPDIR=" + t.TempDir(), "GOMODCACHE=" + filepath.Join(home, "mod"),
		"REGISTRY_USER=u", "REGISTRY_PASSWORD=p",
		"HTTPS_PROXY=" + proxy.URL, "https_proxy=" + proxy.URL, "HTTP_PROXY=" + proxy.URL, "http_proxy=" + proxy.URL,
		"NO_PROXY=", "no_proxy=",
	}
	for _, e := range env {
		m := e.(map[string]any)
		environ = append(environ, m["name"].(string)+"="+m["value"].(string))
	}
	for _, script := range []string{"scripts/upstream-copy", "scripts/upstream-files"} {
		path, err := filepath.Abs(filepath.Join("..", "..", script))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", path)
		cmd.Dir, cmd.Env = work, environ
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
		resolves, admits := podEgressFor(t, policy, h)
		// the store's rule is the edge gateway's, Athens's its port: the
		// written policy holds both
		if h == upstreamStoreHost || h == worker.AthensHost {
			admits = true
		}
		if !resolves || !admits {
			t.Errorf("the scripts dial %s, which the pod's policy resolves %v, admits on 443 %v", h, resolves, admits)
		}
	}
	for _, rule := range policy["egress"].([]any) {
		fqdns, _ := rule.(map[string]any)["toFQDNs"].([]any)
		for _, e := range fqdns {
			m := e.(map[string]any)
			name, _ := m["matchName"].(string)
			if name == "" {
				name, _ = m["matchPattern"].(string)
			}
			if _, hop := upstreamSecondHops[name]; !dialled[name] && !hop {
				t.Errorf("the pod's policy admits %s, which the scripts do not dial and no second hop names: %v", name, hosts)
			}
		}
	}
}

// main's runner copies the same lists as the pod, under a policy of the
// infra repository. With INFRA_FACTORY_DIR set to that repository's factory/
// directory, the policy beside it admits on 443 the hosts of the pod's
// policy and the two that main's jobs dial besides: the actions of a
// workflow and the images' PostgreSQL packages.
func TestTheRunnersPolicyAdmitsTheHostsOfTheCopy(t *testing.T) {
	dir := os.Getenv("INFRA_FACTORY_DIR")
	if dir == "" {
		t.Skip("INFRA_FACTORY_DIR unset")
	}
	const file = "k8s/platform/forgejo/runner-policy.yaml"
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(dir), file))
	if err != nil {
		t.Fatal(err)
	}
	var runner map[string]any
	if err := yaml.Unmarshal(raw, &runner); err != nil {
		t.Fatal(err)
	}
	got := fqdnsOn443(t, runner["spec"])
	want := append(fqdnsOn443(t, upstreamRunPolicy(t)), "matchName data.forgejo.org", "matchName apt-archive.postgresql.org")
	for _, h := range want {
		if !slices.Contains(got, h) {
			t.Errorf("the copy dials %s, which the runner's policy lacks: add it to %s of the infra repository first, then to upstreamFQDNs in internal/upkeep/upstream_pod.go", h, file)
		}
	}
	for _, h := range got {
		if !slices.Contains(want, h) {
			t.Errorf("the runner's policy admits %s, which upstreamFQDNs in internal/upkeep/upstream_pod.go lacks: add it there, or take it out of %s of the infra repository", h, file)
		}
	}
}

// fqdnsOn443 are the toFQDNs entries, kind and name, of the egress rules of
// a policy's spec that admit port 443.
func fqdnsOn443(t *testing.T, spec any) []string {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Egress []struct {
			ToFQDNs []map[string]string
			ToPorts []struct{ Ports []struct{ Port string } }
		}
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, rule := range policy.Egress {
		if len(rule.ToPorts) != 1 || len(rule.ToPorts[0].Ports) != 1 || rule.ToPorts[0].Ports[0].Port != "443" {
			continue
		}
		for _, e := range rule.ToFQDNs {
			for kind, name := range e {
				out = append(out, kind+" "+name)
			}
		}
	}
	return out
}
