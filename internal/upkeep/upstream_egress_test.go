package upkeep_test

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The pod's whole policy, written out: an extra rule on any port, a
// reordered rule or a top-level key such as enableDefaultDeny fails it. The
// store is its public host, which in-cluster DNS answers with the edge
// gateway: the pod resolves it, reaches the gateway, entity ingress, on 443,
// and Forgejo's HTTP port, the gateway's upstream leg.
const upstreamWrittenPolicy = `{
  "endpointSelector": {"matchLabels": {"app.kubernetes.io/name": "upstream-copy"}},
  "egress": [
    {"toEndpoints": [{"matchLabels": {"k8s:io.kubernetes.pod.namespace": "forgejo", "k8s:app.kubernetes.io/name": "forgejo"}}],
     "toPorts": [{"ports": [{"port": "3000", "protocol": "TCP"}]}]},
    {"toFQDNs": [
       {"matchName": "index.docker.io"}, {"matchName": "auth.docker.io"},
       {"matchName": "production.cloudfront.docker.com"}, {"matchName": "production.cloudflare.docker.com"},
       {"matchName": "docker-images-prod.6aa30f8b08e16409b46e0173d6de2f56.r2.cloudflarestorage.com"},
       {"matchName": "ghcr.io"}, {"matchName": "pkg-containers.githubusercontent.com"},
       {"matchName": "quay.io"}, {"matchName": "registry.k8s.io"}, {"matchName": "cdn.registry.k8s.io"},
       {"matchName": "code.forgejo.org"}, {"matchName": "factory.talos.dev"}, {"matchName": "cdn.factory.talos.dev"},
       {"matchPattern": "cdn*.quay.io"}, {"matchPattern": "*-docker.pkg.dev"},
       {"matchName": "github.com"}, {"matchName": "release-assets.githubusercontent.com"},
       {"matchName": "raw.githubusercontent.com"}, {"matchName": "go.dev"}, {"matchName": "dl.google.com"},
       {"matchName": "nodejs.org"}, {"matchName": "www.postgresql.org"},
       {"matchName": "proxy.golang.org"}, {"matchName": "registry.npmjs.org"}],
     "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}]},
    {"toEntities": ["ingress"],
     "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}]},
    {"toEndpoints": [{"matchLabels": {"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns"}}],
     "toPorts": [{"ports": [{"port": "53", "protocol": "ANY"}],
       "rules": {"dns": [
         {"matchName": "index.docker.io"}, {"matchName": "auth.docker.io"},
         {"matchName": "production.cloudfront.docker.com"}, {"matchName": "production.cloudflare.docker.com"},
         {"matchName": "docker-images-prod.6aa30f8b08e16409b46e0173d6de2f56.r2.cloudflarestorage.com"},
         {"matchName": "ghcr.io"}, {"matchName": "pkg-containers.githubusercontent.com"},
         {"matchName": "quay.io"}, {"matchName": "registry.k8s.io"}, {"matchName": "cdn.registry.k8s.io"},
         {"matchName": "code.forgejo.org"}, {"matchName": "factory.talos.dev"}, {"matchName": "cdn.factory.talos.dev"},
         {"matchPattern": "cdn*.quay.io"}, {"matchPattern": "*-docker.pkg.dev"},
         {"matchName": "github.com"}, {"matchName": "release-assets.githubusercontent.com"},
         {"matchName": "raw.githubusercontent.com"}, {"matchName": "go.dev"}, {"matchName": "dl.google.com"},
         {"matchName": "nodejs.org"}, {"matchName": "www.postgresql.org"},
         {"matchName": "proxy.golang.org"}, {"matchName": "registry.npmjs.org"},
         {"matchName": "store.example"}]}}]}
  ]
}`

// upstreamRunPolicy is the egress policy the cluster holds for a copy run.
func upstreamRunPolicy(t *testing.T) map[string]any {
	t.Helper()
	r := newUpstreamRig(t)
	var policy map[string]any
	if _, err, _ := r.copyWith(upstreamCopyFiles(), func(p upstreamPod) (string, int32) {
		policy = p.Policy
		return "", 0
	}); err != nil {
		t.Fatal(err)
	}
	if policy == nil {
		t.Fatal("the run created no egress policy")
	}
	return policy
}

func TestTheCopyPodsPolicyIsExactlyTheWrittenOne(t *testing.T) {
	var want map[string]any
	if err := json.Unmarshal([]byte(upstreamWrittenPolicy), &want); err != nil {
		t.Fatal(err)
	}
	if got := upstreamRunPolicy(t); !reflect.DeepEqual(got, want) {
		t.Errorf("the pod's policy\n%s\nis not the written one\n%s", upstreamJSON(got), upstreamJSON(want))
	}
}

// upstreamEgressFor is whether the policy's DNS rule resolves host and an
// FQDN rule admits it on 443/TCP alone, by matchName or matchPattern (Cilium's
// `*` is the characters of one DNS label).
func upstreamEgressFor(t *testing.T, policy map[string]any, host string) (resolves, admits bool) {
	t.Helper()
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
	if err := json.Unmarshal([]byte(upstreamJSON(policy)), &spec); err != nil {
		t.Fatal(err)
	}
	has := func(ns []name) bool {
		for _, n := range ns {
			if n.MatchName == host {
				return true
			}
			if n.MatchPattern != "" && regexp.MustCompile("^"+strings.ReplaceAll(regexp.QuoteMeta(n.MatchPattern), `\*`, "[-a-zA-Z0-9_]*")+"$").MatchString(host) {
				return true
			}
		}
		return false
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

// The patterns admit names under them, in the DNS rule and the 443 rule
// alike, and no name outside them.
func TestTheCopyPodsEgressPatternsAdmitTheirCDNsAlone(t *testing.T) {
	policy := upstreamRunPolicy(t)
	for name, want := range map[string]bool{
		"cdn01.quay.io": true, "cdn02.quay.io": true, "europe-west3-docker.pkg.dev": true, "us-west1-docker.pkg.dev": true,
		"evil.quay.io": false, "cdn01.quay.io.evil.example": false, "docker.pkg.dev": false, "x.europe-west3-docker.pkg.dev": false, "evil.dev": false,
	} {
		if resolves, admits := upstreamEgressFor(t, policy, name); resolves != want || admits != want {
			t.Errorf("%s: resolves %v, admits %v, want both %v", name, resolves, admits, want)
		}
	}
}

// The store is resolved and reached through the edge gateway, not by a rule
// of FQDNs.
func TestTheCopyPodResolvesTheStoreWithoutAnFQDNRuleForIt(t *testing.T) {
	resolves, admits := upstreamEgressFor(t, upstreamRunPolicy(t), upstreamStoreHost)
	if !resolves || admits {
		t.Errorf("store %s: resolves %v, admits by FQDN %v, want resolved and reached through the gateway", upstreamStoreHost, resolves, admits)
	}
}
