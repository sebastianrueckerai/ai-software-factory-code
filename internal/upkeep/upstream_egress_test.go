package upkeep_test

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The pod's whole policy, written out: an extra rule on any port, a
// reordered rule or a top-level key such as enableDefaultDeny fails it. The
// store is its public host, which in-cluster DNS answers with the edge
// gateway: the pod resolves it, reaches the gateway, entity ingress, on 443,
// and Forgejo's HTTP port, the gateway's upstream leg. Go reaches Athens.
const upstreamWrittenPolicy = `{
  "endpointSelector": {"matchLabels": {"app.kubernetes.io/name": "upstream-copy"}},
  "egress": [
    {"toEndpoints": [{"matchLabels": {"k8s:io.kubernetes.pod.namespace": "forgejo", "k8s:app.kubernetes.io/name": "forgejo"}}],
     "toPorts": [{"ports": [{"port": "3000", "protocol": "TCP"}]}]},
    {"toEndpoints": [{"matchLabels": {"k8s:io.kubernetes.pod.namespace": "platform", "k8s:app.kubernetes.io/name": "athens"}}],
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
       {"matchName": "raw.githubusercontent.com"}, {"matchName": "go.dev"}, {"matchName": "dl.google.com"}, {"matchName": "dl.k8s.io"},
       {"matchName": "nodejs.org"}, {"matchName": "www.postgresql.org"},
       {"matchName": "cloud.debian.org"}, {"matchPattern": "*.ftp.acc.umu.se"},
       {"matchName": "registry.npmjs.org"}],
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
         {"matchName": "raw.githubusercontent.com"}, {"matchName": "go.dev"}, {"matchName": "dl.google.com"}, {"matchName": "dl.k8s.io"},
         {"matchName": "nodejs.org"}, {"matchName": "www.postgresql.org"},
         {"matchName": "cloud.debian.org"}, {"matchPattern": "*.ftp.acc.umu.se"},
         {"matchName": "registry.npmjs.org"},
         {"matchName": "store.example"}, {"matchName": "athens.platform.svc.cluster.local"}]}}]}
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
